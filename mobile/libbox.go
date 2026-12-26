// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

// Package mobile is the gomobile-bind entrypoint for the Android client.
// All exported symbols become Java/Kotlin bindings via gomobile, so they
// must use only basic types (string, int64, bool, []byte) or
// JSON-serialised payloads. Maps, interface{}, and func parameters are
// not allowed in the public API.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	_ "github.com/sagernet/gomobile" // ensure sagernet's gomobile/bind stays in go.mod for AAR builds
	// scripts/build-android-aar.sh отдаёт gomobile ДВА пакета: ./mobile и
	// sing-box/experimental/libbox. Второй не импортирует никто в модуле,
	// поэтому go mod tidy не видит его зависимостей и вычищает их из go.sum —
	// а сборка AAR падает на "missing go.sum entry". На 1.13 это сходило с рук,
	// пока его зависимости были подмножеством наших; 1.14 добавила filippo.io/age,
	// и подмножество кончилось. Холостой импорт держит их в графе навсегда, как
	// строчка выше держит сам gomobile.
	_ "github.com/sagernet/sing-box/experimental/libbox"
	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

// BrowserAdBlockSocksPort is the loopback port of the SOCKS inbound the mobile
// engine config exposes when BuildOptions.BrowserAdBlock is on. The in-process
// MITM proxy (StartFilterProxy) dials its upstream connections through this
// inbound so filtered browser traffic re-enters the tunnel instead of leaking
// direct (the app's own process is excluded from the VPN). Kept distinct from
// BROWSER_ADBLOCK_PORT (8130, the MITM HTTP proxy the browser points at).
const BrowserAdBlockSocksPort = 18130

// BrowserAdBlockVpnPassthroughPort is the loopback mixed/HTTP inbound for
// non-browser IntoVpnApps that honor Android's VpnService.setHttpProxy.
// Routing their CONNECT here skips MITM (preserving native TLS / cert pinning)
// while an inbound rule sends their traffic to `proxy`, avoiding package_name
// attribution loss in Smart mode.
const BrowserAdBlockVpnPassthroughPort = 18135

const (
	browserAdBlockInboundTag    = "browser-adblock-in"
	browserAdBlockVpnInboundTag = "browser-adblock-vpn-in"
)

// SmartRaceInboundPort — loopback-инбаунд, через который туннельная нога реле
// входит обратно в движок. Отдельный от BrowserAdBlockSocksPort намеренно:
// трафик того инбаунда маршрутизируется обычными правилами (так задумано для
// MITM), а нога обязана уходить в proxy безусловно — иначе она вернулась бы в
// реле и соединение закольцевалось.
//
// Он же служит проберу половиной «через узел»: тип mixed отвечает и на SOCKS5,
// и на HTTP CONNECT.
const SmartRaceInboundPort = 18131

// SmartRelayPort — порт самого реле. Сюда смотрит аутбаунд smart-relay.
const SmartRelayPort = 18132

// UpdateInboundPort — loopback-инбаунд для встроенного обновления приложения.
// Как и update-in на ПК, отправляет запросы на GitHub/релизы через активный
// VPN-узел независимо от режима маршрутизации, так как процесс самого
// приложения исключён из VPN через addDisallowedApplication.
const UpdateInboundPort = 18133

const updateInboundTag = "update-in"

// smartRelayOutboundTag — аутбаунд, в который уходит всё неизвестное. Назван
// константой, потому что упоминается в двух далёких местах: сборке конфига и
// кил-свитче, где его обязательно надо гасить вместе с proxy и direct.
const smartRelayOutboundTag = "smart-relay"

// mobileTunIPv4 is the TUN interface prefix every mobile config is built with.
// A /29 leaves room for two hosts besides the TUN address: the core claims the
// first one (.2) as its DNS hijack address, browserAdBlockProxyHost takes the
// next. A /30 held only one, so the two collided — see browserAdBlockProxyHost.
const mobileTunIPv4 = "172.19.0.1/29"

// browserAdBlockProxyHost is the address Kotlin points VpnService's system HTTP
// proxy at (VpnService.Builder.setHttpProxy), and the destination the engine
// rewrites to the MITM's real loopback listener.
//
// It deliberately is NOT 127.0.0.1. A loopback CONNECT never enters the TUN, so
// sing-box sees the browser's traffic arrive on a loopback socket whose owner
// Android refuses to resolve (getConnectionOwnerUid returns INVALID_UID for
// loopback, and /proc/net/tcp is SELinux-denied to untrusted_app) — which is
// why per-app rules could not match browser traffic while the MITM was on.
//
// Routed through the TUN instead, the first hop is an ordinary connection with
// a resolvable owner: package_name rules match, and a blocked app is rejected
// before its bytes ever reach the MITM. The address must stay inside
// mobileTunIPv4 but must not be the TUN address itself — the kernel answers its
// own address locally, which would put us straight back on loopback.
//
// It must also stay off the TUN's DNS address (the one right after the TUN
// address, which libbox hands Android as the tunnel's resolver). The core reads
// EVERY TCP connection addressed there as DNS, by address alone, before route
// rules run — a browser CONNECT landing there is parsed as a DNS message length
// and hangs. That is why this is .3 and not .2.
const browserAdBlockProxyHost = "172.19.0.3"

// defaultBrowserAdBlockPort mirrors Kotlin's BROWSER_ADBLOCK_PORT. Kotlin sends
// the live value in BuildOptions.BrowserAdBlockPort; this is the fallback for a
// caller that omits it (an APK built against an older wrapper), because a
// redirect rule pointing at port 0 would silently swallow browser traffic.
const defaultBrowserAdBlockPort = 8130

// learnRealityMLKEM — переменная, чтобы тест сборки конфига не ходил в сеть.
var learnRealityMLKEM = proxy.LearnRealityMLKEMForConnect

// BrowserAdBlockProxyHost is the host Kotlin must hand to
// ProxyInfo.buildDirectProxy. Exported as a function so the address stays owned
// by the side that also owns the TUN prefix it has to live in.
func BrowserAdBlockProxyHost() string { return browserAdBlockProxyHost }

// Version returns the wrapper version. Bump on every breaking change to
// the Kotlin-facing API.
func Version() string {
	return "0.3.0-engine-batch"
}

// PingResult is the JSON-encoded reply from Ping. Mirrors the desktop's
// PingResultDTO so callers can build a uniform display.
//
//	Reachable=true  + LatencyMs=N  → "N ms"
//	Reachable=true  + LatencyMs=-1 → "Online" (UDP, no echo)
//	Reachable=false                → reason carries the failure kind
//
// Reason values: "timeout", "connection_refused", "network_unreachable",
// "no_route_to_host", "connection_closed", "error".
//
// CheckType is "tcp", "udp", "tcp_fallback" (Hysteria2 fallback path),
// "quic_handshake", "wg_handshake" (keyed WireGuard/AmneziaWG Noise probe) or
// "wg_liveness" (the keyless fallback used while a tunnel is up — see
// SetTunnelActive).
type PingResult struct {
	Reachable bool   `json:"reachable"`
	LatencyMs int64  `json:"latencyMs"`
	Reason    string `json:"reason,omitempty"`
	CheckType string `json:"checkType,omitempty"`
}

// DeepLinkResult is the JSON-encoded reply from DecodeDeepLink.
//
//	Plain    — the decrypted payload. Either a single line (http(s) URL
//	           or a single proxy URI) that the UI hands off to the
//	           normal subscription/profile import pipeline, or a
//	           multi-line text body to be parsed line-by-line.
//	Source   — provenance tag for UI affordances. "rvsub" when the URL
//	           used the resultv://rvsub/<...> path (forces impVPN logo);
//	           "" for everything else.
type DeepLinkResult struct {
	Plain  string `json:"plain"`
	Source string `json:"source,omitempty"`
}

// DecodeDeepLink unwraps a resultv:// (or resultv:) URL into a
// subscription payload that Kotlin can hand off to the standard import
// path. Returns JSON-encoded DeepLinkResult; on error the Go-side error
// is propagated as-is.
//
// See internal/proxy/deeplink.go for the supported URL shapes.
func DecodeDeepLink(rawURL string) (string, error) {
	plain, err := proxy.DecodeDeepLink(rawURL)
	if err != nil {
		return "", err
	}
	source := ""
	if proxy.DeepLinkUsesRvsubPath(rawURL) {
		source = "rvsub"
	}
	res := DeepLinkResult{Plain: plain, Source: source}
	b, err := json.Marshal(res)
	if err != nil {
		return "", fmt.Errorf("marshaling deep link result: %w", err)
	}
	return string(b), nil
}

// IsDeepLink reports whether the URL uses the resultv:// scheme. Cheap
// pre-check before calling DecodeDeepLink.
func IsDeepLink(rawURL string) bool {
	return proxy.IsDeepLink(rawURL)
}

// tunnelActive mirrors the Android VpnService lifecycle: true from the moment
// a connect starts until the tunnel is torn down. Kotlin keeps it in sync via
// SetTunnelActive; nothing else writes it.
var tunnelActive atomic.Bool

// SetTunnelActive tells the bindings whether the VPN tunnel is currently up.
//
// It gates the keyed WireGuard/AmneziaWG handshake probe used by PingEntry.
// That probe speaks Noise with the profile's OWN private key, so to the server
// it is indistinguishable from the live tunnel — the same peer, sharing one
// handshake slot. Running it against a connected server:
//
//   - hijacks the peer's endpoint (wireguard-go re-points a peer to the source
//     address of any authenticated handshake, and the probe's socket is a
//     throwaway ephemeral port that closes immediately), so the tunnel keeps
//     sending but stops receiving;
//   - trips the HandshakeInitationRate flood guard, silently dropping whichever
//     initiation lands second;
//   - overwrites the peer's handshake state and replay timestamp, which can
//     reject the tunnel's own initiation outright.
//
// Must be called on every connect and disconnect. Defaults to false so a
// process that never connects still gets real handshake RTTs.
func SetTunnelActive(active bool) {
	tunnelActive.Store(active)
	setTLSCertificateSessionActive(active)
	// The auto sweep runs its own WireGuard probe and needs the same rule: no
	// keyed handshake against a server whose session we are currently using.
	proxy.SetAutoKeyedWGProbe(!active)
	if !active {
		// Return Go heap pages promptly on disconnect so low-RAM Android TV
		// boxes and phones don't kill the background process.
		go debug.FreeOSMemory()
	}
}

// keyedWGProbeAllowed reports whether PingEntry may use the keyed handshake
// probe rather than the keyless liveness fallback.
func keyedWGProbeAllowed() bool {
	return !tunnelActive.Load()
}

