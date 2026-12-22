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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const maxPickedTextFileBytes int64 = 8 * 1024 * 1024

// PickedFileDTO holds the filename and UTF-8 text contents chosen via the
// native OS file dialog. Reading through Go avoids relying on
// <input type="file"> inside WebView2, which can fail silently under elevation
// or crash older Windows WebView2 runtimes.
type PickedFileDTO struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

func openTextFileDialogOptions(kind, title string) wailsRuntime.OpenDialogOptions {
	title = strings.TrimSpace(title)
	switch strings.TrimSpace(strings.ToLower(kind)) {
	case "backup":
		if title == "" {
			title = "Import backup"
		}
		return wailsRuntime.OpenDialogOptions{
			Title: title,
			Filters: []wailsRuntime.FileFilter{
				{DisplayName: "JSON files (*.json)", Pattern: "*.json"},
				{DisplayName: "All files (*.*)", Pattern: "*.*"},
			},
		}
	default:
		if title == "" {
			title = "Select file"
		}
		return wailsRuntime.OpenDialogOptions{
			Title: title,
			Filters: []wailsRuntime.FileFilter{
				{
					DisplayName: "Config files (*.txt;*.json;*.conf;*.yaml;*.yml;*.b64;*.csv)",
					Pattern:     "*.txt;*.json;*.conf;*.yaml;*.yml;*.b64;*.csv",
				},
				{DisplayName: "All files (*.*)", Pattern: "*.*"},
			},
		}
	}
}

func readPickedTextFile(path string, maxBytes int64) (*PickedFileDTO, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open selected file: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat selected file: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("selected path is a directory")
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("selected file is too large (%d bytes, max %d)", info.Size(), maxBytes)
	}

	var reader io.Reader = f
	if maxBytes > 0 {
		reader = io.LimitReader(f, maxBytes+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read selected file: %w", err)
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("selected file is too large (max %d bytes)", maxBytes)
	}

	return &PickedFileDTO{
		Name:    filepath.Base(path),
		Content: string(data),
	}, nil
}

// PickTextFile opens a native OS file picker and returns the selected file's
// basename and text contents. Returns nil when the user cancels the dialog.
func (a *App) PickTextFile(kind, title string) (*PickedFileDTO, error) {
	if a.ctx == nil {
		return nil, fmt.Errorf("app not started")
	}
	opts := openTextFileDialogOptions(kind, title)
	path, err := wailsRuntime.OpenFileDialog(a.ctx, opts)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, nil
	}
	return readPickedTextFile(path, maxPickedTextFileBytes)
}
