//go:build tray && webview && windows

package main

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"
	"github.com/jchv/go-webview2/pkg/edge"
	"github.com/tinylab/tinylab/internal/app"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/pet"
	"github.com/tinylab/tinylab/internal/uibridge"
	"golang.org/x/sys/windows"
)

const (
	petWndClassName = "TinyLabPetWindow"

	wsExTopmost    = 0x00000008
	wsExToolWindow = 0x00000080
	wsExNoActivate = 0x08000000

	swHide           = 0
	swShowNoActivate = 4
	swRestore        = 9

	swpNoActivate = 0x0010

	hwndTopmost = ^uintptr(0) // (HWND)-1

	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmClose         = 0x0010
	wmQuit          = 0x0012
	wmEraseBkgnd    = 0x0014
	wmMouseActivate = 0x0021
	wmDisplayChange = 0x007E
	wmMoving        = 0x0216
	wmDpiChanged    = 0x02E0
	wmApp           = 0x8000
	wmNull          = 0x0000

	maNoActivate = 3

	mfString    = 0x00000000
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	monitorInfoPrimary = 0x00000001
	mdtEffectiveDPI    = 0

	petMenuOpenConsole = 1001
	petMenuMoveInside  = 1002
	petMenuHide        = 1003
	petMenuToggleChat  = 1004

	petMaxCrashes   = 3
	petCrashWindowS = 60
)

type petWinMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      tagPOINT
}

type petWndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

type dwmMargins struct {
	CxLeftWidth    int32
	CxRightWidth   int32
	CyTopHeight    int32
	CyBottomHeight int32
}

var (
	petUser32                  = windows.NewLazySystemDLL("user32.dll")
	petKernel32                = windows.NewLazySystemDLL("kernel32.dll")
	petDwmapi                  = windows.NewLazySystemDLL("dwmapi.dll")
	petShcore                  = windows.NewLazySystemDLL("shcore.dll")
	procPetRegisterClassExW    = petUser32.NewProc("RegisterClassExW")
	procPetCreateWindowExW     = petUser32.NewProc("CreateWindowExW")
	procPetDefWindowProcW      = petUser32.NewProc("DefWindowProcW")
	procPetDestroyWindow       = petUser32.NewProc("DestroyWindow")
	procPetPostQuitMessage     = petUser32.NewProc("PostQuitMessage")
	procPetPostMessageW        = petUser32.NewProc("PostMessageW")
	procPetPostThreadMessageW  = petUser32.NewProc("PostThreadMessageW")
	procPetGetMessageW         = petUser32.NewProc("GetMessageW")
	procPetTranslateMessage    = petUser32.NewProc("TranslateMessage")
	procPetDispatchMessageW    = petUser32.NewProc("DispatchMessageW")
	procPetShowWindow          = petUser32.NewProc("ShowWindow")
	procPetIsWindowVisible     = petUser32.NewProc("IsWindowVisible")
	procPetIsIconic            = petUser32.NewProc("IsIconic")
	procPetGetWindowRect       = petUser32.NewProc("GetWindowRect")
	procPetClientToScreen      = petUser32.NewProc("ClientToScreen")
	procPetGetCursorPos        = petUser32.NewProc("GetCursorPos")
	procPetSetForegroundWindow = petUser32.NewProc("SetForegroundWindow")
	procPetEnumDisplayMonitors = petUser32.NewProc("EnumDisplayMonitors")
	procPetMonitorFromPoint    = petUser32.NewProc("MonitorFromPoint")
	procPetGetDpiForWindow     = petUser32.NewProc("GetDpiForWindow")
	procPetCreatePopupMenu     = petUser32.NewProc("CreatePopupMenu")
	procPetAppendMenuW         = petUser32.NewProc("AppendMenuW")
	procPetTrackPopupMenuEx    = petUser32.NewProc("TrackPopupMenuEx")
	procPetDestroyMenu         = petUser32.NewProc("DestroyMenu")
	procPetGetCurrentThreadID  = petKernel32.NewProc("GetCurrentThreadId")
	procPetDwmExtendFrame      = petDwmapi.NewProc("DwmExtendFrameIntoClientArea")
	procPetGetDpiForMonitor    = petShcore.NewProc("GetDpiForMonitor")

	petClassOnce sync.Once
	petWndMapMu  sync.RWMutex
	petWndMap    = map[uintptr]*standalonePetWindow{}

	petHostMu   sync.Mutex
	petHostMgr  *petWindowManager
	trayPetItem *systray.MenuItem
)

