package proxy

import (
	"encoding/json"
	"testing"
)

func TestParseSubscriptionBodyJSONAllOutboundsAndHysteria(t *testing.T) {
	jsonBody := `{
  "outbounds": [
    {
      "tag": "basic-proxy-1",
      "protocol": "vless",
      "settings": {
        "vnext": [{"address": "example.com", "port": 443, "users": [{"id": "uuid"}]}]
      }
    },
    {
      "tag": "basic-proxy-2",
      "protocol": "hysteria",
      "settings": {
        "address": "hy2.example.com",
        "port": 3443,
        "version": 2
      },
      "streamSettings": {
        "network": "hysteria",
        "hysteriaSettings": {
          "version": 2,
          "auth": "pass"
        },
        "security": "tls",
        "tlsSettings": {
          "serverName": "hy2.example.com",
          "fingerprint": "chrome",
          "alpn": ["h3"]
        }
      }
    }
  ]
}`

	entries, err := ParseSubscriptionBody(jsonBody)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}

	if entries[0].Type != "VLESS" {
		t.Errorf("expected VLESS, got %s", entries[0].Type)
	}

	if entries[1].Type != "HYSTERIA2" {
		t.Errorf("expected HYSTERIA2, got %s", entries[1].Type)
	}
	if entries[1].IP != "hy2.example.com" {
		t.Errorf("expected IP hy2.example.com, got %s", entries[1].IP)
	}
	if entries[1].Port != 3443 {
		t.Errorf("expected port 3443, got %d", entries[1].Port)
	}
	if entries[1].Password != "pass" {
		t.Errorf("expected password 'pass', got '%s'", entries[1].Password)
	}
}

func TestParseHysteria2URI_UpDownMbps(t *testing.T) {
	cases := []struct {
		name     string
		uri      string
		wantUp   int
		wantDown int
	}{
		{
			name:     "numeric query params",
			uri:      "hy2://secret@hy2.example.com:443?sni=cdn.example.com&upmbps=50&downmbps=200#NL-Hy2",
			wantUp:   50,
			wantDown: 200,
		},
		{
			name:     "unit-suffixed aliases",
			uri:      "hysteria2://secret@hy2.example.com:443?up_mbps=30%20mbps&down_mbps=150Mbps#NL-Hy2",
			wantUp:   30,
			wantDown: 150,
		},
		{
			name:     "invalid and non-positive ignored",
			uri:      "hy2://secret@hy2.example.com:443?upmbps=-5&downmbps=abc#NL-Hy2",
			wantUp:   0,
			wantDown: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry, err := ParseProxyURI(tc.uri)
			if err != nil {
				t.Fatalf("ParseProxyURI: %v", err)
			}
			out := buildProxyOutbound(ProxyConfig{
				IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra,
			})
			if out.UpMbps != tc.wantUp || out.DownMbps != tc.wantDown {
				t.Fatalf("UpMbps/DownMbps = %d/%d, want %d/%d", out.UpMbps, out.DownMbps, tc.wantUp, tc.wantDown)
			}
			sbCfg := mustBuildTunnelModeConfig(t, EngineConfig{
				Proxy: ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra},
				Mode:  ProxyModeTunnel,
			})
			assertCoreAcceptsConfig(t, sbCfg)
		})
	}
}

func TestParseSubscriptionJSON_Hysteria2Bandwidth(t *testing.T) {
	body := `{
  "outbounds": [
    {
      "tag": "hy2-bw",
      "protocol": "hysteria",
      "settings": {"address": "203.0.113.10", "port": 443, "version": 2},
      "streamSettings": {
        "network": "hysteria",
        "hysteriaSettings": {
          "version": 2,
          "auth": "pw",
          "upMbps": 40,
          "downMbps": 120
        },
        "security": "tls",
        "tlsSettings": {"serverName": "cdn.example.com", "alpn": ["h3"]}
      }
    }
  ]
}`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("ParseSubscriptionBody: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entries[0].Extra, &extra); err != nil {
		t.Fatalf("unmarshal extra: %v", err)
	}
	if intFromAny(extra["up_mbps"]) != 40 || intFromAny(extra["down_mbps"]) != 120 {
		t.Fatalf("extra up/down = %v/%v, want 40/120", extra["up_mbps"], extra["down_mbps"])
	}
	sbCfg := mustBuildTunnelModeConfig(t, EngineConfig{
		Proxy: ProxyConfig{
			IP: entries[0].IP, Port: entries[0].Port, Type: entries[0].Type,
			Password: entries[0].Password, Extra: entries[0].Extra,
		},
		Mode: ProxyModeTunnel,
	})
	assertCoreAcceptsConfig(t, sbCfg)
}

