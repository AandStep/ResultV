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

import (
	"os"
	"testing"
)

func TestApplyLinuxWebKitEnvDefaultsToDisabled(t *testing.T) {
	t.Setenv(webkitDisableDMABUFRendererEnv, "")
	if err := os.Unsetenv(webkitDisableDMABUFRendererEnv); err != nil {
		t.Fatalf("Unsetenv: %v", err)
	}

	applyLinuxWebKitEnv()

	if got, ok := os.LookupEnv(webkitDisableDMABUFRendererEnv); !ok || got != "1" {
		t.Fatalf("expected %s=1, got %q (present=%v)", webkitDisableDMABUFRendererEnv, got, ok)
	}
}

func TestApplyLinuxWebKitEnvRespectsOverride(t *testing.T) {
	t.Setenv(webkitDisableDMABUFRendererEnv, "0")

	applyLinuxWebKitEnv()

	if got := os.Getenv(webkitDisableDMABUFRendererEnv); got != "0" {
		t.Fatalf("expected explicit override 0 to be preserved, got %q", got)
	}
}
