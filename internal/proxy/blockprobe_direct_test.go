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
	"errors"
	"net/netip"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"

	"resultproxy-wails/internal/verdict"
)

func TestSmartProbeUsesTheDirectOutboundResolver(t *testing.T) {
	ctx := context.Background()
	outbound, err := newSmartOutbound(ctx, nil, log.NewNOPFactory().NewLogger("test"), smartOutboundTag, smartOutboundOptions{})
	if err != nil {
		t.Fatal(err)
	}
	smart := outbound.(*smartOutbound)
	direct := &recordingMember{tag: "direct"}
	smart.direct = direct

	fetch := probeFetch
	probeFetch = func(ctx context.Context, url string, viaNode bool, dialDirect probeDialContext) probeOutcome {
		if viaNode {
			return ok200()
		}
		return fetch(ctx, url, false, dialDirect)
	}
	t.Cleanup(func() { probeFetch = fetch })

	if got := smart.probeDestination(ctx, "cdn.example", adapter.InboundContext{}, testGate(), nil); got != verdict.Proxy {
		t.Fatalf("failed direct outbound with a working VPN path: got %v, want proxy", got)
	}
	if len(direct.dialed) != 1 || direct.dialed[0].String() != "cdn.example:443" {
		t.Fatalf("the direct outbound did not get the original hostname: %v", direct.dialed)
	}
}

func TestSmartProbeUsesTheVPNOutbound(t *testing.T) {
	ctx := context.Background()
	out, err := newSmartOutbound(ctx, nil, log.NewNOPFactory().NewLogger("test"), smartOutboundTag, smartOutboundOptions{})
	if err != nil {
		t.Fatal(err)
	}
	smart := out.(*smartOutbound)
	direct := &recordingMember{tag: "direct"}
	vpn := &recordingMember{tag: socks5ExitSelector}
	smart.direct = direct
	smart.proxy = vpn
	original := probeFetch
	exitUnavailable := false
	probeFetch = func(ctx context.Context, address string, viaNode bool, dial probeDialContext) probeOutcome {
		if dial == nil {
			t.Error("comparison used the first-hop listener instead of the selected VPN route")
			return ok200()
		}
		conn, err := dial(ctx, "tcp", "cdn.example:443")
		if err != nil {
			return probeOutcome{Err: err}
		}
		_ = conn.Close()
		if !viaNode {
			return probeOutcome{Status: 451}
		}
		if exitUnavailable {
			return probeOutcome{Err: errors.New("test SOCKS5 exit is unavailable")}
		}
		return ok200()
	}
	t.Cleanup(func() { probeFetch = original })

	if got := smart.probeDestination(ctx, "cdn.example", adapter.InboundContext{Destination: M.ParseSocksaddr("192.0.2.17:443")}, testGate(), nil); got != verdict.Proxy {
		t.Fatalf("direct error with healthy VPN: got %v, want proxy", got)
	}
	if len(vpn.dialed) != 1 || vpn.dialed[0].String() != "192.0.2.17:443" {
		t.Fatalf("the selected VPN route got destinations %v", vpn.dialed)
	}
	if len(direct.dialed) != 1 || direct.dialed[0].String() != "192.0.2.17:443" {
		t.Fatalf("the direct route got destinations %v", direct.dialed)
	}
	meta := adapter.InboundContext{
		Destination:          M.ParseSocksaddr("cdn.example:80"),
		DestinationAddresses: []netip.Addr{netip.MustParseAddr("192.0.2.18")},
	}
	if got := smart.probeDestination(ctx, "cdn.example", meta, testGate(), nil); got != verdict.Proxy {
		t.Fatalf("the pinned DNS answers did not compare successfully: %v", got)
	}
	if len(vpn.dialed) != 2 || vpn.dialed[1].String() != "192.0.2.18:443" ||
		len(direct.dialed) != 2 || direct.dialed[1].String() != "192.0.2.18:443" {
		t.Fatalf("HTTPS comparison diverged from the DNS answers: direct %v, VPN %v", direct.dialed, vpn.dialed)
	}
	exitUnavailable = true
	if got := smart.probeDestination(ctx, "cdn.example", meta, testGate(), nil); got != verdict.Unknown {
		t.Fatalf("an unavailable active exit confirmed %v", got)
	}
}
