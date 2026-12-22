package mobile

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	singjson "github.com/sagernet/sing/common/json"
)

const redirectTestURI = "vless://11111111-1111-1111-1111-111111111111@1.2.3.4:443?security=tls&type=tcp#redirect"

func buildRedirectRules(t *testing.T, opts BuildOptions) []map[string]any {
	t.Helper()
	out, err := BuildSingBoxConfigV2(redirectTestURI, t.TempDir(), encodeOptions(opts))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	route, _ := m["route"].(map[string]any)
	raw, _ := route["rules"].([]any)
	rules := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		if rm, ok := r.(map[string]any); ok {
			rules = append(rules, rm)
		}
	}
	return rules
}

// indexOfRedirectRule returns the position of the first browser-ad-block
// redirect rule (any rule carrying a destination override).
func indexOfRedirectRule(rules []map[string]any) int {
	for i, r := range rules {
		if _, ok := r["override_address"]; ok {
			return i
		}
	}
	return -1
}

func redirectRules(rules []map[string]any) []map[string]any {
	var out []map[string]any
	for _, r := range rules {
		if _, ok := r["override_address"]; ok {
			out = append(out, r)
		}
	}
	return out
}

func stringSlice(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func firstString(v any) string {
	list, _ := v.([]any)
	if len(list) == 0 {
		return ""
	}
	s, _ := list[0].(string)
	return s
}

func TestBrowserAdBlockRedirect_Shape(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{
		BrowserAdBlock:     true,
		BrowserAdBlockPort: 8130,
		BrowserAdBlockApps: "com.android.chrome",
	})
	rr := redirectRules(rules)
	if len(rr) != 2 {
		t.Fatalf("expected 2 redirect rules (browser MITM + non-browser passthrough), got %d: %v", len(rr), rr)
	}
	// Rule 0: eligible browsers -> MITM (:8130).
	mitmRule := rr[0]
	if got := firstString(mitmRule["ip_cidr"]); got != BrowserAdBlockProxyHost()+"/32" {
		t.Errorf("mitm ip_cidr = %q, want %q", got, BrowserAdBlockProxyHost()+"/32")
	}
	if ports, _ := mitmRule["port"].([]any); len(ports) != 1 || ports[0].(float64) != 8130 {
		t.Errorf("mitm port = %v, want [8130]", mitmRule["port"])
	}
	if got := firstString(mitmRule["network"]); got != "tcp" {
		t.Errorf("mitm network = %v, want [tcp]", mitmRule["network"])
	}
	if pkgs := stringSlice(mitmRule["package_name"]); len(pkgs) != 1 || pkgs[0] != "com.android.chrome" {
		t.Errorf("mitm package_name = %v, want [com.android.chrome]", mitmRule["package_name"])
	}
	if mitmRule["action"] != "route" || mitmRule["outbound"] != "direct" {
		t.Errorf("mitm action/outbound = %v/%v, want route/direct", mitmRule["action"], mitmRule["outbound"])
	}
	if mitmRule["override_address"] != "127.0.0.1" || mitmRule["override_port"] != float64(8130) {
		t.Errorf("mitm override = %v:%v, want 127.0.0.1:8130", mitmRule["override_address"], mitmRule["override_port"])
	}

	// Rule 1: catch-all (non-browser apps & unknown UIDs) -> passthrough (:18130, NO MITM).
	passRule := rr[1]
	if _, hasPkg := passRule["package_name"]; hasPkg {
		t.Errorf("catch-all passthrough rule must not restrict package_name: %v", passRule)
	}
	if passRule["override_address"] != "127.0.0.1" || passRule["override_port"] != float64(BrowserAdBlockSocksPort) {
		t.Errorf("passthrough override = %v:%v, want 127.0.0.1:%d", passRule["override_address"], passRule["override_port"], BrowserAdBlockSocksPort)
	}
}

