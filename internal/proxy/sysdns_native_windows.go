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

//go:build windows

package proxy

// Native (PowerShell-free) adapter DNS list/set/reset.
//
// The PowerShell-based implementation spawns powershell.exe once per call plus
// once per adapter; a cold interpreter start is ~300-600ms, which dominated both
// connect (Override) and disconnect (Restore). These functions call the iphlpapi
// equivalents directly — no process spawn, sub-millisecond.
//
// They are the *fast path*: the dispatchers in sysdns_windows.go fall back to the
// PowerShell implementation if a native call errors or (for apply) fails a
// read-back verification, so a subtle Win32 mistake degrades to "as slow as
// before", never to a broken leak-protection feature.

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modIPHLPAPI                     = windows.NewLazySystemDLL("iphlpapi.dll")
	procSetInterfaceDnsSettings     = modIPHLPAPI.NewProc("SetInterfaceDnsSettings")
	procConvertInterfaceIndexToLuid = modIPHLPAPI.NewProc("ConvertInterfaceIndexToLuid")
	procConvertInterfaceLuidToGuid  = modIPHLPAPI.NewProc("ConvertInterfaceLuidToGuid")
)

const (
	dnsInterfaceSettingsVersion1 = 1
	dnsSettingNameServer         = 0x0002 // DNS_SETTING_NAMESERVER (IPv4 servers)
)

// dnsInterfaceSettings mirrors Win32 DNS_INTERFACE_SETTINGS (netioapi.h). On
// amd64 Go inserts the same 4-byte gap between Version and the 8-byte-aligned
// Flags that the C compiler does, so the layout matches.
type dnsInterfaceSettings struct {
	Version             uint32
	Flags               uint64
	Domain              *uint16
	NameServer          *uint16
	SearchList          *uint16
	RegistrationEnabled uint32
	RegisterAdapterName uint32
	EnableLLMNR         uint32
	QueryAdapterName    uint32
	ProfileNameServer   *uint16
}

// interfaceGUIDForIndex resolves an interface index to the interface GUID that
// SetInterfaceDnsSettings expects (index → LUID → GUID).
func interfaceGUIDForIndex(ifIdx int) (windows.GUID, error) {
	var luid uint64
	if ret, _, _ := procConvertInterfaceIndexToLuid.Call(
		uintptr(uint32(ifIdx)), uintptr(unsafe.Pointer(&luid)),
	); ret != 0 {
		return windows.GUID{}, fmt.Errorf("ConvertInterfaceIndexToLuid(%d): status %d", ifIdx, ret)
	}
	var guid windows.GUID
	if ret, _, _ := procConvertInterfaceLuidToGuid.Call(
		uintptr(unsafe.Pointer(&luid)), uintptr(unsafe.Pointer(&guid)),
	); ret != 0 {
		return windows.GUID{}, fmt.Errorf("ConvertInterfaceLuidToGuid: status %d", ret)
	}
	return guid, nil
}

// buildDNSInterfaceSettings constructs the DNS_INTERFACE_SETTINGS struct for
// SetInterfaceDnsSettings. Always populates NameServer with a non-NULL UTF-16
// pointer (L"" when resetting to DHCP): Windows rejects a NULL NameServer when
// DNS_SETTING_NAMESERVER is set with ERROR_INVALID_PARAMETER (87), forcing a
// ~1.2s fallback to netsh/PowerShell. Matches WireGuard's winipcfg.FlushDNS.
func buildDNSInterfaceSettings(servers []string, reset bool) (dnsInterfaceSettings, *uint16, error) {
	raw := ""
	if !reset && len(servers) > 0 {
		raw = strings.Join(servers, ",")
	}
	ns, err := windows.UTF16PtrFromString(raw)
	if err != nil {
		return dnsInterfaceSettings{}, nil, err
	}
	settings := dnsInterfaceSettings{
		Version:    dnsInterfaceSettingsVersion1,
		Flags:      dnsSettingNameServer,
		NameServer: ns,
	}
	return settings, ns, nil
}

// setInterfaceDNSNative applies (reset=false) or clears to DHCP (reset=true) the
// IPv4 nameservers on the interface identified by guid. The GUID is 16 bytes, so
// the x64 ABI passes it by reference — hence &guid, not the value.
func setInterfaceDNSNative(guid windows.GUID, servers []string, reset bool) error {
	// Absent before Windows 10 2004; LazyProc.Call would panic.
	if err := procSetInterfaceDnsSettings.Find(); err != nil {
		return err
	}
	settings, ns, err := buildDNSInterfaceSettings(servers, reset)
	if err != nil {
		return err
	}
	ret, _, _ := procSetInterfaceDnsSettings.Call(
		uintptr(unsafe.Pointer(&guid)),
		uintptr(unsafe.Pointer(&settings)),
	)
	runtime.KeepAlive(ns)
	runtime.KeepAlive(&settings)
	if ret != 0 {
		return fmt.Errorf("SetInterfaceDnsSettings: status %d", ret)
	}
	return nil
}