// addPetMenuItem adds the Desktop Pet toggle item to the tray menu, wires the
// standalone WebView2 pet window controller to hctx.Pet, and hooks app quit so
// the pet window always exits cleanly with TinyLab (while staying completely
// decoupled from the console `webviews` registry).
func addPetMenuItem(hctx *app.HostContext) interface{} {
	if hctx == nil || hctx.Pet == nil {
		return nil
	}
	mPet := systray.AddMenuItem("桌面宠物", "显示或隐藏桌面宠物")
	trayPetItem = mPet

	mgr := &petWindowManager{
		hctx: hctx,
		svc:  hctx.Pet,
	}
	petHostMu.Lock()
	petHostMgr = mgr
	petHostMu.Unlock()

	hctx.Pet.SetTraySyncCallback(func() {
		applyTrayPetLang(currentTrayLang())
	})
	hctx.Pet.SetWindowController(mgr)
	applyTrayPetLang(currentTrayLang())

	go func() {
		for range mPet.ClickedCh {
			if err := hctx.Pet.ToggleFromTray(); err != nil {
				hctx.Logger.Warn("[pet] tray toggle failed: %v", err)
			}
		}
	}()

	go func() {
		<-hctx.Quit()
		closePetWindow()
	}()

	return mPet
}

func closePetWindow() {
	petHostMu.Lock()
	mgr := petHostMgr
	petHostMu.Unlock()
	if mgr != nil {
		mgr.Close()
	}
}

func applyTrayPetLang(lang string) {
	if trayPetItem == nil {
		return
	}
	cn := lang == "cn"
	petHostMu.Lock()
	mgr := petHostMgr
	petHostMu.Unlock()

	active := false
	if mgr != nil && mgr.svc != nil {
		cfg := mgr.svc.Config()
		active = cfg.Enabled && cfg.IsVisible()
	}
	if active {
		if cn {
			trayPetItem.SetTitle("隐藏桌面宠物")
			trayPetItem.SetTooltip("暂时隐藏桌面宠物")
		} else {
			trayPetItem.SetTitle("Hide Desktop Pet")
			trayPetItem.SetTooltip("Temporarily hide the desktop pet")
		}
	} else {
		if cn {
			trayPetItem.SetTitle("显示桌面宠物")
			trayPetItem.SetTooltip("启用并显示桌面宠物")
		} else {
			trayPetItem.SetTitle("Show Desktop Pet")
			trayPetItem.SetTooltip("Enable and show the desktop pet")
		}
	}
}

// petWindowManager implements pet.WindowController for Windows WebView2.
// Completely independent of `webviews` in host_webview_window.go so console
// open/close counts and lifecycle never interfere with the pet window.
type petWindowManager struct {
	hctx *app.HostContext
	svc  *pet.Service

	mu        sync.Mutex
	active    *standalonePetWindow
	starting  bool
	wantOpen  bool
	crashedAt []time.Time
	chatBusy  atomic.Bool
}

func (m *petWindowManager) Supported() bool { return true }

func (m *petWindowManager) IsOpen() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active != nil
}

func (m *petWindowManager) Sync(snap pet.Snapshot) {
	want := snap.Config.Enabled && snap.Config.IsVisible() && snap.Config.OutsideWindow

	m.mu.Lock()
	m.wantOpen = want
	cur := m.active
	starting := m.starting
	if want && cur == nil && !starting {
		m.starting = true
		m.mu.Unlock()
		go m.runWindow()
		return
	}
	m.mu.Unlock()

	if !want && cur != nil {
		cur.requestClose()
	}
}

func (m *petWindowManager) Close() {
	m.mu.Lock()
	m.wantOpen = false
	cur := m.active
	m.mu.Unlock()
	if cur != nil {
		cur.requestClose()
	}
}

