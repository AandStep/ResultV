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
	"testing"

	"golang.org/x/sys/windows"
)

// SetInterfaceDnsSettings exists only since Windows 10 2004 (build 19041).
// On older builds the native path must fail with an error so setAdapterDNS
// falls back to PowerShell, instead of panicking and killing the process.
func TestSetInterfaceDNSNative_MissingProcIsError(t *testing.T) {
	old := procSetInterfaceDnsSettings
	t.Cleanup(func() { procSetInterfaceDnsSettings = old })
	procSetInterfaceDnsSettings = modIPHLPAPI.NewProc("SetInterfaceDnsSettingsDoesNotExist")

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked instead of returning an error: %v", r)
		}
	}()
	if err := setInterfaceDNSNative(windows.GUID{}, nil, true); err == nil {
		t.Fatal("expected an error for a missing procedure")
	}
}

// Windows SetInterfaceDnsSettings with DNS_SETTING_NAMESERVER rejects a NULL
// NameServer pointer with ERROR_INVALID_PARAMETER (87). Resetting to DHCP must
// pass a non-NULL pointer to an empty UTF-16 string (L""), matching winipcfg.
func TestBuildDNSInterfaceSettings_ResetUsesEmptyUTF16String(t *testing.T) {
	settings, ns, err := buildDNSInterfaceSettings(nil, true)
	if err != nil {
		t.Fatalf("buildDNSInterfaceSettings(reset=true): %v", err)
	}
	if settings.Version != dnsInterfaceSettingsVersion1 {
		t.Fatalf("Version = %d, want %d", settings.Version, dnsInterfaceSettingsVersion1)
	}
	if settings.Flags != dnsSettingNameServer {
		t.Fatalf("Flags = %#x, want %#x", settings.Flags, dnsSettingNameServer)
	}
	if settings.NameServer == nil || ns == nil {
		t.Fatal("NameServer must be non-nil (L\"\") on DHCP reset")
	}
	if got := windows.UTF16PtrToString(settings.NameServer); got != "" {
		t.Fatalf("NameServer = %q, want empty string", got)
	}

	settings, _, err = buildDNSInterfaceSettings([]string{"1.1.1.1", "8.8.8.8"}, false)
	if err != nil {
		t.Fatalf("buildDNSInterfaceSettings(reset=false): %v", err)
	}
	if got := windows.UTF16PtrToString(settings.NameServer); got != "1.1.1.1,8.8.8.8" {
		t.Fatalf("NameServer = %q, want %q", got, "1.1.1.1,8.8.8.8")
	}
}
