package system

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modNetmonIPHLPAPI = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetIfEntry2Ex = modNetmonIPHLPAPI.NewProc("GetIfEntry2Ex")
	procGetIfEntry2   = modNetmonIPHLPAPI.NewProc("GetIfEntry2")
)

func getIfEntry2(row *windows.MibIfRow2) error {
	if procGetIfEntry2Ex.Find() == nil {
		r0, _, _ := syscall.SyscallN(
			procGetIfEntry2Ex.Addr(),
			uintptr(windows.MibIfTableNormalWithoutStatistics),
			uintptr(unsafe.Pointer(row)),
		)
		if r0 != 0 {
			return syscall.Errno(r0)
		}
		return nil
	}
	if err := procGetIfEntry2.Find(); err != nil {
		return err
	}
	r0, _, _ := syscall.SyscallN(procGetIfEntry2.Addr(), uintptr(unsafe.Pointer(row)))
	if r0 != 0 {
		return syscall.Errno(r0)
	}
	return nil
}

func interfaceNetworkID(index int) string {
	row := windows.MibIfRow2{InterfaceIndex: uint32(index)}
	if getIfEntry2(&row) != nil || row.NetworkGuid == (windows.GUID{}) {
		return ""
	}
	const hardwareInterface = 1
	if row.InterfaceAndOperStatusFlags&hardwareInterface == 0 {
		return ""
	}
	return row.NetworkGuid.String()
}