func (m *petWindowManager) recordFailure() {
	now := time.Now()
	m.mu.Lock()
	kept := make([]time.Time, 0, len(m.crashedAt)+1)
	for _, ts := range m.crashedAt {
		if now.Sub(ts) < petCrashWindowS*time.Second {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	m.crashedAt = kept
	tooMany := len(kept) >= petMaxCrashes
	m.mu.Unlock()

	if tooMany {
		m.hctx.Logger.Warn("[pet-window] failed repeatedly; falling back to in-window mode")
		go func() { _ = m.svc.RequestMoveInside() }()
	}
}

func (m *petWindowManager) runWindow() {
	defer func() {
		if r := recover(); r != nil {
			m.hctx.Logger.Error("[pet-window] panic: %v", r)
			m.recordFailure()
		}
		m.mu.Lock()
		m.starting = false
		m.mu.Unlock()
	}()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := windows.CoInitializeEx(0, 2); err != nil {
		if err != windows.Errno(0x80010106) {
			m.hctx.Logger.Error("[pet-window] CoInitializeEx failed: %v", err)
			m.recordFailure()
			return
		}
	}
	defer windows.CoUninitialize()

	if err := ensurePetWindowClass(); err != nil {
		m.hctx.Logger.Error("[pet-window] RegisterClassExW failed: %v", err)
		m.recordFailure()
		return
	}

	var hinst windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &hinst)
	clsName, _ := windows.UTF16PtrFromString(petWndClassName)
	title, _ := windows.UTF16PtrFromString("TinyLab Pet")

	// WS_POPUP + WS_EX_TOPMOST | WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE.
	// Created hidden (no WS_VISIBLE) until the page reports its real sprite
	// size via petFit(w, h).
	hwnd, _, createErr := procPetCreateWindowExW.Call(
		uintptr(wsExTopmost|wsExToolWindow|wsExNoActivate),
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(title)),
		uintptr(wsPopup),
		0, 0, 1, 1,
		0, 0,
		uintptr(hinst),
		0,
	)
	if hwnd == 0 {
		m.hctx.Logger.Error("[pet-window] CreateWindowExW failed: %v", createErr)
		m.recordFailure()
		return
	}

	// Extend DWM glass frame into full client area so DirectComposition /
	// WebView2 renders true per-pixel alpha transparency over the desktop.
	margins := dwmMargins{CxLeftWidth: -1, CxRightWidth: -1, CyTopHeight: -1, CyBottomHeight: -1}
	_, _, _ = procPetDwmExtendFrame.Call(hwnd, uintptr(unsafe.Pointer(&margins)))

	tid, _, _ := procPetGetCurrentThreadID.Call()
	chromium := edge.NewChromium()
	chromium.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)

	win := &standalonePetWindow{
		mgr:      m,
		hwnd:     hwnd,
		threadID: tid,
		chromium: chromium,
	}
	chromium.MessageCallback = win.onWebMessage

	petWndMapMu.Lock()
	petWndMap[hwnd] = win
	petWndMapMu.Unlock()
	defer func() {
		petWndMapMu.Lock()
		delete(petWndMap, hwnd)
		petWndMapMu.Unlock()
	}()

	if !chromium.Embed(hwnd) {
		m.hctx.Logger.Error("[pet-window] WebView2 Embed failed")
		_, _, _ = procPetDestroyWindow.Call(hwnd)
		m.recordFailure()
		return
	}

	// Apply transparent background via ICoreWebView2Controller2.
	if ctrl := chromium.GetController(); ctrl != nil {
		if err := setTransparentBackground(ctrl); err != nil {
			m.hctx.Logger.Warn("[pet-window] PutDefaultBackgroundColor failed: %v", err)
		}
	}
	if settings, err := chromium.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(false)
		_ = settings.PutAreDevToolsEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
		_ = settings.PutIsPinchZoomEnabled(false)
	}

	// Inject process-local read-only token + host bridge before Navigate.
	tokenJSON, _ := json.Marshal(m.svc.WindowToken())
	chromium.Init(`(function(){
		window.__petToken = ` + string(tokenJSON) + `;
		window.__petHost = {
			fit: function(w, h) { window.external.invoke(JSON.stringify({ cmd: 'fit', w: Math.round(w), h: Math.round(h) })); },
			drag: function(x, y) { window.external.invoke(JSON.stringify({ cmd: 'drag', x: Math.round(x), y: Math.round(y) })); },
			endDrag: function() { window.external.invoke(JSON.stringify({ cmd: 'endDrag' })); },
			openMenu: function() { window.external.invoke(JSON.stringify({ cmd: 'openMenu' })); },
			wake: function() { window.external.invoke(JSON.stringify({ cmd: 'wake' })); },
			ack: function() { window.external.invoke(JSON.stringify({ cmd: 'ack' })); },
			toggleChat: function() { window.external.invoke(JSON.stringify({ cmd: 'toggleChat' })); }
		};
	})();`)

	// Check if close was requested while WebView2 was initializing.
	m.mu.Lock()
	if !m.wantOpen {
		m.starting = false
		m.mu.Unlock()
		_, _, _ = procPetDestroyWindow.Call(hwnd)
		return
	}
	m.active = win
	m.starting = false
	m.mu.Unlock()
	m.svc.NotifyWindowStateChanged()

	defer func() {
		m.mu.Lock()
		if m.active == win {
			m.active = nil
		}
		m.mu.Unlock()
		m.svc.NotifyWindowStateChanged()
	}()

	pageURL := strings.TrimRight(m.hctx.ConsoleURL, "/") + "/pet-window.html"
	chromium.Navigate(pageURL)
	chromium.Resize()

	// Pump Win32 messages on this dedicated STA thread until WM_QUIT.
	var msg petWinMsg
	for {
		ret, _, _ := procPetGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		if msg.Message == wmApp {
			win.drainDispatch()
			continue
		}
		_, _, _ = procPetTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procPetDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func ensurePetWindowClass() error {
	var regErr error
	petClassOnce.Do(func() {
		var hinst windows.Handle
		_ = windows.GetModuleHandleEx(0, nil, &hinst)
		clsName, err := windows.UTF16PtrFromString(petWndClassName)
		if err != nil {
			regErr = err
			return
		}
		wc := petWndClassExW{
			CbSize:        uint32(unsafe.Sizeof(petWndClassExW{})),
			HInstance:     hinst,
			LpszClassName: clsName,
			LpfnWndProc:   syscall.NewCallback(petWndProc),
		}
		atom, _, err := procPetRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			regErr = err
		}
	})
	return regErr
}

func petWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	petWndMapMu.RLock()
	win := petWndMap[hwnd]
	petWndMapMu.RUnlock()

	switch msg {
	case wmMouseActivate:
		// Never steal focus from the user's active window when petting/dragging.
		return maNoActivate
	case wmEraseBkgnd:
		return 1
	case wmMove, wmMoving:
		if win != nil && win.chromium != nil {
			_ = win.chromium.NotifyParentWindowPositionChanged()
		}
		return 0
	case wmSize:
		if win != nil && win.chromium != nil {
			win.chromium.Resize()
		}
		return 0
	case wmDisplayChange, wmDpiChanged:
		if win != nil {
			win.place()
		}
		return 0
	case wmClose:
		_, _, _ = procPetDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		_, _, _ = procPetPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procPetDefWindowProcW.Call(hwnd, msg, wp, lp)
	return ret
}

type standalonePetWindow struct {
	mgr      *petWindowManager
	hwnd     uintptr
	threadID uintptr
	chromium *edge.Chromium

	// STA-thread-owned geometry state (mutated only inside STA message loop).
	spriteCSS *pet.Size
	anchor    *pet.Point
	lastRect  pet.Rect
	shown     bool

	dispMu sync.Mutex
	dispQ  []func()
}

func (w *standalonePetWindow) dispatch(fn func()) {
	w.dispMu.Lock()
	w.dispQ = append(w.dispQ, fn)
	w.dispMu.Unlock()
	_, _, _ = procPetPostThreadMessageW.Call(w.threadID, wmApp, 0, 0)
}

func (w *standalonePetWindow) drainDispatch() {
	w.dispMu.Lock()
	q := append([]func(){}, w.dispQ...)
	w.dispQ = nil
	w.dispMu.Unlock()
	for _, fn := range q {
		fn()
	}
}

func (w *standalonePetWindow) requestClose() {
	if w.hwnd != 0 {
		_, _, _ = procPetPostMessageW.Call(w.hwnd, wmClose, 0, 0)
	}
}

type petBridgeCmd struct {
	Cmd string `json:"cmd"`
	W   int    `json:"w"`
	H   int    `json:"h"`
	X   int    `json:"x"`
	Y   int    `json:"y"`
}

