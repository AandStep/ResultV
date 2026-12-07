package com.resultv.android.update

import android.content.Context
import com.resultv.android.BuildConfig
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Заглушка для `play`-сборки: Google Play запрещает самообновление APK.
 * Все вызовы безопасные no-op, уведомление никогда не показывается.
 */
object AppUpdater {
    private val _state = MutableStateFlow(
        AppUpdateState(currentVersion = BuildConfig.VERSION_NAME),
    )
    val state: StateFlow<AppUpdateState> = _state.asStateFlow()

    fun init(context: Context) = Unit
    fun checkForUpdates(viaVpn: Boolean = false) = Unit
    fun onVpnConnected() = Unit
    fun dismiss() = Unit
    fun startDownload(viaVpn: Boolean) = Unit
    fun cancelDownload() = Unit
    fun retry(viaVpn: Boolean) = Unit
    fun openInstallPermissionSettings(context: Context) = Unit
    fun onResumeFromSettings(context: Context) = Unit
}
