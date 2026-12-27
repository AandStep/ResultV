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

// AutoMaxCandidates caps the ranked list handed to callers. Matches
// AUTO_MAX_ATTEMPTS in frontend/src/hooks/useDaemonControl.js so the backend
// and the frontend retry loop never disagree on how many nodes exist.
const AutoMaxCandidates = 5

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
	// autoUDPRelayFailPenalty demotes a node known not to carry UDP.
	//
	// Sized between the two extremes on purpose. Large enough to lose to any
	// node within a few hundred milliseconds — a node that cannot hold a
	// Discord call is genuinely worse, and the app already tells the user so
	// in words ("выберите другой узел"), which is absurd advice when the
	// machine is the one choosing. Far below autoConsecFailPenalty, because a
	// node that will not connect at all is worse still, and well below a
	// disqualification: most traffic never needs UDP, so a markedly faster
	// UDP-less node is allowed to win anyway.
	autoUDPRelayFailPenalty = 750.0
	// autoUDPRelayVerdictTTL bounds how long one UDP verdict keeps counting.
	//
	// A server's UDP policy is configuration, not weather, so the verdict
	// stays valid for days rather than minutes. It still has to expire: a
	// demoted node is a node we stop connecting to, and the verdict is only
	// ever refreshed BY connecting (startUDPRelayProbe runs post-connect), so
	// a permanent penalty would be self-sealing — the node could never prove
	// it had been fixed.
	autoUDPRelayVerdictTTL = 72 * time.Hour
	// autoThroughputRefKBps is the rate at which the throughput term stops
	// costing anything. Roughly 32 Mbit/s — fast enough for anything the app
	// is used for, so nodes above it are treated as equally good rather than
	// endlessly rewarded for headroom nobody will use.
	autoThroughputRefKBps = 4000.0
	// autoThroughputWeight is the most a slow node can be charged. Deliberately
	// smaller than the UDP penalty and far smaller than a connect failure: this
	// is a tie-breaker between nodes of similar latency, not a veto. At the
	// weight below, a node measured at 1 MB/s gives up 300 points to one at
	// 4 MB/s — enough to lose to a rival within a few hundred ms, not enough
	// to lose to one that is seconds away or failing.
	autoThroughputWeight = 400.0
	// autoThroughputTTL bounds how long one measurement counts. Shorter than
	// the UDP verdict by an order of magnitude, because throughput is weather,
	// not configuration: the same node measured at 6 PM and at noon is a
	// different node as far as this number is concerned.
	autoThroughputTTL = 24 * time.Hour
)

// autoSweepCacheTTL is how long a completed ranking stays fresh without
// triggering a background refresh.
// autoSweepCacheStaleTTL is how long a completed ranking can still be served
// immediately on click (stale-while-revalidate) while a background sweep
// refreshes it in parallel. Network changes and real connect failures still
// reset the cache outright via ResetAutoSweepCache.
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
	autoCascadePhase1MinOK       = 3
	autoCascadePhase1GraceWindow = 450 * time.Millisecond
	autoCascadePhase1SoftTimeout = 3500 * time.Millisecond
	autoCascadePhase1HardTimeout = 6500 * time.Millisecond
)

type autoSweepCacheEntry struct {
	at         time.Time
	candidates []config.ProxyEntry
	diag       AutoProbeDiagnostics
}

// autoSweepCache is a map, not a single slot: a user with more than one AUTO
// group alternately selected would otherwise produce two different keys that
// evict each other on every call, giving that user a 0% hit rate and defeating
// the point of this cache entirely.
var (
	autoSweepMu    sync.Mutex
	autoSweepCache = map[string]autoSweepCacheEntry{}
	// autoSweepInflight deduplicates concurrent sweeps of the same key — see
	// autoSweepFlight. Guarded by autoSweepMu, the same lock as the cache, so
	// "look in the cache, then join or start a sweep" is one atomic decision;
	// two locks here would reopen the very race this closes.
	autoSweepInflight = map[string]*autoSweepFlight{}
)

