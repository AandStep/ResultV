package com.resultv.android.ui.components

import android.content.Intent
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.HelpOutline
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.DriveFileRenameOutline
import androidx.compose.material.icons.outlined.Home
import androidx.compose.material.icons.outlined.NorthEast
import androidx.compose.material.icons.outlined.RssFeed
import androidx.compose.material.icons.outlined.Timer
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.core.net.toUri
import com.resultv.android.R
import com.resultv.android.theme.CategoryTint
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.rvBorder
import com.resultv.android.ui.screens.RvSwitch
import com.resultv.android.vpn.Subscription

/**
 * Result captured by [SubscriptionEditSheet] when the user taps Save.
 */
data class SubscriptionEditResult(
    val customName: String,
    val hiddenOnHome: Boolean,
    val customRefreshIntervalMinutes: Int,
)

private val SubSheetTitle = TextStyle(fontFamily = SegoeUi, fontSize = 14.sp, lineHeight = 18.sp, fontWeight = FontWeight.Bold)
private val SubSheetDesc = TextStyle(fontFamily = SegoeUi, fontSize = 10.sp, lineHeight = 13.sp, fontWeight = FontWeight.SemiBold)
private val SubRowTitle = TextStyle(fontFamily = SegoeUi, fontSize = 12.sp, lineHeight = 15.6.sp, fontWeight = FontWeight.Bold)
private val SubFieldStyle = TextStyle(fontFamily = SegoeUi, fontSize = 12.sp, lineHeight = 16.8.sp, fontWeight = FontWeight.SemiBold)

