package gomitmproxy

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/AdguardTeam/gomitmproxy/mitm"
)

// TestIsTLSException_SuffixMatch guards the fix for YouTube breaking under the
// browser ad-block MITM proxy: exceptions must match subdomains, not only the
// exact host. Google enforces Certificate Transparency + system trust anchors
// on youtube.com / googleapis.com and their subdomains, so MITMing any of them
// makes the browser reject the forged cert and the site dies.
func TestIsTLSException_SuffixMatch(t *testing.T) {
	p := &Proxy{invalidTLSHosts: map[string]bool{
		"youtube.com":    true,
		"googleapis.com": true,
	}}

	cases := []struct {
		host string
		want bool
	}{
		{"youtube.com", true},              // exact
		{"WWW.YOUTUBE.COM", true},          // case-insensitive
		{"www.youtube.com:443", true},      // strips port
		{"youtubei.googleapis.com", true},  // subdomain of a different exception
		{"googleapis.com", true},           // exact
		{"example.com", false},             // unrelated
		{"notyoutube.com", false},          // suffix without dot boundary must NOT match
		{"youtube.com.evil.com", false},    // exception as a left label must NOT match
	}
	for _, c := range cases {
		if got := p.isTLSException(c.host); got != c.want {
			t.Errorf("isTLSException(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

func TestAddInvalidTLSHost_StripsPortAndMatchesCanMITM(t *testing.T) {
	caCert, caKey, err := mitm.NewAuthority("Test CA", "Test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := mitm.NewConfig(caCert, caKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(Config{MITMConfig: mc})
	p.addInvalidTLSHost("Pinned.Example.COM:443")

	if p.canMITM("pinned.example.com:443") {
		t.Fatal("expected exact host with port to be excluded from MITM")
	}
	if p.canMITM("sub.pinned.example.com:443") {
		t.Fatal("expected subdomain to be excluded from MITM")
	}
	if !p.canMITM("other.example.com:443") {
		t.Fatal("expected unrelated host to remain eligible for MITM")
	}
}

func TestNormalizeHost(t *testing.T) {
	if got := normalizeHost("Gateway.Discord.GG:443"); got != "gateway.discord.gg" {
		t.Fatalf("normalizeHost = %q, want gateway.discord.gg", got)
	}
	if got := normalizeHost("example.com."); got != "example.com" {
		t.Fatalf("normalizeHost = %q, want example.com", got)
	}
}

func TestIsClientTLSReject(t *testing.T) {
	if !isClientTLSReject(errors.New("remote error: tls: unknown certificate")) {
		t.Fatal("expected tls unknown certificate alert to be detected")
	}
	if !isClientTLSReject(errors.New("remote error: tls: bad certificate")) {
		t.Fatal("expected tls bad certificate alert to be detected")
	}
	if isClientTLSReject(errors.New("EOF")) {
		t.Fatal("plain EOF must not be treated as a TLS cert rejection")
	}
}

// TestClientRejectsUntrustedMITMCert_AutoAddsException verifies that when a
// client rejects our MITM leaf certificate (both TLS 1.2 handshake and TLS 1.3
// post-handshake alert), gomitmproxy automatically records the host in
// invalidTLSHosts so subsequent retries pass through untouched.
func TestClientRejectsUntrustedMITMCert_AutoAddsException(t *testing.T) {
	caCert, caKey, err := mitm.NewAuthority("Untrusted Test CA", "Test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := mitm.NewConfig(caCert, caKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(Config{
		ListenAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0},
		MITMConfig: mc,
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	conn, err := net.DialTimeout("tcp", p.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, err = fmt.Fprintf(conn, "CONNECT pinned.test.local:443 HTTP/1.1\r\nHost: pinned.test.local:443\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT failed: resp=%v err=%v", resp, err)
	}

	// Perform TLS handshake WITHOUT trusting caCert — simulates a native app
	// or pinned client rejecting the MITM cert.
	tlsConn := tls.Client(conn, &tls.Config{ServerName: "pinned.test.local"})
	if err := tlsConn.Handshake(); err == nil {
		t.Fatal("expected TLS handshake to fail against untrusted CA")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !p.canMITM("pinned.test.local:443") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected pinned.test.local to be added to invalidTLSHosts after client TLS rejection")
}
