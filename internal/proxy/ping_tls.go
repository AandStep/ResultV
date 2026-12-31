/*
 * Copyright (C) 2026 ResultV
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package proxy

import (
	"crypto/tls"
	"net"
	"strconv"
	"time"
)

const pingTLSDefaultTimeout = 3 * time.Second

// pingTLSProbe and pingTLSLANProbe are vars so Manager tests can stub TLS+SNI
// probes deterministically, matching the pingTCPProbe/pingLANProbe pattern.
var pingTLSProbe = PingProxyTLS
var pingTLSLANProbe = PingProxyTLSLANBind

// PingProxyTLS measures TCP + TLS handshake latency against host:port using
// the node's real SNI and ALPN. Unlike a bare TCP SYN/SYN-ACK probe, this
// catches DPI filters that let TCP connect through and drop/reset ClientHello.
func PingProxyTLS(host string, port int, sni string, alpn []string, timeout time.Duration) (latencyMs int64, reachable bool, reason string) {
	if timeout <= 0 {
		timeout = pingTLSDefaultTimeout
	}
	return pingProxyTLSWithDialer(&net.Dialer{Timeout: timeout}, host, port, sni, alpn, timeout)
}

// PingProxyTLSLANBind is PingProxyTLS pinned to the physical LAN adapter so
// tunnel-mode pings never loop back into sing-tun's local stack.
func PingProxyTLSLANBind(host string, port int, sni string, alpn []string, timeout time.Duration) (latencyMs int64, reachable bool, reason string) {
	if timeout <= 0 {
		timeout = pingTLSDefaultTimeout
	}
	d := &net.Dialer{Timeout: timeout}
	if !isLoopbackProbeHost(host) {
		local, err := pickLANBindIPv4()
		if err != nil {
			return 0, false, "lan_bind_unavailable"
		}
		d.LocalAddr = &net.TCPAddr{IP: local, Port: 0}
	}
	return pingProxyTLSWithDialer(d, host, port, sni, alpn, timeout)
}

func pingProxyTLSWithDialer(dialer *net.Dialer, host string, port int, sni string, alpn []string, timeout time.Duration) (int64, bool, string) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	deadline := time.Now().Add(timeout)

	start := time.Now()
	rawConn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	defer rawConn.Close()

	_ = rawConn.SetDeadline(deadline)
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName:         sni,
		NextProtos:         alpn,
		InsecureSkipVerify: true, // probe only: Reality presents camouflage certs
		MinVersion:         tls.VersionTLS12,
	})
	if err := tlsConn.Handshake(); err != nil {
		return 0, false, pingReasonFromError(err)
	}
	elapsed := time.Since(start)
	ms := elapsed.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	return ms, true, ""
}