func setAdapterDNSNative(ifIdx int, servers []string) error {
	clean := make([]string, 0, len(servers))
	seen := make(map[string]struct{}, len(servers))
	for _, s := range servers {
		s = strings.TrimSpace(s)
		if !isSafeDNSToken(s) {
			return fmt.Errorf("unsafe dns server token: %q", s)
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		clean = append(clean, s)
	}
	guid, err := interfaceGUIDForIndex(ifIdx)
	if err != nil {
		return err
	}
	return setInterfaceDNSNative(guid, clean, false)
}

func resetAdapterDNSNative(ifIdx int) error {
	guid, err := interfaceGUIDForIndex(ifIdx)
	if err != nil {
		return err
	}
	return setInterfaceDNSNative(guid, nil, true)
}

// adapterIsDHCPDNS reports whether the IPv4 interface identified by its
// adapter GUID (e.g. "{1F2204B3-...}") obtains DNS via DHCP rather than a
// static NameServer override. Reads the standard Tcpip interface key present
// since Windows XP (compatible with Windows 10 LTSB 1607). On read failure
// returns false (conservative: Restore re-applies the captured servers).
func adapterIsDHCPDNS(adapterGUID string) bool {
	g := strings.TrimSpace(adapterGUID)
	if g == "" {
		return false
	}
	path := `SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\` + g
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue("NameServer")
	if err != nil {
		// Missing NameServer value means no static IPv4 DNS is configured -> DHCP.
		return errors.Is(err, registry.ErrNotExist)
	}
	return strings.TrimSpace(val) == ""
}

// listAllAdapterDNSNative enumerates IPv4 nameservers across ALL adapters
// (including virtual/TUN adapters) via GetAdaptersAddresses.
//
// Separated from listAdapterDNSNative so verifyAdapterDNS can confirm DNS
// applied to our own TUN adapter (rvtun0) instead of filtering it out and
// forcing every tunnel connect down the netsh -> PowerShell fallback (~1.5-3.5s).
func listAllAdapterDNSNative() ([]adapterDNS, error) {
	const family = uint32(windows.AF_INET)
	flags := uint32(windows.GAA_FLAG_SKIP_UNICAST | windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST)

	var size uint32
	err := windows.GetAdaptersAddresses(family, flags, 0, nil, &size)
	if err != nil && !errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
		return nil, err
	}
	if size == 0 {
		return nil, nil
	}
	buf := make([]byte, size)
	aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
	if err := windows.GetAdaptersAddresses(family, flags, 0, aa, &size); err != nil {
		return nil, err
	}

	var out []adapterDNS
	for cur := aa; cur != nil; cur = cur.Next {
		var servers []string
		seen := make(map[string]struct{}, 2)
		for dns := cur.FirstDnsServerAddress; dns != nil; dns = dns.Next {
			ip := dns.Address.IP()
			if ip == nil {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				s := v4.String()
				if _, dup := seen[s]; dup {
					continue
				}
				seen[s] = struct{}{}
				servers = append(servers, s)
			}
		}
		if len(servers) == 0 {
			continue
		}
		guid := windows.BytePtrToString(cur.AdapterName)
		out = append(out, adapterDNS{
			InterfaceIndex:  int(cur.IfIndex),
			InterfaceAlias:  windows.UTF16PtrToString(cur.FriendlyName),
			ServerAddresses: servers,
			DHCP:            adapterIsDHCPDNS(guid),
			operDown:        cur.OperStatus != windows.IfOperStatusUp,
		})
	}
	runtime.KeepAlive(buf)
	return out, nil
}

// listAllAdapterDNSNativeFn is overridable in tests.
var listAllAdapterDNSNativeFn = listAllAdapterDNSNative

// listAdapterDNSNative enumerates IPv4 nameservers per active physical adapter
// via GetAdaptersAddresses, returning the same shape as the PowerShell lister
// so the snapshot format is unchanged. Disconnected NICs and tunnel/virtual
// adapters are dropped so Override/Restore never stall on media-disconnected
// or virtual interfaces falling back to netsh/PowerShell.
func listAdapterDNSNative() ([]adapterDNS, error) {
	all, err := listAllAdapterDNSNativeFn()
	if err != nil {
		return nil, err
	}
	up := make([]adapterDNS, 0, len(all))
	for _, a := range all {
		if a.operDown {
			continue
		}
		up = append(up, a)
	}
	return filterPhysicalAdapterDNS(up), nil
}

// verifyAdapterDNS confirms the interface's live IPv4 nameservers match want (as
// a set of unique addresses). Routers commonly advertise the same gateway IP
// twice (e.g. ["192.168.0.1","192.168.0.1"]), so comparing unique sets prevents
// false negatives that would fall back to netsh -> PowerShell (+1.4-2.1s).
// Uses listAllAdapterDNSNativeFn (unfiltered) so tunnel adapters like rvtun0
// can be verified natively.
func verifyAdapterDNS(ifIdx int, want []string) bool {
	adapters, err := listAllAdapterDNSNativeFn()
	if err != nil {
		return false
	}
	wantSet := make(map[string]struct{}, len(want))
	for _, s := range want {
		s = strings.TrimSpace(s)
		if s != "" {
			wantSet[s] = struct{}{}
		}
	}
	for _, a := range adapters {
		if a.InterfaceIndex != ifIdx {
			continue
		}
		gotSet := make(map[string]struct{}, len(a.ServerAddresses))
		for _, s := range a.ServerAddresses {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if _, ok := wantSet[s]; !ok {
				return false
			}
			gotSet[s] = struct{}{}
		}
		return len(gotSet) == len(wantSet)
	}
	return false
}
