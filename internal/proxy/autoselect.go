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
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"resultproxy-wails/internal/config"
)

// AutoMaxCandidates caps the ranked list handed to callers. Matches the
// retry bound in AutoSelection.kt so the Go and Kotlin sides never disagree
// on how many nodes exist.
const AutoMaxCandidates = 5

// autoPhase1BudgetFraction is how much of the caller's remaining deadline
// phase 1 gets to dispatch NEW probes before phase 2 gets its own share.
// Phase 1 sweeps every member — often dozens — while phase 2 only re-probes
// the shortlist (at most autoShortlistSize+1); giving phase 1 the larger
// share reflects that asymmetry, while still guaranteeing phase 2 a real,
// non-zero slice instead of whatever phase 1 happened to leave on a ctx both
// phases used to share undivided (see autoPhaseContext).
const autoPhase1BudgetFraction = 0.6

// autoPhaseContext derives a bounded sub-context for one probing phase from
// ctx's deadline. fraction=1.0 (used for phase 2) hands back a context
// bounded by the SAME absolute deadline ctx already carries — i.e. the
// remainder of the original budget, timed from ctx's own deadline rather
// than from whenever phase 1 actually finished, so an over-budget phase 1
// (ProbeAutoNodes checks ctx.Err() only before dispatching a slot — an
// in-flight probe is not itself cancellable, so timeoutMs bounds dispatch,
// not wall clock) does not also rob phase 2 of the slice it was promised.
//
// If ctx carries no deadline (context.Background(), as most of this
// package's tests use, and as ResolveAutoCandidates never does — it always
// sets one) there is no budget to divide: the phase simply runs under ctx
// unmodified.
func autoPhaseContext(ctx context.Context, fraction float64) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Duration(float64(remaining)*fraction))
}

// alivePhase1Candidates converts phase 1's alive, already-RTT-sorted results
// into the same shape RankAutoCandidates normally returns after phase 2
// scoring. Used only when phase 2 was cancelled outright (see
// RankAutoCandidates) — it is not a full ranking (no jitter, no failure
// history, no TLS-blocking signal), but reachability ordered by how fast
// each node answered is strictly better than the caller's fallback, the
// group head, which carries none of that.
func alivePhase1Candidates(alive []AutoProbeResult, byKey map[string]config.ProxyEntry) []config.ProxyEntry {
	out := make([]config.ProxyEntry, 0, AutoMaxCandidates)
	for _, r := range alive {
		if len(out) >= AutoMaxCandidates {
			break
		}
		out = append(out, byKey[r.Key])
	}
	return out
}

// autoShortlistSize is how many phase-1 survivors get the expensive DepthFull
// probe. Phase 1 is cheap and wide; phase 2 is accurate and narrow.
const autoShortlistSize = 5

// autoTolerance is the head start the node currently in use keeps. A rival must
// beat it by more than this to take over. Mirrors the `tolerance` knob in
// Clash's url-test and sing-box's urltest, which exists for the same reason:
// without it two nodes a few milliseconds apart swap on every evaluation.
const autoTolerance = 50.0

const (
	// autoConsecFailPenalty is applied once per consecutive real-connect
	// failure (capped, see autoConsecFailCap). It is sized in the thousands
	// because RTTs here are measured in tens of milliseconds — no amount of
	// speed should let a node that will not connect outrank one that does.
	autoConsecFailPenalty = 2000.0
	// autoRecentFailPenalty applies once while the node's last connect
	// failure is still within autoRecentFailWindow, on top of any
	// autoConsecFailPenalty — a node that just failed is worse than one whose
	// last failure has aged out even at the same ConsecFails count.
	autoRecentFailPenalty = 1500.0
	// autoRecentFailWindow bounds how long a single failure keeps hurting the
	// score. Past this, the node gets to compete on its current probe data
	// again rather than being punished forever for one past incident.
	autoRecentFailWindow = 5 * time.Minute
	// autoConsecFailCap stops the failure-count penalty from growing without
	// bound. Past 3 the node is already ranked last among reachable nodes;
	// letting the multiplier climb further would make a recovered node need
	// an implausibly long clean streak to ever climb back.
	autoConsecFailCap = 3
)

