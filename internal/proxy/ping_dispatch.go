// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"resultproxy-wails/internal/config"
)

// PingOptions is what the user asked the ping to measure. It arrives already
// normalised (see config.EffectivePing*): an unreadable type still falls back
// to auto here, because a binding is a public edge and must not trust its
// caller.
type PingOptions struct {
	// Type is one of config.PingType*.
	Type string
	// TestURL is fetched by the http_* types. Ignored by the others.
	TestURL string
	// Timeout bounds one measurement. For http_* and icmp it is the exact
	// budget; for auto it is an outer ceiling on top of each probe's own
	// internal limit, so it can shorten a wait but not extend one.
	Timeout time.Duration
	// Priority bypasses pingEngineSem for connect-critical cascade/relay probes
	// so background server-list pings cannot stall a user-initiated connect.
	Priority bool
}

const cascadeStage = "cascade_https"

// isCascadeEntry reports whether e is a cascade relay route whose full-path
// latency must be measured end-to-end through the node rather than only to the
// domestic ingress socket.
func isCascadeEntry(e config.ProxyEntry) bool {
	if !strings.EqualFold(e.Type, "VLESS") && !strings.EqualFold(e.Type, "HYSTERIA2") {
		return false
	}
	for _, name := range []string{e.Name, e.AutoGroup} {
		for _, word := range strings.Fields(name) {
			if strings.EqualFold(word, "Каскад") || strings.EqualFold(word, "Cascade") {
				return true
			}
		}
	}
	return false
}

// PingNode measures latency to one node the way the user asked for.
//
// This is the dispatcher the desktop keeps in Manager.Ping. There is no
// Manager on Android — the engine belongs to libbox and the app talks to it
// through bindings — so the dispatch lives here, where the probe seams are,
// and the binding above only parses JSON.
//
// keyedWGAllowed is passed in rather than read here because the tunnel's state
// is Kotlin's knowledge, not this package's: the keyed WireGuard handshake
// probe attacks the live session and must not run while it is up.
func PingNode(entryJSON string, opts PingOptions, keyedWGAllowed bool) (latencyMs int64, reachable bool, reason, checkType string) {
	return PingNodeContext(context.Background(), entryJSON, opts, keyedWGAllowed)
}

