package com.resultv.android

import android.content.res.Configuration
import com.resultv.android.theme.UiModePreference
import com.resultv.android.theme.layoutScale
import com.resultv.android.theme.resolveIsTelevision
import com.resultv.android.ui.components.TvBackOutcome
import com.resultv.android.ui.components.resolveTvBack
import com.resultv.android.vpn.TvTransferPayload
import com.resultv.android.vpn.parseTvPairUrl
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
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

    @Test fun autoDetectionIdentifiesCertifiedAndOemTvs() {
        // Certified Android TV
        assertTrue(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_TELEVISION,
                uiModeManagerType = Configuration.UI_MODE_TYPE_TELEVISION,
                hasLeanback = true,
                hasTelevisionFeature = true,
                hasTouchscreen = false,
                touchscreenConfig = Configuration.TOUCHSCREEN_NOTOUCH,
                navigationType = Configuration.NAVIGATION_DPAD,
            ),
        )
        // Fire TV / OEM TV where Configuration.uiMode reports NORMAL but FEATURE_LEANBACK is present
        assertTrue(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_NORMAL,
                hasLeanback = true,
                hasTelevisionFeature = false,
                hasTouchscreen = false,
                touchscreenConfig = Configuration.TOUCHSCREEN_NOTOUCH,
                navigationType = Configuration.NAVIGATION_DPAD,
            ),
        )
        // Legacy / OEM TV with FEATURE_TELEVISION only
        assertTrue(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_NORMAL,
                hasLeanback = false,
                hasTelevisionFeature = true,
                hasTouchscreen = false,
                touchscreenConfig = Configuration.TOUCHSCREEN_UNDEFINED,
                navigationType = Configuration.NAVIGATION_UNDEFINED,
            ),
        )
        // UiModeManager reports TELEVISION even when Configuration.uiMode is NORMAL
        assertTrue(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_TELEVISION,
                hasLeanback = false,
                hasTelevisionFeature = false,
                hasTouchscreen = true,
                touchscreenConfig = Configuration.TOUCHSCREEN_FINGER,
                navigationType = Configuration.NAVIGATION_NONAV,
            ),
        )
        // Headless AOSP TV box: no leanback, NORMAL uiMode, no touchscreen + D-pad
        assertTrue(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_NORMAL,
                hasLeanback = false,
                hasTelevisionFeature = false,
                hasTouchscreen = false,
                touchscreenConfig = Configuration.TOUCHSCREEN_NOTOUCH,
                navigationType = Configuration.NAVIGATION_DPAD,
            ),
        )
    }

    @Test fun autoDetectionNeverTriggersTvOnPhonesTabletsDexOrPc() {
        // Regular phone / tablet / foldable
        assertFalse(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_NORMAL,
                hasLeanback = false,
                hasTelevisionFeature = false,
                hasTouchscreen = true,
                touchscreenConfig = Configuration.TOUCHSCREEN_FINGER,
                navigationType = Configuration.NAVIGATION_NONAV,
            ),
        )
        // Samsung DeX / desktop dock (UI_MODE_TYPE_DESK)
        assertFalse(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_DESK,
                uiModeManagerType = Configuration.UI_MODE_TYPE_DESK,
                hasLeanback = false,
                hasTelevisionFeature = false,
                hasTouchscreen = true,
                touchscreenConfig = Configuration.TOUCHSCREEN_FINGER,
                navigationType = Configuration.NAVIGATION_NONAV,
            ),
        )
        // Non-touch ChromeOS / PC
        assertFalse(
            resolveIsTelevision(
                preference = UiModePreference.Auto,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_NORMAL,
                hasLeanback = false,
                hasTelevisionFeature = false,
                hasTouchscreen = false,
                touchscreenConfig = Configuration.TOUCHSCREEN_NOTOUCH,
                navigationType = Configuration.NAVIGATION_NONAV,
                isPc = true,
            ),
        )
    }

    @Test fun manualUiModePreferenceOverridesAutoDetection() {
        // Chinese AOSP TV box pretending to be a tablet -> user forces TV
        assertTrue(
            resolveIsTelevision(
                preference = UiModePreference.Tv,
                configUiMode = Configuration.UI_MODE_TYPE_NORMAL,
                uiModeManagerType = Configuration.UI_MODE_TYPE_NORMAL,
                hasLeanback = false,
                hasTelevisionFeature = false,
                hasTouchscreen = true,
                touchscreenConfig = Configuration.TOUCHSCREEN_FINGER,
                navigationType = Configuration.NAVIGATION_NONAV,
            ),
        )
        // Phone on an HDMI dock reporting TELEVISION -> user forces Phone
        assertFalse(
            resolveIsTelevision(
                preference = UiModePreference.Phone,
                configUiMode = Configuration.UI_MODE_TYPE_TELEVISION,
                uiModeManagerType = Configuration.UI_MODE_TYPE_TELEVISION,
                hasLeanback = true,
                hasTelevisionFeature = true,
                hasTouchscreen = false,
                touchscreenConfig = Configuration.TOUCHSCREEN_NOTOUCH,
                navigationType = Configuration.NAVIGATION_DPAD,
            ),
        )
        assertEquals(UiModePreference.Auto, UiModePreference.fromPreference(null))
        assertEquals(UiModePreference.Auto, UiModePreference.fromPreference("unknown"))
        assertEquals(UiModePreference.Phone, UiModePreference.fromPreference("phone"))
        assertEquals(UiModePreference.Tv, UiModePreference.fromPreference("tv"))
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
