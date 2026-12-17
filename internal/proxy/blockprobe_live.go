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
	"time"

	"resultproxy-wails/internal/verdict"
)

const (
	// Give direct traffic half a second to answer cleanly before a working
	// VPN probe takes over on a slow or stalled site.
	probeDirectGrace = 500 * time.Millisecond
	// The browser needs a route before it commits to a TLS session. Three
	// seconds gives mobile VPN probes room to finish before falling back to
	// a direct-first TCP race, without adding latency when direct or VPN
	// answers sooner.
	probeRouteTimeout = 3 * time.Second
	// Keep waiting briefly for a busy gate slot so the next visit learns.
	probeAdmissionTimeout = 2 * time.Second
	// Keep measuring a slow path after choosing a route for the browser.
	probeRecheckTimeout = 12 * time.Second
)

type probeObserver struct {
	ready      func(verdict.Decision)
	fallback   func(verdict.Decision)
	denied     func()
	background bool
	scope      context.Context
}

// probeHost asks one host the same question twice — directly and through the
// node — and returns what the pair of answers proves.
//
// It exists because the race cannot see a geo-block: claude.ai answers a
// Russian address with a 302 to a region page in 407 ms over a perfectly
// healthy TCP connection, so the direct path wins the race while the site stays
// broken. Only reading the answer tells the two apart.
func probeHost(ctx context.Context, host string, gate *probeGate, observer *probeObserver) verdict.Decision {
	url := "https://" + host + "/"
	return compareHTTPSProbe(ctx, host, gate, func(ctx context.Context, viaNode bool) probeOutcome {
		return probeFetch(ctx, url, viaNode, nil)
	}, observer)
}

func compareHTTPSProbe(ctx context.Context, host string, gate *probeGate, fetch func(context.Context, bool) probeOutcome, observer *probeObserver) verdict.Decision {
	if host == "" || gate == nil || ctx.Err() != nil {
		return verdict.Unknown
	}
	var observation probeObserver
	if observer != nil {
		observation = *observer
	}
	priority := probeRoot
	if observation.background {
		priority = probeBackground
	}
	release, retry := gate.tryAcquire(host, 2, priority, observation.scope)
	if release == nil && retry != nil && observer != nil && !observation.background {
		admission, cancel := context.WithTimeout(ctx, probeAdmissionTimeout)
		defer cancel()
		for release == nil && retry != nil {
			select {
			case <-admission.Done():
				return verdict.Unknown
			case <-retry:
				release, retry = gate.tryAcquire(host, 2, priority, observation.scope)
			}
		}
	}
	if release == nil {
		if observation.denied != nil {
			observation.denied()
		}
		return verdict.Unknown
	}
	defer release()
	return compareAdmittedHTTPSProbe(ctx, host, gate, fetch, observer)
}

func compareAdmittedHTTPSProbe(ctx context.Context, key string, gate *probeGate, fetch func(context.Context, bool) probeOutcome, observer *probeObserver) verdict.Decision {
	if ctx.Err() != nil {
		return verdict.Unknown
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeRecheckTimeout)
	defer cancel()

	type half struct {
		out     probeOutcome
		viaNode bool
	}
	results := make(chan half, 2)
	go func() { results <- half{fetch(probeCtx, false), false} }()
	go func() { results <- half{fetch(probeCtx, true), true} }()

	var direct, viaNode probeOutcome
	var directDone, nodeDone bool
	var grace *time.Timer
	var graceC <-chan time.Time
	var graceExpired, readySent bool
	if observer != nil {
		grace = time.NewTimer(probeDirectGrace)
		defer grace.Stop()
		graceC = grace.C
	}
	sendReady := func(d verdict.Decision) {
		if readySent {
			return
		}
		readySent = true
		graceC = nil
		if grace != nil {
			grace.Stop()
		}
		if observer.ready != nil {
			observer.ready(d)
		}
	}
	for received := 0; received < 2; {
		select {
		case r := <-results:
			received++
			if r.viaNode {
				viaNode, nodeDone = r.out, true
			} else {
				direct, directDone = r.out, true
			}
			if observer == nil || ctx.Err() != nil {
				continue
			}
			candidate := verdict.Unknown
			switch {
			case direct.usable():
				candidate = verdict.Direct
			case viaNode.usable(), !nodeDone && direct.failsDirect():
				// With a definite direct failure, the user's connection can try
				// the active VPN once while its independent probe finishes.
				candidate = verdict.Proxy
			}
			if observer.fallback != nil {
				observer.fallback(candidate)
			}
			if !r.viaNode && direct.usable() {
				sendReady(verdict.Direct)
			} else if !r.viaNode && direct.failsDirect() && !nodeDone {
				// Direct already failed definitively: send the waiting browser
				// connection through the VPN right away while the node probe
				// finishes confirming the verdict for the store.
				sendReady(verdict.Proxy)
			} else if graceExpired && nodeDone && viaNode.usable() && !directDone {
				sendReady(verdict.Proxy)
			}
		case <-graceC:
			graceExpired = true
			graceC = nil
			if observer != nil && ctx.Err() == nil && nodeDone && viaNode.usable() && !directDone {
				sendReady(verdict.Proxy)
			}
		}
	}
	if ctx.Err() != nil {
		return verdict.Unknown
	}

	decision := classifyProbe(direct, viaNode)
	// A site can return an HTTP error on both paths while both links work.
	// Those observations are inconclusive for routing and valid for link health.
	var scope context.Context
	if observer != nil {
		scope = observer.scope
	}
	gate.recordInScope(key, direct.reachable() || viaNode.reachable(), scope)
	return decision
}
