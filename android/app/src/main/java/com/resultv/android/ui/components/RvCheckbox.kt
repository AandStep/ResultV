package com.resultv.android.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Check
import androidx.compose.material3.Icon
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.dp
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.rvBorder

/**
 * Флажок ResultV (Figma 6869:4959): квадрат 20×20 со скруглением 4;
 * включённый — `Main` с галочкой `OnAccent`, выключенный — прозрачный с
 * обводкой белым 20 %.
 */
@Composable
fun RvCheckbox(
    checked: Boolean,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(4.dp)
    Box(
        modifier = modifier
            .size(20.dp)
            .clip(shape)
            .background(if (checked) RvColor.Main else Color.Transparent)
            .rvBorder(if (checked) RvColor.Main else RvColor.whiteA50, shape, width = 1.5.dp),
        contentAlignment = Alignment.Center,
    ) {
        if (checked) {
            Icon(
                imageVector = Icons.Filled.Check,
                contentDescription = null,
                tint = RvColor.OnAccentGlyph,
                modifier = Modifier.size(14.dp),
            )
        }
    }
}
