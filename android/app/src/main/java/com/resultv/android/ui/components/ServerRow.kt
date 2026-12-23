package com.resultv.android.ui.components

import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.FlowRowOverflow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Bolt
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.Public
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.PlatformTextStyle
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.dp
import com.resultv.android.theme.SegoeUi
import androidx.compose.ui.unit.sp
import androidx.compose.ui.unit.em
import com.resultv.android.R
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvMotion
import com.resultv.android.theme.RvPalette
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.rvBorder

internal data class ProtocolBadgeColors(val fill: Color, val text: Color)

internal fun protocolBadgeColors(colors: RvPalette, first: Boolean, accent: HomeLook): ProtocolBadgeColors {
    val fill = when (accent) {
        HomeLook.Idle -> when {
            !colors.isDark -> if (first) colors.Grey else colors.LightGray
            first -> colors.LightGray
            else -> colors.lightGrayA50
        }
        HomeLook.Processing -> if (first) colors.warningA10 else colors.warningA20
        HomeLook.Success -> if (first) colors.mainA10 else colors.secondA10
        HomeLook.Error -> if (first) colors.errorsA10 else colors.errorsA20
    }
    val text = when (accent) {
        HomeLook.Idle -> colors.description
        HomeLook.Processing -> colors.badgeWarningText
        HomeLook.Success -> if (first && colors.isDark) colors.Main else colors.badgeSuccessText
        HomeLook.Error -> colors.badgeErrorText
    }
    return ProtocolBadgeColors(fill, text)
}

/**
 * Бейдж протокола — перенос `Badge` (Figma 6503:3035) из кита ПК.
 *
 * Первый бейдж ярче остальных: в макете это два разных варианта, First и
 * Second. Разрядка 2 % — правило дизайнера поверх макета: имена протоколов
 * набраны латиницей в верхнем регистре и без неё слипаются.
 */
@Composable
fun ProtocolBadge(text: String, first: Boolean, accent: HomeLook, compact: Boolean = false) {
    // Бейдж — часть плитки флага по волне: обе меняют цвет с одной и той же
    // задержкой WaveStep.Card, иначе подсветка карточки распадалась бы на
    // два разновременных пятна.
    val waveEnabled = rememberWaveEnabled()
    val delay = if (waveEnabled) {
        waveDelayMillis(WaveStep.Card, connected = accent == HomeLook.Success)
    } else 0
    val spec = tween<Color>(RvMotion.durationMillis, delay, RvMotion.easing)

    val palette = RvColor
    val badge = protocolBadgeColors(palette, first, accent)
    val bg by animateColorAsState(targetValue = badge.fill, animationSpec = spec, label = "badgeBg")
    val fg by animateColorAsState(targetValue = badge.text, animationSpec = spec, label = "badgeFg")
    // На белой карточке и светлой группе нейтральные заливки совпадают с фоном.
    val outline = if (accent == HomeLook.Idle) palette.chipOutline else Color.Transparent

    if (compact) {
        Text(
            text = text,
            style = CompactBadgeStyle,
            color = if (first) fg else fg.copy(alpha = 0.72f),
            maxLines = 1,
        )
        return
    }
    RvBadgeSurface(text, bg, fg, outline)
}

/**
 * Компактная строка протоколов без капсул: цвет текста отражает состояние
 * подключения, между протоколами стоят маленькие точки-разделители.
 */
