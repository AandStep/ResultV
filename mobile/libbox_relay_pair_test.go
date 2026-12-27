package mobile

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

func TestMobileRelayPairPingAndResolve(t *testing.T) {
	orig := mobileRelayPingFn
	defer func() {
		mobileRelayPingFn = orig
		mobileRelayCacheMu.Lock()
		mobileRelayCache = map[string]mobileRelayCacheEntry{}
		mobileRelayCacheMu.Unlock()
	}()

	pair := proxy.BuildRelayPairEntry(proxy.AutoGroup{
		Name: "🇳🇱 Нидерланды | Каскад XHTTP",
		Members: []config.ProxyEntry{
			{Name: "NL", IP: "45.145.59.107", Port: 8443, Type: "VLESS"},
			{Name: "NL", IP: "93.188.187.44", Port: 8443, Type: "VLESS"},
		},
	}, "", "", "")

	if pair.Type != "VLESS" {
		t.Fatalf("pair.Type = %q, want VLESS", pair.Type)
	}
	rawPair, err := json.Marshal(pair)
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	mobileRelayPingFn = func(ep config.ProxyEntry, opts proxy.PingOptions) PingResult {
		calls.Add(1)
		if !opts.Priority {
			// Background TCP/QUIC list probe: ingress socket on 45.145.59.107
			// responds fast even when its exit leg is dead.
			if ep.IP == "45.145.59.107" {
				return PingResult{Reachable: true, LatencyMs: 42, CheckType: "tcp"}
			}
			return PingResult{Reachable: true, LatencyMs: 55, CheckType: "tcp"}
		}
		// Connect-time end-to-end cascade probe: 45.145.59.107 fails through-node,
		// 93.188.187.44 succeeds end-to-end.
		if ep.IP == "45.145.59.107" {
			return PingResult{Reachable: false, Reason: "timeout", CheckType: "cascade_https"}
		}
		return PingResult{Reachable: true, LatencyMs: 185, CheckType: "cascade_https"}
	}

	pingRaw, err := PingEntry(string(rawPair), "")
	if err != nil {
		t.Fatalf("PingEntry: %v", err)
	}
	var pingRes PingResult
	if err := json.Unmarshal([]byte(pingRaw), &pingRes); err != nil {
		t.Fatal(err)
	}
	if !pingRes.Reachable || pingRes.LatencyMs != 42 {
		t.Fatalf("PingEntry = %+v, want Reachable=true LatencyMs=42", pingRes)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 parallel relay pings, got %d", calls.Load())
	}

	// Background non-end-to-end PingEntry must NOT poison connect-time relay
	// selection: ResolveAutoCandidates must run a priority end-to-end probe.
	resolvedRaw, err := ResolveAutoCandidates(string(rawPair), t.TempDir(), 5000, false)
	if err != nil {
		t.Fatalf("ResolveAutoCandidates: %v", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected priority end-to-end probe after background TCP ping, calls=%d", calls.Load())
	}
	var resolved autoResolveResult
	if err := json.Unmarshal([]byte(resolvedRaw), &resolved); err != nil {
		t.Fatal(err)
	}
	if len(resolved.Candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(resolved.Candidates))
	}
	var first config.ProxyEntry
	if err := json.Unmarshal(resolved.Candidates[0].Entry, &first); err != nil {
		t.Fatal(err)
	}
	if first.IP != "93.188.187.44" {
		t.Fatalf("first candidate IP = %q, want 93.188.187.44", first.IP)
	}

	// Second resolve within TTL should reuse the verified end-to-end cache.
	if _, err := ResolveAutoCandidates(string(rawPair), t.TempDir(), 5000, false); err != nil {
		t.Fatalf("second ResolveAutoCandidates: %v", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected cached verified relay order with 0 extra pings, calls=%d", calls.Load())
	}
}

func TestMobileRelayPairEarlyExitWhenOneRelayHangs(t *testing.T) {
	origCtxFn := mobileRelayPingCtxFn
	origGrace := mobileRelayGraceWindow
	defer func() {
		mobileRelayPingCtxFn = origCtxFn
		mobileRelayGraceWindow = origGrace
		resetMobileRelayCache()
	}()
	resetMobileRelayCache()
	mobileRelayGraceWindow = 80 * time.Millisecond

	pair := proxy.BuildRelayPairEntry(proxy.AutoGroup{
		Name: "🇵🇱 Польша | Каскад Hysteria2",
		Members: []config.ProxyEntry{
			{Name: "PL", IP: "45.145.59.107", Port: 8443, Type: "HYSTERIA2"},
			{Name: "PL", IP: "93.188.187.44", Port: 8443, Type: "HYSTERIA2"},
		},
	}, "", "", "")
	rawPair, err := json.Marshal(pair)
	if err != nil {
		t.Fatal(err)
	}

	var canceled atomic.Bool
	mobileRelayPingCtxFn = func(ctx context.Context, ep config.ProxyEntry, opts proxy.PingOptions) PingResult {
		if ep.IP == "45.145.59.107" {
			select {
			case <-ctx.Done():
				canceled.Store(true)
				return PingResult{Reason: "canceled"}
			case <-time.After(3 * time.Second):
				return PingResult{Reason: "timeout"}
			}
		}
		time.Sleep(20 * time.Millisecond)
		return PingResult{Reachable: true, LatencyMs: 140, CheckType: "cascade_https"}
	}

	start := time.Now()
	resolvedRaw, err := ResolveAutoCandidates(string(rawPair), t.TempDir(), 5000, false)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ResolveAutoCandidates: %v", err)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("expected early exit after grace window, took %v", elapsed)
	}
	var resolved autoResolveResult
	if err := json.Unmarshal([]byte(resolvedRaw), &resolved); err != nil {
		t.Fatal(err)
	}
	var first config.ProxyEntry
	if err := json.Unmarshal(resolved.Candidates[0].Entry, &first); err != nil {
		t.Fatal(err)
	}
	if first.IP != "93.188.187.44" {
		t.Fatalf("first candidate IP = %q, want 93.188.187.44", first.IP)
	}
	time.Sleep(20 * time.Millisecond)
	if !canceled.Load() {
		t.Fatal("expected hanging sibling relay probe context to be canceled after grace window")
	}
}

