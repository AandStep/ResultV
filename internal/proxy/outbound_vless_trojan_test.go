// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestParseVLESSURI_FullAliasesPinAndAntiDPI(t *testing.T) {
	pinHex := strings.Repeat("ab", sha256.Size)
	raw := "vless://af815621-b245-4149-89da-dd184cfc4b3d@[2001:db8::1]?network=grpc&security=tls&serverName=edge.example.com&client-fingerprint=chrome_pq_psk&serviceName=tun&authority=edge.example.com&allowInsecure=1&pinSHA256=" + pinHex + "&spx=%2F&fragment=1&fragment_fallback_delay=300ms&record_fragment=1&disable_sni=0&spoof=fake.example.org&spoof_method=wrong-sequence&packetEncoding=xudp&ech=cloudflare-ech.com%2Bhttps%3A%2F%2Fdns.google%2Fdns-query#VLESS%20Full"

	entry, err := parseVLESSURI(raw)
	if err != nil {
		t.Fatalf("parseVLESSURI: %v", err)
	}
	if entry.IP != "2001:db8::1" || entry.Port != 443 || entry.Name != "VLESS Full" {
		t.Fatalf("endpoint = %s:%d (%q)", entry.IP, entry.Port, entry.Name)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("unmarshal extra: %v", err)
	}
	checks := map[string]interface{}{
		"network":                 "grpc",
		"security":                "tls",
		"sni":                     "edge.example.com",
		"fp":                      "chrome_pq_psk",
		"serviceName":             "tun",
		"authority":               "edge.example.com",
		"spx":                     "/",
		"insecure":                true,
		"pinnedPeerCertSha256":    pinHex,
		"fragment":                true,
		"fragment_fallback_delay": "300ms",
		"record_fragment":         true,
		"disable_sni":             false,
		"spoof":                   "fake.example.org",
		"spoof_method":            "wrong-sequence",
		"packet_encoding":         "xudp",
	}
	for k, want := range checks {
		if extra[k] != want {
			t.Errorf("extra[%q] = %#v, want %#v", k, extra[k], want)
		}
	}
	if extra["ech"] != "cloudflare-ech.com+https://dns.google/dns-query" {
		t.Errorf("extra[ech] = %#v", extra["ech"])
	}

	out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Extra: entry.Extra})
	if out.TLS == nil || out.TLS.UTLS == nil || out.TLS.UTLS.Fingerprint != "chrome_pq_psk" {
		t.Fatalf("TLS/uTLS = %+v", out.TLS)
	}
	if !out.TLS.Fragment || out.TLS.FragmentFallbackDelay != "300ms" || !out.TLS.RecordFragment {
		t.Fatalf("fragment fields = %v/%q/%v", out.TLS.Fragment, out.TLS.FragmentFallbackDelay, out.TLS.RecordFragment)
	}
	if out.TLS.Spoof != "fake.example.org" || out.TLS.SpoofMethod != "wrong-sequence" {
		t.Fatalf("spoof = %q/%q", out.TLS.Spoof, out.TLS.SpoofMethod)
	}
	if out.TLS.ECH == nil || !out.TLS.ECH.Enabled || out.TLS.ECH.QueryServerName != "cloudflare-ech.com" {
		t.Fatalf("ECH = %+v", out.TLS.ECH)
	}
	if out.PacketEncoding != "xudp" {
		t.Fatalf("packet_encoding = %q", out.PacketEncoding)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", extra))
}

