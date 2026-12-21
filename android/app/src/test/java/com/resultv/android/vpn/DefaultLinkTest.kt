package com.resultv.android.vpn

import org.junit.Assert.*
import org.junit.Test

class DefaultLinkTest {
    @Test fun vpnAppearanceAndLossMustNotClearWifi() {
        val link = DefaultLink<Int, String>()
        link.available(1)
        link.update(1, "wlan0")
        link.available(2)
        link.update(2, null)
        assertEquals("wlan0", link.current)
        link.lost(2)
        assertEquals("wlan0", link.current)
        link.lost(1)
        assertNull(link.current)
    }

    @Test fun startupAndHandover() {
        val link = DefaultLink<Int, String>()
        link.available(1)
        link.update(1, "wlan0")
        assertEquals("wlan0", link.current)
        link.available(2)
        // Android has announced the replacement but hasn't sent its properties yet.
        assertEquals("wlan0", link.current)
        link.update(2, "rmnet0")
        link.lost(1)
        link.update(1, "wlan0")
        assertEquals("rmnet0", link.current)
        link.lost(2)
        assertNull(link.current)
        link.update(2, "rmnet0")
        assertNull(link.current)
    }

    @Test fun activeWireGuardUsesOnlyItsOwnTunnel() {
        val target = PingRepository.Target("192.0.2.1", 51820, "AMNEZIAWG")
        assertTrue(target.useLiveTunnel(target, "auto"))
        assertTrue(target.useLiveTunnel(target, "http_head"))
        assertFalse(target.useLiveTunnel(target, "icmp"))
        assertFalse(target.useLiveTunnel(null, "auto"))
        assertFalse(target.useLiveTunnel(target.copy(port = 51821), "auto"))
        val other = target.copy(type = "VLESS")
        assertFalse(other.useLiveTunnel(other, "auto"))
    }
}
