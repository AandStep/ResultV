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
	"testing"

	"github.com/sagernet/sing-box/log"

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

	if got := smart.probe(ctx, "cdn.example", testGate(), nil); got != verdict.Proxy {
		t.Fatalf("failed direct outbound with a working VPN path: got %v, want proxy", got)
	}
	if len(direct.dialed) != 1 || direct.dialed[0].String() != "cdn.example:443" {
		t.Fatalf("the direct outbound did not get the original hostname: %v", direct.dialed)
	}
}