// autoUnknownRTTms stands in for a node that answered but could not be timed
// (AutoProbeResult.RTTKnown false). It has to sit above any latency we would
// actually be happy with and below the point where a node is unusable: the
// node is not known to be slow, but preferring it over one we measured and
// liked would be preferring ignorance. 500ms is past every RTT a node in this
// client's rotation realistically shows, and far below the failure penalties,
// so an unmeasured node still outranks one that will not connect.
const autoUnknownRTTms = 500.0

// effectiveRTTms is the latency the ranking should reason about — the measured
// one, or the stand-in when there is none. Every comparison of RTTms goes
// through here; comparing the raw field is what let the -1 sentinel win.
func effectiveRTTms(r AutoProbeResult) float64 {
	if !r.RTTKnown {
		return autoUnknownRTTms
	}
	return float64(r.RTTms)
}

// scoreNode ranks a node; lower is better.
//
// Jitter is weighted double because a node that swings between 20ms and
// 120ms is worse to actually use than a steady 70ms one, even though its
// best sample looks better. Failure history dominates latency outright: no
// amount of speed makes a node that will not connect a good pick. classWeight
// comes from detectClassWeights and is 1.0 unless the phase-1 sweep shows
// plain-protocol nodes dying while obfuscated ones stay healthy.
func scoreNode(r AutoProbeResult, st NodeStat, isCurrent bool, classWeight float64, now time.Time) float64 {
	base := effectiveRTTms(r) + 2*float64(r.JitterMs)
	score := base * classWeight

	fails := st.ConsecFails
	if fails > autoConsecFailCap {
		fails = autoConsecFailCap
	}
	score += autoConsecFailPenalty * float64(fails)

	if !st.LastFailAt.IsZero() && now.Sub(st.LastFailAt) < autoRecentFailWindow {
		score += autoRecentFailPenalty
	}
	if isCurrent {
		score -= autoTolerance
	}
	return score
}

// autoBlockedClassPenalty multiplies the score of plain-protocol nodes when the
// measurements say plain protocols are being cut right now.
const autoBlockedClassPenalty = 3.0

// autoClassMinSample is the smallest number of nodes in a class for its health
// ratio to mean anything. One dead node out of one is not evidence of anything.
const autoClassMinSample = 3

// nodeClass splits nodes into censorship-resistant and plain transports.
// Providers encode the same split in section headers ("when they throttle" /
// "when they don't"), but header text is unreliable — the protocol is not.
func nodeClass(e config.ProxyEntry) string {
	extra := map[string]any{}
	if len(e.Extra) > 0 {
		_ = json.Unmarshal(e.Extra, &extra)
	}
	security := strings.ToLower(getStringField(extra, "security", ""))
	// The transport is stored under the "network" key, not "type" — "type" is
	// only the URI *query parameter* name (see parseVLESSURI); every consumer
	// (outbound.go, the JSON-subscription parser) reads it back as "network".
	network := strings.ToLower(getStringField(extra, "network", ""))

	// Hysteria2 obfuscation is always a flat string under "obfs_type"
	// (parseHysteria2URI writes it, outbound.go reads it the same way, with
	// "obfsType" as the camelCase alias some producers use) — there is no
	// object-shaped "obfs" key anywhere a real node populates.
	obfsType := getStringField(extra, "obfs_type", getStringField(extra, "obfsType", ""))

	// pbk mirrors outbound.go's own Reality auto-detection: the engine builds
	// a node as Reality whenever a public key is present, even without an
	// explicit security=reality, so nodeClass must agree or such a node
	// classifies as plain. Deliberately NOT falling back to the
	// publicKey/public_key aliases outbound.go also checks there: those are
	// WireGuard's own key field, and every VLESS/VMESS Reality producer in
	// this repo writes the key under "pbk" specifically — falling back would
	// misclassify every WireGuard node as obfs.
	pbk := getStringField(extra, "pbk", "")

	if security == "reality" || obfsType != "" || pbk != "" {
		return "obfs"
	}
	switch network {
	case "xhttp", "grpc":
		return "obfs"
	}
	return "plain"
}

