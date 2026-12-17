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
	"context"
	"encoding/json"
	"testing"

	"resultproxy-wails/internal/config"
)

func remnawaveSampleSubscriptionJSON() string {
	return `[
  {
    "remarks": "NL XHTTP",
    "outbounds": [
      {
        "tag": "proxy",
        "protocol": "vless",
        "settings": {
          "vnext": [{"address": "203.0.113.10", "port": 2053, "users": [{"id": "af815621-b245-4149-89da-dd184cfc4b3d", "encryption": "none"}]}]
        },
        "streamSettings": {
          "network": "xhttp",
          "security": "reality",
          "xhttpSettings": {"mode": "auto", "path": "/xhttp-test"},
          "realitySettings": {"serverName": "www.apple.com", "publicKey": "dGVzdC1wdWJsaWMta2V5LTAxMjM0NTY3ODkwMTIzNDU=", "shortId": "abcd", "fingerprint": "chrome"}
        }
      }
    ]
  },
  {
    "remarks": "NL gRPC",
    "outbounds": [
      {
        "tag": "proxy",
        "protocol": "vless",
        "settings": {
          "vnext": [{"address": "203.0.113.10", "port": 2083, "users": [{"id": "af815621-b245-4149-89da-dd184cfc4b3d", "encryption": "none"}]}]
        },
        "streamSettings": {
          "network": "grpc",
          "security": "reality",
          "grpcSettings": {"serviceName": "grpc-svc", "multiMode": false},
          "realitySettings": {"serverName": "www.apple.com", "publicKey": "dGVzdC1wdWJsaWMta2V5LTAxMjM0NTY3ODkwMTIzNDU=", "shortId": "abcd", "fingerprint": "chrome"}
        }
      }
    ]
  },
  {
    "remarks": "NL Hy2",
    "outbounds": [
      {
        "tag": "proxy",
        "protocol": "hysteria",
        "settings": {"address": "203.0.113.10", "port": 443, "version": 2},
        "streamSettings": {
          "network": "hysteria",
          "hysteriaSettings": {"version": 2, "auth": "hy2-pass"},
          "security": "tls",
          "tlsSettings": {"serverName": "cdn.example.com", "alpn": ["h3"]}
        }
      }
    ]
  }
]`
}

