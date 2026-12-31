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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	tun "github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/control"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/sagernet/sing/common/x/list"

	sys "resultproxy-wails/internal/system"
)

const (
	// defaultInterfaceDebounce matches sing-tun's 1s settle delay after a
	// route/interface notification burst.
	defaultInterfaceDebounce = time.Second

	// defaultInterfaceNoRouteGrace keeps the last known physical adapter across
	// a short link flap (e.g. Ethernet auto-negotiation or DHCP hiccup lasting
	// 2–5s). If the exact same adapter and addresses come back inside this
	// window, sing-box does not wipe defaultInterface or run ResetNetwork()
	// (which would close every live socket and QUIC transport). A switch to a
	// different adapter or new IP still applies immediately; a genuine outage
	// longer than this window still transitions to ErrNoRoute / NetworkPause.
	defaultInterfaceNoRouteGrace = 8 * time.Second
)

type defaultRouteCandidate struct {
	index       int
	name        string
	description string
	linkType    string
	virtual     bool
	up          bool
	metric      uint32
	ipv6        bool
}

// isVirtualLinkType reports whether a kernel link driver type (e.g. Linux
// netlink Link.Type()) is a tunnel/VPN/virtual device rather than a real NIC.
// Legitimate LAN topologies like bridge, bond, and vlan stay allowed.
func isVirtualLinkType(linkType string) bool {
	switch strings.ToLower(strings.TrimSpace(linkType)) {
	case "tun", "tuntap", "wireguard", "dummy", "ipip", "gre", "gretap",
		"ip6tnl", "ip6gre", "ip6gretap", "sit", "vti", "vti6", "xfrm":
		return true
	default:
		return false
	}
}

// selectPhysicalDefaultInterfaceIndex picks the lowest-metric default route
// belonging to a real, non-virtual adapter, preferring IPv4 over IPv6-only.
//
// Stock sing-tun monitors do not filter virtual LAN / VPN adapters like Radmin
// VPN, Hamachi, ZeroTier, WireGuard, or OpenVPN TAP/DCO (which may advertise a
// high-metric default route). When the physical NIC flaps for a few seconds,
// the stock monitor switches defaultInterface to the virtual adapter, resets
// every connection, and binds outbound dials into a black hole, then resets
// again when the physical NIC returns.
func selectPhysicalDefaultInterfaceIndex(candidates []defaultRouteCandidate, myInterfaces []string) (int, bool) {
	bestIndex := -1
	bestIPv6 := true
	lowestMetric := ^uint32(0)

	for _, c := range candidates {
		if !c.up || c.virtual || isVirtualLinkType(c.linkType) {
			continue
		}
		if c.name != "" && slices.Contains(myInterfaces, c.name) {
			continue
		}
		if sys.VirtualInterfaceName(c.name) || sys.VirtualInterfaceName(c.description) {
			continue
		}
		better := bestIndex == -1 ||
			(!c.ipv6 && bestIPv6) ||
			(c.ipv6 == bestIPv6 && c.metric < lowestMetric)
		if better {
			bestIndex = c.index
			bestIPv6 = c.ipv6
			lowestMetric = c.metric
		}
	}

	if bestIndex == -1 {
		return 0, false
	}
	return bestIndex, true
}

// filteredDefaultInterfaceMonitor replaces sing-tun's default-interface monitor
// via adapter.PlatformInterface so virtual LAN / tunnel adapters never hijack
// sing-box's auto_detect_interface and brief physical-link flaps do not tear
// down active sockets.
type filteredDefaultInterfaceMonitor struct {
	logger logger.Logger

	nmMu            sync.RWMutex
	networkManager  adapter.NetworkManager
	interfaceFinder control.InterfaceFinder

	newNetworkMonitor func(logger.Logger) (tun.NetworkUpdateMonitor, error)
	listCandidates    func() ([]defaultRouteCandidate, error)
	debounceDelay     time.Duration
	noRouteGrace      time.Duration

	networkMonitor   tun.NetworkUpdateMonitor
	defaultInterface atomic.Pointer[control.Interface]
	noRoute          atomic.Bool

	checkAccess      sync.Mutex
	access           sync.Mutex
	closed           bool
	checkUpdateTimer *time.Timer
	noRouteTimer     *time.Timer
	element          *list.Element[tun.NetworkUpdateCallback]
	callbacks        list.List[tun.DefaultInterfaceUpdateCallback]
	myInterfaces     []string
}

