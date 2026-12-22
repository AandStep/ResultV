// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

//go:build windows

package system

import (
	"context"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const WailsWindowClassResultV = "ResultVMainWClass"

const (
	eventSystemForeground  = 0x0003
	eventSystemMinimizeEnd = 0x0017
	winEventOutOfContext   = 0x0000
	objidWindow            = 0
	wmQuitMsg              = 0x0012
)

var (
	dllUser32Hook       = windows.NewLazyDLL("user32.dll")
	procEnumWindows     = dllUser32Hook.NewProc("EnumWindows")
	procGetClassNameW   = dllUser32Hook.NewProc("GetClassNameW")
	procGetParent       = dllUser32Hook.NewProc("GetParent")
	procSetWinEventHook = dllUser32Hook.NewProc("SetWinEventHook")
	procUnhookWinEvent  = dllUser32Hook.NewProc("UnhookWinEvent")
	procPeekMessageW    = dllUser32Hook.NewProc("PeekMessageW")

	enumSearchMu    sync.Mutex
	enumSearchClass string
	enumSearchPID   uint32
	enumSearchFound windows.HWND
	enumWindowsCB   = syscall.NewCallback(enumWindowsProc)

	winEventCB = syscall.NewCallback(winEventProc)
)

type TaskbarRestoreConfig struct {
	ClassName      string
	IsHiddenToTray func() bool
	OnRestore      func()
}

var taskbarHookCfg atomicTaskbarCfg

type atomicTaskbarCfg struct {
	mu sync.RWMutex
	p  *TaskbarRestoreConfig
}

func (a *atomicTaskbarCfg) store(c *TaskbarRestoreConfig) {
	a.mu.Lock()
	a.p = c
	a.mu.Unlock()
}

func (a *atomicTaskbarCfg) load() *TaskbarRestoreConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.p
}

// winEventProc handles out-of-context WinEvents for the current process on our
// dedicated hook thread. Using SetWinEventHook (available since Windows 2000,
// safe on Windows 10 1607+) avoids cross-thread SetWindowSubclass, which is
// unsupported by comctl32 and can corrupt Wails's WndProc chain or deadlock
// the UI thread.
func winEventProc(_, event, hwnd uintptr, idObject, idChild int32, _, _ uint32) uintptr {
	if hwnd == 0 || idObject != objidWindow || idChild != 0 {
		return 0
	}
	if event != eventSystemForeground && event != eventSystemMinimizeEnd {
		return 0
	}
	cfg := taskbarHookCfg.load()
	if cfg == nil || cfg.IsHiddenToTray == nil || cfg.OnRestore == nil || !cfg.IsHiddenToTray() {
		return 0
	}
	if isTopLevelWindowWithClass(hwnd, cfg.ClassName) {
		go cfg.OnRestore()
	}
	return 0
}

func isTopLevelWindowWithClass(hwnd uintptr, className string) bool {
	if className == "" {
		return false
	}
	par, _, _ := procGetParent.Call(hwnd)
	if par != 0 {
		return false
	}
	var buf [256]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return false
	}
	return windows.UTF16ToString(buf[:n]) == className
}

func findTopLevelMainHWND(className string) windows.HWND {
	if className == "" {
		return 0
	}
	enumSearchMu.Lock()
	enumSearchClass = className
	enumSearchPID = windows.GetCurrentProcessId()
	enumSearchFound = 0
	_, _, _ = procEnumWindows.Call(enumWindowsCB, 0)
	found := enumSearchFound
	enumSearchMu.Unlock()
	return found
}

func enumWindowsProc(hwnd, _ uintptr) uintptr {
	par, _, _ := procGetParent.Call(hwnd)
	if par != 0 {
		return 1
	}
	var pid uint32
	_, _ = windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	if pid != enumSearchPID {
		return 1
	}
	var buf [256]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return 1
	}
	cls := windows.UTF16ToString(buf[:n])
	if cls == enumSearchClass {
		enumSearchFound = windows.HWND(hwnd)
		return 0
	}
	return 1
}

type winEventMsg struct {
	HWND    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

func StartTaskbarRestoreHook(ctx context.Context, cfg TaskbarRestoreConfig) (cleanup func()) {
	if cfg.ClassName == "" || cfg.OnRestore == nil || cfg.IsHiddenToTray == nil {
		return func() {}
	}
	if err := procSetWinEventHook.Find(); err != nil {
		return func() {}
	}
	if err := procUnhookWinEvent.Find(); err != nil {
		return func() {}
	}

	cfgCopy := cfg
	taskbarHookCfg.store(&cfgCopy)

	done := make(chan struct{})
	tidReady := make(chan uint32, 1)
	var stopOnce sync.Once

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)

		tid := windows.GetCurrentThreadId()
		pid := windows.GetCurrentProcessId()
		// Force creation of the thread's Win32 message queue before publishing
		// tid so an immediate PostThreadMessageW(WM_QUIT) from stop() never
		// races with queue creation.
		var initMsg winEventMsg
		_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&initMsg)), 0, 0, 0, 0)
		tidReady <- tid
		hFg, _, _ := procSetWinEventHook.Call(
			uintptr(eventSystemForeground),
			uintptr(eventSystemForeground),
			0,
			winEventCB,
			uintptr(pid),
			0,
			uintptr(winEventOutOfContext),
		)
		hMin, _, _ := procSetWinEventHook.Call(
			uintptr(eventSystemMinimizeEnd),
			uintptr(eventSystemMinimizeEnd),
			0,
			winEventCB,
			uintptr(pid),
			0,
			uintptr(winEventOutOfContext),
		)
		defer func() {
			if hFg != 0 {
				_, _, _ = procUnhookWinEvent.Call(hFg)
			}
			if hMin != 0 {
				_, _, _ = procUnhookWinEvent.Call(hMin)
			}
		}()

		if hFg == 0 && hMin == 0 {
			return
		}

		var m winEventMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()

	tid := <-tidReady

	stop := func() {
		stopOnce.Do(func() {
			taskbarHookCfg.store(nil)
			if tid != 0 {
				_, _, _ = procPostThreadMessageW.Call(uintptr(tid), uintptr(wmQuitMsg), 0, 0)
			}
			<-done
		})
	}

	if ctx != nil {
		go func() {
			<-ctx.Done()
			stop()
		}()
	}

	return stop
}
