package telegramconnect

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestConnectReturnsVerifiedChoicesAndBrowserLink(t *testing.T) {
	ticket := newCode()
	var state string
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD "+Prefix+"/login", func(w http.ResponseWriter, r *http.Request) {
		state = r.URL.Query().Get("challenge")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST "+Prefix+"/exchange", func(w http.ResponseWriter, r *http.Request) {
		var request exchangeRequest
		if decodeJSON(r.Body, &request) != nil || request.Ticket != ticket ||
			challenge(request.Verifier) != state || !request.WantSubscriptions {
			http.Error(w, "wrong exchange request", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(exchangeResponse{Subscriptions: []AccountSubscription{
			{URL: Origin + "/s/personal", Name: "Personal", Active: true},
			{URL: Origin + "/s/family", Name: "Family", Active: false},
		}})
	})
	bridge := httptest.NewServer(mux)
	defer bridge.Close()

	choices, err := Connect(t.Context(), bridge.URL, "en", func(loginURL string) {
		login, err := url.Parse(loginURL)
		if err != nil {
			t.Fatal(err)
		}
		callback := "http://127.0.0.1:" + login.Query().Get("port") + "/callback?"
		query := url.Values{"state": {newCode()}, "ticket": {ticket}}
		resp, err := http.Get(callback + query.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("callback with wrong state returned %d", resp.StatusCode)
		}
		query.Set("state", login.Query().Get("challenge"))
		resp, err = http.Get(callback + query.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		page, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(page), `href="resultv://telegram"`) {
			t.Fatalf("browser return page: status=%d, err=%v, body=%q", resp.StatusCode, err, page)
		}
	})
	if err != nil || len(choices) != 2 || !choices[0].Active || choices[1].Active {
		t.Fatalf("choices = %+v, err = %v", choices, err)
	}
}

func TestConnectCanCancelAndRetry(t *testing.T) {
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer bridge.Close()
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		opened := false
		_, err := Connect(ctx, bridge.URL, "ru", func(string) {
			opened = true
			cancel()
		})
		cancel()
		if !opened || !errors.Is(err, ErrCancelled) {
			t.Fatalf("cancelled attempt: opened=%v, err=%v", opened, err)
		}
	}
}