func TestParseJSONOutbound_TrojanFullStreamSettings(t *testing.T) {
	pinHex := strings.Repeat("cd", sha256.Size)
	echB64 := base64.StdEncoding.EncodeToString([]byte{0x00, 0x20, 0xfe, 0x0d, 0x01, 0x02, 0x03, 0x04})
	body := `{
		"remarks": "Trojan gRPC Full",
		"outbounds": [{
			"protocol": "trojan",
			"settings": {
				"servers": [{"address": "tr.example.com", "port": 2083, "password": "secret"}]
			},
			"streamSettings": {
				"network": "grpc",
				"security": "tls",
				"tlsSettings": {
					"serverName": "www.sap.com",
					"allowInsecure": true,
					"alpn": ["h2"],
					"fingerprint": "chrome_pq",
					"pinnedPeerCertSha256": "` + pinHex + `",
					"minVersion": "1.2",
					"maxVersion": "1.3",
					"echConfigList": "` + echB64 + `"
				},
				"grpcSettings": {
					"serviceName": "tr-grpc",
					"authority": "www.sap.com",
					"idle_timeout": 60,
					"health_check_timeout": 20,
					"permit_without_stream": true
				}
			}
		}]
	}`

	entries, err := ParseSubscriptionBody(body)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ParseSubscriptionBody = %d entries, err=%v", len(entries), err)
	}
	e := entries[0]
	if e.Type != "TROJAN" || e.IP != "tr.example.com" || e.Port != 2083 || e.Password != "secret" {
		t.Fatalf("entry = %+v", e)
	}
	out := buildProxyOutbound(ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Password: e.Password, Extra: e.Extra})
	if out.TLS == nil || out.TLS.ServerName != "www.sap.com" || !out.TLS.Insecure {
		t.Fatalf("TLS = %+v", out.TLS)
	}
	if out.TLS.UTLS == nil || out.TLS.UTLS.Fingerprint != "chrome_pq" {
		t.Fatalf("uTLS = %+v", out.TLS.UTLS)
	}
	if out.TLS.MinVersion != "1.2" || out.TLS.MaxVersion != "1.3" {
		t.Fatalf("TLS versions = %q..%q", out.TLS.MinVersion, out.TLS.MaxVersion)
	}
	if out.TLS.ECH == nil || !out.TLS.ECH.Enabled || len(out.TLS.ECH.Config) != 1 || !strings.Contains(out.TLS.ECH.Config[0], "-----BEGIN ECH CONFIGS-----") {
		t.Fatalf("ECH = %+v", out.TLS.ECH)
	}
	if out.Transport == nil || out.Transport.Type != "grpc" || out.Transport.IdleTimeout != "60s" || out.Transport.PingTimeout != "20s" || !out.Transport.PermitWithoutStream {
		t.Fatalf("gRPC transport = %+v", out.Transport)
	}
	var extra map[string]interface{}
	_ = json.Unmarshal(e.Extra, &extra)
	if extra["pinnedPeerCertSha256"] != pinHex {
		t.Fatalf("pinnedPeerCertSha256 = %#v", extra["pinnedPeerCertSha256"])
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "TROJAN", extra))
}

func TestParseJSONOutbound_SingBoxVLESSXHTTPDownloadAndReality(t *testing.T) {
	pbk := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
	body := `{
		"outbounds": [{
			"type": "vless",
			"tag": "DE XHTTP Split",
			"server": "198.51.100.10",
			"server_port": 443,
			"uuid": "af815621-b245-4149-89da-dd184cfc4b3d",
			"packet_encoding": "xudp",
			"tls": {
				"enabled": true,
				"server_name": "www.sap.com",
				"fragment": true,
				"fragment_fallback_delay": "250ms",
				"record_fragment": true,
				"utls": {"enabled": true, "fingerprint": "chrome_pq"},
				"reality": {"enabled": true, "public_key": "` + pbk + `", "short_id": "a1b2c3d4"},
				"ech": {"enabled": true, "query_server_name": "should-be-dropped-on-reality.example"},
				"spoof": "should-be-dropped-on-reality.example",
				"disable_sni": true
			},
			"transport": {
				"type": "xhttp",
				"path": "/up",
				"host": "up.example.com",
				"mode": "packet-up",
				"x_padding_bytes": "150-450",
				"download": {
					"server": "198.51.100.11",
					"server_port": 443,
					"path": "/down",
					"host": "down.example.com",
					"x_padding_bytes": "200-600",
					"tls": {
						"enabled": true,
						"server_name": "www.nvidia.com",
						"utls": {"enabled": true, "fingerprint": "chrome_psk"},
						"reality": {"enabled": true, "public_key": "` + pbk + `", "short_id": "11223344"}
					}
				}
			}
		}]
	}`

	entries, err := ParseSubscriptionBody(body)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ParseSubscriptionBody = %d entries, err=%v", len(entries), err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entries[0].Extra, &extra); err != nil {
		t.Fatal(err)
	}
	out := buildProxyOutbound(ProxyConfig{IP: entries[0].IP, Port: entries[0].Port, Type: entries[0].Type, Extra: entries[0].Extra})
	if out.TLS == nil || out.TLS.Reality == nil || !out.TLS.Reality.Enabled {
		t.Fatalf("Reality missing: %+v", out.TLS)
	}
	// Reality conflicts with ECH, spoof, and disable_sni in sing-box; all three must be suppressed.
	if out.TLS.ECH != nil || out.TLS.Spoof != "" || out.TLS.DisableSNI {
		t.Fatalf("Reality leaked conflicting TLS knobs: ECH=%+v Spoof=%q DisableSNI=%v", out.TLS.ECH, out.TLS.Spoof, out.TLS.DisableSNI)
	}
	if !out.TLS.Fragment || out.TLS.FragmentFallbackDelay != "250ms" || !out.TLS.RecordFragment {
		t.Fatalf("Reality fragment knobs lost: %+v", out.TLS)
	}
	if out.Transport == nil || out.Transport.Type != "xhttp" || out.Transport.Download == nil {
		t.Fatalf("xhttp download missing: %+v", out.Transport)
	}
	dl := out.Transport.Download
	if dl.Server != "198.51.100.11" || dl.ServerPort != 443 || dl.Path != "/down" || dl.XPaddingBytes != "200-600" {
		t.Fatalf("download = %+v", dl)
	}
	if dl.TLS == nil || dl.TLS.Reality == nil || dl.TLS.ServerName != "www.nvidia.com" || dl.TLS.UTLS.Fingerprint != "chrome_psk" {
		t.Fatalf("download TLS = %+v", dl.TLS)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", extra))
}

