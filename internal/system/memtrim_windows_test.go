// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

//go:build windows

package system

import "testing"

func TestTrimProcessMemory_SucceedsAndRateLimits(t *testing.T) {
	lastMemTrimUnixNano.Store(0)
	TrimProcessMemory()
	first := lastMemTrimUnixNano.Load()
	if first == 0 {
		t.Fatal("expected TrimProcessMemory to record trim timestamp")
	}
	// Immediate second call should be rate-limited.
	TrimProcessMemory()
	if got := lastMemTrimUnixNano.Load(); got != first {
		t.Fatalf("expected second TrimProcessMemory within cooldown to be skipped, got %d != %d", got, first)
	}
}

func TestTrimWorkingSetWindows_MissingProcNoPanic(t *testing.T) {
	orig := procSetProcessWorkingSet
	procSetProcessWorkingSet = dllKernel32MemTrim.NewProc("ResultVNonExistentWorkingSetProc")
	t.Cleanup(func() {
		procSetProcessWorkingSet = orig
	})

	trimWorkingSetWindows()
}
