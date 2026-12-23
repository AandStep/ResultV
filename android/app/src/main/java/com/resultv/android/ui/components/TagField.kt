package com.resultv.android.ui.components

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.isImeVisible
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusProperties
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import com.resultv.android.theme.isTelevision
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.key
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.resultv.android.R
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.rvBorder
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.RvSpace

/**
 * What one edit of a tag field's text box amounts to: the values it completed
 * and the draft left behind.
 */
internal data class TagDraftEdit(val draft: String, val commits: List<String>)

/**
 * Interpret freshly typed (or pasted) text as tag input.
 *
 * Whitespace is the separator, so a space commits what precedes it and a
 * pasted list commits every complete value in one go, leaving only the
 * unterminated tail in the draft. Runs of whitespace collapse rather than
 * committing empty values.
 *
 * Kept apart from the composable so the rule that decides what becomes a tag
 * is testable without a Compose harness.
 */
internal fun tagDraftEdit(text: String): TagDraftEdit {
    val cut = text.indexOfLast { it.isWhitespace() }
    if (cut < 0) return TagDraftEdit(text, emptyList())
    val committed = text.substring(0, cut + 1)
        .split(Regex("\\s+"))
        .filter { it.isNotEmpty() }
    return TagDraftEdit(text.substring(cut + 1), committed)
}

// Метрики скопированы из kit/TagField.css на ПК (Figma "ResultV" → App Design,
// ряд `SmartRules`), чтобы поле читалось одинаково на обеих платформах.
//
// Мобильный макет (Textarea, Figma 6869:4942): заливка Dark Grey, скругление
// 16, отступ 12, зазор 8, рамка фокуса Main-color 20 %; в покое только заливка.
// Тег (6869:5068): высота 26, Light Gray, капсула, подпись 10 Semibold
// белым 50 %, крестик 12.
private val FieldShape = RoundedCornerShape(16.dp)
private val FieldPadding = 12.dp
private val FieldGap = RvSpace.nest3
private val ChipShape = RoundedCornerShape(100.dp)

// В макете поле 140; здесь это минимум — под теги оно растёт.
private val FieldMinHeight = 140.dp

// Крестик рисуется в 14 dp, как на ПК, но мышиная цель там не годится для
// пальца — иконка живёт в прозрачном боксе побольше, а отступ тега справа
// уменьшен на ту же величину, чтобы видимая геометрия осталась прежней.
private val RemoveIconSize = 12.dp
private val RemoveTouchSize = 22.dp

// Ввод и плейсхолдер — 12 Semibold, межстрочный 1.4, как подсказка в макете.
private val TagTextStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 12.sp,
    fontWeight = FontWeight.SemiBold,
    lineHeight = 16.8.sp,
)

// Подпись тега — 10 Semibold, межстрочный 1.1.
private val ChipTextStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 10.sp,
    fontWeight = FontWeight.SemiBold,
    lineHeight = 11.sp,
)