func TestParseHysteria2URI_SpecificParamsAndEdgeCases(t *testing.T) {
	t.Run("userpass auth and percent-encoded characters", func(t *testing.T) {
		uri := "hy2://alice%40mail:s3cr%2B%2Fet@hy2.example.com:8443?sni=edge.example.com&obfs=Salamander&obfs_password=mask123&allowInsecure=1&pinSHA256=AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99#UserPass"
		entry, err := ParseProxyURI(uri)
		if err != nil {
			t.Fatalf("ParseProxyURI: %v", err)
		}
		if entry.Port != 8443 || entry.IP != "hy2.example.com" {
			t.Fatalf("endpoint = %s:%d", entry.IP, entry.Port)
		}
		if entry.Password != "alice@mail:s3cr+/et" {
			t.Fatalf("Password = %q, want %q", entry.Password, "alice@mail:s3cr+/et")
		}
		var ex map[string]interface{}
		if err := json.Unmarshal(entry.Extra, &ex); err != nil {
			t.Fatal(err)
		}
		if ex["password"] != "alice@mail:s3cr+/et" {
			t.Fatalf("extra.password = %v", ex["password"])
		}
		if ex["obfs_type"] != "salamander" || ex["obfs_password"] != "mask123" {
			t.Fatalf("obfs = %v / %v", ex["obfs_type"], ex["obfs_password"])
		}
		if insecure, _ := ex["insecure"].(bool); !insecure {
			t.Fatalf("expected insecure=true from allowInsecure=1, got %v", ex["insecure"])
		}
		if ex["pinnedPeerCertSha256"] == "" {
			t.Fatal("expected pinSHA256 to be preserved in pinnedPeerCertSha256")
		}
		out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra})
		if out.Password != "alice@mail:s3cr+/et" {
			t.Fatalf("outbound Password = %q", out.Password)
		}
		if out.Obfs == nil || out.Obfs.Type != "salamander" || out.Obfs.Password != "mask123" {
			t.Fatalf("outbound Obfs = %+v", out.Obfs)
		}
		assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{
			Proxy: ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra},
			Mode:  ProxyModeTunnel,
		}))
	})

	t.Run("omitted port defaults to 443", func(t *testing.T) {
		entry, err := ParseProxyURI("hy2://secret@hy2.example.com/?peer=sni.example.com&obfs=none#DefaultPort")
		if err != nil {
			t.Fatalf("ParseProxyURI: %v", err)
		}
		if entry.Port != 443 {
			t.Fatalf("Port = %d, want 443", entry.Port)
		}
		out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra})
		if out.ServerPort != 443 || out.TLS == nil || out.TLS.ServerName != "sni.example.com" {
			t.Fatalf("outbound = %+v", out)
		}
		if out.Obfs != nil {
			t.Fatalf("obfs=none must not emit out.Obfs, got %+v", out.Obfs)
		}
		assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{
			Proxy: ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra},
			Mode:  ProxyModeTunnel,
		}))
	})

	t.Run("port range in URI authority (IPv4 and IPv6)", func(t *testing.T) {
		for _, tc := range []struct {
			uri       string
			wantIP    string
			wantPort  int
			wantPorts []string
		}{
			{
				uri:       "hy2://secret@203.0.113.9:20000-50000?sni=example.com&hop-interval=3#HopAuth",
				wantIP:    "203.0.113.9",
				wantPort:  20000,
				wantPorts: []string{"20000:50000"},
			},
			{
				uri:       "hysteria2://user:pw@[2001:db8::1]:443,24000-24031/?sni=example.com#IPv6Hop",
				wantIP:    "2001:db8::1",
				wantPort:  443,
				wantPorts: []string{"443:443", "24000:24031"},
			},
		} {
			entry, err := ParseProxyURI(tc.uri)
			if err != nil {
				t.Fatalf("ParseProxyURI(%q): %v", tc.uri, err)
			}
			if entry.IP != tc.wantIP || entry.Port != tc.wantPort {
				t.Fatalf("%q: endpoint = %s:%d, want %s:%d", tc.uri, entry.IP, entry.Port, tc.wantIP, tc.wantPort)
			}
			out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra})
			if len(out.ServerPorts) != len(tc.wantPorts) {
				t.Fatalf("%q: ServerPorts = %v, want %v", tc.uri, out.ServerPorts, tc.wantPorts)
			}
			for i := range tc.wantPorts {
				if out.ServerPorts[i] != tc.wantPorts[i] {
					t.Fatalf("%q: ServerPorts[%d] = %q, want %q", tc.uri, i, out.ServerPorts[i], tc.wantPorts[i])
				}
			}
			assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{
				Proxy: ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra},
				Mode:  ProxyModeTunnel,
			}))
		}
	})
}

