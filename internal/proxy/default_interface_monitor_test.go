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
	"net/netip"
	"sync"
	"testing"
	"time"

	tun "github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/control"
	"github.com/sagernet/sing/common/logger"
	"github.com/sagernet/sing/common/x/list"
)

type stubNetworkUpdateMonitor struct {
	mu        sync.Mutex
	callbacks list.List[tun.NetworkUpdateCallback]
	started   bool
	closed    bool
}

func (s *stubNetworkUpdateMonitor) Start() error {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	return nil
}

func (s *stubNetworkUpdateMonitor) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *stubNetworkUpdateMonitor) RegisterCallback(cb tun.NetworkUpdateCallback) *list.Element[tun.NetworkUpdateCallback] {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.callbacks.PushBack(cb)
}

func (s *stubNetworkUpdateMonitor) UnregisterCallback(el *list.Element[tun.NetworkUpdateCallback]) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callbacks.Remove(el)
}

func (s *stubNetworkUpdateMonitor) trigger() {
	s.mu.Lock()
	cbs := s.callbacks.Array()
	s.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
}

type stubInterfaceFinder struct {
	mu     sync.RWMutex
	byIdx  map[int]*control.Interface
	byName map[string]*control.Interface
}

func newStubInterfaceFinder(ifaces ...*control.Interface) *stubInterfaceFinder {
	f := &stubInterfaceFinder{}
	f.set(ifaces...)
	return f
}

func (f *stubInterfaceFinder) set(ifaces ...*control.Interface) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byIdx = make(map[int]*control.Interface, len(ifaces))
	f.byName = make(map[string]*control.Interface, len(ifaces))
	for _, iface := range ifaces {
		cp := *iface
		f.byIdx[cp.Index] = &cp
		f.byName[cp.Name] = &cp
	}
}

func (f *stubInterfaceFinder) Update() error { return nil }
func (f *stubInterfaceFinder) UpdateInterfaces(ifaces []control.Interface) {
	ptrs := make([]*control.Interface, len(ifaces))
	for i := range ifaces {
		cp := ifaces[i]
		ptrs[i] = &cp
	}
	f.set(ptrs...)
}

func (f *stubInterfaceFinder) Interfaces() []control.Interface {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]control.Interface, 0, len(f.byIdx))
	for _, iface := range f.byIdx {
		out = append(out, *iface)
	}
	return out
}

func (f *stubInterfaceFinder) ByName(name string) (*control.Interface, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if iface, ok := f.byName[name]; ok {
		cp := *iface
		return &cp, nil
	}
	return nil, errors.New("interface not found")
}

func (f *stubInterfaceFinder) ByIndex(index int) (*control.Interface, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if iface, ok := f.byIdx[index]; ok {
		cp := *iface
		return &cp, nil
	}
	return nil, errors.New("interface not found")
}

func (f *stubInterfaceFinder) ByAddr(netip.Addr) (*control.Interface, error) {
	return nil, errors.New("not implemented")
}

func (f *stubInterfaceFinder) RegisterInterfaceUpdateCallback(control.InterfaceUpdateCallback) *list.Element[control.InterfaceUpdateCallback] {
	return nil
}

func (f *stubInterfaceFinder) UnregisterInterfaceUpdateCallback(*list.Element[control.InterfaceUpdateCallback]) {
}

func testControlIface(idx int, name, cidr string) *control.Interface {
	return &control.Interface{
		Index:     idx,
		MTU:       1500,
		Name:      name,
		Addresses: []netip.Prefix{netip.MustParsePrefix(cidr)},
		Flags:     net.FlagUp | net.FlagBroadcast | net.FlagMulticast,
	}
}

func TestSelectPhysicalDefaultInterfaceIndex_SkipsVirtualAdapters(t *testing.T) {
	radminOnly := []defaultRouteCandidate{
		{
			index:       3,
			name:        "Radmin VPN",
			description: "Famatech Radmin VPN Ethernet Adapter",
			up:          true,
			metric:      9257,
		},
	}
	if idx, ok := selectPhysicalDefaultInterfaceIndex(radminOnly, nil); ok {
		t.Fatalf("expected Radmin VPN alone to be rejected, got index %d", idx)
	}

	mixed := []defaultRouteCandidate{
		{
			index:       3,
			name:        "Radmin VPN",
			description: "Famatech Radmin VPN Ethernet Adapter",
			up:          true,
			metric:      1, // Even a lower metric must never win over a real NIC.
		},
		{
			index:       18,
			name:        "Подключение по локальной сети 2",
			description: "Wintun Userspace Tunnel #2",
			up:          true,
			metric:      5,
		},
		{
			index:  23,
			name:   "OpenVPN Data Channel Offload",
			up:     true,
			metric: 10,
		},
		{
			index:    30,
			name:     "mullvad0",
			linkType: "wireguard", // Linux kernel WG even with a non-matching name.
			up:       true,
			metric:   1,
		},
		{
			index:    31,
			name:     "corp0",
			linkType: "tuntap", // Linux tun/tap even with a custom name.
			up:       true,
			metric:   2,
		},
		{
			index:  5,
			name:   "custom-vpn",
			up:     true,
			metric: 2,
		},
		{
			index:       4,
			name:        "Ethernet",
			description: "Realtek Gaming GbE Family Controller",
			linkType:    "device",
			up:          true,
			metric:      25,
		},
		{
			index:       7,
			name:        "Wi-Fi",
			description: "Intel(R) Wi-Fi 6",
			linkType:    "device",
			up:          true,
			metric:      35,
		},
	}
	idx, ok := selectPhysicalDefaultInterfaceIndex(mixed, []string{"custom-vpn"})
	if !ok || idx != 4 {
		t.Fatalf("selectPhysicalDefaultInterfaceIndex = (%d, %v), want (4, true)", idx, ok)
	}
}