// UnsupportedAWGKnobs reports which AmneziaWG parameters in a profile's
// marshaled ProxyEntry the engine has to drop, as a comma-separated list
// ("j1,j2,itime"). Empty when there is nothing to report.
//
// Only the junk-packet knobs are left. No wireguard-go fork ever implemented
// J1-J3 / Itime, and sing-box-extended 2.6.1 removed the matching option fields
// in response, so they have nowhere to go on either side — and emitting one now
// fails the whole config through DisallowUnknownFields, not just the endpoint.
// See unsupportedAmneziaKnobs.
//
// The AmneziaWG 3.0 knobs used to be listed here too, back when the fork
// implemented them but the core could not express them. 2.6.1 closed that gap,
// so they are passed through to the tunnel now and are no longer reported.
//
// Kotlin calls this on connect so the user is told the server asked for
// obfuscation the engine can't provide, instead of silently getting a weaker
// tunnel.
func UnsupportedAWGKnobs(entryJSON string) string {
	return proxy.UnsupportedAmneziaKnobs(entryJSON)
}

// Ping probes a proxy server with a protocol-appropriate check and
// returns the result as a JSON-encoded PingResult. proxyType is the
// uppercase tag from ProxyEntry.Type ("VLESS", "HYSTERIA2", "WIREGUARD",
// "AMNEZIAWG", …); empty string falls back to plain TCP connect.
//
// This is the binding Kotlin uses to drive ServerRow's latency reading
// and "sort by ping" without needing a long-lived libbox connection.
func Ping(ip string, port int, proxyType string) (string, error) {
	if strings.TrimSpace(ip) == "" {
		return "", fmt.Errorf("ping: ip is empty")
	}
	if port <= 0 || port > 65535 {
		return "", fmt.Errorf("ping: port %d out of range", port)
	}

	ptUpper := strings.ToUpper(strings.TrimSpace(proxyType))
	var (
		latency   int64
		reachable bool
		reason    string
		checkType string
	)
	switch ptUpper {
	case "HYSTERIA2":
		latency, reachable, reason, checkType = proxy.PingHysteria2QUIC(ip, port, proxy.Hysteria2QUICOptions{})
	case "WIREGUARD", "AMNEZIAWG":
		latency, reachable, reason = proxy.PingWireGuard(ip, port)
		checkType = "udp"
	default:
		latency, reachable, reason = proxy.PingProxy(ip, port)
		checkType = "tcp"
	}

	res := PingResult{
		Reachable: reachable,
		LatencyMs: latency,
		Reason:    reason,
		CheckType: checkType,
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "", fmt.Errorf("marshaling ping result: %w", err)
	}
	return string(b), nil
}

// PingOptions is what the user asked the ping to measure, as it crosses JNI.
// The keys match config.AppSettings so Kotlin and the desktop store the same
// three settings under the same names.
type PingOptions struct {
	Type       string `json:"pingType,omitempty"`
	TestURL    string `json:"pingTestUrl,omitempty"`
	TimeoutSec int    `json:"pingTimeoutSec,omitempty"`
}

// decodePingOptions reads the options JSON, degrading to the defaults on
// anything unreadable. An empty string is the ordinary case, not an error: it
// means "auto, default URL, three seconds", which is what every install had
// before the setting existed.
func decodePingOptions(optionsJSON string) proxy.PingOptions {
	var raw PingOptions
	if s := strings.TrimSpace(optionsJSON); s != "" {
		_ = json.Unmarshal([]byte(s), &raw)
	}
	settings := config.AppSettings{
		PingType:       raw.Type,
		PingTestURL:    raw.TestURL,
		PingTimeoutSec: raw.TimeoutSec,
	}
	return proxy.PingOptions{
		Type:    settings.EffectivePingType(),
		TestURL: settings.EffectivePingTestURL(),
		Timeout: settings.EffectivePingTimeout(),
	}
}

// PingEntry probes a proxy using the full marshaled config.ProxyEntry instead
// of bare (ip, port, type). The entry is required for WireGuard / AmneziaWG,
// whose latency can only be measured with a real handshake (needs the private
// and peer keys plus any obfuscation knobs in Extra), and for the http_* ping
// types, which have to build a real outbound.
//
// optionsJSON carries the user's ping settings (type, test URL, timeout); an
// empty string means the defaults. The keyed WireGuard probe is still gated by
// the tunnel state, which only this side knows.
//
// Returns the same JSON-encoded PingResult as Ping. reason is always populated
// on failure so the UI can render "Timeout"/"No ICMP"/… instead of an endless
// spinner.
func PingEntry(entryJSON string, optionsJSON string) (string, error) {
	opts := decodePingOptions(optionsJSON)
	var parsed config.ProxyEntry
	if err := json.Unmarshal([]byte(entryJSON), &parsed); err == nil {
		if endpoints := proxy.RelayEntriesFromEntry(parsed); len(endpoints) >= 2 {
			res, _, _ := pingRelayPairMobile(endpoints, opts)
			b, err := json.Marshal(res)
			if err != nil {
				return "", fmt.Errorf("marshaling ping result: %w", err)
			}
			return string(b), nil
		}
	}
	latency, reachable, reason, checkType := proxy.PingNode(
		entryJSON, opts, keyedWGProbeAllowed())
	if checkType == "" && reason == "probe_error" {
		// The dispatcher could not even read the entry — that is a caller
		// error, not a node verdict, and the binding says so.
		return "", fmt.Errorf("ping entry: unreadable entry or missing ip/port")
	}

	res := PingResult{Reachable: reachable, LatencyMs: latency, Reason: reason, CheckType: checkType}
	b, err := json.Marshal(res)
	if err != nil {
		return "", fmt.Errorf("marshaling ping result: %w", err)
	}
	return string(b), nil
}

// DetectCountry resolves a proxy server host (IP literal or hostname) to its
// lowercase ISO-3166 alpha-2 country code via the project-controlled GeoIP
// API, caching results on disk under dataDir (country.cache.json). Mirrors
// the desktop App.DetectCountry flow so the Android UI can show server flags
// for entries whose name/host carries no country hint.
//
// Returns an error for private/loopback hosts (caller should skip those) and
// when the API is unreachable; callers treat an error as "no flag".
func DetectCountry(host, dataDir string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", fmt.Errorf("detect country: host is empty")
	}
	if isPrivateOrLoopbackHost(host) {
		return "", fmt.Errorf("detect country: %q is private/loopback", host)
	}
	cc := proxy.NewCountryClient(dataDir)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return cc.LookupCountryByIP(ctx, host)
}

// isPrivateOrLoopbackHost reports whether a host is a non-routable address
// the country API can't resolve (RFC1918, loopback, link-local, localhost).
// Hostnames that aren't IP literals are treated as routable.
func isPrivateOrLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
}

