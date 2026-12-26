package com.resultv.android.ui.components

import android.content.Context
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.Tv
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.google.mlkit.vision.barcode.common.Barcode
import com.google.mlkit.vision.codescanner.GmsBarcodeScannerOptions
import com.google.mlkit.vision.codescanner.GmsBarcodeScanning
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import com.resultv.android.R
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.rvBorder
import com.resultv.android.vpn.ProfileRepository
import com.resultv.android.vpn.SubscriptionRepository
import com.resultv.android.vpn.TvPairTarget
import com.resultv.android.vpn.TvQrTransferServer
import com.resultv.android.vpn.TvTransferPayload
import com.resultv.android.vpn.generateQrBitmap
import com.resultv.android.vpn.sendPayloadToTv
import kotlinx.coroutines.launch

/**
 * Reliable QR scanner launcher for Android phones:
 * 1. Tries Google Play Services' bundled Code Scanner first (no camera permission needed).
 * 2. On ANY failure (e.g. missing Play Services barcode module on MIUI / Redmi / Huawei /
 *    offline devices), automatically falls back to the built-in ZXing camera scanner.
 */
@Composable
fun rememberQrScanner(
    onScanned: (String) -> Unit,
    onMessage: (String) -> Unit,
): () -> Unit {
    val ctx = LocalContext.current
    val msgEmpty = stringResource(R.string.add_msg_qr_empty)
    val msgUnsupported = stringResource(R.string.add_msg_qr_unsupported)
    val prompt = stringResource(R.string.qr_scan_prompt)

    val zxingLauncher = rememberLauncherForActivityResult(ScanContract()) { result ->
        val raw = result.contents?.trim().orEmpty()
        if (raw.isEmpty()) {
            onMessage(msgEmpty)
        } else {
            onScanned(raw)
        }
    }

    return remember(ctx, zxingLauncher, onScanned, onMessage, msgEmpty, msgUnsupported, prompt) {
        {
            val launchFallback = {
                runCatching {
                    val opts = ScanOptions()
                        .setDesiredBarcodeFormats(ScanOptions.QR_CODE)
                        .setPrompt(prompt)
                        .setBeepEnabled(false)
                        .setOrientationLocked(true)
                    zxingLauncher.launch(opts)
                }.onFailure {
                    onMessage(msgUnsupported)
                }
            }
            val gmsOptions = GmsBarcodeScannerOptions.Builder()
                .setBarcodeFormats(Barcode.FORMAT_QR_CODE)
                .build()
            runCatching {
                GmsBarcodeScanning.getClient(ctx, gmsOptions)
                    .startScan()
                    .addOnSuccessListener { barcode ->
                        val raw = barcode.rawValue.orEmpty().trim()
                        if (raw.isEmpty()) onMessage(msgEmpty)
                        else onScanned(raw)
                    }
                    .addOnCanceledListener { onMessage(msgEmpty) }
                    .addOnFailureListener { launchFallback() }
            }.onFailure {
                launchFallback()
            }
        }
    }
}

/**
 * Centered TV dialog showing a pairing QR code served over local LAN.
 * Closes automatically once the phone pushes a subscription or server list.
 */
