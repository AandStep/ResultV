package mobile

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

const (
	mobileRelayCacheTTL       = 3 * time.Minute
	mobileRelayConnectTimeout = 3000 * time.Millisecond
)

var mobileRelayGraceWindow = 350 * time.Millisecond

type mobileRelayCacheEntry struct {
	order            []int
	rtts             []int64
	reachable        bool
	verifiedEndToEnd bool
	at               time.Time
}

type mobileRelayFlight struct {
	done  chan struct{}
	order []int
	rtts  []int64
}

var (
	mobileRelayCacheMu   sync.Mutex
	mobileRelayCache     = map[string]mobileRelayCacheEntry{}
	mobileRelayInflight  = map[string]*mobileRelayFlight{}
	mobileRelayPingFn    = defaultMobileRelayPing
	mobileRelayPingCtxFn = defaultMobileRelayPingContext
)

func resetMobileRelayCache() {
	mobileRelayCacheMu.Lock()
	mobileRelayCache = map[string]mobileRelayCacheEntry{}
	mobileRelayCacheMu.Unlock()
}

func defaultMobileRelayPing(ep config.ProxyEntry, opts proxy.PingOptions) PingResult {
	return defaultMobileRelayPingContext(context.Background(), ep, opts)
}

func defaultMobileRelayPingContext(ctx context.Context, ep config.ProxyEntry, opts proxy.PingOptions) PingResult {
	raw, err := json.Marshal(ep)
	if err != nil {
		return PingResult{Reason: "probe_error"}
	}
	latency, reachable, reason, checkType := proxy.PingNodeContext(ctx, string(raw), opts, keyedWGProbeAllowed())
	return PingResult{
		Reachable: reachable,
		LatencyMs: latency,
		Reason:    reason,
		CheckType: checkType,
	}
}

func runMobileRelayPing(ctx context.Context, ep config.ProxyEntry, opts proxy.PingOptions) PingResult {
	// Keep backwards compatibility with unit tests that swap mobileRelayPingFn.
	if mobileRelayPingFn != nil && !isDefaultRelayPingFn() {
		return mobileRelayPingFn(ep, opts)
	}
	return mobileRelayPingCtxFn(ctx, ep, opts)
}

func isDefaultRelayPingFn() bool {
	return fmt.Sprintf("%p", mobileRelayPingFn) == fmt.Sprintf("%p", defaultMobileRelayPing)
}

func mobileRelayCacheKey(endpoints []config.ProxyEntry) string {
	parts := make([]string, len(endpoints))
	for i, ep := range endpoints {
		parts[i] = fmt.Sprintf("%s:%d:%s", ep.IP, ep.Port, strings.ToUpper(ep.Type))
	}
	return strings.Join(parts, "|")
}

func isEndToEndRelayCheck(checkType string) bool {
	switch strings.ToLower(strings.TrimSpace(checkType)) {
	case "cascade_https", config.PingTypeHTTPHead, config.PingTypeHTTPGet:
		return true
	default:
		return false
	}
}