// ParseProxyURI parses a single proxy URI (vless://, vmess://, ss://,
// trojan://, hy2://, wg://, awg://) and returns a JSON-serialised
// ProxyEntry. Useful for displaying parsed fields; the connection path
// uses BuildSingBoxConfig instead.
func ParseProxyURI(uri string) (string, error) {
	entry, err := proxy.ParseProxyURI(uri)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ParseProxyBlob parses a chunk of pasted text into a JSON array of
// ProxyEntry objects. It is the paste-field counterpart of FetchSubscription:
// same parser, same formats — share-links one per line, a base64 subscription
// body, an RVSUB1 ciphertext, an xray or sing-box outbound, a whole config
// with an `outbounds` array — only without the download.
//
// The Link pane used to walk pasted text line by line calling ParseProxyURI,
// which is why a JSON config pasted into it produced nothing at all: the JSON
// branch of the parser was reachable only behind a network fetch.
//
// Returns an error rather than an empty array when nothing parses, so the
// caller can tell "this is not a config" from "this config has no servers".
func ParseProxyBlob(text string) (string, error) {
	return ParseProxyBlobWithProtocol(text, false)
}

// ParseProxyBlobWithProtocol uses HTTP for addresses without a scheme when
// the HTTP(S) protocol was selected in the Add screen.
func ParseProxyBlobWithProtocol(text string, preferHTTP bool) (string, error) {
	entries, err := proxy.ParseProxyInput(text, preferHTTP)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// IsSubscriptionURL reports whether a single pasted URL should be fetched
// as a subscription instead of being imported as a proxy endpoint.
func IsSubscriptionURL(text string, preferHTTP bool) bool {
	return proxy.IsSubscriptionURL(text, preferHTTP)
}

// FetchSubscription downloads a subscription URL and parses its body
// into a JSON array of ProxyEntry objects. Handles base64-encoded,
// line-separated, and JSON subscription formats (see
// proxy.ParseSubscriptionBody).
//
// Uses the default ResultV/<ver> User-Agent. Users who need to
// impersonate another client (e.g. a panel that only returns the rich
// config to a specific UA) can override it via Settings → Subscriptions
// → User Agent — see FetchSubscriptionV3.
//
// Returns the JSON array as a string so gomobile can shuttle it across
// the JNI boundary; Kotlin re-parses with org.json.
//
// Legacy entrypoint: returns only the entry list. Use FetchSubscriptionV2
// to also receive Subscription-Userinfo / Profile-Title metadata.
func FetchSubscription(subURL, dataDir string) (string, error) {
	out, err := fetchSubscription(subURL, dataDir, SubscriptionFetchOptions{})
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(out.Entries)
	if err != nil {
		return "", fmt.Errorf("marshaling: %w", err)
	}
	return string(data), nil
}

// SubscriptionResponse is the JSON shape returned by FetchSubscriptionV2.
// Mirrors the desktop's Subscription model: parsed entries + the
// SIP008-style metadata headers the panel exposed.
//
// SupportURL is the panel-supplied `Support-Url` header, surfaced by the
// mobile edit sheet's Links section. Empty when the panel doesn't ship one.
type SubscriptionResponse struct {
	Entries    json.RawMessage `json:"entries"`
	UserInfo   string          `json:"userInfo,omitempty"` // "upload=…; download=…; total=…; expire=…"
	Title      string          `json:"title,omitempty"`
	SupportURL string          `json:"supportUrl,omitempty"`
	// Routing is the provider's own routing folded into ONE profile, as JSON,
	// or empty when it declared none. Kotlin only has to stamp its own
	// subscription id on it and merge. Go handles the Routing and
	// Routing-Lists headers and rules embedded in the response body.
	Routing string `json:"routing,omitempty"`
}

// FetchSubscriptionV2 returns the entries together with subscription
// metadata. Kotlin parses the outer JSON to extract `userInfo` (used by
// the new traffic/expiry surface) and `title` (default subscription name
// when the user hasn't typed one).
func FetchSubscriptionV2(subURL, dataDir string) (string, error) {
	return FetchSubscriptionV3(subURL, dataDir, "")
}

// SubscriptionFetchOptions carries Settings-driven knobs for the
// subscription fetch path. Encoded as JSON so gomobile can shuttle the
// payload across the JNI boundary (struct binding isn't supported).
//
// All fields are optional — empty / zero values fall back to the same
// defaults FetchSubscriptionV2 uses.
type SubscriptionFetchOptions struct {
	// UserAgent overrides the default ResultV/<ver> UA.
	UserAgent string `json:"userAgent,omitempty"`
	// SendHWID controls the x-hwid header. Pointer so the absence of the
	// field defaults to true (matches desktop EffectiveSubscriptionSendHWID).
	SendHWID *bool `json:"sendHwid,omitempty"`
	// DeviceOS / OSVersion / Model fill the x-device-os / x-ver-os /
	// x-device-model headers that Happ / Remnawave panels read for the
	// device-list / HWID-limit UI. Empty means "don't send".
	DeviceOS  string `json:"deviceOs,omitempty"`
	OSVersion string `json:"osVersion,omitempty"`
	Model     string `json:"model,omitempty"`
	// HWID is a stable OS-level device identifier (Android:
	// Settings.Secure.ANDROID_ID) the caller supplies as the x-hwid source.
	// Unlike the dataDir fallback file, it survives app reinstalls — without
	// it every reinstall mints a fresh random fingerprint and the panel
	// registers a duplicate device, burning the provider's HWID-limit slots.
	// Empty falls back to config.StableHardwareID(dataDir).
	HWID string `json:"hwid,omitempty"`
	// Preview allows provider notices even when there are no connectable entries.
	Preview bool `json:"preview,omitempty"`
}

// FetchSubscriptionV3 is the options-aware variant of V2. Kotlin should
// build the options JSON from SettingsRepository state so user-configured
// UA / HWID / device-tag preferences flow through to the fetcher.
//
// Empty / malformed [optionsJson] falls back to the V2 defaults.
func FetchSubscriptionV3(subURL, dataDir, optionsJson string) (string, error) {
	opts := decodeSubscriptionFetchOptions(optionsJson)
	out, err := fetchSubscription(subURL, dataDir, opts)
	if err != nil {
		return "", err
	}
	entries, err := json.Marshal(out.Entries)
	if err != nil {
		return "", fmt.Errorf("marshaling entries: %w", err)
	}
	resp := SubscriptionResponse{
		Entries:    entries,
		UserInfo:   out.UserInfo,
		Title:      out.Title,
		SupportURL: out.SupportURL,
		Routing:    out.Routing,
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return "", fmt.Errorf("marshaling response: %w", err)
	}
	return string(data), nil
}

func decodeSubscriptionFetchOptions(optionsJson string) SubscriptionFetchOptions {
	var o SubscriptionFetchOptions
	if strings.TrimSpace(optionsJson) == "" {
		return o
	}
	if err := json.Unmarshal([]byte(optionsJson), &o); err != nil {
		return SubscriptionFetchOptions{}
	}
	return o
}

// fetchSubscription is the shared fetch path used by V1/V2/V3. Returns
// parsed entries + the metadata captured from the HTTP response (userinfo,
// title, support URL).
func fetchSubscription(subURL, dataDir string, opts SubscriptionFetchOptions) (subscriptionResult, error) {
	subURL = strings.TrimSpace(subURL)
	if subURL == "" {
		return subscriptionResult{}, fmt.Errorf("subscription URL is empty")
	}

	sendHWID := true
	if opts.SendHWID != nil {
		sendHWID = *opts.SendHWID
	}
	hwid := ""
	if sendHWID {
		// Prefer the caller-supplied stable OS identifier (mobile passes
		// Android's ANDROID_ID) so the fingerprint survives reinstalls. Only
		// fall back to the dataDir-derived id when none was provided — that
		// file is wiped on reinstall and would mint a duplicate device.
		if src := strings.TrimSpace(opts.HWID); src != "" {
			hwid = config.HashHWIDSource(src)
		} else if h, err := config.StableHardwareID(dataDir); err == nil {
			hwid = h
		}
		// HWID isn't strictly required — some panels just won't gate the
		// real config without it. Continue and let the fetch decide.
	}

	// User-Agent: Settings override (Subscriptions → User Agent) wins,
	// otherwise match desktop's `ResultV/<ver>` so panels that gate on
	// the string see the same identity across platforms. No more Happ/1.0
	// fallback — users who need to impersonate Happ can do so explicitly
	// via the UA override.
	userAgent := strings.TrimSpace(opts.UserAgent)
	if userAgent == "" {
		userAgent = "ResultV/3.1.1"
	}
	headers := subscriptionDeviceHeaders(opts)
	primaryRes, primaryErr := fetchSubscriptionWithUA(subURL, userAgent, hwid, headers, opts.Preview)

	if primaryErr != nil {
		alt := impioAlternateSubscriptionURL(subURL)
		if alt == "" || errors.Is(primaryErr, errHWIDRequired) || errors.Is(primaryErr, errHWIDLimit) {
			return subscriptionResult{}, primaryErr
		}
		var retryErr error
		primaryRes, retryErr = fetchSubscriptionWithUA(alt, userAgent, hwid, headers, opts.Preview)
		if retryErr != nil {
			return subscriptionResult{}, primaryErr
		}
	}
	entries := primaryRes.Entries
	rawCount := len(entries)
	// Saving or refreshing a subscription requires a connectable entry.
	hasReal := false
	for _, e := range entries {
		if !strings.EqualFold(strings.TrimSpace(e.Type), "SECTION") {
			hasReal = true
			break
		}
	}
	if !hasReal && (!opts.Preview || len(entries) == 0) {
		return subscriptionResult{}, fmt.Errorf(
			"no valid proxies in subscription (parsed=%d, all sections, diag=%s)",
			rawCount, primaryRes.Diag,
		)
	}

	// Mobile keeps members inline on their AUTO row.
	visible := buildAutoAwareEntries(entries)

	// Маршрутизация провайдера сворачивается в один профиль здесь, а не на
	// стороне Kotlin: разбор обоих каналов уже написан на Go, и вторая его
	// копия разъехалась бы с первой.
	//
	// subID пустой не по забывчивости: идентификатор подписки знает только
	// Kotlin — он же его и проставит перед слиянием. Подделывать его здесь
	// нечем, а чужой id сломал бы поиск профиля при следующей синхронизации.
	routing := ""
	if p, ok := proxy.BuildSubscriptionRoutingProfile(
		"", primaryRes.Title, false, primaryRes.RoutingProfileHeader, primaryRes.RoutingListsHeader, primaryRes.Body,
	); ok {
		if blob, merr := json.Marshal(p); merr == nil {
			routing = string(blob)
		}
	}

	return subscriptionResult{
		Entries:    visible,
		UserInfo:   primaryRes.UserInfo,
		Title:      primaryRes.Title,
		SupportURL: primaryRes.SupportURL,
		Routing:    routing,
	}, nil
}

type subscriptionResult struct {
	Entries    []config.ProxyEntry
	UserInfo   string
	Title      string
	SupportURL string
	Routing    string
}

// Each AUTO row replaces its first member in the provider's original order.
// A standalone server may share both its address and name with a pool member.
func buildAutoAwareEntries(entries []config.ProxyEntry) []config.ProxyEntry {
	if len(entries) <= 1 {
		return entries
	}

	groups, individuals, _ := proxy.SplitAutoEntries(entries)
	if len(groups) > 0 {
		// SplitAutoEntries groups by declared pool or, for plain links, by
		// display name. Android profile IDs are assigned only after import.
		type memberKey struct{ group, name string }
		pool := make(map[memberKey]int, len(entries)-len(individuals))
		for i, g := range groups {
			for _, m := range g.Members {
				pool[memberKey{m.AutoGroup, m.Name}] = i
			}
		}
		out := make([]config.ProxyEntry, 0, len(groups)+len(individuals))
		emitted := make([]bool, len(groups))
		for _, e := range entries {
			i, member := pool[memberKey{e.AutoGroup, e.Name}]
			if !member {
				out = append(out, e)
			} else if !emitted[i] {
				if proxy.IsRelayFailoverGroup(groups[i]) {
					out = append(out, proxy.BuildRelayPairEntry(groups[i], "", "", ""))
				} else {
					out = append(out, autoEntry(groups[i].Name, groups[i].Members))
				}
				emitted[i] = true
			}
		}
		return out
	}

	if sharedName, ok := proxy.ExtractAutoGroupName(entries); ok {
		return []config.ProxyEntry{autoEntry(sharedName, entries)}
	}

	return entries
}

func autoEntry(name string, members []config.ProxyEntry) config.ProxyEntry {
	country := proxy.CountryFromDisplayName(name)
	// The plain-link heuristic strips flags from the shared name. Restore
	// the flag only if all the members advertise the same country.
	if country == "" && len(members) > 0 {
		country = proxy.CountryFromDisplayName(members[0].Name)
		for _, m := range members[1:] {
			if country == "" || proxy.CountryFromDisplayName(m.Name) != country {
				country = ""
				break
			}
		}
	}
	return config.ProxyEntry{Name: name, Type: "AUTO", Country: country, Extra: marshalAutoMembers(members)}
}

func marshalAutoMembers(members []config.ProxyEntry) json.RawMessage {
	data, err := json.Marshal(map[string]interface{}{"members": members})
	if err != nil {
		return json.RawMessage(`{"members":[]}`)
	}
	return data
}

// subscriptionFetchResult bundles the parsed entries with the
// metadata headers we surface to the UI (subscription-userinfo for
// traffic quota, profile-title for default subscription name, support-url
// for the per-sub help link in the edit sheet).
type subscriptionFetchResult struct {
	Entries              []config.ProxyEntry
	UserInfo             string
	Title                string
	SupportURL           string
	Diag                 string
	RoutingProfileHeader string
	RoutingListsHeader   string
	Body                 string
}

// subscriptionDeviceHeaders pulls the user-tag headers out of the fetch
// options. Mirrors the desktop trio (x-device-os / x-ver-os /
// x-device-model) — panels read these for the device-list UI and (in
// some Remnawave deployments) the HWID-limit decision.
func subscriptionDeviceHeaders(opts SubscriptionFetchOptions) map[string]string {
	out := map[string]string{}
	if s := strings.TrimSpace(opts.DeviceOS); s != "" {
		out["x-device-os"] = s
	}
	if s := strings.TrimSpace(opts.OSVersion); s != "" {
		out["x-ver-os"] = s
	}
	if s := strings.TrimSpace(opts.Model); s != "" {
		out["x-device-model"] = s
	}
	return out
}

var (
	errHWIDRequired = errors.New("subscription_hwid_required")
	errHWIDLimit    = errors.New("subscription_hwid_limit_reached")
)

// fetchSubscriptionWithUA returns the parsed result + diag string for
// telemetry. diag is a short human-readable summary used when the
// caller wants to surface why a fetch produced zero usable entries.
func fetchSubscriptionWithUA(subURL, userAgent, hwid string, extraHeaders map[string]string, allowNotices bool) (subscriptionFetchResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subURL, nil)
	if err != nil {
		return subscriptionFetchResult{}, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	if hwid != "" {
		req.Header.Set("x-hwid", hwid)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return subscriptionFetchResult{}, fmt.Errorf("fetching subscription: %w", err)
	}
	defer resp.Body.Close()

	// A successful HTTP response can contain provider notices about a device refusal.
	var hwidError error
	if strings.EqualFold(resp.Header.Get("X-Hwid-Not-Supported"), "true") {
		hwidError = errHWIDRequired
	} else if strings.EqualFold(resp.Header.Get("X-Hwid-Max-Devices-Reached"), "true") {
		hwidError = errHWIDLimit
	}
	if hwidError != nil && (!allowNotices || resp.StatusCode != http.StatusOK) {
		return subscriptionFetchResult{}, hwidError
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		errPreview := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(string(errBody)), "\n", " "), "\r", "")
		if errPreview == "" {
			return subscriptionFetchResult{}, fmt.Errorf("subscription returned HTTP %d", resp.StatusCode)
		}
		return subscriptionFetchResult{}, fmt.Errorf("subscription returned HTTP %d: %s", resp.StatusCode, errPreview)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return subscriptionFetchResult{}, fmt.Errorf("reading body: %w", err)
	}

	entries, err := proxy.ParseSubscriptionBody(string(body))
	diag := fmt.Sprintf("ua=%q bytes=%d parsed=%d", userAgent, len(body), len(entries))
	if err != nil {
		if hwidError != nil {
			return subscriptionFetchResult{}, hwidError
		}
		return subscriptionFetchResult{Diag: diag}, fmt.Errorf("parsing subscription (%s): %w", diag, err)
	}
	// Normalize placeholder addresses before deciding what the preview can show.
	entries = proxy.FinalizeSubscriptionEntries(entries)
	// SIP008 / clash convention: traffic quota and expiry come in via
	// `Subscription-Userinfo`, friendly name in `Profile-Title`,
	// per-sub help link in `Support-Url`. All optional — providers that
	// don't set them get empty strings here and the UI hides the
	// corresponding affordance instead of falling back to a hardcoded value.
	result := subscriptionFetchResult{
		Entries:    entries,
		UserInfo:   resp.Header.Get("Subscription-Userinfo"),
		Title:      resp.Header.Get("Profile-Title"),
		SupportURL: strings.TrimSpace(resp.Header.Get("Support-Url")),
		Diag:       diag,
	}
	if hwidError != nil {
		result.Entries = slices.DeleteFunc(entries, func(entry config.ProxyEntry) bool { return entry.Type != "SECTION" })
		if len(result.Entries) == 0 {
			return subscriptionFetchResult{}, hwidError
		}
		return result, nil
	}
	result.RoutingProfileHeader = resp.Header.Get("Routing")
	result.RoutingListsHeader = resp.Header.Get("Routing-Lists")
	result.Body = string(body)
	return result, nil
}

