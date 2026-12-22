// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"resultproxy-wails/internal/system"
)

// startCrashLog routes the runtime's fatal output to diag/crash.log. A GUI
// build has no stderr, so without it an unrecovered panic leaves no trace.
func startCrashLog() {
	dir := filepath.Join(system.UserDataDir(), "diag")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, "crash.log")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(path); err == nil && info.Size() > 1<<20 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "=== start %s pid %d ===\n", time.Now().Format("2006-01-02 15:04:05"), os.Getpid())
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	f.Close()
}

// recordExit writes lifecycle events to the same file as fatal runtime output.
// The in-app log is lost when the process exits.
func recordExit(reason string) {
	dir := filepath.Join(system.UserDataDir(), "diag")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, "crash.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "=== exit %s pid %d %s ===\n", time.Now().Format("2006-01-02 15:04:05"), os.Getpid(), reason)
}

// dumpAllGoroutines saves a full goroutine stack trace to diag/<tag>-<ts>.txt
// so hangs (shutdown timeout, stuck WebView2 restore) leave actionable evidence
// even when no Go panic occurred.
func dumpAllGoroutines(tag string) {
	dir := filepath.Join(system.UserDataDir(), "diag")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	name := fmt.Sprintf("%s-%s.txt", tag, time.Now().Format("20060102-150405"))
	_ = os.WriteFile(filepath.Join(dir, name), buf, 0o600)
}