func (w *standalonePetWindow) onWebMessage(raw string) {
	var msg petBridgeCmd
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return
	}
	switch msg.Cmd {
	case "fit":
		w.fitToSprite(msg.W, msg.H)
	case "drag":
		w.drag(msg.X, msg.Y)
	case "endDrag":
		w.endDrag()
	case "openMenu":
		w.openContextMenu()
	case "wake":
		go w.mgr.svc.Wake(0)
	case "ack":
		go w.mgr.svc.Acknowledge()
	case "toggleChat":
		go w.mgr.toggleChatWithConsole()
	}
}

func (m *petWindowManager) toggleChatWithConsole() {
	if m == nil || m.hctx == nil || m.hctx.UIBridge == nil {
		return
	}
	if !m.chatBusy.CompareAndSwap(false, true) {
		return
	}
	defer m.chatBusy.Store(false)

	// 先探测现有活跃客户端：
	// - 若已有活跃 browser 客户端且无 WebView2 主控制台窗口，直接派发不拉起多余 WebView2 窗口；
	// - 若已有 WebView2 控制台窗口，置前并派发；
	// - 仅当无任何活跃客户端时才唤醒主窗。
	snap := m.hctx.UIBridge.Snapshot()
	hasWV := hasAnyWebview()
	wakeIfClosed := false
	targetIsWebView := false
	if hasWV {
		wakeConsoleWindow(m.hctx)
		targetIsWebView = true
	} else if snap.ActiveClients > 0 && snap.Primary != nil && snap.Primary.Kind == uibridge.ClientKindBrowser {
		// 直接向现有浏览器客户端派发
		targetIsWebView = false
	} else {
		wakeConsoleWindow(m.hctx)
		wakeIfClosed = true
		targetIsWebView = true
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ack, err := m.hctx.UIBridge.Dispatch(ctx, uibridge.Command{
		Type:         "internal.pet_chat.toggle",
		WakeIfClosed: wakeIfClosed,
	})
	if err != nil {
		if m.hctx.Logger != nil {
			m.hctx.Logger.Warn("[pet-window] toggleChat dispatch failed: %v", err)
		}
		return
	}
	if !ack.OK || ack.Data == nil {
		return
	}
	chatOpen, _ := ack.Data["chatOpen"].(bool)
	if !chatOpen || !targetIsWebView {
		return
	}
	// 确认回执来源确为主控制台 WebView2 客户端
	if cur := m.hctx.UIBridge.Snapshot(); cur.Primary == nil || cur.Primary.Kind != uibridge.ClientKindWebView {
		return
	}
	rawRect, ok := ack.Data["dialogRect"].(map[string]any)
	if !ok || rawRect == nil {
		return
	}
	rect := pet.Rect{
		X:      jsonInt(rawRect["left"]),
		Y:      jsonInt(rawRect["top"]),
		Width:  jsonInt(rawRect["width"]),
		Height: jsonInt(rawRect["height"]),
	}
	dpr := 1.0
	if v, ok := ack.Data["dpr"].(float64); ok && v > 0 {
		dpr = v
	}

	m.mu.Lock()
	win := m.active
	m.mu.Unlock()
	if win != nil {
		win.dispatch(func() {
			win.movePetToConsoleDialogCorner(rect, dpr)
		})
	}
}

func jsonInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(math.Round(n))
	case int:
		return n
	default:
		return 0
	}
}

