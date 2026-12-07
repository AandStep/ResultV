// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package mobile

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	singjson "github.com/sagernet/sing/common/json"

	"resultproxy-wails/internal/proxy"
)

func TestBuildSingBoxConfigV2_EnableUpdateInbound(t *testing.T) {
	const vlessURI = "vless://11111111-1111-1111-1111-111111111111@203.0.113.10:443?encryption=none&security=tls&sni=example.com#test"

	raw, err := BuildSingBoxConfigV2(vlessURI, t.TempDir(), `{"enableUpdateInbound":true}`)
	if err != nil {
		t.Fatalf("BuildSingBoxConfigV2: %v", err)
	}
	var sb proxy.SingBoxConfig
	if err := json.Unmarshal([]byte(raw), &sb); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}

	var foundInbound bool
	for _, in := range sb.Inbounds {
		if in.Tag == updateInboundTag {
			foundInbound = true
			if in.Type != "mixed" || in.Listen != "127.0.0.1" || in.ListenPort != UpdateInboundPort {
				t.Fatalf("unexpected update-in inbound: %+v", in)
			}
		}
	}
	if !foundInbound {
		t.Fatal("missing update-in inbound when enableUpdateInbound=true")
	}

	var foundRule bool
	for _, r := range sb.Route.Rules {
		if len(r.Inbound) == 1 && r.Inbound[0] == updateInboundTag && r.Outbound == "proxy" {
			foundRule = true
		}
	}
	if !foundRule {
		t.Fatal("missing route rule for update-in -> proxy")
	}

	var opts option.Options
	if err := singjson.UnmarshalContext(include.Context(context.Background()), []byte(raw), &opts); err != nil {
		t.Fatalf("sing-box rejected config with update-in: %v", err)
	}

	// Disabled by default (e.g. play flavor) — must omit update-in cleanly.
	rawOff, err := BuildSingBoxConfigV2(vlessURI, t.TempDir(), `{}`)
	if err != nil {
		t.Fatalf("BuildSingBoxConfigV2 (off): %v", err)
	}
	var sbOff proxy.SingBoxConfig
	if err := json.Unmarshal([]byte(rawOff), &sbOff); err != nil {
		t.Fatalf("unmarshal config (off): %v", err)
	}
	for _, in := range sbOff.Inbounds {
		if in.Tag == updateInboundTag {
			t.Fatal("update-in must not be emitted when enableUpdateInbound is false")
		}
	}
}
