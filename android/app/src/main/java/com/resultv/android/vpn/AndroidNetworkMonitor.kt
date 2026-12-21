package com.resultv.android.vpn

import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.system.OsConstants
import libbox.InterfaceUpdateListener
import libbox.Libbox
import libbox.NetworkInterfaceIterator
import java.net.NetworkInterface

// On MIUI even an excluded app sees its new VPN as the default. Watch physical
// Internet networks independently so bringing up tun0 cannot pause WireGuard.
internal class AndroidNetworkMonitor(private val cm: ConnectivityManager) {
    private data class Link(
        val name: String,
        val index: Int,
        val mtu: Int,
        val type: Int,
        val metered: Boolean,
        val validated: Boolean,
        val addresses: List<String>,
        val dns: List<String>,
        val gateways: List<String>,
    ) {
        fun toBox() = libbox.NetworkInterface().also {
            it.name = name
            it.index = index
            it.setMTU(mtu)
            it.type = type
            it.metered = metered
            it.flags = OsConstants.IFF_UP or OsConstants.IFF_RUNNING
            it.addresses = BoxStrings(addresses.toTypedArray())
            it.setDNSServer(BoxStrings(dns.toTypedArray()))
            it.gateway = BoxStrings(gateways.toTypedArray())
        }
    }

    private fun snapshot(lp: LinkProperties, caps: NetworkCapabilities): Link? {
        if (caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN) ||
            !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) ||
            !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) return null
        val name = lp.interfaceName ?: return null
        val nic = runCatching { NetworkInterface.getByName(name) }.getOrNull() ?: return null
        if (nic.index <= 0) return null
        val type = when {
            caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> Libbox.InterfaceTypeWIFI
            caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) -> Libbox.InterfaceTypeCellular
            caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> Libbox.InterfaceTypeEthernet
            else -> Libbox.InterfaceTypeOther
        }
        // netip.MustParsePrefix in libbox rejects scoped IPv6 addresses.
        val addresses = lp.linkAddresses.mapNotNull { address ->
            address.address.hostAddress?.substringBefore('%')?.let { "$it/${address.prefixLength}" }
        }
        return Link(
            name, nic.index, runCatching { nic.mtu }.getOrDefault(0), type,
            !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED),
            caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED),
            addresses, lp.dnsServers.mapNotNull { it.hostAddress?.substringBefore('%') },
            lp.routes.filter { it.isDefaultRoute }.mapNotNull { it.gateway?.hostAddress?.substringBefore('%') },
        )
    }

    // updateDefaultInterface calls getInterfaces synchronously from a different
    // Go thread. Publish an immutable snapshot before invoking it, without
    // taking the callback lock again in interfaces().
    @Volatile private var published: Link? = null
    private var callback: ConnectivityManager.NetworkCallback? = null

    fun interfaces(): NetworkInterfaceIterator {
        val values = listOfNotNull(published?.toBox()).iterator()
        return object : NetworkInterfaceIterator {
            override fun hasNext() = values.hasNext()
            override fun next() = values.next()
        }
    }

    @Synchronized fun start(listener: InterfaceUpdateListener) {
        close()
        val link = DefaultLink<Network, Link> {
            (if (it.validated) 2 else 0) + (if (it.metered) 0 else 1)
        }
        val cb = object : ConnectivityManager.NetworkCallback() {
            val caps = mutableMapOf<Network, NetworkCapabilities>()
            val props = mutableMapOf<Network, LinkProperties>()

            fun publish() {
                val next = link.current
                if (published == next) return
                published = next
                listener.updateDefaultInterface(next?.name.orEmpty(), next?.index ?: -1, next?.metered == true, false)
            }

            fun update(n: Network) {
                val lp = props[n] ?: return
                val c = caps[n] ?: return
                link.update(n, snapshot(lp, c))
                publish()
            }

            override fun onAvailable(n: Network) = synchronized(this@AndroidNetworkMonitor) {
                if (callback === this) link.available(n)
            }

            override fun onCapabilitiesChanged(n: Network, c: NetworkCapabilities) = synchronized(this@AndroidNetworkMonitor) {
                if (callback === this && link.contains(n)) {
                    caps[n] = c
                    update(n)
                }
            }

            override fun onLinkPropertiesChanged(n: Network, lp: LinkProperties) = synchronized(this@AndroidNetworkMonitor) {
                if (callback === this && link.contains(n)) {
                    props[n] = lp
                    update(n)
                }
            }

            override fun onLost(n: Network) = synchronized(this@AndroidNetworkMonitor) {
                if (callback === this) {
                    props.remove(n)
                    caps.remove(n)
                    link.lost(n)
                    publish()
                }
            }
        }
        callback = cb
        val request = NetworkRequest.Builder()
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            .build()
        cm.registerNetworkCallback(request, cb)
        // Seed synchronously. Otherwise libbox can pause WireGuard between
        // openTun and the first asynchronous callback even with Wi-Fi up.
        @Suppress("DEPRECATION")
        for (n in cm.allNetworks) {
            val c = cm.getNetworkCapabilities(n) ?: continue
            if (!c.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) ||
                !c.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) continue
            cb.onAvailable(n)
            cb.onCapabilitiesChanged(n, c)
            cm.getLinkProperties(n)?.let { cb.onLinkPropertiesChanged(n, it) }
        }
    }

    @Synchronized fun close() {
        val old = callback ?: return
        callback = null
        published = null
        cm.unregisterNetworkCallback(old)
    }
}