// Fail-safe: when no MITM-compatible browser packages are supplied, native apps
// must still pass through without MITM (override_port=BrowserAdBlockSocksPort),
// and zero rules may point at the MITM listener port.
func TestBrowserAdBlockRedirect_EmptyBrowserListIsFailSafePassthrough(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{BrowserAdBlock: true, BrowserAdBlockPort: 8130})
	rr := redirectRules(rules)
	if len(rr) != 1 {
		t.Fatalf("expected 1 passthrough redirect rule, got %d: %v", len(rr), rr)
	}
	if rr[0]["override_port"] != float64(BrowserAdBlockSocksPort) {
		t.Errorf("override_port = %v, want passthrough %d", rr[0]["override_port"], BrowserAdBlockSocksPort)
	}
}

// A missing port must not emit a rule pointing at port 0: an APK built against
// an older wrapper sends no browserAdBlockPort at all, and a silently dead
// redirect is worse than the documented default.
func TestBrowserAdBlockRedirect_DefaultsPortWhenUnset(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{
		BrowserAdBlock:     true,
		BrowserAdBlockApps: "com.android.chrome",
	})
	i := indexOfRedirectRule(rules)
	if i < 0 {
		t.Fatal("no redirect rule emitted")
	}
	if rules[i]["override_port"] != float64(defaultBrowserAdBlockPort) {
		t.Errorf("override_port = %v, want %d", rules[i]["override_port"], defaultBrowserAdBlockPort)
	}
}

// Non-browser IntoVpnApps (Discord, YouTube, Steam, etc.) that honor
// VpnService.setHttpProxy must NOT hit MITM and must NOT lose forced-VPN
// routing in Smart mode: they redirect to the dedicated passthrough inbound
// (:18135) which routes unconditionally to `proxy`.
func TestBrowserAdBlockRedirect_IntoVpnAppsUseVpnPassthroughInbound(t *testing.T) {
	opts := BuildOptions{
		SmartMode:          true,
		BidirectionalRules: true,
		BrowserAdBlock:     true,
		BrowserAdBlockPort: 8130,
		BrowserAdBlockApps: "com.android.chrome",
		IntoVpnApps:        "com.discord,com.google.android.youtube,com.android.chrome",
	}
	rules := buildRedirectRules(t, opts)
	rr := redirectRules(rules)
	if len(rr) != 3 {
		t.Fatalf("expected 3 redirect rules (browser MITM, IntoVpn passthrough, catch-all passthrough), got %d: %v", len(rr), rr)
	}
	// Rule 0: Chrome -> MITM (:8130).
	if rr[0]["override_port"] != float64(8130) {
		t.Errorf("rule[0] override_port = %v, want 8130", rr[0]["override_port"])
	}
	// Rule 1: Discord + YouTube (Chrome excluded!) -> VPN passthrough (:18135).
	if rr[1]["override_port"] != float64(BrowserAdBlockVpnPassthroughPort) {
		t.Errorf("rule[1] override_port = %v, want %d", rr[1]["override_port"], BrowserAdBlockVpnPassthroughPort)
	}
	vpnPkgs := stringSlice(rr[1]["package_name"])
	if len(vpnPkgs) != 2 || vpnPkgs[0] != "com.discord" || vpnPkgs[1] != "com.google.android.youtube" {
		t.Errorf("rule[1] package_name = %v, want [com.discord com.google.android.youtube]", vpnPkgs)
	}
	// Rule 2: catch-all -> general passthrough (:18130).
	if rr[2]["override_port"] != float64(BrowserAdBlockSocksPort) {
		t.Errorf("rule[2] override_port = %v, want %d", rr[2]["override_port"], BrowserAdBlockSocksPort)
	}
	// Verify inbound rule routes browser-adblock-vpn-in -> proxy.
	foundInboundRule := false
	for _, r := range rules {
		if in := stringSlice(r["inbound"]); len(in) == 1 && in[0] == browserAdBlockVpnInboundTag && r["outbound"] == "proxy" {
			foundInboundRule = true
		}
	}
	if !foundInboundRule {
		t.Fatalf("missing inbound=%q -> proxy rule in %v", browserAdBlockVpnInboundTag, rules)
	}
	// Verify inbound listener exists in config.
	cfg := buildForOptions(t, opts)
	foundInbound := false
	for _, in := range cfg.Inbounds {
		if in.Tag == browserAdBlockVpnInboundTag && in.Listen == "127.0.0.1" && in.ListenPort == BrowserAdBlockVpnPassthroughPort {
			foundInbound = true
		}
	}
	if !foundInbound {
		t.Fatalf("missing %q inbound on 127.0.0.1:%d, inbounds=%+v", browserAdBlockVpnInboundTag, BrowserAdBlockVpnPassthroughPort, cfg.Inbounds)
	}
}

