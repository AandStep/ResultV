package com.resultv.android.vpn

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.ParcelFileDescriptor
import android.util.Log
import com.resultv.android.MainActivity
import com.resultv.android.R
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.FlowPreview
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.debounce
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.withIndex
import kotlinx.coroutines.flow.launchIn
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import mobile.Mobile
import java.util.concurrent.Executors

private const val TAG = "ResultV/Service"
private const val CHANNEL_ID = "resultv_vpn"
private const val NOTIFICATION_ID = 1
// Distinct ID + channel for the revoke-prompt: the foreground status
// notification is torn down with stopForeground(REMOVE) before we post
// this one, so they must not share IDs.
private const val REVOKE_NOTIFICATION_ID = 2
private const val REVOKE_CHANNEL_ID = "resultv_vpn_revoke"

// Defensive bound on awaitSmartSeedInstall()'s wait — a LOCAL DISK op (asset
// read + SRS validate + JNI write), never a network timeout. This is NOT a
// revival of the removed CONNECT_LIST_WAIT_MS bug: that one wrapped a
// blocking network JNI fetch that a coroutine timeout could never actually
// cancel. A local disk op should finish in low milliseconds; this only
// guards against a pathological stall.
private const val SEED_INSTALL_WAIT_MS = 2000L

const val ACTION_START = "com.resultv.android.START"
const val ACTION_STOP = "com.resultv.android.STOP"
const val EXTRA_RECONNECT_AFTER_REVOKE = "reconnectAfterRevoke"
const val EXTRA_IS_RELOAD = "isReload"

/**
 * VpnService host. The actual sing-box engine runs inside libbox via
 * BoxModule. This service exists only so Android trusts us with
 * VpnService.Builder and so the engine can outlive the UI process.
 */
class ResultVpnService : VpnService() {

    companion object {
        private val reloadHandler = Handler(Looper.getMainLooper())
        @Volatile private var pendingReloadRunnable: Runnable? = null

        @Synchronized
        internal fun cancelPendingReload() {
            pendingReloadRunnable?.let { reloadHandler.removeCallbacks(it) }
            pendingReloadRunnable = null
        }

        @Synchronized
        internal fun schedulePendingReload(delayMs: Long, action: () -> Unit) {
            cancelPendingReload()
            val runnable = Runnable {
                synchronized(this) {
                    if (pendingReloadRunnable == null) return@Runnable
                    pendingReloadRunnable = null
                }
                action()
            }
            pendingReloadRunnable = runnable
            reloadHandler.postDelayed(runnable, delayMs)
        }
    }

    @Volatile var tunPfd: ParcelFileDescriptor? = null

    // When true, onDestroy is part of a reload cycle (stopSelf + scheduled
    // restart) and must NOT flip VpnState to Idle — UI should stay in
    // Connecting through the gap.
    @Volatile private var reloadInProgress = false

    // libbox start/stop is synchronous and blocks (DNS, REALITY handshake,
    // tun setup) — keep it off the main thread to avoid ANR on Connect.
    private val worker = Executors.newSingleThreadExecutor { r ->
        Thread(r, "ResultV-Box").apply { isDaemon = true }
    }

    // Lifetime-scoped coroutine for live config reloads.
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private var reloadWatcher: Job? = null
    @Volatile private var killSwitchWatchdog: KillSwitchWatchdog? = null

