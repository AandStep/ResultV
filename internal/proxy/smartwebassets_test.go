package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	C "github.com/sagernet/sing-box/constant"
	"resultproxy-wails/internal/verdict"
)

func TestWebAssetCheckOverridesAnOldDirectVerdictOnlyWhenNeeded(t *testing.T) {
	for _, tc := range []struct {
		host   string
		broken string
		want   smartChoice
	}{
		{"bundles.vendor-one.com", ".js", chooseProxy},
		{"static.vendor-two.net", ".css", chooseProxy},
		{"cdn.vendor-three.org", "", chooseDirect},
	} {
		for _, classic := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/classic=%t", tc.host, classic), func(t *testing.T) {
				page := fmt.Sprintf(`<script src="https://%s/app.js"></script><link rel="stylesheet" href="//%s/app.css">`, tc.host, tc.host)
				paths := webAssetsInPage([]byte(page), "page.example.com")[tc.host]
				if paths.script == "" || paths.style == "" {
					t.Fatalf("the page did not identify its CDN: %+v", paths)
				}
				withStubbedProbeFetch(t, func(_ context.Context, address string, viaNode bool) probeOutcome {
					if !strings.HasSuffix(address, ".js") && !strings.HasSuffix(address, ".css") {
						t.Errorf("probe used the CDN root instead of the resource: %s", address)
						return probeOutcome{Status: 403}
					}
					if !viaNode && tc.broken != "" && strings.HasSuffix(address, tc.broken) {
						return probeOutcome{Status: 200, Bytes: 4096, Err: io.ErrUnexpectedEOF}
					}
					kind := "text/javascript"
					if strings.HasSuffix(address, ".css") {
						kind = "text/css"
					}
					return probeOutcome{Status: 200, Bytes: 65536, ContentType: kind}
				})
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				assets := newSmartWebAssets(ctx)
				hint := &webAsset{paths: paths, expires: time.Now().Add(time.Minute), ready: make(chan struct{}), done: make(chan struct{})}
				assets.hints[tc.host] = hint
				direct, vpn := &recordingMember{tag: "direct"}, &recordingMember{tag: "proxy"}
				s := &smartOutbound{direct: direct, proxy: vpn, probes: testGate(), webAssets: assets, webAssetsOnly: classic}
				if !classic {
					s.store = choiceStore(t)
					// Use the same clock for refresh and cache expiry.
					s.now = testGate().now
					s.store.Learn(tc.host, verdict.Direct)
				}
				client, conn := net.Pipe()
				defer client.Close()
				defer conn.Close()
				meta := udpMetadata(tc.host, 443)
				meta.Protocol = C.ProtocolTLS
				s.NewConnection(ctx, conn, meta, func(err error) {
					if err != nil {
						t.Errorf("dispatch: %v", err)
					}
				})
				select {
				case <-hint.done:
				case <-ctx.Done():
					t.Fatal("no asset comparison finished")
				}
				if tc.want == chooseProxy && (len(vpn.handed) != 1 || len(direct.handed) != 0) {
					t.Fatal("the stalled resource did not move to the VPN")
				}
				if tc.want == chooseDirect && (len(direct.handed) != 1 || len(vpn.handed) != 0) {
					t.Fatal("the healthy CDN was moved to the VPN")
				}
				if s.store != nil {
					if rec, _ := s.store.Lookup(tc.host); rec.Decision != verdict.Direct {
						t.Fatal("a temporary asset comparison replaced the stored host verdict")
					}
				}
			})
		}
	}
}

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

func TestKnownWebRouteDoesNotWaitForUnrelatedPageDiscovery(t *testing.T) {
	ctx := context.Background()
	assets := newSmartWebAssets(ctx)
	assets.pending = 1
	direct := &recordingMember{tag: "direct"}
	s := &smartOutbound{direct: direct, store: choiceStore(t), webAssets: assets, now: testGate().now}
	s.store.Learn("healthy.example.com", verdict.Direct)
	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	meta := udpMetadata("healthy.example.com", 443)
	meta.Protocol = C.ProtocolTLS
	start := time.Now()
	s.NewConnection(ctx, conn, meta, func(error) {})
	if elapsed := time.Since(start); elapsed >= 100*time.Millisecond || len(direct.handed) != 1 {
		t.Fatalf("known Direct took %v during unrelated discovery", elapsed)
	}
}

