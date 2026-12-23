package com.resultv.android.ui.components

import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.PlatformTextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.resultv.android.BuildConfig
import com.resultv.android.R
import com.resultv.android.theme.isTelevision
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvIcon
import com.resultv.android.theme.RvMotion
import com.resultv.android.theme.RvRadius
import com.resultv.android.theme.SegoeUi
import com.resultv.android.vpn.VpnState
import com.resultv.android.vpn.VpnStatus

/**
 * Шапка главной — перенос `Header` (Figma 6521:263) из кита ПК.
 *
 * На ПК это один ряд: слева плашка времени, по центру заголовок стилем H1,
 * справа сайт и телеграм. На 360 dp «Что-то пошло не так» между плашкой и
 * двумя иконками не помещается, поэтому здесь два ряда: служебный сверху,
 * заголовок под ним во всю ширину. Заголовок при этом центрируется честно,
 * а не «по остатку», как на ПК.
 *
 * Логотип остаётся, слова «ResultV» больше нет: на ПК его в шапке не было
 * вовсе, оно жило в сайдбаре, которого на телефоне нет.
 *
 * Подзаголовка нет ни в одном состоянии.
 */
@Composable
fun HomeHeader(
    onOpenWebsite: () -> Unit,
    onOpenTelegram: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Column(
        modifier = modifier
            .fillMaxWidth()
            .background(RvColor.Black)
            .windowInsetsPadding(WindowInsets.statusBars)
            // Макет: поле страницы 12, ряд значков 30. Кнопки здесь 40 ради
            // пальца, поэтому сверху 12 − 5, а их лишние 8 справа уходят
            // сдвигом ряда — край глифа ложится на поле страницы, как в макете.
            .padding(start = HeaderLook.page, end = HeaderLook.page, top = HeaderLook.page - 5.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth().heightIn(min = HeaderLook.touch),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            // Логотип и версия приложения через 8 (Figma 6955:5010).
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                androidx.compose.foundation.Image(
                    painter = painterResource(R.drawable.resultv_logo),
                    contentDescription = null,
                    modifier = Modifier.size(width = 24.dp, height = 30.dp),
                )
                Text(
                    text = "v${BuildConfig.VERSION_NAME}",
                    fontFamily = SegoeUi,
                    fontWeight = FontWeight.SemiBold,
                    fontSize = 12.sp,
                    lineHeight = 13.2.sp,
                    color = RvColor.description,
                    maxLines = 1,
                )
            }
            Spacer(Modifier.weight(1f))
            IconButton(
                onClick = onOpenWebsite,
                modifier = Modifier.size(HeaderLook.touch).offset(x = 8.dp),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_site),
                    contentDescription = stringResource(R.string.header_open_website),
                    tint = RvColor.whiteA50,
                    modifier = Modifier.size(24.dp),
                )
            }
            IconButton(
                onClick = onOpenTelegram,
                modifier = Modifier.size(HeaderLook.touch).offset(x = 8.dp),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_telegram),
                    contentDescription = stringResource(R.string.header_open_telegram),
                    tint = RvColor.whiteA50,
                    modifier = Modifier.size(24.dp),
                )
            }
        }

        ConnectionTitle(Modifier.fillMaxWidth().padding(top = 24.dp - 5.dp))
    }
}

@Composable
internal fun ConnectionTitle(modifier: Modifier = Modifier) {
    val tv = isTelevision()
    val status by VpnState.status.collectAsStateWithLifecycle()
    val look = homeLook(status)
    val connected = look == HomeLook.Success
    val waveEnabled = rememberWaveEnabled()

    val titleColor by animateColorAsState(
        targetValue = when (look) {
            HomeLook.Idle -> RvColor.description
            HomeLook.Processing -> RvColor.warningText
            HomeLook.Success -> RvColor.Main
            HomeLook.Error -> RvColor.Errors
        },
        animationSpec = tween(
            durationMillis = RvMotion.durationMillis,
            delayMillis = if (waveEnabled) waveDelayMillis(WaveStep.Title, connected) else 0,
            easing = RvMotion.easing,
        ),
        label = "headerTitle",
    )

    Text(
        text = stringResource(
            when (look) {
                HomeLook.Idle -> R.string.status_unprotected
                HomeLook.Processing -> R.string.status_connecting
                HomeLook.Success -> R.string.status_protected
                HomeLook.Error -> R.string.status_error
            }
        ),
        fontSize = if (tv) 27.sp else 24.sp,
        lineHeight = if (tv) 32.4.sp else 28.8.sp,
        fontWeight = FontWeight.Bold,
        color = titleColor,
        textAlign = TextAlign.Center,
        modifier = modifier,
    )
}

