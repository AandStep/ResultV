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

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenTextFileDialogOptions(t *testing.T) {
	importOpts := openTextFileDialogOptions("import", "Из файла")
	if importOpts.Title != "Из файла" {
		t.Fatalf("unexpected title: %q", importOpts.Title)
	}
	if len(importOpts.Filters) != 2 {
		t.Fatalf("expected 2 filters, got %d", len(importOpts.Filters))
	}
	for _, ext := range []string{"*.txt", "*.json", "*.conf", "*.yaml", "*.yml", "*.b64", "*.csv"} {
		if !strings.Contains(importOpts.Filters[0].Pattern, ext) {
			t.Fatalf("import filter %q missing %s", importOpts.Filters[0].Pattern, ext)
		}
	}
	if importOpts.Filters[1].Pattern != "*.*" {
		t.Fatalf("expected fallback *.* filter, got %q", importOpts.Filters[1].Pattern)
	}

	backupOpts := openTextFileDialogOptions("BACKUP", "")
	if backupOpts.Title != "Import backup" {
		t.Fatalf("unexpected default backup title: %q", backupOpts.Title)
	}
	if backupOpts.Filters[0].Pattern != "*.json" {
		t.Fatalf("unexpected backup filter: %q", backupOpts.Filters[0].Pattern)
	}

	defaultOpts := openTextFileDialogOptions("", "   ")
	if defaultOpts.Title != "Select file" {
		t.Fatalf("unexpected default title: %q", defaultOpts.Title)
	}
	if defaultOpts.Filters[0].Pattern != importOpts.Filters[0].Pattern {
		t.Fatalf("expected default kind to use import filters")
	}
}

func TestReadPickedTextFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wg0.conf")
	want := "[Interface]\nPrivateKey = abc\n"
	if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	got, err := readPickedTextFile(path, 1024)
	if err != nil {
		t.Fatalf("readPickedTextFile returned error: %v", err)
	}
	if got.Name != "wg0.conf" {
		t.Fatalf("got name %q, want wg0.conf", got.Name)
	}
	if got.Content != want {
		t.Fatalf("got content %q, want %q", got.Content, want)
	}
}

func TestReadPickedTextFile_Errors(t *testing.T) {
	dir := t.TempDir()

	if _, err := readPickedTextFile(dir, 1024); err == nil {
		t.Fatal("expected error when picking a directory")
	}

	bigPath := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(bigPath, []byte("0123456789"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := readPickedTextFile(bigPath, 5); err == nil {
		t.Fatal("expected error when file exceeds limit")
	}

	if _, err := readPickedTextFile(filepath.Join(dir, "missing.txt"), 1024); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestPickTextFile_NotStarted(t *testing.T) {
	var app App
	if _, err := app.PickTextFile("import", ""); err == nil {
		t.Fatal("expected error when app context is nil")
	}
}