// Old and new impio links disagree about /json. Try the other form only
// after the supplied URL fails, keeping the query and escaped path intact.
func impioAlternateSubscriptionURL(subURL string) string {
	u, err := url.Parse(subURL)
	if err != nil || !strings.EqualFold(u.Host, "my.impio.space") {
		return ""
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	if strings.HasSuffix(path, "/json") {
		path = strings.TrimSuffix(path, "/json")
	} else {
		path += "/json"
	}
	u.RawPath = path
	u.Path, _ = url.PathUnescape(path)
	return u.String()
}

// BuildOptions controls optional knobs on the mobile config builder.
// Mirrors the user-facing Settings: DNS preset, IPv6 dual-stack,
// bypass-LAN, log verbosity.
//
// gomobile cannot bind structs across the JNI boundary, so callers
// stringify their options as JSON and pass via the V2 entry point.
type BuildOptions struct {
	Socks5Exit      *config.Socks5ExitConfig `json:"socks5Exit,omitempty"`
	DNSServers      string                   `json:"dnsServers"`
	ExcludedDomains string                   `json:"excludedDomains"`
	IPv6            bool                     `json:"ipv6"`
	BypassLAN       bool                     `json:"bypassLAN"`
	LogLevel        string                   `json:"logLevel"`
	// SmartMode enables Antizapret-style routing: only listed domains
	// go through the proxy; everything else (foreign sites, LAN, system
	// traffic) stays direct. The list is fetched by Mobile.FetchSmartList
	// and passed back via SmartBlockedDomains as a `\n`-separated string
	// (gomobile can't bind []string across JNI cleanly).
	SmartMode               bool   `json:"smartMode"`
	SmartBlockedDomainsList string `json:"smartBlockedDomainsList,omitempty"`
	// AdBlock enables DNS+route reject of ad/tracker domains via sing-box
	// rule_set (see internal/proxy/adblock_rules.go). Lists are cached by
	// FetchAdBlockLists; a missing list falls back to remote download and
	// degrades to "no blocking" rather than breaking the connection.
	AdBlock bool `json:"adblock,omitempty"`
	// BrowserAdBlock is the MITM browser ad-blocker toggle. When on, the
	// engine config exposes a loopback SOCKS inbound (BrowserAdBlockSocksPort)
	// so the in-process MITM proxy can send its upstream traffic back through
	// the tunnel — the app's own process is excluded from the VPN, so a direct
	// dial from the MITM proxy would bypass the tunnel and break RKN-blocked
	// sites in the browser. Kotlin sets this from the same SettingsRepository
	// flag that gates StartFilterProxy / setHttpProxy.
	BrowserAdBlock bool `json:"browserAdBlock,omitempty"`
	// BrowserAdBlockPort is the port the MITM proxy listens on (Kotlin's
	// BROWSER_ADBLOCK_PORT, the same value it passes to StartFilterProxy).
	// The engine needs it to build the redirect rule that sends browser
	// traffic from browserAdBlockProxyHost into the MITM. Zero means
	// defaultBrowserAdBlockPort.
	BrowserAdBlockPort int `json:"browserAdBlockPort,omitempty"`
	// BrowserAdBlockApps is the comma-separated allowlist of user-CA-compatible
	// browser packages eligible for MITM interception. Only these packages are
	// redirected to BrowserAdBlockPort; every other app honoring
	// VpnService.setHttpProxy goes to a non-MITM passthrough inbound. Empty
	// degrades safely to passthrough-only so native apps never get MITMed.
	BrowserAdBlockApps string `json:"browserAdBlockApps,omitempty"`
	// AdaptiveSmart включает обучение: всё, о чём вердикта ещё нет, уходит в
	// loopback-реле, где прямой путь разыгрывается против туннеля, а исход
	// запоминается. Работает только вместе со SmartMode — в Global весь
	// трафик и так в туннеле, и разыгрывать нечего.
	//
	// Kotlin обязан поднять реле (Mobile.StartAdaptiveSmart) на том же флаге:
	// конфиг с аутбаундом, за которым никто не слушает, глушит весь трафик,
	// не покрытый другими правилами.
	AdaptiveSmart bool `json:"adaptiveSmart,omitempty"`
	// AdaptiveSmartMemoryOnly не даёт выученному пережить перезапуск. Пустой
	// скелет rule-set всё равно пишется: без файла по пути ядро не стартует.
	AdaptiveSmartMemoryOnly bool `json:"adaptiveSmartMemoryOnly,omitempty"`
	// KillSwitchArmed wraps the proxy outbound in a single-member urltest
	// group ("ks-test") and points route.final at it so the Android
	// KillSwitchWatchdog can health-probe the proxy from inside the engine.
	// Pure monitoring — split/exclusion routing is preserved.
	KillSwitchArmed bool `json:"killSwitchArmed,omitempty"`
	// KillSwitchPanic (implies armed) is the engaged state: route.final and
	// every user rule route to "block" so no app traffic escapes while the
	// proxy is down. The urltest group still probes the proxy (its dial is a
	// protected socket, unaffected by route.final), so recovery is detectable.
	KillSwitchPanic bool `json:"killSwitchPanic,omitempty"`
	// Per-app / per-domain rule lists, comma-separated (gomobile can't bind
	// []string across JNI). IntoVpn* are Smart-mode only; Blocked* apply in
	// both modes. The "out of VPN" app list never arrives here — it's applied
	// by VpnService.Builder.addDisallowedApplication on the Kotlin side, so
	// those apps never enter the TUN at all.
	BidirectionalRules bool   `json:"bidirectionalRules,omitempty"`
	IntoVpnDomains     string `json:"intoVpnDomains,omitempty"`
	BlockedDomains     string `json:"blockedDomains,omitempty"`
	IntoVpnApps        string `json:"intoVpnApps,omitempty"`
	BlockedApps        string `json:"blockedApps,omitempty"`

	// RoutingProfileID names the active routing profile. The engine looks up
	// its compiled rule-sets on disk by this id; the rules themselves never
	// cross JNI. A profile can carry 20 000 tokens — shipping those on every
	// connect is the mistake the Smart list already had to undo (see
	// SmartBlockedDomainsList above).
	//
	// Empty means no profile. Ignored in Smart mode: there the client works out
	// routing itself, and a profile would be pulling against it. That gate
	// lives in applyRoutingProfile rather than in Kotlin, so it is one place
	// covered by a test.
	RoutingProfileID string `json:"routingProfileId,omitempty"`
	// RoutingOrder is the active profile's RouteOrder, e.g.
	// "block-proxy-direct". Anything that is not a permutation of the three
	// actions falls back to DefaultRoutingOrder rather than being guessed at:
	// the order decides which rule wins when several match.
	RoutingOrder string `json:"routingOrder,omitempty"`
	// EnableUpdateInbound exposes a loopback mixed inbound (UpdateInboundPort)
	// whose traffic always routes through the VPN node, matching desktop's
	// update-in inbound for GitHub release checks and APK downloads.
	EnableUpdateInbound bool `json:"enableUpdateInbound,omitempty"`
}

// BuildSingBoxConfig converts a proxy URI directly into a sing-box JSON
// config suitable for libbox.CommandServer.StartOrReloadService on
// Android. The TUN inbound is left in auto_route mode so libbox calls
// the platform-side OpenTun() callback (which the VpnService implements).
//
// dataDir must be a writable, app-private path — typically
// context.filesDir on Android — used by sing-box for its cache_file.
//
// dnsServers is a comma-separated list ("8.8.8.8,1.1.1.1"); pass "" for
// built-in defaults.
//
// excludedDomains is a comma-separated list of host patterns that should
// bypass the proxy (route via `direct`). Patterns starting with `*.`
// become domain_suffix matches (`*.ru` → `.ru`); bare hostnames
// (`yandex.ru`) become exact domain matches. Pass "" for none.
//
// Legacy entrypoint — toggles default to IPv4-only, no bypass-LAN,
// info-level logging. Use BuildSingBoxConfigV2 to pass the new flags.
func BuildSingBoxConfig(uri string, dataDir string, dnsServers string, excludedDomains string) (string, error) {
	return BuildSingBoxConfigV2(uri, dataDir, encodeOptions(BuildOptions{
		DNSServers:      dnsServers,
		ExcludedDomains: excludedDomains,
	}))
}

// BuildSingBoxConfigFromEntry is the entry-based counterpart used by
// subscription imports, where entries arrive as parsed ProxyEntry JSON
// (no source URI to round-trip through). entryJson is the same JSON that
// FetchSubscription puts in its result array.
//
// AUTO envelopes (Type=="AUTO" with Extra.members) are unwrapped to the
// first member; sing-box can't multiplex these natively in our PoC
// pipeline, and a latency-driven probe will live in Connect later.
//
// See BuildSingBoxConfig for excludedDomains semantics.
func BuildSingBoxConfigFromEntry(entryJson, dataDir, dnsServers, excludedDomains string) (string, error) {
	return BuildSingBoxConfigFromEntryV2(entryJson, dataDir, encodeOptions(BuildOptions{
		DNSServers:      dnsServers,
		ExcludedDomains: excludedDomains,
	}))
}

// BuildSingBoxConfigV2 is the JSON-options variant. Pass `optionsJson`
// as a stringified BuildOptions ({"dnsServers":"...","ipv6":true,...}).
// Empty / malformed JSON falls back to all-defaults.
func BuildSingBoxConfigV2(uri, dataDir, optionsJson string) (string, error) {
	entry, err := proxy.ParseProxyURI(uri)
	if err != nil {
		return "", fmt.Errorf("parsing URI: %w", err)
	}
	return buildSingBoxConfigFromEntry(entry, dataDir, decodeOptions(optionsJson))
}

// BuildSingBoxConfigFromEntryV2 is the JSON-options variant of
// BuildSingBoxConfigFromEntry.
func BuildSingBoxConfigFromEntryV2(entryJson, dataDir, optionsJson string) (string, error) {
	var entry config.ProxyEntry
	if err := json.Unmarshal([]byte(entryJson), &entry); err != nil {
		return "", fmt.Errorf("parsing entry JSON: %w", err)
	}
	if strings.EqualFold(entry.Type, "AUTO") {
		members, err := decodeAutoMembers(entry.Extra)
		if err != nil {
			return "", fmt.Errorf("auto members: %w", err)
		}
		if len(members) == 0 {
			return "", fmt.Errorf("auto profile has no members")
		}
		entry = members[0]
	} else if endpoints := proxy.RelayEntriesFromEntry(entry); len(endpoints) >= 2 {
		entry = endpoints[0]
	}
	return buildSingBoxConfigFromEntry(entry, dataDir, decodeOptions(optionsJson))
}

func encodeOptions(o BuildOptions) string {
	b, err := json.Marshal(o)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func decodeOptions(optionsJson string) BuildOptions {
	var o BuildOptions
	if strings.TrimSpace(optionsJson) == "" {
		return o
	}
	if err := json.Unmarshal([]byte(optionsJson), &o); err != nil {
		return BuildOptions{}
	}
	return o
}

// splitRuleCSV parses a comma-separated rule list, trimming and de-duplicating.
func splitRuleCSV(raw string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// splitDomainRuleCSV is splitRuleCSV plus the domain normalization the
// excluded-domain path already applies: lowercase, strip `*.` wildcards so
// `*.ru` becomes the `.ru` suffix match sing-box expects.
func splitDomainRuleCSV(raw string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		n := strings.TrimSpace(part)
		n = strings.ToLower(n)
		n = strings.TrimLeft(n, "*.")
		n = strings.TrimRight(n, "*.")
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

// buildUserRules renders the user's per-app / per-domain lists, restrictive
// first (block > proxy). Empty lists emit nothing — that is what keeps the
// connection-owner resolve off the hot path when the feature is unused, since
// sing-box only resolves the owner if some rule asks for it.
func buildUserRules(opts BuildOptions) []proxy.SBRouteRule {
	var rules []proxy.SBRouteRule
	// Туннельная нога реле — первой строкой. Она входит своим инбаундом и
	// обязана уйти в proxy безусловно: попади она под «остальное в реле»,
	// соединение закольцевалось бы на себя и страница просто не открылась бы.
	//
	// Перед правилами блокировок она стоит намеренно: исходное соединение уже
	// прошло их до того, как попало в реле, и проверять второй раз нечего.
	//
	// Прямой ноги здесь нет и быть не может: она дозванивается из процесса
	// приложения, исключённого из своего VPN, и в TUN не заходит вовсе.
	if adaptiveSmartActive(opts) {
		rules = append(rules, proxy.SBRouteRule{
			Inbound:  []string{"smart-race-in"},
			Action:   "route",
			Outbound: "proxy",
		})
	}
	if opts.EnableUpdateInbound {
		rules = append(rules, proxy.SBRouteRule{
			Inbound:  []string{updateInboundTag},
			Action:   "route",
			Outbound: "proxy",
		})
	}
	if apps := splitRuleCSV(opts.BlockedApps); len(apps) > 0 {
		rules = append(rules, proxy.SBRouteRule{Action: "reject", PackageName: apps})
	}
	if doms := splitDomainRuleCSV(opts.BlockedDomains); len(doms) > 0 {
		rules = append(rules, proxy.SBRouteRule{Action: "reject", DomainSuffix: doms})
	}
	// Browser ad-block redirects. Sit here on purpose — behind the reject
	// rules and ahead of everything else:
	//
	//   - behind the blocked lists, so a blocked app is rejected before its
	//     traffic is handed to the MITM or passthrough inbound;
	//   - ahead of the into-VPN and domain rules, because `sniff` reads the
	//     client's CONNECT and populates the hostname of the *target* site.
	//     A rule like "domain X -> proxy" would then match this hop and ship a
	//     connection addressed to browserAdBlockProxyHost off to the remote
	//     server.
	//
	// Per-app scoping: only user-CA-compatible browsers (BrowserAdBlockApps)
	// go to the MITM listener; non-browser IntoVpnApps go to a dedicated
	// non-MITM HTTP inbound routed to `proxy`, and everything else (including
	// unresolved UIDs) falls back to the general non-MITM passthrough inbound.
	rules = append(rules, buildBrowserAdBlockRedirects(opts)...)
	if opts.BidirectionalRules && !opts.KillSwitchPanic {
		for _, r := range personalSiteRules(opts) {
			if r.Outbound == "proxy" {
				rules = append(rules, proxy.QuicRejectRule(r))
			}
			rules = append(rules, r)
		}
		if apps := splitRuleCSV(opts.IntoVpnApps); len(apps) > 0 {
			appRule := proxy.SBRouteRule{Action: "route", Outbound: "proxy", PackageName: apps}
			rules = append(rules, proxy.QuicRejectRule(appRule), appRule)
		}
		if opts.BrowserAdBlock && len(nonBrowserIntoVpnApps(opts)) > 0 {
			rules = append(rules, proxy.SBRouteRule{
				Inbound:  []string{browserAdBlockVpnInboundTag},
				Action:   "route",
				Outbound: "proxy",
			})
		}
	} else if opts.SmartMode {
		if apps := splitRuleCSV(opts.IntoVpnApps); len(apps) > 0 {
			appRule := proxy.SBRouteRule{
				Action: "route", Outbound: "proxy", PackageName: apps,
			}
			rules = append(rules, proxy.QuicRejectRule(appRule), appRule)
		}
		if opts.BrowserAdBlock && len(nonBrowserIntoVpnApps(opts)) > 0 {
			rules = append(rules, proxy.SBRouteRule{
				Inbound:  []string{browserAdBlockVpnInboundTag},
				Action:   "route",
				Outbound: "proxy",
			})
		}
		if doms := splitDomainRuleCSV(opts.IntoVpnDomains); len(doms) > 0 {
			domRule := proxy.SBRouteRule{
				Action: "route", Outbound: "proxy", DomainSuffix: doms,
			}
			rules = append(rules, proxy.QuicRejectRule(domRule), domRule)
		}
	}
	return rules
}

// nonBrowserIntoVpnApps returns IntoVpnApps excluding browsers already scoped
// to the MITM proxy. Only active when IntoVpnApps itself is active (Smart mode
// or bidirectional rules, outside kill-switch panic).
func nonBrowserIntoVpnApps(opts BuildOptions) []string {
	if opts.KillSwitchPanic || (!opts.BidirectionalRules && !opts.SmartMode) {
		return nil
	}
	intoVpn := splitRuleCSV(opts.IntoVpnApps)
	if len(intoVpn) == 0 {
		return nil
	}
	browserSet := make(map[string]struct{})
	for _, b := range splitRuleCSV(opts.BrowserAdBlockApps) {
		browserSet[b] = struct{}{}
	}
	out := make([]string, 0, len(intoVpn))
	for _, app := range intoVpn {
		if _, isBrowser := browserSet[app]; !isBrowser {
			out = append(out, app)
		}
	}
	return out
}

func personalAdBlockBypassDomains(opts BuildOptions) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, csv := range []string{opts.IntoVpnDomains, opts.ExcludedDomains} {
		for _, raw := range splitRuleCSV(csv) {
			m := siteRouteMatcher(raw)
			if len(m.DomainSuffix) == 0 {
				continue
			}
			dom := m.DomainSuffix[0]
			if _, ok := seen[dom]; ok {
				continue
			}
			seen[dom] = struct{}{}
			out = append(out, dom)
		}
	}
	return out
}

// buildBrowserAdBlockRedirects returns the route rules that split connections
// addressed to browserAdBlockProxyHost (Android's VpnService.setHttpProxy) by
// caller package:
//  1. Eligible browsers (opts.BrowserAdBlockApps) -> local MITM proxy (:port).
//  2. Non-browser IntoVpnApps -> non-MITM HTTP inbound (:18135) pinned to proxy.
//  3. Catch-all (all other apps & unresolved UIDs) -> non-MITM mixed inbound
//     (:18130) using normal domain/Smart/Global routing.
//
// Overriding the destination address on `direct` passes the client's raw HTTP
// CONNECT stream through untouched without double-wrapping it.
func buildBrowserAdBlockRedirects(opts BuildOptions) []proxy.SBRouteRule {
	if !opts.BrowserAdBlock {
		return nil
	}
	port := opts.BrowserAdBlockPort
	if port <= 0 {
		port = defaultBrowserAdBlockPort
	}
	cidr := []string{browserAdBlockProxyHost + "/32"}
	var rules []proxy.SBRouteRule
	if browsers := splitRuleCSV(opts.BrowserAdBlockApps); len(browsers) > 0 {
		rules = append(rules, proxy.SBRouteRule{
			Network:         []string{"tcp"},
			IPCidr:          cidr,
			Port:            []int{port},
			PackageName:     browsers,
			Action:          "route",
			Outbound:        "direct",
			OverrideAddress: "127.0.0.1",
			OverridePort:    port,
		})
	}
	if vpnApps := nonBrowserIntoVpnApps(opts); len(vpnApps) > 0 {
		rules = append(rules, proxy.SBRouteRule{
			Network:         []string{"tcp"},
			IPCidr:          cidr,
			Port:            []int{port},
			PackageName:     vpnApps,
			Action:          "route",
			Outbound:        "direct",
			OverrideAddress: "127.0.0.1",
			OverridePort:    BrowserAdBlockVpnPassthroughPort,
		})
	}
	rules = append(rules, proxy.SBRouteRule{
		Network:         []string{"tcp"},
		IPCidr:          cidr,
		Port:            []int{port},
		Action:          "route",
		Outbound:        "direct",
		OverrideAddress: "127.0.0.1",
		OverridePort:    BrowserAdBlockSocksPort,
	})
	return rules
}

// userRuleInsertIndex returns the index just past the prologue that must stay
// ahead of user rules: sniff (domain matchers are blind before it — see the
// note on the excluded-domain block), hijack-dns, and the port-853 DoT reject
// (an into-VPN rule that grabbed port 853 first would re-introduce the 5s
// stall that reject exists to prevent).
func userRuleInsertIndex(rules []proxy.SBRouteRule) int {
	idx := 0
	for i, r := range rules {
		isDoTReject := r.Action == "reject" && len(r.Port) == 1 && r.Port[0] == 853 &&
			len(r.Network) == 0 && len(r.Domain) == 0 && len(r.DomainSuffix) == 0 &&
			len(r.RuleSet) == 0 && len(r.PackageName) == 0
		if r.Action == "sniff" || r.Action == "hijack-dns" || isDoTReject {
			idx = i + 1
		}
	}
	return idx
}

// splitSmartList parses the newline-separated blocked-domain list sent by
// the Kotlin side (SmartListRepository persists it as plain text — gomobile
// can't shuttle []string cleanly across JNI). Blank lines and `#` comments
// are tolerated so the list can be edited by hand if needed.
func splitSmartList(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		out = append(out, s)
	}
	return out
}

// shouldCompileSmartSRS decides whether a freshly resolved domain result
// should be compiled to disk as the Smart SRS.
//
// "builtin" is defaultBlockedDomains() — a 7-domain emergency fallback that
// ResolveBlockedDomains returns when BOTH the network fetch and the on-disk
// smart-blocked.json cache are unavailable. That is exactly the fresh-install
// case the APK-bundled seed SRS exists to serve: first launch calls
// FetchSmartList over a possibly-censored network with no tunnel up yet, so a
// fetch failure there is likely, not theoretical. Compiling it unconditionally
// would silently replace a 509 KB seed (or a previously downloaded list) with
// ~200 bytes, even though the existing SRS is still perfectly good.
//
// So: a builtin result must never overwrite an existing usable SRS. It must
// still be installed when there is no usable SRS at all — some blocking beats
// none, mirroring the Kotlin-side seed-install guard's cold-start behaviour.
// remote/cache results always compile: they only appear when the resolver
// actually produced a real list.
func shouldCompileSmartSRS(source string, hasDomains bool, existingSRSReady bool) bool {
	if !hasDomains {
		return false
	}
	if source == "builtin" && existingSRSReady {
		return false
	}
	return true
}

// compileSmartResult installs result.Domains as the compiled Smart SRS on
// disk, applying the shouldCompileSmartSRS guard, and returns whether a usable
// SRS exists on disk afterwards. A compile failure is recorded on result.Err
// but is non-fatal: a previously compiled SRS (or the bundled seed) stays in
// place and the connect path keeps using it.
func compileSmartResult(result *proxy.BlockedDomainsResolveResult, dataDir string) bool {
	existingReady := proxy.SmartSRSReady(dataDir)
	srsReady := false
	if shouldCompileSmartSRS(result.Source, len(result.Domains) > 0, existingReady) {
		if err := proxy.CompileSmartSRS(result.Domains, proxy.SmartSRSPath(dataDir)); err != nil {
			result.Err = err
		} else {
			srsReady = true
		}
	}
	if !srsReady {
		// Either we skipped compiling (builtin-over-good-SRS) or the compile
		// above failed — either way, report what's actually usable on disk
		// rather than what this call attempted.
		srsReady = proxy.SmartSRSReady(dataDir)
	}
	return srsReady
}

// FetchSmartList resolves the user's country and downloads the
// Antizapret-style blocked-domain list for that country. The list is
// cached in dataDir/smart-blocked.json (managed by the existing
// blocked_provider), compiled into a local binary SRS rule-set
// (dataDir/smart/smart.srs), and the result is returned as JSON metadata the
// Kotlin side can render:
//
//	{
//	  "country":  "ru",                              // resolved alpha-2
//	  "source":   "remote" | "cache" | "builtin",
//	  "count":    150000,                             // domains resolved (not returned)
//	  "srsReady": true,                                // whether a usable SRS is on disk
//	  "error":    ""                                   // non-empty on soft failure
//	}
//
// The domain list itself is never returned across the binding: it used to be
// a JSON array Kotlin parsed with org.json (4.6 MB, ~150k entries, on the
// main thread) and re-serialised into the connect config. The compiled SRS on
// disk is now the single source of truth for both routing and per-app
// membership (see MatchSmartApps).
//
// country may be empty to force auto-detection via the embedded provider;
// pass a 2-letter ISO code (e.g. "ru") to skip auto-detect (faster, no
// IP-geolocation request).
// smartCIDRCachePath is where the IP-subnet block-list is cached, next to the
// domain cache. Separate file on purpose: the two lists refresh independently
// and a corrupt one must not take the other down with it.
func smartCIDRCachePath(dataDir string) string {
	return filepath.Join(dataDir, "smart-blocked-cidrs.json")
}

// smartBlockedCIDRs resolves the IP-subnet block-list for a connect, without
// touching the network. Returns nil outside Smart mode: in Global everything
// already goes through the proxy, so the rule would be dead weight in the
// config, and an empty dataDir means we have nowhere to read a cache from.
func smartBlockedCIDRs(smartMode bool, dataDir string) []string {
	if !smartMode || strings.TrimSpace(dataDir) == "" {
		return nil
	}
	return proxy.LoadCachedBlockedCIDRs(smartCIDRCachePath(dataDir)).CIDRs
}

func FetchSmartList(country string, dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required for smart-list cache")
	}
	provider := proxy.NewHTTPBlockedListProvider()
	cachePath := filepath.Join(dataDir, "smart-blocked.json")

	cc := strings.ToLower(strings.TrimSpace(country))
	var result proxy.BlockedDomainsResolveResult
	if cc != "" {
		// Caller pinned country (typical: Settings → Smart mode region picker).
		// Skip the provider's country resolution to avoid the ip-api leak.
		domains, fetchErr := provider.FetchBlockedDomains(context.Background(), cc)
		if fetchErr == nil && len(domains) > 0 {
			cache := proxy.BlockedDomainsCache{
				Country:   cc,
				UpdatedAt: time.Now().Unix(),
				Source:    "remote",
				Domains:   domains,
			}
			_ = proxy.SaveBlockedDomainsCache(cachePath, cache)
			result = proxy.BlockedDomainsResolveResult{
				Domains: domains,
				Country: cc,
				Source:  "remote",
			}
		} else {
			// Fall through to cache / builtin via the standard resolver.
			result = proxy.ResolveBlockedDomains(context.Background(), nil, cachePath)
			if fetchErr != nil {
				result.Err = fetchErr
			}
		}
	} else {
		result = proxy.ResolveBlockedDomains(context.Background(), provider, cachePath)
	}

	// Compile the resolved list into a local binary SRS so the connect path
	// references a ~70 KB file instead of shipping ~150k domains through the
	// config (4.6 MB, marshalled + JNI'd + re-parsed on EVERY connect).
	srsReady := compileSmartResult(&result, dataDir)

	// Refresh the IP-subnet half of the block-list too. Runs after the domains
	// so it never delays what the caller is actually waiting for, and its error
	// is deliberately dropped: ResolveBlockedCIDRs always yields a usable set,
	// so a failed refresh just means Telegram routing stays on the previous
	// cache (or the builtin ranges) for another cycle.
	cidrRes := proxy.ResolveBlockedCIDRs(context.Background(), provider, smartCIDRCachePath(dataDir))

	// NOTE: the domain list is deliberately NOT returned. It used to come back
	// as a JSON array the Kotlin side parsed with org.json (4.6 MB, ~150k
	// entries, on the main thread at app start) and then re-serialised into the
	// config. The SRS on disk is now the single source of truth.
	out := map[string]interface{}{
		"country":    result.Country,
		"source":     result.Source,
		"count":      len(result.Domains),
		"srsReady":   srsReady,
		"cidrCount":  len(cidrRes.CIDRs),
		"cidrSource": cidrRes.Source,
		"error":      "",
	}
	if result.Err != nil {
		out["error"] = result.Err.Error()
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("marshaling smart list: %w", err)
	}
	return string(data), nil
}

// SmartListStatus reports whether a usable compiled Smart rule-set is on disk,
// without touching the network. The Kotlin side calls this at startup to decide
// whether it still needs to install the bundled seed.
func SmartListStatus(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required")
	}
	out := map[string]interface{}{
		"srsReady": proxy.SmartSRSReady(dataDir),
		"path":     proxy.SmartSRSPath(dataDir),
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("marshaling smart status: %w", err)
	}
	return string(data), nil
}

