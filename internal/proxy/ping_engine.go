/*
 * Copyright (C) 2026 ResultV
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/option"
	singjson "github.com/sagernet/sing/common/json"
)

// errPingProbeUnsupported marks a node whose protocol cannot carry an
// arbitrary TCP request at all — WireGuard and AmneziaWG, which buildOutbounds
// answers with direct+block and no proxy outbound.
var errPingProbeUnsupported = errors.New("protocol carries no proxy outbound")

// pingProbeInboundTag names the probe engine's only listener. It exists purely
// so the JSON is readable in a bug report.
const pingProbeInboundTag = "ping-probe-in"

// BuildPingProbeConfig assembles the whole sing-box config for one throwaway
// measurement: a loopback mixed inbound, the node's own outbound, nothing else.
//
// It deliberately reuses buildOutbounds rather than growing a second, simpler
// outbound builder. buildOutbounds already knows every protocol and its Extra
// quirks; a parallel implementation would drift apart from it on the next
// protocol we add, and the probe would then measure a node the real session
// builds differently. Its direct/block outbounds ride along unused — harmless
// next to that risk.
//
// bindIPv4, when non-empty, pins the node dial to the physical adapter.
// pingHysteria2HandshakeTimeout leaves room for a second flow inside the default
// 3 s ping budget when the network drops the first one.
const pingHysteria2HandshakeTimeout = "1500ms"

func BuildPingProbeConfig(proxy ProxyConfig, listenPort int, bindIPv4 string) (SingBoxConfig, error) {
	// The probe engine's DNS block below has the same shape tunnel mode builds —
	// the hosts record when the server is pinned, the system resolver when it is
	// not — so it asks for the tag the same way.
	resolverTag := serverDomainResolverTag(proxy, ProxyModeTunnel, nil)
	outbounds := buildOutbounds(proxy, resolverTag, "")
	endpoints, err := pingProbeEndpoints(proxy, resolverTag)
	if err != nil {
		return SingBoxConfig{}, err
	}
	// A WireGuard endpoint reaches its server through "direct", so that is the
	// outbound to pin.
	final, serverOut := "proxy", "proxy"
	if len(endpoints) > 0 {
		final, serverOut = wireguardEndpointTag, "direct"
	}
	found := false
	for i := range outbounds {
		if outbounds[i].Tag != serverOut {
			continue
		}
		found = true
		if bindIPv4 != "" {
			outbounds[i].Inet4BindAddress = bindIPv4
		}
		if outbounds[i].Type == "hysteria2" && outbounds[i].TLS != nil {
			outbounds[i].TLS.HandshakeTimeout = pingHysteria2HandshakeTimeout
		}
	}
	if !found {
		return SingBoxConfig{}, fmt.Errorf("%w: %s", errPingProbeUnsupported, proxy.Type)
	}

	cfg := SingBoxConfig{
		// error level only: a sweep over a 48-node subscription starts 48 of
		// these, and anything chattier buries the user's own log.
		Log:       &SBLog{Level: "error"},
		Inbounds:  []SBInbound{{Type: "mixed", Tag: pingProbeInboundTag, Listen: "127.0.0.1", ListenPort: listenPort}},
		Outbounds: outbounds,
		Endpoints: endpoints,
		Route:     &SBRoute{Final: final},
	}

	// The host of the test URL is never resolved here: with the default
	// as-is domain strategy sing-box hands the name to the outbound and the
	// node resolves it. The only name needing an answer is the node's own,
	// and only when it is a domain. Serve it from a static hosts record built
	// from the IPs connect time already learned — the OS resolver is
	// unusable for this process during an active session (see resolvePingHost).
	if proxy.IP != "" && net.ParseIP(proxy.IP) == nil {
		if pinned := serverPinnedIPs(proxy); len(pinned) > 0 {
			cfg.DNS = &SBDNS{
				Servers: []SBDNSServer{
					{Type: "hosts", Tag: serverPinDNSTag, Predefined: map[string][]string{proxy.IP: pinned}},
					{Type: "local", Tag: "local"},
				},
				Rules: []SBDNSRule{{Domain: []string{proxy.IP}, Server: serverPinDNSTag}},
				Final: "local",
			}
		} else {
			cfg.DNS = &SBDNS{
				Servers: []SBDNSServer{{Type: "local", Tag: "local"}},
				Final:   "local",
			}
		}
	}

	return cfg, nil
}

// pingProbeEndpoints is the node's WireGuard endpoint, stripped of whatever
// would collide with a live session of the same node: a system interface, its
// name and a fixed listen port. Keepalive is off so the device stays silent
// until the probe asks for a handshake.
func pingProbeEndpoints(proxy ProxyConfig, resolverTag string) ([]SBEndpoint, error) {
	endpoints, err := buildEndpoints(proxy, resolverTag)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errPingProbeUnsupported, err)
	}
	for i := range endpoints {
		endpoints[i].System = false
		endpoints[i].Name = ""
		endpoints[i].ListenPort = 0
		for j := range endpoints[i].Peers {
			endpoints[i].Peers[j].PersistentKeepaliveInterval = 0
		}
	}
	return endpoints, nil
}

// pingProbeEngineCeiling bounds how long the throwaway engine is given to shut
// down. Mirrors the main engine's teardown ceiling: a leaked instance is
// collected eventually, a frozen sweep is not.
const pingProbeEngineCeiling = 5 * time.Second

// classifyPingFetch turns one HTTP attempt into a verdict.
//
// Any status counts as success on purpose. The request goes out over HTTPS as
// a CONNECT and the certificate is verified inside this process, so a response
// arriving at all proves the bytes reached the real host — which is exactly
// what the measurement is asking. That is also why the plain-HTTP probes
// elsewhere in this package cannot be this permissive: there, a dead outbound
// is answered by our own inbound with a forged 502, and only an exact expected
// status tells the two apart (see probeResponseMatches).
func classifyPingFetch(resp *http.Response, err error) (bool, string) {
	if err != nil {
		return false, pingReasonFromError(err)
	}
	if resp == nil {
		return false, "no response"
	}
	if resp.StatusCode == http.StatusProxyAuthRequired {
		return false, "proxy_auth_required"
	}
	return true, ""
}

func classifyPingFetchCtx(ctx context.Context, resp *http.Response, err error) (bool, string) {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return false, "timeout"
	}
	return classifyPingFetch(resp, err)
}

// startPingProbeEngine starts the throwaway engine for proxy with its mixed
// inbound on port. reason is non-empty when it could not be started.
func startPingProbeEngine(ctx context.Context, proxy ProxyConfig, port int, bindIPv4 string) (boxCtx context.Context, stop func(), reason string) {
	cfg, err := BuildPingProbeConfig(proxy, port, bindIPv4)
	if err != nil {
		if errors.Is(err, errPingProbeUnsupported) {
			return nil, nil, "unsupported_for_protocol"
		}
		return nil, nil, "engine_config_failed"
	}
	if _, err := prepareXrayCertificatePin(ctx, proxy, &cfg, nil); err != nil {
		return nil, nil, err.Error()
	}

	configJSON, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, "engine_config_failed"
	}

	boxCtx, cancel := context.WithCancel(ctx)
	boxCtx = extendedBoxContext(boxCtx)

	var options option.Options
	if err := singjson.UnmarshalContext(boxCtx, configJSON, &options); err != nil {
		cancel()
		return nil, nil, "engine_config_failed"
	}

	// No PlatformLogWriter, no traffic tracker and no logger on the teardown
	// path: this engine's bytes are our own measurement, not the user's
	// session, and must not land in either the visible log or the traffic
	// counters. The logger is not merely unused here, it is absent from the
	// signature — closeInstanceBounded writes a line per teardown, and a sweep
	// that probes every node once a cycle turned that into a wall of
	// "Закрываем N соединений перед остановкой" in the user's own log.
	instance, err := box.New(box.Options{Context: boxCtx, Options: options})
	if err != nil {
		cancel()
		return nil, nil, "engine_start_failed"
	}
	stop = func() {
		closeInstanceBounded(instance, boxCtx, cancel, pingProbeEngineCeiling, nil)
	}
	if err := instance.Start(); err != nil {
		stop()
		return nil, nil, "engine_start_failed"
	}
	return boxCtx, stop, ""
}

// pingThroughNode measures how long the node takes to deliver testURL.
//
// The clock covers the node handshake, the CONNECT, the TLS session to the
// target and the wait for response headers — everything the user is actually
// waiting on. Starting the engine is NOT in the figure: that is our cost, not
// the node's.
func pingThroughNode(ctx context.Context, proxy ProxyConfig, method, testURL, bindIPv4 string) (latencyMs int64, reachable bool, reason string) {
	return withPingTransport(ctx, proxy, bindIPv4, func(t *http.Transport) (int64, bool, string) {
		t.DisableKeepAlives = true
		return fetchPingVia(ctx, t, method, testURL)
	})
}

func withPingTransport(ctx context.Context, proxy ProxyConfig, bindIPv4 string, run func(*http.Transport) (int64, bool, string)) (int64, bool, string) {
	port := getFreeLocalPort(0)
	_, stop, reason := startPingProbeEngine(ctx, proxy, port, bindIPv4)
	if reason != "" {
		return 0, false, reason
	}

	proxyURL, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	if err != nil {
		go stop()
		return 0, false, "engine_config_failed"
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer func() {
		transport.CloseIdleConnections()
		// Throwaway probe engines hold neither TUN nor cache_file; tearing them
		// down asynchronously returns the ping result immediately without
		// waiting on sing-box Close().
		go stop()
	}()
	return run(transport)
}

// Anti-DPI payload thresholds. TSPU/dynamic stateful filters commonly let TCP,
// TLS, and tiny 204 responses pass, then blackhole the flow at ~16 KB or 32 KB.
// Reading at least 32 KB (targeting 48 KB uncompressed) on a single HTTPS flow
// pushes total outer-tunnel bytes past ~56 KB, reliably exposing flow stalls
// while adding only ~15-50 ms on a healthy VPN link.
const (
	pingPayloadMinBytes    int64 = 32 * 1024
	pingPayloadTargetBytes int64 = 48 * 1024
	// startupResetRetryCeiling bounds the one fast retry allowed when a brand
	// new sing-box instance aborts its very first QUIC/hy2 connection with
	// ResetNetwork (~2 ms). Slow failures and mid-body stalls are never retried.
	startupResetRetryCeiling = 250 * time.Millisecond
)

type pingPayloadEndpoint struct {
	URL         string
	RangeHeader string
}

// pingPayloadEndpoints lists HTTPS endpoints capable of delivering >=48 KB
// uncompressed. Declared as a var so unit tests can point at httptest servers.
var pingPayloadEndpoints = []pingPayloadEndpoint{
	{URL: "https://speed.cloudflare.com/__down?bytes=49152"},
	{URL: "https://ajax.googleapis.com/ajax/libs/jquery/3.7.1/jquery.min.js", RangeHeader: "bytes=0-49151"},
}

// pingThroughNodeWithPayload verifies that the node both answers HTTPS and
// sustains a >=32 KB transfer on one flow (defeating 16/32 KB dynamic DPI
// cutoffs). Reported latency is TTFB (headers), never inflated by download time.
// When testURL is non-empty (HTTP GET mode), testURL is fetched first for TTFB;
// if its body is shorter than 32 KB (e.g. generate_204), a payload endpoint is
// verified through the same running probe engine.
func pingThroughNodeWithPayload(ctx context.Context, proxy ProxyConfig, method, testURL, bindIPv4 string) (latencyMs int64, reachable bool, reason string) {
	return withPingTransport(ctx, proxy, bindIPv4, func(t *http.Transport) (int64, bool, string) {
		t.DisableKeepAlives = true
		t.DisableCompression = true
		return fetchPingWithPayloadVia(ctx, t, method, testURL)
	})
}

func fetchPingWithPayloadVia(ctx context.Context, transport *http.Transport, method, testURL string) (int64, bool, string) {
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	if testURL == "" {
		ttfb, ok, reason := verifyPayloadVia(ctx, client)
		if !ok {
			return 0, false, reason
		}
		return latencyMsFromDuration(ttfb), true, ""
	}

	if _, err := http.NewRequestWithContext(ctx, method, testURL, nil); err != nil {
		return 0, false, "bad_test_url"
	}
	ttfb, bytesRead, ok, reason := doPingRequestWithDrain(ctx, client, method, testURL, "")
	if !ok {
		return 0, false, reason
	}
	if bytesRead < pingPayloadMinBytes {
		if _, payloadOK, payloadReason := verifyPayloadVia(ctx, client); !payloadOK {
			return 0, false, payloadReason
		}
	}
	return latencyMsFromDuration(ttfb), true, ""
}

func verifyPayloadVia(ctx context.Context, client *http.Client) (time.Duration, bool, string) {
	var lastReason string
	for _, ep := range pingPayloadEndpoints {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return 0, false, "timeout"
			}
			return 0, false, "canceled"
		}
		ttfb, n, ok, reason := doPingRequestWithDrain(ctx, client, http.MethodGet, ep.URL, ep.RangeHeader)
		if !ok {
			// Transport error, timeout, or mid-body DPI stall/EOF: fail immediately.
			return 0, false, reason
		}
		if n >= pingPayloadMinBytes {
			return ttfb, true, ""
		}
		// Clean short HTTP response (e.g. 403/429 challenge page on a shared
		// exit IP): try the fallback CDN before giving up.
		lastReason = "incomplete_transfer"
	}
	if lastReason == "" {
		lastReason = "incomplete_transfer"
	}
	return 0, false, lastReason
}

// doPingRequestWithDrain executes one HTTPS request, allowing at most one
// instant retry when a freshly started engine resets its very first flow
// (ResetNetwork on Hysteria2/TUIC). Timeouts, slow errors, and mid-body stalls
// are never retried so flaky DPI drops cannot sneak through.
func doPingRequestWithDrain(ctx context.Context, client *http.Client, method, targetURL, rangeHeader string) (ttfb time.Duration, bytesRead int64, ok bool, reason string) {
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 && ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return 0, 0, false, "timeout"
			}
			return 0, 0, false, "canceled"
		}
		req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
		if err != nil {
			return 0, 0, false, "bad_test_url"
		}
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}

		start := time.Now()
		resp, err := client.Do(req)
		elapsed := time.Since(start)
		if err != nil {
			_, r := classifyPingFetchCtx(ctx, nil, err)
			if attempt == 0 && r != "timeout" && elapsed < startupResetRetryCeiling && ctx.Err() == nil {
				continue
			}
			return 0, 0, false, r
		}

		reqOK, r := classifyPingFetchCtx(ctx, resp, nil)
		if !reqOK {
			resp.Body.Close()
			return 0, 0, false, r
		}

		n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, pingPayloadTargetBytes))
		resp.Body.Close()
		if readErr != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return 0, n, false, "timeout"
			}
			return 0, n, false, pingReasonFromError(readErr)
		}
		return elapsed, n, true, ""
	}
	return 0, 0, false, "probe_error"
}

func latencyMsFromDuration(d time.Duration) int64 {
	ms := d.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	return ms
}

// fetchPingVia times testURL fetched over transport.
func fetchPingVia(ctx context.Context, transport *http.Transport, method, testURL string) (int64, bool, string) {
	client := &http.Client{
		Transport: transport,
		// Redirects are not followed: the first answer already proves the node
		// carried the request, and chasing a redirect would measure a second
		// host instead of this one.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	if _, err := http.NewRequestWithContext(ctx, method, testURL, nil); err != nil {
		return 0, false, "bad_test_url"
	}
	return fetchPing(ctx, func() (time.Duration, bool, string) {
		req, _ := http.NewRequestWithContext(ctx, method, testURL, nil)
		start := time.Now()
		resp, err := client.Do(req)
		elapsed := time.Since(start)
		if resp != nil {
			resp.Body.Close()
		}
		ok, reason := classifyPingFetchCtx(ctx, resp, err)
		return elapsed, ok, reason
	})
}

// pingAttempts bounds how often one measurement is repeated inside its time
// budget. A fresh engine closes its first hysteria2/TUIC connection with its own
// startup ResetNetwork, and the network drops part of new QUIC flows outright;
// a live session survives both by opening the next connection, so does the ping.
const pingAttempts = 3

func fetchPing(ctx context.Context, attempt func() (time.Duration, bool, string)) (int64, bool, string) {
	var (
		elapsed time.Duration
		ok      bool
		reason  string
	)
	for i := 0; i < pingAttempts && !ok; i++ {
		if i > 0 && ctx.Err() != nil {
			break
		}
		elapsed, ok, reason = attempt()
	}
	if !ok {
		return 0, false, reason
	}
	return latencyMsFromDuration(elapsed), true, ""
}

// pingThroughNodeProbe and pingThroughNodePayloadProbe are vars so Manager
// tests can verify dispatch without standing up a real engine, matching the
// pingTCPProbe pattern.
var pingThroughNodeProbe = pingThroughNode
var pingThroughNodePayloadProbe = pingThroughNodeWithPayload
