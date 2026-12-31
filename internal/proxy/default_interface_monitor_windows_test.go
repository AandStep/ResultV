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
	"errors"
	"net"
	"testing"

	"golang.org/x/sys/windows"

	sys "resultproxy-wails/internal/system"
)

func TestListWindowsDefaultRouteCandidates_MissingGetIfEntry2FallsBackSafely(t *testing.T) {
	saved := findGetIfEntry2Proc
	findGetIfEntry2Proc = func() (*windows.LazyProc, error) {
		return nil, errors.New("procedure GetIfEntry2 not found")
	}
	defer func() { findGetIfEntry2Proc = saved }()

	cands, err := listPlatformDefaultRouteCandidates()
	if err != nil {
		t.Fatalf("listPlatformDefaultRouteCandidates with missing GetIfEntry2 failed: %v", err)
	}
	if idx, ok := selectPhysicalDefaultInterfaceIndex(cands, nil); ok {
		ifi, err := net.InterfaceByIndex(idx)
		if err != nil {
			t.Fatalf("InterfaceByIndex(%d): %v", idx, err)
		}
		if sys.VirtualInterfaceName(ifi.Name) {
			t.Fatalf("fallback picked virtual adapter %q", ifi.Name)
		}
	}
}

func TestListWindowsDefaultRouteCandidates_LiveHostSkipsVirtualAdapters(t *testing.T) {
	cands, err := listPlatformDefaultRouteCandidates()
	if err != nil {
		t.Fatalf("listPlatformDefaultRouteCandidates: %v", err)
	}
	if idx, ok := selectPhysicalDefaultInterfaceIndex(cands, nil); ok {
		ifi, err := net.InterfaceByIndex(idx)
		if err != nil {
			t.Fatalf("InterfaceByIndex(%d): %v", idx, err)
		}
		if sys.VirtualInterfaceName(ifi.Name) {
			t.Fatalf("live selection picked virtual adapter %q (index %d)", ifi.Name, idx)
		}
	}
}
