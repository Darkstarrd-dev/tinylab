//go:build !tray || !webview || !windows

package main

import "github.com/tinylab/tinylab/internal/app"

// Standalone transparent WebView2 pet window is only available on Windows
// tray+webview builds. All other builds degrade cleanly to in-window overlay.
func addPetMenuItem(_ *app.HostContext) interface{} { return nil }

func closePetWindow() {}

func applyTrayPetLang(_ string) {}