/**
 * Шторка настроек подписки в стиле ResultV (`SettingsSheet` + `SubscriptionDialog.css` с ПК):
 * чёрный лист, круглая плитка и крестик 32, карточки `Grey` с обводкой, фирменное поле
 * имени, тумблеры `RvSwitch`, ряд чипов интервала `RvButton` и зелёная кнопка сохранения.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SubscriptionEditSheet(
    subscription: Subscription,
    onSave: (SubscriptionEditResult) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val ctx = LocalContext.current

    val initialName = subscription.customName.ifBlank { subscription.displayName }
    var name by remember(subscription.id) { mutableStateOf(initialName) }
    var hiddenOnHome by remember(subscription.id) { mutableStateOf(subscription.hiddenOnHome) }
    var customIntervalOn by remember(subscription.id) {
        mutableStateOf(subscription.customRefreshIntervalMinutes > 0)
    }
    var customIntervalMinutes by remember(subscription.id) {
        mutableIntStateOf(
            subscription.customRefreshIntervalMinutes.takeIf { it > 0 }
                ?: INTERVAL_CHOICES.first().minutes
        )
    }
    val supportUrl = remember(subscription.id, subscription.supportUrl) {
        subscription.supportUrl.trim()
    }

    RvModalSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
    ) {
        SheetSystemBars()
        ClearFocusOnImeHide()
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(start = 12.dp, end = 12.dp, top = 4.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            SubSheetHeader(displayName = subscription.displayName, onClose = onDismiss)

            val cardShape = RoundedCornerShape(20.dp)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(cardShape)
                    .background(RvColor.Grey)
                    .rvBorder(cardShape),
            ) {
                SubNameRow(
                    title = stringResource(R.string.sub_edit_section_name),
                    value = name,
                    onValueChange = { name = it },
                )

                HorizontalDivider(color = RvColor.whiteA06)

                SubToggleRow(
                    title = stringResource(R.string.sub_edit_visibility_toggle),
                    subtitle = stringResource(R.string.sub_edit_visibility_desc),
                    icon = Icons.Outlined.Home,
                    tint = RvCategory.Emerald,
                    checked = !hiddenOnHome,
                    onCheckedChange = { hiddenOnHome = !it },
                )

                HorizontalDivider(color = RvColor.whiteA06)

                SubToggleRow(
                    title = stringResource(R.string.sub_edit_custom_interval_title),
                    subtitle = stringResource(R.string.sub_edit_custom_interval_desc),
                    icon = Icons.Outlined.Timer,
                    tint = RvCategory.Amber,
                    checked = customIntervalOn,
                    onCheckedChange = { customIntervalOn = it },
                    below = {
                        IntervalChipsRow(
                            selectedMinutes = customIntervalMinutes,
                            enabled = customIntervalOn,
                            onSelect = { customIntervalMinutes = it },
                        )
                    },
                )

                if (supportUrl.isNotEmpty()) {
                    HorizontalDivider(color = RvColor.whiteA06)
                    SubLinkRow(
                        title = stringResource(R.string.sub_edit_link_support),
                        onClick = {
                            runCatching {
                                ctx.startActivity(
                                    Intent(Intent.ACTION_VIEW, supportUrl.toUri())
                                        .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                                )
                            }
                        },
                    )
                }
            }

            RvKitButton(
                label = stringResource(R.string.action_save),
                onClick = {
                    onSave(
                        SubscriptionEditResult(
                            customName = name.trim(),
                            hiddenOnHome = hiddenOnHome,
                            customRefreshIntervalMinutes = if (customIntervalOn) customIntervalMinutes else 0,
                        )
                    )
                },
                variant = RvButtonVariant.Green,
                modifier = Modifier.fillMaxWidth(),
            )
        }
    }
}

@Composable
private fun SubSheetHeader(displayName: String, onClose: () -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
    ) {
        Box(
            modifier = Modifier
                .size(48.dp)
                .clip(CircleShape)
                .background(RvCategory.Amber.tile),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Outlined.RssFeed,
                contentDescription = null,
                tint = RvCategory.Amber.glyph,
                modifier = Modifier.size(24.dp),
            )
        }
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(RvSpace.xs)) {
            Text(
                text = displayName,
                style = SubSheetTitle,
                color = RvColor.White,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = stringResource(R.string.sub_edit_title),
                style = SubSheetDesc,
                color = RvColor.description,
            )
        }
        Box(
            modifier = Modifier
                .size(32.dp)
                .clip(CircleShape)
                .background(RvColor.Grey)
                .clickable(role = Role.Button, onClick = onClose),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Outlined.Close,
                contentDescription = stringResource(R.string.sub_edit_close_cd),
                tint = RvColor.whiteA50,
                modifier = Modifier.size(14.dp),
            )
        }
    }
}

@Composable
private fun SubNameRow(
    title: String,
    value: String,
    onValueChange: (String) -> Unit,
) {
    val fieldShape = RoundedCornerShape(16.dp)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(RvSpace.nest2),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
        ) {
            Box(
                modifier = Modifier
                    .size(32.dp)
                    .clip(RoundedCornerShape(8.dp))
                    .background(RvCategory.Blue.tile),
                contentAlignment = Alignment.Center,
            ) {
                Icon(
                    imageVector = Icons.Outlined.DriveFileRenameOutline,
                    contentDescription = null,
                    tint = RvCategory.Blue.glyph,
                    modifier = Modifier.size(18.dp),
                )
            }
            Text(title, style = SubRowTitle, color = RvColor.White)
        }
        TvClickToEditBox(
            shape = fieldShape,
            modifier = Modifier.fillMaxWidth().heightIn(min = 44.dp),
        ) { inputMod, tvReadOnly, _ ->
            BasicTextField(
                value = value,
                onValueChange = onValueChange,
                readOnly = tvReadOnly,
                singleLine = true,
                textStyle = SubFieldStyle.copy(color = RvColor.White),
                cursorBrush = SolidColor(RvColor.whiteA50),
                modifier = inputMod.fillMaxWidth().heightIn(min = 44.dp),
                decorationBox = { inner ->
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .heightIn(min = 44.dp)
                            .clip(fieldShape)
                            .background(RvColor.DarkGrey)
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        if (value.isEmpty()) {
                            Text(title, style = SubFieldStyle, color = RvColor.whiteA20)
                        }
                        inner()
                    }
                },
            )
        }
    }
}

@Composable
private fun SubToggleRow(
    title: String,
    subtitle: String,
    icon: ImageVector,
    tint: CategoryTint,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
    below: (@Composable () -> Unit)? = null,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .toggleable(value = checked, role = Role.Switch, onValueChange = onCheckedChange)
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(RvSpace.nest2),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
        ) {
            Box(
                modifier = Modifier
                    .size(32.dp)
                    .clip(RoundedCornerShape(8.dp))
                    .background(tint.tile),
                contentAlignment = Alignment.Center,
            ) {
                Icon(icon, contentDescription = null, tint = tint.glyph, modifier = Modifier.size(18.dp))
            }
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(title, style = SubRowTitle, color = RvColor.White)
                Text(subtitle, style = SubSheetDesc, color = RvColor.description)
            }
            RvSwitch(checked = checked)
        }
        below?.invoke()
    }
}

@Composable
private fun IntervalChipsRow(
    selectedMinutes: Int,
    enabled: Boolean,
    onSelect: (Int) -> Unit,
) {
    val scroll = rememberScrollState()
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(IntrinsicSize.Min)
            .alpha(if (enabled) 1f else 0.5f),
    ) {
        Row(
            modifier = Modifier.horizontalScroll(scroll),
            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
        ) {
            INTERVAL_CHOICES.forEach { choice ->
                val on = enabled && choice.minutes == selectedMinutes
                RvButton(
                    onClick = { onSelect(choice.minutes) },
                    enabled = enabled,
                    fill = if (on) RvButtonColors.greenSelected else Color.Transparent,
                    outline = if (on) RvButtonColors.greenOutline else RvButtonColors.greyOutline,
                ) {
                    Text(
                        text = stringResource(choice.labelResId),
                        style = RvButtonLabel,
                        fontWeight = FontWeight.Bold,
                        color = if (on) RvColor.Main else RvColor.White,
                        modifier = Modifier.padding(horizontal = 20.dp),
                    )
                }
            }
        }
        if (scroll.canScrollForward) {
            Box(
                modifier = Modifier
                    .align(Alignment.CenterEnd)
                    .width(40.dp)
                    .fillMaxHeight()
                    .background(Brush.horizontalGradient(listOf(Color.Transparent, RvColor.Grey))),
            )
        }
    }
}

@Composable
private fun SubLinkRow(title: String, onClick: () -> Unit) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(role = Role.Button, onClick = onClick)
            .padding(14.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
    ) {
        Box(
            modifier = Modifier
                .size(32.dp)
                .clip(RoundedCornerShape(8.dp))
                .background(RvCategory.Main.tile),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.AutoMirrored.Outlined.HelpOutline,
                contentDescription = null,
                tint = RvCategory.Main.glyph,
                modifier = Modifier.size(18.dp),
            )
        }
        Text(title, style = SubRowTitle, color = RvColor.White, modifier = Modifier.weight(1f))
        Icon(
            imageVector = Icons.Outlined.NorthEast,
            contentDescription = stringResource(R.string.sub_edit_link_open_cd),
            tint = RvColor.whiteA50,
            modifier = Modifier.size(18.dp),
        )
    }
}

/** Refresh-interval presets in display order. Minutes is the source of truth. */
internal data class IntervalChoice(val minutes: Int, val labelResId: Int)
internal val INTERVAL_CHOICES: List<IntervalChoice> = listOf(
    IntervalChoice(30, R.string.sub_edit_interval_30m),
    IntervalChoice(60, R.string.sub_edit_interval_1h),
    IntervalChoice(120, R.string.sub_edit_interval_2h),
    IntervalChoice(360, R.string.sub_edit_interval_6h),
    IntervalChoice(720, R.string.sub_edit_interval_12h),
    IntervalChoice(1440, R.string.sub_edit_interval_24h),
)
