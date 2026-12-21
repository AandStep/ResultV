package proxy

import (
	"net/netip"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
)

func TestIsLocalOrNonRoutableDestination(t *testing.T) {
	cases := []struct {
		name   string
		domain string
		ip     string
		want   bool
	}{
		{name: "LAN 192.168", ip: "192.168.0.11", want: true},
		{name: "Docker/WSL 172.18", ip: "172.18.0.1", want: true},
		{name: "Private 10.x", ip: "10.0.0.5", want: true},
		{name: "Loopback", ip: "127.0.0.1", want: true},
		{name: "Teredo IPv6", ip: "2001:0:4625:9800:281f:4c2d:d2f0:5d99", want: true},
		{name: "Link-local IPv6", ip: "fe80::1", want: true},
		{name: "Public IPv4", ip: "104.18.32.47", want: false},
		{name: "Public IPv6", ip: "2606:4700:4700::1111", want: false},
		{name: "Domain with private resolved IP still evaluated by domain", domain: "internal.example", ip: "192.168.0.11", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			md := adapter.InboundContext{
				Domain:      tc.domain,
				Destination: M.SocksaddrFrom(netip.MustParseAddr(tc.ip), 63683),
			}
			if got := isLocalOrNonRoutableDestination(md); got != tc.want {
				t.Fatalf("isLocalOrNonRoutableDestination(%s, %s) = %v, want %v", tc.domain, tc.ip, got, tc.want)
			}
		})
	}
}
