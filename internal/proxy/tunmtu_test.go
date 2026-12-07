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

import "testing"

func TestTunMTUOverride(t *testing.T) {
	cases := []struct {
		name      string
		env       string
		proxyType string
		want      uint32
	}{
		{"default non-WG caps below 4096", "", "HYSTERIA2", defaultNonWGTunMTU},
		{"default VLESS caps below 4096", "", "VLESS", defaultNonWGTunMTU},
		{"WireGuard leaves TUN MTU unset", "", "WIREGUARD", 0},
		{"AmneziaWG leaves TUN MTU unset", "", "AMNEZIAWG", 0},
		{"env override applies to non-WG", "1380", "HYSTERIA2", 1380},
		{"env override applies to WG too", "1420", "WIREGUARD", 1420},
		{"lower bound accepted", "576", "VLESS", 576},
		{"upper bound accepted", "65535", "VLESS", 65535},
		{"below min ignored", "500", "VLESS", defaultNonWGTunMTU},
		{"above max ignored", "70000", "VLESS", defaultNonWGTunMTU},
		{"garbage ignored", "abc", "VLESS", defaultNonWGTunMTU},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv("RESULTV_TUN_MTU", tc.env)
			}
			if got := effectiveTunMTU(tc.proxyType); got != tc.want {
				t.Fatalf("effectiveTunMTU(%q) with RESULTV_TUN_MTU=%q = %d, want %d",
					tc.proxyType, tc.env, got, tc.want)
			}
		})
	}
}

func TestBuildTunnelModeConfig_TunMTUPassesCoreValidation(t *testing.T) {
	for _, mtuEnv := range []string{"", "1380", "4064"} {
		t.Run("mtu_"+mtuEnv, func(t *testing.T) {
			if mtuEnv != "" {
				t.Setenv("RESULTV_TUN_MTU", mtuEnv)
			}
			sbCfg := tunnelConfigFromExtra(t, "HYSTERIA2", map[string]interface{}{
				"password": "secret",
				"sni":      "cdn.example.com",
			})
			assertCoreAcceptsConfig(t, sbCfg)
		})
	}
}
