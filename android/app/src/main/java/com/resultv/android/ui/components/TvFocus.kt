package com.resultv.android.ui.components

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.isImeVisible
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.SheetState
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.resultv.android.theme.rvBorder
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.composed
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusProperties
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.drawOutline
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.translate
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.isTelevision

/**
 * Draws a high-contrast 2 dp focus outline on Android TV while remaining a
 * zero-cost no-op on phones. The stroke is drawn inset inside the element's
 * bounds after content so it is never clipped by parent containers or scroll
 * viewports and remains clearly legible in both dark and light themes.
 */
fun Modifier.tvFocusRing(
    shape: Shape = RoundedCornerShape(RvRadius.control),
    width: Dp = 2.dp,
    inset: Dp = 0.dp,
): Modifier = composed {
    if (!isTelevision()) return@composed this
    var focused by remember { mutableStateOf(false) }
    val color = RvColor.White
    this
        .onFocusChanged { focused = it.isFocused }
        .drawWithContent {
            drawContent()
            if (focused) {
                val strokePx = width.toPx()
                val half = strokePx / 2f + inset.toPx()
                val outline = shape.createOutline(
                    Size(
                        (size.width - half * 2f).coerceAtLeast(0f),
                        (size.height - half * 2f).coerceAtLeast(0f),
                    ),
                    layoutDirection,
                    this,
                )
                translate(left = half, top = half) {
                    drawOutline(
                        outline = outline,
                        color = color,
                        style = Stroke(width = strokePx),
                    )
                }
            }
        }
}

/**
 * Bridges D-pad focus between the fixed left TV navigation rail and the
 * active page in the right content pane.
 */
internal class TvNavBridge(
    val activeRailRequester: FocusRequester = FocusRequester(),
) {
    private var currentHandler: (() -> Unit)? = null
    var restoreLogsEntryFocus: Boolean by mutableStateOf(false)

    fun registerContentFocus(handler: () -> Unit): () -> Unit {
        currentHandler = handler
        return {
            if (currentHandler === handler) {
                currentHandler = null
            }
        }
    }

    fun focusRail() {
        runCatching { activeRailRequester.requestFocus() }
    }

    fun focusContent(): Boolean {
        val handler = currentHandler ?: return false
        handler()
        return true
    }
}

internal val LocalTvNavBridge = compositionLocalOf<TvNavBridge?> { null }

@Composable
internal fun ProvideTvNavBridge(bridge: TvNavBridge?, content: @Composable () -> Unit) {
    CompositionLocalProvider(LocalTvNavBridge provides bridge, content = content)
}

/**
 * Pure decision model for TV Back navigation at the top-level shell,
 * separate from Compose so it can be verified directly in unit tests.
 */
internal enum class TvBackOutcome {
    CloseOverlay,
    FocusRail,
    GoHome,
    ExitApp,
}

internal fun resolveTvBack(
    hasOverlay: Boolean,
    railHasFocus: Boolean,
    isHomeTab: Boolean,
): TvBackOutcome = when {
    hasOverlay -> TvBackOutcome.CloseOverlay
    !railHasFocus -> TvBackOutcome.FocusRail
    !isHomeTab -> TvBackOutcome.GoHome
    else -> TvBackOutcome.ExitApp
}

