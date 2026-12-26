package com.resultv.android.ui.components

import android.content.Intent
import android.net.Uri
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.ErrorOutline
import androidx.compose.material.icons.outlined.SystemUpdate
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.resultv.android.R
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.isTelevision
import com.resultv.android.theme.rvBorder
import com.resultv.android.update.AppUpdateState
import com.resultv.android.update.GITHUB_RELEASES_PAGE_URL
import com.resultv.android.update.UpdateFailureStage
import com.resultv.android.update.UpdatePhase
import java.util.Locale

/**
 * Диалог уведомления и встроенной установки обновления — мобильное зеркало
 * `UpdaterModal` / `UpdateNotificationModal` ПК-версии (без `update.json` и чейнджлогов).
 */
@Composable
internal fun UpdateDialog(
    state: AppUpdateState,
    onDismiss: () -> Unit,
    onStartUpdate: () -> Unit,
    onCancelDownload: () -> Unit,
    onRetry: () -> Unit,
    onOpenPermissionSettings: () -> Unit,
    onOpenInBrowser: () -> Unit,
) {
    val release = state.availableRelease ?: return
    if (!state.visible) return

    val phase = state.phase
    val failed = phase is UpdatePhase.Failed
    val tint = if (failed) RvCategory.Red else RvCategory.Main
    val titleRes = when (phase) {
        is UpdatePhase.Idle -> R.string.update_title
        is UpdatePhase.Downloading -> R.string.update_downloading
        is UpdatePhase.Verifying -> R.string.update_verifying
        is UpdatePhase.NeedInstallPermission -> R.string.update_permission_title
        is UpdatePhase.Installing -> R.string.update_installing
        is UpdatePhase.Failed -> R.string.update_failed
    }

    val iconAlpha = if (state.busy) {
        val pulse = rememberInfiniteTransition(label = "updateBusy")
        val v by pulse.animateFloat(
            initialValue = 0.45f,
            targetValue = 1f,
            animationSpec = infiniteRepeatable(
                animation = tween(durationMillis = 900),
                repeatMode = RepeatMode.Reverse,
            ),
            label = "updateBusyAlpha",
        )
        v
    } else {
        1f
    }

    val tv = isTelevision()
    val ctx = LocalContext.current
    val canOpenBrowser = remember(ctx, tv) {
        if (!tv) true
        else Intent(Intent.ACTION_VIEW, Uri.parse(GITHUB_RELEASES_PAGE_URL))
            .resolveActivity(ctx.packageManager) != null
    }
    val primaryActionRequester = remember { FocusRequester() }
    LaunchedEffect(tv, phase) {
        if (tv) {
            kotlinx.coroutines.delay(60)
            runCatching { primaryActionRequester.requestFocus() }
        }
    }

    Dialog(
        onDismissRequest = { if (state.canClose) onDismiss() },
        properties = DialogProperties(
            dismissOnBackPress = state.canClose,
            dismissOnClickOutside = state.canClose,
            usePlatformDefaultWidth = false,
        ),
    ) {
        val shape = RoundedCornerShape(RvRadius.panel)
        Column(
            modifier = Modifier
                .then(
                    if (tv) Modifier.fillMaxWidth(0.62f)
                    else Modifier.fillMaxWidth().padding(horizontal = RvSpace.nest1)
                )
                .clip(shape)
                .background(RvColor.Black)
                .rvBorder(shape)
                .padding(RvSpace.nest1),
            verticalArrangement = Arrangement.spacedBy(RvSpace.nest1),
        ) {
            // Шапка: круглая плитка 48 dp + заголовок + бейдж версии + крестик.
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
            ) {
                Box(
                    modifier = Modifier
                        .size(48.dp)
                        .alpha(iconAlpha)
                        .clip(CircleShape)
                        .background(tint.tile),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = if (failed) Icons.Outlined.ErrorOutline else Icons.Outlined.SystemUpdate,
                        contentDescription = null,
                        tint = tint.glyph,
                        modifier = Modifier.size(24.dp),
                    )
                }
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(RvSpace.xs),
                ) {
                    Text(
                        text = stringResource(titleRes),
                        fontFamily = SegoeUi,
                        fontSize = 15.sp,
                        lineHeight = 19.sp,
                        fontWeight = FontWeight.Bold,
                        color = RvColor.White,
                    )
                    VersionBadge(version = "v${release.version}", error = failed)
                }
                if (state.canClose) {
                    Box(
                        modifier = Modifier
                            .size(32.dp)
                            .clip(CircleShape)
                            .background(RvColor.Grey)
                            .tvFocusRing(CircleShape)
                            .clickable(role = Role.Button, onClick = onDismiss),
                        contentAlignment = Alignment.Center,
                    ) {
                        Icon(
                            imageVector = Icons.Outlined.Close,
                            contentDescription = stringResource(R.string.action_close),
                            tint = RvColor.whiteA50,
                            modifier = Modifier.size(14.dp),
                        )
                    }
                }
            }

            // Тело диалога зависит от текущей фазы.
            when (phase) {
                is UpdatePhase.Idle -> {
                    Text(
                        text = stringResource(
                            R.string.update_message,
                            state.currentVersion,
                            release.version,
                        ),
                        fontFamily = SegoeUi,
                        fontSize = 13.sp,
                        lineHeight = 18.sp,
                        color = RvColor.description,
                    )
                }

                is UpdatePhase.Downloading -> {
                    DownloadProgressBlock(
                        downloaded = phase.downloaded,
                        total = phase.total,
                        speedBps = phase.speedBps,
                    )
                }

                is UpdatePhase.Verifying -> {
                    BusyBody(stringResource(R.string.update_verifying_body))
                }

                is UpdatePhase.Installing -> {
                    BusyBody(stringResource(R.string.update_installing_body))
                }

                is UpdatePhase.NeedInstallPermission -> {
                    Text(
                        text = stringResource(R.string.update_permission_body),
                        fontFamily = SegoeUi,
                        fontSize = 13.sp,
                        lineHeight = 18.sp,
                        color = RvColor.description,
                    )
                }

                is UpdatePhase.Failed -> {
                    FailureBlock(stage = phase.stage, message = phase.message)
                }
            }

            // Кнопки действий (в Verifying / Installing отсутствуют, как на ПК).
            when (phase) {
                is UpdatePhase.Idle -> {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                    ) {
                        RvKitButton(
                            label = stringResource(R.string.update_later),
                            onClick = onDismiss,
                            modifier = Modifier.weight(1f),
                        )
                        RvKitButton(
                            label = stringResource(R.string.update_download),
                            onClick = {
                                if (release.apk != null) onStartUpdate() else onOpenInBrowser()
                            },
                            variant = RvButtonVariant.Green,
                            modifier = Modifier
                                .weight(1f)
                                .then(if (tv) Modifier.focusRequester(primaryActionRequester) else Modifier),
                        )
                    }
                }

                is UpdatePhase.Downloading -> {
                    RvKitButton(
                        label = stringResource(R.string.update_cancel),
                        onClick = onCancelDownload,
                        variant = RvButtonVariant.Red,
                        modifier = Modifier
                            .fillMaxWidth()
                            .then(if (tv) Modifier.focusRequester(primaryActionRequester) else Modifier),
                    )
                }

                is UpdatePhase.NeedInstallPermission -> {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                    ) {
                        RvKitButton(
                            label = stringResource(R.string.update_later),
                            onClick = onDismiss,
                            modifier = Modifier.weight(1f),
                        )
                        RvKitButton(
                            label = stringResource(R.string.update_permission_settings),
                            onClick = onOpenPermissionSettings,
                            variant = RvButtonVariant.Green,
                            modifier = Modifier
                                .weight(1f)
                                .then(if (tv) Modifier.focusRequester(primaryActionRequester) else Modifier),
                        )
                    }
                }

                is UpdatePhase.Failed -> {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                    ) {
                        RvKitButton(
                            label = stringResource(R.string.update_retry),
                            onClick = onRetry,
                            modifier = Modifier
                                .weight(1f)
                                .then(if (tv) Modifier.focusRequester(primaryActionRequester) else Modifier),
                        )
                        if (canOpenBrowser) {
                            RvKitButton(
                                label = stringResource(R.string.update_browser),
                                onClick = onOpenInBrowser,
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }
                }

                is UpdatePhase.Verifying, is UpdatePhase.Installing -> Unit
            }
        }
    }
}

