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
	"encoding/json"
	"testing"
	"time"

	"github.com/sagernet/sing-box/option"
	sbjson "github.com/sagernet/sing/common/json"
)

func TestBuildProxyOutbound_Hysteria2DefaultQUICLivenessTimeouts(t *testing.T) {
	out := buildProxyOutbound(ProxyConfig{
		Type:     "HYSTERIA2",
		IP:       "203.0.113.10",
		Port:     443,
		Password: "secret",
	})
	if out.IdleTimeout != hysteria2IdleTimeout {
		t.Fatalf("IdleTimeout = %q, want %q", out.IdleTimeout, hysteria2IdleTimeout)
	}
	if out.KeepAlivePeriod != hysteria2KeepAlivePeriod {
		t.Fatalf("KeepAlivePeriod = %q, want %q", out.KeepAlivePeriod, hysteria2KeepAlivePeriod)
	}

	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal outbound: %v", err)
	}
	var decoded option.Hysteria2OutboundOptions
	if err := sbjson.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("sing-box unmarshal Hysteria2OutboundOptions: %v", err)
	}
	if got := decoded.IdleTimeout.Build(); got != 15*time.Second {
		t.Fatalf("decoded IdleTimeout = %v, want 15s", got)
	}
	if got := decoded.KeepAlivePeriod.Build(); got != 5*time.Second {
		t.Fatalf("decoded KeepAlivePeriod = %v, want 5s", got)
	}
}

func TestBuildProxyOutbound_Hysteria2ObfsHonorsIdleTimeout(t *testing.T) {
	// With ChromeParrot enabled, quic-go overrides even a correctly decoded
	// idle_timeout with 30s. Two 12s health checks can fail before redial.
	for _, tc := range []struct {
		name        string
		extra       string
		wantDisable bool
		wantIdle    time.Duration
	}{
		{"salamander", `{"obfs_type":"salamander","obfs_password":"pw"}`, true, 15 * time.Second},
		{"custom timeout", `{"obfs_type":"salamander","obfs_password":"pw","idle_timeout":"9s"}`, true, 9 * time.Second},
		{"gecko", `{"obfs_type":"gecko","obfs_password":"pw"}`, true, 15 * time.Second},
		{"plain", `{}`, false, 15 * time.Second},
		{"missing password", `{"obfs_type":"salamander"}`, false, 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := buildProxyOutbound(ProxyConfig{
				Type: "hysteria2", IP: "203.0.113.10", Port: 24000,
				Password: "secret", Extra: json.RawMessage(tc.extra),
			})
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var opts option.Hysteria2OutboundOptions
			if err := sbjson.Unmarshal(raw, &opts); err != nil {
				t.Fatal(err)
			}
			if opts.DisableChromeParrot != tc.wantDisable || opts.IdleTimeout.Build() != tc.wantIdle {
				t.Fatalf("disable_chrome_parrot=%t idle_timeout=%v, want %t and %v",
					opts.DisableChromeParrot, opts.IdleTimeout.Build(), tc.wantDisable, tc.wantIdle)
			}
		})
	}
}

func TestBuildProxyOutbound_Hysteria2ExtraOverridesAndGuardsInvalidDurations(t *testing.T) {
	custom := buildProxyOutbound(ProxyConfig{
		Type:     "HYSTERIA2",
		IP:       "203.0.113.10",
		Port:     443,
		Password: "secret",
		Extra:    json.RawMessage(`{"idle_timeout":"20s","keepAlivePeriod":"7"}`),
	})
	if custom.IdleTimeout != "20s" {
		t.Fatalf("custom IdleTimeout = %q, want 20s", custom.IdleTimeout)
	}
	if custom.KeepAlivePeriod != "7s" {
		t.Fatalf("custom KeepAlivePeriod = %q, want 7s", custom.KeepAlivePeriod)
	}

	invalid := buildProxyOutbound(ProxyConfig{
		Type:     "HYSTERIA2",
		IP:       "203.0.113.10",
		Port:     443,
		Password: "secret",
		Extra:    json.RawMessage(`{"idle_timeout":"not-a-duration","keep_alive_period":"-3s"}`),
	})
	if invalid.IdleTimeout != hysteria2IdleTimeout {
		t.Fatalf("invalid IdleTimeout = %q, want fallback %q", invalid.IdleTimeout, hysteria2IdleTimeout)
	}
	if invalid.KeepAlivePeriod != hysteria2KeepAlivePeriod {
		t.Fatalf("invalid KeepAlivePeriod = %q, want fallback %q", invalid.KeepAlivePeriod, hysteria2KeepAlivePeriod)
	}
}

