package mobile

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"resultproxy-wails/internal/config"
)

func TestFetchSubscriptionIdentifiesHWIDRefusal(t *testing.T) {
	const placeholder = `[{"remarks":"Notice","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"0.0.0.0","port":1,"users":[{"id":"00000000-0000-0000-0000-000000000000"}]}]}}]}]`
	for _, tc := range []struct {
		name   string
		header string
		status int
		want   string
	}{
		{"missing HWID in fallback config", "X-Hwid-Not-Supported", 200, "subscription_hwid_required"},
		{"missing HWID in HTTP error", "X-Hwid-Not-Supported", 404, "subscription_hwid_required"},
		{"device limit", "X-Hwid-Max-Devices-Reached", 200, "subscription_hwid_limit_reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(tc.header, "true")
				w.Header().Set("X-Hwid-Limit", "true")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(placeholder))
			}))
			defer server.Close()
			_, err := FetchSubscriptionV3(server.URL+"/private-subscription-path", t.TempDir(), `{"sendHwid":false}`)
			if err == nil || err.Error() != tc.want || strings.Contains(err.Error(), "private-subscription-path") {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestSubscriptionPreviewShowsDeviceLimitNotice(t *testing.T) {
	const notice = "vless://00000000-0000-4000-8000-000000000001@0.0.0.0:443#Device%20limit\n"
	const serverConfig = "vless://00000000-0000-4000-8000-000000000001@203.0.113.7:443#Server\n"
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		wantNotice bool
	}{
		{"provider notice", http.StatusOK, notice, true},
		{"notice and connectable server", http.StatusOK, notice + serverConfig, true},
		{"connectable server only", http.StatusOK, serverConfig, false},
		{"empty response", http.StatusOK, "", false},
		{"HTTP refusal", http.StatusForbidden, notice, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Hwid-Max-Devices-Reached", "true")
				w.Header().Set("Profile-Title", "ResultV")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			raw, err := FetchSubscriptionV3(server.URL, t.TempDir(), `{"sendHwid":false,"preview":true}`)
			if !tc.wantNotice {
				if err == nil || err.Error() != "subscription_hwid_limit_reached" {
					t.Fatalf("want device-limit error, got %q, %v", raw, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Entries []config.ProxyEntry
				Title   string
			}
			if err := json.Unmarshal([]byte(raw), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Entries) != 1 || result.Title != "ResultV" {
				t.Fatalf("want one provider notice and title, got %+v", result)
			}
			entry := result.Entries[0]
			if entry.Type != "SECTION" || entry.Name != "Device limit" || entry.IP != "" || entry.URI != "" {
				t.Fatalf("want non-connectable SECTION, got %+v", entry)
			}
		})
	}
}