@Composable
private fun VersionBadge(version: String, error: Boolean) {
    val bg = if (error) RvColor.errorsA10 else RvColor.mainA10
    val fg = if (error) RvColor.badgeErrorText else RvColor.badgeSuccessText
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(RvRadius.chip))
            .background(bg)
            .padding(horizontal = 8.dp, vertical = 2.dp),
    ) {
        Text(
            text = version,
            fontFamily = SegoeUi,
            fontSize = 11.sp,
            lineHeight = 14.sp,
            fontWeight = FontWeight.Bold,
            color = fg,
        )
    }
}

@Composable
private fun DownloadProgressBlock(downloaded: Long, total: Long, speedBps: Double) {
    val kbUnit = stringResource(R.string.update_unit_kb)
    val mbUnit = stringResource(R.string.update_unit_mb)
    val kbpsUnit = stringResource(R.string.update_unit_kbps)
    val mbpsUnit = stringResource(R.string.update_unit_mbps)

    val leftText = "${formatUpdateBytes(downloaded, kbUnit, mbUnit)} / " +
        if (total > 0L) formatUpdateBytes(total, kbUnit, mbUnit) else "…"
    val rightText = if (speedBps > 0.0) formatUpdateSpeed(speedBps, kbpsUnit, mbpsUnit) else ""

    Column(verticalArrangement = Arrangement.spacedBy(RvSpace.nest3)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = leftText,
                fontFamily = SegoeUi,
                fontSize = 12.sp,
                fontWeight = FontWeight.SemiBold,
                color = RvColor.whiteA80,
            )
            if (rightText.isNotEmpty()) {
                Text(
                    text = rightText,
                    fontFamily = SegoeUi,
                    fontSize = 12.sp,
                    fontWeight = FontWeight.SemiBold,
                    color = RvColor.description,
                )
            }
        }
        val trackShape = RoundedCornerShape(RvRadius.small)
        if (total > 0L) {
            val fraction = (downloaded.toFloat() / total.toFloat()).coerceIn(0f, 1f)
            LinearProgressIndicator(
                progress = { fraction },
                modifier = Modifier
                    .fillMaxWidth()
                    .height(8.dp)
                    .clip(trackShape),
                color = RvColor.Main,
                trackColor = RvColor.whiteA10,
                strokeCap = StrokeCap.Round,
            )
        } else {
            LinearProgressIndicator(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(8.dp)
                    .clip(trackShape),
                color = RvColor.Main,
                trackColor = RvColor.whiteA10,
                strokeCap = StrokeCap.Round,
            )
        }
    }
}