@Composable
fun TvReceiveQrDialog(
    onDismiss: () -> Unit,
    onPayloadReceived: (TvTransferPayload) -> Unit,
) {
    var target by remember { mutableStateOf<TvPairTarget?>(null) }
    var qrBitmap by remember { mutableStateOf<ImageBitmap?>(null) }
    var errorText by remember { mutableStateOf<String?>(null) }
    var receiving by remember { mutableStateOf(false) }
    val closeRequester = remember { FocusRequester() }
    val noNetworkMsg = stringResource(R.string.tv_qr_no_network)

    val mainHandler = remember { Handler(Looper.getMainLooper()) }
    val ctx = LocalContext.current
    val isRussian = remember(ctx) {
        val locale = ctx.resources.configuration.locales[0]
        locale?.language.equals("ru", ignoreCase = true)
    }

    DisposableEffect(Unit) {
        var disposed = false
        val server = TvQrTransferServer(isRussian = isRussian) { payload ->
            mainHandler.post {
                if (!disposed) {
                    receiving = true
                    onPayloadReceived(payload)
                }
            }
        }
        val started = server.start()
        if (started == null) {
            errorText = noNetworkMsg
        } else {
            target = started
            qrBitmap = runCatching { generateQrBitmap(started.url, 512) }.getOrNull()
        }
        onDispose {
            disposed = true
            server.close()
        }
    }

    LaunchedEffect(Unit) {
        kotlinx.coroutines.delay(80)
        runCatching { closeRequester.requestFocus() }
    }

    val shape = RoundedCornerShape(24.dp)
    Dialog(
        onDismissRequest = onDismiss,
        properties = DialogProperties(usePlatformDefaultWidth = false),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth(0.76f)
                .clip(shape)
                .background(RvColor.Black)
                .rvBorder(shape)
                .padding(28.dp),
            horizontalArrangement = Arrangement.spacedBy(28.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            // Left: crisp white-framed QR code
            Box(
                modifier = Modifier
                    .size(240.dp)
                    .clip(RoundedCornerShape(20.dp))
                    .background(Color.White)
                    .padding(14.dp),
                contentAlignment = Alignment.Center,
            ) {
                when {
                    receiving -> CircularProgressIndicator(color = RvColor.Main)
                    qrBitmap != null -> Image(
                        bitmap = qrBitmap!!,
                        contentDescription = stringResource(R.string.tv_qr_title),
                        modifier = Modifier.size(212.dp),
                    )
                    errorText != null -> Text(
                        text = errorText!!,
                        style = MaterialTheme.typography.bodyMedium,
                        color = RvColor.Errors,
                        textAlign = TextAlign.Center,
                    )
                    else -> CircularProgressIndicator(color = RvColor.Main)
                }
            }

            // Right: instructions + local LAN hint + Close button
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Box(
                        modifier = Modifier
                            .size(44.dp)
                            .clip(CircleShape)
                            .background(RvCategory.Main.tile),
                        contentAlignment = Alignment.Center,
                    ) {
                        Icon(
                            Icons.Outlined.Tv,
                            contentDescription = null,
                            tint = RvCategory.Main.glyph,
                            modifier = Modifier.size(22.dp),
                        )
                    }
                    Text(
                        text = stringResource(R.string.tv_qr_title),
                        style = MaterialTheme.typography.titleLarge,
                        fontWeight = FontWeight.Bold,
                        color = RvColor.White,
                    )
                }
                Text(
                    text = stringResource(R.string.tv_qr_hint),
                    style = MaterialTheme.typography.bodyLarge,
                    color = RvColor.whiteA80,
                    lineHeight = 22.sp,
                )
                target?.let {
                    Text(
                        text = "${it.host}:${it.port}",
                        style = MaterialTheme.typography.labelLarge,
                        color = RvColor.description,
                    )
                }
                Spacer(Modifier.height(4.dp))
                RvKitButton(
                    label = stringResource(R.string.action_close),
                    onClick = onDismiss,
                    modifier = Modifier
                        .width(180.dp)
                        .focusRequester(closeRequester),
                )
            }
        }
    }
}

