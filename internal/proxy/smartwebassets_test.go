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
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"resultproxy-wails/internal/verdict"
)

func TestWebAssetHintsIgnorePrivateAndCredentialBearingURLs(t *testing.T) {
	page := `<script src="/local.js"></script>
	<script src="https://same.example.com/elsewhere.js"></script>
	<script src="https://192.168.4.3/inside.js"></script>
	<script src="https://router.internal/inside.js"></script>
	<script src="https://user:password@cdn.example.org/creds.js"></script>
	<script src="//cdn.example.org/signed.js?token=secret"></script>
	<script src="https://cdn.example.org:9000/private.js"></script>
	<script src="https://cdn.example.org/assets/main.js"></script>
	<link rel="stylesheet" href="//cdn.example.org/style.css">
	<link rel="preconnect" href="https://ignored.example.net/other.css">`
	got := webAssetsInPage([]byte(page), "same.example.com")
	want := webAssetPaths{script: "https://cdn.example.org/assets/main.js", style: "https://cdn.example.org/style.css"}
	if len(got) != 1 || got["cdn.example.org"] != want {
		t.Fatalf("unexpected asset hints: %+v", got)
	}
}

func TestWebAssetComparisonChecksASecondScript(t *testing.T) {
	const host = "cdn.example.org"
	page := `<script src="https://cdn.example.org/first.js"></script>
	<script src="https://cdn.example.org/second.js"></script>`
	paths := webAssetsInPage([]byte(page), "origin.example.org")[host]
	withStubbedProbeFetch(t, func(_ context.Context, address string, vpn bool) probeOutcome {
		if !vpn && strings.HasSuffix(address, "/second.js") {
			return probeOutcome{Status: 200, Err: io.ErrUnexpectedEOF}
		}
		return probeOutcome{Status: 200, Bytes: 4096, ContentType: "application/javascript"}
	})
	ctx := context.Background()
	a := &webAsset{paths: paths, ready: make(chan struct{}), done: make(chan struct{})}
	if got := a.selectRoute(ctx, ctx, host, testGate(), nil, nil); got != chooseProxy {
		t.Fatalf("the second script did not affect the route: %v", got)
	}
	<-a.done
}

func TestWebAssetHTTPFailuresLeaveTheProbeGateOpen(t *testing.T) {
	const host = "cdn.example.org"
	withStubbedProbeFetch(t, func(_ context.Context, _ string, _ bool) probeOutcome {
		return probeOutcome{Status: 404}
	})
	ctx := context.Background()
	gate := testGate()
	for i := range probeBreakerFailures {
		a := &webAsset{paths: webAssetPaths{script: "https://cdn.example.org/app.js"}, ready: make(chan struct{}), done: make(chan struct{})}
		if got := a.selectRoute(ctx, ctx, fmt.Sprintf("cdn%d.example.org", i), gate, nil, nil); got != chooseRace {
			t.Fatalf("matching 404s selected %v", got)
		}
		<-a.done
	}
	if !gate.open() {
		t.Fatal("HTTP 404s opened the transport breaker")
	}
}

func TestAssetRetriesAfterTemporaryBudgetDenial(t *testing.T) {
	ctx := context.Background()
	gate := testGate()
	release, _ := gate.acquire("busy.example.org", probeMaxConcurrent, probePageDiscovery, nil)
	asset := &webAsset{paths: webAssetPaths{script: "https://cdn.example.org/app.js"}, ready: make(chan struct{}), done: make(chan struct{})}
	if got := asset.selectRoute(ctx, ctx, "cdn.example.org", gate, nil, nil); got != chooseRace {
		t.Fatalf("busy gate unexpectedly selected %v", got)
	}
	release()
	withStubbedProbeFetch(t, func(_ context.Context, _ string, viaVPN bool) probeOutcome {
		if !viaVPN {
			return probeOutcome{Status: 200, Err: io.ErrUnexpectedEOF}
		}
		return probeOutcome{Status: 200, Bytes: 4096, ContentType: "application/javascript"}
	})
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if got := asset.selectRoute(wait, ctx, "cdn.example.org", gate, nil, nil); got != chooseProxy {
		t.Fatalf("a temporarily denied asset did not retry: %v", got)
	}
	<-asset.done
}

func TestWebAssetComparisonUsesProxyWhenOneAssetIs404AndAnotherStalls(t *testing.T) {
	const host = "cdn.example.org"
	page := `<script src="https://cdn.example.org/missing.js"></script>
	<script src="https://cdn.example.org/bundle.js"></script>`
	paths := webAssetsInPage([]byte(page), "origin.example.org")[host]
	withStubbedProbeFetch(t, func(_ context.Context, address string, vpn bool) probeOutcome {
		if strings.HasSuffix(address, "/missing.js") {
			return probeOutcome{Status: 404}
		}
		if !vpn {
			return probeOutcome{Status: 200, Err: io.ErrUnexpectedEOF}
		}
		return probeOutcome{Status: 200, Bytes: 4096, ContentType: "application/javascript"}
	})
	ctx := context.Background()
	a := &webAsset{paths: paths, ready: make(chan struct{}), done: make(chan struct{})}
	if got := a.selectRoute(ctx, ctx, host, testGate(), nil, nil); got != chooseProxy {
		t.Fatalf("a 404 asset hid a stalled bundle: got %v, want proxy", got)
	}
	<-a.done
}

func TestWebAssetForTargetDoesNotDropChecksAfterManyIPs(t *testing.T) {
	base := &webAsset{paths: webAssetPaths{script: "https://cdn.example.org/app.js"}, ready: make(chan struct{}), done: make(chan struct{})}
	for i := range 12 {
		target := fmt.Sprintf("192.0.2.%d", i+1)
		if got := base.forTarget(target); got == nil {
			t.Fatalf("forTarget(%q) returned nil", target)
		}
	}
}

func TestFetchHTTPSProbeCollectsAssetsBeyond64KiB(t *testing.T) {
	padding := strings.Repeat(" ", 80*1024)
	body := "<html><body><!--" + padding + "--><script src=\"https://late-cdn.example.org/app.js\"></script></body></html>"
	_, assets, err := readProbeBody(strings.NewReader(body), "text/html; charset=utf-8", "origin.example.org", true)
	if err != nil {
		t.Fatalf("readProbeBody failed: %v", err)
	}
	if got := assets["late-cdn.example.org"].script; got != "https://late-cdn.example.org/app.js" {
		t.Fatalf("late script missing from >64KiB HTML: %+v", assets)
	}
}

func TestSmartWebAssetsScopeResetClearsHints(t *testing.T) {
	ctx := context.Background()
	store := verdict.New(nil, nil)
	assets := newSmartWebAssets(ctx, store)
	assets.mu.Lock()
	assets.scope = store.ProbeScope()
	assets.hints["cdn.example.org"] = &webAsset{
		paths:   webAssetPaths{script: "https://cdn.example.org/app.js"},
		expires: time.Now().Add(time.Minute),
		scope:   assets.scope,
		ready:   make(chan struct{}),
		done:    make(chan struct{}),
	}
	assets.mu.Unlock()

	if assets.lookup("cdn.example.org") == nil {
		t.Fatal("expected cached asset hint before scope change")
	}
	store.SetEgress("new-egress")
	if assets.lookup("cdn.example.org") != nil {
		t.Fatal("asset hint survived egress scope change")
	}
}