// autoSweepFlight is one sweep in progress. The tray and the frontend can ask
// for the same AUTO group at the same moment (a tray click while the UI's own
// resolve is still running), and both would miss the cache and run a full
// several-second sweep against the same nodes — precisely the duplicated work
// the cache exists to remove, doubled probe load on the provider included.
// Late callers wait on done and take the leader's result instead.
type autoSweepFlight struct {
	done       chan struct{}
	candidates []config.ProxyEntry
	diag       AutoProbeDiagnostics
}

// autoSweepCacheKey folds everything that could change the answer into one
// string: the group's membership, the node currently in use (it gets the
// tolerance head start, so it changes the order), and the physical bind address.
//
// The bind address folds most network changes into the key: roam to another
// Wi-Fi or drop to tethering and pickLANBindIPv4 eventually returns a
// different address, so the key changes and the next call re-sweeps instead
// of serving measurements from a link that no longer exists. This is NOT
// instantaneous, though — pickLANBindIPv4 is cachedPreferLANBindIPv4
// (ping_lan_bind.go), which memoizes the bind IP for up to lanBindCacheTTL
// (30s). That window is now bounded from the other side too: app.go wires
// InvalidateLANBindCache to the network monitor's interface-change event, so a
// roam normally drops the memoized address within one monitor tick rather than
// waiting out the TTL. Between the tick and the event this key can still
// compute the OLD bind address, on top of the up-to-90s autoSweepCacheTTL
// itself holds a ranking once cached.
// A real connect failure on the current pick busts the whole cache
// separately (see RecordConnectOutcome in nodestats.go), which is the other
// half of "stale measurements do not linger" — this key alone does not cover
// every staleness path, only the network-identity one.
func autoSweepCacheKey(members []config.ProxyEntry, previousKey string) string {
	keys := make([]string, 0, len(members))
	for _, m := range members {
		if isProbeableNode(m) {
			key := AutoNodeKey(m)
			if isCascadeEntry(m) {
				key = "cascade:" + key
			}
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	bind := "none"
	if ip, err := pickLANBindIPv4(); err == nil && ip != nil {
		bind = ip.String()
	}

	h := sha1.New()
	write := func(s string) { fmt.Fprintf(h, "%d:%s", len(s), s) }
	write(bind)
	write(previousKey)
	for _, k := range keys {
		write(k)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ResetAutoSweepCache drops every cached ranking, for every group. Tests use
// it for isolation between fixtures. Production calls it too now:
// RecordConnectOutcome (nodestats.go) calls it whenever a real connect fails,
// because a failed connect changes ConsecFails/LastFailAt — fields scoreNode
// weighs heavily — without changing anything in the cache key, so without
// this call a node that just failed to connect would keep its cached top
// rank for up to autoSweepCacheTTL.
func ResetAutoSweepCache() {
	autoSweepMu.Lock()
	autoSweepCache = map[string]autoSweepCacheEntry{}
	autoSweepMu.Unlock()
}

func lookupAutoSweepCache(key string) ([]config.ProxyEntry, AutoProbeDiagnostics, bool) {
	autoSweepMu.Lock()
	defer autoSweepMu.Unlock()
	out, diag, ok, _ := lookupAutoSweepCacheLocked(key)
	return out, diag, ok
}

// lookupAutoSweepCacheLocked is lookupAutoSweepCache with autoSweepMu already
// held. RankAutoCandidates needs the lookup and the singleflight decision that
// follows it to happen under one uninterrupted hold of the lock: releasing
// between them would let two callers both miss the cache and both elect
// themselves leader, which is the duplicate sweep autoSweepFlight prevents.
//
// stale is true when the entry is past autoSweepCacheTTL but still within
// autoSweepCacheStaleTTL: the caller can serve it immediately and kick off a
// single background refresh.
func lookupAutoSweepCacheLocked(key string) ([]config.ProxyEntry, AutoProbeDiagnostics, bool, bool) {
	entry, ok := autoSweepCache[key]
	if !ok || entry.at.IsZero() {
		return nil, AutoProbeDiagnostics{}, false, false
	}
	age := time.Since(entry.at)
	if age >= autoSweepCacheStaleTTL {
		return nil, AutoProbeDiagnostics{}, false, false
	}
	stale := age >= autoSweepCacheTTL
	// Copy candidates AND both diagnostic slices before handing them out.
	// app.go's ResolveAutoCandidates keeps the returned slice for the AUTO
	// group's lifetime (a.autoCandidates[head.ID] = ranked), and a second
	// call — a different group hitting a different map entry, or the same
	// group hit again — must get its own independent backing array, or two
	// unrelated owners (two cache hits, possibly for two different groups)
	// would share one array underneath both of them: a future in-place edit
	// through one owner's slice (or Task 9 sorting diag for a table) would
	// silently corrupt the other's data and the cache's own stored rows.
	out := cloneCandidates(entry.candidates)
	diag := cloneDiag(entry.diag)
	diag.FromCache = true
	// A cache hit measured nothing on THIS call — entry.diag's Phase1Dur/
	// Phase2Dur are wall-clock from whenever this key was originally swept, up
	// to autoSweepCacheStaleTTL stale. Carrying those numbers forward would
	// let any reader that does not check FromCache first (a future log line, a
	// diagnostics panel, a refactor that drops the branch) print a
	// long-stale duration as if it were this call's timing. Zeroing them here
	// means "unmeasured this call" is the only value a duration field can ever
	// hold on a cache hit, with no dependence on callers checking FromCache
	// first.
	diag.Phase1Dur = 0
	diag.Phase2Dur = 0
	return out, diag, true, stale
}

// cloneCandidates and cloneDiag hand every recipient of a shared result — a
// cache hit or a singleflight joiner — its own backing arrays. Two owners
// sharing one array would let an in-place edit through either of them (or a
// caller sorting diag for a table) silently corrupt the other's data and the
// stored rows both were copied from.
func cloneCandidates(in []config.ProxyEntry) []config.ProxyEntry {
	return append([]config.ProxyEntry(nil), in...)
}

func cloneDiag(in AutoProbeDiagnostics) AutoProbeDiagnostics {
	out := in
	out.Phase1 = append([]AutoProbeResult(nil), in.Phase1...)
	out.Phase2 = append([]AutoProbeResult(nil), in.Phase2...)
	if in.Scores != nil {
		out.Scores = make(map[string]float64, len(in.Scores))
		for k, v := range in.Scores {
			out.Scores[k] = v
		}
	}
	return out
}

func storeAutoSweepCache(key string, candidates []config.ProxyEntry, diag AutoProbeDiagnostics) {
	// A sweep that found nothing is not a fact worth keeping: "nobody answered"
	// is exactly the state the next click must re-check rather than inherit.
	if len(candidates) == 0 {
		return
	}
	now := time.Now()
	autoSweepMu.Lock()
	defer autoSweepMu.Unlock()
	// Prune expired entries on every store, not just this key's own slot: a
	// user who keeps toggling between AUTO groups (or refreshes a
	// subscription that changes group membership) would otherwise grow this
	// map without bound over a long session, since nothing else ever removes
	// a stale entry for a key that is no longer being asked for.
	for k, e := range autoSweepCache {
		if now.Sub(e.at) >= autoSweepCacheStaleTTL {
			delete(autoSweepCache, k)
		}
	}
	autoSweepCache[key] = autoSweepCacheEntry{
		at:         now,
		candidates: append([]config.ProxyEntry(nil), candidates...),
		diag:       diag,
	}
}

// scoreNode ranks a node; lower is better.
//
// Jitter is weighted double because a node that swings between 20ms and
// 120ms is worse to actually use than a steady 70ms one, even though its
// best sample looks better. Failure history dominates latency outright: no
// amount of speed makes a node that will not connect a good pick. classWeight
// comes from detectClassWeights and is 1.0 unless the phase-1 sweep shows
// plain-protocol nodes dying while obfuscated ones stay healthy.
//
// Beyond latency the score folds in the two properties a probe cannot see but
// the app has already measured on this node before: whether it relays UDP
// (Discord calls) and how fast it actually moved bytes. Both are recorded
// post-connect, so they only exist for nodes we have really used — which is
// exactly the history a "fastest handshake wins" ranking used to throw away.
func scoreNode(r AutoProbeResult, st NodeStat, isCurrent bool, classWeight float64, now time.Time) float64 {
	base := float64(r.RTTms) + 2*float64(r.JitterMs)
	score := base * classWeight

	fails := st.ConsecFails
	if fails > autoConsecFailCap {
		fails = autoConsecFailCap
	}
	score += autoConsecFailPenalty * float64(fails)

	if !st.LastFailAt.IsZero() && now.Sub(st.LastFailAt) < autoRecentFailWindow {
		score += autoRecentFailPenalty
	}
	// Only a FAIL verdict moves the score. An "ok" verdict earns no credit and
	// an absent one costs nothing, so a node nobody has measured competes on
	// equal terms with a node known to be fine — which is the honest default,
	// since the property is the exception rather than the rule.
	if st.UDPRelay == UDPRelayFail && !st.UDPRelayCheckedAt.IsZero() &&
		now.Sub(st.UDPRelayCheckedAt) < autoUDPRelayVerdictTTL {
		score += autoUDPRelayFailPenalty
	}
	// Throughput enters as a continuous term rather than a threshold: there is
	// no honest cut-off between "fast" and "slow", and a step would make two
	// nodes either side of it look far more different than they are. Nodes with
	// no measurement pay nothing, which keeps a never-used node competing on
	// equal terms instead of being locked out of ever being measured.
	if st.ThroughputKBps > 0 && !st.ThroughputAt.IsZero() &&
		now.Sub(st.ThroughputAt) < autoThroughputTTL {
		shortfall := 1 - st.ThroughputKBps/autoThroughputRefKBps
		if shortfall > 0 {
			score += autoThroughputWeight * shortfall
		}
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

// AutoProbeDiagnostics carries both probe phases back to the caller's
// diagnostic table. Phase1 is the wide, cheap sweep (TCP/UDP/QUIC connect,
// every member); Phase2 is the narrow, accurate one (TLS handshake with real
// SNI/ALPN, shortlist only) — the only phase that can see SNI-based
// blocking. A member phase 2 re-probed can look healthy in Phase1 and still
// be missing from the final `candidates`, so callers building a per-member
// table need both, not just Phase1, or that member silently shows as a
// healthy "NNms" row instead of the failure it actually is.
type AutoProbeDiagnostics struct {
	Phase1 []AutoProbeResult
	Phase2 []AutoProbeResult

	// FromCache marks a result served from the sweep cache rather than measured
	// on this call. Callers that log timings need to say so, or a 0ms sweep
	// reads as a broken measurement.
	FromCache bool

	// Phase1Dur and Phase2Dur are wall-clock for each sweep phase. Without them
	// there is no way to tell a tuned sweep from an untuned one in the field —
	// the connect timing line covers everything after the sweep, not the sweep
	// itself.
	Phase1Dur time.Duration
	Phase2Dur time.Duration

	// DegradedToPhase1 marks a ranking built from phase-1 data because phase 2
	// came back with nothing usable. The candidates are real and connectable —
	// they answered at the transport level — but they were never checked for
	// SNI blocking, so the caller must say so in the log instead of reporting
	// an ordinary successful pick.
	DegradedToPhase1 bool

	// Scores is the final score of every node that reached scoring, by node
	// key. Lower is better, and the numbers are only comparable within one
	// call — they carry the tolerance credit and class weights of that call.
	//
	// Exposed because the ordered candidate list answers "who is best" but not
	// "by how much", and the mid-session recheck needs the margin: switching an
	// AUTO group away from a live node tears down every open connection, so it
	// must happen on a decisive gap, not on the one-millisecond difference that
	// is enough to reorder a list.
	Scores map[string]float64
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
// stashed in package state: this function is called concurrently from
// independent callers (tray clicks each run on their own goroutine — see
// tray.go), and a shared package-level "last snapshot" would let one caller's
// diagnostic table silently show another caller's rows. Returning diag as an
// ordinary value ties it to the call that produced it, so there is nothing
// left to race.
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
		// Deliberately NOT gated on this caller's own ctx: the leader is
		// already probing these exact nodes and will finish within the sweep's
		// own timeouts, so waiting is bounded, and abandoning the wait here
		// would just start the duplicate sweep this branch exists to avoid.
		//
		// The durations handed back are the leader's, and they are honest for
		// this caller too: it really did wait that long for a measurement made
		// now. FromCache stays false for the same reason — nothing stale is
		// being served.
		return cloneCandidates(flight.candidates), cloneDiag(flight.diag)
	}
	flight := &autoSweepFlight{done: make(chan struct{})}
	autoSweepInflight[cacheKey] = flight
	autoSweepMu.Unlock()

	return executeAutoSweep(ctx, cacheKey, members, previousKey, flight)
}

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

func executeAutoSweep(ctx context.Context, cacheKey string, members []config.ProxyEntry, previousKey string, flight *autoSweepFlight) (candidates []config.ProxyEntry, diag AutoProbeDiagnostics) {
	defer func() {
		// Publish before waking the joiners: candidates/diag are the named
		// return values, already assigned by the time this deferred call runs,
		// and nothing reads flight's fields until done is closed.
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

	// Resolve once for the whole ranking, not once per phase. Beyond saving the
	// duplicate lookups, this is what makes the two phases comparable: a
	// round-robin DNS name can hand phase 2 a different backend than phase 1
	// measured, in which case the median TLS figure would describe a machine
	// other than the one DepthFast actually ranked.
	resolved := resolveProbeHosts(ctx, members)
	if resolved == nil {
		// Non-nil even when empty: nil is probeAutoNodesResolved's "no map was
		// supplied, resolve it yourself" signal, and a group of bare IP
		// literals would otherwise make each phase re-run a lookup pass that
		// has nothing to look up.
		resolved = map[string]string{}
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
		// Cascade probes spin up a temporary sing-box engine (gated by
		// pingEngineSem) and perform a warm HTTPS round-trip over two hops.
		// Three alive cascades are enough for connect + failover; softTimeout
		// cuts off dead waves once at least one cascade has answered, while
		// hardTimeout still leaves room for two waves so live nodes sitting in
		// wave 2 are not dropped on a cold start.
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

	probeOrder := orderMembersForProbe(members, previousKey)

	tPhase1 := time.Now()
	fast := probeNodesWithBudget(ctx, probeOrder, DepthFast, resolved, nil, phase1Budget)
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
	// Class weights and the node-class map are needed one phase earlier than
	// they used to be: the shortlist is now picked by score, and a score is not
	// a score without them.
	now := time.Now()
	weights := detectClassWeights(members, fast)
	classByKey := make(map[string]string, len(members))
	transportPenaltyByKey := make(map[string]float64, len(members))
	for _, m := range members {
		key := AutoNodeKey(m)
		classByKey[key] = nodeClass(m)
		transportPenaltyByKey[key] = transportScorePenalty(m)
	}

	// Snapshot the store before phase 2 writes its own verdicts into it.
	//
	// Two consumers. The shortlist scoring just below wants one consistent read
	// of a store other goroutines mutate, rather than O(n log n) re-reads from
	// inside a comparator (see the note on precomputed scores further down).
	//
	// And the degraded path at the end needs the pre-phase-2 values
	// specifically: RecordProbe stamps LastFailAt on a failed probe, and
	// scoreNode charges autoRecentFailPenalty (1500) for a fail inside the last
	// five minutes. So once phase 2 has failed the shortlist, scoring those
	// same nodes against the live store charges them for the very measurement
	// the degraded path exists to discount — and the ranking inverts, promoting
	// exactly the members that were too slow to be shortlisted in the first
	// place.
	statsBeforePhase2 := make(map[string]NodeStat, len(alive))
	for _, r := range alive {
		statsBeforePhase2[r.Key] = nodeStats().Get(r.Key)
	}

	// The shortlist is ranked by score, not by raw RTT.
	//
	// Sorting on latency alone meant a node's history — consecutive connect
	// failures, a failure minutes ago, no UDP relay — was consulted only at the
	// very end, on the five survivors. A node that reliably fails to connect
	// but answered one SYN in 10ms therefore took a shortlist seat away from a
	// dependable 100ms node, and the dependable one never even reached the
	// expensive check. Scoring here spends the five seats on the five nodes
	// most likely to actually work.
	phase1Score := make(map[string]float64, len(alive))
	for _, r := range alive {
		phase1Score[r.Key] = scoreNode(r, statsBeforePhase2[r.Key], r.Key == previousKey,
			weights[classByKey[r.Key]], now) + transportPenaltyByKey[r.Key]
	}
	sort.SliceStable(alive, func(i, j int) bool {
		return phase1Score[alive[i].Key] < phase1Score[alive[j].Key]
	})

	shortlist := selectPhase2Shortlist(alive, byKey, previousKey)

	tPhase2 := time.Now()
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
	full := probeNodesWithBudget(ctx, shortlist, DepthFull, resolved, prior, phase2Budget)
	diag.Phase2Dur = time.Since(tPhase2)
	full = dropEmptyKeyResults(full)
	diag.Phase2 = full
	for _, r := range full {
		// Non-TLS and cascade nodes reused their Phase 1 measurement directly
		// (already recorded in Phase 1). Only record freshly measured TLS rows.
		if r.Stage != "tls" {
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
	// Phase 2 is a refinement, not a veto. When it clears the whole shortlist
	// the ranking falls back to the phase-1 survivors rather than reporting an
	// empty group.
	//
	// This is the 2026-09-05 failure: phase 1 found 23 of 30 members alive,
	// phase 2 timed out on all five leaders, RankAutoCandidates returned nil,
	// and the caller fell back to the AUTO head — an entry with no address at
	// all, which the engine happily started as an http outbound with an empty
	// server. The user got "Подключено (AUTO)", a green button and a dead
	// tunnel. Five simultaneous TLS deaths behind twenty-three live sockets
	// says far more about the measurement than about the nodes, and even if
	// they really were SNI-blocked, handing the connect loop five reachable
	// candidates to try beats handing it nothing: a real connect either works
	// or fails honestly and gets recorded, which is a signal a probe cannot
	// produce.
	//
	// alive is already sorted by phase-1 RTT (above), and scoring below applies
	// the same failure-history and class weights to these rows as to phase-2
	// ones, so the fallback order is the best this call can know.
	if len(scored) == 0 {
		diag.DegradedToPhase1 = true
		scored = append(scored, alive...)
	}
	if len(scored) == 0 {
		return nil, diag
	}
	// Score every candidate exactly once, into a parallel slice, before sorting.
	// nodeStats() is a live store that other goroutines mutate concurrently —
	// tray clicks each run on their own goroutine (see tray.go), and
	// connectFromTray -> RecordConnectOutcome -> NodeStatStore.RecordConnect
	// writes the very ConsecFails/LastFailAt fields scoreNode reads, for the
	// same keys a concurrent ranking could be scoring. A comparator that called
	// nodeStats().Get(...) and scoreNode(...) inline would re-read that
	// mutating store up to O(n log n) times per sort, so two comparisons of the
	// same element could legally disagree mid-sort, producing a quietly
	// self-inconsistent order for one ranking cycle. Scoring once up front
	// against a single now snapshot removes that inconsistency and does N
	// mutex-guarded store lookups instead of N*logN.
	// Class weights come from the phase-1 sweep (the wide, cheap one) so a
	// handful of shortlist members never gets mistaken for the whole group's
	// health signal. Computed above, before the shortlist, and reused here —
	// never inside the comparator, which must stay a pure read of precomputed
	// values (see the comment above on why scores are precomputed at all).
	type rankedCandidate struct {
		result AutoProbeResult
		score  float64
	}
	ranked := make([]rankedCandidate, len(scored))
	diag.Scores = make(map[string]float64, len(scored))
	for i, r := range scored {
		st := nodeStats().Get(r.Key)
		if diag.DegradedToPhase1 {
			if before, ok := statsBeforePhase2[r.Key]; ok {
				st = before
			}
		}
		score := scoreNode(r, st, r.Key == previousKey, weights[classByKey[r.Key]], now) + transportPenaltyByKey[r.Key]
		ranked[i] = rankedCandidate{result: r, score: score}
		diag.Scores[r.Key] = score
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score < ranked[j].score })

	out := make([]config.ProxyEntry, 0, AutoMaxCandidates)
	for _, r := range ranked {
		if len(out) >= AutoMaxCandidates {
			break
		}
		out = append(out, byKey[r.result.Key])
	}
	// A degraded ranking is deliberately not cached. It is the lower-confidence
	// answer — phase 2 never confirmed these nodes — and the same rule that
	// keeps an empty sweep out of the cache applies: "phase 2 told us nothing"
	// is a state the next attempt must re-check, not inherit for 90 seconds.
	if !diag.DegradedToPhase1 {
		storeAutoSweepCache(cacheKey, out, diag)
	}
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
