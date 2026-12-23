package com.resultv.android

import com.resultv.android.theme.layoutScale
import com.resultv.android.ui.components.TvBackOutcome
import com.resultv.android.ui.components.resolveTvBack
import com.resultv.android.vpn.TvTransferPayload
import com.resultv.android.vpn.parseTvPairUrl
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test

class TvLayoutTest {
    @Test fun phoneRetainsDesignWidth() {
        assertEquals(393f / 360f, layoutScale(393, false), 0.001f)
    }

    @Test fun televisionMaintainsDesignHeight() {
        for (height in listOf(480, 540, 720)) {
            assertEquals(540f, height / layoutScale(height, true), 0.01f)
        }
    }

    @Test fun tvBackClosesOverlayFirst() {
        assertEquals(
            TvBackOutcome.CloseOverlay,
            resolveTvBack(hasOverlay = true, railHasFocus = false, isHomeTab = false),
        )
        assertEquals(
            TvBackOutcome.CloseOverlay,
            resolveTvBack(hasOverlay = true, railHasFocus = true, isHomeTab = true),
        )
    }

    @Test fun tvBackMovesFromContentToRail() {
        assertEquals(
            TvBackOutcome.FocusRail,
            resolveTvBack(hasOverlay = false, railHasFocus = false, isHomeTab = true),
        )
        assertEquals(
            TvBackOutcome.FocusRail,
            resolveTvBack(hasOverlay = false, railHasFocus = false, isHomeTab = false),
        )
    }

    @Test fun tvBackFromOtherRailTabReturnsHome() {
        assertEquals(
            TvBackOutcome.GoHome,
            resolveTvBack(hasOverlay = false, railHasFocus = true, isHomeTab = false),
        )
    }

    @Test fun tvBackFromHomeRailExits() {
        assertEquals(
            TvBackOutcome.ExitApp,
            resolveTvBack(hasOverlay = false, railHasFocus = true, isHomeTab = true),
        )
    }

    @Test fun tvPairUrlAcceptsPrivateLanAndRejectsPublicHosts() {
        val valid = parseTvPairUrl("http://192.168.1.42:48291/tv-pair/0123456789abcdef0123456789abcdef")
        assertNotNull(valid)
        assertEquals("192.168.1.42", valid!!.host)
        assertEquals(48291, valid.port)
        assertEquals("0123456789abcdef0123456789abcdef", valid.token)

        assertNotNull(parseTvPairUrl("http://10.0.2.15:8080/tv-pair/abcdef1234567890"))
        assertNull(parseTvPairUrl("http://8.8.8.8:8080/tv-pair/abcdef1234567890"))
        assertNull(parseTvPairUrl("http://example.com:8080/tv-pair/abcdef1234567890"))
        assertNull(parseTvPairUrl("https://192.168.1.42:8080/tv-pair/abcdef1234567890"))
        assertNull(parseTvPairUrl("http://192.168.1.42:8080/tv-pair/short"))
    }

    @Test fun tvTransferPayloadRoundTripsJson() {
        val payload = TvTransferPayload(
            subscriptionUrls = listOf("https://result-service.ru/s/demo"),
            rawUris = listOf("vless://test@198.51.100.1:443#Demo"),
        )
        val parsed = TvTransferPayload.fromJson(payload.toJson())
        assertEquals(payload, parsed)
    }
}
