package com.resultv.android.ui.components

import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Indication
import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsPressedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.painter.Painter
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvIcon
import com.resultv.android.theme.RvMotion
import com.resultv.android.theme.paletteFor
import com.resultv.android.theme.rvBorderBrush
import com.resultv.android.theme.rvPress
import com.resultv.android.theme.RvBorderBrush
import androidx.compose.ui.graphics.Brush
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi

/** Подпись кнопок и чипов мобильного макета: 12, межстрочный 1.3. Вес — у вызова. */
val RvButtonLabel = TextStyle(fontFamily = SegoeUi, fontSize = 12.sp, lineHeight = 15.6.sp)

/**
 * Кнопка мобильного макета (компонент `Button` кита): высота 52, скругление
 * 16, заливка и обводка задаются вызовом — зелёная (Main 10 %), серая (Grey с
 * белой 10 %) или выбранная (Main 50 %). Выключенная — та же кнопка на 50 %.
 */
@Composable
fun RvButton(
    onClick: () -> Unit,
    fill: Color,
    outline: Brush,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    interactionSource: MutableInteractionSource? = null,
    indication: Indication? = LocalIndication.current,
    pressed: Boolean = false,
    contentPadding: PaddingValues = PaddingValues(0.dp),
    content: @Composable RowScope.() -> Unit,
) {
    val shape = RoundedCornerShape(16.dp)
    Row(
        modifier = modifier
            .heightIn(min = 52.dp)
            .alpha(if (enabled) 1f else 0.5f)
            .rvPress(pressed, shape)
            .background(fill)
            .border(1.dp, outline, shape)
            .tvFocusRing(shape)
            .clickable(interactionSource, indication, enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(contentPadding),
        horizontalArrangement = Arrangement.spacedBy(RvSpace.xs, Alignment.CenterHorizontally),
        verticalAlignment = Alignment.CenterVertically,
        content = content,
    )
}

internal enum class RvButtonVariant { Default, Green, Red }

/** Default, Green, and Red variants of the desktop kit's Button on the mobile grid. */
@Composable
internal fun RvKitButton(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    variant: RvButtonVariant = RvButtonVariant.Default,
    enabled: Boolean = true,
    icon: Painter? = null,
    iconOnly: Boolean = false,
    iconTint: Color? = null,
) {
    val source = remember { MutableInteractionSource() }
    val pressed by source.collectIsPressedAsState()
    val colors = RvColor
    val active = enabled && pressed
    val fill by animateColorAsState(
        when {
            variant == RvButtonVariant.Green && active -> colors.mainA20
            variant == RvButtonVariant.Green -> colors.mainA10
            variant == RvButtonVariant.Red && active -> colors.errorsA20
            variant == RvButtonVariant.Red -> colors.errorsA10
            active -> colors.DarkGrey
            else -> colors.Grey
        },
        animationSpec = tween(RvMotion.durationMillis, easing = RvMotion.easing),
        label = "kitButtonFill",
    )
    val text = when (variant) {
        RvButtonVariant.Green -> colors.Main
        RvButtonVariant.Red -> colors.Errors
        RvButtonVariant.Default -> colors.whiteA80
    }
    val outline = when (variant) {
        RvButtonVariant.Green -> SolidColor(colors.mainA10)
        RvButtonVariant.Red -> SolidColor(colors.errorsA10)
        RvButtonVariant.Default -> RvBorderBrush
    }
    RvButton(
        onClick = onClick,
        fill = fill,
        outline = outline,
        modifier = modifier,
        enabled = enabled,
        interactionSource = source,
        indication = null,
        pressed = active,
        contentPadding = PaddingValues(horizontal = if (iconOnly) 0.dp else RvSpace.nest1),
    ) {
        if (icon != null) Icon(icon, if (iconOnly) label else null, Modifier.size(RvIcon.glyph), tint = iconTint ?: text)
        if (!iconOnly) Text(
            label,
            style = RvButtonLabel,
            fontWeight = FontWeight.Bold,
            color = text,
            textAlign = TextAlign.Center,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/** Цвета кнопок макета: зелёная — основное действие, серая — второстепенное. */
object RvButtonColors {
    val greenFill = paletteFor(dark = true).mainA10
    val greenOutline: Brush = rvBorderBrush(greenFill)
    val greenSelected = paletteFor(dark = true).mainA50
    val greyFill: Color
        @Composable get() = RvColor.Grey
    val greyOutline: Brush
        @Composable get() = RvBorderBrush
}
