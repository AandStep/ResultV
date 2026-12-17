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
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"

	quic "github.com/quic-go/quic-go"
	"github.com/sagernet/sing-quic/hysteria"
	"github.com/sagernet/sing-quic/hysteria2"

	"resultproxy-wails/internal/config"
)

// quicHandshakeTimeout bounds a single QUIC ping attempt: dial + Initial + handshake.
// Anything beyond this is treated as unreachable rather than waiting forever.
const quicHandshakeTimeout = 3 * time.Second

// hysteria2ALPN is the ALPN list we offer. "h3" is the modern default, "hysteria"
// covers older servers. The server picks one; if it picks neither, the handshake
// fails fast and we fall back to TCP.
var hysteria2ALPN = []string{"h3", "hysteria"}

// Hysteria2QUICOptions carries the per-node transport parameters that a QUIC
// handshake probe must mirror from the real Hysteria2 outbound: ClientHello
// SNI, ALPN, and optional Salamander packet obfuscation. Without Salamander,
// a server configured with obfs=salamander XOR-decodes plain QUIC Initial
// packets into garbage and silently drops them, causing every auto-mode ping
// and AUTO-group probe to time out.
type Hysteria2QUICOptions struct {
	SNI                string
	ALPN               []string
	ObfsType           string
	ObfsPassword       string
	ServerPorts        []string
	GeckoMinPacketSize int
	GeckoMaxPacketSize int
}

// hysteria2QUICOptionsFromExtra extracts QUIC handshake options from a parsed
// Extra map, mirroring buildProxyOutboundRaw's HYSTERIA2 branch in outbound.go.
func hysteria2QUICOptionsFromExtra(extra map[string]interface{}, fallbackHost string) Hysteria2QUICOptions {
	sni := firstNonEmpty(
		getStringField(extra, "sni", ""),
		getStringField(extra, "server_name", ""),
		strings.TrimSpace(fallbackHost),
	)
	var alpn []string
	if alpnStr := getStringField(extra, "alpn", ""); alpnStr != "" {
		alpn = splitALPN(alpnStr)
	}
	return Hysteria2QUICOptions{
		SNI:                sni,
		ALPN:               alpn,
		ObfsType:           normalizeHysteria2ObfsType(getStringField(extra, "obfs_type", getStringField(extra, "obfsType", ""))),
		ObfsPassword:       getStringField(extra, "obfs_password", getStringField(extra, "obfsPassword", "")),
		ServerPorts:        hysteriaServerPortsFromExtra(extra),
		GeckoMinPacketSize: intFromExtra(extra, "gecko_min_packet_size", "minPacketSize"),
		GeckoMaxPacketSize: intFromExtra(extra, "gecko_max_packet_size", "maxPacketSize"),
	}
}

// hysteria2ProbePort returns the UDP port a QUIC probe should dial. When port
// hopping (server_ports / mport) is configured, the real sing-quic client only
// dials ports from server_ports and never dials the base port — so probing a
// closed base port while mport is set would always time out.
func hysteria2ProbePort(port int, opts Hysteria2QUICOptions) int {
	if len(opts.ServerPorts) > 0 {
		if ports, err := hysteria.ParsePorts(opts.ServerPorts); err == nil && len(ports) > 0 {
			if port > 0 && port <= 65535 {
				for _, p := range ports {
					if int(p) == port {
						return port
					}
				}
			}
			return int(ports[0])
		}
	}
	if port > 0 {
		return port
	}
	return 443
}

func hysteria2QUICOptionsFromJSON(raw json.RawMessage, fallbackHost string) Hysteria2QUICOptions {
	extra := map[string]interface{}{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &extra)
	}
	return hysteria2QUICOptionsFromExtra(extra, fallbackHost)
}

func hysteria2QUICOptionsForNode(node ProxyConfig, fallbackHost string) Hysteria2QUICOptions {
	host := strings.TrimSpace(fallbackHost)
	if host == "" {
		host = strings.TrimSpace(node.IP)
	}
	return hysteria2QUICOptionsFromJSON(node.Extra, host)
}

func hysteria2QUICOptionsForEntry(e config.ProxyEntry) Hysteria2QUICOptions {
	return hysteria2QUICOptionsFromJSON(e.Extra, e.IP)
}

// salamanderBufferPacketConn forwards UDP socket buffer sizing to the
// underlying *net.UDPConn without embedding it (embedding *net.UDPConn would
// expose ReadMsgUDP/SyscallConn and let quic-go bypass Salamander ReadFrom/WriteTo).
type salamanderBufferPacketConn struct {
	net.PacketConn
	raw *net.UDPConn
}

func (c *salamanderBufferPacketConn) SetReadBuffer(bytes int) error {
	return c.raw.SetReadBuffer(bytes)
}

func (c *salamanderBufferPacketConn) SetWriteBuffer(bytes int) error {
	return c.raw.SetWriteBuffer(bytes)
}

