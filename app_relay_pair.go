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
	"sort"
	"strings"
	"sync"
	"time"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

const (
	relayPairCacheTTL        = 3 * time.Minute
	relayPairConnectTimeout  = 2500 * time.Millisecond
)

type relayPairCacheEntry struct {
	order     []int
	reachable bool
	at        time.Time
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
func (a *App) pingRelayPair(id string, endpoints []config.ProxyEntry, opts proxy.PingOptions) (proxy.PingResultDTO, []int) {
	n := len(endpoints)
	if n == 0 {
		return proxy.PingResultDTO{}, nil
	}
	results := make([]proxy.PingResultDTO, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx] = a.pingOneRelayEndpoint(endpoints[idx], opts)
		}(i)
	}
	wg.Wait()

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
	a.setRelayCache(id, relayPairCacheEntry{
		order:     order,
		reachable: anyReachable,
		at:        time.Now(),
	})
	return results[order[0]], order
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
	if cached, ok := a.getRelayCache(entry.ID); ok && cached.reachable && len(cached.order) == len(endpoints) && time.Since(cached.at) < relayPairCacheTTL {
		order = cached.order
	} else if a.proxy != nil || a.relayPingOverride != nil {
		var opts proxy.PingOptions
		if a.config != nil {
			opts = pingOptionsFromSettings(a.config.GetConfig().Settings)
		} else {
			opts = pingOptionsFromSettings(config.AppSettings{})
		}
		if opts.Timeout <= 0 || opts.Timeout > relayPairConnectTimeout {
			opts.Timeout = relayPairConnectTimeout
		}
		opts.Priority = true
		_, order = a.pingRelayPair(entry.ID, endpoints, opts)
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
