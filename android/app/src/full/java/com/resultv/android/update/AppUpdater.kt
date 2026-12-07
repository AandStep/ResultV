package com.resultv.android.update

import android.content.Context
import android.content.Intent
import android.os.Build
import android.provider.Settings
import android.util.Log
import androidx.core.content.FileProvider
import androidx.core.net.toUri
import com.resultv.android.BuildConfig
import com.resultv.android.vpn.VpnState
import com.resultv.android.vpn.VpnStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.net.ConnectException
import java.net.HttpURLConnection
import java.net.InetSocketAddress
import java.net.Proxy
import java.net.URL
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

private const val TAG = "ResultV/Updater"
private const val CONNECT_TIMEOUT_MS = 15_000
private const val API_READ_TIMEOUT_MS = 15_000
private const val DOWNLOAD_READ_TIMEOUT_MS = 30_000
private const val MAX_REDIRECTS = 5
private const val MAX_RESUME_ATTEMPTS = 5
private const val RESUME_DELAY_MS = 1_500L
private const val PROGRESS_EMIT_INTERVAL_MS = 100L
private const val UPDATES_CACHE_DIR = "updates"

/**
 * Жизненный цикл встроенных обновлений в `full`-сборке Android:
 * GitHub Releases (`android-v*`) → скачивание APK с прогрессом → проверка SHA-256 →
 * запуск системного установщика Android.
 *
 * Работает без `update.json` и чейнджлогов. Пока VPN подключён, трафик идёт
 * через локальный `update-in` инбаунд (`127.0.0.1:18133`), чтобы GitHub
 * оставался доступен даже при замедлении или блокировке у провайдера.
 */
object AppUpdater {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    private val _state = MutableStateFlow(
        AppUpdateState(currentVersion = BuildConfig.VERSION_NAME),
    )
    val state: StateFlow<AppUpdateState> = _state.asStateFlow()

    @Volatile private var appContext: Context? = null
    @Volatile private var checkJob: Job? = null
    @Volatile private var downloadJob: Job? = null
    private val activeConnection = AtomicReference<HttpURLConnection?>(null)
    private val reofferedAfterConnect = AtomicBoolean(false)

    fun init(context: Context) {
        val app = context.applicationContext
        if (appContext != null) return
        appContext = app
        scope.launch { cleanupUpdatesDir(app) }
    }