func wrapHysteria2PacketConn(conn *net.UDPConn, opts Hysteria2QUICOptions) net.PacketConn {
	if opts.ObfsPassword == "" {
		return conn
	}
	switch normalizeHysteria2ObfsType(opts.ObfsType) {
	case hysteria2.ObfsTypeSalamander:
		return &salamanderBufferPacketConn{
			PacketConn: hysteria2.NewSalamanderConn(conn, []byte(opts.ObfsPassword)),
			raw:        conn,
		}
	case hysteria2.ObfsTypeGecko:
		minSz, maxSz := opts.GeckoMinPacketSize, opts.GeckoMaxPacketSize
		if minSz <= 0 {
			minSz = 512
		}
		if maxSz <= 0 {
			maxSz = 1200
		}
		if minSz > maxSz || maxSz > 2048 {
			minSz, maxSz = 512, 1200
		}
		return &salamanderBufferPacketConn{
			PacketConn: hysteria2.NewGeckoConn(conn, []byte(opts.ObfsPassword), minSz, maxSz),
			raw:        conn,
		}
	}
	return conn
}

// quicHandshakeProbe and quicHandshakeLANProbe are vars so tests can swap them out
// for deterministic fakes (real QUIC needs a real server).
var quicHandshakeProbe = quicHandshakePing
var quicHandshakeLANProbe = quicHandshakePingLANBind

func quicHandshakeDial(udpConn *net.UDPConn, remote *net.UDPAddr, fallbackSNI string, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason string) {
	sni := strings.TrimSpace(opts.SNI)
	if sni == "" {
		sni = fallbackSNI
	}
	alpn := opts.ALPN
	if len(alpn) == 0 {
		alpn = hysteria2ALPN
	}

	tlsConf := &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         alpn,
		ServerName:         sni,
	}
	quicConf := &quic.Config{
		HandshakeIdleTimeout:    quicHandshakeTimeout,
		MaxIdleTimeout:          quicHandshakeTimeout,
		DisablePathMTUDiscovery: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), quicHandshakeTimeout)
	defer cancel()

	pconn := wrapHysteria2PacketConn(udpConn, opts)
	tr := &quic.Transport{Conn: pconn}
	defer tr.Close()

	start := time.Now()
	conn, err := tr.Dial(ctx, remote, tlsConf, quicConf)
	elapsed := time.Since(start)
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	_ = conn.CloseWithError(0, "")
	return elapsed.Milliseconds(), true, ""
}

// quicHandshakePing measures the time required for a full QUIC handshake to
// host:port. The TLS layer is configured with InsecureSkipVerify because we
// only want a latency reading — auth and certificate validity belong to the
// actual proxy flow, not to ping. Returned latency is wall-clock from dial()
// to handshake-complete.
//
// opts.SNI is the ClientHello ServerName to present. When empty it defaults to
// host, preserving the original behaviour for every caller that dials a
// hostname directly. A caller that dials a pre-resolved literal on behalf of
// a hostname must pass that hostname as opts.SNI explicitly — crypto/tls silently
// omits the SNI extension entirely when ServerName is IP-shaped (see
// tls.Config.ServerName's doc), which would mean no SNI at all instead of the
// hostname the real Hysteria2 outbound authenticates against. When
// opts.ObfsType is "salamander" with a non-empty opts.ObfsPassword, UDP packets
// are wrapped with Hysteria2 Salamander obfuscation before QUIC framing.
func quicHandshakePing(host string, port int, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason string) {
	probePort := hysteria2ProbePort(port, opts)
	remote, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, strconv.Itoa(probePort)))
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}

	network := "udp4"
	localAddr := &net.UDPAddr{IP: net.IPv4zero, Port: 0}
	if remote.IP != nil && remote.IP.To4() == nil {
		network = "udp6"
		localAddr = &net.UDPAddr{IP: net.IPv6zero, Port: 0}
	}
	udpConn, err := net.ListenUDP(network, localAddr)
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	defer udpConn.Close()

	return quicHandshakeDial(udpConn, remote, host, opts)
}

// quicHandshakePingLANBind is quicHandshakePing pinned to a LAN interface — used
// when a system tunnel is up so the probe doesn't get pulled back through the
// proxy that's being pinged. opts behaves exactly as in quicHandshakePing.
func quicHandshakePingLANBind(host string, port int, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason string) {
	local, err := pickLANBindIPv4()
	if err != nil {
		return 0, false, "lan_bind_unavailable"
	}

	udpConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: local, Port: 0})
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	defer udpConn.Close()

	probePort := hysteria2ProbePort(port, opts)
	remote, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, strconv.Itoa(probePort)))
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}

	return quicHandshakeDial(udpConn, remote, host, opts)
}

// PingHysteria2QUICStrict is PingHysteria2QUIC without the TCP fallback, for
// callers that are choosing a node rather than reporting host liveness to the
// UI.
//
// Hysteria2 speaks UDP only, so a successful TCP connect to its port proves
// nothing about the node — and while a TUN is up it proves less than nothing:
// sing-tun's system stack answers the SYN locally, so the fallback succeeds in
// a couple of milliseconds for every node in the group, reachable or not. Since
// a real QUIC handshake costs hundreds of milliseconds, the fallback's fake
// reading always wins an RTT-ordered ranking. Failing outright is the only
// answer that keeps the two measurements on one scale.
//
// opts carries ClientHello SNI, ALPN, and Salamander obfuscation; empty SNI
// defaults to host (see quicHandshakePing). The auto-sweep caller
// (probeTransport) passes the node's real hostname and obfs here even when
// host is a pre-resolved literal.
func PingHysteria2QUICStrict(host string, port int, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason, checkType string) {
	latency, ok, r := quicHandshakeProbe(host, port, opts)
	if ok {
		return latency, true, "", "quic_handshake"
	}
	if r == "" {
		r = "quic_handshake_failed"
	}
	return 0, false, r, "quic_handshake"
}
