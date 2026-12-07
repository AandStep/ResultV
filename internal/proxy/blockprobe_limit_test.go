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
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func acceptTestProbe(g *probeGate, key string) bool {
	release, ok := g.acquire(key, 1, probeInteractive, nil)
	if ok {
		release()
	}
	return ok
}

func TestGateLeavesCapacityForInteractiveAndPageChecks(t *testing.T) {
	g := testGate()
	var background, interactive atomic.Int32
	var workers sync.WaitGroup
	var mu sync.Mutex
	var releases []func()
	load := func(priority probePriority, count *atomic.Int32) {
		for range 40 {
			workers.Add(1)
			go func() {
				defer workers.Done()
				if release, ok := g.acquire("host.example", 1, priority, nil); ok {
					count.Add(1)
					mu.Lock()
					releases = append(releases, release)
					mu.Unlock()
				}
			}()
		}
		workers.Wait()
	}
	load(probeBackground, &background)
	page, admitted := g.acquire("page.example", 1, probePageDiscovery, nil)
	if !admitted {
		t.Fatal("background work left no room for page discovery")
	}
	defer page()
	load(probeInteractive, &interactive)
	for _, release := range releases {
		release()
	}
	if got := background.Load(); got != probeReservedConcurrent {
		t.Errorf("background requests = %d", got)
	}
	if interactive.Load() != probeMaxConcurrent-probeReservedConcurrent-1 {
		t.Errorf("reserved interactive requests = %d", interactive.Load())
	}
}

func TestGateDiscardsLinkFailuresWhenScopeChanges(t *testing.T) {
	g := testGate()
	old, cancel := context.WithCancel(context.Background())
	next, closeNext := context.WithCancel(context.Background())
	defer cancel()
	defer closeNext()
	release, _ := g.acquire("old.example", 2, probeInteractive, old)
	release()
	for range probeBreakerFailures {
		g.recordInScope("old.example", false, old)
	}
	cancel()
	release, ok := g.acquire("new.example", 2, probeInteractive, next)
	if !ok {
		t.Fatal("old connectivity failures blocked new comparisons")
	}
	defer release()
	for range probeBreakerFailures {
		g.recordInScope("old.example", false, old)
	}
	if !g.open() {
		t.Fatal("late reports from the old link reopened the breaker")
	}
}

func TestGateCapsProbesPerMinute(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	g := newProbeGate(func() time.Time { return now })

	allowed := 0
	for i := 0; i < probeMaxPerMinute*3; i++ {
		if acceptTestProbe(g, "host"+string(rune('a'+i%26))+string(rune('a'+i/26))) {
			allowed++
		}
	}
	if allowed != probeMaxPerMinute {
		t.Fatalf("gate let through %d probes, cap is %d", allowed, probeMaxPerMinute)
	}

	now = now.Add(time.Minute + time.Second)
	if !acceptTestProbe(g, "fresh.example") {
		t.Fatal("the budget must refill after a minute")
	}
}

func TestGateBacksOffPerHost(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	g := newProbeGate(func() time.Time { return now })

	if !acceptTestProbe(g, "flaky.example") {
		t.Fatal("first probe must be allowed")
	}
	g.record("flaky.example", false)
	if acceptTestProbe(g, "flaky.example") {
		t.Fatal("a just-failed host must not be probed again at once")
	}

	now = now.Add(probeBackoffBase + time.Second)
	if !acceptTestProbe(g, "flaky.example") {
		t.Fatal("backoff must expire")
	}
	g.record("flaky.example", false)

	now = now.Add(probeBackoffBase + time.Second)
	if acceptTestProbe(g, "flaky.example") {
		t.Fatal("the second failure must double the backoff")
	}
}

func TestGateSuccessClearsBackoff(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	g := newProbeGate(func() time.Time { return now })

	acceptTestProbe(g, "good.example")
	g.record("good.example", false)
	now = now.Add(probeBackoffBase + time.Second)
	acceptTestProbe(g, "good.example")
	g.record("good.example", true)

	if !acceptTestProbe(g, "good.example") {
		t.Fatal("a success must clear the per-host penalty")
	}
}

func TestBreakerOpensAfterSustainedFailureAndCoolsDown(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	g := newProbeGate(func() time.Time { return now })

	for i := 0; i < probeBreakerFailures; i++ {
		g.record("h"+string(rune('a'+i)), false)
	}
	if g.open() {
		t.Fatal("the breaker must be tripped after a run of failures")
	}
	if acceptTestProbe(g, "anything.example") {
		t.Fatal("a tripped breaker must refuse every probe")
	}

	now = now.Add(probeBreakerCooldown + time.Second)
	if !g.open() {
		t.Fatal("the breaker must close again after the cooldown")
	}
}