/**
 * One field that looks like a text box and turns what is typed into chips —
 * the desktop's `TagField.jsx` / `TagField.css`.
 *
 * Shared behaviour with the desktop: the placeholder shows only while there is
 * nothing at all, a tap on empty space puts the caret in the input, and losing
 * focus commits rather than silently dropping what was typed.
 *
 * Touch-specific on top of it: space commits and keeps the keyboard up (the
 * natural way to type a list on a phone), Enter commits and dismisses it, and
 * backspace on an empty draft removes the last chip.
 *
 * The draft is hoisted rather than held inside, because callers show live hints
 * about what is being typed — the Rules screen warns that a half-typed pattern
 * would shadow an existing one, or that another tab already holds it.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun TagField(
    values: List<String>,
    draft: String,
    onDraftChange: (String) -> Unit,
    onCommit: (String) -> Unit,
    onRemove: (String) -> Unit,
    placeholder: String,
    modifier: Modifier = Modifier,
) {
    val keyboard = LocalSoftwareKeyboardController.current
    val tv = isTelevision()
    val focusRequester = remember { FocusRequester() }
    val wrapperRequester = remember { FocusRequester() }
    var focused by remember { mutableStateOf(false) }
    var tvEditing by remember { mutableStateOf(false) }
    var hadInputFocus by remember { mutableStateOf(false) }
    var imeWasVisible by remember { mutableStateOf(false) }
    var restoreWrapperFocus by remember { mutableStateOf(false) }
    val imeVisible = if (tv) WindowInsets.isImeVisible else false

    if (tv) {
        LaunchedEffect(tvEditing) {
            if (tvEditing) {
                hadInputFocus = false
                imeWasVisible = false
                kotlinx.coroutines.delay(40)
                runCatching { focusRequester.requestFocus() }
                keyboard?.show()
            }
        }
        LaunchedEffect(imeVisible, tvEditing) {
            if (tvEditing) {
                if (imeVisible) {
                    imeWasVisible = true
                } else if (imeWasVisible) {
                    tvEditing = false
                    imeWasVisible = false
                    restoreWrapperFocus = true
                }
            } else {
                imeWasVisible = false
            }
        }
        LaunchedEffect(restoreWrapperFocus, tvEditing) {
            if (restoreWrapperFocus && !tvEditing) {
                kotlinx.coroutines.delay(40)
                runCatching { wrapperRequester.requestFocus() }
                restoreWrapperFocus = false
            }
        }
        BackHandler(enabled = tvEditing) {
            keyboard?.hide()
            tvEditing = false
            imeWasVisible = false
            hadInputFocus = false
            restoreWrapperFocus = true
        }
    }

    // Committing on Enter and on focus loss both funnel through here so the
    // trim/empty rule lives in exactly one place.
    val commitDraft = {
        val value = draft.trim()
        if (value.isNotEmpty()) {
            onCommit(value)
            onDraftChange("")
        }
    }

    FlowRow(
        modifier = modifier
            .fillMaxWidth()
            .heightIn(min = FieldMinHeight)
            .clip(FieldShape)
            // На ПК три ступени: страница #141414 → поле #171717 → тег #1f1f1f.
            .background(RvColor.DarkGrey, FieldShape)
            // Рамка только в фокусе, как на ПК: в покое коробку держит заливка.
            .rvBorder(
                color = if (focused) RvColor.Main.copy(alpha = 0.2f) else Color.Transparent,
                shape = FieldShape,
            )
            .then(
                if (tv && !tvEditing) {
                    Modifier
                        .focusRequester(wrapperRequester)
                        .tvFocusRing(FieldShape)
                        .clickable { tvEditing = true }
                } else if (!tv) {
                    // A tap anywhere in the box focuses the input, the way the whole
                    // area of an ordinary text field is clickable.
                    Modifier.clickable(
                        interactionSource = remember { MutableInteractionSource() },
                        indication = null,
                    ) { focusRequester.requestFocus() }
                } else {
                    Modifier
                }
            )
            .padding(FieldPadding),
        horizontalArrangement = Arrangement.spacedBy(FieldGap),
        verticalArrangement = Arrangement.spacedBy(FieldGap),
    ) {
        values.forEach { value ->
            TagChip(label = value, onRemove = { onRemove(value) })
        }
        BasicTextField(
            value = draft,
            onValueChange = { text ->
                val edit = tagDraftEdit(text)
                edit.commits.forEach(onCommit)
                onDraftChange(edit.draft)
            },
            readOnly = tv && !tvEditing,
            modifier = Modifier
                // No explicit width: FlowRow hands the input whatever is left
                // on the row, so the caret continues after the last chip and
                // wraps to a fresh line only when the remainder gets too thin.
                .widthIn(min = 120.dp)
                .align(Alignment.CenterVertically)
                .focusRequester(focusRequester)
                .focusProperties { canFocus = !tv || tvEditing }
                .onFocusChanged {
                    focused = it.isFocused
                    if (tv) {
                        if (it.isFocused) {
                            hadInputFocus = true
                        } else if (tvEditing && hadInputFocus) {
                            tvEditing = false
                            hadInputFocus = false
                        }
                    }
                    if (!it.isFocused) commitDraft()
                }
                .onPreviewKeyEvent { event ->
                    val backspaceOnEmpty = event.type == KeyEventType.KeyDown &&
                        event.key == Key.Backspace &&
                        draft.isEmpty()
                    if (backspaceOnEmpty && values.isNotEmpty()) {
                        onRemove(values.last())
                        true
                    } else {
                        false
                    }
                },
            singleLine = true,
            textStyle = TagTextStyle.copy(color = RvColor.White),
            cursorBrush = SolidColor(RvColor.description),
            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
            keyboardActions = KeyboardActions(onDone = {
                commitDraft()
                keyboard?.hide()
                if (tv && tvEditing) {
                    tvEditing = false
                    imeWasVisible = false
                    hadInputFocus = false
                    restoreWrapperFocus = true
                }
            }),
            decorationBox = { inner ->
                // Подсказка лежит ПОД вводом, а не рядом с ним: в ряду она
                // занимала бы место и отодвигала каретку вправо от себя.
                Box(contentAlignment = Alignment.CenterStart) {
                    if (values.isEmpty() && draft.isEmpty()) {
                        Text(
                            placeholder,
                            style = TagTextStyle,
                            color = RvColor.tagPlaceholder,
                        )
                    }
                    inner()
                }
            },
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun RemovableTagList(values: List<String>, onRemove: (String) -> Unit, enabled: Boolean = true) {
    if (values.isEmpty()) return
    FlowRow(
        modifier = Modifier
            .fillMaxWidth()
            .background(RvColor.DarkGrey, FieldShape)
            .padding(FieldPadding),
        horizontalArrangement = Arrangement.spacedBy(FieldGap),
        verticalArrangement = Arrangement.spacedBy(FieldGap),
    ) {
        values.forEach { value ->
            TagChip(label = value, onRemove = { onRemove(value) }, enabled = enabled)
        }
    }
}

@Composable
private fun TagChip(label: String, onRemove: () -> Unit, enabled: Boolean = true) {
    Row(
        modifier = Modifier
            .heightIn(min = 26.dp)
            .background(RvColor.tagChipFill, ChipShape)
            .border(width = 1.dp, color = RvColor.chipOutline, shape = ChipShape)
            // Прозрачное поле крестика (22) шире иконки (12) на 5 с каждой
            // стороны: справа 10 − 5, и между подписью и глифом те же 6 − 5.
            .padding(start = 10.dp, end = 5.dp, top = 3.dp, bottom = 3.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(1.dp),
    ) {
        Text(
            label,
            style = ChipTextStyle,
            color = RvColor.description,
        )
        Box(
            modifier = Modifier
                .size(RemoveTouchSize)
                .clickable(
                    enabled = enabled,
                    interactionSource = remember { MutableInteractionSource() },
                    indication = null,
                    onClick = onRemove,
                ),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                Icons.Outlined.Close,
                contentDescription = stringResource(R.string.action_remove),
                tint = RvColor.description,
                modifier = Modifier.size(RemoveIconSize).alpha(if (enabled) 1f else 0.5f),
            )
        }
    }
}
