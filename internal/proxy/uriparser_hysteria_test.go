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
