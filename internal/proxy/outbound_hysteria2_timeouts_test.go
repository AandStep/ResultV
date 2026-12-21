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
}
