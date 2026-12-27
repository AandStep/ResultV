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

package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

const (
	relayPairCacheTTL       = 3 * time.Minute
	relayPairConnectTimeout = 2500 * time.Millisecond
)

// relayPairGraceWindow bounds how long a connect-critical relay probe waits for
// remaining relays after the first reachable relay has already answered. Cuts
// connect latency from 2.5s down to ~RTT+350ms when one relay in the pair is
// down or blackholed. Var so tests can tune it.
var relayPairGraceWindow = 350 * time.Millisecond

type relayPairCacheEntry struct {
	order            []int
	reachable        bool
	verifiedEndToEnd bool
	at               time.Time
}

func relayResultsVerifiedEndToEnd(results []proxy.PingResultDTO, opts proxy.PingOptions) bool {
	if opts.Priority || opts.Type == config.PingTypeAuto {
		return true
	}
	for _, r := range results {
		if r.CheckType == "cascade_https" || strings.HasPrefix(r.CheckType, "http_") {
			return true
		}
	}
	return false
}

func (a *App) getRelayCache(id string) (relayPairCacheEntry, bool) {
	a.relayCacheMu.Lock()
	defer a.relayCacheMu.Unlock()
	if a.relayCache == nil {
		return relayPairCacheEntry{}, false
	}
	c, ok := a.relayCache[id]
	return c, ok
}

func (a *App) setRelayCache(id string, c relayPairCacheEntry) {
	a.relayCacheMu.Lock()
	defer a.relayCacheMu.Unlock()
	if a.relayCache == nil {
		a.relayCache = make(map[string]relayPairCacheEntry)
	}
	a.relayCache[id] = c
}

func (a *App) pingOneRelayEndpoint(ep config.ProxyEntry, opts proxy.PingOptions) proxy.PingResultDTO {
	if a.relayPingOverride != nil {
		return a.relayPingOverride(ep, opts)
	}
	if a.proxy == nil {
		return proxy.PingResultDTO{Reason: "error"}
	}
	return a.proxy.Ping(ep.IP, ep.Port, ep.Type, proxy.PingConfigFromEntry(ep), opts)
}

// pingRelayPair probes all relay endpoints of a dual-relay entry in parallel,
// caches the ranked order (fastest reachable relay first), and returns the
// best PingResultDTO for display in the server list.
//
// When opts.Priority is true (connect path), once any relay answers Reachable
// we wait at most relayPairGraceWindow for the remaining endpoints so a single
// dead/blackholed relay never stalls connecting by the full 2.5s timeout.
func (a *App) pingRelayPair(id string, endpoints []config.ProxyEntry, opts proxy.PingOptions) (proxy.PingResultDTO, []int) {
	n := len(endpoints)
	if n == 0 {
		return proxy.PingResultDTO{}, nil
	}
	type indexedRes struct {
		idx int
		res proxy.PingResultDTO
	}
	ch := make(chan indexedRes, n)
	for i := 0; i < n; i++ {
		go func(idx int) {
			ch <- indexedRes{idx: idx, res: a.pingOneRelayEndpoint(endpoints[idx], opts)}
		}(i)
	}

	results := make([]proxy.PingResultDTO, n)
	received := 0
	var graceTimer *time.Timer
	var graceCh <-chan time.Time
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()

	for received < n {
		select {
		case item := <-ch:
			results[item.idx] = item.res
			received++
			if opts.Priority && item.res.Reachable && graceTimer == nil && received < n {
				graceTimer = time.NewTimer(relayPairGraceWindow)
				graceCh = graceTimer.C
			}
		case <-graceCh:
			// At least one relay is already confirmed reachable; don't let a
			// dead/blackholed peer burn the full connect timeout.
			received = n
		}
	}

	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		ri, rj := results[order[i]], results[order[j]]
		if ri.Reachable != rj.Reachable {
			return ri.Reachable
		}
		if ri.Reachable && rj.Reachable && ri.LatencyMs != rj.LatencyMs {
			// Negative latency means unknown/unmeasured; push it after measured RTTs.
			if ri.LatencyMs < 0 {
				return false
			}
			if rj.LatencyMs < 0 {
				return true
			}
			return ri.LatencyMs < rj.LatencyMs
		}
		return false
	})

	anyReachable := results[order[0]].Reachable
	verified := relayResultsVerifiedEndToEnd(results, opts)
	if verified {
		a.setRelayCache(id, relayPairCacheEntry{
			order:            order,
			reachable:        anyReachable,
			verifiedEndToEnd: true,
			at:               time.Now(),
		})
	}
	return results[order[0]], order
}