// movePetToConsoleDialogCorner 把前端回传的 .pet-chat-dialog 视口坐标经主窗
// ClientToScreen + DPI 换算为物理屏幕坐标，再随机停靠到弹窗四角之一并防出屏 clamp。
func (w *standalonePetWindow) movePetToConsoleDialogCorner(rectFromJS pet.Rect, dpr float64) {
	if w.spriteCSS == nil || w.hwnd == 0 {
		return
	}
	webviewMu.Lock()
	var consoleHWND uintptr
	for hwnd := range webviews {
		consoleHWND = hwnd
		break
	}
	webviewMu.Unlock()
	if consoleHWND == 0 {
		return
	}
	// 主控制台最小化时不移动独立宠物小窗，避免跳到无效离屏坐标 (-32000, -32000)。
	if iconic, _, _ := procPetIsIconic.Call(consoleHWND); iconic != 0 {
		return
	}

	var origin tagPOINT
	if ret, _, _ := procPetClientToScreen.Call(consoleHWND, uintptr(unsafe.Pointer(&origin))); ret == 0 {
		return
	}
	scale := dpiScaleForWindow(consoleHWND)
	if scale <= 0 {
		if dpr > 0 {
			scale = dpr
		} else {
			scale = 1.0
		}
	}

	screenDlg := pet.Rect{
		X:      int(origin.X) + int(math.Round(float64(rectFromJS.X)*scale)),
		Y:      int(origin.Y) + int(math.Round(float64(rectFromJS.Y)*scale)),
		Width:  int(math.Round(float64(rectFromJS.Width) * scale)),
		Height: int(math.Round(float64(rectFromJS.Height) * scale)),
	}
	workAreas, _ := enumerateMonitorWorkAreas()
	physSize := physicalWindowSize(*w.spriteCSS, scale)
	target, corner := pet.PickChatCornerBounds(screenDlg, physSize, workAreas, rand.Float64)

	// 跨屏 DPI 复核：若目标停靠点落在不同 DPI 显示器上，按目标中心点 DPI 重算物理尺寸与同角停靠矩形。
	targetScale := dpiScaleForPoint(tagPOINT{
		X: int32(target.X + target.Width/2),
		Y: int32(target.Y + target.Height/2),
	})
	if targetScale > 0 && math.Abs(targetScale-scale) > 0.01 {
		physSize = physicalWindowSize(*w.spriteCSS, targetScale)
		cornerRng := func() float64 {
			for i, name := range pet.ChatCornerNames {
				if name == corner {
					return (float64(i) + 0.5) / float64(len(pet.ChatCornerNames))
				}
			}
			return 0
		}
		target, _ = pet.PickChatCornerBounds(screenDlg, physSize, workAreas, cornerRng)
	}

	a := pet.WindowAnchorOf(target)
	w.anchor = &a
	w.lastRect = target
	_, _, _ = procSetWindowPos.Call(
		w.hwnd,
		hwndTopmost,
		uintptr(target.X),
		uintptr(target.Y),
		uintptr(target.Width),
		uintptr(target.Height),
		swpNoActivate,
	)
	if w.chromium != nil {
		w.chromium.Resize()
	}
	saved := config.PetAnchor{X: a.X, Y: a.Y}
	go func() {
		if err := w.mgr.svc.SaveAnchor(saved); err != nil && w.mgr.hctx.Logger != nil {
			w.mgr.hctx.Logger.Warn("[pet-window] failed to save chat-docked anchor: %v", err)
		}
	}()
}

func (w *standalonePetWindow) fitToSprite(cssW, cssH int) {
	if cssW < 1 {
		cssW = 1
	}
	if cssH < 1 {
		cssH = 1
	}
	if cssW > config.PetSizeMax {
		cssW = config.PetSizeMax
	}
	if cssH > config.PetSizeMax {
		cssH = config.PetSizeMax
	}
	w.spriteCSS = &pet.Size{Width: cssW, Height: cssH}
	w.place()
	if !w.shown {
		w.shown = true
		_, _, _ = procPetShowWindow.Call(w.hwnd, swShowNoActivate)
		if w.chromium != nil {
			_ = w.chromium.Show()
			w.chromium.Resize()
		}
	}
}

func (w *standalonePetWindow) drag(grabCSSX, grabCSSY int) {
	if w.spriteCSS == nil {
		return
	}
	var pt tagPOINT
	ret, _, _ := procPetGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	if ret == 0 {
		return
	}
	curScale := dpiScaleForWindow(w.hwnd)
	grabPhysX := int(math.Round(float64(grabCSSX) * curScale))
	grabPhysY := int(math.Round(float64(grabCSSY) * curScale))

	targetScale := dpiScaleForPoint(pt)
	physSize := physicalWindowSize(*w.spriteCSS, targetScale)
	a := pet.WindowAnchorOf(pet.Rect{
		X:      int(pt.X) - grabPhysX,
		Y:      int(pt.Y) - grabPhysY,
		Width:  physSize.Width,
		Height: physSize.Height,
	})
	w.anchor = &a
	w.place()
}

func (w *standalonePetWindow) endDrag() {
	if w.spriteCSS == nil || w.anchor == nil {
		return
	}
	var rc windows.Rect
	if ret, _, _ := procPetGetWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rc))); ret != 0 {
		bounds := pet.Rect{
			X:      int(rc.Left),
			Y:      int(rc.Top),
			Width:  int(rc.Right - rc.Left),
			Height: int(rc.Bottom - rc.Top),
		}
		a := pet.WindowAnchorOf(bounds)
		w.anchor = &a
	}
	saved := config.PetAnchor{X: w.anchor.X, Y: w.anchor.Y}
	go func() {
		if err := w.mgr.svc.SaveAnchor(saved); err != nil {
			w.mgr.hctx.Logger.Warn("[pet-window] failed to save anchor: %v", err)
		}
	}()
}

