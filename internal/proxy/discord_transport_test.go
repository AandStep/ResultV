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

	"resultproxy-wails/internal/config"
)

func TestXHTTP_MinPostsIntervalDefaultAndOverride(t *testing.T) {
	out := outboundFromExtra(t, "VLESS", xhttpNodeExtra(nil))
	if out.Transport == nil || string(out.Transport.ScMinPostsIntervalMs) != `"5"` {
		t.Fatalf("expected default sc_min_posts_interval_ms=\"5\", got %s", out.Transport.ScMinPostsIntervalMs)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", xhttpNodeExtra(nil)))

	explicit := xhttpNodeExtra(map[string]interface{}{"scMinPostsIntervalMs": 12})
	outExplicit := outboundFromExtra(t, "VLESS", explicit)
	if string(outExplicit.Transport.ScMinPostsIntervalMs) != "12" {
		t.Fatalf("expected explicit sc_min_posts_interval_ms=12, got %s", outExplicit.Transport.ScMinPostsIntervalMs)
	}
	assertCoreAcceptsConfig(t, tunnelConfigFromExtra(t, "VLESS", explicit))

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

func TestTransportScorePenaltyAndUDPShortlistSlot(t *testing.T) {
	mkXHTTP := func(name, ip, mode string) config.ProxyEntry {
		raw, _ := json.Marshal(map[string]interface{}{
			"network": "xhttp", "mode": mode, "security": "reality", "sni": "www.apple.com", "pbk": "abc",
		})
		return config.ProxyEntry{ID: name, Name: name, IP: ip, Port: 2053, Type: "VLESS", Extra: raw}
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

	if got := transportScorePenalty(mkXHTTP("auto", "203.0.113.1", "auto")); got != autoXHTTPPacketUpPenalty {
		t.Fatalf("auto xhttp penalty = %v, want %v", got, autoXHTTPPacketUpPenalty)
	}
	if got := transportScorePenalty(mkXHTTP("stream", "203.0.113.1", "stream-one")); got != 0 {
		t.Fatalf("stream-one xhttp penalty = %v, want 0", got)
	}
	if got := transportScorePenalty(mkGRPC("grpc", "203.0.113.1")); got != 0 {
		t.Fatalf("grpc penalty = %v, want 0", got)
	}

	entries := []config.ProxyEntry{
		mkGRPC("g1", "203.0.113.1"),
		mkGRPC("g2", "203.0.113.2"),
		mkGRPC("g3", "203.0.113.3"),
		mkGRPC("g4", "203.0.113.4"),
		mkGRPC("g5", "203.0.113.5"),
		mkGRPC("g6", "203.0.113.6"),
		mkHY2("hy2", "203.0.113.7"),
	}
	byKey := make(map[string]config.ProxyEntry, len(entries))
	alive := make([]AutoProbeResult, 0, len(entries))
	for i, e := range entries {
		k := AutoNodeKey(e)
		byKey[k] = e
		alive = append(alive, AutoProbeResult{Key: k, RTTms: int64(50 + i), OK: true})
	}
	shortlist := selectPhase2Shortlist(alive, byKey, "")
	if len(shortlist) != autoShortlistSize {
		t.Fatalf("shortlist len = %d, want %d", len(shortlist), autoShortlistSize)
	}
	if shortlist[autoShortlistSize-1].Type != "HYSTERIA2" {
		t.Fatalf("expected reserved UDP shortlist slot for HYSTERIA2, got %+v", shortlist[autoShortlistSize-1])
	}
}
