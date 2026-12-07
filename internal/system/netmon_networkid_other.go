//go:build !windows

package system

func interfaceNetworkID(int) string { return "" }
