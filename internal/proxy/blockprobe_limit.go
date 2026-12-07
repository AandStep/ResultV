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
	"time"
)

// The prober asks the network questions on the user's behalf, which makes it a
// candidate for exactly the failure this project has already diagnosed once: a
// storm of retries that got the source banned upstream and presented itself as
// the application breaking on its own. These three limits exist so it cannot
// become that storm.
const (
	// Count actual HTTPS requests, including both paths and every asset.
	probeMaxPerMinute       = 120
	probeMaxConcurrent      = 12
	probeReservedConcurrent = 2
	probeReservedPerMinute  = 20
	probeAssetSlots         = 4
	// probeBackoffBase is the first penalty after a host fails; it doubles.
	probeBackoffBase = 30 * time.Second
	// probeBreakerFailures is how many failures in a row trip the breaker.
	probeBreakerFailures = 8
	// probeBreakerCooldown is how long everything stays quiet afterwards.
	probeBreakerCooldown = 5 * time.Minute
)

type probePriority uint8

const (
	probeInteractive probePriority = iota
	probeRoot
	probeBackground
	probePageDiscovery
)

type hostPenalty struct {
	until   time.Time
	backoff time.Duration
}

// probeGate decides whether one more probe may be sent right now.
type probeGate struct {
	mu  sync.Mutex
	now func() time.Time

	requests []time.Time
	active   int
	scope    context.Context
	changed  chan struct{}

	penalties map[string]hostPenalty

	consecutiveFailures int
	breakerUntil        time.Time
}

func newProbeGate(now func() time.Time) *probeGate {
	if now == nil {
		now = time.Now
	}
	return &probeGate{now: now, penalties: make(map[string]hostPenalty), changed: make(chan struct{})}
}

// open reports whether the breaker is closed, i.e. probing is permitted at all.
func (g *probeGate) open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.now().Before(g.breakerUntil)
}

func (g *probeGate) acquire(key string, requests int, priority probePriority, scope context.Context) (release func(), ok bool) {
	release, _ = g.tryAcquire(key, requests, priority, scope)
	return release, release != nil
}

func (g *probeGate) tryAcquire(key string, requests int, priority probePriority, scope context.Context) (release func(), retry <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if scope != nil {
		if scope.Err() != nil {
			return nil, nil
		}
		if scope != g.scope {
			g.scope = scope
			clear(g.penalties)
			g.consecutiveFailures = 0
			g.breakerUntil = time.Time{}
		}
	}

	if requests <= 0 || now.Before(g.breakerUntil) {
		return nil, nil
	}
	first := 0
	for first < len(g.requests) && now.Sub(g.requests[first]) >= time.Minute {
		first++
	}
	g.requests = append(g.requests[:0], g.requests[first:]...)
	maxMinute, maxActive := probeMaxPerMinute, probeMaxConcurrent
	if priority == probeRoot || priority == probeBackground {
		// A statically routed document can supply the paths needed to
		// classify its first batch of scripts and styles.
		maxActive -= probeAssetSlots
		maxMinute -= probeReservedPerMinute
	}
	if priority == probeBackground {
		maxMinute = probeMaxPerMinute / 3
		maxActive = probeReservedConcurrent
	}
	if len(g.requests)+requests > maxMinute || requests > maxActive {
		return nil, nil
	}
	if p, ok := g.penalties[key]; ok && now.Before(p.until) {
		return nil, nil
	}
	if g.active+requests > maxActive {
		return nil, g.changed
	}
	for range requests {
		g.requests = append(g.requests, now)
	}
	g.active += requests
	return func() {
		g.mu.Lock()
		g.active -= requests
		close(g.changed)
		g.changed = make(chan struct{})
		g.mu.Unlock()
	}, nil
}

func (g *probeGate) record(key string, ok bool) {
	g.recordInScope(key, ok, nil)
}

func (g *probeGate) recordInScope(key string, ok bool, scope context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if scope != nil && (scope != g.scope || scope.Err() != nil) {
		return
	}
	now := g.now()

	if ok {
		delete(g.penalties, key)
		g.consecutiveFailures = 0
		return
	}

	p := g.penalties[key]
	if p.backoff == 0 {
		p.backoff = probeBackoffBase
	} else {
		p.backoff *= 2
	}
	p.until = now.Add(p.backoff)
	g.penalties[key] = p

	g.consecutiveFailures++
	if g.consecutiveFailures >= probeBreakerFailures {
		g.breakerUntil = now.Add(probeBreakerCooldown)
		g.consecutiveFailures = 0
	}
}