// InstallSmartSRSSeed installs the APK-bundled Smart rule-set when no usable one
// is cached yet, so a fresh install gets correct Smart routing on its very first
// connect instead of falling back to Global while a download runs.
//
// Returns false (and no error) when a usable SRS already exists: a freshly
// downloaded list must never be overwritten by the older bundled seed.
func InstallSmartSRSSeed(dataDir string, data []byte) (bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, fmt.Errorf("dataDir is required")
	}
	if proxy.SmartSRSReady(dataDir) {
		return false, nil
	}
	if err := proxy.InstallSmartSRS(dataDir, data); err != nil {
		return false, err
	}
	return true, nil
}

// MatchSmartApps returns the comma-separated subset of packagesCSV that is
// associated with a blocked resource (Smart tunnel membership).
//
// The blocklist stays in Go: the caller sends ~200 package names (~8 KB) and
// gets the matched subset back, instead of Kotlin holding 150k domains and
// rebuilding a HashSet on every connect. A missing rule-set is not an error —
// it yields an empty result and the caller falls back to its denylist.
func MatchSmartApps(packagesCSV, dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required")
	}
	if strings.TrimSpace(packagesCSV) == "" {
		return "", nil
	}
	matcher, err := proxy.LoadSmartDomainMatcher(proxy.SmartSRSPath(dataDir))
	if err != nil {
		return "", nil // no usable list yet — caller falls back
	}
	// proxy.MatchSmartPackages deliberately does NOT trim its inputs (fidelity
	// with the Kotlin original), so CSV/whitespace hygiene is owned here — same
	// trim-and-drop-empty rule splitSmartList applies to the domain list. This
	// matters beyond cosmetics: DefaultSmartAliases is an exact map lookup, so
	// an untrimmed " com.google.android.youtube " would miss the alias and fall
	// through to the naive two-label heuristic (computing "google.com" instead
	// of "youtube.com") — a silent false negative on exactly the apps the alias
	// table exists to catch.
	var packages []string
	for _, p := range strings.Split(packagesCSV, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		packages = append(packages, p)
	}
	return strings.Join(proxy.MatchSmartPackages(packages, matcher.Match), ","), nil
}