func TestSelectPhysicalDefaultInterfaceIndex_LinuxBridgeAndIPv4Preference(t *testing.T) {
	// Bridge/VLAN are valid LAN uplinks on Linux; IPv4 default route takes
	// precedence over an IPv6-only route, while IPv6-only still works alone.
	dual := []defaultRouteCandidate{
		{index: 2, name: "wlan0", linkType: "device", up: true, metric: 10, ipv6: true},
		{index: 3, name: "br0", linkType: "bridge", up: true, metric: 100, ipv6: false},
	}
	idx, ok := selectPhysicalDefaultInterfaceIndex(dual, nil)
	if !ok || idx != 3 {
		t.Fatalf("dual-stack pick = (%d, %v), want IPv4 br0 (3, true)", idx, ok)
	}

	v6Only := []defaultRouteCandidate{
		{index: 2, name: "wlan0", linkType: "device", up: true, metric: 100, ipv6: true},
		{index: 4, name: "eth0", linkType: "device", up: true, metric: 50, ipv6: true},
	}
	idx, ok = selectPhysicalDefaultInterfaceIndex(v6Only, nil)
	if !ok || idx != 4 {
		t.Fatalf("ipv6-only pick = (%d, %v), want lowest-metric eth0 (4, true)", idx, ok)
	}
}

func TestFilteredDefaultInterfaceMonitor_SurvivesBriefFlapWithoutReset(t *testing.T) {
	eth := testControlIface(4, "Ethernet", "192.168.0.12/24")
	radmin := testControlIface(3, "Radmin VPN", "26.122.154.131/8")

	ethCand := defaultRouteCandidate{
		index: 4, name: "Ethernet", description: "Realtek Gaming GbE Family Controller",
		up: true, metric: 25,
	}
	radminCand := defaultRouteCandidate{
		index: 3, name: "Radmin VPN", description: "Famatech Radmin VPN Ethernet Adapter",
		up: true, metric: 9257,
	}

	var mu sync.Mutex
	cands := []defaultRouteCandidate{radminCand, ethCand}

	stubNetMon := &stubNetworkUpdateMonitor{}
	finder := newStubInterfaceFinder(eth, radmin)

	mon := &filteredDefaultInterfaceMonitor{
		logger:            logger.NOP(),
		interfaceFinder:   finder,
		newNetworkMonitor: func(logger.Logger) (tun.NetworkUpdateMonitor, error) { return stubNetMon, nil },
		listCandidates: func() ([]defaultRouteCandidate, error) {
			mu.Lock()
			defer mu.Unlock()
			return append([]defaultRouteCandidate(nil), cands...), nil
		},
		debounceDelay: 15 * time.Millisecond,
		noRouteGrace:  250 * time.Millisecond,
	}

	if err := mon.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mon.Close()

	if got := mon.DefaultInterface(); got == nil || got.Index != 4 {
		t.Fatalf("initial DefaultInterface = %+v, want index 4", got)
	}

	events := make(chan *control.Interface, 8)
	mon.RegisterCallback(func(iface *control.Interface, _ int) {
		events <- iface
	})

	// Ethernet disappears, leaving only Radmin VPN.
	mu.Lock()
	cands = []defaultRouteCandidate{radminCand}
	mu.Unlock()
	stubNetMon.trigger()

	time.Sleep(60 * time.Millisecond)

	// Must NOT switch to Radmin VPN and must NOT drop to nil during grace window.
	if got := mon.DefaultInterface(); got == nil || got.Index != 4 {
		t.Fatalf("during brief flap DefaultInterface = %+v, want preserved index 4", got)
	}

	// Ethernet returns with the exact same address before grace expires.
	mu.Lock()
	cands = []defaultRouteCandidate{radminCand, ethCand}
	mu.Unlock()
	stubNetMon.trigger()

	time.Sleep(300 * time.Millisecond)

	select {
	case ev := <-events:
		t.Fatalf("expected 0 ResetNetwork callbacks across brief same-IP Ethernet flap, got %+v", ev)
	default:
	}
	if got := mon.DefaultInterface(); got == nil || got.Index != 4 {
		t.Fatalf("after flap recovery DefaultInterface = %+v, want index 4", got)
	}
}

