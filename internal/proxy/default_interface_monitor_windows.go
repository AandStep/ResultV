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

import (
	"net"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// Windows MIB_IF_ROW2 OperStatus / Type values (ipifcons.h / ifdef.h).
	winIfOperStatusUp         uint32 = 1
	winIfTypeSoftwareLoopback uint32 = 24
	winIfTypePropVirtual      uint32 = 53
)

var (
	modIphlpapiDefaultIf = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetIfEntry2      = modIphlpapiDefaultIf.NewProc("GetIfEntry2")

	// Overridden in unit tests to verify the missing-export fallback path.
	findGetIfEntry2Proc = func() (*windows.LazyProc, error) {
		if err := procGetIfEntry2.Find(); err != nil {
			return nil, err
		}
		return procGetIfEntry2, nil
	}
)

func useFilteredDefaultInterfaceMonitor() bool { return true }

func getWindowsIfRow2(luid uint64) (alias, description string, ifType, operStatus uint32, ok bool) {
	proc, err := findGetIfEntry2Proc()
	if err != nil {
		return "", "", 0, 0, false
	}
	var row windows.MibIfRow2
	row.InterfaceLuid = luid
	r0, _, _ := syscall.SyscallN(proc.Addr(), uintptr(unsafe.Pointer(&row)))
	if r0 != 0 {
		return "", "", 0, 0, false
	}
	return windows.UTF16ToString(row.Alias[:]), windows.UTF16ToString(row.Description[:]), row.Type, row.OperStatus, true
}

func listPlatformDefaultRouteCandidates() ([]defaultRouteCandidate, error) {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return nil, err
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))

	_, getIfErr := findGetIfEntry2Proc()
	useGetIfEntry2 := getIfErr == nil

	rows := table.Rows()
	candidates := make([]defaultRouteCandidate, 0, len(rows))
	for _, row := range rows {
		if row.DestinationPrefix.PrefixLength != 0 {
			continue
		}
		iface := windows.MibIpInterfaceRow{
			Family:        windows.AF_INET,
			InterfaceLuid: row.InterfaceLuid,
		}
		if err := windows.GetIpInterfaceEntry(&iface); err != nil {
			continue
		}
		if iface.Connected == 0 || iface.DisableDefaultRoutes != 0 {
			continue
		}
		idx := int(row.InterfaceIndex)
		cand := defaultRouteCandidate{
			index:  idx,
			metric: row.Metric + iface.Metric,
		}
		if useGetIfEntry2 {
			alias, desc, ifType, operStatus, ok := getWindowsIfRow2(row.InterfaceLuid)
			if !ok {
				continue
			}
			cand.name = alias
			cand.description = desc
			cand.up = operStatus == winIfOperStatusUp
			cand.virtual = ifType == winIfTypePropVirtual || ifType == winIfTypeSoftwareLoopback
		} else {
			ifi, err := net.InterfaceByIndex(idx)
			if err != nil {
				continue
			}
			cand.name = ifi.Name
			cand.up = ifi.Flags&net.FlagUp != 0
			cand.virtual = ifi.Flags&net.FlagLoopback != 0
		}
		candidates = append(candidates, cand)
	}
	return candidates, nil
}
