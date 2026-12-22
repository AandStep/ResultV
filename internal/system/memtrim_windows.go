// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

//go:build windows

package system

import (
	"os"
	"runtime/debug"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

const (
	defaultGoGCPercent   = 50
	defaultGoMemoryLimit = 96 << 20 // 96 MiB soft cap
	memTrimCooldown      = 5 * time.Second
)

var (
	dllKernel32MemTrim        = windows.NewLazySystemDLL("kernel32.dll")
	procSetProcessWorkingSet  = dllKernel32MemTrim.NewProc("SetProcessWorkingSetSizeEx")
	lastMemTrimUnixNano       atomic.Int64
)

// ConfigureGoRuntimeMemory sets conservative GC defaults for a long-running
// desktop VPN client unless the user explicitly configured GOGC or GOMEMLIMIT.
func ConfigureGoRuntimeMemory() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(defaultGoGCPercent)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(defaultGoMemoryLimit)
	}
}

// TrimProcessMemory returns unused Go heap pages to the OS and asks Windows to
// trim the current process working set. Rate-limited so rapid tray/disconnect
// transitions do not trigger back-to-back STW collections.
//
// Uses SetProcessWorkingSetSizeEx (available since Windows XP SP2 / 2003 SP1,
// safe on Windows 10 LTSB 1607 build 14393), guarded with LazyProc.Find().
func TrimProcessMemory() {
	now := time.Now().UnixNano()
	prev := lastMemTrimUnixNano.Load()
	if prev != 0 && time.Duration(now-prev) < memTrimCooldown {
		return
	}
	if !lastMemTrimUnixNano.CompareAndSwap(prev, now) {
		return
	}

	debug.FreeOSMemory()
	trimWorkingSetWindows()
}

func trimWorkingSetWindows() {
	if err := procSetProcessWorkingSet.Find(); err != nil {
		return
	}
	// Passing (SIZE_T)-1 for both min and max instructs Windows to temporarily
	// trim the working set of the current process.
	const trimSentinel = ^uintptr(0)
	h := windows.CurrentProcess()
	_, _, _ = procSetProcessWorkingSet.Call(
		uintptr(h),
		trimSentinel,
		trimSentinel,
		0,
	)
}
