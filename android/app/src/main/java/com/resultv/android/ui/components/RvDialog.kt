package com.resultv.android.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.DeleteOutline
import androidx.compose.material.icons.outlined.WarningAmber
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.resultv.android.R
import com.resultv.android.theme.CategoryTint
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.rvBorder

/**
 * Модальное окно ResultV — перенос `Dialog` (Figma 6721:3593) с ПК и единый
 * вид с `UpdateDialog`: чёрная/серая карточка со скруглением 20 и обводкой
 * белым 10 %, круглая/скруглённая плитка иконки 44, заголовок, крестик 32,
 * тело и кнопки `RvKitButton`.
 */
@Composable
internal fun RvDialog(
    title: String,
    icon: ImageVector,
    tint: CategoryTint,
    onDismiss: () -> Unit,
    subtitle: String? = null,
    dismissable: Boolean = true,
    content: @Composable ColumnScope.() -> Unit,
) {
    Dialog(
        onDismissRequest = { if (dismissable) onDismiss() },
        properties = DialogProperties(
            dismissOnBackPress = dismissable,
            dismissOnClickOutside = dismissable,
            usePlatformDefaultWidth = false,
        ),
    ) {
        val shape = RoundedCornerShape(RvRadius.panel)
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = RvSpace.nest1)
                .clip(shape)
                .background(RvColor.Black)
                .rvBorder(shape)
                .verticalScroll(rememberScrollState())
                .padding(RvSpace.nest1),
            verticalArrangement = Arrangement.spacedBy(RvSpace.nest1),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
            ) {
                Box(
                    modifier = Modifier
                        .size(44.dp)
                        .clip(RoundedCornerShape(14.dp))
                        .background(tint.tile),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = icon,
                        contentDescription = null,
                        tint = tint.glyph,
                        modifier = Modifier.size(22.dp),
                    )
                }
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                ) {
                    Text(
                        text = title,
                        fontFamily = SegoeUi,
                        fontSize = 15.sp,
                        lineHeight = 19.sp,
                        fontWeight = FontWeight.Bold,
                        color = RvColor.White,
                    )
                    if (!subtitle.isNullOrBlank()) {
                        Text(
                            text = subtitle,
                            fontFamily = SegoeUi,
                            fontSize = 11.sp,
                            lineHeight = 14.sp,
                            fontWeight = FontWeight.SemiBold,
                            color = RvColor.description,
                        )
                    }
                }
                if (dismissable) {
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
            }
            content()
        }
    }
}

/**
 * Диалог подтверждения (удаление сервера, подписки, списка, профиля и т.д.)
 * в фирменном стиле ResultV вместо нативного Material3 `AlertDialog`.
 */
@Composable
internal fun RvConfirmDialog(
    title: String,
    message: String? = null,
    confirmLabel: String,
    dismissLabel: String = stringResource(R.string.action_cancel),
    destructive: Boolean = true,
    icon: ImageVector = if (destructive) Icons.Outlined.DeleteOutline else Icons.Outlined.WarningAmber,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    RvDialog(
        title = title,
        icon = icon,
        tint = if (destructive) RvCategory.Red else RvCategory.Amber,
        onDismiss = onDismiss,
    ) {
        if (!message.isNullOrBlank()) {
            Text(
                text = message,
                fontFamily = SegoeUi,
                fontSize = 13.sp,
                lineHeight = 18.sp,
                color = RvColor.description,
            )
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
        ) {
            RvKitButton(
                label = dismissLabel,
                onClick = onDismiss,
                variant = RvButtonVariant.Default,
                modifier = Modifier.weight(1f),
            )
            RvKitButton(
                label = confirmLabel,
                onClick = onConfirm,
                variant = if (destructive) RvButtonVariant.Red else RvButtonVariant.Green,
                modifier = Modifier.weight(1f),
            )
        }
    }
}