// FetchAdBlockLists downloads the ad-blocking rule-set SRS files into
// dataDir/adblock so the engine can reference them locally (offline, instant)
// on the next connect instead of having sing-box fetch them remotely. Returns
// JSON the Kotlin side can render:
//
//	{ "ready": 2, "total": 2, "error": "" }
//
// Safe to call repeatedly: writes are atomic, a failed download leaves any
// previously cached list intact, and the engine falls back to a remote
// rule_set for whatever isn't cached — so ad-block never blocks a connection
// from coming up.
func FetchAdBlockLists(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required for adblock cache")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	res := proxy.DownloadAdBlockRuleSets(ctx, dataDir)
	out := map[string]interface{}{
		"ready": res.Ready,
		"total": res.Total,
		"error": "",
	}
	if res.Err != nil {
		out["error"] = res.Err.Error()
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("marshaling adblock result: %w", err)
	}
	return string(data), nil
}

// splitDomainPatterns parses a comma-separated list of host patterns into
// sing-box `domain` (exact) and `domain_suffix` (substring suffix) buckets.
//
//	"*.ru, yandex.ru, *.рф" → exact=[yandex.ru]  suffix=[.ru .рф]
//
// `*.foo` strips the asterisk and keeps the leading dot so it matches only
// subdomains of foo, not the bare TLD label inside unrelated hostnames.
// Whitespace and empty entries are tolerated; duplicates are kept (sing-box
// dedups internally when matching).
func splitDomainPatterns(csv string) (exact []string, suffix []string) {
	for _, raw := range strings.Split(csv, ",") {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		switch {
		case strings.HasPrefix(p, "*."):
			suffix = append(suffix, strings.TrimPrefix(p, "*"))
		case strings.HasPrefix(p, "."):
			suffix = append(suffix, p)
		default:
			exact = append(exact, p)
		}
	}
	return exact, suffix
}

