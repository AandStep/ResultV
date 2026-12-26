package proxy

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"resultproxy-wails/internal/config"
)

func TestBlockedProviderUAUsesRUBlocklists(t *testing.T) {
	ru := defaultPublicSourceTemplates("ru")
	ua := defaultPublicSourceTemplates("ua")
	if len(ru) == 0 || len(ua) != len(ru) {
		t.Fatalf("expected ua templates (%d) to match ru (%d)", len(ua), len(ru))
	}
	for i := range ru {
		if ua[i] != ru[i] {
			t.Fatalf("ua[%d] = %q, want %q", i, ua[i], ru[i])
		}
	}
}

func TestSmartRelayIsLocalOrNonRoutableAddr(t *testing.T) {
	local := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.5.4",
		"192.168.1.42",
		"169.254.10.20",
		"224.0.0.251",
		"0.0.0.0",
		"::1",
		"fe80::1",
		"fc00::1",
		"ff02::1",
		"2001::1",
		"::ffff:192.168.0.1",
	}
	for _, s := range local {
		addr := netip.MustParseAddr(s)
		if !isLocalOrNonRoutableAddr(addr) {
			t.Errorf("expected %s to be treated as local/non-routable", s)
		}
	}
	public := []string{
		"1.1.1.1",
		"8.8.8.8",
		"198.51.100.1",
		"2606:4700:4700::1111",
	}
	for _, s := range public {
		addr := netip.MustParseAddr(s)
		if isLocalOrNonRoutableAddr(addr) {
			t.Errorf("expected %s to be treated as public routable", s)
		}
	}
}

func TestRealityMLKEMCachePersistsHashedKeys(t *testing.T) {
	dir := t.TempDir()

	realityMLKEM.Lock()
	origMap := realityMLKEM.m
	origPath := realityMLKEM.cachePath
	realityMLKEM.m = map[string]bool{}
	realityMLKEM.cachePath = ""
	realityMLKEM.Unlock()
	defer func() {
		realityMLKEM.Lock()
		realityMLKEM.m = origMap
		realityMLKEM.cachePath = origPath
		realityMLKEM.Unlock()
	}()

	LoadRealityMLKEMCache(dir)
	node := ProxyConfig{
		Type:  "VLESS",
		IP:    "203.0.113.55",
		Port:  443,
		Extra: json.RawMessage(`{"security":"reality","pbk":"secret-pub-key","sid":"abcd"}`),
	}
	key := realityNodeKey(node)
	if key == "" {
		t.Fatal("expected non-empty reality node key")
	}
	rememberRealityMLKEM(key, true)

	// Wait briefly for async persistence goroutine.
	path := filepath.Join(dir, realityMLKEMCacheFileName)
	deadline := time.Now().Add(2 * time.Second)
	var raw []byte
	var err error
	for time.Now().Before(deadline) {
		raw, err = os.ReadFile(path)
		if err == nil && len(raw) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("expected persisted cache file at %s: %v", path, err)
	}
	if strings.Contains(string(raw), "203.0.113.55") || strings.Contains(string(raw), "secret-pub-key") {
		t.Fatalf("persisted ML-KEM cache must not contain plaintext host or pbk: %s", string(raw))
	}

	// Simulate fresh process restart: wipe in-memory map & path, then reload.
	realityMLKEM.Lock()
	realityMLKEM.m = map[string]bool{}
	realityMLKEM.cachePath = ""
	realityMLKEM.Unlock()

	LoadRealityMLKEMCache(dir)
	need, known := knownRealityMLKEM(key)
	if !known || !need {
		t.Fatalf("after reload: got need=%v known=%v, want true/true", need, known)
	}
}

func TestAutoSweepCacheHitAndInvalidateOnFailure(t *testing.T) {
	oldTCP, oldTLS, oldStore := pingTCPProbe, autoTLSProbe, nodeStats()
	defer func() {
		pingTCPProbe, autoTLSProbe = oldTCP, oldTLS
		SetNodeStatStore(oldStore)
	}()
	SetNodeStatStore(NewNodeStatStore(t.TempDir()))

	var tcpCalls atomic.Int32
	pingTCPProbe = func(ip string, _ int) (int64, bool, string) {
		tcpCalls.Add(1)
		if ip == "fast" {
			return 20, true, ""
		}
		return 80, true, ""
	}
	autoTLSProbe = func(ip string, _ int, _ string, _ []string) (int64, bool, string) {
		if ip == "fast" {
			return 20, true, ""
		}
		return 80, true, ""
	}

	nodes := mkNodes("slow", "fast")
	got1, diag1 := RankAutoCandidates(context.Background(), nodes, "")
	if len(got1) != 2 || got1[0].IP != "fast" || diag1.FromCache {
		t.Fatalf("first sweep = %+v (fromCache=%v)", got1, diag1.FromCache)
	}
	callsAfterFirst := tcpCalls.Load()

	got2, diag2 := RankAutoCandidates(context.Background(), nodes, "")
	if len(got2) != 2 || got2[0].IP != "fast" || !diag2.FromCache {
		t.Fatalf("second sweep should hit cache: fromCache=%v got=%+v", diag2.FromCache, got2)
	}
	if tcpCalls.Load() != callsAfterFirst {
		t.Fatalf("cached sweep must not re-probe TCP: got %d vs %d", tcpCalls.Load(), callsAfterFirst)
	}

	// Recording a connect failure must invalidate the cache.
	RecordConnectOutcome(AutoNodeKey(nodes[1]), false, "connect_failed")
	_, diag3 := RankAutoCandidates(context.Background(), nodes, "")
	if diag3.FromCache {
		t.Fatal("sweep after connect failure must not serve stale cache")
	}
	if tcpCalls.Load() <= callsAfterFirst {
		t.Fatal("expected fresh probes after cache invalidation")
	}
}

