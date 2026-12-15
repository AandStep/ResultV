// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package proxy

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	sys "resultproxy-wails/internal/system"
)

var pickLANBindIPv4 = cachedPreferLANBindIPv4

// lanBindCache memoizes the result of preferLANBindIPv4 for a short window.
// preferLANBindIPv4 calls net.Interfaces() + Interface.Addrs() which on Windows
// fan out to GetAdaptersAddresses via cgo — each call is a syscall + alloc.
// In a session with a subscription of dozens of servers the frontend pings
// every proxy every 60s (sequentially) and the health watchdog probes the
// active server every 5s. Without caching, every probe re-enumerates every
// adapter. With a 30s TTL the list is refreshed often enough to react to
// network changes (Wi-Fi roam, VPN connect) but the storm of duplicate
// enumerations during ping bursts collapses to a single syscall.
const lanBindCacheTTL = 30 * time.Second

var (
	lanBindMu       sync.Mutex
	lanBindCachedIP net.IP
	lanBindCachedAt time.Time
	lanBindCachedEr error
)

func cachedPreferLANBindIPv4() (net.IP, error) {
	lanBindMu.Lock()
	if !lanBindCachedAt.IsZero() && time.Since(lanBindCachedAt) < lanBindCacheTTL {
		ip, err := lanBindCachedIP, lanBindCachedEr
		lanBindMu.Unlock()
		if ip == nil && err == nil {
			err = errors.New("no suitable LAN IPv4 for bind")
		}
		return ip, err
	}
	lanBindMu.Unlock()

	ip, err := preferLANBindIPv4()

	lanBindMu.Lock()
	lanBindCachedIP = ip
	lanBindCachedEr = err
	lanBindCachedAt = time.Now()
	lanBindMu.Unlock()
	return ip, err
}

// InvalidateLANBindCache drops the cached LAN-bind IP so the next probe
// re-enumerates the adapters. app.go wires this to the network monitor's
// interface-change event: without it the 30s TTL below is the only thing that
// ever refreshes the bind address, so for up to half a minute after roaming
// from Wi-Fi to a phone hotspot every LAN-bound probe would still try to leave
// through an address the machine no longer has — and the AUTO sweep cache,
// whose key folds in that address (autoSweepCacheKey), would keep serving
// measurements taken over the old link.
func InvalidateLANBindCache() { invalidateLANBindCache() }

// invalidateLANBindCache drops the cached LAN-bind IP. Call when the network
// topology might have changed (e.g., post-disconnect, before reconnect).
func invalidateLANBindCache() {
	lanBindMu.Lock()
	lanBindCachedAt = time.Time{}
	lanBindCachedIP = nil
	lanBindCachedEr = nil
	lanBindMu.Unlock()
}


func isEngineTunIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return ip4[0] == 172 && ip4[1] == 19 && ip4[2] == 0 && ip4[3] <= 3
}

// The list itself lives in internal/system, because the verdict store's
// network fingerprint has to skip exactly these adapters and a second copy of
// the list would eventually disagree with this one.
func looksLikeTunnelInterface(name string) bool {
	return sys.VirtualInterfaceName(name)
}

func isRFC1918(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	switch {
	case ip4[0] == 10:
		return true
	case ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31:
		return true
	case ip4[0] == 192 && ip4[1] == 168:
		return true
	default:
		return false
	}
}



func preferLANBindIPv4() (net.IP, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var cands []lanBindCandidate
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		if looksLikeTunnelInterface(ifi.Name) {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ip4 := ip.To4()
			if ip4 == nil {
				continue
			}
			if isEngineTunIPv4(ip4) {
				continue
			}
			cands = append(cands, lanBindCandidate{ip: append(net.IP(nil), ip4...), ifIndex: ifi.Index})
		}
	}
	if ip := chooseLANBindIPv4(cands, ipv4GatewayMetrics()); ip != nil {
		return ip, nil
	}
	return nil, errors.New("no suitable LAN IPv4 for bind")
}

type lanBindCandidate struct {
	ip      net.IP
	ifIndex int
}