func TestBuildProxyOutbound_NonHysteria2DoesNotSetTopLevelQUICTimeouts(t *testing.T) {
	out := buildProxyOutbound(ProxyConfig{
		Type: "VLESS",
		IP:   "203.0.113.10",
		Port: 2053,
		Extra: json.RawMessage(`{"uuid":"af815621-b245-4149-89da-dd184cfc4b3d","network":"xhttp"}`),
	})
	if out.IdleTimeout != "" || out.KeepAlivePeriod != "" {
		t.Fatalf("unexpected top-level QUIC timeouts on VLESS outbound: idle=%q keepalive=%q",
			out.IdleTimeout, out.KeepAlivePeriod)
	}
	if out.BBRProfile != "" || out.InitialPacketSize != 0 || out.DisablePathMTUDiscovery {
		t.Fatalf("unexpected Hysteria2 QUIC fields on VLESS outbound: bbr=%q pkt=%d dpmtud=%t",
			out.BBRProfile, out.InitialPacketSize, out.DisablePathMTUDiscovery)
	}
}

func TestBuildProxyOutbound_Hysteria2BBRProfileAndObfsMTUGuards(t *testing.T) {
	t.Run("defaults conservative BBR and leaves plain PMTUD untouched", func(t *testing.T) {
		cfg := ProxyConfig{
			Type:     "HYSTERIA2",
			IP:       "203.0.113.10",
			Port:     443,
			Password: "secret",
			Extra:    json.RawMessage(`{"sni":"cdn.example.com"}`),
		}
		out := buildProxyOutbound(cfg)
		if out.BBRProfile != "conservative" {
			t.Fatalf("BBRProfile = %q, want conservative", out.BBRProfile)
		}
		if out.InitialPacketSize != 0 || out.DisablePathMTUDiscovery {
			t.Fatalf("plain HY2 should not override MTU/PMTUD: pkt=%d dpmtud=%t",
				out.InitialPacketSize, out.DisablePathMTUDiscovery)
		}
		assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{Proxy: cfg, Mode: ProxyModeTunnel}))
	})

	t.Run("salamander and gecko set safe initial packet size and disable blind PMTUD", func(t *testing.T) {
		for _, obfs := range []string{"salamander", "gecko"} {
			cfg := ProxyConfig{
				Type:     "HYSTERIA2",
				IP:       "203.0.113.10",
				Port:     24000,
				Password: "secret",
				Extra:    json.RawMessage(`{"sni":"cdn.example.com","obfs_type":"` + obfs + `","obfs_password":"pw"}`),
			}
			out := buildProxyOutbound(cfg)
			if out.BBRProfile != "conservative" {
				t.Fatalf("%s: BBRProfile = %q, want conservative", obfs, out.BBRProfile)
			}
			if out.InitialPacketSize != 1350 || !out.DisablePathMTUDiscovery {
				t.Fatalf("%s: pkt=%d dpmtud=%t, want 1350 and true", obfs, out.InitialPacketSize, out.DisablePathMTUDiscovery)
			}
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var decoded option.Hysteria2OutboundOptions
			if err := sbjson.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("%s: unmarshal Hysteria2OutboundOptions: %v", obfs, err)
			}
			if decoded.BBRProfile != "conservative" || decoded.InitialPacketSize != 1350 || !decoded.DisablePathMTUDiscovery {
				t.Fatalf("%s: decoded bbr=%q pkt=%d dpmtud=%t",
					obfs, decoded.BBRProfile, decoded.InitialPacketSize, decoded.DisablePathMTUDiscovery)
			}
			assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{Proxy: cfg, Mode: ProxyModeTunnel}))
		}
	})

	t.Run("explicit overrides honored and invalid values guarded", func(t *testing.T) {
		valid := ProxyConfig{
			Type:     "HYSTERIA2",
			IP:       "203.0.113.10",
			Port:     24000,
			Password: "secret",
			Extra: json.RawMessage(`{
				"sni":"cdn.example.com",
				"obfs_type":"salamander",
				"obfs_password":"pw",
				"bbr_profile":"standard",
				"initial_packet_size":1280,
				"disable_path_mtu_discovery":false
			}`),
		}
		out := buildProxyOutbound(valid)
		if out.BBRProfile != "standard" || out.InitialPacketSize != 1280 || out.DisablePathMTUDiscovery {
			t.Fatalf("explicit overrides not honored: bbr=%q pkt=%d dpmtud=%t",
				out.BBRProfile, out.InitialPacketSize, out.DisablePathMTUDiscovery)
		}
		assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{Proxy: valid, Mode: ProxyModeTunnel}))

		invalid := ProxyConfig{
			Type:     "HYSTERIA2",
			IP:       "203.0.113.10",
			Port:     24000,
			Password: "secret",
			Extra: json.RawMessage(`{
				"sni":"cdn.example.com",
				"obfs_type":"salamander",
				"obfs_password":"pw",
				"bbr_profile":"turbo-bogus",
				"initial_packet_size":900
			}`),
		}
		outInv := buildProxyOutbound(invalid)
		if outInv.BBRProfile != "conservative" || outInv.InitialPacketSize != 1350 {
			t.Fatalf("invalid values not guarded: bbr=%q pkt=%d", outInv.BBRProfile, outInv.InitialPacketSize)
		}
		assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{Proxy: invalid, Mode: ProxyModeTunnel}))
	})

	t.Run("Xray JSON finalmask quicParams bbrProfile round-trips", func(t *testing.T) {
		body := `[{
			"remarks": "NL Hy2",
			"outbounds": [{
				"tag": "proxy",
				"protocol": "hysteria",
				"settings": {"address": "203.0.113.10", "port": 24000, "version": 2},
				"streamSettings": {
					"network": "hysteria",
					"hysteriaSettings": {"version": 2, "auth": "secret"},
					"security": "tls",
					"tlsSettings": {"serverName": "cdn.example.com", "alpn": ["h3"]},
					"finalmask": {
						"udp": [{"type": "salamander", "settings": {"password": "mask"}}],
						"quicParams": {"congestion": "bbr", "bbrProfile": "aggressive"}
					}
				}
			}]
		}]`
		entries, err := ParseSubscriptionBody(body)
		if err != nil || len(entries) != 1 {
			t.Fatalf("ParseSubscriptionBody: entries=%d err=%v", len(entries), err)
		}
		cfg := ProxyConfig{
			Type: entries[0].Type, IP: entries[0].IP, Port: entries[0].Port,
			Password: entries[0].Password, Extra: entries[0].Extra,
		}
		out := buildProxyOutbound(cfg)
		if out.BBRProfile != "aggressive" || out.InitialPacketSize != 1350 || !out.DisablePathMTUDiscovery {
			t.Fatalf("round-trip got bbr=%q pkt=%d dpmtud=%t", out.BBRProfile, out.InitialPacketSize, out.DisablePathMTUDiscovery)
		}
		assertCoreAcceptsConfig(t, mustBuildTunnelModeConfig(t, EngineConfig{Proxy: cfg, Mode: ProxyModeTunnel}))
	})
}
