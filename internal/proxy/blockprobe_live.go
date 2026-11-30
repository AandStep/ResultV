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
	// The browser needs a route before it commits to a TLS session.
	probeRouteTimeout = 500 * time.Millisecond
	// Keep measuring a slow path after choosing a route for the browser.
	probeRecheckTimeout = 12 * time.Second
)

// probeHost asks one host the same question twice — directly and through the
// node — and returns what the pair of answers proves.
//
// It exists because the race cannot see a geo-block: claude.ai answers a
// Russian address with a 302 to a region page in 407 ms over a perfectly
// healthy TCP connection, so the direct path wins the race while the site stays
// broken. Only reading the answer tells the two apart.
func probeHost(ctx context.Context, host string, gate *probeGate, dialDirect probeDialContext, publishRoute func(verdict.Decision)) verdict.Decision {
	if host == "" || gate == nil {
		return verdict.Unknown
	}
	if !gate.allow(host) {
		return verdict.Unknown
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeRecheckTimeout)
	defer cancel()

	url := "https://" + host + "/"
	type half struct {
		out     probeOutcome
		viaNode bool
	}
	results := make(chan half, 2)
	go func() { results <- half{probeFetch(probeCtx, url, false, dialDirect), false} }()
	go func() { results <- half{probeFetch(probeCtx, url, true, nil), true} }()

	var routeDeadline <-chan time.Time
	if publishRoute != nil {
		timer := time.NewTimer(probeRouteTimeout)
		defer timer.Stop()
		routeDeadline = timer.C
	}

	var direct, viaNode probeOutcome
	for remaining := 2; remaining > 0; {
		select {
		case <-routeDeadline:
			routeDeadline = nil
			if viaNode.usable() {
				publishRoute(verdict.Proxy)
			} else {
				publishRoute(verdict.Unknown)
			}
		case r := <-results:
			remaining--
			if r.viaNode {
				viaNode = r.out
			} else {
				direct = r.out
				if routeDeadline != nil && direct.usable() {
					routeDeadline = nil
					publishRoute(verdict.Direct)
				}
			}
		}
	}
	if ctx.Err() != nil {
		return verdict.Unknown
	}

	decision := classifyProbe(direct, viaNode)
	// The gate's notion of failure is "this probe told us nothing", not "the
	// site is blocked": a host that keeps teaching nothing is the one worth
	// backing off from.
	gate.record(host, decision != verdict.Unknown)
	return decision
}