func decodeAutoMembers(extra json.RawMessage) ([]config.ProxyEntry, error) {
	if len(extra) == 0 {
		return nil, nil
	}
	var wrap struct {
		Members []config.ProxyEntry `json:"members"`
	}
	if err := json.Unmarshal(extra, &wrap); err != nil {
		return nil, err
	}
	return wrap.Members, nil
}

// applyKillSwitch mutates the mobile tunnel config for the kill switch.
// armed: add a MONITORING-ONLY urltest group "ks-test" so the
// KillSwitchWatchdog can read the proxy's health (URLTestDelay) over the
// libbox group command — the group is never route.final, so it has zero
// effect on routing/split-tunnel. panic: force route.final to "block" and
// reject user traffic so nothing escapes while the proxy is down. The group
// is kept in BOTH states so the watchdog can keep probing the proxy (the
// group's health-check dial is a protected socket, independent of route.final)
// to detect recovery.
func applyKillSwitch(sb *proxy.SingBoxConfig, armed, panicMode bool) {
	if !armed && !panicMode {
		return
	}
	// urltest monitoring group. It has TWO members ON PURPOSE: sing-box's group
	// command server hides any group with fewer than 2 items
	// (experimental/libbox/command_group.go: `len(ItemList) < 2 => continue`),
	// so a single-member group would NEVER be reported over the group command
	// and the watchdog would read the proxy as permanently dead → a false,
	// self-perpetuating kill-switch engage. "block" is a no-traffic filler
	// member: its health probe fails instantly (block dial → error), it carries
	// nothing, and the watchdog only ever reads the "proxy" item's delay.
	sb.Outbounds = append(sb.Outbounds, proxy.SBOutbound{
		Type:      "urltest",
		Tag:       "ks-test",
		Outbounds: []string{"proxy", "block"},
		URL:       "https://www.gstatic.com/generate_204",
		Interval:  "10s",
	})
	if sb.Route == nil {
		sb.Route = &proxy.SBRoute{}
	}
	if panicMode {
		// Engaged: blackhole app traffic. Rules routing to proxy/direct are
		// rewritten to reject, EXCEPT IP/CIDR-based direct routes: the bypass-LAN
		// rule (RFC1918 etc.) and the proxy-server-IP bypass. The spec keeps LAN
		// reachable in panic (same as the desktop firewall, which allows RFC1918),
		// and the proxy endpoint must stay reachable so the watchdog can detect
		// recovery. Domain/rule_set-based proxy/direct rules (excluded domains,
		// smart-list, etc.) ARE rejected. Sniff/dns infrastructure rules (no
		// Outbound) are untouched. final=block catches everything else.
		for i := range sb.Route.Rules {
			r := &sb.Route.Rules[i]
			// The browser ad-block redirect is direct + ip_cidr too, so it
			// would fall into the bypass carve-out below by accident. It must
			// not: with the redirect alive the browser still reaches the MITM
			// and only fails once the MITM's upstream hits final=block —
			// a slow failure where the kill switch promises an instant one.
			if r.Outbound == "direct" && len(r.IPCidr) > 0 && r.OverrideAddress == "" {
				continue // preserve LAN + server-IP bypass
			}
			// smart-relay гасится наравне с proxy и direct, и это не формальность:
			// прямая нога реле дозванивается из процесса приложения, исключённого
			// из собственного VPN, то есть по настоящей сети пользователя. Пережив
			// панику, правило реле пустило бы трафик мимо кил-свитча — ровно то,
			// ради чего кил-свитч существует.
			if r.Outbound == "proxy" || r.Outbound == "direct" || r.Outbound == smartRelayOutboundTag {
				r.Outbound = ""
				r.Action = "reject"
				// The core does accept a leftover override on a reject rule —
				// it just never dials, so the fields would be dead config that
				// reads as if the redirect still happened.
				r.OverrideAddress = ""
				r.OverridePort = 0
			}
		}
		sb.Route.Final = "block"
		return
	}
	// Armed but not engaged: the group is monitoring-only, so routing is left
	// exactly as buildRoute produced it (global final=proxy, Smart final=direct
	// with split tunneling intact). The watchdog reads the proxy's health from
	// the group and forces fresh checks via urlTest("ks-test"); it never needs
	// the group to be route.final.
}

