package mobile

import (
	"encoding/json"
	"sync/atomic"
	"testing"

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
		if ep.IP == "45.145.59.107" {
			return PingResult{Reachable: false, Reason: "timeout"}
		}
		return PingResult{Reachable: true, LatencyMs: 55, CheckType: "tcp"}
	}

	pingRaw, err := PingEntry(string(rawPair), "")
	if err != nil {
		t.Fatalf("PingEntry: %v", err)
	}
	var pingRes PingResult
	if err := json.Unmarshal([]byte(pingRaw), &pingRes); err != nil {
		t.Fatal(err)
	}
	if !pingRes.Reachable || pingRes.LatencyMs != 55 {
		t.Fatalf("PingEntry = %+v, want Reachable=true LatencyMs=55", pingRes)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 parallel relay pings, got %d", calls.Load())
	}

	resolvedRaw, err := ResolveAutoCandidates(string(rawPair), t.TempDir(), 5000, false)
	if err != nil {
		t.Fatalf("ResolveAutoCandidates: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected cached relay order with 0 extra pings, calls=%d", calls.Load())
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
}
