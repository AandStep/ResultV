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

//go:build linux

package main

import "os"

const webkitDisableDMABUFRendererEnv = "WEBKIT_DISABLE_DMABUF_RENDERER"

func init() {
	applyLinuxWebKitEnv()
}

// applyLinuxWebKitEnv disables WebKitGTK's DMA-BUF renderer by default on Linux.
// On modern Wayland compositors (e.g. Cinnamon 6.8 on Linux Mint 27 / Ubuntu 26.04)
// and NVIDIA/Mesa setups, WebKitGTK 4.1's DMA-BUF path frequently aborts on startup
// with Wayland protocol errors or GBM buffer allocation failures. Respects an
// explicit user override when the variable is already set in the environment.
func applyLinuxWebKitEnv() {
	if _, set := os.LookupEnv(webkitDisableDMABUFRendererEnv); !set {
		_ = os.Setenv(webkitDisableDMABUFRendererEnv, "1")
	}
}
