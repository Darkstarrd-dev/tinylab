package jethub

// Free Hub 轻量 CDP 浏览器登录捕获器（供 monkeycode* / magicrew* / baizhi 等
// 依赖 HttpOnly Cookie 或 localStorage 的渠道复用）。
//
// 设计原则：
//   - 复用 go.mod 既有的 chromedp，不跨包 import internal/webhub；
//   - 使用独立临时 user-data-dir（不触碰用户日常浏览器目录、不干扰 webhub 9333 端口）；
//   - 非 headless 启动可见窗口让用户自行登录，每 1.5s 轮询目标 Cookie 或 localStorage，
//     捕获成功或 context 取消后自动关闭浏览器并清理临时目录。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

// ErrNoChromiumFound 在本机找不到任何 Chromium 内核浏览器时返回。
var ErrNoChromiumFound = errors.New("jethub: 未检测到 Chrome/Edge/Chromium 浏览器，无法启动自动捕获登录（可改用手动粘贴凭据）")

// findChromiumBinary 探测本机可用的 Chromium 内核浏览器可执行文件路径。
func findChromiumBinary() (string, error) {
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		la := os.Getenv("LOCALAPPDATA")
		candidates = []string{
			filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(la, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
		}
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	default:
		candidates = []string{
			"/usr/bin/google-chrome",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/microsoft-edge",
		}
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	for _, name := range []string{"chrome", "google-chrome", "chromium", "msedge"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p, nil
		}
	}
	return "", ErrNoChromiumFound
}

// cdpCaptureSpec 描述一次独立 profile 的浏览器登录捕获任务。
type cdpCaptureSpec struct {
	LoginURL string
	// ProxyURL 可选代理地址（http(s):// 或 socks5://），为空则直连。
	ProxyURL string
	// Timeout 最长等待用户完成登录的时间（默认 5 分钟）。
	Timeout time.Duration
	// CheckCookies 每轮检查浏览器级所有 Cookie（包含 HttpOnly），返回非 nil 结果即结束。
	CheckCookies func(cookies []*network.Cookie) (map[string]string, bool)
	// LocalStorageJS 可选：每轮在当前页面执行的 JS 表达式（返回 JSON 字符串或对象），
	// 与 CheckLocalStorage 配合捕获 localStorage 登录态（如 Magicrew）。
	LocalStorageJS    string
	CheckLocalStorage func(raw string) (map[string]string, bool)
}

// runCDPCaptureFn 允许单测注入替身，避免单测启动真实浏览器。
var runCDPCaptureFn = runCDPCaptureDefault

// runCDPCaptureDefault 启动独立临时 profile 的可见 Chromium 窗口并轮询目标状态。
func runCDPCaptureDefault(ctx context.Context, spec cdpCaptureSpec) (map[string]string, error) {
	bin, err := findChromiumBinary()
	if err != nil {
		return nil, err
	}
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	tmpDir, err := os.MkdirTemp("", "tinylab-jethub-cdp-*")
	if err != nil {
		return nil, fmt.Errorf("jethub: create temp profile: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(bin),
		chromedp.UserDataDir(tmpDir),
		chromedp.Flag("headless", false),
		chromedp.Flag("disable-gpu", false),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("disable-background-networking", false),
	)
	if strings.TrimSpace(spec.ProxyURL) != "" {
		opts = append(opts, chromedp.ProxyServer(strings.TrimSpace(spec.ProxyURL)))
	}

	runCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(runCtx, opts...)
	defer cancelAlloc()

	tabCtx, cancelTab := chromedp.NewContext(allocCtx)
	defer cancelTab()

	if err := chromedp.Run(tabCtx, chromedp.Navigate(spec.LoginURL)); err != nil {
		return nil, fmt.Errorf("jethub: open login browser: %w", err)
	}

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("登录等待超时（请完成登录后重试）")
			}
			return nil, fmt.Errorf("登录已取消")
		case <-ticker.C:
			if spec.CheckCookies != nil {
				var cookies []*network.Cookie
				err := chromedp.Run(tabCtx, chromedp.ActionFunc(func(c context.Context) error {
					var getErr error
					cookies, getErr = storage.GetCookies().Do(c)
					return getErr
				}))
				if err != nil {
					// 浏览器窗口被用户主动关闭时 context 会立即报错
					if strings.Contains(strings.ToLower(err.Error()), "canceled") || strings.Contains(strings.ToLower(err.Error()), "closed") {
						return nil, fmt.Errorf("登录窗口已关闭")
					}
					continue
				}
				if vals, ok := spec.CheckCookies(cookies); ok {
					return vals, nil
				}
			}
			if spec.LocalStorageJS != "" && spec.CheckLocalStorage != nil {
				var raw string
				err := chromedp.Run(tabCtx, chromedp.Evaluate(spec.LocalStorageJS, &raw))
				if err != nil {
					if strings.Contains(strings.ToLower(err.Error()), "canceled") || strings.Contains(strings.ToLower(err.Error()), "closed") {
						return nil, fmt.Errorf("登录窗口已关闭")
					}
					continue
				}
				if vals, ok := spec.CheckLocalStorage(raw); ok {
					return vals, nil
				}
			}
		}
	}
}

// cookieMatchesDomain 判断 cookie 所属域名是否精确匹配或为其父域（兼容前导点）。
func cookieMatchesDomain(cookieDomain, targetHost string, exactOnly bool) bool {
	cd := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cookieDomain), "."))
	th := strings.ToLower(strings.TrimSpace(targetHost))
	if cd == "" || th == "" {
		return false
	}
	if cd == th {
		return true
	}
	if exactOnly {
		return false
	}
	return strings.HasSuffix(th, "."+cd)
}
