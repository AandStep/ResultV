package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

func TestFetchSubscriptionCollapsesCascadeRelayPairWithoutAuto(t *testing.T) {
	vlessNode := func(tag, host string, port int) string {
		return `{"tag":"` + tag + `","protocol":"vless","settings":{"vnext":[{"address":"` + host +
			`","port":` + itoa(port) +
			`,"users":[{"id":"af815621-b245-4149-89da-dd184cfc4b3d","encryption":"none"}]}]},` +
			`"streamSettings":{"network":"xhttp","security":"tls"}}`
	}
	hy2Node := func(tag, host string, port int) string {
		return `{"tag":"` + tag + `","protocol":"hysteria","settings":{"address":"` + host +
			`","port":` + itoa(port) + `,"version":2},` +
			`"streamSettings":{"network":"hysteria","security":"tls","hysteriaSettings":{"version":2,"auth":"pw"}}}`
	}
	svc := `{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}`
	bal := func(remarks string, nodes ...string) string {
		return `{"remarks":"` + remarks + `","routing":{"balancers":[{"tag":"bal","selector":["proxy"],"fallbackTag":"proxy","strategy":{"type":"leastPing"}}],"rules":[{"type":"field","network":"tcp,udp","balancerTag":"bal"}]},"outbounds":[` + strings.Join(nodes, ",") + `,` + svc + `]}`
	}

	body := "[" + strings.Join([]string{
		bal("⚡ Авто | Каскад",
			vlessNode("proxy", "45.145.59.107", 8443),
			hy2Node("proxy-2", "93.188.187.44", 8443),
		),
		bal("🇳🇱 Нидерланды | Каскад XHTTP",
			vlessNode("proxy", "45.145.59.107", 8443),
			vlessNode("proxy-2", "93.188.187.44", 8443),
		),
		bal("🇩🇪 Германия | Каскад Hysteria2",
			hy2Node("proxy", "45.145.59.107", 443),
			hy2Node("proxy-2", "93.188.187.44", 443),
		),
	}, ",") + "]"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	res, err := NewApp().fetchSubscriptionFromURL(ts.URL, true)
	if err != nil {
		t.Fatalf("fetchSubscriptionFromURL: %v", err)
	}

	// Visible rows: 1 AUTO ("⚡ Авто | Каскад") + 2 regular relay-pair servers.
	if got := visibleSubscriptionCount(res.Entries); got != 3 {
		t.Fatalf("visibleSubscriptionCount = %d, want 3", got)
	}

	byName := map[string]config.ProxyEntry{}
	for _, e := range res.Entries {
		if e.Name == "⚡ Авто | Каскад" || e.Name == "🇳🇱 Нидерланды | Каскад XHTTP" || e.Name == "🇩🇪 Германия | Каскад Hysteria2" {
			byName[e.Name] = e
		}
	}

	if byName["⚡ Авто | Каскад"].Type != "AUTO" {
		t.Fatalf("cascade auto head type = %q, want AUTO", byName["⚡ Авто | Каскад"].Type)
	}

	nl := byName["🇳🇱 Нидерланды | Каскад XHTTP"]
	if nl.Type != "VLESS" {
		t.Fatalf("NL relay pair type = %q, want VLESS (not AUTO)", nl.Type)
	}
	if nl.Country != "nl" {
		t.Fatalf("NL relay pair country = %q, want nl", nl.Country)
	}
	nlEps := proxy.RelayEntriesFromEntry(nl)
	if len(nlEps) != 2 || nlEps[0].IP != "45.145.59.107" || nlEps[1].IP != "93.188.187.44" {
		t.Fatalf("NL relay endpoints = %+v", nlEps)
	}

	de := byName["🇩🇪 Германия | Каскад Hysteria2"]
	if de.Type != "HYSTERIA2" {
		t.Fatalf("DE relay pair type = %q, want HYSTERIA2 (not AUTO)", de.Type)
	}
	deEps := proxy.RelayEntriesFromEntry(de)
	if len(deEps) != 2 || deEps[0].Port != 443 || deEps[1].Port != 443 {
		t.Fatalf("DE relay endpoints = %+v", deEps)
	}
}

