package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
	"resultproxy-wails/internal/telegramconnect"
)

const testAccessURL = telegramconnect.Origin + telegramconnect.AccessPath + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestDropTelegramAccessKeepsTheRealSubscription(t *testing.T) {
	if !telegramconnect.IsAccessSubscription(testAccessURL) {
		t.Fatal("test URL must be a temporary access list")
	}
	a := newTestApp(t, t.TempDir())
	paid := "https://result-service.ru/s/paid123"
	cfg := a.config.GetConfig()
	cfg.Subscriptions = []config.Subscription{
		{ID: "paid", Name: "ResultV", URL: paid},
		{ID: "access", Name: telegramconnect.AccessTitle, URL: testAccessURL},
	}
	cfg.Proxies = []config.ProxyEntry{
		{ID: "p1", IP: "198.51.100.1", Port: 443, Type: "vless", SubscriptionURL: paid},
		{ID: "a1", IP: "203.0.113.7", Port: 2444, Type: "vless", SubscriptionURL: testAccessURL},
	}
	if err := a.config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	a.dropTelegramAccess()

	cfg = a.config.GetConfig()
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].ID != "paid" {
		t.Fatalf("subscriptions after cleanup: %+v", cfg.Subscriptions)
	}
	if len(cfg.Proxies) != 1 || cfg.Proxies[0].ID != "p1" {
		t.Fatalf("servers after cleanup: %+v", cfg.Proxies)
	}
}

func TestUsesAccessServerMatchesOnlyAccessEntries(t *testing.T) {
	entries := []config.ProxyEntry{
		{ID: "p1", IP: "198.51.100.1", Port: 443, SubscriptionURL: "https://result-service.ru/s/paid123"},
		{ID: "a1", IP: "203.0.113.7", Port: 2444, SubscriptionURL: testAccessURL},
	}
	urls := map[string]bool{testAccessURL: true}
	if !usesAccessServer(entries, urls, proxy.ProxyConfig{ID: "a1"}) {
		t.Fatal("connection through the access server not detected")
	}
	if !usesAccessServer(entries, urls, proxy.ProxyConfig{IP: "203.0.113.7", Port: 2444}) {
		t.Fatal("connection without an ID not matched by address")
	}
	if usesAccessServer(entries, urls, proxy.ProxyConfig{ID: "p1"}) {
		t.Fatal("paid server mistaken for the access server")
	}
}

func TestTelegramImportSavesDeviceLimitSection(t *testing.T) {
	a := newTestApp(t, t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Hwid-Max-Devices-Reached", "true")
		w.Header().Set("Profile-Title", "ResultV")
		_, _ = io.WriteString(w, "vless://00000000-0000-4000-8000-000000000001@0.0.0.0:443#Device%20limit\n")
	}))
	defer server.Close()

	if _, err := a.addSubscription("ResultV", server.URL, true, "telegram", nil, true); err != nil {
		t.Fatalf("importing a subscription with a device-limit notice: %v", err)
	}
	cfg := a.config.GetConfig()
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].URL != server.URL {
		t.Fatalf("subscription was not saved: %+v", cfg.Subscriptions)
	}
	if len(cfg.Proxies) != 1 || cfg.Proxies[0].Type != "SECTION" ||
		cfg.Proxies[0].Name != "Device limit" || cfg.Proxies[0].SubscriptionURL != server.URL {
		t.Fatalf("device-limit notice was not saved as a section: %+v", cfg.Proxies)
	}
}

