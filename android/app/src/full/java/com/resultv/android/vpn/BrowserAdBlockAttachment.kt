package com.resultv.android.vpn

import android.content.Context
import android.os.Build
import android.util.Log
import com.resultv.android.R
import java.util.concurrent.Executor
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

private const val TAG = "ResultV/BrowserAdBlock"

/**
 * Браузерный ad-block (MITM): подъём локального прокси, самотест CA и
 * сторож живости.
 *
 * Вынесен из `ResultVpnService` в пару `src/full` / `src/play` ради ресурсов.
 * Строки, описывающие перехват TLS, лежат в `src/full/res` и в play-APK не
 * попадают — значит и упоминать их может только код, который туда не едет.
 * Go-слой в play уже без этой функции (тег `no_mitm`), так что заглушка
 * ничего не ломает.
 *
 * Сервис отдаёт сюда ровно то, что нужно, а не себя целиком: [reloadConfig]
 * пересобирает конфиг активного профиля (или возвращает null, когда профиля
 * нет), [worker] — та же однопоточная очередь, за которой стоят коннект и
 * reload-ы, [scope] — время жизни сервиса.
 */
class BrowserAdBlockAttachment(
    private val context: Context,
    private val worker: Executor,
    private val scope: CoroutineScope,
    private val reloadConfig: () -> String?,
) {

    @Volatile private var watchdog: FilterProxyWatchdog? = null
    @Volatile private var attachJob: Job? = null

    companion object {
        fun prewarmIfEnabled(context: Context, scope: CoroutineScope) {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return
            if (!SettingsRepository.state.value.browserAdBlock) return
            val dataDir = context.filesDir.absolutePath
            scope.launch(Dispatchers.IO) {
                runCatching { mobile.Mobile.prewarmFilterProxy(dataDir) }
                    .onFailure { Log.w(TAG, "filter proxy prewarm failed", it) }
            }
        }
    }

    /**
     * Прогревает движок и индексы фильтр-листов в фоне, чтобы к моменту
     * подключения [tryStartPreConnect] поднял MITM-прокси за миллисекунды
     * без повторной перезагрузки sing-box.
     */
    fun prewarmAsync() = prewarmIfEnabled(context, scope)

    /**
     * Быстрый путь подключения: если сертификат уже подтверждён как TRUSTED и
     * индексы фильтров прогреты в памяти, поднимаем MITM-прокси ДО старта
     * sing-box (~5 мс — только bind 127.0.0.1:8130) и сразу ставим
     * `filterProxyRunning = true`. Тогда первый же `openTun()` применяет
     * `setHttpProxy`, и дорогой повторный `BoxModule.reload()` вообще не нужен.
     */
    fun tryStartPreConnect(): Boolean {
        BoxModule.filterProxyRunning = false
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return false
        val settings = SettingsRepository.state.value
        if (!settings.browserAdBlock) return false
        if (settings.certTrustState != CertTrustState.TRUSTED) return false
        val dataDir = context.filesDir.absolutePath
        return try {
            if (!mobile.Mobile.isFilterProxyWarm(dataDir)) return false
            val t0 = System.currentTimeMillis()
            mobile.Mobile.startFilterProxy(dataDir, BROWSER_ADBLOCK_PORT.toLong())
            BoxModule.filterProxyRunning = true
            Log.i(TAG, "fast pre-connect MITM started in ${System.currentTimeMillis() - t0}ms")
            true
        } catch (t: Throwable) {
            BoxModule.filterProxyRunning = false
            runCatching { mobile.Mobile.stopFilterProxy() }
            Log.w(TAG, "fast pre-connect MITM start failed; falling back to post-connect attach", t)
            false
        }
    }

    /**
     * Вызывается после успешного `BoxModule.start()`, когда сработал
     * [tryStartPreConnect]: запускает сторожа и в фоне (вне `worker`)
     * перепроверяет доверие к CA. Если пользователь удалил сертификат в
     * настройках Android, аккуратно снимает `setHttpProxy` через reload.
     */
    fun verifyPreConnected() {
        val dataDir = context.filesDir.absolutePath
        watchdog?.stop()
        watchdog = FilterProxyWatchdog(dataDir) { onUnhealthy() }.also { it.start() }

        attachJob?.cancel()
        attachJob = scope.launch(Dispatchers.IO) {
            if (!BoxModule.isRunning || !BoxModule.filterProxyRunning) return@launch
            val verdict = CertSelfTest.run(BROWSER_ADBLOCK_PORT)
            if (!BoxModule.isRunning || !BoxModule.filterProxyRunning) return@launch
            if (verdict == CertSelfTest.Result.CERT_UNTRUSTED) {
                Log.w(TAG, "pre-connected CA self-test failed (CERT_UNTRUSTED) — detaching")
                stopWatchdog()
                BoxModule.filterProxyRunning = false
                runCatching { mobile.Mobile.stopFilterProxy() }
                SettingsRepository.setCertTrustState(CertTrustState.UNTRUSTED)
                SettingsRepository.setBrowserAdBlock(false)
                AppLog.warning(context.getString(R.string.log_browser_adblock_cert_untrusted))
                val cfg = reloadConfig() ?: return@launch
                worker.execute {
                    if (BoxModule.isRunning) BoxModule.reload(cfg)
                }
            }
        }
    }

    /**
     * Запасной путь (первое подключение с неподтверждённым CA или ещё не
     * прогретыми фильтрами): поднимает MITM и гоняет самотест на `Dispatchers.IO`
     * (НЕ занимая однопоточный `worker`, чтобы отключение и смена сервера
     * никогда не стояли в очереди за парсингом фильтров или сетевым таймаутом).
     * На `worker` ставится только быстрый `BoxModule.reload(cfg)` после успеха.
     */
    fun attach(attemptsDone: Int = 0) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return
        if (!SettingsRepository.state.value.browserAdBlock) return
        attachJob?.cancel()
        attachJob = scope.launch(Dispatchers.IO) {
            if (!BoxModule.isRunning) return@launch
            val verdict = start()
            if (!BoxModule.isRunning) {
                BoxModule.filterProxyRunning = false
                runCatching { mobile.Mobile.stopFilterProxy() }
                return@launch
            }
            if (BoxModule.filterProxyRunning) {
                val cfg = reloadConfig() ?: return@launch
                worker.execute {
                    if (BoxModule.isRunning && BoxModule.filterProxyRunning) {
                        BoxModule.reload(cfg)
                    }
                }
                return@launch
            }
            if (verdict != CertSelfTest.Result.INCONCLUSIVE) return@launch
            val attempts = attemptsDone + 1
            val retryIn = certSelfTestRetryDelayMs(attempts)
            if (retryIn == null) {
                AppLog.warning(context.getString(R.string.log_browser_adblock_selftest_inconclusive))
                return@launch
            }
            Log.i(TAG, "CA self-test inconclusive (attempt $attempts) - retrying in ${retryIn}ms")
            delay(retryIn)
            if (!BoxModule.isRunning) return@launch
            attach(attempts)
        }
    }

    private fun start(): CertSelfTest.Result? {
        BoxModule.filterProxyRunning = false
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return null
        if (!SettingsRepository.state.value.browserAdBlock) return null
        val dataDir = context.filesDir.absolutePath
        try {
            mobile.Mobile.startFilterProxy(dataDir, BROWSER_ADBLOCK_PORT.toLong())
            val verdict = CertSelfTest.run(BROWSER_ADBLOCK_PORT)
            when (verdict) {
                CertSelfTest.Result.PASS -> {
                    BoxModule.filterProxyRunning = true
                    SettingsRepository.setCertTrustState(CertTrustState.TRUSTED)
                    watchdog?.stop()
                    watchdog = FilterProxyWatchdog(dataDir) { onUnhealthy() }.also { it.start() }
                }
                CertSelfTest.Result.CERT_UNTRUSTED -> {
                    mobile.Mobile.stopFilterProxy()
                    SettingsRepository.setCertTrustState(CertTrustState.UNTRUSTED)
                    SettingsRepository.setBrowserAdBlock(false)
                    AppLog.warning(context.getString(R.string.log_browser_adblock_cert_untrusted))
                }
                CertSelfTest.Result.INCONCLUSIVE -> {
                    mobile.Mobile.stopFilterProxy()
                }
            }
            return verdict
        } catch (t: Throwable) {
            BoxModule.filterProxyRunning = false
            try { mobile.Mobile.stopFilterProxy() } catch (_: Throwable) {}
            Log.w(TAG, "browser ad-block proxy failed to start; Chrome will use normal routing", t)
            AppLog.warning(
                R.string.log_adblock_proxy_start_failed,
                t.message ?: t.javaClass.simpleName,
                source = AppLog.resolve(R.string.log_source_adblock),
            )
            return null
        }
    }

    fun stopWatchdog() {
        attachJob?.cancel()
        attachJob = null
        watchdog?.stop()
        watchdog = null
    }

    private fun onUnhealthy() {
        BoxModule.filterProxyRunning = false
        SettingsRepository.setBrowserAdBlock(false)
        AppLog.warning(context.getString(R.string.log_browser_adblock_disabled))
        val cfg = reloadConfig() ?: return
        worker.execute {
            if (BoxModule.isRunning) BoxModule.reload(cfg)
        }
    }
}
