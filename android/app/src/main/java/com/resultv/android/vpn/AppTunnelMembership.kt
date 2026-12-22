package com.resultv.android.vpn

/**
 * Pure composition of the Smart-mode tunnel allowlist and the per-app
 * include/exclude transitions the UI drives. No Context, no I/O.
 *
 * Membership layer only: which apps enter the TUN. Routing (which of their
 * traffic hits the proxy) is the engine's job, unchanged.
 */
object AppTunnelMembership {

    /** Packages to hand VpnService.Builder.addAllowedApplication in Smart. */
    fun smartAllowlist(
        matched: Set<String>,
        browsers: Set<String>,
        intoVpn: Set<String>,
        outOfVpn: Set<String>,
        ownPackage: String,
    ): Set<String> {
        val allow = HashSet<String>(matched.size + browsers.size + intoVpn.size)
        allow.addAll(matched)
        allow.addAll(browsers)
        allow.addAll(intoVpn)
        allow.removeAll(outOfVpn)
        allow.remove(ownPackage)
        return allow
    }

    /**
     * Non-browser auto-matched apps that should route ALL traffic (including
     * raw-IP / no-SNI connections such as WhatsApp media/chat IPs) through
     * `proxy` in Smart mode. Browsers are excluded here so their traffic stays
     * governed by domain rules (`smart.srs` -> proxy, domestic sites -> direct).
     */
    fun smartAutoIntoVpn(
        matched: Set<String>,
        browsers: Set<String>,
        outOfVpn: Set<String>,
        blocked: Set<String>,
        ownPackage: String,
    ): Set<String> {
        if (matched.isEmpty()) return emptySet()
        val out = HashSet<String>(matched.size)
        for (pkg in matched) {
            if (pkg == ownPackage) continue
            if (pkg in browsers || pkg in outOfVpn || pkg in blocked) continue
            out.add(pkg)
        }
        return out
    }

    /**
     * Browsers that ignore Android's user-installed CA store by default (Gecko /
     * custom NSS trust stores, Tor Browser, etc.). Routing them through the MITM
     * proxy breaks every HTTPS page even when the ResultV CA is installed, so
     * they stay on the non-MITM passthrough proxy instead.
     */
    val MITM_INCOMPATIBLE_BROWSERS: Set<String> = setOf(
        "org.mozilla.firefox",
        "org.mozilla.firefox_beta",
        "org.mozilla.fenix",
        "org.mozilla.focus",
        "org.mozilla.klar",
        "io.github.forkmaintainers.iceraven",
        "org.torproject.torbrowser",
        "net.waterfox.android.release",
        "com.duckduckgo.mobile.android",
    )

    /**
     * Installed browsers eligible for local MITM ad-blocking. Non-browser apps
     * (Discord, YouTube, Steam, games, banks, etc.) are excluded by construction:
     * on Android 7+ they only trust system CAs, so MITM breaks their TLS
     * handshakes whenever they honor VpnService.setHttpProxy.
     */
    fun mitmEligibleBrowsers(
        browsers: Set<String>,
        outOfVpn: Set<String>,
        blocked: Set<String>,
        ownPackage: String,
    ): Set<String> {
        if (browsers.isEmpty()) return emptySet()
        val out = HashSet<String>(browsers.size)
        for (pkg in browsers) {
            if (pkg == ownPackage) continue
            if (pkg in MITM_INCOMPATIBLE_BROWSERS) continue
            if (pkg in outOfVpn || pkg in blocked) continue
            out.add(pkg)
        }
        return out
    }

    fun isAuto(pkg: String, matched: Set<String>, browsers: Set<String>): Boolean =
        pkg in matched || pkg in browsers

    /** Effective "rides the VPN in Smart" state for a single app. */
    fun isInSmart(
        pkg: String,
        matched: Set<String>,
        browsers: Set<String>,
        rules: AppRulesState,
    ): Boolean {
        if (pkg in rules.outOfVpn) return false
        return isAuto(pkg, matched, browsers) || pkg in rules.intoVpn
    }

    /**
     * Toggle one app's Smart membership. Reuses the AppRulesState transitions
     * so the block/route invariants hold:
     * - wantIn : clear any exclusion; if not auto, record a manual include.
     * - wantOut: clear any manual include; if auto, record a manual exclusion.
     */
    fun setSmartMembership(
        rules: AppRulesState,
        pkg: String,
        wantIn: Boolean,
        isAuto: Boolean,
    ): AppRulesState = if (wantIn) {
        val cleared = rules.withoutAction(pkg, RuleAction.OutOfVpn)
        if (isAuto) cleared else cleared.withAction(pkg, RuleAction.IntoVpn)
    } else {
        val cleared = rules.withoutAction(pkg, RuleAction.IntoVpn)
        if (isAuto) cleared.withAction(pkg, RuleAction.OutOfVpn) else cleared
    }
}