// warmupRelayPairAsync probes a single dual-relay entry in the background at
// startup so that startup auto-connect (or the user's first click) hits a warm
// relayCache instead of blocking ~1–2.5s on a cold cascade probe.
func (a *App) warmupRelayPairAsync(proxyID string) {
	if a.config == nil || a.ctx == nil {
		return
	}
	id := strings.TrimSpace(proxyID)
	if id == "" {
		return
	}
	cfg := a.config.GetConfig()
	var target *config.ProxyEntry
	for i := range cfg.Proxies {
		if cfg.Proxies[i].ID == id {
			p := cfg.Proxies[i]
			target = &p
			break
		}
	}
	if target == nil {
		return
	}
	endpoints := proxy.RelayEntriesFromEntry(*target)
	if len(endpoints) < 2 {
		return
	}
	ctx := a.ctx
	settings := cfg.Settings
	go func() {
		if ctx.Err() != nil {
			return
		}
		if cached, ok := a.getRelayCache(target.ID); ok && cached.reachable && cached.verifiedEndToEnd && len(cached.order) == len(endpoints) && time.Since(cached.at) < relayPairCacheTTL {
			return
		}
		opts := pingOptionsFromSettings(settings)
		opts.Type = config.PingTypeAuto
		if opts.Timeout <= 0 || opts.Timeout > relayPairConnectTimeout {
			opts.Timeout = relayPairConnectTimeout
		}
		opts.Priority = true
		a.pingRelayPair(target.ID, endpoints, opts)
	}()
}

// resolveRelayPairCandidates returns the relay endpoints ordered with the
// fastest known-working relay first. Uses the fresh ping cache when available
// (0 ms wait); otherwise runs one quick parallel probe of the pair.
//
// Never returns an empty slice: even if both probes fail or time out, all
// endpoints are still returned so connect can attempt primary then backup
// instead of refusing to start on a missing ping.
func (a *App) resolveRelayPairCandidates(entry config.ProxyEntry) []config.ProxyEntry {
	endpoints := proxy.RelayEntriesFromEntry(entry)
	if len(endpoints) < 2 {
		return nil
	}

	var order []int
	tStart := time.Now()
	fromCache := false
	if cached, ok := a.getRelayCache(entry.ID); ok && cached.reachable && cached.verifiedEndToEnd && len(cached.order) == len(endpoints) && time.Since(cached.at) < relayPairCacheTTL {
		order = cached.order
		fromCache = true
	} else if a.proxy != nil || a.relayPingOverride != nil {
		var opts proxy.PingOptions
		if a.config != nil {
			opts = pingOptionsFromSettings(a.config.GetConfig().Settings)
		} else {
			opts = pingOptionsFromSettings(config.AppSettings{})
		}
		opts.Type = config.PingTypeAuto
		if opts.Timeout <= 0 || opts.Timeout > relayPairConnectTimeout {
			opts.Timeout = relayPairConnectTimeout
		}
		opts.Priority = true
		_, order = a.pingRelayPair(entry.ID, endpoints, opts)
	}
	if a.log != nil {
		a.log.Info(fmt.Sprintf("[PROXY] Подбор релея: %dms (кэш=%v)", time.Since(tStart).Milliseconds(), fromCache))
	}

	if len(order) != len(endpoints) {
		order = make([]int, len(endpoints))
		for i := range order {
			order[i] = i
		}
	}

	ranked := make([]config.ProxyEntry, 0, len(endpoints))
	for _, idx := range order {
		if idx < 0 || idx >= len(endpoints) {
			continue
		}
		ep := endpoints[idx]
		ep.ID = entry.ID
		ep.Name = entry.Name
		if strings.TrimSpace(ep.SubscriptionURL) == "" {
			ep.SubscriptionURL = entry.SubscriptionURL
		}
		if strings.TrimSpace(ep.Provider) == "" {
			ep.Provider = entry.Provider
		}
		ranked = append(ranked, ep)
	}
	return ranked
}