func TestBrowserAdBlockRedirect_AbsentWhenOff(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{})
	if i := indexOfRedirectRule(rules); i >= 0 {
		t.Fatalf("redirect rule emitted with BrowserAdBlock off: %v", rules[i])
	}
}

// The whole point of the change: a blocked app must be rejected before its
// traffic is handed to the MITM, and the redirect must win over the into-VPN
// rules — otherwise `domain X -> proxy` would ship the browser's connection to
// the local proxy address off to the remote server.
func TestBrowserAdBlockRedirect_BetweenBlockedAndIntoVpn(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{
		SmartMode:          true,
		BrowserAdBlock:     true,
		BrowserAdBlockApps: "com.android.chrome",
		BlockedApps:        "com.blocked",
		IntoVpnApps:        "com.discord",
	})
	block := indexOfPackageRule(rules, "reject")
	firstRedirect, lastRedirect := -1, -1
	intoVpn := -1
	for i, r := range rules {
		if _, ok := r["override_address"]; ok {
			if firstRedirect < 0 {
				firstRedirect = i
			}
			lastRedirect = i
		}
		if r["action"] == "route" && r["outbound"] == "proxy" && len(stringSlice(r["package_name"])) > 0 {
			intoVpn = i
		}
	}
	if block < 0 || firstRedirect < 0 || intoVpn < 0 {
		t.Fatalf("missing rules: block=%d firstRedirect=%d intoVpn=%d", block, firstRedirect, intoVpn)
	}
	if !(block < firstRedirect && lastRedirect < intoVpn) {
		t.Fatalf("want block < redirects < intoVpn, got block=%d redirects=[%d..%d] intoVpn=%d", block, firstRedirect, lastRedirect, intoVpn)
	}
}

// The redirect must also stay ahead of the domain rules that sniff feeds:
// excluded domains route to `direct` by hostname, and the browser's CONNECT to
// the local proxy address sniffs as the *target* host.
func TestBrowserAdBlockRedirect_AheadOfDomainRules(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{
		BrowserAdBlock:  true,
		ExcludedDomains: "yandex.ru",
	})
	redirect := indexOfRedirectRule(rules)
	if redirect < 0 {
		t.Fatal("no redirect rule emitted")
	}
	for i, r := range rules {
		sufs, _ := r["domain_suffix"].([]any)
		if len(sufs) > 0 && i < redirect {
			t.Fatalf("domain rule at %d sits ahead of the redirect at %d: %v", i, redirect, r)
		}
	}
}

// Kill-switch panic blackholes app traffic. The redirect carries an ip_cidr and
// routes to `direct`, which is exactly the shape applyKillSwitch preserves for
// the LAN / server-IP bypass — so it needs an explicit carve-out, or the
// browser would keep reaching the MITM and only fail once its upstream hits
// final=block.
func TestBrowserAdBlockRedirect_RejectedInPanic(t *testing.T) {
	rules := buildRedirectRules(t, BuildOptions{
		BrowserAdBlock:  true,
		KillSwitchArmed: true,
		KillSwitchPanic: true,
	})
	i := indexOfRedirectRule(rules)
	if i >= 0 {
		t.Fatalf("redirect survived panic mode with its override intact: %v", rules[i])
	}
	found := false
	for _, r := range rules {
		if ports, ok := r["port"].([]any); ok && len(ports) == 1 && ports[0] == float64(defaultBrowserAdBlockPort) {
			found = true
			if r["action"] != "reject" {
				t.Errorf("redirect rule in panic: action = %v, want reject", r["action"])
			}
			if _, ok := r["outbound"]; ok {
				t.Errorf("redirect rule in panic still carries an outbound: %v", r)
			}
		}
	}
	if !found {
		t.Fatal("redirect rule vanished in panic mode instead of turning into a reject")
	}
}