// chooseLANBindIPv4 takes the adapter with an IPv4 default gateway and the
// lowest metric. A host-only adapter (WSL, Hyper-V) has a private address but
// no way out, and binding to it fails every probe with "network unreachable".
// gateways is nil when the platform cannot tell; then a private address wins.
func chooseLANBindIPv4(cands []lanBindCandidate, gateways map[int]uint32) net.IP {
	var best net.IP
	var bestMetric uint32
	for _, c := range cands {
		metric, ok := gateways[c.ifIndex]
		if ok && (best == nil || metric < bestMetric) {
			best, bestMetric = c.ip, metric
		}
	}
	if best != nil {
		return best
	}
	var public net.IP
	for _, c := range cands {
		if isRFC1918(c.ip) {
			return c.ip
		}
		if public == nil {
			public = c.ip
		}
	}
	return public
}



func PingProxyLANBind(host string, port int) (latencyMs int64, reachable bool, reason string) {
	local, err := pickLANBindIPv4()
	if err != nil {
		return 0, false, "lan_bind_unavailable"
	}
	d := net.Dialer{
		Timeout:   5 * time.Second,
		LocalAddr: &net.TCPAddr{IP: local, Port: 0},
	}
	start := time.Now()
	conn, err := d.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	elapsed := time.Since(start)
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	_ = conn.Close()
	return elapsed.Milliseconds(), true, ""
}

func PingProxyUDPLANBind(host string, port int, wait time.Duration) (latencyMs int64, reachable bool, reason string) {
	local, err := pickLANBindIPv4()
	if err != nil {
		return 0, false, "lan_bind_unavailable"
	}
	d := net.Dialer{
		Timeout:   3 * time.Second,
		LocalAddr: &net.UDPAddr{IP: local, Port: 0},
	}
	conn, err := d.Dial("udp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(wait))
	start := time.Now()
	_, _ = conn.Write([]byte{0x00})
	buf := make([]byte, 1)
	_, readErr := conn.Read(buf)
	elapsed := time.Since(start)
	if readErr != nil {
		if ne, ok := readErr.(net.Error); ok && ne.Timeout() {
			return -1, true, ""
		}
		msg := strings.ToLower(readErr.Error())
		if strings.Contains(msg, "refused") {
			return 0, false, "connection_refused"
		}
		return -1, true, ""
	}
	return elapsed.Milliseconds(), true, ""
}

// PingWireGuardLANBind is the tunnel-mode counterpart of PingWireGuard: it sends
// the ICMP echo from the physical LAN adapter so the probe reaches the real
// server instead of looping through the TUN default route. Falls back to the
// LAN-bound UDP liveness probe when ICMP is blocked.
func PingWireGuardLANBind(host string, port int, budget time.Duration) (latencyMs int64, reachable bool, reason string) {
	source := ""
	if ip, err := pickLANBindIPv4(); err == nil && ip != nil {
		source = ip.String()
	}
	icmpWait, udpWait := wireGuardProbeBudgets(budget)
	if ms, ok := pingICMPProbe(host, source, icmpWait); ok {
		return ms, true, ""
	}
	return PingProxyUDPLANBind(host, port, udpWait)
}

func PingHysteria2QUICLANBind(host string, port int, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason, checkType string) {
	latency, ok, r := quicHandshakeLANProbe(host, port, opts)
	if ok {
		return latency, true, "", "quic_handshake_lan_bind"
	}

	tcpLatency, tcpOK, tcpReason := PingProxyLANBind(host, port)
	if tcpOK {
		return tcpLatency, true, "", "tcp_lan_fallback"
	}
	if r == "" {
		r = tcpReason
	}
	return 0, false, r, "quic_handshake_lan_bind"
}

// PingHysteria2QUICStrictLANBind is PingHysteria2QUICStrict sent from the
// physical adapter. See PingHysteria2QUICStrict for why there is no TCP
// fallback and how opts is used.
func PingHysteria2QUICStrictLANBind(host string, port int, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason, checkType string) {
	latency, ok, r := quicHandshakeLANProbe(host, port, opts)
	if ok {
		return latency, true, "", "quic_handshake_lan_bind"
	}
	if r == "" {
		r = "quic_handshake_failed"
	}
	return 0, false, r, "quic_handshake_lan_bind"
}