@Composable
internal fun CompactProtocolLine(badges: List<String>, accent: HomeLook, header: Boolean = false) {
    val waveEnabled = rememberWaveEnabled()
    val delay = if (waveEnabled) {
        waveDelayMillis(WaveStep.Card, connected = accent == HomeLook.Success)
    } else 0
    val spec = tween<Color>(RvMotion.durationMillis, delay, RvMotion.easing)
    val palette = RvColor
    val primaryColor by animateColorAsState(
        targetValue = protocolBadgeColors(palette, first = true, accent = accent).text,
        animationSpec = spec,
        label = "compactProtoFg",
    )
    val secondaryColor = primaryColor.copy(alpha = 0.72f)
    val dotColor = if (accent == HomeLook.Idle) palette.whiteA20 else primaryColor.copy(alpha = 0.45f)
    val labelStyle = if (header) CompactHeaderBadgeStyle else CompactBadgeStyle
    val dotStyle = if (header) CompactHeaderDotStyle else CompactDotStyle

    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(if (header) 5.dp else 4.dp),
    ) {
        badges.forEachIndexed { i, label ->
            if (i > 0) {
                Text(
                    text = "•",
                    style = dotStyle,
                    color = dotColor,
                    maxLines = 1,
                )
            }
            Text(
                text = label,
                style = labelStyle,
                color = if (i == 0) primaryColor else secondaryColor,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

/** The desktop subscription preview uses Badge First for every count. */
@Composable
internal fun SubscriptionCountBadge(text: String, section: Boolean) {
    val colors = RvColor
    RvBadgeSurface(
        text,
        if (section) colors.LightGray else colors.mainA10,
        if (section) colors.whiteA50 else colors.Main,
    )
}

@Composable
private fun RvBadgeSurface(
    text: String,
    bg: Color,
    fg: Color,
    outline: Color = Color.Transparent,
) {
    val shape = RoundedCornerShape(percent = 50)
    Box(
        modifier = Modifier
            .heightIn(min = 20.dp)
            .clip(shape)
            .background(bg)
            .border(width = 1.dp, color = outline, shape = shape)
            .padding(horizontal = 6.dp, vertical = 2.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = text,
            style = MaterialTheme.typography.labelSmall,
            fontWeight = FontWeight.SemiBold,
            letterSpacing = 0.02.em,
            color = fg,
            maxLines = 1,
        )
    }
}

/**
 * Плитка флага/молнии/глобуса — общий блок шапки карточки (`ActiveProfileRow`
 * в `HomeScreen.kt`) и строки списка ([ServerRow]). На ПК это один компонент
 * кита, `Flag` (`frontend/src/components/kit/Flag.jsx`), который принимает
 * `size` («md»/«sm») и `status` и которым пользуются и шапка, и строка
 * (`ServerItem.jsx`); здесь то же самое, но параметром — [size]/[glyph]
 * задают разницу в масштабе, а не превращают компонент в две копии. Задача 9
 * начала их расходиться по пикселям (48/44, 24/22) именно потому, что копии
 * были раздельные — общий composable убирает саму возможность разъехаться.
 *
 * Случай «профиль не выбран» отдельной ветки не требует: он совпадает со
 * «страны нет и это не авто» — просто передайте `isAuto = false,
 * countryCode = null`.
 */
@Composable
fun ProfileTile(
    accent: HomeLook,
    isAuto: Boolean,
    countryCode: String?,
    size: Dp,
    glyph: Dp,
    flagStyle: TextStyle,
    transparentTile: Boolean = false,
    cornerRadius: Dp = RvRadius.chip,
) {
    val tile = if (transparentTile) {
        Color.Transparent
    } else when (accent) {
        HomeLook.Success -> RvColor.mainA10
        HomeLook.Processing -> RvColor.warningA10
        HomeLook.Error -> RvColor.errorsA10
        HomeLook.Idle -> if (RvColor.isDark) RvColor.LightGray else RvColor.Grey
    }
    val connected = accent == HomeLook.Success
    val waveEnabled = rememberWaveEnabled()
    val tileColor by animateColorAsState(
        targetValue = tile,
        animationSpec = tween(
            durationMillis = RvMotion.durationMillis,
            delayMillis = if (waveEnabled) waveDelayMillis(WaveStep.Card, connected) else 0,
            easing = RvMotion.easing,
        ),
        label = "rowTile",
    )
    Box(
        modifier = Modifier
            .size(size)
            .clip(RoundedCornerShape(cornerRadius))
            .background(tileColor),
        contentAlignment = Alignment.Center,
    ) {
        when {
            isAuto && countryCode == null -> Icon(
                imageVector = Icons.Filled.Bolt,
                contentDescription = null,
                tint = if (accent == HomeLook.Idle) RvColor.Second else RvColor.Main,
                modifier = Modifier.size(glyph),
            )
            countryCode != null -> {
                // Флаги — иконки, а не текст: системный масштаб шрифта не должен
                // их раздувать (иначе на 1.5x–2x флаг вылезает из своей плитки).
                val density = LocalDensity.current
                val fixedFlagStyle = with(density) {
                    flagStyle.copy(
                        fontSize = if (flagStyle.fontSize != TextUnit.Unspecified) {
                            flagStyle.fontSize.value.dp.toSp()
                        } else {
                            flagStyle.fontSize
                        },
                        lineHeight = if (flagStyle.lineHeight != TextUnit.Unspecified) {
                            flagStyle.lineHeight.value.dp.toSp()
                        } else {
                            flagStyle.lineHeight
                        },
                    )
                }
                Text(
                    text = flagFromCountry(countryCode),
                    style = fixedFlagStyle,
                    maxLines = 1,
                    softWrap = false,
                )
            }
            else -> Icon(
                imageVector = Icons.Outlined.Public,
                contentDescription = null,
                tint = RvColor.whiteA50,
                modifier = Modifier.size(glyph),
            )
        }
    }
}

/**
 * Строка сервера/профиля — используется селектором на главном экране и
 * списком «Прокси». Протокол показан бейджами над именем (перенос вида
 * ПК — Figma ServerItem); подключённая строка отмечена подложкой строки и
 * зелёным цветом плитки флага/бейджей, а не цветом имени
 * (ResultV-dev ServerItem.css:86-96).
 */
@OptIn(ExperimentalFoundationApi::class, ExperimentalLayoutApi::class)
@Composable
fun ServerRow(
    name: String,
    badges: List<String>,
    countryCode: String?,
    isAuto: Boolean,
    isActive: Boolean,
    isFavorite: Boolean,
    onClick: () -> Unit,
    /** Подсветка плитки флага и бейджей под состояние подключения. */
    accent: HomeLook = HomeLook.Idle,
    /**
     * Заливка строки в покое и заливка активной строки — параметром, а не
     * зашитым цветом. На главной строки лежат прямо на чёрной карточке
     * (RvColor.Black), и собственная подложка там уместна; на «Прокси» те же
     * строки лежат внутри уже закрашенных серых блоков подписок, и та же
     * подложка читается лишним тёмным прямоугольником поверх блока. Один и
     * тот же цвет не может быть верным в обоих местах, поэтому решает
     * вызывающий: главная не передаёт ничего и получает старое поведение,
     * «Прокси» передаёт прозрачный `surface` и лёгкий `activeSurface`.
     */
    surface: Color = RvColor.Black.copy(alpha = 0.7f),
    activeSurface: Color = RvColor.DarkGrey,
    trailing: @Composable (() -> Unit)? = null,
    /** Latest ping in milliseconds when reachable, or null otherwise. */
    latencyMs: Int? = null,
    /**
     * Failure kind ("timeout", "connection_refused", …) when the server was
     * probed but is unreachable; null when it has a latency or hasn't been
     * probed yet. Renders as a text label ("Timeout"/"Refused"/…) instead of
     * leaving an endless spinner.
     */
    offlineReason: String? = null,
    /**
     * True while a user-triggered ping refresh for this row is in flight.
     * Forces the spinner even when [latencyMs] is non-null, so re-pinging
     * already-pinged servers gives visible feedback.
     */
    isLoading: Boolean = false,
    /** Long-press handler — used by Proxies to open the edit sheet. */
    onLongClick: (() -> Unit)? = null,
    /** Однострочный компактный вид (Настройки → Оформление → Компактный список). */
    compact: Boolean = false,
    /** Последняя строка карточки — компенсирует нижнее скругление в компактном режиме. */
    isLast: Boolean = false,
) {
    // Подключённый сервер выходит из прозрачности на ту же подложку, что и
    // остальные строки под касанием, — по ней его и находят глазами среди
    // прочих (ResultV-dev ServerItem.css:86-96). В компактном режиме на активную
    // и статусную строку дополнительно ложится боковой градиент слева (как на ПК,
    // ServerItem.css:384-394).
    val bg = if (isActive) activeSurface else surface
    val sideGradient = if (compact) {
        when {
            accent == HomeLook.Processing -> Brush.horizontalGradient(
                0f to RvColor.warningA08,
                0.45f to Color.Transparent,
            )
            accent == HomeLook.Error -> Brush.horizontalGradient(
                0f to RvColor.errorsA08,
                0.45f to Color.Transparent,
            )
            accent == HomeLook.Success -> Brush.horizontalGradient(
                0f to RvColor.mainA10,
                0.45f to Color.Transparent,
            )
            isActive -> Brush.horizontalGradient(
                0f to RvColor.whiteA07,
                0.45f to Color.Transparent,
            )
            else -> null
        }
    } else null

    Row(
        // Метрики — ServerItem мобильного макета (Figma 6864:4978); в компактном
        // режиме уменьшены кегль, бейджи и отступы, но протоколы остаются над именем.
        modifier = Modifier
            .fillMaxWidth()
            .background(bg)
            .then(if (sideGradient != null) Modifier.background(sideGradient) else Modifier)
            .tvFocusRing(RoundedCornerShape(RvRadius.control))
            .let { base ->
                if (onLongClick != null)
                    base.combinedClickable(onClick = onClick, onLongClick = onLongClick)
                else
                    base.clickable(onClick = onClick)
            }
            .padding(
                start = if (compact) 9.dp else 13.dp,
                end = if (compact) 10.dp else 13.dp,
                top = if (compact) 7.dp else 11.dp,
                bottom = when {
                    compact && isLast -> 10.dp
                    compact -> 7.dp
                    else -> 11.dp
                },
            ),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(if (compact) 7.dp else 10.dp),
    ) {
        ProfileTile(
            accent = accent,
            isAuto = isAuto,
            countryCode = countryCode,
            size = if (compact) 24.dp else 40.dp,
            glyph = if (compact) 18.dp else 20.dp,
            flagStyle = if (compact) CompactFlagStyle else NormalRowFlagStyle,
            transparentTile = compact,
            cornerRadius = if (compact) 7.dp else 10.dp,
        )

        val shown = if (isAuto) listOf(stringResource(R.string.badge_auto)) else badges
        Column(
            modifier = Modifier
                .weight(1f)
                .then(if (compact) Modifier.offset(y = (-0.5).dp) else Modifier),
            verticalArrangement = Arrangement.spacedBy(if (compact) 1.5.dp else 0.dp),
        ) {
            if (shown.isNotEmpty()) {
                if (compact) {
                    CompactProtocolLine(badges = shown, accent = accent)
                } else {
                    // Бейджи в одну строку — переносить их на вторую нельзя,
                    // строка тогда выросла бы. На 360dp три бейджа
                    // (обычная связка вроде VLESS + Reality + XHTTP) не
                    // помещаются рядом с плиткой флага, звездой и задержкой —
                    // без ограничения третий чип рисуется поверх соседей,
                    // Row в Compose сам не обрезает переполнение. maxLines = 1
                    // + Clip показывают столько целых бейджей, сколько влезает,
                    // и обрубают по границе чипа, а не посреди него.
                    FlowRow(
                        maxItemsInEachRow = Int.MAX_VALUE,
                        maxLines = 1,
                        overflow = FlowRowOverflow.Clip,
                        horizontalArrangement = Arrangement.spacedBy(RvSpace.xs),
                    ) {
                        shown.forEachIndexed { i, b ->
                            ProtocolBadge(text = b, first = i == 0, accent = accent)
                        }
                    }
                }
            }
            Text(
                text = name,
                color = if (compact && !isActive && accent == HomeLook.Idle && RvColor.isDark) RvColor.whiteA80 else RvColor.White,
                style = if (compact) CompactTitleStyle else NormalRowTitleStyle,
                lineHeight = if (compact) 14.5.sp else 18.sp,
                fontWeight = FontWeight.Bold,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                // В обычном режиме имя сдвинуто на 5 вровень с текстом капсулы;
                // в компактном капсул нет, поэтому выравнивание строго по левому краю.
                modifier = if (compact) Modifier else Modifier.padding(start = 5.dp),
            )
        }

        // Favourite marker — small star inline next to ping when set.
        // Toggle moved to the long-press sheet, so no IconButton here.
        if (isFavorite) {
            Icon(
                imageVector = Icons.Filled.Star,
                contentDescription = stringResource(R.string.action_unfavorite),
                tint = RvColor.Warning,
                modifier = Modifier.size(14.dp),
            )
        }

        // Latency reading. Precedence:
        //  1. in-flight refresh → spinner (visible feedback on re-ping)
        //  2. reachable → "N ms" (or "Online" for an RTT-less UDP probe)
        //  3. probed but unreachable → text reason ("Timeout"/"Refused"/…)
        //  4. not yet probed → spinner
        // Задержка набрана одним цветом, как на ПК: белым 50 %. Цветовая
        // шкала по порогам снята осознанно, см. P-4 спеки.
        when {
            isLoading -> androidx.compose.material3.CircularProgressIndicator(
                modifier = Modifier.size(14.dp),
                color = RvColor.description,
                strokeWidth = 2.dp,
            )
            latencyMs != null -> Text(
                text = if (latencyMs <= 0) stringResource(R.string.ping_online)
                else stringResource(R.string.ping_ms, latencyMs),
                style = PingStyle,
                color = RvColor.description,
            )
            offlineReason != null -> Text(
                text = offlineLabel(offlineReason),
                style = PingStyle,
                color = RvColor.Errors,
            )
            else -> androidx.compose.material3.CircularProgressIndicator(
                modifier = Modifier.size(14.dp),
                color = RvColor.description,
                strokeWidth = 2.dp,
            )
        }

        if (trailing != null) trailing()
    }
}

/** Задержка в строке: 10 Medium, межстрочный 1.1 — как в макете. */
private val PingStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 10.sp,
    lineHeight = 11.sp,
    fontWeight = FontWeight.Medium,
)

@Suppress("DEPRECATION")
private val CompactBadgeStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 9.5.sp,
    lineHeight = 11.sp,
    fontWeight = FontWeight.SemiBold,
    letterSpacing = 0.02.em,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
private val CompactDotStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 8.sp,
    lineHeight = 11.sp,
    fontWeight = FontWeight.Bold,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
private val CompactHeaderBadgeStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 10.5.sp,
    lineHeight = 12.sp,
    fontWeight = FontWeight.SemiBold,
    letterSpacing = 0.02.em,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
private val CompactHeaderDotStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 9.sp,
    lineHeight = 12.sp,
    fontWeight = FontWeight.Bold,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
internal val CompactTitleStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 12.5.sp,
    lineHeight = 14.5.sp,
    fontWeight = FontWeight.Bold,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
internal val CompactHeaderTitleStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 14.5.sp,
    lineHeight = 17.sp,
    fontWeight = FontWeight.Bold,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
internal val CompactFlagStyle = TextStyle(
    fontSize = 18.sp,
    lineHeight = 20.sp,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

@Suppress("DEPRECATION")
internal val CompactHeaderFlagStyle = TextStyle(
    fontSize = 21.sp,
    lineHeight = 23.sp,
    platformStyle = PlatformTextStyle(includeFontPadding = false),
)

private val NormalRowTitleStyle = TextStyle(
    fontFamily = SegoeUi,
    fontSize = 14.5.sp,
    lineHeight = 18.sp,
    fontWeight = FontWeight.Bold,
)

private val NormalRowFlagStyle = TextStyle(
    fontSize = 20.sp,
    lineHeight = 22.sp,
)

/**
 * Map a probe failure [reason] to a short localized label. Mirrors the
 * desktop's pingResultToLabel vocabulary so both clients read the same.
 */
@Composable
private fun offlineLabel(reason: String): String = stringResource(
    when (reason) {
        "timeout" -> R.string.ping_timeout
        "connection_refused" -> R.string.ping_refused
        "network_unreachable", "no_route_to_host" -> R.string.ping_unreachable
        "connection_closed" -> R.string.ping_closed
        "error", "probe_error" -> R.string.ping_error
        // Причины новых типов пробы. «Нет ICMP» — это про сокет, а не про
        // узел: путать их значит отправить человека чинить не то.
        "icmp_unavailable" -> R.string.ping_no_icmp
        "unsupported_for_protocol" -> R.string.ping_not_applicable
        "bad_test_url" -> R.string.ping_bad_url
        "proxy_auth_required" -> R.string.ping_auth
        "engine_start_failed", "engine_config_failed" -> R.string.ping_engine_failed
        "tls_certificate_pin_failed" -> R.string.log_tls_certificate_pin_failed
        else -> R.string.ping_unavailable
    }
)

/** Convert a 2-letter ISO country code to the corresponding flag emoji. */
fun flagFromCountry(code: String): String {
    if (code.length != 2) return "🌐"
    val upper = code.uppercase()
    val a = 0x1F1E6 - 'A'.code + upper[0].code
    val b = 0x1F1E6 - 'A'.code + upper[1].code
    return runCatching {
        String(Character.toChars(a)) + String(Character.toChars(b))
    }.getOrDefault("🌐")
}
