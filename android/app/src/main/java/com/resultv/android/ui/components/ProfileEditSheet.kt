package com.resultv.android.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.Bolt
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.DeleteOutline
import androidx.compose.material.icons.outlined.Dns
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.StarBorder
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.resultv.android.R
import com.resultv.android.theme.CategoryTint
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.rvBorder
import com.resultv.android.vpn.Profile

private val HeaderTitleStyle = TextStyle(fontFamily = SegoeUi, fontSize = 14.sp, lineHeight = 18.sp, fontWeight = FontWeight.Bold)
private val HeaderSubStyle = TextStyle(fontFamily = SegoeUi, fontSize = 10.sp, lineHeight = 13.sp, fontWeight = FontWeight.SemiBold)
private val ActionLabelStyle = TextStyle(fontFamily = SegoeUi, fontSize = 13.sp, lineHeight = 17.sp, fontWeight = FontWeight.Bold)
private val FieldTextStyle = TextStyle(fontFamily = SegoeUi, fontSize = 12.sp, lineHeight = 16.8.sp, fontWeight = FontWeight.SemiBold)

/**
 * Шторка действий по долгому нажатию на сервер в стиле ResultV (`SettingsSheet`):
 * шапка с плиткой, карточка действий `Grey` с обводкой и разделителями,
 * встроенное переименование через фирменное поле и отдельная кнопка удаления.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ProfileEditSheet(
    profile: Profile,
    onProbeLatency: () -> Unit,
    onRename: (String) -> Unit,
    onToggleFavorite: () -> Unit,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
    /**
     * When non-null, the sheet shows a full "Изменить" action (all fields)
     * instead of inline rename. Provided only for standalone servers — a
     * subscription server's fields are owned by the panel.
     */
    onEditFull: (() -> Unit)? = null,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var renameOpen by remember(profile.id) { mutableStateOf(false) }
    var name by remember(profile.id) { mutableStateOf(profile.name) }
    val saveEnabled = name.trim().isNotEmpty() && name.trim() != profile.name

    val save: () -> Unit = {
        if (saveEnabled) {
            onRename(name.trim())
            onDismiss()
        }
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
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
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
                        imageVector = Icons.Outlined.Dns,
                        contentDescription = null,
                        tint = RvCategory.Main.glyph,
                        modifier = Modifier.size(22.dp),
                    )
                }
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = profile.name,
                        style = HeaderTitleStyle,
                        color = RvColor.White,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    val subtitle = profile.badges.joinToString(" • ")
                    if (subtitle.isNotBlank()) {
                        Text(
                            text = subtitle,
                            style = HeaderSubStyle,
                            color = RvColor.description,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                Box(
                    modifier = Modifier
                        .size(32.dp)
                        .clip(CircleShape)
                        .background(RvColor.Grey)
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

            val cardShape = RoundedCornerShape(20.dp)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(cardShape)
                    .background(RvColor.Grey)
                    .rvBorder(cardShape),
            ) {
                SheetActionRow(
                    icon = Icons.Outlined.Bolt,
                    tint = RvCategory.Emerald,
                    label = stringResource(R.string.proxies_action_probe_latency),
                    onClick = { onProbeLatency(); onDismiss() },
                )
                HorizontalDivider(color = RvColor.whiteA06)
                if (onEditFull != null) {
                    SheetActionRow(
                        icon = Icons.Outlined.Edit,
                        tint = RvCategory.Blue,
                        label = stringResource(R.string.proxies_action_edit),
                        onClick = { onEditFull(); onDismiss() },
                    )
                } else {
                    SheetActionRow(
                        icon = Icons.Outlined.Edit,
                        tint = RvCategory.Blue,
                        label = stringResource(R.string.proxies_action_rename),
                        onClick = { renameOpen = !renameOpen },
                    )
                    if (renameOpen) {
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(start = 14.dp, end = 14.dp, bottom = 14.dp),
                            verticalArrangement = Arrangement.spacedBy(RvSpace.nest3),
                        ) {
                            val fieldShape = RoundedCornerShape(16.dp)
                            TvClickToEditBox(
                                shape = fieldShape,
                                modifier = Modifier.fillMaxWidth().heightIn(min = 44.dp),
                            ) { inputMod, tvReadOnly, exitEdit ->
                                BasicTextField(
                                    value = name,
                                    onValueChange = { name = it },
                                    readOnly = tvReadOnly,
                                    singleLine = true,
                                    textStyle = FieldTextStyle.copy(color = RvColor.White),
                                    cursorBrush = SolidColor(RvColor.whiteA50),
                                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                                    keyboardActions = KeyboardActions(onDone = { exitEdit(); save() }),
                                    modifier = inputMod
                                        .fillMaxWidth()
                                        .heightIn(min = 44.dp),
                                    decorationBox = { inner ->
                                        Box(
                                            modifier = Modifier
                                                .fillMaxWidth()
                                                .heightIn(min = 44.dp)
                                                .clip(fieldShape)
                                                .background(RvColor.DarkGrey)
                                                .rvBorder(RvColor.whiteA10, fieldShape)
                                                .padding(horizontal = 14.dp, vertical = 10.dp),
                                            contentAlignment = Alignment.CenterStart,
                                        ) {
                                            if (name.isEmpty()) {
                                                Text(
                                                    text = stringResource(R.string.proxies_edit_name_label),
                                                    style = FieldTextStyle,
                                                    color = RvColor.whiteA20,
                                                )
                                            }
                                            inner()
                                        }
                                    },
                                )
                            }
                            RvKitButton(
                                label = stringResource(R.string.action_save),
                                onClick = save,
                                variant = RvButtonVariant.Green,
                                enabled = saveEnabled,
                                modifier = Modifier.fillMaxWidth(),
                            )
                        }
                    }
                }
                HorizontalDivider(color = RvColor.whiteA06)
                SheetActionRow(
                    icon = if (profile.isFavorite) Icons.Filled.Star else Icons.Outlined.StarBorder,
                    tint = RvCategory.Amber,
                    label = stringResource(
                        if (profile.isFavorite) R.string.proxies_action_unfavorite
                        else R.string.proxies_action_favorite,
                    ),
                    onClick = { onToggleFavorite(); onDismiss() },
                )
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(cardShape)
                    .background(RvColor.Grey)
                    .rvBorder(cardShape),
            ) {
                SheetActionRow(
                    icon = Icons.Outlined.DeleteOutline,
                    tint = RvCategory.Red,
                    label = stringResource(R.string.action_delete),
                    labelColor = RvColor.Errors,
                    onClick = { onDelete(); onDismiss() },
                )
            }
        }
    }
}

@Composable
private fun SheetActionRow(
    icon: ImageVector,
    tint: CategoryTint,
    label: String,
    onClick: () -> Unit,
    labelColor: Color = RvColor.White,
) {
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
                .background(tint.tile),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                tint = tint.glyph,
                modifier = Modifier.size(18.dp),
            )
        }
        Text(
            text = label,
            style = ActionLabelStyle,
            color = labelColor,
            modifier = Modifier.weight(1f),
        )
    }
}