func TestRelayPairPingCachesBestAndNeverReturnsEmptyCandidates(t *testing.T) {
	cm := config.NewManager(config.NewCryptoServiceWithID("relay-pair-test"))
	if err := cm.Init(t.TempDir()); err != nil {
		t.Fatalf("config init: %v", err)
	}
	app := NewApp()
	app.config = cm

	pair := proxy.BuildRelayPairEntry(proxy.AutoGroup{
		Name: "🇳🇱 Нидерланды | Каскад XHTTP",
		Members: []config.ProxyEntry{
			{ID: "m1", Name: "NL", IP: "45.145.59.107", Port: 8443, Type: "VLESS"},
			{ID: "m2", Name: "NL", IP: "93.188.187.44", Port: 8443, Type: "VLESS"},
		},
	}, "relay-nl-1", "https://sub.example/s/1", "ResultV")

	cfg := cm.GetConfig()
	cfg.Proxies = []config.ProxyEntry{pair}
	if err := cm.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	app.relayPingOverride = func(ep config.ProxyEntry, opts proxy.PingOptions) proxy.PingResultDTO {
		calls.Add(1)
		if ep.IP == "45.145.59.107" {
			return proxy.PingResultDTO{Reachable: false, Reason: "timeout"}
		}
		return proxy.PingResultDTO{Reachable: true, LatencyMs: 42}
	}

	// 1. PingProxy pings both relays in parallel and returns the working backup.
	res := app.PingProxy(pair.ID, pair.IP, pair.Port, pair.Type)
	if !res.Reachable || res.LatencyMs != 42 {
		t.Fatalf("PingProxy = %+v, want Reachable=true LatencyMs=42", res)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 parallel relay pings, got %d", calls.Load())
	}

	// 2. ResolveAutoCandidates reuses the fresh cache with 0 extra pings and puts
	// the working backup relay first.
	cands := app.ResolveAutoCandidates(pair.ID)
	if calls.Load() != 2 {
		t.Fatalf("ResolveAutoCandidates should use fresh cache without re-pinging, calls=%d", calls.Load())
	}
	if len(cands) != 2 || cands[0].IP != "93.188.187.44" || cands[1].IP != "45.145.59.107" {
		t.Fatalf("ResolveAutoCandidates order = %+v", cands)
	}
	if proxy.HasRelayEndpoints(cands[0]) {
		t.Fatal("resolved candidate must strip relay_endpoints from Extra")
	}

	// 3. Even when both relays fail ping, ResolveAutoCandidates still returns
	// both endpoints instead of blocking connect on an empty ping.
	app.setRelayCache(pair.ID, relayPairCacheEntry{})
	app.relayPingOverride = func(ep config.ProxyEntry, opts proxy.PingOptions) proxy.PingResultDTO {
		return proxy.PingResultDTO{Reachable: false, Reason: "timeout"}
	}
	fallback := app.ResolveAutoCandidates(pair.ID)
	if len(fallback) != 2 || fallback[0].IP != "45.145.59.107" || fallback[1].IP != "93.188.187.44" {
		t.Fatalf("fallback candidates when all pings fail = %+v, want both endpoints", fallback)
	}
}

