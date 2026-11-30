package telegramconnect

import (
	"context"
	"crypto/subtle"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
)

// Connect opens the login page and waits for this browser's loopback callback.
// The server gives the account subscriptions only to the caller holding the verifier.
func Connect(ctx context.Context, origin, language string, openBrowser func(string)) ([]AccountSubscription, error) {
	ctx, cancel := context.WithTimeout(ctx, LoginTimeout)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer listener.Close()

	verifier := newCode()
	state := challenge(verifier)
	type callback struct {
		ticket string
		err    error
	}
	result := make(chan callback, 1)
	var handled atomic.Bool
	host := listener.Addr().String()
	handler := http.NewServeMux()
	handler.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Host != host || subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 {
			http.Error(w, "Invalid callback.", http.StatusBadRequest)
			return
		}
		answer := callback{ticket: query.Get("ticket")}
		switch query.Get("error") {
		case "cancelled":
			answer.err = ErrCancelled
		case "auth_failed":
			answer.err = ErrAuth
		case "unavailable":
			answer.err = ErrUnavailable
		default:
			if !validCode(answer.ticket) {
				http.Error(w, "Invalid callback.", http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !handled.CompareAndSwap(false, true) {
			http.Error(w, "Callback already received.", http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		label := "Return to ResultV"
		if language == "ru" {
			label = "Вернуться в ResultV"
		}
		page := `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>ResultV</title><p><a href="resultv://telegram">` + label + `</a></p>`
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		_, _ = io.WriteString(w, page)
		_ = http.NewResponseController(w).Flush()
		result <- answer
	})
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 3 * time.Second,
		WriteTimeout: 5 * time.Second, MaxHeaderBytes: 4096,
	}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()

	_, port, _ := net.SplitHostPort(host)
	query := url.Values{"port": {port}, "challenge": {state}, "lang": {language}}
	loginURL := origin + Prefix + "/login?" + query.Encode()
	if err := checkLoginPage(ctx, loginURL); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ErrCancelled
	}
	openBrowser(loginURL)
	select {
	case <-ctx.Done():
		if ctx.Err() == context.Canceled {
			return nil, ErrCancelled
		}
		return nil, ErrTimeout
	case answer := <-result:
		if answer.err != nil {
			return nil, answer.err
		}
		return exchange(ctx, origin, answer.ticket, verifier)
	}
}

func checkLoginPage(ctx context.Context, loginURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, loginURL, nil)
	if err != nil {
		return ErrUnavailable
	}
	client := http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.Canceled {
			return ErrCancelled
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ErrUnavailable
	}
	return nil
}
