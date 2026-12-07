//go:build windows

package proxy

import "syscall"

func testResetErrno() error {
	return syscall.WSAECONNRESET
}