func (w *standalonePetWindow) place() {
	if w.spriteCSS == nil || w.hwnd == 0 {
		return
	}
	workAreas, primary := enumerateMonitorWorkAreas()
	scale := dpiScaleForWindow(w.hwnd)
	if w.anchor != nil {
		scale = dpiScaleForPoint(tagPOINT{X: int32(w.anchor.X), Y: int32(w.anchor.Y - 1)})
	}
	physSize := physicalWindowSize(*w.spriteCSS, scale)

	if w.anchor == nil {
		if saved := w.mgr.svc.Config().Anchor; saved != nil {
			a := pet.Point{X: saved.X, Y: saved.Y}
			w.anchor = &a
		} else {
			a := pet.DefaultWindowAnchor(primary, physSize)
			w.anchor = &a
		}
	}

	next := pet.WindowBounds(*w.anchor, physSize, workAreas)
	// Re-check DPI at the clamped position in case clamping hopped monitors.
	clampedScale := dpiScaleForPoint(tagPOINT{
		X: int32(next.X + next.Width/2),
		Y: int32(next.Y + next.Height/2),
	})
	if math.Abs(clampedScale-scale) > 0.01 {
		physSize = physicalWindowSize(*w.spriteCSS, clampedScale)
		next = pet.WindowBounds(*w.anchor, physSize, workAreas)
	}

	if next != w.lastRect {
		w.lastRect = next
		// Always pass the full rectangle (x, y, cx, cy) without SWP_NOSIZE so
		// Windows never stretches the pet across monitors with different scales.
		_, _, _ = procSetWindowPos.Call(
			w.hwnd,
			hwndTopmost,
			uintptr(next.X),
			uintptr(next.Y),
			uintptr(next.Width),
			uintptr(next.Height),
			swpNoActivate,
		)
		if w.chromium != nil {
			w.chromium.Resize()
		}
	}
}

func (w *standalonePetWindow) openContextMenu() {
	hMenu, _, _ := procPetCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procPetDestroyMenu.Call(hMenu)

	cn := currentTrayLang() == "cn"
	lblToggleChat := "Open/Close Assistant Chat"
	lblConsole := "Open Console"
	lblMoveIn := "Move back into window"
	lblHide := "Hide pet"
	if cn {
		lblToggleChat = "打开/关闭助手对话"
		lblConsole = "开启控制台"
		lblMoveIn = "移回窗口内"
		lblHide = "隐藏宠物"
	}
	appendPopupItem(hMenu, mfString, petMenuToggleChat, lblToggleChat)
	appendPopupItem(hMenu, mfString, petMenuOpenConsole, lblConsole)
	appendPopupItem(hMenu, mfSeparator, 0, "")
	appendPopupItem(hMenu, mfString, petMenuMoveInside, lblMoveIn)
	appendPopupItem(hMenu, mfString, petMenuHide, lblHide)

	var pt tagPOINT
	_, _, _ = procPetGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	// Standard Win32 popup menu pattern: bring owner to foreground temporarily
	// so clicking outside dismisses the menu cleanly, then send WM_NULL.
	_, _, _ = procPetSetForegroundWindow.Call(w.hwnd)
	cmd, _, _ := procPetTrackPopupMenuEx.Call(
		hMenu,
		tpmRightButton|tpmNoNotify|tpmReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		w.hwnd,
		0,
	)
	_, _, _ = procPetPostMessageW.Call(w.hwnd, wmNull, 0, 0)

	switch cmd {
	case petMenuToggleChat:
		go w.mgr.toggleChatWithConsole()
	case petMenuOpenConsole:
		go openOrFocusConsoleWindow(w.mgr.hctx)
	case petMenuMoveInside:
		go func() { _ = w.mgr.svc.RequestMoveInside() }()
	case petMenuHide:
		go func() { _ = w.mgr.svc.RequestHide() }()
	}
}

