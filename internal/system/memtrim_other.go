// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

//go:build !windows

package system

import (
	"os"
	"runtime/debug"
	"sync/atomic"
	"time"
)

const (
	defaultGoGCPercent   = 50
	defaultGoMemoryLimit = 96 << 20 // 96 MiB soft cap
	memTrimCooldown      = 5 * time.Second
)

var lastMemTrimUnixNano atomic.Int64

func ConfigureGoRuntimeMemory() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(defaultGoGCPercent)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(defaultGoMemoryLimit)
	}
}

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
}
