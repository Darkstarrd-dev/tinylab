//go:build !tray && !webview

package main

import (
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/app"
)

// runHostLoop blocks the main goroutine until an OS signal (SIGINT/SIGTERM) is
// received or the UI requests shutdown via POST /api/shutdown (quit channel).
// This is the original console-host behavior.
func runHostLoop(hctx *app.HostContext) {
	if hctx.Approval != nil {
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
	runHostLoopConsole(hctx)
}