    /**
     * Проверяет GitHub Releases на наличие более свежей версии `android-v*`.
     * Ошибки сети при фоновой проверке молча логируются — уведомление просто
     * не показывается до следующей удачной проверки (например, после подключения VPN).
     */
    fun checkForUpdates(viaVpn: Boolean = false) {
        if (checkJob?.isActive == true) return
        checkJob = scope.launch {
            try {
                val body = fetchText(GITHUB_RELEASES_API_URL, viaVpn)
                val release = findLatestAndroidRelease(
                    releasesJson = body,
                    currentVersion = BuildConfig.VERSION_NAME,
                    supportedAbis = Build.SUPPORTED_ABIS?.toList().orEmpty(),
                )
                _state.update { cur ->
                    if (release == null) {
                        cur
                    } else {
                        val sameVersion = cur.availableRelease?.version == release.version
                        cur.copy(
                            availableRelease = release,
                            phase = if (sameVersion) cur.phase else UpdatePhase.Idle,
                        )
                    }
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                Log.w(TAG, "Update check failed (viaVpn=$viaVpn): ${t.message}")
            }
        }
    }

    /**
     * Повторяет поведение ПК-версии при подключении VPN:
     * - если начальная проверка не нашла релиз (GitHub был недоступен), проверяет снова через туннель;
     * - если пользователь закрыл предложение «Позже» до подключения, предлагает ещё один раз,
     *   поскольку теперь загрузка может пойти через VPN-узел.
     */
    fun onVpnConnected() {
        val cur = _state.value
        val release = cur.availableRelease
        if (release == null) {
            checkForUpdates(viaVpn = true)
            return
        }
        if (cur.dismissedVersion == release.version && reofferedAfterConnect.compareAndSet(false, true)) {
            _state.update { it.copy(dismissedVersion = "") }
        }
    }

    fun dismiss() {
        val cur = _state.value
        if (!cur.canClose) return
        val version = cur.availableRelease?.version ?: return
        _state.update {
            it.copy(
                dismissedVersion = version,
                phase = UpdatePhase.Idle,
            )
        }
    }

    fun startDownload(viaVpn: Boolean) {
        val ctx = appContext ?: return
        val release = _state.value.availableRelease ?: return
        val apk = release.apk ?: return
        if (downloadJob?.isActive == true) return

        downloadJob = scope.launch {
            var tempFile: File? = null
            try {
                _state.update {
                    it.copy(phase = UpdatePhase.Downloading(downloaded = 0L, total = apk.size.coerceAtLeast(0L), speedBps = 0.0))
                }
                val dir = updatesDir(ctx).apply { mkdirs() }
                cleanupUpdatesDir(ctx)
                val dest = File(dir, "ResultV-update-${release.version}.apk")
                val tmp = File(dir, "ResultV-update-${release.version}.apk.tmp")
                tempFile = tmp

                downloadApkFile(
                    rawUrl = apk.downloadUrl,
                    expectedSize = apk.size,
                    viaVpn = viaVpn,
                    tempFile = tmp,
                )

                if (!isActive) {
                    tmp.delete()
                    return@launch
                }
                if (dest.exists()) dest.delete()
                if (!tmp.renameTo(dest)) {
                    throw IOException("Failed to finalize downloaded APK")
                }
                tempFile = null

                _state.update { it.copy(phase = UpdatePhase.Verifying) }
                verifyApk(dest, apk)

                if (canInstallPackages(ctx)) {
                    launchInstaller(ctx, dest)
                } else {
                    _state.update { it.copy(phase = UpdatePhase.NeedInstallPermission(dest)) }
                }
            } catch (_: CancellationException) {
                tempFile?.delete()
                _state.update { it.copy(phase = UpdatePhase.Idle) }
            } catch (e: UpdateStageException) {
                tempFile?.delete()
                Log.w(TAG, "Update failed at ${e.stage}: ${e.message}")
                _state.update {
                    it.copy(phase = UpdatePhase.Failed(e.stage, e.message ?: "Unknown error"))
                }
            } catch (t: Throwable) {
                tempFile?.delete()
                Log.w(TAG, "Update failed: ${t.message}", t)
                _state.update {
                    it.copy(
                        phase = UpdatePhase.Failed(
                            stage = UpdateFailureStage.DOWNLOAD,
                            message = t.message ?: t.javaClass.simpleName,
                        ),
                    )
                }
            } finally {
                activeConnection.set(null)
            }
        }
    }

    fun cancelDownload() {
        downloadJob?.cancel()
        downloadJob = null
        activeConnection.getAndSet(null)?.let { conn ->
            scope.launch { runCatching { conn.disconnect() } }
        }
        _state.update { cur ->
            if (cur.phase is UpdatePhase.Downloading) cur.copy(phase = UpdatePhase.Idle) else cur
        }
    }

    fun retry(viaVpn: Boolean) {
        _state.update { it.copy(phase = UpdatePhase.Idle) }
        startDownload(viaVpn)
    }

    /** Открывает системный экран разрешения «Установка неизвестных приложений» для ResultV. */
    fun openInstallPermissionSettings(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        runCatching {
            val intent = Intent(
                Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                "package:${context.packageName}".toUri(),
            ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            context.startActivity(intent)
        }.onFailure { t ->
            _state.update {
                it.copy(
                    phase = UpdatePhase.Failed(
                        UpdateFailureStage.INSTALL,
                        t.message ?: t.javaClass.simpleName,
                    ),
                )
            }
        }
    }

    /**
     * Вызывается из `MainActivity.onResume()`:
     * - если пользователь только что выдал разрешение на установку — сразу запускает установщик;
     * - если пользователь закрыл системный установщик кнопкой «Отмена» — возвращает окно в Idle,
     *   чтобы оно не зависло в не закрываемой фазе `Installing`.
     */
    fun onResumeFromSettings(context: Context) {
        val phase = _state.value.phase
        when (phase) {
            is UpdatePhase.NeedInstallPermission -> {
                if (canInstallPackages(context)) {
                    if (phase.apkFile.isFile) {
                        launchInstaller(context, phase.apkFile)
                    } else {
                        _state.update { it.copy(phase = UpdatePhase.Idle) }
                    }
                }
            }
            is UpdatePhase.Installing -> {
                _state.update { it.copy(phase = UpdatePhase.Idle) }
            }
            else -> Unit
        }
    }

    private fun canInstallPackages(context: Context): Boolean {
        return Build.VERSION.SDK_INT < Build.VERSION_CODES.O ||
            context.packageManager.canRequestPackageInstalls()
    }

    private fun launchInstaller(context: Context, apkFile: File) {
        try {
            _state.update { it.copy(phase = UpdatePhase.Installing) }
            val uri = FileProvider.getUriForFile(
                context,
                "${context.packageName}.update_provider",
                apkFile,
            )
            val intent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(uri, "application/vnd.android.package-archive")
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            context.startActivity(intent)
        } catch (t: Throwable) {
            Log.e(TAG, "Failed to launch APK installer", t)
            _state.update {
                it.copy(
                    phase = UpdatePhase.Failed(
                        UpdateFailureStage.INSTALL,
                        t.message ?: t.javaClass.simpleName,
                    ),
                )
            }
        }
    }

    private fun verifyApk(file: File, apk: ApkAsset) {
        try {
            if (!file.isFile || file.length() <= 0L) {
                throw IOException("Downloaded file is empty")
            }
            if (apk.size > 0L && file.length() != apk.size) {
                throw IOException("File size mismatch: got ${file.length()}, expected ${apk.size}")
            }
            val expectedSha = apk.sha256
            if (expectedSha != null) {
                val actualSha = computeSha256(file)
                if (!actualSha.equals(expectedSha, ignoreCase = true)) {
                    throw IOException("SHA-256 mismatch")
                }
            }
        } catch (t: Throwable) {
            file.delete()
            throw UpdateStageException(UpdateFailureStage.VERIFY, t.message ?: "Verification failed", t)
        }
    }

    private fun fetchText(rawUrl: String, viaVpn: Boolean): String {
        val conn = openWithRedirects(
            rawUrl = rawUrl,
            viaVpn = viaVpn,
            readTimeoutMs = API_READ_TIMEOUT_MS,
            accept = "application/vnd.github+json",
        )
        try {
            val code = conn.responseCode
            if (code != HttpURLConnection.HTTP_OK) {
                throw IOException("HTTP $code")
            }
            return conn.inputStream.bufferedReader().use { it.readText() }
        } finally {
            conn.disconnect()
        }
    }

    private suspend fun downloadApkFile(
        rawUrl: String,
        expectedSize: Long,
        viaVpn: Boolean,
        tempFile: File,
    ) {
        val startNs = System.nanoTime()
        var lastEmitMs = 0L
        var downloaded = 0L
        var total = expectedSize.coerceAtLeast(0L)
        var attempt = 0
        val buf = ByteArray(32 * 1024)

        while (true) {
            if (!currentCoroutineContext().isActive) {
                throw CancellationException()
            }
            val useVpnNow = VpnState.status.value is VpnStatus.Connected
            val resumeOffset = downloaded
            val conn = try {
                openWithRedirects(
                    rawUrl = rawUrl,
                    viaVpn = useVpnNow,
                    readTimeoutMs = DOWNLOAD_READ_TIMEOUT_MS,
                    accept = "application/octet-stream",
                    rangeStart = if (resumeOffset > 0L) resumeOffset else null,
                    allowDirectFallback = attempt >= MAX_RESUME_ATTEMPTS,
                )
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (attempt < MAX_RESUME_ATTEMPTS && currentCoroutineContext().isActive) {
                    attempt++
                    Log.w(TAG, "Download connect interrupted (attempt $attempt/$MAX_RESUME_ATTEMPTS): ${t.message}")
                    delay(RESUME_DELAY_MS)
                    continue
                }
                throw UpdateStageException(UpdateFailureStage.DOWNLOAD, t.message ?: "Connection failed", t)
            }
            activeConnection.set(conn)
            var streamBroken: Throwable? = null
            try {
                val code = conn.responseCode
                val append: Boolean
                when {
                    code == HttpURLConnection.HTTP_PARTIAL && resumeOffset > 0L -> {
                        val parsedRange = parseContentRange(conn.getHeaderField("Content-Range"))
                        if (parsedRange == null || parsedRange.start != resumeOffset) {
                            throw UpdateStageException(UpdateFailureStage.DOWNLOAD, "Invalid Content-Range on resume")
                        }
                        if (parsedRange.total > MAX_APK_DOWNLOAD_BYTES) {
                            throw UpdateStageException(UpdateFailureStage.DOWNLOAD, "File exceeds 300 MB limit")
                        }
                        if (expectedSize > 0L && parsedRange.total > 0L && parsedRange.total != expectedSize) {
                            throw UpdateStageException(
                                UpdateFailureStage.DOWNLOAD,
                                "Content-Range total ${parsedRange.total} does not match release size $expectedSize",
                            )
                        }
                        if (parsedRange.total > 0L) total = parsedRange.total
                        append = true
                    }
                    code == HttpURLConnection.HTTP_OK -> {
                        val contentLength = conn.contentLengthLong
                        if (contentLength > MAX_APK_DOWNLOAD_BYTES) {
                            throw UpdateStageException(UpdateFailureStage.DOWNLOAD, "File exceeds 300 MB limit")
                        }
                        if (expectedSize > 0L && contentLength > 0L && contentLength != expectedSize) {
                            throw UpdateStageException(
                                UpdateFailureStage.DOWNLOAD,
                                "Content-Length $contentLength does not match release size $expectedSize",
                            )
                        }
                        total = when {
                            contentLength > 0L -> contentLength
                            expectedSize > 0L -> expectedSize
                            else -> 0L
                        }
                        downloaded = 0L
                        append = false
                    }
                    else -> {
                        throw UpdateStageException(UpdateFailureStage.DOWNLOAD, "Server returned HTTP $code")
                    }
                }

                conn.inputStream.use { input ->
                    FileOutputStream(tempFile, append).use { out ->
                        while (true) {
                            if (!currentCoroutineContext().isActive) {
                                throw CancellationException()
                            }
                            val read = input.read(buf)
                            if (read < 0) break
                            if (read == 0) continue
                            downloaded += read
                            if (downloaded > MAX_APK_DOWNLOAD_BYTES) {
                                throw UpdateStageException(UpdateFailureStage.DOWNLOAD, "Download exceeded 300 MB limit")
                            }
                            out.write(buf, 0, read)

                            val nowMs = System.currentTimeMillis()
                            if (nowMs - lastEmitMs >= PROGRESS_EMIT_INTERVAL_MS || (total > 0L && downloaded >= total)) {
                                lastEmitMs = nowMs
                                val elapsedSec = (System.nanoTime() - startNs) / 1_000_000_000.0
                                val speed = if (elapsedSec > 0.0) downloaded / elapsedSec else 0.0
                                _state.update {
                                    it.copy(phase = UpdatePhase.Downloading(downloaded, total, speed))
                                }
                            }
                        }
                    }
                }
                if (total > 0L && downloaded < total) {
                    streamBroken = IOException("Unexpected end of stream ($downloaded / $total bytes)")
                } else {
                    return
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: UpdateStageException) {
                throw e
            } catch (t: IOException) {
                streamBroken = t
            } finally {
                activeConnection.compareAndSet(conn, null)
                conn.disconnect()
            }

            if (streamBroken != null) {
                if (attempt < MAX_RESUME_ATTEMPTS && currentCoroutineContext().isActive) {
                    attempt++
                    Log.w(
                        TAG,
                        "Download stream interrupted at $downloaded/$total bytes " +
                            "(resuming $attempt/$MAX_RESUME_ATTEMPTS): ${streamBroken.message}",
                    )
                    delay(RESUME_DELAY_MS)
                    continue
                }
                throw UpdateStageException(
                    UpdateFailureStage.DOWNLOAD,
                    streamBroken.message ?: streamBroken.javaClass.simpleName,
                    streamBroken,
                )
            }
        }
    }

    private fun openWithRedirects(
        rawUrl: String,
        viaVpn: Boolean,
        readTimeoutMs: Int,
        accept: String,
        rangeStart: Long? = null,
        allowDirectFallback: Boolean = true,
    ): HttpURLConnection {
        if (!viaVpn) {
            return followRedirects(rawUrl, Proxy.NO_PROXY, readTimeoutMs, accept, rangeStart)
        }
        val proxy = Proxy(Proxy.Type.HTTP, InetSocketAddress("127.0.0.1", UPDATE_PROXY_PORT))
        return try {
            followRedirects(rawUrl, proxy, readTimeoutMs, accept, rangeStart)
        } catch (e: ConnectException) {
            if (!allowDirectFallback) throw e
            // Fallback to direct if the loopback update-in port isn't open (e.g.
            // transition gap or an older native AAR without update-in).
            Log.d(TAG, "Local update proxy unavailable, falling back to direct: ${e.message}")
            followRedirects(rawUrl, Proxy.NO_PROXY, readTimeoutMs, accept, rangeStart)
        }
    }

    private fun followRedirects(
        startUrl: String,
        proxy: Proxy,
        readTimeoutMs: Int,
        accept: String,
        rangeStart: Long? = null,
    ): HttpURLConnection {
        var current = startUrl
        for (hop in 0..MAX_REDIRECTS) {
            if (!isSafeUpdateUrl(current)) {
                throw IOException("URL rejected by host allow list")
            }
            val conn = (URL(current).openConnection(proxy) as HttpURLConnection).apply {
                instanceFollowRedirects = false
                connectTimeout = CONNECT_TIMEOUT_MS
                readTimeout = readTimeoutMs
                requestMethod = "GET"
                setRequestProperty("User-Agent", "ResultV-Android/${BuildConfig.VERSION_NAME}")
                setRequestProperty("Accept", accept)
                if (rangeStart != null && rangeStart > 0L) {
                    setRequestProperty("Range", "bytes=$rangeStart-")
                }
            }
            val code = conn.responseCode
            if (code in 300..399) {
                val location = conn.getHeaderField("Location")
                conn.disconnect()
                if (location.isNullOrBlank()) {
                    throw IOException("Redirect without Location header")
                }
                current = URL(URL(current), location).toString()
                continue
            }
            return conn
        }
        throw IOException("Too many redirects")
    }

    private fun updatesDir(context: Context): File = File(context.cacheDir, UPDATES_CACHE_DIR)

    private fun cleanupUpdatesDir(context: Context) {
        val dir = updatesDir(context)
        if (!dir.isDirectory) return
        dir.listFiles()?.forEach { file -> runCatching { file.delete() } }
    }

    private class UpdateStageException(
        val stage: UpdateFailureStage,
        message: String,
        cause: Throwable? = null,
    ) : Exception(message, cause)
}
