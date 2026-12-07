package system

import "golang.org/x/sys/windows"

func interfaceNetworkID(index int) string {
	row := windows.MibIfRow2{InterfaceIndex: uint32(index)}
	if windows.GetIfEntry2Ex(windows.MibIfTableNormalWithoutStatistics, &row) != nil || row.NetworkGuid == (windows.GUID{}) {
		return ""
	}
	const hardwareInterface = 1
	if row.InterfaceAndOperStatusFlags&hardwareInterface == 0 {
		return ""
	}
	return row.NetworkGuid.String()
}
