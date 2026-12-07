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
	"sync/atomic"
	"testing"
	"time"

	"resultproxy-wails/internal/verdict"
)

func withStubbedProbeFetch(t *testing.T, fn func(ctx context.Context, url string, viaNode bool) probeOutcome) {
	t.Helper()
	prev := probeFetch
	probeFetch = func(ctx context.Context, url string, viaNode bool, _ probeDialContext) probeOutcome {
		return fn(ctx, url, viaNode)
	}
	t.Cleanup(func() { probeFetch = prev })
}

func testGate() *probeGate {
	return newProbeGate(func() time.Time { return time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC) })
}

// The case the race gets wrong: a healthy TCP connection that answers with a
// region wall. Only a probe that reads the answer can tell them apart.
func TestProbeHostCatchesAGeoBlockTheRaceWouldMiss(t *testing.T) {
	withStubbedProbeFetch(t, func(_ context.Context, _ string, viaNode bool) probeOutcome {
		if viaNode {
			return probeOutcome{Status: 200, Bytes: 4096, Elapsed: 300 * time.Millisecond}
		}
		return probeOutcome{Status: 302, Location: "https://claude.com/app-unavailable-in-region", Elapsed: 407 * time.Millisecond}
	})
	if got := probeHost(context.Background(), "claude.ai", testGate(), nil, nil, nil); got != verdict.Proxy {
		t.Fatalf("got %v, want proxy", got)
	}
}

func TestProbeHostLeavesAHealthySiteAlone(t *testing.T) {
	withStubbedProbeFetch(t, func(_ context.Context, _ string, _ bool) probeOutcome {
		return probeOutcome{Status: 200, Bytes: 4096, Elapsed: 200 * time.Millisecond}
	})
	if got := probeHost(context.Background(), "example.com", testGate(), nil, nil, nil); got != verdict.Direct {
		t.Fatalf("got %v, want direct", got)
	}
}

func TestInconclusiveHTTPRootsDoNotDisableComparisons(t *testing.T) {
	withStubbedProbeFetch(t, func(_ context.Context, address string, viaNode bool) probeOutcome {
		if address != "https://blocked.example/" {
			return probeOutcome{Status: 403}
		}
		if viaNode {
			return ok200()
		}
		return probeOutcome{Status: 451}
	})
	gate := testGate()
	for range probeBreakerFailures {
		if got := probeHost(context.Background(), "asset-root.example", gate, nil, nil, nil); got != verdict.Unknown {
			t.Fatalf("matching error responses taught %v", got)
		}
	}
	if got := probeHost(context.Background(), "blocked.example", gate, nil, nil, nil); got != verdict.Proxy {
		t.Fatalf("matching error responses disabled a valid comparison: %v", got)
	}
}

// The muzzle is not optional: a probe storm is how this project already got a
// source banned upstream once.
func TestProbeHostObeysTheGate(t *testing.T) {
	var calls atomic.Int32
	withStubbedProbeFetch(t, func(_ context.Context, _ string, _ bool) probeOutcome {
		calls.Add(1)
		return probeOutcome{Err: errors.New("i/o timeout")}
	})
	gate := testGate()
	for i := 0; i < probeMaxPerMinute*2; i++ {
		probeHost(context.Background(), "flaky.example", gate, nil, nil, nil)
	}
	// Two fetches per admitted probe, and the per-host backoff admits far fewer
	// than the loop asks for.
	if calls.Load() > probeMaxPerMinute {
		t.Fatalf("the gate let %d fetches through", calls.Load())
	}
	if got := probeHost(context.Background(), "flaky.example", gate, nil, nil, nil); got != verdict.Unknown {
		t.Fatalf("a refused probe must teach nothing, got %v", got)
	}
}

// A failed probe is evidence about the probe, not about the site. Recording it
// would be the same mistake as recording a race run on a dead link.
func TestProbeHostTeachesNothingWhenTheNodeIsDown(t *testing.T) {
	withStubbedProbeFetch(t, func(_ context.Context, _ string, viaNode bool) probeOutcome {
		if viaNode {
			return probeOutcome{Err: errors.New("connection reset by peer")}
		}
		return probeOutcome{Status: 200, Bytes: 4096}
	})
	if got := probeHost(context.Background(), "example.com", testGate(), nil, nil, nil); got != verdict.Unknown {
		t.Fatalf("got %v, want unknown", got)
	}
}