private object HeaderLook {
    val page = 12.dp
    val touch = 40.dp
}

/**
 * Плашка времени соединения — `rv-header__time` с ПК.
 *
 * Отступы несимметричны по горизонтали — 8 слева и 12 справа, как в
 * мобильном макете: слева стоит значок часов со своим воздухом внутри
 * рисунка, и равные отступы читались бы как сдвиг текста влево.
 *
 * Тикает раз в секунду своим `LaunchedEffect`, чтобы остальная шапка не
 * пересобиралась вместе с таймером.
 */
@Composable
fun UptimeChip(status: VpnStatus, modifier: Modifier = Modifier) {
    val waveEnabled = rememberWaveEnabled()
    // Плашка не проявляется, а выпадает сверху из-за края — как `clip-path`
    // на ПК. AnimatedVisibility сама обрезает по своим границам, так путь
    // плашки не наезжает на соседей.
    androidx.compose.animation.AnimatedVisibility(
        modifier = modifier,
        visible = status is VpnStatus.Connected,
        enter = androidx.compose.animation.slideInVertically(
            animationSpec = tween(
                durationMillis = RvMotion.durationMillis,
                delayMillis = if (waveEnabled) waveDelayMillis(WaveStep.Time, connected = true) else 0,
                easing = RvMotion.easing,
            ),
            initialOffsetY = { -it },
        ),
        exit = androidx.compose.animation.slideOutVertically(
            animationSpec = tween(
                durationMillis = RvMotion.durationMillis,
                delayMillis = if (waveEnabled) waveDelayMillis(WaveStep.Time, connected = false) else 0,
                easing = RvMotion.easing,
            ),
            targetOffsetY = { -it },
        ),
    ) {
        (status as? VpnStatus.Connected)?.let { UptimeChipBody(connectedAt = it.connectedAt) }
    }
}

@Composable
private fun UptimeChipBody(connectedAt: Long) {
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(connectedAt) {
        while (true) {
            now = System.currentTimeMillis()
            kotlinx.coroutines.delay(1000L)
        }
    }
    val elapsedSec = ((now - connectedAt).coerceAtLeast(0L) / 1000L)

    ConnectionChip(formatUptime(elapsedSec), painterResource(R.drawable.ic_clock))
}

@Composable
internal fun ConnectionChip(
    label: String,
    icon: androidx.compose.ui.graphics.painter.Painter,
    description: String? = null,
    iconTint: Color = RvColor.whiteA50,
    textColor: Color = RvColor.description,
) {
    val tv = isTelevision()
    Row(
        modifier = Modifier
            // Капсула, а не скруглённый прямоугольник: на ПК у плашки
            // `--rv-radius-pill`, то есть скругление заведомо больше её
            // высоты. Процент от высоты даёт ровно это на любом кегле.
            .clip(RoundedCornerShape(percent = 50))
            .background(RvColor.Grey)
            .padding(
                start = if (tv) 9.dp else 8.dp,
                end = if (tv) 18.dp else 12.dp,
                top = if (tv) 9.dp else 8.dp,
                bottom = if (tv) 9.dp else 8.dp,
            ),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(if (tv) 10.dp else 4.dp),
    ) {
        Icon(
            painter = icon,
            contentDescription = description,
            tint = iconTint,
            modifier = Modifier.size(if (tv) 20.dp else 14.dp),
        )
        @Suppress("DEPRECATION")
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                platformStyle = PlatformTextStyle(includeFontPadding = false),
            ),
            fontSize = if (tv) 13.sp else 12.sp,
            lineHeight = if (tv) 14.3.sp else 13.2.sp,
            fontWeight = FontWeight.SemiBold,
            maxLines = 1,
            softWrap = false,
            color = textColor,
        )
    }
}

internal fun formatUptime(totalSec: Long): String {
    val h = totalSec / 3600
    val m = (totalSec % 3600) / 60
    val s = totalSec % 60
    return if (h > 0) String.format("%d:%02d:%02d", h, m, s)
    else String.format("%02d:%02d", m, s)
}
