package mobile

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/sagernet/sing-box/experimental/libbox"

	"resultproxy-wails/internal/proxy"
)

const rulesTestURI = "vless://11111111-1111-1111-1111-111111111111@1.2.3.4:443?security=tls&type=tcp#rules"

// seedAdBlockSRS кладёт в dataDir валидные SRS ad-block списков.
//
// buildAdBlockRuleSets ссылается только на SRS, который лежит на диске И
// разбирается парсером sing-box (adblock_rules.go:88, 137) — иначе битый
// rule_set уронил бы старт движка. Пустой t.TempDir() поэтому даёт конфиг
// вообще без rule_set, и проверка порядка правил теряет свой якорь.
//
// 200 доменов дают ~1.4 КБ, минимум minLocalSRSBytes — 512 байт.
func seedAdBlockSRS(t *testing.T, dataDir string) {
	t.Helper()
	domains := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		domains = append(domains, fmt.Sprintf("ad-%d-tracker-%d.example%d.com", i, i*7919, i%97))
	}
	for _, name := range []string{"ads.srs", "ads-ru.srs"} {
		if err := proxy.CompileSmartSRS(domains, filepath.Join(dataDir, "adblock", name)); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
}

func buildRules(t *testing.T, opts BuildOptions) []map[string]any {
	t.Helper()
	dir := t.TempDir()
	if opts.AdBlock {
		seedAdBlockSRS(t, dir)
	}
	out, err := BuildSingBoxConfigV2(rulesTestURI, dir, encodeOptions(opts))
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

// indexOfPackageRule returns the position of the first rule carrying a
// package_name matcher with the given action, or -1.
func indexOfPackageRule(rules []map[string]any, action string) int {
	for i, r := range rules {
		if r["action"] != action {
			continue
		}
		if _, ok := r["package_name"].([]any); ok {
			return i
		}
	}
	return -1
}

func indexOfAction(rules []map[string]any, action string) int {
	for i, r := range rules {
		if r["action"] == action {
			return i
		}
	}
	return -1
}

// indexOfRuleSet returns the position of the first rule carrying a rule_set
// matcher (the ad-block / Smart-list rules reference rule sets by tag; no
// user rule ever carries rule_set), or -1.
func indexOfRuleSet(rules []map[string]any) int {
	for i, r := range rules {
		if _, ok := r["rule_set"]; ok {
			return i
		}
	}
	return -1
}

func TestBlockedAppsEmitRejectRule(t *testing.T) {
	rules := buildRules(t, BuildOptions{BlockedApps: "com.google.android.youtube"})
	i := indexOfPackageRule(rules, "reject")
	if i < 0 {
		t.Fatal("no package_name reject rule emitted")
	}
	pkgs, _ := rules[i]["package_name"].([]any)
	if len(pkgs) != 1 || pkgs[0] != "com.google.android.youtube" {
		t.Fatalf("package_name = %v", pkgs)
	}
}

// The zero-overhead guarantee: sing-box only resolves the connection owner
// when a rule needs it, so empty lists must emit no package_name rule at all.
func TestEmptyListsEmitNoPackageRules(t *testing.T) {
	rules := buildRules(t, BuildOptions{})
	for _, r := range rules {
		if _, ok := r["package_name"]; ok {
			t.Fatalf("package_name rule emitted for empty lists: %v", r)
		}
	}
}

func TestIntoVpnAppsOnlyInSmart(t *testing.T) {
	global := buildRules(t, BuildOptions{IntoVpnApps: "com.discord"})
	if i := indexOfPackageRule(global, "route"); i >= 0 {
		t.Fatalf("into-VPN rule emitted in Global mode: %v", global[i])
	}
	smart := buildRules(t, BuildOptions{SmartMode: true, IntoVpnApps: "com.discord"})
	i := indexOfPackageRule(smart, "route")
	if i < 0 {
		t.Fatal("no into-VPN package rule in Smart mode")
	}
	if smart[i]["outbound"] != "proxy" {
		t.Fatalf("outbound = %v, want proxy", smart[i]["outbound"])
	}
}

func TestExcludedDomainsOnlyInGlobal(t *testing.T) {
	global := buildRules(t, BuildOptions{ExcludedDomains: "yandex.ru"})
	if !hasDomainSuffix(global, "yandex.ru") {
		t.Fatal("excluded domain rule missing in Global mode")
	}
	smart := buildRules(t, BuildOptions{SmartMode: true, ExcludedDomains: "yandex.ru"})
	if hasDomainSuffix(smart, "yandex.ru") {
		t.Fatal("excluded domain rule leaked into Smart mode")
	}
}

func hasDomainSuffix(rules []map[string]any, want string) bool {
	for _, r := range rules {
		sufs, _ := r["domain_suffix"].([]any)
		for _, s := range sufs {
			if s == want {
				return true
			}
		}
	}
	return false
}

// Restrictive-first, and after sniff: user rules must sit behind the sniff /
// hijack-dns / port-853 prologue but ahead of the built-in ad-block and
// Smart-list rules, or a built-in rule would win the match first.
func TestUserRuleOrder(t *testing.T) {
	rules := buildRules(t, BuildOptions{
		SmartMode:   true,
		AdBlock:     true,
		BlockedApps: "com.blocked",
		IntoVpnApps: "com.discord",
	})
	sniff := indexOfAction(rules, "sniff")
	block := indexOfPackageRule(rules, "reject")
	route := indexOfPackageRule(rules, "route")
	if sniff < 0 || block < 0 || route < 0 {
		t.Fatalf("missing rules: sniff=%d block=%d route=%d", sniff, block, route)
	}
	if !(sniff < block && block < route) {
		t.Fatalf("want sniff < block < route, got %d %d %d", sniff, block, route)
	}
	// User rules must sit ahead of the built-in ad-block / Smart-list rules,
	// or a built-in rule would win the match before the user's explicit
	// block/route decision ever gets a chance. The ad-block reject rule is
	// the reliable anchor: it's the only rule carrying rule_set, since it
	// references the SRS rule-set tags rather than inline domains.
	// no_adblock (the `play` distribution) compiles the ad-block branch out,
	// so there is no rule_set rule to anchor on and nothing to order against.
	// The sniff/block/route and port-853 invariants below still hold there.
	if adBlockCompiledIn {
		ruleSet := indexOfRuleSet(rules)
		if ruleSet < 0 {
			t.Fatal("no rule_set rule emitted despite AdBlock: true")
		}
		if !(block < ruleSet && route < ruleSet) {
			t.Fatalf("want block < ruleSet and route < ruleSet, got block=%d route=%d ruleSet=%d", block, route, ruleSet)
		}
	}
	// The port-853 DoT reject must keep firing before an into-VPN rule could
	// send port 853 to the proxy and re-introduce the 5s stall it prevents.
	for i, r := range rules {
		if p, ok := r["port"].([]any); ok && len(p) == 1 && p[0] == float64(853) && r["action"] == "reject" {
			if i > block {
				t.Fatalf("port-853 reject at %d is behind user rules at %d", i, block)
			}
		}
	}
}

func TestBlockedDomainsEmitRejectInBothModes(t *testing.T) {
	for _, smart := range []bool{false, true} {
		rules := buildRules(t, BuildOptions{SmartMode: smart, BlockedDomains: "ads.example"})
		found := false
		for _, r := range rules {
			if r["action"] != "reject" {
				continue
			}
			sufs, _ := r["domain_suffix"].([]any)
			for _, s := range sufs {
				if s == "ads.example" {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("blocked domain rule missing (smart=%v)", smart)
		}
	}
}

func isQuicRejectRuleMap(r map[string]any) bool {
	if r["action"] != "reject" || r["method"] != "default" {
		return false
	}
	nets, _ := r["network"].([]any)
	ports, _ := r["port"].([]any)
	return len(nets) == 1 && nets[0] == "udp" && len(ports) == 1 && ports[0] == float64(443)
}

func TestQuicRejectRulesGlobalAndSmart(t *testing.T) {
	t.Run("global_backstop_after_direct_exclusions", func(t *testing.T) {
		dir := t.TempDir()
		raw, err := BuildSingBoxConfigV2(rulesTestURI, dir, encodeOptions(BuildOptions{
			BypassLAN:       true,
			ExcludedDomains: "sberbank.ru",
		}))
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if err := libbox.CheckConfig(raw); err != nil {
			t.Fatalf("sing-box rejected global QUIC config: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		route, _ := m["route"].(map[string]any)
		rawRules, _ := route["rules"].([]any)
		directIdx, quicIdx := -1, -1
		for i, ri := range rawRules {
			r, _ := ri.(map[string]any)
			if r["outbound"] == "direct" {
				if sufs, _ := r["domain_suffix"].([]any); len(sufs) == 1 && sufs[0] == "sberbank.ru" {
					directIdx = i
				}
			}
			if isQuicRejectRuleMap(r) && r["domain"] == nil && r["domain_suffix"] == nil && r["rule_set"] == nil && r["package_name"] == nil {
				quicIdx = i
			}
		}
		if directIdx < 0 || quicIdx < 0 || quicIdx <= directIdx {
			t.Fatalf("want blanket QUIC reject after direct exclusions: direct=%d quic=%d", directIdx, quicIdx)
		}
	})

	t.Run("smart_targeted_and_backstop", func(t *testing.T) {
		dir := t.TempDir()
		opts := BuildOptions{
			SmartMode:               true,
			AdBlock:                 true,
			IntoVpnApps:             "com.google.android.youtube.tv",
			IntoVpnDomains:          "googlevideo.com",
			SmartBlockedDomainsList: "youtube.com\ngooglevideo.com",
		}
		seedAdBlockSRS(t, dir)
		raw, err := BuildSingBoxConfigV2(rulesTestURI, dir, encodeOptions(opts))
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if err := libbox.CheckConfig(raw); err != nil {
			t.Fatalf("sing-box rejected smart QUIC config: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		route, _ := m["route"].(map[string]any)
		rawRules, _ := route["rules"].([]any)
		appQuic, appRoute := -1, -1
		domQuic, domRoute := -1, -1
		blanketQuic := -1
		for i, ri := range rawRules {
			r, _ := ri.(map[string]any)
			if pkgs, _ := r["package_name"].([]any); len(pkgs) == 1 && pkgs[0] == "com.google.android.youtube.tv" {
				if isQuicRejectRuleMap(r) {
					appQuic = i
				} else if r["outbound"] == "proxy" {
					appRoute = i
				}
			}
			if sufs, _ := r["domain_suffix"].([]any); len(sufs) == 1 && sufs[0] == "googlevideo.com" {
				if isQuicRejectRuleMap(r) {
					domQuic = i
				} else if r["outbound"] == "proxy" {
					domRoute = i
				}
			}
			if isQuicRejectRuleMap(r) && r["domain"] == nil && r["domain_suffix"] == nil && r["rule_set"] == nil && r["package_name"] == nil {
				blanketQuic = i
			}
		}
		if appQuic < 0 || appRoute < 0 || appQuic >= appRoute {
			t.Fatalf("want IntoVpnApps QUIC reject before route: appQuic=%d appRoute=%d", appQuic, appRoute)
		}
		if domQuic < 0 || domRoute < 0 || domQuic >= domRoute {
			t.Fatalf("want IntoVpnDomains QUIC reject before route: domQuic=%d domRoute=%d", domQuic, domRoute)
		}
		if blanketQuic < 0 || blanketQuic != len(rawRules)-1 {
			t.Fatalf("want classic Smart blanket QUIC reject last: blanketQuic=%d total=%d", blanketQuic, len(rawRules))
		}
	})
}