func TestOrderMembersForProbePrioritizesHealthyOverFailed(t *testing.T) {
	oldStore := nodeStats()
	defer SetNodeStatStore(oldStore)
	store := NewNodeStatStore(t.TempDir())
	SetNodeStatStore(store)

	nodes := mkNodes("dead", "unknown", "healthy-slow", "healthy-fast")
	store.RecordConnect(AutoNodeKey(nodes[0]), false, "connect_failed")
	store.RecordProbe(AutoNodeKey(nodes[2]), 120, 5, true, "")
	store.RecordProbe(AutoNodeKey(nodes[3]), 30, 5, true, "")

	ordered := orderMembersForProbe(nodes, "")
	got := []string{ordered[0].IP, ordered[1].IP, ordered[2].IP, ordered[3].IP}
	want := []string{"healthy-fast", "healthy-slow", "unknown", "dead"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestPriorityPingBypassesFullPingEngineSem(t *testing.T) {
	orig := pingThroughNodeProbe
	defer func() { pingThroughNodeProbe = orig }()

	pingThroughNodeProbe = func(_ context.Context, _ ProxyConfig, _, _ string) (int64, bool, string) {
		return 35, true, ""
	}

	// Fill all semaphore slots to simulate a background server-list sweep.
	for i := 0; i < pingEngineMaxConcurrency; i++ {
		pingEngineSem <- struct{}{}
	}
	defer func() {
		for i := 0; i < pingEngineMaxConcurrency; i++ {
			<-pingEngineSem
		}
	}()

	entry := config.ProxyEntry{
		Name: "🇳🇱 Нидерланды | Каскад XHTTP",
		IP:   "45.145.59.107",
		Port: 8443,
		Type: "VLESS",
	}
	raw, _ := json.Marshal(entry)

	done := make(chan bool, 1)
	go func() {
		ms, ok, _, checkType := PingNode(string(raw), PingOptions{
			Type:     config.PingTypeAuto,
			Timeout:  time.Second,
			Priority: true,
		}, true)
		done <- (ok && ms == 35 && checkType == cascadeStage)
	}()

	select {
	case ok := <-done:
		if !ok {
			t.Fatal("priority cascade ping did not succeed")
		}
	case <-time.After(time.Second):
		t.Fatal("priority cascade ping blocked on full pingEngineSem")
	}
}

func TestBackgroundListAutoPingOnCascadeStaysLightweight(t *testing.T) {
	origTCP := pingTCPProbe
	origEngine := pingThroughNodeProbe
	defer func() {
		pingTCPProbe = origTCP
		pingThroughNodeProbe = origEngine
	}()

	pingTCPProbe = func(_ string, _ int) (int64, bool, string) { return 19, true, "" }
	pingThroughNodeProbe = func(_ context.Context, _ ProxyConfig, _, _ string) (int64, bool, string) {
		t.Fatal("background non-priority list auto ping must not spin up a sing-box engine")
		return 0, false, ""
	}

	entry := config.ProxyEntry{
		Name: "🇳🇱 Нидерланды | Каскад XHTTP",
		IP:   "45.145.59.107",
		Port: 8443,
		Type: "VLESS",
	}
	raw, _ := json.Marshal(entry)

	ms, ok, _, checkType := PingNode(string(raw), PingOptions{
		Type:     config.PingTypeAuto,
		Timeout:  time.Second,
		Priority: false,
	}, true)
	if !ok || ms != 19 || checkType != "tcp" {
		t.Fatalf("got (%d, %v, %q), want (19, true, tcp)", ms, ok, checkType)
	}
}

func TestRouterBlockedDomainsVersionAndCache(t *testing.T) {
	r := NewRouter()
	v0 := r.BlockedDomainsVersion()
	if v0 == 0 {
		t.Fatal("expected initial blocked domains version > 0")
	}
	r.SetBlockedDomains([]string{"Example.COM", "*.test.org", "example.com"})
	v1 := r.BlockedDomainsVersion()
	if v1 <= v0 {
		t.Fatalf("expected version increment: v0=%d v1=%d", v0, v1)
	}
	got := r.GetBlockedDomains()
	if len(got) != 2 || got[0] != "example.com" || got[1] != "test.org" {
		t.Fatalf("unexpected normalized cached blocked domains: %v", got)
	}
}

func TestMatchSmartPackagesTVYouTubeClients(t *testing.T) {
	pkgs := []string{
		"org.smarttube.stable",
		"org.smarttube.beta",
		"ru.sberdevices.startube",
		"com.liskovsoft.smarttubetv",
		"com.google.android.youtube.tv",
		"ru.sberbankmobile",
	}
	got := MatchSmartPackages(pkgs, func(host string) bool { return host == "youtube.com" })
	want := []string{
		"org.smarttube.stable",
		"org.smarttube.beta",
		"ru.sberdevices.startube",
		"com.liskovsoft.smarttubetv",
		"com.google.android.youtube.tv",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%q, want %q", i, got[i], want[i])
		}
	}
}