func appendPopupItem(hMenu uintptr, flags uint32, id uintptr, label string) {
	if flags == mfSeparator {
		_, _, _ = procPetAppendMenuW.Call(hMenu, uintptr(flags), 0, 0)
		return
	}
	ptr, _ := windows.UTF16PtrFromString(label)
	_, _, _ = procPetAppendMenuW.Call(hMenu, uintptr(flags), id, uintptr(unsafe.Pointer(ptr)))
}

// openOrFocusConsoleWindow brings an existing WebView2 console window to the
// foreground or opens a new one without touching the pet window.
func openOrFocusConsoleWindow(hctx *app.HostContext) {
	webviewMu.Lock()
	var existingHWND uintptr
	for hwnd := range webviews {
		existingHWND = hwnd
		break
	}
	webviewMu.Unlock()
	if existingHWND != 0 {
		_, _, _ = procPetShowWindow.Call(existingHWND, swRestore)
		_, _, _ = procPetSetForegroundWindow.Call(existingHWND)
		return
	}
	openWebviewWindow(hctx)
}

func physicalWindowSize(spriteCSS pet.Size, scale float64) pet.Size {
	if scale <= 0 {
		scale = 1.0
	}
	return pet.Size{
		Width:  maxInt(1, int(math.Round(float64(spriteCSS.Width)*scale))),
		Height: maxInt(1, int(math.Round(float64(spriteCSS.Height+pet.WindowBobPx)*scale))),
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func dpiScaleForWindow(hwnd uintptr) float64 {
	if hwnd != 0 && procPetGetDpiForWindow.Find() == nil {
		dpi, _, _ := procPetGetDpiForWindow.Call(hwnd)
		if dpi >= 48 && dpi <= 960 {
			return float64(dpi) / 96.0
		}
	}
	return 1.0
}

func dpiScaleForPoint(pt tagPOINT) float64 {
	// MonitorFromPoint takes POINT passed by value as packed uint64 on amd64/arm64.
	packed := uintptr(uint32(pt.X)) | (uintptr(uint32(pt.Y)) << 32)
	hMon, _, _ := procPetMonitorFromPoint.Call(packed, monitorDefaultToNearest)
	if hMon != 0 && procPetGetDpiForMonitor.Find() == nil {
		var dpiX, dpiY uint32
		hr, _, _ := procPetGetDpiForMonitor.Call(
			hMon,
			mdtEffectiveDPI,
			uintptr(unsafe.Pointer(&dpiX)),
			uintptr(unsafe.Pointer(&dpiY)),
		)
		if hr == 0 && dpiX >= 48 && dpiX <= 960 {
			return float64(dpiX) / 96.0
		}
	}
	return 1.0
}

type monitorCollectState struct {
	areas   []pet.Rect
	primary pet.Rect
	hasPrim bool
}

var (
	monitorEnumMu    sync.Mutex
	monitorEnumState *monitorCollectState
	monitorEnumCB    = syscall.NewCallback(func(hMon, hdc, lprc, dwData uintptr) uintptr {
		var mi tagMONITORINFO
		mi.cbSize = uint32(unsafe.Sizeof(mi))
		ret, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
		if ret != 0 && monitorEnumState != nil {
			r := pet.Rect{
				X:      int(mi.rcWork.Left),
				Y:      int(mi.rcWork.Top),
				Width:  int(mi.rcWork.Right - mi.rcWork.Left),
				Height: int(mi.rcWork.Bottom - mi.rcWork.Top),
			}
			monitorEnumState.areas = append(monitorEnumState.areas, r)
			if mi.dwFlags&monitorInfoPrimary != 0 {
				monitorEnumState.primary = r
				monitorEnumState.hasPrim = true
			}
		}
		return 1
	})
)

func enumerateMonitorWorkAreas() ([]pet.Rect, pet.Rect) {
	monitorEnumMu.Lock()
	defer monitorEnumMu.Unlock()
	st := &monitorCollectState{}
	monitorEnumState = st
	_, _, _ = procPetEnumDisplayMonitors.Call(0, 0, monitorEnumCB, 0)
	monitorEnumState = nil

	if len(st.areas) == 0 {
		fallback := pet.Rect{X: 0, Y: 0, Width: 1920, Height: 1080}
		return []pet.Rect{fallback}, fallback
	}
	if !st.hasPrim {
		st.primary = st.areas[0]
	}
	return st.areas, st.primary
}