func TestParseJSONOutbound_XrayXHTTPDownloadSettingsAndStreamOneGuard(t *testing.T) {
	pbk := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x55}, 32))
	makeBody := func(mode string) string {
		return `{
			"remarks": "Xray XHTTP Split",
			"outbounds": [{
				"protocol": "vless",
				"settings": {
					"vnext": [{"address": "198.51.100.20", "port": 443, "users": [{"id": "af815621-b245-4149-89da-dd184cfc4b3d"}]}]
				},
				"streamSettings": {
					"network": "xhttp",
					"security": "reality",
					"realitySettings": {"serverName": "www.sap.com", "publicKey": "` + pbk + `", "shortId": "abcd", "fingerprint": "chrome"},
					"xhttpSettings": {
						"path": "/x",
						"mode": "` + mode + `",
						"extra": {
							"downloadSettings": {
								"address": "198.51.100.21",
								"port": 443,
								"network": "xhttp",
								"security": "reality",
								"realitySettings": {"serverName": "www.amd.com", "publicKey": "` + pbk + `", "shortId": "ef01", "fingerprint": "chrome_pq"},
								"xhttpSettings": {"path": "/dl", "host": "dl.example.com"}
							}
						}
					}
				}
			}]
		}`
	}

	entries, err := ParseSubscriptionBody(makeBody("packet-up"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("packet-up parse err=%v len=%d", err, len(entries))
	}
	var extra map[string]interface{}
	_ = json.Unmarshal(entries[0].Extra, &extra)
	out := buildProxyOutbound(ProxyConfig{IP: entries[0].IP, Port: entries[0].Port, Type: entries[0].Type, Extra: entries[0].Extra})
	if out.Transport == nil || out.Transport.Download == nil || out.Transport.Download.Server != "198.51.100.21" || out.Transport.Download.XPaddingBytes == "" {
		t.Fatalf("packet-up download = %+v", out.Transport)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", extra))

	// stream-one forbids download in sing-box's validator; builder must drop it cleanly.
	entriesOne, err := ParseSubscriptionBody(makeBody("stream-one"))
	if err != nil || len(entriesOne) != 1 {
		t.Fatalf("stream-one parse err=%v len=%d", err, len(entriesOne))
	}
	var extraOne map[string]interface{}
	_ = json.Unmarshal(entriesOne[0].Extra, &extraOne)
	outOne := buildProxyOutbound(ProxyConfig{IP: entriesOne[0].IP, Port: entriesOne[0].Port, Type: entriesOne[0].Type, Extra: entriesOne[0].Extra})
	if outOne.Transport == nil || outOne.Transport.Download != nil {
		t.Fatalf("stream-one should drop download, got %+v", outOne.Transport)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", extraOne))
}

func TestParseJSONOutbound_SingBoxTLSAndTransports(t *testing.T) {
	pubPin := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x77}, sha256.Size))
	body := `{
		"outbounds": [
			{
				"type": "vless",
				"tag": "VLESS HTTPUpgrade TLS",
				"server": "198.51.100.30",
				"server_port": 443,
				"uuid": "af815621-b245-4149-89da-dd184cfc4b3d",
				"tls": {
					"enabled": true,
					"server_name": "hu.example.com",
					"insecure": true,
					"certificate_public_key_sha256": ["` + pubPin + `"],
					"curve_preferences": ["X25519", "P256", "INVALID_CURVE"],
					"utls": {"enabled": true, "fingerprint": "chrome_padding_psk_shuffle"}
				},
				"transport": {
					"type": "httpupgrade",
					"path": "/hu",
					"host": "hu.example.com",
					"headers": {"X-Custom": "1"}
				}
			},
			{
				"type": "vmess",
				"tag": "VMess WS",
				"server": "198.51.100.31",
				"server_port": 443,
				"uuid": "af815621-b245-4149-89da-dd184cfc4b3d",
				"security": "chacha20-poly1305",
				"alter_id": 0,
				"global_padding": true,
				"authenticated_length": true,
				"tls": {"enabled": true, "server_name": "ws.example.com"},
				"transport": {
					"type": "ws",
					"path": "/ws",
					"headers": {"Host": "ws.example.com", "X-Test": "ok"},
					"max_early_data": 2048,
					"early_data_header_name": "Sec-WebSocket-Protocol"
				}
			}
		]
	}`

	entries, err := ParseSubscriptionBody(body)
	if err != nil || len(entries) != 2 {
		t.Fatalf("ParseSubscriptionBody = %d entries, err=%v", len(entries), err)
	}

	// Entry 0: VLESS HTTPUpgrade + SPKI pin overrides insecure + curve filter + chrome_padding_psk_shuffle.
	var e0 map[string]interface{}
	_ = json.Unmarshal(entries[0].Extra, &e0)
	out0 := buildProxyOutbound(ProxyConfig{IP: entries[0].IP, Port: entries[0].Port, Type: entries[0].Type, Extra: entries[0].Extra})
	if out0.TLS == nil || out0.TLS.Insecure || len(out0.TLS.CertificatePublicKeySHA256) != 1 {
		t.Fatalf("SPKI pin should force insecure=false: %+v", out0.TLS)
	}
	if len(out0.TLS.CurvePreferences) != 2 || out0.TLS.CurvePreferences[0] != "X25519" || out0.TLS.CurvePreferences[1] != "P256" {
		t.Fatalf("curve_preferences = %v", out0.TLS.CurvePreferences)
	}
	if out0.TLS.UTLS == nil || out0.TLS.UTLS.Fingerprint != "chrome_padding_psk_shuffle" {
		t.Fatalf("uTLS = %+v", out0.TLS.UTLS)
	}
	if out0.Transport == nil || out0.Transport.Type != "httpupgrade" || out0.Transport.Path != "/hu" || out0.Transport.Host != "hu.example.com" {
		t.Fatalf("httpupgrade transport = %+v", out0.Transport)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", e0))

	// Entry 1: VMess WS.
	var e1 map[string]interface{}
	_ = json.Unmarshal(entries[1].Extra, &e1)
	out1 := buildProxyOutbound(ProxyConfig{IP: entries[1].IP, Port: entries[1].Port, Type: entries[1].Type, Extra: entries[1].Extra})
	if out1.Security != "chacha20-poly1305" || !out1.GlobalPadding || !out1.AuthenticatedLength {
		t.Fatalf("vmess options = %q/%v/%v", out1.Security, out1.GlobalPadding, out1.AuthenticatedLength)
	}
	if out1.Transport == nil || out1.Transport.Type != "ws" || out1.Transport.MaxEarlyData != 2048 || out1.Transport.Headers["Host"] != "ws.example.com" || out1.Transport.Headers["X-Test"] != "ok" {
		t.Fatalf("ws transport = %+v", out1.Transport)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VMESS", e1))
}

func TestVLESSURICertPinEndToEnd(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	host, portText, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	leaf := server.Certificate()
	certPin := sha256.Sum256(leaf.Raw)
	keyPin := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)

	uri := "vless://af815621-b245-4149-89da-dd184cfc4b3d@" + net.JoinHostPort(host, strconv.Itoa(port)) + "?type=xhttp&security=tls&sni=example.com&pinSHA256=" + hex.EncodeToString(certPin[:]) + "#Pinned"
	entry, err := parseVLESSURI(uri)
	if err != nil {
		t.Fatalf("parseVLESSURI: %v", err)
	}
	proxy := ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Extra: entry.Extra}
	cfg, err := BuildPingProbeConfig(proxy, 1080, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prepareXrayCertificatePin(t.Context(), proxy, &cfg, nil); err != nil {
		t.Fatalf("prepareXrayCertificatePin: %v", err)
	}
	for _, out := range cfg.Outbounds {
		if out.Tag == "proxy" {
			if len(out.TLS.CertificatePublicKeySHA256) != 1 || !bytes.Equal(out.TLS.CertificatePublicKeySHA256[0], keyPin[:]) {
				t.Fatalf("unexpected SPKI pin: %v", out.TLS.CertificatePublicKeySHA256)
			}
			assertCoreAcceptsConfig(t, cfg)
			return
		}
	}
	t.Fatal("proxy outbound not found")
}