@Composable
private fun BusyBody(text: String) {
    Column(verticalArrangement = Arrangement.spacedBy(RvSpace.nest2)) {
        Text(
            text = text,
            fontFamily = SegoeUi,
            fontSize = 13.sp,
            lineHeight = 18.sp,
            color = RvColor.description,
        )
        LinearProgressIndicator(
            modifier = Modifier
                .fillMaxWidth()
                .height(6.dp)
                .clip(RoundedCornerShape(RvRadius.small)),
            color = RvColor.Main,
            trackColor = RvColor.whiteA10,
            strokeCap = StrokeCap.Round,
        )
    }
}

@Composable
private fun FailureBlock(stage: UpdateFailureStage, message: String) {
    val stageName = stringResource(
        when (stage) {
            UpdateFailureStage.CHECK -> R.string.update_stage_check
            UpdateFailureStage.DOWNLOAD -> R.string.update_stage_download
            UpdateFailureStage.VERIFY -> R.string.update_stage_verify
            UpdateFailureStage.INSTALL -> R.string.update_stage_install
        },
    )
    val shape = RoundedCornerShape(RvRadius.control)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(RvColor.errorsA08)
            .padding(RvSpace.nest2),
        verticalArrangement = Arrangement.spacedBy(RvSpace.xs),
    ) {
        Text(
            text = stringResource(R.string.update_error_stage, stageName),
            fontFamily = SegoeUi,
            fontSize = 12.sp,
            fontWeight = FontWeight.Bold,
            color = RvColor.badgeErrorText,
        )
        Text(
            text = message,
            fontFamily = SegoeUi,
            fontSize = 12.sp,
            lineHeight = 16.sp,
            color = RvColor.description,
        )
    }
}

internal fun formatUpdateBytes(bytes: Long, kbUnit: String, mbUnit: String): String {
    return if (bytes < 1024L * 1024L) {
        String.format(Locale.US, "%.1f %s", bytes / 1024.0, kbUnit)
    } else {
        String.format(Locale.US, "%.1f %s", bytes / (1024.0 * 1024.0), mbUnit)
    }
}

internal fun formatUpdateSpeed(bps: Double, kbpsUnit: String, mbpsUnit: String): String {
    return if (bps < 1024.0 * 1024.0) {
        String.format(Locale.US, "%.1f %s", bps / 1024.0, kbpsUnit)
    } else {
        String.format(Locale.US, "%.1f %s", bps / (1024.0 * 1024.0), mbpsUnit)
    }
}