var _ platformDefaultInterfaceMonitor = (*filteredDefaultInterfaceMonitor)(nil)

func newPlatformDefaultInterfaceMonitor(log logger.Logger) platformDefaultInterfaceMonitor {
	if !useFilteredDefaultInterfaceMonitor() {
		return nil
	}
	return &filteredDefaultInterfaceMonitor{
		logger:            log,
		newNetworkMonitor: tun.NewNetworkUpdateMonitor,
		listCandidates:    listPlatformDefaultRouteCandidates,
		debounceDelay:     defaultInterfaceDebounce,
		noRouteGrace:      defaultInterfaceNoRouteGrace,
	}
}

func (m *filteredDefaultInterfaceMonitor) attachNetworkManager(nm adapter.NetworkManager) {
	if nm == nil {
		return
	}
	m.nmMu.Lock()
	m.networkManager = nm
	m.interfaceFinder = nm.InterfaceFinder()
	m.nmMu.Unlock()
}

func (m *filteredDefaultInterfaceMonitor) getNetworkState() (adapter.NetworkManager, control.InterfaceFinder) {
	m.nmMu.RLock()
	nm, finder := m.networkManager, m.interfaceFinder
	m.nmMu.RUnlock()
	if finder != nil {
		return nm, finder
	}
	m.nmMu.Lock()
	defer m.nmMu.Unlock()
	if m.interfaceFinder == nil {
		m.interfaceFinder = control.NewDefaultInterfaceFinder()
	}
	return m.networkManager, m.interfaceFinder
}

func (m *filteredDefaultInterfaceMonitor) Start() error {
	nm, err := m.newNetworkMonitor(m.logger)
	if err != nil {
		return E.Cause(err, "create network monitor")
	}
	if err := nm.Start(); err != nil {
		return E.Cause(err, "start network monitor")
	}
	el := nm.RegisterCallback(m.delayCheckUpdate)

	m.access.Lock()
	if m.closed {
		m.access.Unlock()
		nm.UnregisterCallback(el)
		_ = nm.Close()
		return nil
	}
	m.networkMonitor = nm
	m.element = el
	m.access.Unlock()

	m.postCheckUpdate()
	return nil
}

func (m *filteredDefaultInterfaceMonitor) Close() error {
	m.access.Lock()
	m.closed = true
	if m.checkUpdateTimer != nil {
		m.checkUpdateTimer.Stop()
		m.checkUpdateTimer = nil
	}
	if m.noRouteTimer != nil {
		m.noRouteTimer.Stop()
		m.noRouteTimer = nil
	}
	el := m.element
	m.element = nil
	nm := m.networkMonitor
	m.networkMonitor = nil
	m.access.Unlock()

	if nm != nil {
		if el != nil {
			nm.UnregisterCallback(el)
		}
		return nm.Close()
	}
	return nil
}

func (m *filteredDefaultInterfaceMonitor) isClosed() bool {
	m.access.Lock()
	closed := m.closed
	m.access.Unlock()
	return closed
}

func (m *filteredDefaultInterfaceMonitor) delayCheckUpdate() {
	m.access.Lock()
	defer m.access.Unlock()
	if m.closed {
		return
	}
	if m.checkUpdateTimer == nil {
		m.checkUpdateTimer = time.AfterFunc(m.debounceDelay, m.postCheckUpdate)
	} else {
		m.checkUpdateTimer.Reset(m.debounceDelay)
	}
}

func (m *filteredDefaultInterfaceMonitor) cancelNoRouteTimer() {
	m.access.Lock()
	if m.noRouteTimer != nil {
		m.noRouteTimer.Stop()
		m.noRouteTimer = nil
	}
	m.access.Unlock()
}

func (m *filteredDefaultInterfaceMonitor) armNoRouteTimer() {
	m.access.Lock()
	defer m.access.Unlock()
	if m.closed || m.noRouteTimer != nil {
		return
	}
	m.noRouteTimer = time.AfterFunc(m.noRouteGrace, m.expireNoRoute)
}

func (m *filteredDefaultInterfaceMonitor) updateInterfaces(nm adapter.NetworkManager, finder control.InterfaceFinder) error {
	if nm != nil {
		return nm.UpdateInterfaces()
	}
	return finder.Update()
}