// detectClassWeights infers whether plain protocols are currently being blocked
// by comparing per-class survival in the phase-1 sweep. Only measurement decides
// this — a class is penalised only when its own nodes are dying while the other
// class's are fine, and only when the sample is big enough to mean something.
func detectClassWeights(members []config.ProxyEntry, fast []AutoProbeResult) map[string]float64 {
	weights := map[string]float64{"plain": 1.0, "obfs": 1.0}

	okByKey := make(map[string]bool, len(fast))
	for _, r := range fast {
		okByKey[r.Key] = r.OK
	}

	total := map[string]int{}
	alive := map[string]int{}
	for _, m := range members {
		if !isProbeableNode(m) {
			continue
		}
		c := nodeClass(m)
		total[c]++
		if okByKey[AutoNodeKey(m)] {
			alive[c]++
		}
	}

	if total["plain"] < autoClassMinSample || total["obfs"] < 1 {
		return weights
	}
	plainRatio := float64(alive["plain"]) / float64(total["plain"])
	obfsRatio := float64(alive["obfs"]) / float64(total["obfs"])

	if plainRatio < 0.5 && obfsRatio >= 0.5 {
		weights["plain"] = autoBlockedClassPenalty
	}
	return weights
}

// autoSweepCacheTTL is how long a completed ranking stays fresh without
// triggering a background refresh.
// autoSweepCacheStaleTTL is how long a completed ranking can still be served
// immediately on click (stale-while-revalidate) while a background sweep
// refreshes it in parallel. Real connect failures reset the cache outright via
// ResetAutoSweepCache.
const (
	autoSweepCacheTTL      = 90 * time.Second
	autoSweepCacheStaleTTL = 10 * time.Minute
)

// Phase timing budgets for RankAutoCandidates. Declared as vars so unit tests
// can exercise early-cutoff paths in milliseconds without sleeping seconds.
var (
	autoPhase1GraceWindow        = 450 * time.Millisecond
	autoPhase1HardTimeout        = 2200 * time.Millisecond
	autoPhase2GraceWindow        = 500 * time.Millisecond
	autoPhase2HardTimeout        = 2200 * time.Millisecond
	autoCascadePhase1MinOK       = 2
	autoCascadePhase1GraceWindow = 450 * time.Millisecond
	autoCascadePhase1SoftTimeout = 4000 * time.Millisecond
	autoCascadePhase1HardTimeout = 8000 * time.Millisecond
)

type autoSweepCacheEntry struct {
	at         time.Time
	candidates []config.ProxyEntry
	diag       AutoProbeDiagnostics
}

type autoSweepFlight struct {
	done       chan struct{}
	candidates []config.ProxyEntry
	diag       AutoProbeDiagnostics
}

var (
	autoSweepMu       sync.Mutex
	autoSweepCache    = map[string]autoSweepCacheEntry{}
	autoSweepInflight = map[string]*autoSweepFlight{}
)

// ResetAutoSweepCache drops every cached ranking. Called on connect failure,
// network changes, and in tests.
func ResetAutoSweepCache() {
	autoSweepMu.Lock()
	autoSweepCache = map[string]autoSweepCacheEntry{}
	autoSweepMu.Unlock()
}