func pingRelayPairMobile(endpoints []config.ProxyEntry, opts proxy.PingOptions) (PingResult, []int, []int64) {
	n := len(endpoints)
	if n == 0 {
		return PingResult{}, nil, nil
	}
	results := make([]PingResult, n)
	for i := range results {
		results[i] = PingResult{Reason: "timeout"}
	}

	type probeOutcome struct {
		idx int
		res PingResult
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan probeOutcome, n)
	for i := 0; i < n; i++ {
		go func(idx int) {
			ch <- probeOutcome{idx: idx, res: runMobileRelayPing(ctx, endpoints[idx], opts)}
		}(i)
	}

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
		case out := <-ch:
			results[out.idx] = out.res
			received++
			// On connect-critical priority probes, once a healthy relay answers
			// give slower siblings only a brief grace window instead of waiting
			// out the full 4.5s timeout on a dead relay leg.
			if opts.Priority && out.res.Reachable && graceTimer == nil && received < n {
				graceTimer = time.NewTimer(mobileRelayGraceWindow)
				graceCh = graceTimer.C
			}
		case <-graceCh:
			cancel()
			received = n
		}
	}

	order := make([]int, n)
	rtts := make([]int64, n)
	for i := range order {
		order[i] = i
		if results[i].Reachable {
			rtts[i] = results[i].LatencyMs
		} else {
			rtts[i] = -1
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		ri, rj := results[order[i]], results[order[j]]
		if ri.Reachable != rj.Reachable {
			return ri.Reachable
		}
		if ri.Reachable && rj.Reachable && ri.LatencyMs != rj.LatencyMs {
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

	key := mobileRelayCacheKey(endpoints)
	verified := opts.Priority || isEndToEndRelayCheck(results[order[0]].CheckType)
	mobileRelayCacheMu.Lock()
	// Background TCP/QUIC list pings only check the domestic ingress socket and
	// must never poison the end-to-end verified relay order used at connect time.
	if verified {
		mobileRelayCache[key] = mobileRelayCacheEntry{
			order:            order,
			rtts:             rtts,
			reachable:        results[order[0]].Reachable,
			verifiedEndToEnd: true,
			at:               time.Now(),
		}
	}
	mobileRelayCacheMu.Unlock()

	return results[order[0]], order, rtts
}

func resolveRelayPairCandidatesMobile(entry config.ProxyEntry, timeoutMs int) (string, error) {
	endpoints := proxy.RelayEntriesFromEntry(entry)
	if len(endpoints) < 2 {
		return "", fmt.Errorf("resolve relay pair: fewer than 2 endpoints")
	}

	key := mobileRelayCacheKey(endpoints)
	mobileRelayCacheMu.Lock()
	cached, ok := mobileRelayCache[key]
	if ok && cached.reachable && cached.verifiedEndToEnd && len(cached.order) == len(endpoints) && time.Since(cached.at) < mobileRelayCacheTTL {
		order := append([]int(nil), cached.order...)
		rtts := append([]int64(nil), cached.rtts...)
		mobileRelayCacheMu.Unlock()
		return marshalRelayPairCandidates(endpoints, order, rtts)
	}
	if flight, running := mobileRelayInflight[key]; running {
		mobileRelayCacheMu.Unlock()
		<-flight.done
		return marshalRelayPairCandidates(endpoints, append([]int(nil), flight.order...), append([]int64(nil), flight.rtts...))
	}
	flight := &mobileRelayFlight{done: make(chan struct{})}
	mobileRelayInflight[key] = flight
	mobileRelayCacheMu.Unlock()

	timeout := mobileRelayConnectTimeout
	if timeoutMs > 0 && time.Duration(timeoutMs)*time.Millisecond < timeout {
		timeout = time.Duration(timeoutMs) * time.Millisecond
	}
	opts := proxy.PingOptions{
		Type:     config.PingTypeAuto,
		TestURL:  config.DefaultPingTestURL,
		Timeout:  timeout,
		Priority: true,
	}
	_, order, rtts := pingRelayPairMobile(endpoints, opts)

	flight.order = append([]int(nil), order...)
	flight.rtts = append([]int64(nil), rtts...)
	mobileRelayCacheMu.Lock()
	delete(mobileRelayInflight, key)
	mobileRelayCacheMu.Unlock()
	close(flight.done)

	return marshalRelayPairCandidates(endpoints, order, rtts)
}

func marshalRelayPairCandidates(endpoints []config.ProxyEntry, order []int, rtts []int64) (string, error) {
	if len(order) != len(endpoints) {
		order = make([]int, len(endpoints))
		rtts = make([]int64, len(endpoints))
		for i := range order {
			order[i] = i
			rtts[i] = -1
		}
	}

	out := autoResolveResult{Candidates: make([]autoCandidate, 0, len(endpoints))}
	for _, idx := range order {
		if idx < 0 || idx >= len(endpoints) {
			continue
		}
		ep := endpoints[idx]
		raw, err := json.Marshal(ep)
		if err != nil {
			continue
		}
		rttMs := int64(-1)
		if idx < len(rtts) {
			rttMs = rtts[idx]
		}
		out.Candidates = append(out.Candidates, autoCandidate{
			Key:      proxy.AutoNodeKey(ep),
			Name:     ep.Name,
			RTTms:    rttMs,
			RTTKnown: rttMs >= 0,
			Entry:    raw,
		})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("resolve relay pair: marshaling result: %w", err)
	}
	return string(b), nil
}