func TestFirstHTTPSProbeRetriesWhenConcurrentSlotsAreBusy(t *testing.T) {
	ctx := context.Background()
	gate := testGate()
	release, admitted := gate.acquire("other.example", probeMaxConcurrent-probeAssetSlots, probeRoot, nil)
	if !admitted {
		t.Fatal("could not fill the concurrent homepage slots")
	}
	withStubbedProbeFetch(t, func(_ context.Context, _ string, viaNode bool) probeOutcome {
		if viaNode {
			return ok200()
		}
		return probeOutcome{Status: 451}
	})
	timer := time.AfterFunc(50*time.Millisecond, release)
	defer timer.Stop()
	got := probeHost(ctx, "blocked.example", gate, nil, nil, &probeObserver{
		ready:    func(verdict.Decision) {},
		fallback: func(verdict.Decision) {},
	})
	if got != verdict.Proxy {
		t.Fatalf("the first HTTPS decision skipped its comparison: %v", got)
	}
}

func TestProbeOffersAWorkingRouteBeforeTheFullComparison(t *testing.T) {
	for _, tt := range []struct {
		name     string
		slowNode bool
		blocked  bool
		want     verdict.Decision
	}{
		{"slow direct", false, false, verdict.Proxy},
		{"slow VPN", true, false, verdict.Direct},
		{"blocked direct and slow VPN", true, true, verdict.Proxy},
	} {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})
			withStubbedProbeFetch(t, func(ctx context.Context, _ string, viaNode bool) probeOutcome {
				if viaNode == tt.slowNode {
					select {
					case <-release:
					case <-ctx.Done():
						return probeOutcome{Err: ctx.Err()}
					}
				}
				if tt.blocked && !viaNode {
					return probeOutcome{Status: 451}
				}
				return ok200()
			})

			ctx, cancel := context.WithCancel(context.Background())
			probe := &smartProbe{ready: make(chan struct{}), scope: ctx}
			done := make(chan struct{})
			var learned verdict.Decision
			go func() {
				defer close(done)
				learned = probeHost(ctx, "slow.example", testGate(), nil, nil, &probeObserver{
					ready:    func(route verdict.Decision) { probe.route = route; close(probe.ready) },
					fallback: func(route verdict.Decision) { probe.fallback.Store(uint32(route)) },
				})
			}()
			defer func() {
				cancel()
				<-done
			}()

			wait, stop := context.WithTimeout(ctx, probeRouteTimeout)
			defer stop()
			if route := probe.await(wait); route != choiceFor(tt.want) {
				t.Errorf("fast route = %v, want %v", route, tt.want)
			}
			select {
			case <-done:
				t.Fatal("a quick route was returned as a final verdict")
			default:
			}
			close(release)
			<-done
			wantLearned := verdict.Direct
			if tt.blocked {
				wantLearned = verdict.Proxy
			}
			if learned != wantLearned {
				t.Errorf("final verdict = %v, want %v", learned, wantLearned)
			}
		})
	}
}

func TestProbeSelectsVPNImmediatelyAfterDirectGraceWhenVPNTakes590ms(t *testing.T) {
	releaseDirect := make(chan struct{})
	withStubbedProbeFetch(t, func(ctx context.Context, _ string, viaNode bool) probeOutcome {
		if !viaNode {
			select {
			case <-releaseDirect:
				return probeOutcome{Err: context.DeadlineExceeded}
			case <-ctx.Done():
				return probeOutcome{Err: ctx.Err()}
			}
		}
		time.Sleep(590 * time.Millisecond)
		return ok200()
	})
	ctx, cancel := context.WithCancel(context.Background())
	probe := &smartProbe{ready: make(chan struct{}), scope: ctx}
	done := make(chan struct{})
	go func() {
		defer close(done)
		probeHost(ctx, "fish.example", testGate(), nil, nil, &probeObserver{
			ready:    func(route verdict.Decision) { probe.route = route; close(probe.ready) },
			fallback: func(route verdict.Decision) { probe.fallback.Store(uint32(route)) },
		})
	}()
	defer func() {
		cancel()
		<-done
	}()
	wait, stop := context.WithTimeout(ctx, probeRouteTimeout)
	defer stop()
	start := time.Now()
	route := probe.await(wait)
	elapsed := time.Since(start)
	close(releaseDirect)
	<-done
	if route != chooseProxy {
		t.Fatalf("first route = %v, want proxy", route)
	}
	if elapsed >= 900*time.Millisecond {
		t.Fatalf("probe waited %v instead of taking proxy right when VPN finished at 590ms", elapsed)
	}
}
