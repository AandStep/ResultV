package com.resultv.android.ui.screens

import android.widget.Toast
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.focusable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.outlined.DeleteOutline
import androidx.compose.material.icons.outlined.SaveAlt
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusProperties
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.resultv.android.R
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.isTelevision
import com.resultv.android.ui.components.LocalTvNavBridge
import com.resultv.android.ui.components.PageHeader
import com.resultv.android.ui.components.tvFocusRing
import com.resultv.android.vpn.AppLog
import com.resultv.android.vpn.LogEntry
import com.resultv.android.vpn.LogLevel
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

private val timeFormat = SimpleDateFormat("HH:mm:ss", Locale.US)

@Composable
private fun LogLevel.color(): Color = when (this) {
    LogLevel.Info -> RvColor.description
    LogLevel.Success -> RvColor.successText
    LogLevel.Warning -> RvColor.warningText
    LogLevel.Error -> RvColor.Errors
}

/** Render the full buffer oldest-first as `[time] SOURCE message` per line. */
private fun exportText(entries: List<LogEntry>): String =
    entries.asReversed().joinToString("\n") { e ->
        val time = "[${timeFormat.format(Date(e.timestamp))}]"
        val source = if (e.source.isNotEmpty()) " ${e.source}" else ""
        "$time$source ${e.message}"
    }

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LogsScreen(onBack: () -> Unit) {
    val entries by AppLog.entries.collectAsStateWithLifecycle()
    val ctx = LocalContext.current

    val saveLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.CreateDocument("text/plain"),
    ) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        val ok = runCatching {
            ctx.contentResolver.openOutputStream(uri)?.use { out ->
                out.write(exportText(AppLog.entries.value).toByteArray())
            }
        }.isSuccess
        Toast.makeText(
            ctx,
            ctx.getString(if (ok) R.string.logs_saved else R.string.logs_save_failed),
            Toast.LENGTH_SHORT,
        ).show()
    }

    val tv = isTelevision()
    if (tv) {
        val tvNav = LocalTvNavBridge.current
        val firstRowRequester = remember { FocusRequester() }
        val clearRequester = remember { FocusRequester() }
        val rowShape = RoundedCornerShape(RvRadius.control)

        DisposableEffect(tvNav, entries.isEmpty()) {
            val unregister = tvNav?.registerContentFocus {
                val target = if (entries.isNotEmpty()) firstRowRequester else clearRequester
                runCatching { target.requestFocus() }
            }
            onDispose { unregister?.invoke() }
        }
        LaunchedEffect(Unit) {
            kotlinx.coroutines.delay(50)
            val target = if (entries.isNotEmpty()) firstRowRequester else clearRequester
            runCatching { target.requestFocus() }
        }

        Column(
            modifier = Modifier
                .fillMaxSize()
                .background(RvColor.Black)
                .padding(horizontal = 32.dp, vertical = RvSpace.page),
        ) {
            PageHeader(title = stringResource(R.string.tv_navigation_logs)) {
                IconButton(
                    onClick = { AppLog.clear() },
                    modifier = Modifier
                        .size(40.dp)
                        .focusRequester(clearRequester)
                        .tvFocusRing(CircleShape)
                        .focusProperties {
                            if (tvNav != null) left = tvNav.activeRailRequester
                        },
                ) {
                    Icon(
                        Icons.Outlined.DeleteOutline,
                        contentDescription = stringResource(R.string.logs_clear_cd),
                        tint = RvColor.Errors,
                        modifier = Modifier.size(22.dp),
                    )
                }
            }
            if (entries.isEmpty()) {
                Box(
                    modifier = Modifier.fillMaxSize(),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        stringResource(R.string.logs_empty),
                        style = MaterialTheme.typography.bodyLarge,
                        color = RvColor.description,
                    )
                }
            } else {
                LazyColumn(
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(vertical = RvSpace.xs),
                    verticalArrangement = Arrangement.spacedBy(RvSpace.xs),
                ) {
                    itemsIndexed(
                        entries,
                        key = { _, it -> it.timestamp.toString() + ":" + it.source + ":" + it.message.hashCode() },
                    ) { index, entry ->
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .then(if (index == 0) Modifier.focusRequester(firstRowRequester) else Modifier)
                                .focusProperties {
                                    if (tvNav != null) left = tvNav.activeRailRequester
                                }
                                .clip(rowShape)
                                .tvFocusRing(rowShape)
                                .focusable()
                                .padding(horizontal = RvSpace.nest2, vertical = RvSpace.nest2),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest1),
                        ) {
                            Text(
                                text = "[${timeFormat.format(Date(entry.timestamp))}]",
                                style = MaterialTheme.typography.bodyLarge,
                                fontFamily = FontFamily.Monospace,
                                color = RvColor.description,
                            )
                            Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                if (entry.source.isNotEmpty()) {
                                    Text(
                                        text = entry.source,
                                        style = MaterialTheme.typography.labelMedium,
                                        fontWeight = FontWeight.SemiBold,
                                        color = RvColor.description,
                                    )
                                }
                                Text(
                                    text = entry.message,
                                    style = MaterialTheme.typography.bodyLarge,
                                    fontSize = 15.sp,
                                    color = entry.level.color(),
                                )
                            }
                        }
                    }
                }
            }
        }
        return
    }

    Scaffold(
        containerColor = RvColor.Black,
        topBar = {
            TopAppBar(
                title = { Text(stringResource(R.string.logs_title), fontWeight = FontWeight.Bold) },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(
                            Icons.AutoMirrored.Outlined.ArrowBack,
                            contentDescription = stringResource(R.string.action_back),
                        )
                    }
                },
                actions = {
                    IconButton(
                        onClick = {
                            val now = SimpleDateFormat("yyyy-MM-dd_HH-mm-ss", Locale.US)
                                .format(Date())
                            saveLauncher.launch("resultv-logs-$now.txt")
                        },
                    ) {
                        Icon(
                            Icons.Outlined.SaveAlt,
                            contentDescription = stringResource(R.string.logs_save_cd),
                            tint = RvColor.whiteA50,
                        )
                    }
                    IconButton(onClick = { AppLog.clear() }) {
                        Icon(
                            Icons.Outlined.DeleteOutline,
                            contentDescription = stringResource(R.string.logs_clear_cd),
                            tint = RvColor.Errors,
                        )
                    }
                },
                colors = TopAppBarDefaults.topAppBarColors(containerColor = RvColor.Black),
            )
        },
    ) { padding ->
        if (entries.isEmpty()) {
            Box(
                modifier = Modifier.fillMaxSize().padding(padding),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    stringResource(R.string.logs_empty),
                    style = MaterialTheme.typography.bodyMedium,
                    color = RvColor.description,
                )
            }
        } else {
            LazyColumn(
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(
                    start = RvSpace.nest1,
                    end = RvSpace.nest1,
                    top = padding.calculateTopPadding() + RvSpace.xs,
                    bottom = padding.calculateBottomPadding() + RvSpace.page,
                ),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                items(entries, key = { it.timestamp.toString() + it.message.hashCode() }) { entry ->
                    LogRow(entry)
                }
            }
        }
    }
}

@Composable
private fun LogRow(entry: LogEntry) {
    Row(
        modifier = Modifier.padding(vertical = RvSpace.xs),
        horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
    ) {
        Text(
            text = "[${timeFormat.format(Date(entry.timestamp))}]",
            style = MaterialTheme.typography.bodySmall,
            fontFamily = FontFamily.Monospace,
            color = RvColor.description,
        )
        Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
            if (entry.source.isNotEmpty()) {
                Text(
                    text = entry.source,
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = FontWeight.SemiBold,
                    color = RvColor.description,
                )
            }
            Text(
                text = entry.message,
                style = MaterialTheme.typography.bodyMedium,
                color = entry.level.color(),
            )
        }
    }
}
