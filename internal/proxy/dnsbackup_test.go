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
	"net"
	"strconv"
	"sync/atomic"
	"testing"

	mDNS "github.com/miekg/dns"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/option"
	singjson "github.com/sagernet/sing/common/json"

	"resultproxy-wails/internal/logger"
)

func TestConfiguredDNSAnswers_NXDOMAINProducesNoErrorLog(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	addr := pc.LocalAddr().(*net.UDPAddr)

	var rcode atomic.Int32
	rcode.Store(mDNS.RcodeNameError)

	srv := &mDNS.Server{
		PacketConn: pc,
		Handler: mDNS.HandlerFunc(func(w mDNS.ResponseWriter, r *mDNS.Msg) {
			resp := new(mDNS.Msg)
			resp.SetRcode(r, int(rcode.Load()))
			_ = w.WriteMsg(resp)
		}),
	}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })

	uiLog := logger.New()
	cfg := SingBoxConfig{
		Log: &SBLog{Level: "error"},
		DNS: &SBDNS{
			Servers: []SBDNSServer{
				{
					Type:       "udp",
					Tag:        "cfg-udp",
					Server:     "127.0.0.1",
					ServerPort: addr.Port,
					Detour:     "direct",
				},
				{
					Type:     "fallback",
					Tag:      "cfg",
					Servers:  []string{"cfg-udp"},
					Strategy: "sequential",
					Timeout:  "1s",
				},
			},
			Final: "cfg",
		},
		Outbounds: []SBOutbound{
			{Type: "direct", Tag: "direct"},
		},
		Route: &SBRoute{Final: "direct"},
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	boxCtx := extendedBoxContext(context.Background())
	var opts option.Options
	if err := singjson.UnmarshalContext(boxCtx, raw, &opts); err != nil {
		t.Fatalf("unmarshal options: %v", err)
	}

	inst, err := box.New(box.Options{
		Context:           boxCtx,
		Options:           opts,
		PlatformLogWriter: newSingBoxLogWriter(uiLog, ProxyConfig{}, nil),
	})
	if err != nil {
		t.Fatalf("box.New: %v", err)
	}
	if err := inst.Start(); err != nil {
		t.Fatalf("inst.Start: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	if !configuredDNSAnswers(boxCtx, "cfg") {
		t.Fatalf("expected NXDOMAIN to count as alive resolver (port %s)", strconv.Itoa(addr.Port))
	}
	if entries := uiLog.GetAll(); len(entries) != 0 {
		t.Fatalf("expected no sing-box error/warn logs on NXDOMAIN check, got: %+v", entries)
	}

	rcode.Store(mDNS.RcodeServerFailure)
	if configuredDNSAnswers(boxCtx, "cfg") {
		t.Fatal("expected SERVFAIL to be treated as failing configured resolver")
	}
	if entries := uiLog.GetAll(); len(entries) != 0 {
		t.Fatalf("expected no sing-box error/warn logs on SERVFAIL check, got: %+v", entries)
	}
}
