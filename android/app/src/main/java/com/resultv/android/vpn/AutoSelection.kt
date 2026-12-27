package com.resultv.android.vpn

import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import mobile.Mobile
import org.json.JSONObject

private const val TAG = "ResultV/Auto"

/**
 * Which member of an AUTO group we are currently connected through, and which
 * ones to try next if it fails.
 *
 * The ranking itself lives in Go (`Mobile.resolveAutoCandidates`): it probes
 * every member, re-probes the shortlist through a real TLS handshake, and
 * scores on latency, jitter and recorded failure history. This object only
 * remembers the answer for the profile in use, hands out the next candidate on
 * a failed connect, and reports outcomes back so the ranking learns.
 *
 * Deliberately NOT a StateFlow: nothing recomposes on it, and the connect path
 * reads it from a worker thread.
 */
object AutoSelection {

    data class Candidate(
        val key: String,
        val name: String,
        val rttMs: Int,
        /**
         * False when rttMs is not a real measurement — Go's "reachable but
         * could not time it" sentinel, which used to reach the UI as a
         * misleading "-1 ms". Callers must check this before formatting rttMs.
         */
        val rttKnown: Boolean,
        /** Marshaled ProxyEntry, fed back to the Go config builder verbatim. */
        val entryJson: String,
    )

    /**
     * How many members a single connect may walk through before giving up.
     * Matches AutoMaxCandidates in internal/proxy/autoselect.go — Go never
     * returns more than this, and a bound here keeps a group of dead nodes from
     * turning one connect into a long retry storm.
     */
    private const val MAX_ATTEMPTS = 5

    private var profileId: String = ""
    private var profileEntryJson: String = ""
    private var ranked: List<Candidate> = emptyList()
    private var index: Int = 0

    // Process-scoped coroutine for background warmup so a reload's Service
    // onDestroy never cancels an in-flight AUTO/dual-relay probe that the
    // restarted Service is about to join via Go's singleflight cache.
    private val warmupScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    @Volatile private var warmupJob: Job? = null

    /** The member to connect through, or null when nothing has been resolved. */
    @Synchronized
    fun current(): Candidate? = ranked.getOrNull(index)

    /** A refreshed group can keep its ID and contain different members. */
    @Synchronized
    fun currentFor(profile: Profile): Candidate? =
        if (profile.id == profileId && profile.entryJson == profileEntryJson) current() else null

    /**
     * Move to the next-best member after a failed connect. Returns null when the
     * list is exhausted, which the caller treats as a real connect failure.
     */
    @Synchronized
    fun advance(): Candidate? {
        if (index + 1 >= minOf(ranked.size, MAX_ATTEMPTS)) return null
        index++
        return current()
    }

    @Synchronized
    fun reset() {
        profileId = ""
        profileEntryJson = ""
        ranked = emptyList()
        index = 0
    }

    /**
     * Probe [profile]'s members and cache the ranking. Blocking — call from the
     * connect worker, never the main thread.
     *
     * A resolve that comes back empty is not an error: the sweep may have been
     * cut short, or every member may be behind a probe-hostile path that still
     * carries traffic. The caller falls back to the group head.
     */
    fun resolve(profile: Profile, dataDir: String, timeoutMs: Int = 10_000): Candidate? {
        if (!profile.supportsFailover || profile.entryJson.isBlank()) return null
        val t0 = System.currentTimeMillis()
        val raw = try {
            // BoxModule.isRunning, not VpnState — VpnState.set(Connecting) fires
            // before this coroutine starts (ResultVpnService.kt), so the
            // UI-facing status flips "active" before a single probe has run.
            // Gating the keyed WireGuard handshake probe on that would close it
            // for every AUTO resolve, including the very first connect before
            // any tunnel exists. The engine's own running state is the fact
            // that actually matters: only a live libbox session can be knocked
            // over by a second handshake for the same peer.
            Mobile.resolveAutoCandidates(profile.entryJson, dataDir, timeoutMs.toLong(), BoxModule.isRunning)
        } catch (t: Throwable) {
            Log.w(TAG, "resolve failed for ${profile.name} (${System.currentTimeMillis() - t0}ms): ${t.message}")
            return null
        }
        val list = parseCandidates(raw)
        Log.i(TAG, "resolve ${profile.name}: ${System.currentTimeMillis() - t0}ms (candidates=${list.size})")
        synchronized(this) {
            profileId = profile.id
            profileEntryJson = profile.entryJson
            ranked = list
            index = 0
            return current()
        }
    }

    /**
     * Warm Go's AUTO / dual-relay probe cache for [profile] in the background
     * without mutating the currently active session's [ranked] list. Subsequent
     * [resolve] calls hit the warm cache in ~1ms or join the in-flight probe
     * via Go singleflight.
     */
    fun warmup(profile: Profile, dataDir: String, timeoutMs: Int = 10_000) {
        if (!profile.supportsFailover || profile.entryJson.isBlank()) return
        val t0 = System.currentTimeMillis()
        try {
            Mobile.initAutoStats(dataDir)
            Mobile.resolveAutoCandidates(profile.entryJson, dataDir, timeoutMs.toLong(), BoxModule.isRunning)
            Log.i(TAG, "warmup ${profile.name}: ${System.currentTimeMillis() - t0}ms")
        } catch (t: Throwable) {
            Log.w(TAG, "warmup failed for ${profile.name}: ${t.message}")
        }
    }

    /**
     * Fire-and-forget wrapper around [warmup] on a process-scoped IO dispatcher.
     * Cancels any superseded warmup job when the user selects another profile.
     */
    fun warmupAsync(profile: Profile, dataDir: String, timeoutMs: Int = 10_000) {
        if (!profile.supportsFailover || profile.entryJson.isBlank()) return
        warmupJob?.cancel()
        warmupJob = warmupScope.launch {
            warmup(profile, dataDir, timeoutMs)
        }
    }

    /** Report what a real connect attempt did, so the ranking learns from it. */
    fun recordOutcome(ok: Boolean, reason: String = "") {
        val key = current()?.key ?: return
        try {
            Mobile.recordAutoConnectOutcome(key, ok, reason)
        } catch (t: Throwable) {
            Log.w(TAG, "recording outcome failed: ${t.message}")
        }
    }

    /**
     * Parse the Go payload. Any malformation yields an empty list: a broken
     * ranking must degrade to "connect to the group head", never to a crash on
     * the connect path.
     */
    internal fun parseCandidates(json: String): List<Candidate> = try {
        val arr = JSONObject(json).optJSONArray("candidates")
        buildList {
            for (i in 0 until (arr?.length() ?: 0)) {
                val o = arr?.optJSONObject(i) ?: continue
                val key = o.optString("key")
                val entry = o.optJSONObject("entry") ?: continue
                if (key.isBlank()) continue
                add(
                    Candidate(
                        key = key,
                        name = o.optString("name"),
                        rttMs = o.optInt("rttMs"),
                        rttKnown = o.optBoolean("rttKnown"),
                        entryJson = entry.toString(),
                    )
                )
            }
        }
    } catch (t: Throwable) {
        emptyList()
    }

    /** Test seam: install a ranking without going through the JNI bindings. */
    @Synchronized
    internal fun installForTest(id: String, candidates: List<Candidate>) {
        profileId = id
        profileEntryJson = ""
        ranked = candidates
        index = 0
    }
}
