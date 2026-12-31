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

package system

import (
	"context"
	"net"
	"testing"
	"time"
)

// TestCheckHostsAreLiteralIPs pins the invariant that keeps "Интернет-соединение
// потеряно" honest. A hostname target is resolved by the OS resolver, which the
// app's own tunnel session breaks: the system-DNS override pins the physical
// adapters to resolvers reachable only inside the tunnel, while the app's
// traffic is self-direct. The monitor then reports the machine offline while
// the browser streams video.
func TestCheckHostsAreLiteralIPs(t *testing.T) {
	if len(checkHosts) == 0 {
		t.Fatal("checkHosts is empty")
	}
	for _, hp := range checkHosts {
		host, port, err := net.SplitHostPort(hp)
		if err != nil {
			t.Fatalf("checkHosts entry %q is not host:port: %v", hp, err)
		}
		if port == "" {
			t.Fatalf("checkHosts entry %q has no port", hp)
		}
		if net.ParseIP(host) == nil {
			t.Fatalf("checkHosts entry %q uses a hostname; the OS resolver dies "+
				"during a tunnel session — use a literal IP", hp)
		}
	}
}

// Teredo drops and re-adds its link-local address on its own schedule, and
// our TUN comes and goes with every session. Neither moves the physical
// address probes leave through, so neither may read as a network change.
func TestAddrSignatureIgnoresVirtualAndLinkLocal(t *testing.T) {
	mustCIDR := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	base := map[string][]net.Addr{
		"Ethernet": {mustCIDR("192.168.0.11/24"), mustCIDR("fe80::5fdd:2162:71f1:268e/64")},
	}
	noisy := map[string][]net.Addr{
		"Ethernet":                          {mustCIDR("192.168.0.11/24"), mustCIDR("fe80::5fdd:2162:71f1:268e/64")},
		"Teredo Tunneling Pseudo-Interface": {mustCIDR("fe80::30de:d3af:a542:51a6/64")},
		"rvtun0":                            {mustCIDR("172.19.0.1/30")},
	}
	if a, b := addrSignature(base), addrSignature(noisy); a != b {
		t.Fatalf("виртуальные адаптеры меняют сигнатуру:\n%s\n%s", a, b)
	}

	roamed := map[string][]net.Addr{
		"Ethernet": {mustCIDR("192.168.1.20/24")},
	}
	if addrSignature(base) == addrSignature(roamed) {
		t.Fatal("смена физического адреса не видна")
	}
}

func TestNetworkSignatureDistinguishesProfilesWithTheSameAddress(t *testing.T) {
	addresses := map[string][]net.Addr{"Wi-Fi": {&net.IPNet{IP: net.IPv4(192, 168, 1, 100), Mask: net.CIDRMask(24, 32)}}}
	first := networkSignature(addresses, map[string]string{"Wi-Fi": "home"})
	second := networkSignature(addresses, map[string]string{"Wi-Fi": "guest"})
	if first == second {
		t.Fatal("an equal DHCP lease hid a change of network profile")
	}
	if withTun := networkSignature(addresses, map[string]string{"Wi-Fi": "home", "rvtun0": "vpn"}); first != withTun {
		t.Fatal("the VPN interface affected the physical network signature")
	}
}

func TestVirtualInterfaceNameRecognizesVirtualLANAdapters(t *testing.T) {
	for _, name := range []string{
		"Radmin VPN",
		"radmin",
		"Hamachi",
		"LogMeIn Hamachi Virtual Ethernet Adapter",
		"rvtun0",
		"Tailscale",
		"ZeroTier One",
		"OpenVPN Data Channel Offload",
	} {
		if !VirtualInterfaceName(name) {
			t.Errorf("VirtualInterfaceName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"Ethernet", "Wi-Fi", "Беспроводная сеть", "en0", "eth0"} {
		if VirtualInterfaceName(name) {
			t.Errorf("VirtualInterfaceName(%q) = true, want false", name)
		}
	}
}

func TestNetMonitorWaitOnlineWakesImmediately(t *testing.T) {
	nm := NewNetMonitor(nil)
	done := make(chan bool, 1)
	start := time.Now()
	go func() {
		done <- nm.WaitOnline(context.Background(), 2*time.Second)
	}()
	time.Sleep(30 * time.Millisecond)
	nm.mu.Lock()
	nm.last = NetworkStatus{Online: true, CheckedAt: time.Now().Unix()}
	close(nm.onlineCh)
	nm.mu.Unlock()

	if ok := <-done; !ok {
		t.Fatal("WaitOnline returned false after online signal")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("WaitOnline did not wake immediately: %v", elapsed)
	}
}