// adaptiveSmartActive — единственное место, где решается, жива ли фича.
// Smart-режим обязателен: в Global маршрут и так финалится в proxy.
// nodeDNSServers читает резолверы, которые узел принёс с собой: dns_servers,
// а за ним dns — те же ключи и тот же порядок, что у dnsServersFromProxyExtra
// на ПК. Список или строка через запятую, без повторов.
func nodeDNSServers(extra json.RawMessage) []string {
	if len(extra) == 0 {
		return nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal(extra, &m); err != nil {
		return nil
	}
	read := func(key string) []string {
		var raw []string
		switch v := m[key].(type) {
		case []interface{}:
			for _, item := range v {
				raw = append(raw, fmt.Sprint(item))
			}
		case string:
			raw = strings.Split(v, ",")
		}
		seen := map[string]bool{}
		var out []string
		for _, s := range raw {
			if s = strings.TrimSpace(s); s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		return out
	}
	if v := read("dns_servers"); len(v) > 0 {
		return v
	}
	return read("dns")
}

func adaptiveSmartActive(opts BuildOptions) bool {
	return opts.AdaptiveSmart && opts.SmartMode
}

func buildSingBoxConfigFromEntry(entry config.ProxyEntry, dataDir string, opts BuildOptions) (string, error) {
	if dataDir == "" {
		return "", fmt.Errorf("dataDir is required on mobile (pass context.filesDir)")
	}

	cfg := proxy.EngineConfig{
		Proxy: proxy.ProxyConfig{
			IP:       entry.IP,
			Port:     entry.Port,
			Type:     entry.Type,
			Username: entry.Username,
			Password: entry.Password,
			URI:      entry.URI,
			Extra:    entry.Extra,
		},
		Mode:                proxy.ProxyModeTunnel,
		DataDir:             dataDir,
		TunIPv4:             mobileTunIPv4,
		IsAndroid:           true,
		IPv6:                opts.IPv6,
		BypassLAN:           opts.BypassLAN,
		LogLevel:            opts.LogLevel,
		SmartMode:           opts.SmartMode,
		SmartBlockedDomains: splitSmartList(opts.SmartBlockedDomainsList),
		AdBlock:              opts.AdBlock,
		AdBlockBypassDomains: personalAdBlockBypassDomains(opts),
		// Read from the cache, never fetched here: connect must not wait on a
		// subnet download, and the resolver always returns a usable set — the
		// builtin Telegram ranges at worst. Same reasoning as the bundled SRS
		// seed. FetchSmartList refreshes it in the background of a list update.
		SmartBlockedCIDRs: smartBlockedCIDRs(opts.SmartMode, dataDir),
		// Desktop's DNSLeakProtection (toggles strict_route) is forced off
		// on Android — VpnService can't manipulate routes outside its TUN,
		// and AutoRoute already catches all egress traffic, so DNS bypass
		// isn't possible the way it is on desktop.
		//
		// adaptiveSmartActive, не opts.AdaptiveSmart: вне Smart-режима фича
		// нерабочая, и гейт живёт в одном месте, покрытом тестом.
		AdaptiveSmart: adaptiveSmartActive(opts),
	}
	// Reality: нужен ли узлу X25519MLKEM768, выясняется пробой до старта и
	// запоминается — дальше перезагрузки берут выученное без пробы. В панике
	// kill switch узел уже признан мёртвым, и конфиг блокировки не должен ждать
	// восемь секунд пробы.
	if !opts.KillSwitchPanic {
		proxy.LoadRealityMLKEMCache(dataDir)
		cfg.Proxy = learnRealityMLKEM(context.Background(), cfg.Proxy)
	}
	if opts.DNSServers != "" {
		for _, p := range strings.Split(opts.DNSServers, ",") {
			if s := strings.TrimSpace(p); s != "" {
				cfg.DNSServers = append(cfg.DNSServers, s)
			}
		}
	}
	// DNS из конфига узла (строка DNS в .conf WireGuard/AmneziaWG) сильнее
	// пресета, как на ПК (dnsServersFromProxyExtra в app.go). Мёртвый — не
	// беда: за ним стоят публичные запасные (tunnelDNSResolvers).
	if fromNode := nodeDNSServers(entry.Extra); len(fromNode) > 0 {
		cfg.DNSServers = fromNode
	}

	sb := proxy.BuildTunnelModeConfig(cfg)
	if err := prepareSessionCertificatePin(cfg.Proxy, &sb); err != nil {
		return "", err
	}

	// Android-specific overrides: VpnService can't manipulate iptables
	// or perform privileged route operations. strict_route MUST be off
	// regardless of protocol. auto_route stays on — that's the signal
	// libbox uses to call PlatformInterface.OpenTun() instead of opening
	// a tun device itself. route_exclude_address is unnecessary since
	// VpnService.protect(fd) handles server-bypass at the socket level.
	//
	// Additionally, strip any process_path_regex rules: on Android,
	// SELinux (tclass=file, proc_net_tcp_udp) prevents untrusted_app from
	// reading /proc/net/tcp, so sing-box can never resolve a process PATH.
	// Our own process is already excluded via addDisallowedApplication in
	// BoxPlatform.openTun, so the self-bypass rule is redundant anyway.
	//
	// This does NOT apply to package_name rules (buildUserRules): those match
	// on the connection owner, which BoxPlatform.findConnectionOwner resolves
	// via ConnectivityManager.getConnectionOwnerUid — no procfs involved.
	for i := range sb.Inbounds {
		if sb.Inbounds[i].Type == "tun" {
			sb.Inbounds[i].StrictRoute = false
			sb.Inbounds[i].AutoRoute = true
			sb.Inbounds[i].RouteExcludeAddress = nil
		}
	}

	// Browser ad-block: expose a loopback SOCKS inbound so the in-process MITM
	// proxy can send upstream traffic back through the tunnel (see
	// BrowserAdBlockSocksPort). Connections arriving here carry the origin
	// hostname (SOCKS5 domain address), so the existing domain route rules —
	// Smart-list, exclusions, ad-block — apply to browser traffic exactly like
	// any other flow. Without this the MITM proxy's direct dial bypasses the
	// tunnel entirely and RKN-blocked sites die in the browser.
	if opts.BrowserAdBlock {
		sb.Inbounds = append(sb.Inbounds, proxy.SBInbound{
			Type:       "mixed",
			Tag:        browserAdBlockInboundTag,
			Listen:     "127.0.0.1",
			ListenPort: BrowserAdBlockSocksPort,
		})
		if len(nonBrowserIntoVpnApps(opts)) > 0 {
			sb.Inbounds = append(sb.Inbounds, proxy.SBInbound{
				Type:       "mixed",
				Tag:        browserAdBlockVpnInboundTag,
				Listen:     "127.0.0.1",
				ListenPort: BrowserAdBlockVpnPassthroughPort,
			})
		}
	}

	if opts.EnableUpdateInbound {
		sb.Inbounds = append(sb.Inbounds, proxy.SBInbound{
			Type:       "mixed",
			Tag:        updateInboundTag,
			Listen:     "127.0.0.1",
			ListenPort: UpdateInboundPort,
		})
	}

	// Адаптивный Smart: инбаунд для туннельной ноги реле, аутбаунд, смотрящий
	// на само реле, и rule-set выученных «прямых».
	//
	// adaptiveSmartActive, а не opts.AdaptiveSmart: вне Smart-режима фича
	// нерабочая, и гейт живёт здесь, в одном месте, покрытом тестом, а не в
	// Kotlin.
	if adaptiveSmartActive(opts) {
		setActiveSmartEgress(smartEgressKey(entry, opts.Socks5Exit))
		sb.Inbounds = append(sb.Inbounds, proxy.SBInbound{
			Type:       "mixed",
			Tag:        "smart-race-in",
			Listen:     "127.0.0.1",
			ListenPort: SmartRaceInboundPort,
		})
		sb.Outbounds = append(sb.Outbounds, proxy.SBOutbound{
			Type:       "http",
			Tag:        smartRelayOutboundTag,
			Server:     "127.0.0.1",
			ServerPort: SmartRelayPort,
		})
		setPath := proxy.SmartDirectSetPath(dataDir)
		// Файл создаётся здесь, а не в реле: ядро читает его в конструкторе
		// rule-set и на отсутствии роняет старт, а порядок «сначала конфиг,
		// потом реле» задаёт Kotlin.
		if err := proxy.EnsureSmartDirectSet(setPath); err == nil && sb.Route != nil {
			sb.Route.RuleSet = append(sb.Route.RuleSet, proxy.SBRouteRuleSet{
				Type:   "local",
				Tag:    "verdict-direct",
				Format: "source",
				Path:   setPath,
			})
		}
	}

	if sb.Route != nil {
		var filteredRules []proxy.SBRouteRule
		for _, r := range sb.Route.Rules {
			if len(r.ProcessPathRegex) == 0 {
				filteredRules = append(filteredRules, r)
			}
		}
		sb.Route.Rules = filteredRules
		// `auto_detect_interface` is rejected by sing-box's NewNetworkManager
		// on Android (route/network.go:63 — only Linux/macOS/Windows). When
		// libbox is used WITH a PlatformInterface, sing-box discovers the
		// underlying interface via our CreateDefaultInterfaceMonitor and
		// per-socket `protect(fd)` automatically; we must NOT set the flag.
		sb.Route.AutoDetect = false

		// User rule lists (blocked / into-VPN) go after the sniff prologue but
		// ahead of the built-in ad-block and Smart-list rules — sing-box takes
		// the first match, so a built-in rule would otherwise win.
		if extra := buildUserRules(opts); len(extra) > 0 {
			at := userRuleInsertIndex(sb.Route.Rules)
			merged := make([]proxy.SBRouteRule, 0, len(sb.Route.Rules)+len(extra))
			merged = append(merged, sb.Route.Rules[:at]...)
			merged = append(merged, extra...)
			merged = append(merged, sb.Route.Rules[at:]...)
			sb.Route.Rules = merged
		}

		// Domain exclusions: route matching hosts to `direct`, bypassing
		// the proxy. MUST be appended AFTER the `sniff` action rule —
		// sing-box only knows the destination IP at TUN ingress; the
		// domain is populated from TLS SNI / HTTP Host once `sniff` runs,
		// after which `domain` / `domain_suffix` matchers can fire.
		// Putting this rule before sniff means it never matches.
		//
		// "Out of VPN" domains are Global-only, mirroring the desktop: in Smart
		// the user's domain list means the opposite (into VPN) and is emitted
		// by buildUserRules above. The gate lives here rather than in Kotlin so
		// it stays a single source of truth covered by a Go test.
		if opts.ExcludedDomains != "" && !opts.SmartMode && !opts.BidirectionalRules {
			seen := make(map[string]struct{})
			var normalized []string
			for _, part := range strings.Split(opts.ExcludedDomains, ",") {
				n := strings.TrimSpace(part)
				n = strings.ToLower(n)
				n = strings.TrimLeft(n, "*.")
				n = strings.TrimRight(n, "*.")
				if n == "" {
					continue
				}
				if _, ok := seen[n]; !ok {
					seen[n] = struct{}{}
					normalized = append(normalized, n)
				}
			}

			if len(normalized) > 0 {
				ordered := append([]string(nil), normalized...)
				sort.SliceStable(ordered, func(i, j int) bool {
					di := strings.Count(ordered[i], ".")
					dj := strings.Count(ordered[j], ".")
					if di != dj {
						return di > dj
					}
					if len(ordered[i]) != len(ordered[j]) {
						return len(ordered[i]) > len(ordered[j])
					}
					return ordered[i] < ordered[j]
				})

				isExcluded := func(host string, all []string) bool {
					matchCount := 0
					for _, rule := range all {
						if host == rule || strings.HasSuffix(host, "."+rule) {
							matchCount++
						}
					}
					return matchCount > 0 && matchCount%2 == 1
				}

				for _, suffix := range ordered {
					outbound := "proxy"
					if isExcluded(suffix, normalized) {
						outbound = "direct"
					}
					sb.Route.Rules = append(sb.Route.Rules, proxy.SBRouteRule{
						Action:       "route",
						DomainSuffix: []string{suffix},
						Outbound:     outbound,
					})
				}
			}
		}
	}

	// Правила после Smart-списка, ad-block и исключений. Steam CDN и выученные
	// прямые маршруты обходят реле, а незнакомый TCP уходит в него.
	//
	// UDP не трогаем: гонки по нему нет, и он по-прежнему проваливается в
	// final.
	if adaptiveSmartActive(opts) && sb.Route != nil {
		sb.Route.Rules = append(sb.Route.Rules,
			proxy.SBRouteRule{
				Action:       "route",
				DomainSuffix: []string{"steamcontent.com", "steampipe.akamaized.net"},
				Outbound:     "direct",
			},
			proxy.SBRouteRule{
				RuleSet:  []string{"verdict-direct"},
				Action:   "route",
				Outbound: "direct",
			},
			proxy.SBRouteRule{
				Network:  []string{"tcp"},
				Action:   "route",
				Outbound: smartRelayOutboundTag,
			},
		)
	}

	// Routing profile: registered and emitted LAST, after the excluded-domain
	// rules above. See applyRoutingProfile for why that order and not the
	// desktop's.
	applyRoutingProfile(&sb, dataDir, opts)

	// Reject UDP/443 (QUIC / HTTP/3) as a backstop outside AdaptiveSmart:
	// - In Global mode (final=proxy), every direct exclusion & routing-profile
	//   direct rule is already above this rule, so only tunneled QUIC hits it
	//   and immediately falls back to TCP/443 (HTTP/2).
	// - In classic Smart mode, multi-packet QUIC ClientHellos (e.g. YouTube TV
	//   Cobalt / Chrome) fail sing-box's QUIC sniffer and would otherwise fall
	//   through to final=direct and stall on ISP DPI; rejecting UDP/443 knocks
	//   them onto TCP/443 where SNI sniffing and Smart routing work cleanly.
	// - In AdaptiveSmart, FakeIP resolves names before routing so the targeted
	//   QuicRejectRules above cover blocked/proxy destinations while keeping
	//   verdict-direct + smart-relay as the final rules.
	if sb.Route != nil && !adaptiveSmartActive(opts) {
		sb.Route.Rules = append(sb.Route.Rules, proxy.QuicRejectRule(proxy.SBRouteRule{}))
	}

	// `type: local` resolves through the system resolver, which on Android
	// means /etc/resolv.conf (absent) or 127.0.0.1:53 (no daemon) — every
	// proxy-server hostname lookup fails with "connection refused" and the
	// VLESS dial never starts. Replace the local server with a real public
	// DNS dialled via `direct` (Android's normal network, works even
	// before the tunnel comes up).
	//
	// MUST always be direct/UDP regardless of DNSLeakProtection: the
	// "local" tag is the bootstrap resolver — engine.go adds a DNS rule
	// routing the proxy server's own hostname to "local". Sending that
	// query through the proxy creates a chicken-and-egg loop (proxy can't
	// dial because we can't resolve its hostname; we can't resolve
	// because the proxy isn't up). User DNS leak protection is already
	// covered by the custom-* servers, which use `detour: proxy`.
	if sb.DNS != nil {
		for i := range sb.DNS.Servers {
			if sb.DNS.Servers[i].Type == "local" {
				sb.DNS.Servers[i] = proxy.SBDNSServer{
					Type:   "udp",
					Tag:    sb.DNS.Servers[i].Tag,
					Server: "1.1.1.1",
					Detour: "direct",
				}
			}
		}
	}
	// Log level is set by EngineConfig.LogLevel above — callers may pass
	// "debug" while iterating on a new protocol; default is "error" so
	// release builds don't spam logcat.

	if !opts.KillSwitchPanic {
		if err := applySocks5Exit(&sb, opts.Socks5Exit); err != nil {
			return "", err
		}
	}
	applyKillSwitch(&sb, opts.KillSwitchArmed, opts.KillSwitchPanic)

	out, err := json.MarshalIndent(sb, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshaling config: %w", err)
	}
	return string(out), nil
}
