package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestFetchSubscriptionUsesDefaultRouteToIdentifyAutoGroups(t *testing.T) {
	node := func(tag, host string) string {
		return `{"tag":"` + tag + `","protocol":"vless","settings":{"vnext":[{"address":"` + host +
			`","port":443,"users":[{"id":"af815621-b245-4149-89da-dd184cfc4b3d"}]}]}}`
	}
	body := `[{"remarks":"Авто","routing":{
		"balancers":[
			{"tag":"service","selector":["service-proxy"]},
			{"tag":"auto","selector":["primary"]}
		],
		"rules":[
			{"type":"field","domain":["domain:service.example"],"balancerTag":"service"},
			{"type":"field","network":"tcp,udp","balancerTag":"auto"}
		]},"outbounds":[` + strings.Join([]string{
		node("service-proxy", "service.example"), node("primary-1", "n1.example"), node("primary-2", "n2.example"),
	}, ",") + `]},
	{"remarks":"🇩🇪 Германия | №2","routing":{
		"balancers":[{"tag":"service","selector":["proxy"],"fallbackTag":"direct"}],
		"rules":[
			{"type":"field","network":"tcp,udp","port":"53","outboundTag":"dns-out"},
			{"type":"field","domain":["domain:service.example"],"balancerTag":"service"},
			{"type":"field","network":"tcp,udp","outboundTag":"proxy"}
		]},"outbounds":[` + node("proxy", "de.example") + `]}]`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	res, err := NewApp().fetchSubscriptionFromURL(ts.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	var heads, members, servers []string
	for _, entry := range res.Entries {
		switch {
		case entry.Type == "AUTO":
			heads = append(heads, entry.Name)
		case entry.AutoGroup != "":
			members = append(members, entry.IP)
		default:
			servers = append(servers, entry.Type+" "+entry.Name)
		}
	}
	if got := strings.Join(heads, ","); got != "Авто" {
		t.Errorf("AUTO heads = %q, want %q", got, "Авто")
	}
	if got := strings.Join(members, ","); got != "n1.example,n2.example" {
		t.Errorf("AUTO members = %q, want n1.example,n2.example", got)
	}
	if got := strings.Join(servers, ","); got != "VLESS 🇩🇪 Германия | №2" {
		t.Errorf("ordinary servers = %q, want VLESS 🇩🇪 Германия | №2", got)
	}
}

// End-to-end: a subscription with two balancer configs must produce two AUTO
// heads, each owning only its own members, with the rest of the servers
// visible as ordinary entries.
func TestFetchSubscriptionBuildsOneAutoHeadPerBalancerSection(t *testing.T) {
	node := func(tag, host string, port int) string {
		return `{"tag":"` + tag + `","protocol":"vless","settings":{"vnext":[{"address":"` + host +
			`","port":` + strconv.Itoa(port) +
			`,"users":[{"id":"af815621-b245-4149-89da-dd184cfc4b3d","encryption":"none"}]}]},` +
			`"streamSettings":{"network":"tcp","security":"none"}}`
	}
	svc := `{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"},{"tag":"dns-out","protocol":"dns"}`
	bal := func(remarks, sel string, nodes ...string) string {
		return `{"remarks":"` + remarks + `","routing":{"balancers":[{"tag":"bal-auto","selector":["` + sel +
			`"],"fallbackTag":"` + sel + `"}]},"outbounds":[` + strings.Join(nodes, ",") + `,` + svc + `]}`
	}
	plain := func(remarks, host string, port int) string {
		return `{"remarks":"` + remarks + `","routing":{"rules":[]},"outbounds":[` +
			node("proxy", host, port) + `,` + svc + `]}`
	}

	body := "[" + strings.Join([]string{
		bal("🚀 impVPN Auto", "basic-proxy",
			node("basic-proxy", "n1.example", 443), node("basic-proxy-2", "n2.example", 443)),
		bal("⚡ Авто | ✅ Когда не глушат интернет", "basic-proxy",
			node("basic-proxy", "n1.example", 443), node("basic-proxy-2", "n2.example", 443)),
		plain("🇺🇸 США | VLESS TCP | №1", "n1.example", 443),
		plain("🇬🇪 Грузия | VLESS TCP | №2", "n2.example", 443),
	}, ",") + "]"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	app := NewApp()
	res, err := app.fetchSubscriptionFromURL(ts.URL, true)
	entries := res.Entries
	if err != nil {
		t.Fatalf("fetchSubscriptionFromURL: %v", err)
	}

	var heads []string
	memberIDs := map[string][]string{}
	for _, e := range entries {
		if e.Type != "AUTO" {
			continue
		}
		heads = append(heads, e.Name)
		var extra struct {
			Members []string `json:"members"`
		}
		if err := json.Unmarshal(e.Extra, &extra); err != nil {
			t.Fatalf("members of %q: %v", e.Name, err)
		}
		memberIDs[e.ID] = extra.Members
	}

	if len(heads) != 2 {
		t.Fatalf("got %d AUTO heads (%v), want 2", len(heads), heads)
	}
	if heads[0] != "🚀 impVPN Auto" || heads[1] != "⚡ Авто | ✅ Когда не глушат интернет" {
		t.Errorf("head names = %v", heads)
	}
	if len(memberIDs) != 2 {
		t.Fatalf("AUTO heads share an ID: %v", memberIDs)
	}

	// No member may be claimed by two heads.
	owner := map[string]string{}
	for headID, ids := range memberIDs {
		if len(ids) != 2 {
			t.Errorf("head %s owns %d members, want 2", headID, len(ids))
		}
		for _, id := range ids {
			if prev, dup := owner[id]; dup {
				t.Errorf("member %s owned by both %s and %s", id, prev, headID)
			}
			owner[id] = headID
		}
	}

	// Heads lead because they appeared first in the provider payload; hidden
	// members sit at the tail after the visible rows.
	if entries[0].Type != "AUTO" || entries[1].Type != "AUTO" {
		t.Errorf("AUTO heads must lead the slice, got %s/%s", entries[0].Type, entries[1].Type)
	}
	if got := visibleSubscriptionCount(entries); got != 4 {
		t.Errorf("visible = %d, want 4 (2 AUTO + 2 servers)", got)
	}
}

func TestFetchSubscriptionPreservesOrderAndCountryForAutoGroups(t *testing.T) {
	node := func(tag, host string, port int) string {
		return `{"tag":"` + tag + `","protocol":"vless","settings":{"vnext":[{"address":"` + host +
			`","port":` + strconv.Itoa(port) +
			`,"users":[{"id":"af815621-b245-4149-89da-dd184cfc4b3d","encryption":"none"}]}]},` +
			`"streamSettings":{"network":"tcp","security":"none"}}`
	}
	svc := `{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}`
	bal := func(remarks string, nodes ...string) string {
		return `{"remarks":"` + remarks + `","routing":{"balancers":[{"tag":"auto","selector":["vless"]}],"rules":[{"type":"field","network":"tcp,udp","balancerTag":"auto"}]},"outbounds":[` + strings.Join(nodes, ",") + `,` + svc + `]}`
	}
	plain := func(remarks, host string, port int) string {
		return `{"remarks":"` + remarks + `","routing":{"rules":[]},"outbounds":[` + node("proxy", host, port) + `,` + svc + `]}`
	}

	body := "[" + strings.Join([]string{
		bal("🇪🇺 Автовыбор", node("vless-1", "a.example", 443), node("vless-2", "b.example", 443)),
		bal("🇳🇱 Нидерланды", node("vless-1", "nl1.example", 443), node("vless-2", "nl2.example", 443)),
		plain("🇷🇺 Россия", "ru.example", 443),
		plain("Раздел белых списков", "0.0.0.0", 443),
		bal("📶 LTE", node("vless-1", "lte1.example", 443), node("vless-2", "lte2.example", 443)),
		plain("🇩🇪 Германия | Запасной", "de.example", 443),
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

	// Collect visible entries (everything not referenced in any AUTO.members).
	members := map[string]bool{}
	for _, e := range res.Entries {
		if e.Type != "AUTO" {
			continue
		}
		var extra struct {
			Members []string `json:"members"`
		}
		if err := json.Unmarshal(e.Extra, &extra); err == nil {
			for _, id := range extra.Members {
				members[id] = true
			}
		}
	}

	type row struct {
		typ     string
		name    string
		country string
	}
	var got []row
	for _, e := range res.Entries {
		if members[e.ID] {
			continue
		}
		got = append(got, row{typ: e.Type, name: e.Name, country: e.Country})
	}

	want := []row{
		{"AUTO", "🇪🇺 Автовыбор", "eu"},
		{"AUTO", "🇳🇱 Нидерланды", "nl"},
		{"VLESS", "🇷🇺 Россия", "ru"},
		{"SECTION", "Раздел белых списков", ""},
		{"AUTO", "📶 LTE", ""},
		{"VLESS", "🇩🇪 Германия | Запасной", "de"},
	}
	if len(got) != len(want) {
		t.Fatalf("visible rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
