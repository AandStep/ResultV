package com.resultv.android.update

import java.io.File

/**
 * Описание APK-файла внутри GitHub Release.
 *
 * [sha256] приходит из поля `digest` GitHub Releases API (`sha256:<hex>`),
 * поэтому целостность скачанного APK проверяется без отдельного `update.json`.
 */
data class ApkAsset(
    val name: String,
    val downloadUrl: String,
    val size: Long,
    val sha256: String?,
)

/** Найденный релиз Android с тегом `android-v*`. */
data class AppRelease(
    val version: String,
    val tagName: String,
    val htmlUrl: String,
    val apk: ApkAsset?,
)

enum class UpdateFailureStage {
    CHECK,
    DOWNLOAD,
    VERIFY,
    INSTALL,
}

sealed interface UpdatePhase {
    data object Idle : UpdatePhase

    data class Downloading(
        val downloaded: Long,
        val total: Long,
        val speedBps: Double,
    ) : UpdatePhase

    data object Verifying : UpdatePhase

    data class NeedInstallPermission(val apkFile: File) : UpdatePhase

    data object Installing : UpdatePhase

    data class Failed(
        val stage: UpdateFailureStage,
        val message: String,
    ) : UpdatePhase
}

data class AppUpdateState(
    val currentVersion: String = "",
    val availableRelease: AppRelease? = null,
    val phase: UpdatePhase = UpdatePhase.Idle,
    val dismissedVersion: String = "",
) {
    /** Диалог виден, когда найдена более новая версия и пользователь её не скрыл в этой сессии. */
    val visible: Boolean
        get() {
            val release = availableRelease ?: return false
            return release.version.isNotEmpty() && dismissedVersion != release.version
        }

    /** Закрывать окно можно только вне активного скачивания/проверки/запуска установщика. */
    val canClose: Boolean
        get() = phase is UpdatePhase.Idle ||
            phase is UpdatePhase.Failed ||
            phase is UpdatePhase.NeedInstallPermission

    /** Занятая фаза без кнопок: проверка целостности или передача в системный установщик. */
    val busy: Boolean
        get() = phase is UpdatePhase.Verifying || phase is UpdatePhase.Installing
}