// PingNodeContext behaves like PingNode while honouring ctx cancellation for
// engine-backed cascade/HTTP probes so callers with an early-exit grace window
// can tear down losing probes immediately.
func PingNodeContext(ctx context.Context, entryJSON string, opts PingOptions, keyedWGAllowed bool) (latencyMs int64, reachable bool, reason, checkType string) {
	if ctx == nil {
		ctx = context.Background()
	}
	var entry config.ProxyEntry
	if err := json.Unmarshal([]byte(entryJSON), &entry); err != nil {
		return 0, false, "probe_error", ""
	}
	if entry.IP == "" || entry.Port <= 0 {
		return 0, false, "probe_error", ""
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	switch strings.TrimSpace(opts.Type) {
	case config.PingTypeHTTPGet:
		return pingViaNodeContext(ctx, entry, http.MethodGet, opts.TestURL, timeout, opts.Priority)
	case config.PingTypeHTTPHead:
		return pingViaNodeContext(ctx, entry, http.MethodHead, opts.TestURL, timeout, opts.Priority)
	case config.PingTypeICMP:
		return pingViaICMP(entry, timeout)
	default:
		// Only connect-critical priority probes (e.g. dual-relay selection)
		// spin up a throwaway sing-box engine in auto mode. Background list
		// sweeps stay lightweight TCP/QUIC probes so opening the app on a low-
		// power Smart TV never launches dozens of sing-box instances or jams
		// pingEngineSem ahead of an Auto Cascade connect.
		if isCascadeEntry(entry) && opts.Priority {
			ms, ok, reason := measureCascadeNode(ctx, entry, timeout, true)
			return ms, ok, reason, cascadeStage
		}
		if keyedWGAllowed && (strings.EqualFold(entry.Type, "WIREGUARD") || strings.EqualFold(entry.Type, "AMNEZIAWG")) {
			if ms, ok := WireGuardEcho(entry.IP, timeout); ok {
				return ms, true, "", "icmp"
			}
		}
		return pingByProtocol(entry, keyedWGAllowed)
	}
}

// measureCascadeNode measures full-route HTTPS latency through a cascade relay
// node. Background sweeps acquire pingEngineSem (cancellable via parent ctx);
// connect-critical probes set priority=true to bypass semaphore contention.
func measureCascadeNode(parent context.Context, entry config.ProxyEntry, timeout time.Duration, priority bool) (int64, bool, string) {
	if !priority {
		select {
		case pingEngineSem <- struct{}{}:
			defer func() { <-pingEngineSem }()
		case <-parent.Done():
			return 0, false, "canceled"
		}
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	_, ms, ok, reason := probeRealityMLKEM(proxyConfigFromEntry(entry), func(p ProxyConfig) (int64, bool, string) {
		return pingThroughNodeProbe(ctx, p, http.MethodHead, config.DefaultPingTestURL)
	})
	return ms, ok, reason
}

// WireGuardEcho reserves the same share of the automatic ping budget as desktop.
func WireGuardEcho(host string, timeout time.Duration) (int64, bool) {
	return pingICMPProbe(host, "", min(timeout/3, time.Second))
}

// pingViaNode fetches the test URL through the node itself.
func pingViaNode(entry config.ProxyEntry, method, testURL string, timeout time.Duration, priority bool) (int64, bool, string, string) {
	return pingViaNodeContext(context.Background(), entry, method, testURL, timeout, priority)
}

func pingViaNodeContext(parent context.Context, entry config.ProxyEntry, method, testURL string, timeout time.Duration, priority bool) (int64, bool, string, string) {
	url := strings.TrimSpace(testURL)
	if config.ValidatePingTestURL(url) != nil {
		// A stored URL that cannot work is the user's own setting, and saying
		// so beats silently measuring something else.
		return 0, false, "bad_test_url", pingCheckTypeFor(method)
	}
	// Место в очереди берётся ДО бюджета. Считать ожидание очереди частью
	// замера — значит показать ложный «Таймаут» каждому узлу, который всего
	// лишь дождался своей очереди. Приоритетные пробы подключения не ждут
	// фонового обхода списка.
	if !priority {
		select {
		case pingEngineSem <- struct{}{}:
			defer func() { <-pingEngineSem }()
		case <-parent.Done():
			return 0, false, "canceled", pingCheckTypeFor(method)
		}
	}

	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	// Проба Reality заодно выучивает, нужен ли узлу X25519MLKEM768, — и
	// подключение потом берёт выученное, а не пробует заново.
	_, ms, ok, reason := probeRealityMLKEM(proxyConfigFromEntry(entry), func(p ProxyConfig) (int64, bool, string) {
		return pingThroughNodeProbe(ctx, p, method, url)
	})
	return ms, ok, reason, pingCheckTypeFor(method)
}

func pingCheckTypeFor(method string) string {
	if method == http.MethodHead {
		return config.PingTypeHTTPHead
	}
	return config.PingTypeHTTPGet
}

// pingViaICMP measures the path to the node's address, whatever it carries on
// top. Source binding is not used on Android: the app is excluded from its own
// VPN, so the echo already leaves over the physical link.
func pingViaICMP(entry config.ProxyEntry, timeout time.Duration) (int64, bool, string, string) {
	ms, ok := pingICMPProbe(entry.IP, "", timeout)
	if !ok {
		// Not "timeout": the probe answers "no" both when the host stays
		// silent and when the socket could not be opened at all, and calling
		// that a timeout would send the user looking at the node instead of
		// at ICMP.
		return 0, false, "icmp_unavailable", config.PingTypeICMP
	}
	return ms, true, "", config.PingTypeICMP
}

// pingByProtocol is today's behaviour: the probe is picked by what the node
// speaks.
func pingByProtocol(entry config.ProxyEntry, keyedWGAllowed bool) (int64, bool, string, string) {
	switch strings.ToUpper(strings.TrimSpace(entry.Type)) {
	case "WIREGUARD", "AMNEZIAWG":
		if keyedWGAllowed {
			raw, err := json.Marshal(entry)
			if err != nil {
				return 0, false, "probe_error", "wg_handshake"
			}
			ms, ok, reason := PingWireGuardHandshake(string(raw))
			return ms, ok, reason, "wg_handshake"
		}
		// Tunnel is up — the keyed probe would attack the live session. Fall
		// back to the keyless liveness check.
		ms, ok, reason := pingWireGuardProbe(entry.IP, entry.Port)
		return ms, ok, reason, "wg_liveness"
	case "HYSTERIA2":
		return pingHysteria2Probe(entry.IP, entry.Port, hysteria2QUICOptionsForEntry(entry))
	default:
		ms, ok, reason := pingTCPProbe(entry.IP, entry.Port)
		return ms, ok, reason, "tcp"
	}
}

// proxyConfigFromEntry narrows a stored profile entry to what the config
// builders read.
func proxyConfigFromEntry(entry config.ProxyEntry) ProxyConfig {
	return ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Username: entry.Username,
		Password: entry.Password,
		URI:      entry.URI,
		Extra:    entry.Extra,
	}
}
