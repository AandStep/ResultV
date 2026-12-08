//go:build !darwin && !linux && !windows

package system

func KeepInvokerOwnership() func() { return func() {} }
