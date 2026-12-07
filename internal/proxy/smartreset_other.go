//go:build !windows

package proxy

import (
	"errors"
	"syscall"
)

func isConnectionResetErr(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE)
}
