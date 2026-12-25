//go:build tray && windows

package main

import (
	"embed"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
	"github.com/tinylab/tinylab/internal/app"
	"github.com/tinylab/tinylab/web"
)

//go:embed web/static/favicon.ico
var trayIconFS embed.FS

// runHostLoop drives the systray lifecycle. systray.Run blocks the calling
// goroutine and processes menu events until systray.Quit is called. We forward
// OS signals (SIGINT/SIGTERM) to systray.Quit so service stops and Ctrl+C still work.
func runHostLoop(hctx *app.HostContext) {
	// OS signal listener forwards SIGINT/SIGTERM to a graceful tray quit.
	// Buffered so the sender never blocks if the tray already exited.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		hctx.Logger.Info("shutting down (signal)...")
		systray.Quit()
	}()

	// UI shutdown (POST /api/shutdown) also triggers a graceful tray quit.
	go func() {
		<-hctx.Quit()
		hctx.Logger.Info("shutting down (UI)...")
		systray.Quit()
	}()

	systray.Run(func() {
		iconBytes, err := trayIconFS.ReadFile("web/static/favicon.ico")
		if err != nil {
			// Fallback to the embed.FS already bundled with web.Static (same file).
			if b, e := web.Static.ReadFile("static/favicon.ico"); e == nil {
				iconBytes = b
			}
		}
		if len(iconBytes) > 0 {
			systray.SetIcon(iconBytes)
		}
		systray.SetTitle("TinyLab")
		systray.SetTooltip("TinyLab — lightweight LLM API proxy")

		mOpen := systray.AddMenuItem("开启浏览器", "Open the admin UI in your browser")
		setTrayBrowserItem(mOpen)
		// "开启/关闭控制台" toggle entry is only present when the `webview` tag
		// is set; otherwise addWebviewMenuItem is nil-typed and the menu skips it.
		webviewItem := addWebviewMenuItem(hctx)
		if webviewItem == nil && hctx.Approval != nil {
			var wakeMu sync.Mutex
			var lastWake time.Time
			hctx.Approval.SetWakeUI(func() {
				wakeMu.Lock()
				if time.Since(lastWake) < 5*time.Second {
					wakeMu.Unlock()
					return
				}
				lastWake = time.Now()
				wakeMu.Unlock()
				if err := app.OpenBrowser(hctx.ConsoleURL); err != nil {
					hctx.Logger.Info("approval wake UI (browser) failed: %v", err)
				}
			})
		}
		_ = addPetMenuItem(hctx)
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("退出", "Quit TinyLab")
		setTrayQuitItem(mQuit)

		go handleTrayMenu(hctx, mOpen, mQuit)
	}, func() {
		// onExit: ensure the standalone pet window is cleaned up when quitting.
		closePetWindow()
	})
}

// handleTrayMenu dispatches menu item clicks. Runs in its own goroutine since
// systray.Run is already blocking the main goroutine.
func handleTrayMenu(hctx *app.HostContext, mOpen, mQuit *systray.MenuItem) {
	for {
		select {
		case <-mOpen.ClickedCh:
			if err := app.OpenBrowser(hctx.ConsoleURL); err != nil {
				hctx.Logger.Info("failed to open browser from tray: %v", err)
			}
		case <-mQuit.ClickedCh:
			systray.Quit()
			return
		}
	}
}