func TestFilteredDefaultInterfaceMonitor_SwitchesImmediatelyOnDifferentAdapterOrIP(t *testing.T) {
	eth := testControlIface(4, "Ethernet", "192.168.0.12/24")
	wifi := testControlIface(7, "Wi-Fi", "192.168.1.50/24")

	ethCand := defaultRouteCandidate{index: 4, name: "Ethernet", up: true, metric: 25}
	wifiCand := defaultRouteCandidate{index: 7, name: "Wi-Fi", up: true, metric: 35}

	var mu sync.Mutex
	cands := []defaultRouteCandidate{ethCand}

	stubNetMon := &stubNetworkUpdateMonitor{}
	finder := newStubInterfaceFinder(eth, wifi)

	mon := &filteredDefaultInterfaceMonitor{
		logger:            logger.NOP(),
		interfaceFinder:   finder,
		newNetworkMonitor: func(logger.Logger) (tun.NetworkUpdateMonitor, error) { return stubNetMon, nil },
		listCandidates: func() ([]defaultRouteCandidate, error) {
			mu.Lock()
			defer mu.Unlock()
			return append([]defaultRouteCandidate(nil), cands...), nil
		},
		debounceDelay: 15 * time.Millisecond,
		noRouteGrace:  5 * time.Second, // long grace must NOT delay switching to Wi-Fi
	}
	if err := mon.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mon.Close()

	events := make(chan *control.Interface, 8)
	mon.RegisterCallback(func(iface *control.Interface, _ int) {
		events <- iface
	})

	// Switch from Ethernet to Wi-Fi.
	mu.Lock()
	cands = []defaultRouteCandidate{wifiCand}
	mu.Unlock()
	stubNetMon.trigger()

	select {
	case ev := <-events:
		if ev == nil || ev.Index != 7 {
			t.Fatalf("expected immediate switch to Wi-Fi (7), got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for immediate switch to Wi-Fi")
	}

	// Wi-Fi gets a new IP address after a brief flap.
	mu.Lock()
	cands = nil
	mu.Unlock()
	stubNetMon.trigger()
	time.Sleep(40 * time.Millisecond)

	finder.set(eth, testControlIface(7, "Wi-Fi", "10.0.0.42/24"))
	mu.Lock()
	cands = []defaultRouteCandidate{wifiCand}
	mu.Unlock()
	stubNetMon.trigger()

	select {
	case ev := <-events:
		if ev == nil || ev.Index != 7 || ev.Addresses[0].String() != "10.0.0.42/24" {
			t.Fatalf("expected update on IP change, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for IP-change update")
	}
}

func TestFilteredDefaultInterfaceMonitor_EmitsNilAfterSustainedOutage(t *testing.T) {
	eth := testControlIface(4, "Ethernet", "192.168.0.12/24")
	ethCand := defaultRouteCandidate{index: 4, name: "Ethernet", up: true, metric: 25}
	radminCand := defaultRouteCandidate{index: 3, name: "Radmin VPN", up: true, metric: 9257}

	var mu sync.Mutex
	cands := []defaultRouteCandidate{ethCand, radminCand}

	stubNetMon := &stubNetworkUpdateMonitor{}
	finder := newStubInterfaceFinder(eth)

	mon := &filteredDefaultInterfaceMonitor{
		logger:            logger.NOP(),
		interfaceFinder:   finder,
		newNetworkMonitor: func(logger.Logger) (tun.NetworkUpdateMonitor, error) { return stubNetMon, nil },
		listCandidates: func() ([]defaultRouteCandidate, error) {
			mu.Lock()
			defer mu.Unlock()
			return append([]defaultRouteCandidate(nil), cands...), nil
		},
		debounceDelay: 15 * time.Millisecond,
		noRouteGrace:  80 * time.Millisecond,
	}
	if err := mon.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mon.Close()

	events := make(chan *control.Interface, 8)
	mon.RegisterCallback(func(iface *control.Interface, _ int) {
		events <- iface
	})

	// Ethernet stays down past the grace period.
	mu.Lock()
	cands = []defaultRouteCandidate{radminCand}
	mu.Unlock()
	stubNetMon.trigger()

	select {
	case ev := <-events:
		if ev != nil {
			t.Fatalf("expected nil event after sustained outage, got %+v", ev)
		}
	case <-time.After(600 * time.Millisecond):
		t.Fatal("timed out waiting for no-route notification")
	}
	if got := mon.DefaultInterface(); got != nil {
		t.Fatalf("expected DefaultInterface == nil during sustained outage, got %+v", got)
	}

	// Ethernet eventually returns — must wake and emit Ethernet.
	mu.Lock()
	cands = []defaultRouteCandidate{ethCand, radminCand}
	mu.Unlock()
	stubNetMon.trigger()

	select {
	case ev := <-events:
		if ev == nil || ev.Index != 4 {
			t.Fatalf("expected recovery event for Ethernet (4), got %+v", ev)
		}
	case <-time.After(600 * time.Millisecond):
		t.Fatal("timed out waiting for recovery event")
	}
}
