package app

import (
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/pet"
	"github.com/tinylab/tinylab/internal/uibridge"
)

// HostContext carries everything the host loop needs to drive exit + UI without
// leaking platform specifics (tray/webview/console) back into the app package.
// It is built by App.Run and handed to the host loop (supplied by package main,
// which is build-tag-gated for systray/webview support).
type HostContext struct {
	Logger *console.Logger
	// ConsoleURL is the full URL to the admin UI (e.g. http://127.0.0.1:7700).
	ConsoleURL string
	SM         *ServerManager
	// Pet is the desktop pet visual companion service (state, config, standalone window sync).
	Pet *pet.Service
	// Approval is the shared high-risk approval broker (UI wake callback + WebView2 native window token).
	Approval *approval.Broker
	// UIBridge coordinates live Web UI navigation/modal commands and wake-on-closed.
	UIBridge *uibridge.Bridge
	// Quit returns a channel that closes when the UI requests shutdown
	// (POST /api/shutdown).
	Quit func() <-chan struct{}
}