func TestMobileRelayPairDeduplicatesConcurrentResolves(t *testing.T) {
	origCtxFn := mobileRelayPingCtxFn
	defer func() {
		mobileRelayPingCtxFn = origCtxFn
		resetMobileRelayCache()
	}()
	resetMobileRelayCache()

	pair := proxy.BuildRelayPairEntry(proxy.AutoGroup{
		Name: "🇩🇪 Германия | Каскад XHTTP",
		Members: []config.ProxyEntry{
			{Name: "DE", IP: "45.145.59.107", Port: 9443, Type: "VLESS"},
			{Name: "DE", IP: "93.188.187.44", Port: 9443, Type: "VLESS"},
		},
	}, "", "", "")
	rawPair, err := json.Marshal(pair)
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	mobileRelayPingCtxFn = func(ctx context.Context, ep config.ProxyEntry, opts proxy.PingOptions) PingResult {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		if ep.IP == "93.188.187.44" {
			return PingResult{Reachable: true, LatencyMs: 95, CheckType: "cascade_https"}
		}
		return PingResult{Reachable: true, LatencyMs: 180, CheckType: "cascade_https"}
	}

	dir := t.TempDir()
	resCh := make(chan string, 2)
	errCh := make(chan error, 2)
	go func() {
		raw, err := ResolveAutoCandidates(string(rawPair), dir, 5000, false)
		resCh <- raw
		errCh <- err
	}()
	<-started
	go func() {
		raw, err := ResolveAutoCandidates(string(rawPair), dir, 5000, false)
		resCh <- raw
		errCh <- err
	}()
	time.Sleep(40 * time.Millisecond)
	close(release)

	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent ResolveAutoCandidates[%d]: %v", i, err)
		}
		raw := <-resCh
		var resolved autoResolveResult
		if err := json.Unmarshal([]byte(raw), &resolved); err != nil {
			t.Fatal(err)
		}
		var first config.ProxyEntry
		if err := json.Unmarshal(resolved.Candidates[0].Entry, &first); err != nil {
			t.Fatal(err)
		}
		if first.IP != "93.188.187.44" {
			t.Fatalf("caller[%d] first IP = %q, want 93.188.187.44", i, first.IP)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 total relay probes shared across both callers, got %d", calls.Load())
	}
}