/**
 * Phone-side modal sheet opened when the user scans a ResultV TV pairing QR
 * code from Home or Add. Lets them send their subscriptions and/or standalone
 * servers to the TV over local Wi-Fi in one tap.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SendToTvSheet(
    target: TvPairTarget,
    onDismiss: () -> Unit,
) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    val subsState by SubscriptionRepository.state.collectAsStateWithLifecycle()
    val profilesState by ProfileRepository.state.collectAsStateWithLifecycle()

    val subs = subsState.subs.filter { it.url.isNotBlank() }
    val standalone = remember(profilesState.profiles) {
        profilesState.profiles.filter { !it.isSection && it.subscriptionId.isBlank() && it.uri.isNotBlank() }
    }

    var selectedSubIds by remember(subs) { mutableStateOf(subs.map { it.id }.toSet()) }
    var selectedProfileIds by remember(standalone) {
        mutableStateOf(if (subs.isEmpty()) standalone.map { it.id }.toSet() else emptySet())
    }
    var sending by remember { mutableStateOf(false) }
    var errorMsg by remember { mutableStateOf<String?>(null) }

    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val totalSelected = selectedSubIds.size + selectedProfileIds.size

    RvModalSheet(
        onDismissRequest = { if (!sending) onDismiss() },
        sheetState = sheetState,
    ) {
        SheetSystemBars()
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(start = 16.dp, end = 16.dp, top = 6.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
            ) {
                Box(
                    modifier = Modifier
                        .size(44.dp)
                        .clip(CircleShape)
                        .background(RvCategory.Main.tile),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        Icons.Outlined.Tv,
                        contentDescription = null,
                        tint = RvCategory.Main.glyph,
                        modifier = Modifier.size(22.dp),
                    )
                }
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = stringResource(R.string.tv_send_title),
                        style = MaterialTheme.typography.titleMedium,
                        fontWeight = FontWeight.Bold,
                        color = RvColor.White,
                    )
                    Text(
                        text = target.host,
                        style = MaterialTheme.typography.bodySmall,
                        color = RvColor.description,
                    )
                }
                Box(
                    modifier = Modifier
                        .size(32.dp)
                        .clip(CircleShape)
                        .background(RvColor.Grey)
                        .clickable(enabled = !sending, role = Role.Button, onClick = onDismiss),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        Icons.Outlined.Close,
                        contentDescription = stringResource(R.string.action_close),
                        tint = RvColor.whiteA50,
                        modifier = Modifier.size(14.dp),
                    )
                }
            }

            if (subs.isEmpty() && standalone.isEmpty()) {
                Text(
                    text = stringResource(R.string.tv_send_nothing),
                    style = MaterialTheme.typography.bodyMedium,
                    color = RvColor.description,
                )
            } else {
                val cardShape = RoundedCornerShape(18.dp)
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(max = 300.dp)
                        .clip(cardShape)
                        .background(RvColor.Grey)
                        .rvBorder(cardShape)
                        .verticalScroll(rememberScrollState())
                        .padding(8.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    subs.forEach { sub ->
                        val checked = sub.id in selectedSubIds
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(12.dp))
                                .toggleable(value = checked, role = Role.Checkbox) { now ->
                                    selectedSubIds = if (now) selectedSubIds + sub.id else selectedSubIds - sub.id
                                }
                                .padding(horizontal = 10.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
                        ) {
                            RvCheckbox(checked = checked)
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = sub.displayName,
                                    style = MaterialTheme.typography.bodyMedium,
                                    fontWeight = FontWeight.Bold,
                                    color = RvColor.White,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    text = stringResource(R.string.tv_send_subscription_badge),
                                    style = MaterialTheme.typography.labelSmall,
                                    color = RvColor.description,
                                )
                            }
                        }
                    }
                    standalone.forEach { p ->
                        val checked = p.id in selectedProfileIds
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(12.dp))
                                .toggleable(value = checked, role = Role.Checkbox) { now ->
                                    selectedProfileIds = if (now) selectedProfileIds + p.id else selectedProfileIds - p.id
                                }
                                .padding(horizontal = 10.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
                        ) {
                            RvCheckbox(checked = checked)
                            Text(
                                text = p.name,
                                style = MaterialTheme.typography.bodyMedium,
                                color = RvColor.White,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }
                }
            }

            errorMsg?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.bodySmall,
                    color = RvColor.Errors,
                )
            }

            RvButton(
                onClick = {
                    if (sending || totalSelected == 0) return@RvButton
                    sending = true
                    errorMsg = null
                    val payload = TvTransferPayload(
                        subscriptionUrls = subs.filter { it.id in selectedSubIds }.map { it.url },
                        rawUris = standalone.filter { it.id in selectedProfileIds }.map { it.uri },
                    )
                    scope.launch {
                        val res = sendPayloadToTv(target, payload)
                        sending = false
                        if (res.isSuccess) {
                            Toast.makeText(ctx, ctx.getString(R.string.tv_send_done), Toast.LENGTH_LONG).show()
                            onDismiss()
                        } else {
                            errorMsg = ctx.getString(R.string.tv_send_failed)
                        }
                    }
                },
                fill = RvButtonColors.greenFill,
                outline = RvButtonColors.greenOutline,
                enabled = !sending && totalSelected > 0,
                modifier = Modifier.fillMaxWidth(),
            ) {
                if (sending) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(16.dp),
                        strokeWidth = 2.dp,
                        color = RvColor.Main,
                    )
                }
                Text(
                    text = stringResource(R.string.tv_send_action, totalSelected),
                    style = RvButtonLabel,
                    fontWeight = FontWeight.Bold,
                    color = RvColor.Main,
                )
            }
        }
    }
}