/**
 * On Android TV, prevents D-pad focus traversal from automatically opening
 * the on-screen keyboard when moving past a text field. The outer box takes
 * D-pad focus (with [tvFocusRing]) while the inner text input is non-focusable
 * until the user explicitly presses OK/Enter. Closing the keyboard or pressing
 * Back exits edit mode and restores focus right back onto the field wrapper
 * so the user can keep navigating down past the field instead of jumping back
 * to the side rail.
 *
 * On phones (`!isTelevision()`), renders [content] directly with no overhead.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun TvClickToEditBox(
    shape: Shape,
    modifier: Modifier = Modifier,
    content: @Composable (inputModifier: Modifier, readOnly: Boolean, onExitEdit: () -> Unit) -> Unit,
) {
    if (!isTelevision()) {
        content(modifier, false) {}
        return
    }
    var editing by remember { mutableStateOf(false) }
    var hadInputFocus by remember { mutableStateOf(false) }
    var imeWasVisible by remember { mutableStateOf(false) }
    var restoreWrapperFocus by remember { mutableStateOf(false) }
    val wrapperRequester = remember { FocusRequester() }
    val inputRequester = remember { FocusRequester() }
    val keyboard = LocalSoftwareKeyboardController.current
    val imeVisible = WindowInsets.isImeVisible

    LaunchedEffect(editing) {
        if (editing) {
            hadInputFocus = false
            imeWasVisible = false
            kotlinx.coroutines.delay(40)
            runCatching { inputRequester.requestFocus() }
            keyboard?.show()
        }
    }

    // When the user dismisses the TV soft keyboard (Back / Done on IME), exit
    // edit mode and put focus right back on the field wrapper so Down/Up work.
    LaunchedEffect(imeVisible, editing) {
        if (editing) {
            if (imeVisible) {
                imeWasVisible = true
            } else if (imeWasVisible) {
                editing = false
                imeWasVisible = false
                restoreWrapperFocus = true
            }
        } else {
            imeWasVisible = false
        }
    }

    LaunchedEffect(restoreWrapperFocus, editing) {
        if (restoreWrapperFocus && !editing) {
            kotlinx.coroutines.delay(40)
            runCatching { wrapperRequester.requestFocus() }
            restoreWrapperFocus = false
        }
    }

    val exitEdit: () -> Unit = {
        if (editing) {
            keyboard?.hide()
            editing = false
            imeWasVisible = false
            hadInputFocus = false
            restoreWrapperFocus = true
        }
    }

    BackHandler(enabled = editing) { exitEdit() }

    Box(
        modifier = modifier
            .then(
                if (!editing) {
                    Modifier
                        .focusRequester(wrapperRequester)
                        .clip(shape)
                        .tvFocusRing(shape)
                        .clickable { editing = true }
                } else {
                    Modifier
                }
            ),
    ) {
        val innerMod = Modifier
            .focusRequester(inputRequester)
            .focusProperties { canFocus = editing }
            .onFocusChanged { state ->
                if (state.isFocused) {
                    hadInputFocus = true
                } else if (editing && hadInputFocus) {
                    editing = false
                    hadInputFocus = false
                }
            }
        content(innerMod, !editing, exitEdit)
    }
}

/**
 * Renders a Material 3 [ModalBottomSheet] on phones, and a centered [Dialog]
 * panel on Android TV so D-pad focus scrolling up toward the close button can
 * never trigger the bottom sheet's swipe-to-dismiss drag gesture.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun RvModalSheet(
    onDismissRequest: () -> Unit,
    sheetState: SheetState,
    content: @Composable ColumnScope.() -> Unit,
) {
    if (isTelevision()) {
        val shape = RoundedCornerShape(24.dp)
        Dialog(
            onDismissRequest = onDismissRequest,
            properties = DialogProperties(usePlatformDefaultWidth = false),
        ) {
            Column(
                modifier = Modifier
                    .fillMaxWidth(0.72f)
                    .heightIn(max = 480.dp)
                    .clip(shape)
                    .background(RvColor.Black)
                    .rvBorder(shape),
                content = content,
            )
        }
    } else {
        ModalBottomSheet(
            onDismissRequest = onDismissRequest,
            modifier = Modifier.windowInsetsPadding(WindowInsets.statusBars),
            sheetState = sheetState,
            containerColor = RvColor.Black,
            dragHandle = { BottomSheetDefaults.DragHandle(width = 32.dp, height = 4.dp, color = RvColor.whiteA20) },
            content = content,
        )
    }
}
