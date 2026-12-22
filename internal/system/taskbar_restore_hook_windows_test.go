// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

//go:build windows

package system

import (
	"context"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestTaskbarRestoreHook_StartAndStopNoHang(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stop := StartTaskbarRestoreHook(ctx, TaskbarRestoreConfig{
		ClassName:      WailsWindowClassResultV,
		IsHiddenToTray: func() bool { return false },
		OnRestore:      func() {},
	})

	done := make(chan struct{})
	go func() {
		stop()
		// Calling stop a second time must be a safe no-op.
		stop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("StartTaskbarRestoreHook cleanup timed out")
	}
}

func TestTaskbarRestoreHook_MissingProcDegradesGracefully(t *testing.T) {
	orig := procSetWinEventHook
	procSetWinEventHook = dllUser32Hook.NewProc("ResultVNonExistentWinEventHookProc")
	t.Cleanup(func() {
		procSetWinEventHook = orig
	})

	stop := StartTaskbarRestoreHook(context.Background(), TaskbarRestoreConfig{
		ClassName:      WailsWindowClassResultV,
		IsHiddenToTray: func() bool { return true },
		OnRestore:      func() {},
	})
	stop()
}

func TestTaskbarRestoreHook_ContextCancelStopsHook(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	stop := StartTaskbarRestoreHook(ctx, TaskbarRestoreConfig{
		ClassName:      WailsWindowClassResultV,
		IsHiddenToTray: func() bool { return false },
		OnRestore:      func() {},
	})
	cancel()

	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("StartTaskbarRestoreHook did not stop after context cancel")
	}
}

var _ = windows.GetCurrentThreadId