func (m *filteredDefaultInterfaceMonitor) selectDefaultInterface(finder control.InterfaceFinder) (*control.Interface, error) {
	m.access.Lock()
	myIfaces := append([]string(nil), m.myInterfaces...)
	m.access.Unlock()

	candidates, err := m.listCandidates()
	if err != nil {
		return nil, err
	}
	idx, ok := selectPhysicalDefaultInterfaceIndex(candidates, myIfaces)
	if !ok {
		return nil, tun.ErrNoRoute
	}
	newInterface, err := finder.ByIndex(idx)
	if err != nil {
		return nil, E.Cause(err, "find updated interface index ", idx)
	}
	return newInterface, nil
}

func (m *filteredDefaultInterfaceMonitor) applyFoundInterfaceLocked(newInterface *control.Interface) {
	m.cancelNoRouteTimer()
	m.noRoute.Store(false)
	oldInterface := m.defaultInterface.Swap(newInterface)
	if tun.InterfaceChanged(oldInterface, newInterface) {
		m.emit(newInterface, 0)
	}
}

func (m *filteredDefaultInterfaceMonitor) applyNoRouteLocked() {
	if !m.noRoute.Load() {
		m.noRoute.Store(true)
		m.defaultInterface.Store(nil)
		m.emit(nil, 0)
	}
}

func (m *filteredDefaultInterfaceMonitor) postCheckUpdate() {
	m.checkAccess.Lock()
	defer m.checkAccess.Unlock()
	if m.isClosed() {
		return
	}
	nm, finder := m.getNetworkState()
	if err := m.updateInterfaces(nm, finder); err != nil {
		if m.logger != nil {
			m.logger.Error("update interface: ", err)
		}
		m.delayCheckUpdate()
		return
	}
	newInterface, err := m.selectDefaultInterface(finder)
	if err == nil {
		m.applyFoundInterfaceLocked(newInterface)
		return
	}
	if errors.Is(err, tun.ErrNoRoute) {
		if m.noRoute.Load() {
			return
		}
		if m.defaultInterface.Load() == nil || m.noRouteGrace <= 0 {
			m.applyNoRouteLocked()
			return
		}
		m.armNoRouteTimer()
		return
	}
	if m.logger != nil {
		m.logger.Error("check interface: ", err)
	}
	m.delayCheckUpdate()
}

func (m *filteredDefaultInterfaceMonitor) expireNoRoute() {
	m.checkAccess.Lock()
	defer m.checkAccess.Unlock()

	m.access.Lock()
	if m.closed || m.noRouteTimer == nil {
		m.access.Unlock()
		return
	}
	m.noRouteTimer = nil
	m.access.Unlock()

	nm, finder := m.getNetworkState()
	if err := m.updateInterfaces(nm, finder); err == nil {
		if newInterface, selErr := m.selectDefaultInterface(finder); selErr == nil {
			m.applyFoundInterfaceLocked(newInterface)
			return
		}
	}
	m.applyNoRouteLocked()
}

func (m *filteredDefaultInterfaceMonitor) DefaultInterface() *control.Interface {
	return m.defaultInterface.Load()
}

func (m *filteredDefaultInterfaceMonitor) OverrideAndroidVPN() bool { return false }
func (m *filteredDefaultInterfaceMonitor) AndroidVPNEnabled() bool  { return false }

func (m *filteredDefaultInterfaceMonitor) RegisterCallback(callback tun.DefaultInterfaceUpdateCallback) *list.Element[tun.DefaultInterfaceUpdateCallback] {
	m.access.Lock()
	defer m.access.Unlock()
	return m.callbacks.PushBack(callback)
}

func (m *filteredDefaultInterfaceMonitor) UnregisterCallback(element *list.Element[tun.DefaultInterfaceUpdateCallback]) {
	m.access.Lock()
	defer m.access.Unlock()
	m.callbacks.Remove(element)
}

func (m *filteredDefaultInterfaceMonitor) emit(defaultInterface *control.Interface, flags int) {
	m.access.Lock()
	callbacks := m.callbacks.Array()
	m.access.Unlock()
	for _, callback := range callbacks {
		callback(defaultInterface, flags)
	}
}

func (m *filteredDefaultInterfaceMonitor) RegisterMyInterface(interfaceName string) {
	m.access.Lock()
	defer m.access.Unlock()
	m.myInterfaces = append(m.myInterfaces, interfaceName)
}

func (m *filteredDefaultInterfaceMonitor) MyInterfaces() []string {
	m.access.Lock()
	defer m.access.Unlock()
	return append([]string(nil), m.myInterfaces...)
}
