// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package mitm

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AdguardTeam/urlfilter/rules"

	"resultproxy-wails/internal/filter/ca"
)

func startTestMITM(t *testing.T, upstream func(string, string) (net.Conn, error), retry func(string, error) bool) (int, *x509.CertPool, func()) {
	t.Helper()
	root, err := ca.EnsureRoot(t.TempDir(), "")
	if err != nil {
		t.Fatalf("ca.EnsureRoot: %v", err)
	}
	listDir, err := os.MkdirTemp("", "mitm-retry-*")
	if err != nil {
		t.Fatal(err)
	}
	filterFile := filepath.Join(listDir, "list.txt")
	if err := os.WriteFile(filterFile, []byte("! empty\n"), 0o600); err != nil {
		_ = os.RemoveAll(listDir)
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = os.RemoveAll(listDir)
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	srv, err := NewServer(Config{
		ListenPort:   port,
		RootCert:     root.Certificate,
		RootKey:      root.PrivateKey,
		FilterPaths:  map[rules.ListID]string{1: filterFile},
		UpstreamDial: upstream,
		RetryOnError: retry,
	})
	if err != nil {
		_ = os.RemoveAll(listDir)
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Start(); err != nil {
		_ = os.RemoveAll(listDir)
		t.Fatalf("Start: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(root.Certificate)

	// Wait briefly until the listener accepts TCP connections.
	for i := 0; i < 40; i++ {
		if c, dialErr := net.DialTimeout("tcp", "127.0.0.1:"+itoa(port), 50*time.Millisecond); dialErr == nil {
			_ = c.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	cleanup := func() {
		srv.Close()
		_ = os.RemoveAll(listDir)
	}
	return port, pool, cleanup
}

// TestMITM_RetriesOnRoundTripError verifies that a failing first GET attempt
// (e.g. a dropped direct connection during Adaptive Smart probing) is retried
// once instead of surfacing 502 Bad Gateway when RetryOnError approves.
func TestMITM_RetriesOnRoundTripError(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "recovered-via-vpn")
	}))
	defer origin.Close()

	var dials atomic.Int32
	upstream := func(network, addr string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("simulated direct reset")
		}
		return net.Dial(network, addr)
	}

	var retryCalls atomic.Int32
	port, _, cleanup := startTestMITM(t, upstream, func(host string, err error) bool {
		retryCalls.Add(1)
		return true
	})
	defer cleanup()

	proxyURL, _ := url.Parse("http://127.0.0.1:" + itoa(port))
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}

	resp, err := client.Get(origin.URL)
	if err != nil {
		t.Fatalf("GET through MITM failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", resp.StatusCode, string(body))
	}
	if string(body) != "recovered-via-vpn" {
		t.Fatalf("body = %q, want recovered-via-vpn", string(body))
	}
	if retryCalls.Load() != 1 {
		t.Fatalf("retry predicate calls = %d, want 1", retryCalls.Load())
	}
	if dials.Load() != 2 {
		t.Fatalf("upstream dials = %d, want 2", dials.Load())
	}
}

// TestMITM_RetriesOnHTMLBodyReadError simulates a Cloudflare/TSPU 16 KB freeze
// mid-HTML body: headers arrive (200 OK text/html), then the body stream aborts
// during filterHTML. With RetryOnError returning true, the proxy retries once
// and delivers the complete page instead of 502 Bad Gateway.
func TestMITM_RetriesOnHTMLBodyReadError(t *testing.T) {
	var attempts atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				req, rErr := http.ReadRequest(bufio.NewReader(c))
				if rErr != nil {
					return
				}
				_ = req.Body.Close()
				if attempts.Add(1) == 1 {
					// Send 200 text/html headers promising 1000 bytes, then drop mid-body.
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: 1000\r\nConnection: close\r\n\r\n<html><head></head><body>partial")
					return
				}
				html := "<html><head></head><body>full-fish-audio-page</body></html>"
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: "+itoa(len(html))+"\r\nConnection: close\r\n\r\n"+html)
			}(conn)
		}
	}()

	var retryCalls atomic.Int32
	port, _, cleanup := startTestMITM(t, net.Dial, func(host string, err error) bool {
		retryCalls.Add(1)
		return true
	})
	defer cleanup()

	proxyURL, _ := url.Parse("http://127.0.0.1:" + itoa(port))
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}

	req, err := http.NewRequest(http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Dest", "document")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET HTML through MITM failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), "full-fish-audio-page") {
		t.Fatalf("body = %q, expected full-fish-audio-page", string(body))
	}
	if retryCalls.Load() != 1 {
		t.Fatalf("retry predicate calls = %d, want 1", retryCalls.Load())
	}
	if attempts.Load() != 2 {
		t.Fatalf("origin attempts = %d, want 2", attempts.Load())
	}
}

// TestMITM_DoesNotRetryPOST ensures non-idempotent POST requests never retry.
func TestMITM_DoesNotRetryPOST(t *testing.T) {
	var dials atomic.Int32
	upstream := func(network, addr string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("upstream down")
	}
	var retryCalls atomic.Int32
	port, _, cleanup := startTestMITM(t, upstream, func(host string, err error) bool {
		retryCalls.Add(1)
		return true
	})
	defer cleanup()

	proxyURL, _ := url.Parse("http://127.0.0.1:" + itoa(port))
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}

	resp, err := client.Post("http://127.0.0.1:1/", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if retryCalls.Load() != 0 {
		t.Fatalf("POST must not trigger retry predicate, got %d calls", retryCalls.Load())
	}
	if dials.Load() != 1 {
		t.Fatalf("POST dials = %d, want 1", dials.Load())
	}
}

// TestMITM_SkipsDummyConnectForMITMHost verifies that CONNECT to a MITM-eligible
// host does not open an unused upstream socket before the actual HTTPS request.
func TestMITM_SkipsDummyConnectForMITMHost(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok-tls")
	}))
	defer origin.Close()

	var dials atomic.Int32
	upstream := func(network, addr string) (net.Conn, error) {
		dials.Add(1)
		return net.Dial(network, origin.Listener.Addr().String())
	}
	port, pool, cleanup := startTestMITM(t, upstream, nil)
	defer cleanup()

	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+itoa(port), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, err = io.WriteString(conn, "CONNECT fish.audio:443 HTTP/1.1\r\nHost: fish.audio:443\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", resp.StatusCode)
	}

	// Complete client TLS handshake with the MITM proxy, without sending an HTTP request yet.
	tlsConn := tls.Client(conn, &tls.Config{
		ServerName: "fish.audio",
		RootCAs:    pool,
	})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("MITM TLS handshake failed: %v", err)
	}
	if got := dials.Load(); got != 0 {
		t.Fatalf("expected 0 upstream dials on CONNECT + MITM handshake alone, got %d", got)
	}
}