func autoSweepCacheKey(members []config.ProxyEntry, previousKey string) string {
	keys := make([]string, 0, len(members))
	for _, m := range members {
		if isProbeableNode(m) {
			k := AutoNodeKey(m)
			if isCascadeEntry(m) {
				k = "cascade:" + k
			}
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	h := sha1.New()
	write := func(s string) { fmt.Fprintf(h, "%d:%s", len(s), s) }
	write(previousKey)
	for _, k := range keys {
		write(k)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cloneCandidates(in []config.ProxyEntry) []config.ProxyEntry {
	if in == nil {
		return nil
	}
	out := make([]config.ProxyEntry, len(in))
	copy(out, in)
	return out
}

func cloneDiag(in AutoProbeDiagnostics) AutoProbeDiagnostics {
	out := in
	if in.Phase1 != nil {
		out.Phase1 = append([]AutoProbeResult(nil), in.Phase1...)
	}
	if in.Phase2 != nil {
		out.Phase2 = append([]AutoProbeResult(nil), in.Phase2...)
	}
	return out
}

func lookupAutoSweepCacheLocked(key string) ([]config.ProxyEntry, AutoProbeDiagnostics, bool, bool) {
	entry, ok := autoSweepCache[key]
	if !ok {
		return nil, AutoProbeDiagnostics{}, false, false
	}
	age := time.Since(entry.at)
	if age > autoSweepCacheStaleTTL {
		delete(autoSweepCache, key)
		return nil, AutoProbeDiagnostics{}, false, false
	}
	diag := cloneDiag(entry.diag)
	diag.FromCache = true
	return cloneCandidates(entry.candidates), diag, true, age > autoSweepCacheTTL
}

func storeAutoSweepCache(key string, candidates []config.ProxyEntry, diag AutoProbeDiagnostics) {
	if len(candidates) == 0 {
		return
	}
	autoSweepMu.Lock()
	autoSweepCache[key] = autoSweepCacheEntry{
		at:         time.Now(),
		candidates: cloneCandidates(candidates),
		diag:       cloneDiag(diag),
	}
	autoSweepMu.Unlock()
}

// AutoProbeDiagnostics carries both probe phases back to the caller's
// diagnostic table. Phase1 is the wide, cheap sweep (TCP/UDP/QUIC connect,
// every member); Phase2 is the narrow, accurate one (TLS handshake with real
// SNI/ALPN, shortlist only) — the only phase that can see SNI-based
// blocking. A member phase 2 re-probed can look healthy in Phase1 and still
// be missing from the final `candidates`, so callers building a per-member
// table need both, not just Phase1, or that member silently shows as a
// healthy "NNms" row instead of the failure it actually is.
type AutoProbeDiagnostics struct {
	Phase1    []AutoProbeResult
	Phase2    []AutoProbeResult
	FromCache bool
	Phase1Dur time.Duration
	Phase2Dur time.Duration
}

// dropEmptyKeyResults removes probe slots ProbeAutoNodes left at their zero
// value because ctx was cancelled before a worker reached them (see
// ProbeAutoNodes: a cancelled slot is never assigned, so it keeps out[i]'s
// zero value, whose Key is ""). AutoNodeKey never returns "" for an actual
// probe, so an empty Key unambiguously marks a cancelled slot, not a real
// result. Recording one would write a permanent junk entry to
// node_stats.json under the empty key, and returning it in the diagnostics
// would show a meaningless "— :0" row in the table — every OK on such a
// slot is already false, so filtering them out never changes which nodes are
// considered alive.
func dropEmptyKeyResults(in []AutoProbeResult) []AutoProbeResult {
	out := in[:0]
	for _, r := range in {
		if r.Key == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// RankAutoCandidates probes members in two phases and returns them best-first.
//
// Phase 1 sweeps every member with DepthFast to drop the dead ones. Phase 2
// re-probes the shortlist with DepthFull, which is the only stage that can see
// SNI blocking. previousKey (may be empty) is force-included in the shortlist
// so the node currently in use is always measured on equal footing — without it
// a node just outside the top-5 would flap in and out of consideration.
//
// Returns candidates nil when nothing is reachable; callers fall back to the
// AUTO head. diag carries the raw probe rows from both phases and is returned
// on EVERY exit path (including the nil-candidates ones) instead of being
// stashed in package state: this function is called from the connect path and
// from a user-triggered refresh, which run on different threads; a
// package-level "last snapshot" would let one caller's diagnostic table show
// another caller's rows. Returning diag as an ordinary value ties it to the
// call that produced it, so there is nothing left to race.
// orderMembersForProbe returns a copy of members ordered so previously healthy,
// fast nodes are probed first, unknown nodes second, and recently failed/dead
// nodes last. For semaphore-limited sweeps (notably cascade AUTO groups), this
// puts known-working nodes in wave 1 so minOK+graceWindow finishes in ~1s
// instead of burning multiple waves on dead members first.
func orderMembersForProbe(members []config.ProxyEntry, previousKey string) []config.ProxyEntry {
	if len(members) <= 1 {
		return members
	}
	type ranked struct {
		entry       config.ProxyEntry
		tier        int
		isPrev      bool
		ewmaRTT     float64
		consecFails int
		lastFailAt  time.Time
	}
	items := make([]ranked, len(members))
	store := nodeStats()
	for i, m := range members {
		key := AutoNodeKey(m)
		st := store.Get(key)
		tier := 1 // unknown
		switch {
		case st.ConsecFails > 0 || st.LastReason != "":
			tier = 2 // recently failed / dead
		case st.EWMARTTms > 0 || !st.LastSuccessAt.IsZero():
			tier = 0 // known healthy
		case !st.LastFailAt.IsZero():
			tier = 2
		}
		items[i] = ranked{
			entry:       m,
			tier:        tier,
			isPrev:      previousKey != "" && key == previousKey,
			ewmaRTT:     st.EWMARTTms,
			consecFails: st.ConsecFails,
			lastFailAt:  st.LastFailAt,
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		switch a.tier {
		case 0:
			if a.isPrev != b.isPrev {
				return a.isPrev
			}
			aHasRTT, bHasRTT := a.ewmaRTT > 0, b.ewmaRTT > 0
			if aHasRTT != bHasRTT {
				return aHasRTT
			}
			if aHasRTT && a.ewmaRTT != b.ewmaRTT {
				return a.ewmaRTT < b.ewmaRTT
			}
		case 2:
			if a.consecFails != b.consecFails {
				return a.consecFails < b.consecFails
			}
			if !a.lastFailAt.Equal(b.lastFailAt) {
				return a.lastFailAt.Before(b.lastFailAt)
			}
		}
		return false
	})
	out := make([]config.ProxyEntry, len(items))
	for i, it := range items {
		out[i] = it.entry
	}
	return out
}

func RankAutoCandidates(ctx context.Context, members []config.ProxyEntry, previousKey string) (candidates []config.ProxyEntry, diag AutoProbeDiagnostics) {
	cacheKey := autoSweepCacheKey(members, previousKey)

	autoSweepMu.Lock()
	if cached, cachedDiag, ok, stale := lookupAutoSweepCacheLocked(cacheKey); ok {
		if stale {
			if _, running := autoSweepInflight[cacheKey]; !running {
				bgFlight := &autoSweepFlight{done: make(chan struct{})}
				autoSweepInflight[cacheKey] = bgFlight
				membersCopy := cloneCandidates(members)
				go executeAutoSweep(context.Background(), cacheKey, membersCopy, previousKey, bgFlight)
			}
		}
		autoSweepMu.Unlock()
		return cached, cachedDiag
	}
	if flight, running := autoSweepInflight[cacheKey]; running {
		autoSweepMu.Unlock()
		<-flight.done
		return cloneCandidates(flight.candidates), cloneDiag(flight.diag)
	}
	flight := &autoSweepFlight{done: make(chan struct{})}
	autoSweepInflight[cacheKey] = flight
	autoSweepMu.Unlock()

	return executeAutoSweep(ctx, cacheKey, members, previousKey, flight)
}

func executeAutoSweep(ctx context.Context, cacheKey string, members []config.ProxyEntry, previousKey string, flight *autoSweepFlight) (candidates []config.ProxyEntry, diag AutoProbeDiagnostics) {
	defer func() {
		flight.candidates, flight.diag = candidates, diag
		autoSweepMu.Lock()
		delete(autoSweepInflight, cacheKey)
		autoSweepMu.Unlock()
		close(flight.done)
	}()

	// Deferred rather than a single call before the last return: this function
	// has early returns (no reachable node in phase 1 or phase 2) and those
	// probe results are exactly the diagnostic data worth keeping across a
	// restart, not just the happy path's.
	defer func() { _ = nodeStats().Flush() }()

	byKey := make(map[string]config.ProxyEntry, len(members))
	for _, m := range members {
		byKey[AutoNodeKey(m)] = m
	}

	probeableCount := CountProbeableNodes(members)
	hasCascade := false
	for _, m := range members {
		if isProbeableNode(m) && isCascadeEntry(m) {
			hasCascade = true
			break
		}
	}

	phase1MinOK := autoShortlistSize
	if probeableCount > 0 && probeableCount < phase1MinOK {
		phase1MinOK = (probeableCount + 1) / 2
		if phase1MinOK < 1 {
			phase1MinOK = 1
		}
	}
	phase1Budget := autoProbeBudget{
		minOK:       phase1MinOK,
		graceWindow: autoPhase1GraceWindow,
		hardTimeout: autoPhase1HardTimeout,
	}
	if hasCascade {
		cascadeMinOK := autoCascadePhase1MinOK
		if probeableCount > 0 && probeableCount < cascadeMinOK {
			cascadeMinOK = (probeableCount + 1) / 2
			if cascadeMinOK < 1 {
				cascadeMinOK = 1
			}
		}
		phase1Budget.minOK = cascadeMinOK
		phase1Budget.graceWindow = autoCascadePhase1GraceWindow
		phase1Budget.softTimeout = autoCascadePhase1SoftTimeout
		phase1Budget.hardTimeout = autoCascadePhase1HardTimeout
	}

	// See autoPhaseContext: non-cascade groups split the budget 60/40 so phase 2
	// gets a guaranteed TLS-probe slice. Cascade groups reuse phase 1's full-path
	// HTTPS results in phase 2 (0ms), so they get the full caller deadline.
	var phase1Ctx context.Context
	var cancel1 context.CancelFunc
	if hasCascade {
		phase1Ctx, cancel1 = ctx, func() {}
	} else {
		phase1Ctx, cancel1 = autoPhaseContext(ctx, autoPhase1BudgetFraction)
	}
	defer cancel1()

	probeOrder := orderMembersForProbe(members, previousKey)

	tPhase1 := time.Now()
	fast := probeNodesWithBudget(phase1Ctx, probeOrder, DepthFast, nil, phase1Budget)
	diag.Phase1Dur = time.Since(tPhase1)
	fast = dropEmptyKeyResults(fast)
	diag.Phase1 = fast
	for _, r := range fast {
		nodeStats().RecordProbe(r.Key, r.RTTms, r.JitterMs, r.OK, r.Reason)
	}

	alive := make([]AutoProbeResult, 0, len(fast))
	for _, r := range fast {
		if r.OK {
			alive = append(alive, r)
		}
	}
	if len(alive) == 0 {
		return nil, diag
	}
	transportPenaltyByKey := make(map[string]float64, len(members))
	for _, m := range members {
		transportPenaltyByKey[AutoNodeKey(m)] = transportScorePenalty(m)
	}
	sort.SliceStable(alive, func(i, j int) bool {
		return effectiveRTTms(alive[i])+transportPenaltyByKey[alive[i].Key] <
			effectiveRTTms(alive[j])+transportPenaltyByKey[alive[j].Key]
	})

	shortlist := selectPhase2Shortlist(alive, byKey, previousKey)

	// Phase 2's budget is the remainder of the ORIGINAL deadline (fraction
	// 1.0 in autoPhaseContext resolves against ctx's own deadline, not
	// phase1Ctx's already-capped one) — not derived from how long phase 1
	// actually took, so an over-budget phase 1 does not also consume the
	// slice phase 2 was promised.
	phase2Ctx, cancel2 := autoPhaseContext(ctx, 1.0)
	defer cancel2()

	prior := make(map[string]AutoProbeResult, len(alive))
	for _, r := range alive {
		prior[r.Key] = r
	}
	phase2MinOK := 2
	if len(shortlist) < phase2MinOK {
		phase2MinOK = len(shortlist)
	}
	phase2Budget := autoProbeBudget{
		minOK:       phase2MinOK,
		graceWindow: autoPhase2GraceWindow,
		hardTimeout: autoPhase2HardTimeout,
	}

	tPhase2 := time.Now()
	full := probeNodesWithBudget(phase2Ctx, shortlist, DepthFull, prior, phase2Budget)
	diag.Phase2Dur = time.Since(tPhase2)
	full = dropEmptyKeyResults(full)
	diag.Phase2 = full
	for _, r := range full {
		if r.Stage == cascadeStage {
			continue
		}
		nodeStats().RecordProbe(r.Key, r.RTTms, r.JitterMs, r.OK, r.Reason)
	}
	scored := make([]AutoProbeResult, 0, len(full))
	for _, r := range full {
		if r.OK {
			scored = append(scored, r)
		}
	}
	if len(scored) == 0 {
		if phase2Ctx.Err() != nil {
			fallback := alivePhase1Candidates(alive, byKey)
			storeAutoSweepCache(cacheKey, fallback, diag)
			return fallback, diag
		}
		return nil, diag
	}
	now := time.Now()
	weights := detectClassWeights(members, fast)
	classByKey := make(map[string]string, len(members))
	for _, m := range members {
		classByKey[AutoNodeKey(m)] = nodeClass(m)
	}
	type rankedCandidate struct {
		result AutoProbeResult
		score  float64
	}
	ranked := make([]rankedCandidate, len(scored))
	for i, r := range scored {
		ranked[i] = rankedCandidate{
			result: r,
			score:  scoreNode(r, nodeStats().Get(r.Key), r.Key == previousKey, weights[classByKey[r.Key]], now) + transportPenaltyByKey[r.Key],
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score < ranked[j].score })

	out := make([]config.ProxyEntry, 0, AutoMaxCandidates)
	for _, r := range ranked {
		if len(out) >= AutoMaxCandidates {
			break
		}
		out = append(out, byKey[r.result.Key])
	}
	storeAutoSweepCache(cacheKey, out, diag)
	return out, diag
}

const autoXHTTPPacketUpPenalty = 25.0

// transportScorePenalty adds a modest latency penalty for XHTTP nodes running
// in packet-up / auto mode (HTTP/2 POST batching on uplink), so true streaming
// transports like gRPC or stream-one/stream-up win ties without disqualifying
// XHTTP when faster or when other transports are unreachable.
func transportScorePenalty(e config.ProxyEntry) float64 {
	if len(e.Extra) == 0 {
		return 0
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(e.Extra, &extra); err != nil {
		return 0
	}
	network := strings.ToLower(strings.TrimSpace(getStringField(extra, "network", "")))
	if network != "xhttp" && network != "splithttp" {
		return 0
	}
	mode := xhttpModeFromExtra(extra)
	if mode == "stream-one" || mode == "stream-up" {
		return 0
	}
	return autoXHTTPPacketUpPenalty
}

func isUDPAutoTransport(e config.ProxyEntry) bool {
	switch strings.ToUpper(strings.TrimSpace(e.Type)) {
	case "HYSTERIA2", "WIREGUARD", "AMNEZIAWG":
		return true
	default:
		return false
	}
}

// selectPhase2Shortlist picks up to autoShortlistSize candidates from alive
// (plus previousKey if outside the top N) while reserving the final shortlist
// seat for the best reachable UDP-transport candidate when TCP SYN probes would
// otherwise fill all five seats.
func selectPhase2Shortlist(alive []AutoProbeResult, byKey map[string]config.ProxyEntry, previousKey string) []config.ProxyEntry {
	shortlist := make([]config.ProxyEntry, 0, autoShortlistSize+1)
	seen := make(map[string]bool, autoShortlistSize+1)
	hasUDP := false
	for _, r := range alive {
		if len(shortlist) >= autoShortlistSize {
			break
		}
		entry := byKey[r.Key]
		if isUDPAutoTransport(entry) {
			hasUDP = true
		}
		shortlist = append(shortlist, entry)
		seen[r.Key] = true
	}
	if !hasUDP && len(shortlist) == autoShortlistSize {
		for _, r := range alive[autoShortlistSize:] {
			entry := byKey[r.Key]
			if isUDPAutoTransport(entry) {
				delete(seen, AutoNodeKey(shortlist[autoShortlistSize-1]))
				shortlist[autoShortlistSize-1] = entry
				seen[r.Key] = true
				break
			}
		}
	}
	if previousKey != "" && !seen[previousKey] {
		for _, r := range alive {
			if r.Key == previousKey {
				shortlist = append(shortlist, byKey[previousKey])
				break
			}
		}
	}
	return shortlist
}