    // Браузерный ad-block живёт в паре src/full / src/play: в play его нет
    // ни в .so (тег no_mitm), ни в ресурсах. Отдаём туда только то, что нужно:
    // очередь, время жизни и пересборку конфига активного профиля.
    private val browserAdBlock by lazy {
        BrowserAdBlockAttachment(this, worker, scope) {
            ProfileRepository.state.value.active?.let { buildConfigForReload(it) }
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        // Always-on VPN starts the service directly via the
        // `android.net.VpnService` intent filter — no MainActivity is run,
        // so our repos won't have been touched yet. Ensure they're loaded
        // before we try to resolve the active profile / DNS preset.
        ensureReposReady()

        when (intent?.action) {
            ACTION_STOP -> {
                cancelPendingReload()
                disconnectSession()
                return START_NOT_STICKY
            }
            else -> {
                cancelPendingReload()
                // Need an active profile to connect. Cheap check up front so we
                // can promise foreground immediately, then build the config off
                // the main thread. Connect never blocks on a list download (see
                // the scope.launch below) — the config is ALWAYS rebuilt (never
                // passed in) because it can be too large for the ~1 MB Binder
                // limit.
                if (ProfileRepository.state.value.active == null) {
                    Log.e(TAG, "no active profile — stopping")
                    VpnState.set(VpnStatus.Idle)
                    stopSelf()
                    return START_NOT_STICKY
                }
                // A reload is an internal stop+start of a fresh service instance —
                // triggerReload already logged "Applying changes…"; suppress the
                // duplicate connect/connected pair. The flag rides on the restart
                // intent because the new instance can't see the old's fields.
                val isReload = intent?.getBooleanExtra(EXTRA_IS_RELOAD, false) ?: false
                VpnState.set(VpnStatus.Connecting)
                startForeground(NOTIFICATION_ID, buildNotification(VpnStatus.Connecting))
                if (!isReload) {
                    val serverName = ProfileRepository.state.value.active?.name ?: ""
                    AppLog.info(getString(R.string.log_connecting, serverName))
                }
                val connectedMsg = getString(R.string.log_connected)
                val connectStartedAt = System.currentTimeMillis()
                scope.launch {
                    // Connect NEVER waits on a list DOWNLOAD. The Smart
                    // rule-set is already on disk (bundled seed on a fresh
                    // install, or a previous download) and ad-block rule_sets
                    // are local-only, so the config we build below references
                    // local files.
                    //
                    // This used to be a bounded warm-up, but the bound was a
                    // lie: coroutine cancellation cannot interrupt the blocking
                    // JNI fetch it wrapped, so a fresh install waited out 7
                    // sequential downloads (5-13s). Refresh happens in the
                    // background and applies via scheduleListReadyReload().
                    //
                    // One LOCAL-DISK wait remains: awaitSmartSeedInstall()
                    // below. On the always-on cold-start path,
                    // ensureReposReady()'s SmartListRepository.init() call and
                    // this connect run in nearly the same call stack, so
                    // without it the config build can race the bundled-seed
                    // asset write and silently fall back to Global routing
                    // (every app in the tunnel) for that first connect.
                    if (!isReload) {
                        kickBackgroundListRefresh()
                        awaitSmartSeedInstall()
                    }
                    val listsReady = if (isReload) true else listsAlreadyOnDisk()
                    val tCfg = System.currentTimeMillis()
                    val active = ProfileRepository.state.value.active
                    val config = active?.let(::buildConfigFromActiveProfile)
                    coroutineContext.ensureActive()
                    val buildConfigMs = System.currentTimeMillis() - tCfg
                    Log.i(TAG, "connect timing: buildConfig=${buildConfigMs}ms, size=${config?.length ?: 0}")
                    if (active == null) {
                        Log.e(TAG, "no active profile — stopping")
                        withContext(Dispatchers.Main) { stopSelf() }
                        return@launch
                    }
                    worker.execute {
                        startWithConfig(
                            config = config,
                            active = active,
                            isReload = isReload,
                            connectedMsg = connectedMsg,
                            listsReady = listsReady,
                            connectStartedAt = connectStartedAt,
                        )
                    }
                }
                return START_STICKY
            }
        }
    }

    /**
     * Lazy init for the always-on VPN path. MainActivity normally initialises
     * these on startup, but the OS can launch this service standalone via
     * android.net.VpnService when the user enables "Always-on VPN" in
     * system settings.
     */
    private fun ensureReposReady() {
        AppLog.init(applicationContext)
        val app = applicationContext
        ProfileRepository.init(app)
        SubscriptionRepository.init(app)
        SettingsRepository.init(app)
        RoutingRulesRepository.init(app)
        RoutingProfileRepository.init(app)
        AppRoutingRepository.init(app)
        AppInventory.init(app)
        SmartListRepository.init(app)
        // Needed so listsAlreadyOnDisk / kickBackgroundListRefresh can see the
        // ad-block SRS cache on the always-on path too (MainActivity, which
        // normally inits it, never ran).
        AdBlockRepository.init(app)
        // Прогреваем индексы браузерного блокировщика заранее, чтобы при
        // подключении MITM-прокси поднимался сразу, без повторного reload.
        browserAdBlock.prewarmAsync()
        // Refresh underlying IPv6 reachability so reload/always-on configs pick
        // the effective IPv6 flag (see NetworkProbe / BuildOptionsBuilder).
        NetworkProbe.init(app)
        NetworkProbe.refreshAsync()
        // Node statistics back the AUTO ranking and must be on disk before any
        // connect can consult them.
        runCatching { mobile.Mobile.initAutoStats(filesDir.absolutePath) }
    }

    /**
     * Rebuild a sing-box config from whatever profile is currently active.
     *
     * AUTO profiles resolve to a specific member here — probing when nothing is
     * cached yet — and the answer is cached on AutoSelection. Both this method's
     * own AUTO branch and every reload call site read that cache through
     * [buildConfigForReload] rather than probing again, so the member connect
     * picked stays pinned until a genuine disconnect or a failover moves it.
     */
    private fun buildConfigFromActiveProfile(active: Profile): String? {
        warnAboutUnsupportedAwgKnobs(active)
        if (!active.supportsFailover) {
            AutoSelection.reset()
            return buildConfigForReload(active)
        }
        if (AutoSelection.currentFor(active) == null) {
            val member = AutoSelection.resolve(active, filesDir.absolutePath)
            if (member == null) {
                // Nothing reachable in the sweep. Fall back to the group head rather
                // than refusing to connect: a probe that saw nothing is not proof
                // the tunnel would not come up.
                Log.w(TAG, "AUTO/relay resolve returned no candidates — falling back to primary")
                return buildConfigForReload(active)
            }
            if (active.isAuto) {
                // rttMs is Go's "reachable but could not time it" sentinel (-1) when
                // rttKnown is false; formatting it as a number here is exactly the bug
                // this task fixes, so render a dash instead.
                val rttText = if (member.rttKnown) "${member.rttMs} ms" else "—"
                AppLog.info(getString(R.string.log_auto_selected, member.name, rttText))
            }
        }
        return buildConfigForReload(active)
    }

    /**
     * Build a config for [active], consulting the cached AUTO resolution but
     * NEVER triggering a new probe. Every reload call site (lists ready, kill
     * switch, browser ad-block attach, proxy-unhealthy) goes through this —
     * probing on a reload would mean any of those could silently move the user
     * onto a different node, including one the ranking may have just demoted.
     *
     * An AUTO profile with no cached member (e.g. after a process restart wiped
     * AutoSelection's in-memory state) falls back to the group head rather than
     * blocking the reload on a fresh probe sweep.
     *
     * panic defaults to the LIVE kill-switch state, not false: the callers
     * that reload off the connect path (scheduleListReadyReload and the
     * browser ad-block attachment, which reaches this through the
     * reloadConfig lambda) never pass panic explicitly, and if the kill
     * switch is engaged when one of them fires, a reload that silently
     * defaulted to panic=false would rebuild with route.final back to
     * "proxy" — traffic escaping through a proxy the watchdog already judged
     * dead — while VpnState.killSwitchEngaged stayed true, so the UI and
     * notification both kept claiming the kill switch was holding. Reading
     * the flow's current value here (evaluated fresh on every call, not once
     * at some earlier point) means a reload preserves panic unless a caller
     * deliberately overrides it.
     */
    private fun buildConfigForReload(active: Profile, panic: Boolean = VpnState.killSwitchEngaged.value): String? {
        if (active.supportsFailover) {
            AutoSelection.currentFor(active)?.let { member ->
                return BuildOptionsBuilder.buildConfigFromEntry(member.entryJson, filesDir.absolutePath, panic)
            }
        }
        return BuildOptionsBuilder.buildConfig(active, filesDir.absolutePath, panic)
    }

    /**
     * Start the engine on [config] and bring up everything that hangs off a live
     * tunnel. Runs on the worker thread.
     *
     * Extracted from onStartCommand so the AUTO failover path can re-enter it
     * with the next candidate's config without duplicating the success path.
     */
    private fun startWithConfig(
        config: String?,
        active: Profile,
        isReload: Boolean,
        connectedMsg: String,
        listsReady: Boolean,
        connectStartedAt: Long = System.currentTimeMillis(),
    ) {
        if (VpnState.status.value !is VpnStatus.Connecting) return
        val t0 = System.currentTimeMillis()
        var preAttachedBrowserAdBlock = false
        try {
            check(!config.isNullOrEmpty()) { getString(R.string.log_build_failed) }
            // Если CA уже доверен и фильтры прогреты, поднимаем MITM-прокси
            // до старта движка (~5 мс) — тогда openTun() сразу выставит
            // setHttpProxy и не придётся перезагружать sing-box второй раз.
            val tMitm = System.currentTimeMillis()
            preAttachedBrowserAdBlock = browserAdBlock.tryStartPreConnect()
            val mitmMs = System.currentTimeMillis() - tMitm
            // Реле адаптивного Smart поднимается ДО движка: конфиг уже
            // содержит аутбаунд, который в него смотрит, и первый же
            // незнакомый хост пошёл бы в никуда.
            startAdaptiveSmartIfEnabled()
            val tBox = System.currentTimeMillis()
            BoxModule.start(this@ResultVpnService, config)
            val boxMs = System.currentTimeMillis() - tBox
            if (ProfileRepository.state.value.active == null) {
                Handler(Looper.getMainLooper()).post { disconnectSession() }
                return
            }
            val connectedAt = System.currentTimeMillis()
            // Real end-to-end success — the strongest signal the node ranking
            // gets, and the one that outweighs any amount of probe latency.
            AutoSelection.recordOutcome(ok = true)
            val totalMs = connectedAt - connectStartedAt
            Log.i(
                TAG,
                "connect timing: total=${totalMs}ms, worker=${connectedAt - t0}ms " +
                    "(mitm=${mitmMs}ms, BoxModule.start=${boxMs}ms, preAttachedAdBlock=$preAttachedBrowserAdBlock)",
            )
            val connected = VpnStatus.Connected(connectedAt)
            VpnState.set(connected)
            if (!isReload) {
                AppLog.success(connectedMsg)
                AppLog.info(
                    R.string.log_connect_timing,
                    totalMs,
                    source = AppLog.resolve(R.string.log_source_proxy),
                )
            }
            renotify(buildNotification(connected))
            startReloadWatcher(active)
            startKillSwitchWatchdog()
            // Subscribe to libbox status stream so HomeScreen's traffic cards
            // show real uplink/downlink.
            TrafficWatcher.start()
            // Structured per-host [CONN] lines (domain -> ip:port).
            ConnectionWatcher.start()
            // Attach browser ad-block (or verify already-attached proxy off-worker).
            if (preAttachedBrowserAdBlock) {
                browserAdBlock.verifyPreConnected()
            } else {
                browserAdBlock.attach()
            }
            // Fallback: connected before the lists finished warming.
            if (!listsReady) scheduleListReadyReload()
        } catch (t: Throwable) {
            if (preAttachedBrowserAdBlock) {
                BoxModule.filterProxyRunning = false
                runCatching { mobile.Mobile.stopFilterProxy() }
            }
            Log.e(TAG, "VPN startup failed", t)
            val msg = t.message ?: t.javaClass.simpleName
            if (active.isAuto) {
                AutoSelection.recordOutcome(ok = false, reason = "connect_failed")
            }
            // AUTO / dual-relay: a dead member is a reason to move, not to stop —
            // the group/pair still has another endpoint. advance() returns null once
            // the ranked list is exhausted, which is a real connect failure.
            val next = if (active.supportsFailover) AutoSelection.advance() else null
            if (next != null) {
                AppLog.warning(getString(R.string.log_auto_failover, next.name))
                worker.execute {
                    val retry = BuildOptionsBuilder.buildConfigFromEntry(next.entryJson, filesDir.absolutePath)
                    startWithConfig(retry, active, isReload, connectedMsg, listsReady, connectStartedAt)
                }
                return
            }
            VpnState.set(VpnStatus.Error(msg))
            AppLog.error(getString(R.string.log_conn_failed, msg))
            closeTun()
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    /**
     * Поднять реле адаптивного Smart, если тумблер включён.
     *
     * Срыв не фатален и не отменяет подключение: движок в этом случае просто
     * не научится ничему новому. Но молчать нельзя — иначе «фича включена, а
     * ничего не происходит» будет выглядеть как поломка маршрутизации.
     */
    private fun startAdaptiveSmartIfEnabled() {
        val settings = SettingsRepository.state.value
        if (!settings.adaptiveSmart) {
            mobile.Mobile.stopAdaptiveSmart()
            return
        }
        try {
            mobile.Mobile.startAdaptiveSmart(
                filesDir.absolutePath,
                settings.adaptiveSmartMemoryOnly,
            )
            Log.i(TAG, "adaptive smart relay started")
        } catch (t: Throwable) {
            Log.w(TAG, "adaptive smart relay failed", t)
            AppLog.warning(
                R.string.log_adaptive_smart_failed,
                t.message ?: t.javaClass.simpleName,
                source = AppLog.resolve(R.string.log_source_proxy),
            )
        }
    }

    /**
     * Tell the user when a profile asks for AmneziaWG obfuscation the engine
     * has to drop (J1-J3 / Itime — the bundled wireguard-go implements none of
     * them). The engine strips them so the endpoint still starts; without this
     * line the user would just get a weaker tunnel, or an unexplained handshake
     * timeout if the server actually requires them.
     */
    private fun warnAboutUnsupportedAwgKnobs(active: Profile) {
        // Profiles carry either a parsed entry (subscription imports) or only a
        // share URI (.conf / manual / link imports) — the AWG configs users
        // paste are usually the latter, so resolve the URI form too.
        val dropped = runCatching {
            val entry = active.entryJson.ifBlank {
                if (active.uri.isBlank()) return
                mobile.Mobile.parseProxyURI(active.uri)
            }
            mobile.Mobile.unsupportedAWGKnobs(entry)
        }.getOrDefault("")
        if (dropped.isNotBlank()) {
            AppLog.warning(R.string.log_awg_knobs_dropped, dropped, source = EngineLog.ENGINE)
        }
    }

    /**
     * Await the bundled Smart-seed install kicked off by
     * SmartListRepository.init(), but only when Smart mode needs it. LOCAL
     * DISK ONLY — an asset read, an SRS validation, and a JNI write, never a
     * network call — so this is NOT a revival of the removed
     * CONNECT_LIST_WAIT_MS bug (that one wrapped a blocking NETWORK fetch
     * that a coroutine timeout could never actually cancel; this one bounds
     * a local disk op that should finish in low milliseconds and is expected
     * to already be done by the time a normal in-app connect reaches here).
     *
     * Needed for the always-on VPN cold start, where ensureReposReady()'s
     * SmartListRepository.init() call and this connect run in nearly the
     * same call stack: without waiting, buildConfigFromActiveProfile() can
     * race the seed write and the engine falls back to Global routing
     * (every app in the tunnel, unfiltered) for that first connect.
     * scheduleListReadyReload() would eventually self-heal it, but only
     * after a window where VPN-hostile apps were already tunneled.
     */
    private suspend fun awaitSmartSeedInstall() {
        if (RoutingRulesRepository.state.value.mode != RoutingMode.Smart) return
        withTimeoutOrNull(SEED_INSTALL_WAIT_MS) { SmartListRepository.awaitSeedInstall() }
    }

    /**
     * Whether the enabled lists are already usable from disk. Pure local checks
     * (a stat + an SRS validation) — no network, no blocking, microseconds.
     */
    private fun listsAlreadyOnDisk(): Boolean {
        val needAdBlock = SettingsRepository.state.value.adblock
        val needSmart = RoutingRulesRepository.state.value.mode == RoutingMode.Smart
        if (needAdBlock && !AdBlockRepository.state.value.hasLists) return false
        if (needSmart && !SmartListRepository.isReady()) return false
        return true
    }

    /**
     * Kick a TTL-respecting refresh of the enabled lists in the background. Never
     * awaited by the connect path — a fresh list applies via the reload in
     * [scheduleListReadyReload] (or simply on the next connect).
     */
    private fun kickBackgroundListRefresh() {
        if (SettingsRepository.state.value.adblock) AdBlockRepository.ensureLoadedAsync()
        if (RoutingRulesRepository.state.value.mode == RoutingMode.Smart) {
            SmartListRepository.ensureLoadedAsync()
        }
    }

    /**
     * Fallback for a connect that came up before a background list refresh
     * finished. Waits (without a deadline) for whatever [kickBackgroundListRefresh]
     * kicked off, then rebuilds the config and reloads in place so ad-block +
     * the full smart list activate — no user reconnect. Reloads at most once,
     * and only if a list actually became available. The existing reloadWatcher
     * does not observe the list repos, so this cannot double-fire with it.
     */
    private fun scheduleListReadyReload() {
        scope.launch {
            val ab = if (SettingsRepository.state.value.adblock) AdBlockRepository.ensureLoaded() else null
            val sl = if (RoutingRulesRepository.state.value.mode == RoutingMode.Smart) {
                SmartListRepository.ensureLoaded()
            } else null
            val gotAdBlock = ab?.hasLists == true
            val gotSmart = sl != null && sl.ready && sl.source != "builtin"
            if (!BoxModule.isRunning || (!gotAdBlock && !gotSmart)) return@launch
            val active = ProfileRepository.state.value.active ?: return@launch
            val cfg = buildConfigForReload(active) ?: return@launch
            Log.i(TAG, "lists ready post-connect — reloading (adblock=$gotAdBlock smart=$gotSmart)")
            worker.execute { BoxModule.reload(cfg) }
        }
    }

    override fun onRevoke() {
        cancelPendingReload()
        // OS-initiated revoke: another VPN app took over, or the user
        // toggled VPN off in system settings. We MUST stop the tunnel
        // (the OS already pulled the fd out from under us), but instead
        // of disappearing silently, post a Reconnect prompt so the user
        // can re-establish — addresses the Phase-3 plan tail.
        Log.i(TAG, "VPN permission revoked")
        AppLog.warning(getString(R.string.log_revoked), getString(R.string.log_source_system))
        // Same reasoning as ACTION_STOP: the session is over, so the next
        // connect should re-probe rather than resume this one's ranking.
        AutoSelection.reset()
        reloadWatcher?.cancel(); reloadWatcher = null
        stopKillSwitchWatchdog()
        // Stop the proxy watchdog BEFORE tearing the engine down — otherwise it
        // can see the dying proxy as "unhealthy" mid-revoke and trigger an
        // in-place reload against a VPN the OS has already pulled.
        browserAdBlock.stopWatchdog()
        TrafficWatcher.stop()
        ConnectionWatcher.stop()
        closeTun()
        VpnState.set(VpnStatus.Idle)
        stopForeground(STOP_FOREGROUND_REMOVE)
        worker.execute {
            BoxModule.filterProxyRunning = false
            // Same order as ACTION_STOP: box first (drops the tun + its
            // setHttpProxy), then the MITM proxy.
            BoxModule.stop()
            mobile.Mobile.stopAdaptiveSmart()
            mobile.Mobile.stopFilterProxy()
        }
        postReconnectPromptNotification()
        stopSelf()
    }

    override fun onDestroy() {
        reloadWatcher?.cancel(); reloadWatcher = null
        stopKillSwitchWatchdog()
        browserAdBlock.stopWatchdog()
        TrafficWatcher.stop()
        ConnectionWatcher.stop()
        scope.cancel()
        closeTun()
        if (!reloadInProgress) {
            VpnState.set(VpnStatus.Idle)
            // Only a genuine teardown, not a reload-driven restart (this same
            // onDestroy also runs mid-triggerReload, where the whole point is
            // that the next instance picks the cached member back up).
            AutoSelection.reset()
        }
        worker.execute {
            BoxModule.filterProxyRunning = false
            // Box first — see the ACTION_STOP comment: closing the box drops
            // the tun (and its setHttpProxy) before the MITM proxy goes away.
            BoxModule.stop()
            // Реле переживает перезагрузку намеренно, в отличие от движка.
            // triggerReload доходит сюда через stopSelf(), и при включённом
            // подтумблере «только в памяти» остановка стёрла бы всё выученное
            // — а перезагрузку дёргают готовность списков и кил-свитч, то есть
            // на нестабильной сети она частая. Новый экземпляр всё равно зовёт
            // startAdaptiveSmart, и тот идемпотентен; а если человек выключил
            // тумблер, startAdaptiveSmartIfEnabled погасит реле сам.
            if (!reloadInProgress) {
                mobile.Mobile.stopAdaptiveSmart()
            }
            mobile.Mobile.stopFilterProxy()
        }
        worker.shutdown()
        super.onDestroy()
    }

    /**
     * Watch routing-rule + per-app-routing + active-profile state and ask
     * libbox to swap the running config in-place when anything changes.
     * Ignore the first emission when it still describes the started profile.
     *
     * Debounce coalesces rapid edits — if the user types several domain
     * patterns in quick succession we rebuild once, not once per keystroke.
     */
    @OptIn(FlowPreview::class)
    private fun startReloadWatcher(started: Profile) {
        val startedRevision = started.connectionRevision()
        reloadWatcher?.cancel()
        reloadWatcher = scope.launch {
            combine(
                RoutingRulesRepository.state,
                AppRoutingRepository.state,
                ProfileRepository.state,
                SettingsRepository.state,
                RoutingProfileRepository.state,
                RoutingProfileRepository.compileGeneration,
                Socks5ExitRepository.profile,
            ) { values ->
                // combine на пять и более потоков отдаёт Array<*> без типов,
                // отсюда приведения.
                val rules = values[0] as RoutingRulesState
                val app = values[1] as AppModeRules
                val profiles = values[2] as ProfilesState
                val settings = values[3] as SettingsState
                val routing = values[4] as RoutingProfilesState
                val generation = values[5] as Int
                // Watch the selected server and its connection data.
                // From settings we only watch ad-block (it rebuilds the route
                // rules); other settings keep applying on reconnect.
                //
                // The routing profile contributes a KEY, not its whole state:
                // editing an INACTIVE profile must not tear down a live
                // connection. See routingReloadKey.
                profiles.active?.connectionRevision() to listOf(
                    rules.mode, rules.domains, app.forMode(rules.mode), settings.adblock, values[6],
                    routingReloadKey(rules.mode, routing.activeId, generation),
                )
            }
                .distinctUntilChanged()
                .withIndex()
                .filter { it.index > 0 || it.value.first != startedRevision }
                // Server switch should feel snappy (50ms coalesces accidental
                // double-taps without adding 300ms); keep 300ms for rule edits.
                .debounce { emitted ->
                    if (emitted.value.first != startedRevision) 50L else 300L
                }
                .onEach { triggerReload() }
                .launchIn(this)
        }
    }

    private fun startKillSwitchWatchdog() {
        if (!SettingsRepository.state.value.killSwitch) return
        killSwitchWatchdog?.stop()
        killSwitchWatchdog = KillSwitchWatchdog(
            onEngage = { reloadKillSwitch(panic = true) },
            onDisengage = { reloadKillSwitch(panic = false) },
        ).also { it.start() }
    }

    private fun stopKillSwitchWatchdog() {
        killSwitchWatchdog?.stop()
        killSwitchWatchdog = null
        VpnState.setKillSwitchEngaged(false)
    }

    /**
     * Engage/disengage via an IN-PLACE BoxModule.reload (keeps the tun up — no
     * leak window). MUST NOT use triggerReload, which closes the tun and
     * restarts the service.
     */
    private fun reloadKillSwitch(panic: Boolean) {
        val active = ProfileRepository.state.value.active ?: return
        val cfg = buildConfigForReload(active, panic = panic)
        if (cfg == null) {
            Log.w(TAG, "kill switch reload skipped — config build failed")
            AppLog.error(
                getString(R.string.log_ks_reload_build_failed),
                getString(R.string.log_source_killswitch),
            )
            return
        }
        // Resolve the localized log line before hopping to the worker (getString
        // needs the Context, which is cleaner to touch on the calling thread).
        val logMsg =
            if (panic) getString(R.string.log_killswitch_engaged)
            else getString(R.string.log_killswitch_released)
        worker.execute {
            BoxModule.reload(cfg)
            VpnState.setKillSwitchEngaged(panic)
            // Surface it in the in-app log — the user must see WHY traffic
            // stopped, not just that it did.
            if (panic) AppLog.warning(logMsg) else AppLog.success(logMsg)
            Log.i(TAG, "kill switch ${if (panic) "ENGAGED (block)" else "released (normal)"}")
            Handler(Looper.getMainLooper()).post {
                renotify(buildNotification(VpnState.status.value))
            }
        }
    }

    private fun disconnectSession() {
        Log.i(TAG, "received STOP")
        AppLog.info(getString(R.string.log_disconnecting))
        // A genuine user-initiated disconnect must not pin the next
        // connect to this session's ranking — re-rank from scratch.
        // Caching across an in-place RELOAD is the settled behaviour
        // (see buildConfigForReload); this is a real stop, not that.
        AutoSelection.reset()
        reloadWatcher?.cancel(); reloadWatcher = null
        stopKillSwitchWatchdog()
        browserAdBlock.stopWatchdog()
        TrafficWatcher.stop()
        ConnectionWatcher.stop()
        // Close the tun fd up front — this drops the system VPN
        // lock icon immediately. libbox.closeService() takes a
        // couple of seconds to drain connections, so push it to
        // the worker and let the user see Idle right away.
        closeTun()
        VpnState.set(VpnStatus.Idle)
        stopForeground(STOP_FOREGROUND_REMOVE)
        // Resolve the string before the service is torn down, then log
        // once the engine has actually drained on the worker thread.
        val disconnectedMsg = getString(R.string.log_disconnected)
        worker.execute {
            BoxModule.filterProxyRunning = false
            // Stop the box FIRST: closeService closes libbox's dup of
            // the tun fd, which is what actually drops the VPN network
            // (and its setHttpProxy) — our closeTun() above only closed
            // our own pfd. If the MITM close below is ever slow, the
            // browser must not be left on a dead proxy meanwhile.
            BoxModule.stop()
            mobile.Mobile.stopFilterProxy()
            AppLog.info(disconnectedMsg)
        }
        stopSelf()
    }

    private suspend fun triggerReload() {
        if (ProfileRepository.state.value.active == null) {
            withContext(Dispatchers.Main) { disconnectSession() }
            return
        }
        if (!BoxModule.isRunning) {
            Log.w(TAG, "reload skipped — no running server")
            return
        }

        // Any in-process restart of sing-box (libbox reload or stop/start in
        // the same service instance) leaves Android's VPN NetworkAgent in a
        // half-dead state — symptoms include "upload counts climb but
        // downloads never arrive". The only reliable approach is to mimic
        // what the user does manually: fully stop the VpnService, wait for
        // libbox's closeService to fully drain (it can take "a couple of
        // seconds"), give Android more time to tear down ConnectivityService
        // state, then start a brand-new service instance with the new config.
        Log.i(TAG, "triggerReload: full service restart for config change")
        AppLog.info(getString(R.string.log_reapplying), getString(R.string.log_source_system))

        reloadInProgress = true
        TrafficStats.reset()
        TrafficWatcher.stop()
        ConnectionWatcher.stop()
        reloadWatcher?.cancel(); reloadWatcher = null
        stopKillSwitchWatchdog()

        // Keep UI/notification in Connecting through the gap so the user
        // doesn't see a flash of Idle.
        VpnState.set(VpnStatus.Connecting)
        renotify(buildNotification(VpnStatus.Connecting))

        // Start warming the newly selected AUTO / dual-relay profile right now
        // on the process-scoped warmupScope so its probes overlap with
        // BoxModule.stop() and Android's VPN teardown delay instead of running
        // cold after the fresh service starts.
        val nextActive = ProfileRepository.state.value.active
        if (nextActive != null && nextActive.supportsFailover && AutoSelection.currentFor(nextActive) == null) {
            AutoSelection.warmupAsync(nextActive, filesDir.absolutePath)
        }

        val ctx = applicationContext
        // No config extra: the fresh service rebuilds it from the same persisted
        // state. Passing it here would hit the same Binder size limit as the
        // connect path did.
        val restartIntent = Intent(ctx, ResultVpnService::class.java).apply {
            action = ACTION_START
            putExtra(EXTRA_IS_RELOAD, true)
        }

        // Tear down on the worker so we can SYNCHRONOUSLY wait for libbox's
        // closeService to drain before scheduling the restart — otherwise
        // the new BoxModule.start can race the old sing-box's shutdown and
        // get a broken outbound (upload-only / no-download symptom).
        worker.execute {
            Log.i(TAG, "triggerReload: closing TUN + stopping libbox (sync)")
            closeTun()
            val t0 = System.currentTimeMillis()
            BoxModule.stop()
            Log.i(TAG, "triggerReload: BoxModule.stop took ${System.currentTimeMillis() - t0}ms")

            // Schedule the fresh start on the main looper so it survives
            // this service instance's onDestroy. ConnectivityService broadcasts
            // VPN DISCONNECTED ~180ms after closeTun (already while BoxModule.stop
            // drains for ~300-400ms), so 600ms past stop gives Android ~900-1000ms
            // total to tear down the old NetworkAgent without adding 1.5s of dead wait.
            schedulePendingReload(600) {
                Log.i(TAG, "triggerReload: dispatching ACTION_START to fresh service")
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    ctx.startForegroundService(restartIntent)
                } else {
                    ctx.startService(restartIntent)
                }
            }

            // Stop the current service on the main thread.
            Handler(Looper.getMainLooper()).post {
                stopForeground(STOP_FOREGROUND_REMOVE)
                stopSelf()
            }
        }
    }

    private fun closeTun() {
        val pfd = tunPfd ?: return
        tunPfd = null
        try {
            pfd.close()
        } catch (t: Throwable) {
            Log.w(TAG, "tun pfd close threw", t)
        }
    }

    private fun renotify(n: Notification) {
        getSystemService(NotificationManager::class.java).notify(NOTIFICATION_ID, n)
    }

    private fun postReconnectPromptNotification() {
        val nm = getSystemService(NotificationManager::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val ch = NotificationChannel(
                REVOKE_CHANNEL_ID,
                getString(R.string.vpn_revoke_channel_name),
                NotificationManager.IMPORTANCE_DEFAULT,
            )
            nm.createNotificationChannel(ch)
        }
        val reopen = PendingIntent.getActivity(
            this, 2,
            Intent(this, MainActivity::class.java).apply {
                action = Intent.ACTION_MAIN
                addCategory(Intent.CATEGORY_LAUNCHER)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
                putExtra(EXTRA_RECONNECT_AFTER_REVOKE, true)
            },
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val notification = Notification.Builder(this, REVOKE_CHANNEL_ID)
            .setContentTitle(getString(R.string.vpn_revoke_title))
            .setContentText(getString(R.string.vpn_revoke_text))
            .setSmallIcon(R.drawable.ic_notification)
            .setContentIntent(reopen)
            .setAutoCancel(true)
            .addAction(
                Notification.Action.Builder(
                    null, getString(R.string.vpn_revoke_action), reopen,
                ).build()
            )
            .build()
        nm.notify(REVOKE_NOTIFICATION_ID, notification)
    }

    private fun buildNotification(status: VpnStatus): Notification {
        val nm = getSystemService(NotificationManager::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val ch = NotificationChannel(
                CHANNEL_ID,
                getString(R.string.vpn_channel_name),
                NotificationManager.IMPORTANCE_LOW,
            )
            nm.createNotificationChannel(ch)
        }
        val openApp = PendingIntent.getActivity(
            this, 0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE,
        )
        val stopIntent = PendingIntent.getService(
            this, 1,
            Intent(this, ResultVpnService::class.java).apply { action = ACTION_STOP },
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val text = when (status) {
            VpnStatus.Connecting -> getString(R.string.vpn_status_connecting)
            is VpnStatus.Connected ->
                if (VpnState.killSwitchEngaged.value)
                    getString(R.string.vpn_status_killswitch)
                else getString(R.string.vpn_status_connected)
            VpnStatus.Idle -> getString(R.string.vpn_status_idle)
            is VpnStatus.Error -> getString(R.string.vpn_status_error, status.message)
        }
        return Notification.Builder(this, CHANNEL_ID)
            .setContentTitle(getString(R.string.app_name))
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentIntent(openApp)
            .setOngoing(true)
            .addAction(
                Notification.Action.Builder(
                    null, getString(R.string.vpn_action_disconnect), stopIntent,
                ).build()
            )
            .build()
    }
}
