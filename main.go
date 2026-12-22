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
	"embed"
	"log"
	"os"
	"runtime"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/system"
)

//go:embed all:frontend/dist
var assets embed.FS

const lightWindowChannel = 0xe6

func main() {
	if handled, err := launchElevatedSession(os.Args); handled {
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if started, err := startAsAdministrator(os.Args); err != nil {
		log.Printf("start as administrator: %v", err)
	} else if started {
		return
	}
	system.WaitForElevationParent(os.Args)
	releaseOwnership := system.KeepInvokerOwnership()
	defer releaseOwnership()
	startCrashLog()
	system.ConfigureGoRuntimeMemory()
	startPprofIfEnabled()
	if runtime.GOOS == "windows" {
		system.SetProcessAppUserModelID()
	}
	app := NewApp()
	if system.ArgsStartInTray(os.Args) {
		app.SetStartInTray(true)
	}
	app.SetTrayIcon(appIcon)
	app.SetResumeAfterElevation(system.ArgsResumeAfterElevation(os.Args))

	if link := system.ExtractDeepLinkArg(os.Args); link != "" {
		app.QueueDeepLink(link)
	}

	cleanupMessenger := system.InitSingletonMessenger(func(payload string) {
		app.restoreMainWindow()
		if payload != "" {
			app.HandleDeepLink(payload)
		}
	})
	defer cleanupMessenger()

	savedSettings := readStartupSettings()
	if runtime.GOOS == "windows" && !system.IsAdmin() && !system.ArgsElevatedFrom(os.Args) && savedSettings.AlwaysRunAsAdmin {
		if ok, err := system.RelaunchElevated(os.Args); ok {
			cleanupMessenger()
			system.ReleaseSingletonLock()
			os.Exit(0)
		} else if err != nil {
			log.Printf("relaunch elevated: %v", err)
		}
	}

	lightChrome := windows.RGB(lightWindowChannel, lightWindowChannel, lightWindowChannel)
	opts := &options.App{
		Title: "ResultV",
		// Размер из макета: страницы нарисованы под клиентскую область
		// 1000x740. Заголовок окна своей высоты не занимает — на главной он
		// лежит поверх страницы, поэтому дизайну достаются все 740.
		Width:     1000,
		Height:    740,
		MinWidth:  1000,
		MinHeight: 740,
		// Frameless on Windows only: enables our React-rendered title bar.
		// macOS keeps native chrome (traffic lights) — frontend hides custom bar.
		Frameless: runtime.GOOS == "windows",
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: windowBackground(savedSettings.Theme),
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Windows: &windows.Options{
			WebviewIsTransparent:              false,
			WindowIsTranslucent:               false,
			DisableFramelessWindowDecorations: false,
			WebviewGpuIsDisabled:              true,
			WebviewUserDataPath:               system.WebviewUserDataPath(),
			WindowClassName:                   system.WailsWindowClassResultV,
			Theme:                             windowsTheme(savedSettings.Theme),
			CustomTheme: &windows.ThemeSettings{
				DarkModeTitleBar:         windows.RGB(24, 24, 27),
				DarkModeTitleBarInactive: windows.RGB(24, 24, 27),
				DarkModeBorder:           windows.RGB(24, 24, 27),
				DarkModeBorderInactive:   windows.RGB(24, 24, 27),

				DarkModeTitleText:         windows.RGB(24, 24, 27),
				DarkModeTitleTextInactive: windows.RGB(24, 24, 27),

				LightModeTitleBar:         lightChrome,
				LightModeTitleBarInactive: lightChrome,
				LightModeBorder:           lightChrome,
				LightModeBorderInactive:   lightChrome,
			},
		},
		Bind: []interface{}{
			app,
		},
	}
	if runtime.GOOS == "darwin" {
		// Wails routes both the window close button and the native Quit
		// command through OnBeforeClose unless Cocoa handles window hiding.
		opts.HideWindowOnClose = true
	} else {
		opts.OnBeforeClose = app.BeforeClose
	}
	if runtime.GOOS != "windows" {
		opts.SingleInstanceLock = &options.SingleInstanceLock{
			UniqueId: "resultv-desktop",
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				app.restoreMainWindow()
				if link := system.ExtractDeepLinkArg(data.Args); link != "" {
					app.HandleDeepLink(link)
				}
			},
		}
	}

	err := wails.Run(opts)
	recordExit("Wails returned from its application loop")

	if err != nil {
		log.Fatalf("wails.Run: %v", err)
	}
}

func readStartupSettings() config.AppSettings {
	dir := system.UserDataDir()
	cs, err := config.NewCryptoService(dir)
	if err != nil {
		return config.AppSettings{}
	}
	// Read-only: repairing the config here would hide it from the instance
	// that shows the window.
	settings, _ := config.ReadStoredSettings(cs, dir)
	return settings
}

func windowBackground(theme string) *options.RGBA {
	if theme == "light" {
		return &options.RGBA{R: lightWindowChannel, G: lightWindowChannel, B: lightWindowChannel, A: 255}
	}
	return &options.RGBA{R: 24, G: 24, B: 27, A: 255}
}

func windowsTheme(theme string) windows.Theme {
	switch theme {
	case "light":
		return windows.Light
	case "system":
		return windows.SystemDefault
	default:
		return windows.Dark
	}
}
