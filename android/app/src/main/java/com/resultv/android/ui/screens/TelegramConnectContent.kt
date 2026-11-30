package com.resultv.android.ui.screens

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.resultv.android.R
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.RvSpace
import com.resultv.android.ui.components.RvButtonVariant
import com.resultv.android.ui.components.RvKitButton
import com.resultv.android.ui.components.SubscriptionCountBadge
import com.resultv.android.vpn.TelegramChoice
import com.resultv.android.vpn.TelegramConnectState
import com.resultv.android.vpn.TelegramConnectViewModel
import com.resultv.android.vpn.protocolCase

private const val TELEGRAM_BOT_URL = "https://t.me/result_vpn_bot"

@Composable
internal fun TelegramConnectContent(telegram: TelegramConnectViewModel, state: TelegramConnectState) {
    if (state.choices.isNotEmpty()) {
        TelegramSubscriptionPicker(telegram, state)
    } else {
        val language = LocalConfiguration.current.locales[0].language
        val browser = LocalUriHandler.current
        val icon = painterResource(R.drawable.ic_telegram)
        // The desktop BuyPage pairs the icon-only green sign-in button with the bot action.
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3)) {
            RvKitButton(
                label = stringResource(R.string.telegram_sign_in),
                onClick = { telegram.start(language) },
                modifier = Modifier.width(52.dp),
                variant = RvButtonVariant.Green,
                enabled = !state.connecting,
                icon = icon,
                iconOnly = true,
            )
            RvKitButton(
                label = stringResource(R.string.telegram_buy),
                onClick = { runCatching { browser.openUri(TELEGRAM_BOT_URL) } },
                modifier = Modifier.weight(1f),
                icon = icon,
                iconTint = RvColor.whiteA50,
            )
        }
        if (state.connecting) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    stringResource(R.string.telegram_waiting), style = SheetNoteStyle, color = RvColor.description,
                    modifier = Modifier.weight(1f).semantics { liveRegion = LiveRegionMode.Polite },
                )
                RvKitButton(stringResource(R.string.telegram_cancel_login), telegram::cancel)
            }
        }
        if (state.imported > 0) {
            TelegramDialogText(pluralStringResource(R.plurals.telegram_imported, state.imported, state.imported))
        }
    }
    state.error?.let { TelegramDialogText(stringResource(it)) }
}

@Composable
private fun TelegramSubscriptionPicker(telegram: TelegramConnectViewModel, state: TelegramConnectState) {
    Column(verticalArrangement = Arrangement.spacedBy(RvSpace.nest2)) {
        for (choice in state.choices) {
            TelegramSubscriptionRow(choice, choice.url in state.selected, state.importing) { telegram.toggle(choice) }
        }
    }
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3)) {
        RvKitButton(stringResource(R.string.action_cancel), telegram::cancel, enabled = !state.importing)
        RvKitButton(
            label = stringResource(if (state.importing) R.string.telegram_importing else R.string.telegram_import),
            onClick = telegram::importSelected,
            modifier = Modifier.weight(1f),
            variant = RvButtonVariant.Green,
            enabled = !state.importing && state.choices.any { it.url in state.selected && it.available() },
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TelegramSubscriptionRow(choice: TelegramChoice, selected: Boolean, importing: Boolean, onToggle: () -> Unit) {
    val available = choice.available()
    val checked = choice.added || selected && available
    val enabled = available && !choice.added && !importing
    Column(verticalArrangement = Arrangement.spacedBy(RvSpace.nest3)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column(Modifier.weight(1f)) {
                Text(choice.name, style = SheetBodyStyle, color = RvColor.whiteA80)
                val status = when {
                    choice.added -> R.string.telegram_already_added
                    !available -> R.string.telegram_choice_inactive
                    else -> null
                }
                if (status != null) Text(stringResource(status), style = SheetNoteStyle, color = RvColor.whiteA50)
            }
            RvSwitch(
                checked = checked,
                enabled = enabled,
                modifier = Modifier.toggleable(checked, enabled = enabled, role = Role.Switch) { onToggle() }
                    .semantics { contentDescription = choice.name },
            )
        }
        if (available || choice.added) {
            val counts = choice.counts
            if (counts.isNullOrEmpty()) {
                Text(
                    stringResource(if (counts == null) R.string.telegram_preview_loading else R.string.telegram_preview_unavailable),
                    style = SheetNoteStyle,
                    color = RvColor.whiteA50,
                )
            } else {
                FlowRow(
                    modifier = Modifier.fillMaxWidth()
                        .clip(RoundedCornerShape(RvRadius.card))
                        .background(RvColor.DarkGrey)
                        .padding(RvSpace.nest2),
                    horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                    verticalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                ) {
                    for ((type, count) in counts) {
                        val section = type.equals("SECTION", ignoreCase = true)
                        val label = if (section) "Section" else protocolCase(type)
                        SubscriptionCountBadge("$label ($count)", section)
                    }
                }
            }
        }
    }
}

@Composable
private fun TelegramDialogText(text: String) {
    Text(text, style = SheetBodyStyle, color = RvColor.whiteA80, modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite })
}