func TestRemnawaveSubscription_ParsesXHTTPGRPCAndHysteria2(t *testing.T) {
	entries, err := ParseSubscriptionBody(remnawaveSampleSubscriptionJSON())
	if err != nil {
		t.Fatalf("ParseSubscriptionBody: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(entries))
	}
	if entries[0].Type != "VLESS" || entries[0].Port != 2053 {
		t.Fatalf("entry[0] = %+v", entries[0])
	}
	if entries[1].Type != "VLESS" || entries[1].Port != 2083 {
		t.Fatalf("entry[1] = %+v", entries[1])
	}
	if entries[2].Type != "HYSTERIA2" || entries[2].Port != 443 || entries[2].Password != "hy2-pass" {
		t.Fatalf("entry[2] = %+v", entries[2])
	}
}

func TestRemnawaveTransports_CoreAcceptsTunnelConfigs(t *testing.T) {
	entries, err := ParseSubscriptionBody(remnawaveSampleSubscriptionJSON())
	if err != nil {
		t.Fatalf("ParseSubscriptionBody: %v", err)
	}

	for _, routingMode := range []RoutingMode{ModeSmart, ModeGlobal} {
		for _, entry := range entries {
			t.Run(string(routingMode)+"/"+entry.Name, func(t *testing.T) {
				cfg := EngineConfig{
					Mode:        ProxyModeTunnel,
					RoutingMode: routingMode,
					Proxy: ProxyConfig{
						ID:       entry.ID,
						IP:       entry.IP,
						Port:     entry.Port,
						Type:     entry.Type,
						Username: entry.Username,
						Password: entry.Password,
						Extra:    entry.Extra,
					},
					BlockedDomains: []string{"discord.com"},
					BlockedCIDRs:   []string{"66.22.192.0/18"},
				}
				sbCfg := mustBuildTunnelModeConfig(t, cfg)
				assertCoreAcceptsConfig(t, sbCfg)

				var tunIn *SBInbound
				for i := range sbCfg.Inbounds {
					if sbCfg.Inbounds[i].Tag == "tun-in" {
						tunIn = &sbCfg.Inbounds[i]
						break
					}
				}
				if tunIn == nil {
					t.Fatal("missing tun-in inbound")
				}
				if tunIn.UDPMapping != "endpoint_independent" || tunIn.UDPFiltering != "endpoint_independent" {
					t.Fatalf("unexpected TUN NAT policy: mapping=%q filtering=%q", tunIn.UDPMapping, tunIn.UDPFiltering)
				}
				if routingMode == ModeSmart {
					if !sbCfg.Route.FindProcess {
						t.Fatal("Smart tunnel mode must enable find_process for Discord")
					}
					if discordRuleIndex(sbCfg.Route.Rules) < 0 {
						t.Fatal("Smart tunnel mode missing Discord process rule")
					}
				} else if sbCfg.Route.Final != "proxy" {
					t.Fatalf("Global tunnel mode Final = %q, want proxy", sbCfg.Route.Final)
				}
			})
		}
	}
}

func TestRankAutoCandidates_MixedRemnawaveTransports(t *testing.T) {
	isolateNodeStats(t)
	ResetAutoSweepCache()
	defer ResetAutoSweepCache()
	stubProbeResolver(t)

	oldBind := autoProbeBindsToLAN
	defer func() { autoProbeBindsToLAN = oldBind }()
	autoProbeBindsToLAN = func() bool { return false }

	oldTCP, oldTLS, oldHY := pingTCPProbe, autoTLSProbe, pingHysteria2StrictProbe
	defer func() {
		pingTCPProbe, autoTLSProbe, pingHysteria2StrictProbe = oldTCP, oldTLS, oldHY
	}()

	pingTCPProbe = func(ip string, port int) (int64, bool, string) {
		switch ip {
		case "203.0.113.1":
			return 80, true, ""
		case "203.0.113.2":
			return 85, true, ""
		default:
			return 95, true, ""
		}
	}
	autoTLSProbe = func(ip string, _ int, _ string, _ []string) (int64, bool, string) {
		switch ip {
		case "203.0.113.1":
			return 90, true, ""
		case "203.0.113.2":
			return 95, true, ""
		default:
			return 105, true, ""
		}
	}
	pingHysteria2StrictProbe = func(ip string, _ int, _ Hysteria2QUICOptions) (int64, bool, string, string) {
		if ip == "203.0.113.1" {
			return 75, true, "", "ok"
		}
		return 110, true, "", "ok"
	}

	mkXHTTP := func(name, ip string) config.ProxyEntry {
		return config.ProxyEntry{
			ID: name, Name: name, IP: ip, Port: 2053, Type: "VLESS",
			Extra: json.RawMessage(`{"network":"xhttp","security":"reality","sni":"www.apple.com","pbk":"abc"}`),
		}
	}
	mkGRPC := func(name, ip string) config.ProxyEntry {
		return config.ProxyEntry{
			ID: name, Name: name, IP: ip, Port: 2083, Type: "VLESS",
			Extra: json.RawMessage(`{"network":"grpc","security":"reality","sni":"www.apple.com","pbk":"abc"}`),
		}
	}
	mkHY2 := func(name, ip string) config.ProxyEntry {
		return config.ProxyEntry{
			ID: name, Name: name, IP: ip, Port: 443, Type: "HYSTERIA2",
			Extra: json.RawMessage(`{"password":"secret","sni":"cdn.example.com","alpn":"h3"}`),
		}
	}

	members := []config.ProxyEntry{
		mkXHTTP("NL XHTTP", "203.0.113.1"),
		mkGRPC("NL gRPC", "203.0.113.1"),
		mkHY2("NL Hy2", "203.0.113.1"),
		mkXHTTP("DE XHTTP", "203.0.113.2"),
		mkGRPC("DE gRPC", "203.0.113.2"),
		mkHY2("DE Hy2", "203.0.113.2"),
		mkXHTTP("PL XHTTP", "203.0.113.3"),
		mkGRPC("PL gRPC", "203.0.113.3"),
		mkHY2("PL Hy2", "203.0.113.3"),
	}

	// Mark NL XHTTP as failing UDP relay so ranking must demote it below healthy candidates.
	nodeStats().RecordUDPRelay(AutoNodeKey(members[0]), false)

	got, diag := RankAutoCandidates(context.Background(), members, "")
	if len(got) == 0 || len(got) > AutoMaxCandidates {
		t.Fatalf("unexpected candidates len=%d (diag phase1=%d phase2=%d)", len(got), len(diag.Phase1), len(diag.Phase2))
	}
	if AutoNodeKey(got[0]) == AutoNodeKey(members[0]) {
		t.Fatalf("node with failed UDP relay should not rank first: %+v", got[0])
	}
}

func TestXHTTP_MinPostsIntervalDefaultAndOverride(t *testing.T) {
	out := outboundFromExtra(t, "VLESS", xhttpNodeExtra(nil))
	if out.Transport == nil || string(out.Transport.ScMinPostsIntervalMs) != `"5"` {
		t.Fatalf("expected default sc_min_posts_interval_ms=\"5\", got %s", out.Transport.ScMinPostsIntervalMs)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", xhttpNodeExtra(nil)))

	// Explicit node config wins over default.
	explicit := xhttpNodeExtra(map[string]interface{}{"scMinPostsIntervalMs": 12})
	outExplicit := outboundFromExtra(t, "VLESS", explicit)
	if string(outExplicit.Transport.ScMinPostsIntervalMs) != "12" {
		t.Fatalf("expected explicit sc_min_posts_interval_ms=12, got %s", outExplicit.Transport.ScMinPostsIntervalMs)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", explicit))

	// stream-one omits sc_min_posts_interval_ms and accepts env override.
	t.Setenv("RESULTV_XHTTP_MODE", "stream-one")
	outStream := outboundFromExtra(t, "VLESS", xhttpNodeExtra(nil))
	if outStream.Transport.Mode != "stream-one" {
		t.Fatalf("expected RESULTV_XHTTP_MODE=stream-one, got %q", outStream.Transport.Mode)
	}
	if len(outStream.Transport.ScMinPostsIntervalMs) != 0 {
		t.Fatalf("stream-one must omit sc_min_posts_interval_ms, got %s", outStream.Transport.ScMinPostsIntervalMs)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", xhttpNodeExtra(nil)))
}

func TestRankAutoCandidates_ReservesShortlistSlotForHysteria2AndPrefersGRPC(t *testing.T) {
	isolateNodeStats(t)
	ResetAutoSweepCache()
	defer ResetAutoSweepCache()
	stubProbeResolver(t)

	oldBind := autoProbeBindsToLAN
	defer func() { autoProbeBindsToLAN = oldBind }()
	autoProbeBindsToLAN = func() bool { return false }

	oldTCP, oldTLS, oldHY := pingTCPProbe, autoTLSProbe, pingHysteria2StrictProbe
	defer func() {
		pingTCPProbe, autoTLSProbe, pingHysteria2StrictProbe = oldTCP, oldTLS, oldHY
	}()

	// 6 TCP endpoints all answer faster than Hysteria2 QUIC+TLS handshake.
	pingTCPProbe = func(_ string, _ int) (int64, bool, string) { return 80, true, "" }
	autoTLSProbe = func(_ string, _ int, _ string, _ []string) (int64, bool, string) { return 85, true, "" }
	pingHysteria2StrictProbe = func(_ string, _ int, _ Hysteria2QUICOptions) (int64, bool, string, string) { return 95, true, "", "ok" }

	mkXHTTP := func(name, ip string) config.ProxyEntry {
		return config.ProxyEntry{
			ID: name, Name: name, IP: ip, Port: 2053, Type: "VLESS",
			Extra: json.RawMessage(`{"network":"xhttp","security":"reality","sni":"www.apple.com","pbk":"abc"}`),
		}
	}
	mkGRPC := func(name, ip string) config.ProxyEntry {
		return config.ProxyEntry{
			ID: name, Name: name, IP: ip, Port: 2083, Type: "VLESS",
			Extra: json.RawMessage(`{"network":"grpc","security":"reality","sni":"www.apple.com","pbk":"abc"}`),
		}
	}
	mkHY2 := func(name, ip string) config.ProxyEntry {
		return config.ProxyEntry{
			ID: name, Name: name, IP: ip, Port: 443, Type: "HYSTERIA2",
			Extra: json.RawMessage(`{"password":"secret","sni":"cdn.example.com","alpn":"h3"}`),
		}
	}

	members := []config.ProxyEntry{
		mkXHTTP("NL XHTTP", "203.0.113.1"),
		mkGRPC("NL gRPC", "203.0.113.1"),
		mkXHTTP("DE XHTTP", "203.0.113.2"),
		mkGRPC("DE gRPC", "203.0.113.2"),
		mkXHTTP("PL XHTTP", "203.0.113.3"),
		mkGRPC("PL gRPC", "203.0.113.3"),
		mkHY2("NL Hy2", "203.0.113.1"),
	}

	got, diag := RankAutoCandidates(context.Background(), members, "")
	if len(got) != AutoMaxCandidates {
		t.Fatalf("expected %d candidates, got %d", AutoMaxCandidates, len(got))
	}
	// gRPC must outrank packet-up/auto XHTTP at equal RTT.
	if got[0].Name != "NL gRPC" {
		t.Fatalf("expected NL gRPC to rank first ahead of auto/packet-up XHTTP, got %q", got[0].Name)
	}
	// Reserved shortlist slot must let NL Hy2 reach Phase 2 despite 6 faster TCP SYN probes.
	foundHY2Phase2 := false
	for _, r := range diag.Phase2 {
		if r.Key == AutoNodeKey(members[6]) {
			foundHY2Phase2 = true
			break
		}
	}
	if !foundHY2Phase2 {
		t.Fatalf("expected NL Hy2 to receive a reserved Phase 2 shortlist slot, phase2=%+v", diag.Phase2)
	}
}
