package mobile

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"resultproxy-wails/internal/config"
)

func TestSubscriptionKeepsAutoGroupsInProviderOrder(t *testing.T) {
	const body = `[
		{"remarks":"🇪🇺 Автовыбор","routing":{"balancers":[{"tag":"bal","selector":["edge"]}]},"outbounds":[
			{"tag":"edge1","protocol":"vless","settings":{"address":"a.example","port":443,"id":"a"}},
			{"tag":"edge2","protocol":"vless","settings":{"address":"b.example","port":443,"id":"b"}}]},
		{"remarks":"🇪🇺 Автовыбор","outbounds":[{"protocol":"vless","settings":{"address":"a.example","port":443,"id":"a"}}]},
		{"remarks":"Reserve","outbounds":[{"protocol":"vless","settings":{"address":"0.0.0.0","port":1,"id":"section"}}]},
		{"remarks":"Германия","routing":{"balancers":[{"tag":"bal","selector":["edge"]}]},"outbounds":[
			{"tag":"edge1","protocol":"vless","settings":{"address":"c.example","port":443,"id":"c"}}]},
		{"remarks":"Other","outbounds":[{"protocol":"vless","settings":{"address":"d.example","port":443,"id":"d"}}]}
	]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	for _, preview := range []bool{true, false} {
		send := false
		res, err := fetchSubscription(server.URL, t.TempDir(), SubscriptionFetchOptions{SendHWID: &send, Preview: preview})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range res.Entries {
			got = append(got, e.Type+" "+e.Name)
			if e.Type == "AUTO" {
				members, err := decodeAutoMembers(e.Extra)
				if err != nil || len(members) == 0 {
					t.Fatalf("members of %q: %v", e.Name, err)
				}
				if e.Name == "🇪🇺 Автовыбор" && (e.Country != "eu" || len(members) != 2 || members[1].IP != "b.example") ||
					e.Name == "Германия" && (e.Country != "de" || len(members) != 1 || members[0].IP != "c.example") {
					t.Errorf("wrong group %q: country %q, members %v", e.Name, e.Country, members)
				}
			}
		}
		want := []string{"AUTO 🇪🇺 Автовыбор", "VLESS 🇪🇺 Автовыбор", "SECTION Reserve", "AUTO Германия", "VLESS Other"}
		if !slices.Equal(got, want) {
			t.Errorf("preview=%t: rows %q, want %q", preview, got, want)
		}
	}
}

func TestSubscriptionAutoByNameKeepsPositions(t *testing.T) {
	in := []config.ProxyEntry{
		{Type: "VLESS", Name: "First"},
		{Type: "VLESS", Name: "🇷🇺 RU Auto VLESS"},
		{Type: "SECTION", Name: "More"},
		{Type: "VLESS", Name: "🇺🇸 US Auto VLESS"},
		{Type: "TROJAN", Name: "🇷🇺 RU Auto TROJAN"},
		{Type: "TROJAN", Name: "🇺🇸 US Auto TROJAN"},
	}
	got := buildAutoAwareEntries(in)
	if len(got) != 4 || got[0].Name != "First" || got[1].Name != "RU Auto" || got[1].Country != "ru" ||
		got[2].Type != "SECTION" || got[3].Name != "US Auto" || got[3].Country != "us" {
		t.Fatalf("wrong groups: %+v", got)
	}
}

type subscriptionTransport func(*http.Request) (*http.Response, error)

func (fn subscriptionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestSubscriptionImpioFallback(t *testing.T) {
	const host = "https://my.impio.space"
	for _, tc := range []struct {
		url, working string
		want         []string
	}{
		{host + "/sub/one", "/sub/one", []string{"/sub/one"}},
		{host + "/api/sub/raw/one/json/?x=1", "/api/sub/raw/one?x=1", []string{"/api/sub/raw/one/json/?x=1", "/api/sub/raw/one?x=1"}},
		{host + "/api/sub/raw/one", "/api/sub/raw/one/json", []string{"/api/sub/raw/one", "/api/sub/raw/one/json"}},
		{host + "/limit", "", []string{"/limit"}},
		{"https://other.example/sub/one", "", []string{"/sub/one"}},
	} {
		t.Run(tc.url, func(t *testing.T) {
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			var paths []string
			http.DefaultTransport = subscriptionTransport(func(r *http.Request) (*http.Response, error) {
				path := r.URL.RequestURI()
				paths = append(paths, path)
				body, status := "bad format", http.StatusBadRequest
				if path == tc.working {
					body, status = "vless://test@edge.example:443#One", http.StatusOK
				}
				header := http.Header{"Profile-Title": {"demo"}}
				if path == "/limit" {
					header.Set("X-Hwid-Max-Devices-Reached", "true")
				}
				return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			send := false
			res, err := fetchSubscription(tc.url, t.TempDir(), SubscriptionFetchOptions{SendHWID: &send})
			if !slices.Equal(paths, tc.want) || (tc.working != "" && (err != nil || len(res.Entries) != 1 || res.Title != "demo")) ||
				(tc.working == "" && err == nil) {
				t.Fatalf("requests %v, want %v, err %v", paths, tc.want, err)
			}
		})
	}
}

func TestSubscriptionPreviewShowsSectionOnlyResponse(t *testing.T) {
	const notices = `[{"remarks":"Account expired","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"0.0.0.0","port":1,"users":[{"id":"00000000-0000-0000-0000-000000000000"}]}]}}]},{"remarks":"Contact support","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"::","port":1,"users":[{"id":"00000000-0000-0000-0000-000000000000"}]}]}}]}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(notices))
	}))
	t.Cleanup(server.Close)
	dataDir := t.TempDir()
	raw, err := FetchSubscriptionV3(server.URL, dataDir, `{"sendHwid":false,"preview":true}`)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Entries []config.ProxyEntry }
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	want := []string{"Account expired", "Contact support"}
	if len(result.Entries) != len(want) {
		t.Fatalf("got %d preview rows, want %d", len(result.Entries), len(want))
	}
	for i, entry := range result.Entries {
		if entry.Type != "SECTION" || entry.Name != want[i] {
			t.Fatalf("row %d = %s %q, want SECTION %q", i, entry.Type, entry.Name, want[i])
		}
	}
	if _, err := FetchSubscriptionV3(server.URL, dataDir, `{"sendHwid":false}`); err == nil {
		t.Fatal("a response without servers must not replace an existing subscription")
	}
}
