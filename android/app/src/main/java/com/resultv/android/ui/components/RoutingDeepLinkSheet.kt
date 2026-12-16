package com.resultv.android.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.AltRoute
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.resultv.android.R
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.rvBorder
import com.resultv.android.vpn.ROUTING_ACTIONS
import com.resultv.android.vpn.RoutingProfile

/**
 * Что принесла ссылка — до того, как что-нибудь применится.
 *
 * Сеть здесь не трогается: `Mobile.previewRoutingDeepLink` только разбирает
 * payload. Правила скачиваются после согласия, и про это сказано прямым
 * текстом — иначе перечисленные geo-базы выглядели бы уже загруженными.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun RoutingDeepLinkSheet(
    profile: RoutingProfile,
    busy: Boolean,
    onAccept: () -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(
        onDismissRequest = { if (!busy) onDismiss() },
        modifier = Modifier.windowInsetsPadding(WindowInsets.statusBars),
        sheetState = sheetState,
        containerColor = RvColor.Black,
        dragHandle = { BottomSheetDefaults.DragHandle(width = 32.dp, height = 4.dp, color = RvColor.whiteA20) },
    ) {
        SheetSystemBars()
        ClearFocusOnImeHide()
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(start = 12.dp, end = 12.dp, top = 4.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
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
                        imageVector = Icons.Outlined.AltRoute,
                        contentDescription = null,
                        tint = RvCategory.Main.glyph,
                        modifier = Modifier.size(22.dp),
                    )
                }
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = stringResource(R.string.routing_sheet_title),
                        fontFamily = SegoeUi,
                        fontSize = 14.sp,
                        lineHeight = 18.sp,
                        fontWeight = FontWeight.Bold,
                        color = RvColor.White,
                    )
                    if (profile.publisherName.isNotEmpty()) {
                        Text(
                            text = stringResource(R.string.routing_sheet_publisher, profile.publisherName),
                            fontFamily = SegoeUi,
                            fontSize = 10.sp,
                            lineHeight = 13.sp,
                            fontWeight = FontWeight.SemiBold,
                            color = RvColor.description,
                        )
                    }
                }
                if (!busy) {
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

            val cardShape = RoundedCornerShape(20.dp)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(cardShape)
                    .background(RvColor.Grey)
                    .rvBorder(cardShape)
                    .padding(14.dp),
                verticalArrangement = Arrangement.spacedBy(RvSpace.nest3),
            ) {
                Text(
                    text = profile.name,
                    fontFamily = SegoeUi,
                    fontSize = 14.sp,
                    lineHeight = 19.sp,
                    fontWeight = FontWeight.Bold,
                    color = RvColor.White,
                )
                val parts = ROUTING_ACTIONS.mapNotNull { action ->
                    val n = profile.ruleCount(action)
                    if (n > 0) "$n $action" else null
                }
                if (parts.isNotEmpty()) {
                    Text(
                        text = parts.joinToString(" · "),
                        fontFamily = SegoeUi,
                        fontSize = 12.sp,
                        lineHeight = 16.sp,
                        fontWeight = FontWeight.SemiBold,
                        color = RvColor.Main,
                    )
                }
                if (profile.geositeUrl.isNotEmpty() || profile.geoipUrl.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.routing_sheet_geo),
                        fontFamily = SegoeUi,
                        fontSize = 11.sp,
                        lineHeight = 15.sp,
                        color = RvColor.description,
                    )
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
            ) {
                RvKitButton(
                    label = stringResource(R.string.routing_sheet_decline),
                    onClick = onDismiss,
                    variant = RvButtonVariant.Default,
                    enabled = !busy,
                    modifier = Modifier.weight(1f),
                )
                RvKitButton(
                    label = stringResource(R.string.routing_sheet_accept),
                    onClick = onAccept,
                    variant = RvButtonVariant.Green,
                    enabled = !busy,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}