func TestTelegramImportSelectionOnlyInstallsChosenSubscriptions(t *testing.T) {
	a := newTestApp(t, t.TempDir())
	a.ctx = nil // This test has no Wails event dispatcher.
	var retryAvailable atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unselected" {
			t.Error("unselected subscription was fetched")
		}
		if r.URL.Path == "/retry" && !retryAvailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "vless://00000000-0000-4000-8000-000000000001@0.0.0.0:443#Device%20limit\n")
	}))
	defer server.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })

	cfg := a.config.GetConfig()
	cfg.Subscriptions = []config.Subscription{{ID: "access", URL: testAccessURL}}
	if err := a.config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	choices := a.setTelegramImportChoices([]telegramconnect.AccountSubscription{
		{URL: server.URL + "/selected", Active: true},
		{URL: server.URL + "/unselected", Active: true},
		{URL: server.URL + "/retry", Active: true},
		{URL: server.URL + "/inactive"},
	})
	if _, err := a.ImportTelegramSubscriptions([]string{choices[0].ID, choices[3].ID}); err == nil {
		t.Fatal("import accepted an inactive subscription")
	}
	if len(a.config.GetConfig().Subscriptions) != 1 {
		t.Fatal("invalid selection changed the stored subscriptions")
	}

	result, err := a.ImportTelegramSubscriptions([]string{choices[0].ID, choices[2].ID})
	if err != nil || result.ImportedURL != server.URL+"/selected" ||
		len(result.FailedIDs) != 1 || result.FailedIDs[0] != choices[2].ID {
		t.Fatalf("unexpected partial result %+v, %v", result, err)
	}
	retryAvailable.Store(true)
	result, err = a.ImportTelegramSubscriptions(result.FailedIDs)
	if err != nil || result.ImportedURL != server.URL+"/retry" || len(result.FailedIDs) != 0 {
		t.Fatalf("unexpected retry result %+v, %v", result, err)
	}
	cfg = a.config.GetConfig()
	if len(cfg.Subscriptions) != 3 || cfg.Subscriptions[0].URL != testAccessURL ||
		cfg.Subscriptions[1].URL != server.URL+"/selected" || cfg.Subscriptions[2].URL != server.URL+"/retry" {
		t.Fatalf("unexpected stored subscriptions: %+v", cfg.Subscriptions)
	}
	if len(cfg.Proxies) != 2 || cfg.Proxies[0].ID == cfg.Proxies[1].ID {
		t.Fatalf("imports must keep distinct notice entries: %+v", cfg.Proxies)
	}
	if _, err := a.ImportTelegramSubscriptions([]string{choices[1].ID}); err == nil {
		t.Fatal("finished selection was reusable")
	}
}

func TestTelegramSubscriptionPreviewReturnsVisibleServerTypes(t *testing.T) {
	a := newTestApp(t, t.TempDir())
	const existing = "https://result-service.ru/s/existing"
	cfg := a.config.GetConfig()
	cfg.Subscriptions = []config.Subscription{{ID: "existing-sub", URL: existing}}
	cfg.Proxies = []config.ProxyEntry{
		{ID: "auto", Type: "AUTO", SubscriptionURL: existing, Extra: []byte(`{"members":["hidden"]}`)},
		{ID: "hidden", Type: "VLESS", IP: "192.0.2.1", SubscriptionURL: existing},
		{ID: "direct", Type: "HYSTERIA2", IP: "192.0.2.2", SubscriptionURL: existing},
		{ID: "notice", Type: "SECTION", SubscriptionURL: existing},
	}
	if err := a.config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "vless://00000000-0000-4000-8000-000000000001@0.0.0.0:443#Device%20limit\n")
	}))
	defer server.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })

	choices := a.setTelegramImportChoices([]telegramconnect.AccountSubscription{
		{URL: existing, Active: true},
		{URL: server.URL + "/new", Active: true},
	})
	for i, want := range [][]string{{"AUTO", "HYSTERIA2", "SECTION"}, {"SECTION"}} {
		got, err := a.PreviewTelegramSubscription(choices[i].ID)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("preview %d = %v, %v, want %v", i, got, err, want)
		}
	}
	if got := a.config.GetConfig(); len(got.Subscriptions) != 1 || len(got.Proxies) != 4 {
		t.Fatal("preview changed the installed subscriptions")
	}
	a.CancelTelegramSubscription()
	if _, err := a.PreviewTelegramSubscription(choices[1].ID); err == nil {
		t.Fatal("preview accepted an ID from a dismissed selection")
	}
}