func TestRelayPairPriorityGraceWindowDoesNotWaitForDeadPeer(t *testing.T) {
	oldGrace := relayPairGraceWindow
	relayPairGraceWindow = 80 * time.Millisecond
	t.Cleanup(func() { relayPairGraceWindow = oldGrace })

	cm := config.NewManager(config.NewCryptoServiceWithID("relay-grace-test"))
	if err := cm.Init(t.TempDir()); err != nil {
		t.Fatalf("config init: %v", err)
	}
	app := NewApp()
	app.config = cm

	pair := proxy.BuildRelayPairEntry(proxy.AutoGroup{
		Name: "🇳🇱 Нидерланды | Каскад XHTTP",
		Members: []config.ProxyEntry{
			{ID: "m1", Name: "NL", IP: "45.145.59.107", Port: 8443, Type: "VLESS"},
			{ID: "m2", Name: "NL", IP: "93.188.187.44", Port: 8443, Type: "VLESS"},
		},
	}, "relay-nl-grace", "https://sub.example/s/1", "ResultV")
	cfg := cm.GetConfig()
	cfg.Proxies = []config.ProxyEntry{pair}
	if err := cm.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	app.relayPingOverride = func(ep config.ProxyEntry, opts proxy.PingOptions) proxy.PingResultDTO {
		if ep.IP == "45.145.59.107" {
			// Dead/blackholed relay hangs for 2s
			time.Sleep(2 * time.Second)
			return proxy.PingResultDTO{Reachable: false, Reason: "timeout"}
		}
		return proxy.PingResultDTO{Reachable: true, LatencyMs: 35}
	}

	start := time.Now()
	cands := app.ResolveAutoCandidates(pair.ID)
	elapsed := time.Since(start)
	if len(cands) != 2 || cands[0].IP != "93.188.187.44" {
		t.Fatalf("expected live relay first, got %+v", cands)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("priority relay resolve waited for dead peer: %v", elapsed)
	}
}

func TestRelayPairICMPListPingDoesNotPoisonConnectCache(t *testing.T) {
	cm := config.NewManager(config.NewCryptoServiceWithID("relay-icmp-poison-test"))
	if err := cm.Init(t.TempDir()); err != nil {
		t.Fatalf("config init: %v", err)
	}
	app := NewApp()
	app.config = cm

	pair := proxy.BuildRelayPairEntry(proxy.AutoGroup{
		Name: "🇳🇱 Нидерланды | Каскад XHTTP",
		Members: []config.ProxyEntry{
			{ID: "m1", Name: "NL", IP: "45.145.59.107", Port: 8443, Type: "VLESS"},
			{ID: "m2", Name: "NL", IP: "93.188.187.44", Port: 8443, Type: "VLESS"},
		},
	}, "relay-nl-icmp", "https://sub.example/s/1", "ResultV")

	cfg := cm.GetConfig()
	cfg.Settings.PingType = config.PingTypeICMP
	cfg.Proxies = []config.ProxyEntry{pair}
	if err := cm.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	var observedConnectTypes []string
	app.relayPingOverride = func(ep config.ProxyEntry, opts proxy.PingOptions) proxy.PingResultDTO {
		if opts.Priority {
			observedConnectTypes = append(observedConnectTypes, opts.Type)
			if ep.IP == "45.145.59.107" {
				return proxy.PingResultDTO{Reachable: false, CheckType: "cascade_https", Reason: "timeout"}
			}
			return proxy.PingResultDTO{Reachable: true, LatencyMs: 48, CheckType: "cascade_https"}
		}
		// Ingress-only ICMP ping reports broken primary as faster than backup.
		if ep.IP == "45.145.59.107" {
			return proxy.PingResultDTO{Reachable: true, LatencyMs: 12, CheckType: "icmp"}
		}
		return proxy.PingResultDTO{Reachable: true, LatencyMs: 55, CheckType: "icmp"}
	}

	_ = app.PingProxy(pair.ID, pair.IP, pair.Port, pair.Type)

	// Connect-time resolve must ignore the unverified ICMP list ping and run
	// an end-to-end PingTypeAuto probe instead.
	cands := app.ResolveAutoCandidates(pair.ID)
	if len(observedConnectTypes) == 0 {
		t.Fatal("expected priority connect probe after ICMP list ping")
	}
	for _, gotType := range observedConnectTypes {
		if gotType != config.PingTypeAuto {
			t.Fatalf("connect probe used ping type %q, want %q", gotType, config.PingTypeAuto)
		}
	}
	if len(cands) != 2 || cands[0].IP != "93.188.187.44" {
		t.Fatalf("expected end-to-end healthy relay first, got %+v", cands)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