func TestWebAssetAndHomePageShareTheRouteDeadline(t *testing.T) {
	const host = "cdn.example.org"
	session, stop := context.WithCancel(context.Background())
	defer stop()
	assets := newSmartWebAssets(session)
	assets.pending = 1
	asset := &webAsset{paths: webAssetPaths{script: "https://cdn.example.org/app.js"}, expires: time.Now().Add(time.Minute), ready: make(chan struct{}), done: make(chan struct{})}
	r := newLearnRig(t, verdict.Unknown)
	s := r.s
	s.ctx, s.webAssets = session, assets
	s.direct, s.proxy = &recordingMember{tag: "direct"}, &recordingMember{tag: "proxy"}
	s.probe = func(ctx context.Context, _ string, _ *probeGate, _ func(verdict.Decision)) verdict.Decision {
		<-ctx.Done()
		return verdict.Unknown
	}
	withStubbedProbeFetch(t, func(ctx context.Context, _ string, _ bool) probeOutcome {
		<-ctx.Done()
		return probeOutcome{Err: ctx.Err()}
	})
	discovered := make(chan struct{})
	timer := time.AfterFunc(300*time.Millisecond, func() {
		assets.mu.Lock()
		assets.pending = 0
		assets.hints[host] = asset
		close(assets.changed)
		assets.mu.Unlock()
		close(discovered)
	})
	defer timer.Stop()
	started := time.Now()
	got := s.decideWebTLS(context.Background(), udpMetadata(host, 443), false)
	elapsed := time.Since(started)
	stop()
	<-discovered
	waitNotInflight(t, s, host)
	asset.mu.Lock()
	tried := asset.started
	asset.mu.Unlock()
	if tried {
		<-asset.done
	}
	if !tried || got != chooseRace || elapsed < probeRouteTimeout || elapsed > probeRouteTimeout+150*time.Millisecond {
		t.Fatalf("asset tried=%t, selected=%v after %v", tried, got, elapsed)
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

func TestAssetSampleCannotOverrideConfirmedVPN(t *testing.T) {
	const host = "cdn.example.org"
	ctx := context.Background()
	assets := newSmartWebAssets(ctx)
	asset := &webAsset{expires: time.Now().Add(time.Minute), done: make(chan struct{}), final: verdict.Direct}
	close(asset.done)
	assets.hints[host] = asset
	direct, vpn := &recordingMember{tag: "direct"}, &recordingMember{tag: "proxy"}
	s := &smartOutbound{direct: direct, proxy: vpn, store: choiceStore(t), webAssets: assets, now: testGate().now}
	s.store.Learn(host, verdict.Proxy)
	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	meta := udpMetadata(host, 443)
	meta.Protocol = C.ProtocolTLS
	s.NewConnection(ctx, conn, meta, func(error) {})
	if len(vpn.handed) != 1 || len(direct.handed) != 0 {
		t.Fatal("an asset sample displaced a confirmed VPN route")
	}
}

func TestClassicSmartDoesNotWaitForUnrelatedPageDiscovery(t *testing.T) {
	ctx := context.Background()
	assets := newSmartWebAssets(ctx)
	assets.pending = 1
	direct := &recordingMember{tag: "direct"}
	s := &smartOutbound{direct: direct, webAssets: assets, webAssetsOnly: true, now: testGate().now}
	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	meta := udpMetadata("unrelated.example.com", 443)
	meta.Protocol = C.ProtocolTLS
	start := time.Now()
	s.NewConnection(ctx, conn, meta, func(error) {})
	if elapsed := time.Since(start); elapsed >= 100*time.Millisecond || len(direct.handed) != 1 {
		t.Fatalf("classic Smart waited %v during unrelated page discovery (handed=%d)", elapsed, len(direct.handed))
	}
}

func TestFastProbeDoesNotWaitForUnrelatedPageDiscovery(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	assets := newSmartWebAssets(ctx)
	assets.pending = 1
	r := newLearnRig(t, verdict.Direct)
	s := r.s
	s.ctx, s.webAssets = ctx, assets
	s.direct, s.proxy = &recordingMember{tag: "direct"}, &recordingMember{tag: "proxy"}
	s.probe = func(_ context.Context, _ string, _ *probeGate, publish func(verdict.Decision)) verdict.Decision {
		publish(verdict.Direct)
		return verdict.Direct
	}
	start := time.Now()
	got := s.decideWebTLS(ctx, udpMetadata("fast-direct.example.com", 443), false)
	elapsed := time.Since(start)
	waitNotInflight(t, s, "fast-direct.example.com")
	if got != chooseDirect || elapsed >= 150*time.Millisecond {
		t.Fatalf("fast probe returned %v after %v during unrelated page discovery", got, elapsed)
	}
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