// The redirect address must stay inside the TUN prefix and must not be the TUN
// address itself: the kernel answers its own address locally, so a CONNECT to
// it would never enter the tunnel and the app identity would be lost again —
// the exact defect this change fixes.
func TestBrowserAdBlockProxyHost_InsideTunPrefix(t *testing.T) {
	prefix, err := netip.ParsePrefix(mobileTunIPv4)
	if err != nil {
		t.Fatalf("parse tun prefix %q: %v", mobileTunIPv4, err)
	}
	host, err := netip.ParseAddr(BrowserAdBlockProxyHost())
	if err != nil {
		t.Fatalf("parse redirect host %q: %v", BrowserAdBlockProxyHost(), err)
	}
	if !prefix.Contains(host) {
		t.Fatalf("redirect host %s is outside the TUN prefix %s", host, prefix)
	}
	if host == prefix.Addr() {
		t.Fatalf("redirect host %s is the TUN address itself", host)
	}
}

// The pinned core decodes options with DisallowUnknownFields and validates
// action options per action, so a misplaced override_* is a dead engine rather
// than an ignored knob. Both live shapes have to survive that: the redirect as
// emitted, and the reject it becomes under kill-switch panic.
func TestBrowserAdBlockRedirect_CoreAcceptsConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts BuildOptions
	}{
		{"redirect-scoped", BuildOptions{
			SmartMode:          true,
			BidirectionalRules: true,
			BrowserAdBlock:     true,
			BrowserAdBlockPort: 8130,
			BrowserAdBlockApps: "com.android.chrome",
			IntoVpnApps:        "com.discord,com.google.android.youtube",
			AdBlock:            true,
			ExcludedDomains:    "wildberries.ru,1.2.3.4",
			IntoVpnDomains:     "hoyoverse.com",
		}},
		{"redirect-failsafe-empty-browsers", BuildOptions{BrowserAdBlock: true, BrowserAdBlockPort: 8130}},
		{"panic", BuildOptions{
			BrowserAdBlock:     true,
			BrowserAdBlockApps: "com.android.chrome",
			IntoVpnApps:        "com.discord",
			SmartMode:          true,
			KillSwitchArmed:    true,
			KillSwitchPanic:    true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := BuildSingBoxConfigV2(redirectTestURI, t.TempDir(), encodeOptions(tc.opts))
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			var parsed option.Options
			ctx := include.Context(context.Background())
			if err := singjson.UnmarshalContext(ctx, []byte(out), &parsed); err != nil {
				t.Fatalf("pinned core rejected the config: %v\nconfig: %s", err, out)
			}
		})
	}
}

// The core hijacks EVERY TCP connection addressed to the TUN's DNS address as
// DNS — by address, without looking at the port (protocol/tun/inbound.go:
// `slices.Contains(t.dnsHijackAddress, destination.Addr)`). A redirect host
// equal to that address therefore never reaches the route rules: the browser's
// CONNECT is fed to the DNS-over-TCP reader, which takes its first two bytes
// for a message length and waits forever. The host must stay clear of it.
//
// The expected address is taken from sing-tun itself rather than restated here,
// so the test keeps testing the real coupling if upstream changes the formula.
func TestBrowserAdBlockProxyHost_NotDNSHijackAddress(t *testing.T) {
	prefix, err := netip.ParsePrefix(mobileTunIPv4)
	if err != nil {
		t.Fatalf("parse tun prefix %q: %v", mobileTunIPv4, err)
	}
	dnsAddresses, err := (&tun.Options{Inet4Address: []netip.Prefix{prefix}}).Inet4DNSAddress()
	if err != nil {
		t.Fatalf("tun DNS address for %s: %v", prefix, err)
	}
	host, err := netip.ParseAddr(BrowserAdBlockProxyHost())
	if err != nil {
		t.Fatalf("parse redirect host %q: %v", BrowserAdBlockProxyHost(), err)
	}
	for _, dns := range dnsAddresses {
		if host == dns {
			t.Fatalf("redirect host %s is the TUN DNS hijack address: every TCP connection to it is read as DNS, so the redirect rule never runs", host)
		}
	}
}
