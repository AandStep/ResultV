package com.resultv.android.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.IntRect
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Popup
import androidx.compose.ui.window.PopupPositionProvider
import androidx.compose.ui.window.PopupProperties
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.rvBorder

/**
 * Позиционирование выпадающего меню рядом с кнопкой-якорем: открывается под
 * якорем (или над ним, если снизу не хватает места), выравниваясь по правому
 * краю якоря и не вылезая за экран. Используется с [Popup] вместо Material3
 * `DropdownMenu`, потому что M3 навязывает свои 8 dp отступа сверху и снизу.
 */
private class RvMenuPositionProvider(
    private val verticalMarginPx: Int,
    private val edgeMarginPx: Int,
) : PopupPositionProvider {
    override fun calculatePosition(
        anchorBounds: IntRect,
        windowSize: IntSize,
        layoutDirection: LayoutDirection,
        popupContentSize: IntSize,
    ): IntOffset {
        val x = if (layoutDirection == LayoutDirection.Ltr) {
            (anchorBounds.right - popupContentSize.width)
                .coerceIn(edgeMarginPx, (windowSize.width - popupContentSize.width - edgeMarginPx).coerceAtLeast(edgeMarginPx))
        } else {
            anchorBounds.left
                .coerceIn(edgeMarginPx, (windowSize.width - popupContentSize.width - edgeMarginPx).coerceAtLeast(edgeMarginPx))
        }
        val belowY = anchorBounds.bottom + verticalMarginPx
        val aboveY = anchorBounds.top - popupContentSize.height - verticalMarginPx
        val y = when {
            belowY + popupContentSize.height + edgeMarginPx <= windowSize.height -> belowY
            aboveY >= edgeMarginPx -> aboveY
            else -> (windowSize.height - popupContentSize.height - edgeMarginPx).coerceAtLeast(edgeMarginPx)
        }
        return IntOffset(x, y)
    }
}

/**
 * Выпадающее меню в стиле ResultV — перенос `Select.css` (Figma 6799:4963)
 * с ПК: поверхность `DarkGrey`, скругление 16, обводка белым 10 %, без
 * верхнего/нижнего отступа контейнера; строки идут от края до края с
 * разделителем белым 10 %, текст всегда белый Bold, а выбранное значение
 * выделено только заливкой `LightGray`.
 */
@Composable
fun <T> RvSelectMenu(
    expanded: Boolean,
    onDismissRequest: () -> Unit,
    options: List<Pair<T, String>>,
    selected: T,
    onSelect: (T) -> Unit,
    minWidth: Dp = 156.dp,
) {
    if (!expanded) return
    val density = LocalDensity.current
    val positionProvider = remember(density) {
        with(density) { RvMenuPositionProvider(verticalMarginPx = 6.dp.roundToPx(), edgeMarginPx = 12.dp.roundToPx()) }
    }
    val shape = RoundedCornerShape(16.dp)
    Popup(
        popupPositionProvider = positionProvider,
        onDismissRequest = onDismissRequest,
        properties = PopupProperties(focusable = true),
    ) {
        Column(
            modifier = Modifier
                .width(IntrinsicSize.Max)
                .widthIn(min = minWidth, max = 280.dp)
                .heightIn(max = 360.dp)
                .shadow(elevation = 12.dp, shape = shape, clip = false)
                .clip(shape)
                .background(RvColor.DarkGrey)
                .rvBorder(RvColor.whiteA10, shape)
                .verticalScroll(rememberScrollState()),
        ) {
            options.forEachIndexed { index, (key, label) ->
                if (index > 0) {
                    HorizontalDivider(thickness = 1.dp, color = RvColor.whiteA10)
                }
                val isCurrent = key == selected
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(min = 48.dp)
                        .background(if (isCurrent) RvColor.LightGray else Color.Transparent)
                        .tvFocusRing(RoundedCornerShape(4.dp))
                        .clickable(role = Role.Button) {
                            onDismissRequest()
                            onSelect(key)
                        }
                        .padding(horizontal = 16.dp, vertical = 14.dp),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    Text(
                        text = label,
                        style = RvButtonLabel,
                        fontWeight = FontWeight.Bold,
                        color = RvColor.White,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

/**
 * Меню порядка серверов в стиле ResultV — перенос `SortMenu.css` с ПК:
 * поверхность `Grey`, скругление 14, обводка белым 10 %, внутренний отступ 4,
 * пункты со скруглением 8; выбранный пункт подсвечен `mainA10` и `Main`.
 */
@Composable
fun <T> RvSortPopup(
    expanded: Boolean,
    onDismissRequest: () -> Unit,
    options: List<Pair<T, String>>,
    selected: T,
    onSelect: (T) -> Unit,
    minWidth: Dp = 176.dp,
) {
    if (!expanded) return
    val density = LocalDensity.current
    val positionProvider = remember(density) {
        with(density) { RvMenuPositionProvider(verticalMarginPx = 6.dp.roundToPx(), edgeMarginPx = 12.dp.roundToPx()) }
    }
    val shape = RoundedCornerShape(14.dp)
    val itemShape = RoundedCornerShape(8.dp)
    Popup(
        popupPositionProvider = positionProvider,
        onDismissRequest = onDismissRequest,
        properties = PopupProperties(focusable = true),
    ) {
        Column(
            modifier = Modifier
                .width(IntrinsicSize.Max)
                .widthIn(min = minWidth, max = 260.dp)
                .shadow(elevation = 12.dp, shape = shape, clip = false)
                .clip(shape)
                .background(RvColor.Grey)
                .rvBorder(RvColor.whiteA10, shape)
                .padding(4.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            options.forEach { (key, label) ->
                val isCurrent = key == selected
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(min = 40.dp)
                        .clip(itemShape)
                        .background(if (isCurrent) RvColor.mainA10 else Color.Transparent)
                        .tvFocusRing(itemShape)
                        .clickable(role = Role.Button) {
                            onDismissRequest()
                            onSelect(key)
                        }
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    Text(
                        text = label,
                        style = RvButtonLabel,
                        fontWeight = if (isCurrent) FontWeight.Bold else FontWeight.SemiBold,
                        color = if (isCurrent) RvColor.Main else RvColor.whiteA50,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}