func TestParseSubscriptionJSON_Hysteria2XrayAllowInsecureAndPin(t *testing.T) {
	body := `{
  "outbounds": [
    {
      "tag": "hy2-xray-selfsigned",
      "protocol": "hysteria",
      "settings": {"address": "203.0.113.11", "port": 0, "version": 2},
      "streamSettings": {
        "network": "hysteria",
        "hysteriaSettings": {"version": 2, "auth": "user:secret"},
        "security": "tls",
        "tlsSettings": {
          "serverName": "selfsigned.example.test",
          "allowInsecure": true,
          "alpn": ["h3", "hysteria"],
          "pinnedPeerCertSha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
        },
        "finalmask": {
          "udp": [{"type": "salamander", "settings": {"password": "obfs-pw"}}],
          "quicParams": {"udpHop": {"ports": "24000-24031", "interval": "3-8"}}
        }
      }
    }
  ]
}`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("ParseSubscriptionBody: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.Port != 24000 {
		t.Fatalf("Port = %d, want 24000 (fallback from udpHop)", e.Port)
	}
	var ex map[string]interface{}
	if err := json.Unmarshal(e.Extra, &ex); err != nil {
		t.Fatal(err)
	}
	if ins, _ := ex["insecure"].(bool); !ins {
		t.Fatalf("allowInsecure was dropped: %v", ex["insecure"])
	}
	if ex["alpn"] != "h3,hysteria" {
		t.Fatalf("alpn = %v, want h3,hysteria", ex["alpn"])
	}
	if ex["pinnedPeerCertSha256"] != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("pinnedPeerCertSha256 = %v", ex["pinnedPeerCertSha256"])
	}
	out := buildProxyOutbound(ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Password: e.Password, Extra: e.Extra})
	if out.HopInterval != "30s" || out.HopIntervalMax != "30s" {
		t.Fatalf("HopInterval/Max = %q/%q, want 30s/30s (clamped from 3-8)", out.HopInterval, out.HopIntervalMax)
	}
	assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{
		Proxy: ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Password: e.Password, Extra: e.Extra},
		Mode:  ProxyModeTunnel,
	}))
}

func TestParseSubscriptionJSON_SingBoxHysteria2(t *testing.T) {
	body := `{
  "outbounds": [
    {
      "type": "hysteria2",
      "tag": "sb-hy2",
      "server": "203.0.113.20",
      "server_port": 443,
      "server_ports": ["20000:30000", "40000:40000"],
      "hop_interval": "3s",
      "hop_interval_max": "12s",
      "up_mbps": 50,
      "down_mbps": 200,
      "password": "alice:bob",
      "obfs": {
        "type": "gecko",
        "password": "gecko-secret",
        "min_packet_size": 600,
        "max_packet_size": 1100
      },
      "tls": {
        "enabled": true,
        "server_name": "hy2.example.test",
        "insecure": true,
        "alpn": ["h3"]
      }
    }
  ]
}`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("ParseSubscriptionBody: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.Type != "HYSTERIA2" || e.IP != "203.0.113.20" || e.Port != 443 || e.Password != "alice:bob" {
		t.Fatalf("unexpected entry: %+v", e)
	}
	out := buildProxyOutbound(ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Password: e.Password, Extra: e.Extra})
	if out.UpMbps != 50 || out.DownMbps != 200 {
		t.Fatalf("UpMbps/DownMbps = %d/%d", out.UpMbps, out.DownMbps)
	}
	if out.HopInterval != "30s" || out.HopIntervalMax != "30s" {
		t.Fatalf("HopInterval/Max = %q/%q, want 30s/30s", out.HopInterval, out.HopIntervalMax)
	}
	if out.Obfs == nil || out.Obfs.Type != "gecko" || out.Obfs.Password != "gecko-secret" || out.Obfs.MinPacketSize != 600 || out.Obfs.MaxPacketSize != 1100 {
		t.Fatalf("Obfs = %+v", out.Obfs)
	}
	if out.TLS == nil || !out.TLS.Insecure || out.TLS.ServerName != "hy2.example.test" {
		t.Fatalf("TLS = %+v", out.TLS)
	}
	assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{
		Proxy: ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Password: e.Password, Extra: e.Extra},
		Mode:  ProxyModeTunnel,
	}))
}
