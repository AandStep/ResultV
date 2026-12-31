/*
 * Copyright (C) 2026 ResultV
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package proxy

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestPingProxyTLS_CompletesHandshakeAndSendsSNI(t *testing.T) {
	var gotSNI string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			gotSNI = hello.ServerName
			return nil, nil
		},
	}
	srv.StartTLS()
	defer srv.Close()

	host, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)

	ms, ok, reason := PingProxyTLS(host, port, "cdn.example.test", []string{"h2"}, 2*time.Second)
	if !ok || ms < 1 || reason != "" {
		t.Fatalf("got ms=%d ok=%v reason=%q", ms, ok, reason)
	}
	if gotSNI != "cdn.example.test" {
		t.Fatalf("SNI = %q, want cdn.example.test", gotSNI)
	}
}

func TestPingProxyTLS_BlackholeAfterTCPConnectReportsTimeout(t *testing.T) {
	// Simulates DPI allowing TCP SYN/SYN-ACK and silently dropping TLS ClientHello.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	release := make(chan struct{})
	defer close(release)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		<-release
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	_, ok, reason := PingProxyTLS(host, port, "blocked.example.test", nil, 250*time.Millisecond)
	if ok || reason != "timeout" {
		t.Fatalf("TCP-open but TLS-dropped must report timeout, got ok=%v reason=%q", ok, reason)
	}
}

func TestPingProxyTLS_ResetAfterTCPConnectReportsClosed(t *testing.T) {
	// Simulates DPI allowing TCP SYN/SYN-ACK and immediately closing on ClientHello.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		buf := make([]byte, 256)
		_, _ = conn.Read(buf)
		_ = conn.Close()
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	_, ok, reason := PingProxyTLS(host, port, "reset.example.test", nil, 2*time.Second)
	if ok || reason != "connection_closed" {
		t.Fatalf("TCP-open but TLS-reset must report connection_closed, got ok=%v reason=%q", ok, reason)
	}
}
