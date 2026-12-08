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

//go:build darwin || linux

package system

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// IsAdmin reports whether the current process has root privileges.
//
// macOS/Linux use POSIX euid; the Windows variant in system_windows.go uses
// `net session`. This split is the load-bearing one — the previous unified
// implementation called `net session` on every platform, so on macOS the check
// always returned false and Tunnel mode was unreachable even under sudo.
func IsAdmin() bool {
	return os.Geteuid() == 0
}

// RestartAsAdmin re-launches the application with root privileges and returns
// nil on success so the caller can quit the unprivileged instance.
//
//   - macOS: drives osascript "do shell script ... with administrator privileges",
//     which shows the standard system password dialog. A short-lived launcher
//     starts the GUI in a separate session before osascript returns.
//   - Linux: pkexec (PolicyKit GUI prompt), see elevate_linux.go. Returns only
//     after the password was accepted, or an error when it was not.
//
// GetNetworkTraffic exists for parity with Windows; the netstat/proc parsing on
// Unix is noisy and we don't surface those numbers in the UI today, so it
// returns zeros rather than guessing.
func RestartAsAdmin(exePath string, args ...string) error {
	if exePath == "" {
		return fmt.Errorf("RestartAsAdmin: empty exePath")
	}

	switch runtime.GOOS {
	case "darwin":
		return restartAsAdminDarwin(exePath, args)
	case "linux":
		return restartAsAdminLinux(exePath, args)
	default:
		return fmt.Errorf("RestartAsAdmin: unsupported platform %s", runtime.GOOS)
	}
}

func restartAsAdminDarwin(exePath string, args []string) error {
	// osascript grants root privileges in the system bootstrap. MenuBarAgent
	// lives in the invoking user's bootstrap, so enter it before launching the
	// GUI. The launcher still creates an independent POSIX session.
	parts := []string{
		"/bin/launchctl", "asuser", strconv.Itoa(os.Getuid()),
		"/usr/bin/env", "RESULTV_INVOKER_UID=" + strconv.Itoa(os.Getuid()),
		shellQuote(exePath), "--launch-elevated-session",
		ElevatedFromFlag + strconv.Itoa(os.Getpid()),
	}
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return runDarwinWithAdmin(parts)
}

func runDarwinWithAdmin(parts []string) error {
	shellCmd := strings.Join(parts, " ")

	appleEscaped := strings.ReplaceAll(shellCmd, `\`, `\\`)
	appleEscaped = strings.ReplaceAll(appleEscaped, `"`, `\"`)
	script := fmt.Sprintf(
		`do shell script "%s" with administrator privileges`,
		appleEscaped,
	)
	if out, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput(); err != nil {
		return fmt.Errorf("osascript elevation failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// GetNetworkTraffic returns zeros on Unix. The Windows implementation parses
// `netstat -e`; the macOS/Linux equivalents (`netstat -ib`, /proc/net/dev) are
// per-interface and require selecting the right one, which the UI doesn't
// currently consume.
func GetNetworkTraffic() TrafficStats {
	return TrafficStats{}
}
