package jethub

// Raccoon Work 浏览器授权登录链（对齐 ref/src/raccoon-authorize.ts）。
//
// 官方桌面端自 2026-11 起已弃用旧的 `/login/mp` 扫码确认页（全 404），改为：
//   1. 在 127.0.0.1:<port> 启动一次性回环接收端（`/auth/callback`）；
//   2. 在系统浏览器打开 `{apiBase}/authorize?login_source=desktop&appname=...&desktop_callback=loopback&redirect=...&state=...`；
//   3. 用户在官网页面完成登录并确认授权后，页面顶层导航跳回回环地址携带一次性 `code` 与 `state`；
//   4. 后端用 `POST /api/web/auth/v1/login_with_authorization_code` 换取凭据并落盘。

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	raccoonAuthorizePath        = "/authorize"
	raccoonLoopbackCallbackPath = "/auth/callback"
	raccoonAuthAppName          = "办公小浣熊客户端"
	raccoonAuthCodeNotFound     = 200035
	raccoonCallbackURLMaxLength = 4096
	raccoonCallbackCodeMaxLen   = 4096
	raccoonAuthorizeTimeout     = 5 * time.Minute
)

var (
	raccoonLoopbackRedirectRe = regexp.MustCompile(`^http://127\.0\.0\.1:[1-9][0-9]{3,4}/auth/callback$`)
	raccoonStateHexRe         = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// raccoonAuthorizeAllowedParams 是官网 /authorize 页面解析器白名单（多一个键整条链接作废）。
var raccoonAuthorizeAllowedParams = map[string]bool{
	"login_source":     true,
	"appname":          true,
	"state":            true,
	"redirect":         true,
	"ide":              true,
	"org":              true,
	"lang":             true,
	"desktop_callback": true,
}

func generateRaccoonState() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("raccoon: generate authorize state: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// BuildRaccoonAuthorizeURL 构造并前置校验官网 `/authorize` 浏览器授权地址。
func BuildRaccoonAuthorizeURL(port int, state, appname, base string) (string, error) {
	if port < 1024 || port > 65535 {
		return "", fmt.Errorf("raccoon authorize: 回环端口必须是 1024..65535 的整数，收到 %d", port)
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d%s", port, raccoonLoopbackCallbackPath)
	if !raccoonLoopbackRedirectRe.MatchString(redirect) {
		return "", fmt.Errorf("raccoon authorize: 非法回环地址 %q", redirect)
	}
	if !raccoonStateHexRe.MatchString(state) {
		return "", fmt.Errorf("raccoon authorize: state 必须是 64 位小写 hex")
	}
	if appname == "" {
		appname = raccoonAuthAppName
	}
	if len([]rune(appname)) > 100 {
		return "", fmt.Errorf("raccoon authorize: 应用名长度必须在 1..100 之间")
	}
	origin := strings.TrimSpace(base)
	if origin == "" {
		origin = raccoonAPIBase
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("raccoon authorize: 非法网关地址 %q", origin)
	}
	// 生产网关必须是 https；本地测试桩（127.0.0.1 / localhost）允许 http。
	if u.Scheme != "https" && !isLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("raccoon authorize: 网关 origin 必须是 https，收到 %q", u.Scheme)
	}
	u.Path = raccoonAuthorizePath
	u.RawFragment = ""
	q := url.Values{}
	q.Set("login_source", "desktop")
	q.Set("appname", appname)
	q.Set("desktop_callback", "loopback")
	q.Set("redirect", redirect)
	q.Set("state", state)
	for k := range q {
		if !raccoonAuthorizeAllowedParams[k] {
			return "", fmt.Errorf("raccoon authorize: 参数 %q 不在官方白名单内", k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// raccoonGatewayOrigin 提取网关 origin（scheme://host），用于校验回调请求携带的 Origin 头。
func raccoonGatewayOrigin(apiBase string) string {
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "https://xiaohuanxiong.com"
	}
	return u.Scheme + "://" + u.Host
}

// RaccoonBrowserLoginFlow 是一次浏览器授权回环登录的活状态句柄（供调用方/测试清理）。
type RaccoonBrowserLoginFlow struct {
	AuthorizeURL string
	Redirect     string
	State        string
	Port         int

	closeOnce sync.Once
	cancelFn  func()
}

// Close 主动关闭回环接收端（幂等）。
func (f *RaccoonBrowserLoginFlow) Close() {
	if f == nil {
		return
	}
	f.closeOnce.Do(func() {
		if f.cancelFn != nil {
			f.cancelFn()
		}
	})
}

// ExchangeRaccoonAuthorizationCode 用一次性授权码向小浣熊网关换取凭据。
// 失败文案不回显授权码原文，防止日志泄漏一次性凭据。
func (m *Manager) ExchangeRaccoonAuthorizationCode(ctx context.Context, code string) (*RaccoonCredential, error) {
	token := strings.TrimSpace(code)
	if token == "" {
		return nil, fmt.Errorf("raccoon: 授权码为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, raccoonRequestTimeout)
	defer cancel()

	body, _ := json.Marshal(map[string]string{"authorization_code": token})
	endpoint := raccoonAPIBase + raccoonAuthPrefix + "/login_with_authorization_code"
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, endpoint, strReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := m.httpClient("raccoon").Do(req)
	if err != nil {
		return nil, fmt.Errorf("raccoon: 授权码换取凭据网络失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("raccoon: 授权会话已失效（HTTP 401），请重新发起登录")
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("raccoon: 换码响应不是 JSON（HTTP %d）", resp.StatusCode)
	}
	env := parseRaccoonEnvelope(payload, resp.StatusCode)
	if env.Code == raccoonAuthCodeNotFound {
		return nil, fmt.Errorf("raccoon: 授权码无效或已过期（code=200035），请重新发起登录")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || env.Code != 0 {
		return nil, fmt.Errorf("raccoon: 授权码换取凭据失败（code=%d）", env.Code)
	}
	if env.Data == nil {
		return nil, fmt.Errorf("raccoon: 换码响应缺少 data")
	}
	accessToken := jsonStringField(env.Data, "access_token")
	if strings.TrimSpace(accessToken) == "" {
		return nil, fmt.Errorf("raccoon: 换码响应缺少 access_token")
	}
	refreshToken := jsonStringField(env.Data, "refresh_token")
	iam := isRaccoonIAMToken(accessToken)
	if iam {
		issuer := raccoonIAMIssuerFor(raccoonAPIBase)
		if !raccoonIAMTokenIsValid(accessToken, issuer) {
			return nil, fmt.Errorf("raccoon: 换码得到的 IAM 令牌无效或已过期")
		}
	} else if strings.TrimSpace(refreshToken) == "" {
		return nil, fmt.Errorf("raccoon: 换码响应缺少 refresh_token")
	}

	cred := &RaccoonCredential{
		AccessToken:    accessToken,
		RefreshToken:   refreshToken,
		OfficeIdentity: jsonStringField(env.Data, "office_identity"),
	}
	if expMs := jwtExpiresAtMs(accessToken); expMs > 0 {
		cred.ExpiresAt = strconv.FormatInt(expMs, 10)
	}
	return cred, nil
}

// StartRaccoonBrowserLogin 启动浏览器授权登录链：
// 监听 127.0.0.1 随机回环端口 → 构造官网 `/authorize` URL → 等待回调（放行 Sec-Fetch-Site: same-site）
// → 用授权码换取凭据 → CompleteRaccoonLogin 落盘并投递结果。
func (m *Manager) StartRaccoonBrowserLogin(ctx context.Context, accountID string) (*StartedLogin, error) {
	return m.startRaccoonBrowserLoginWithTimeout(ctx, accountID, raccoonAuthorizeTimeout)
}

func (m *Manager) startRaccoonBrowserLoginWithTimeout(ctx context.Context, accountID string, timeout time.Duration) (*StartedLogin, error) {
	state, err := generateRaccoonState()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("raccoon: 启动本地回环监听失败：%w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port < 1024 || tcpAddr.Port > 65535 {
		_ = ln.Close()
		return nil, fmt.Errorf("raccoon: 回环端口超出可用范围 1024..65535")
	}
	port := tcpAddr.Port
	authority := fmt.Sprintf("127.0.0.1:%d", port)
	redirect := fmt.Sprintf("http://%s%s", authority, raccoonLoopbackCallbackPath)
	authOrigin := raccoonGatewayOrigin(raccoonAPIBase)

	authorizeURL, err := BuildRaccoonAuthorizeURL(port, state, raccoonAuthAppName, raccoonAPIBase)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)

	var (
		mu       sync.Mutex
		consumed bool
		closed   bool
	)

	var srv *http.Server
	answer := func(w http.ResponseWriter, status int, contentType, body string) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Connection", "close")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		alreadyUsed := consumed || closed
		mu.Unlock()
		if alreadyUsed {
			answer(w, http.StatusConflict, "text/plain; charset=utf-8", "used")
			return
		}

		// 规则 1：仅接受 GET。
		if r.Method != http.MethodGet {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: method")
			return
		}
		// 规则 2：Host 必须严格等于本回环监听的 authority。
		if r.Host != authority {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: host")
			return
		}
		// 规则 3：来源地址必须是 127.0.0.1。
		if host, _, splitErr := net.SplitHostPort(r.RemoteAddr); splitErr != nil || host != "127.0.0.1" {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: source")
			return
		}
		// 规则 4：存在 Origin 时必须等于网关 origin（顶层导航缺省放行）。
		if origin := r.Header.Get("Origin"); origin != "" && origin != authOrigin {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: origin")
			return
		}
		// 规则 5：存在 Sec-Fetch-Dest 时必须为 document；
		// 放行 Sec-Fetch-Site: same-site（及 cross-site/none/same-origin/空，浏览器回环跳转会带该头）。
		if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" && dest != "document" {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: fetch-dest")
			return
		}
		if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" {
			switch site {
			case "same-site", "cross-site", "same-origin", "none":
				// 明确放行
			default:
				answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: fetch-site")
				return
			}
		}
		// 规则 6：原始 URL 长度 <= 4096，路径严格为 /auth/callback，查询键仅限 code 与 state 且各 1 个。
		rawURI := r.RequestURI
		if rawURI == "" && r.URL != nil {
			rawURI = r.URL.RequestURI()
		}
		if len(rawURI) > raccoonCallbackURLMaxLength {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: length")
			return
		}
		if r.URL == nil || r.URL.Path != raccoonLoopbackCallbackPath || strings.HasPrefix(rawURI, "//") {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: path")
			return
		}
		q := r.URL.Query()
		for k := range q {
			if k != "code" && k != "state" {
				answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: keys")
				return
			}
		}
		if len(q["state"]) != 1 || len(q["code"]) != 1 {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: keys")
			return
		}
		// 规则 7：state 常量时间比对；code 非空、<=4096、无控制字符。
		receivedState := q.Get("state")
		if !raccoonStateHexRe.MatchString(receivedState) ||
			subtle.ConstantTimeCompare([]byte(receivedState), []byte(state)) != 1 {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: state")
			return
		}
		receivedCode := strings.TrimSpace(q.Get("code"))
		if receivedCode == "" || len(receivedCode) > raccoonCallbackCodeMaxLen || hasControlChar(receivedCode) {
			answer(w, http.StatusBadRequest, "text/plain; charset=utf-8", "rejected: code")
			return
		}

		mu.Lock()
		if consumed || closed {
			mu.Unlock()
			answer(w, http.StatusConflict, "text/plain; charset=utf-8", "used")
			return
		}
		consumed = true
		mu.Unlock()

		answer(w, http.StatusOK, "text/html; charset=utf-8",
			`<!doctype html><meta charset="utf-8"><title>Raccoon 登录成功</title><p style="font-family:sans-serif;padding:24px">授权已完成，可以关闭此页面返回 TinyLab。</p>`)
		select {
		case codeCh <- receivedCode:
		default:
		}
		// 软关闭：等在途 200 响应冲出后再关监听，避免浏览器看到连接重置。
		go func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutCtx)
		}()
	})

	srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       20 * time.Second,
		MaxHeaderBytes:    8192,
	}

	cancelServer := func() {
		mu.Lock()
		if closed {
			mu.Unlock()
			return
		}
		closed = true
		mu.Unlock()
		_ = srv.Close()
		select {
		case errCh <- errors.New("raccoon: 浏览器授权已取消"):
		default:
		}
	}

	flow := &RaccoonBrowserLoginFlow{
		AuthorizeURL: authorizeURL,
		Redirect:     redirect,
		State:        state,
		Port:         port,
		cancelFn:     cancelServer,
	}

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			select {
			case errCh <- fmt.Errorf("raccoon: 回环服务异常：%w", serveErr):
			default:
			}
		}
	}()

	result := make(chan LoginOutcome, 1)
	go func() {
		defer flow.Close()
		if timeout <= 0 {
			timeout = raccoonAuthorizeTimeout
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()

		var authCode string
		select {
		case authCode = <-codeCh:
		case err := <-errCh:
			deliver(result, LoginOutcome{Err: err})
			return
		case <-timer.C:
			deliver(result, LoginOutcome{Err: fmt.Errorf("raccoon: 浏览器授权超时（%v）", timeout)})
			return
		case <-ctx.Done():
			deliver(result, LoginOutcome{Err: ctx.Err()})
			return
		}

		cred, err := m.ExchangeRaccoonAuthorizationCode(context.Background(), authCode)
		if err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		if err := m.CompleteRaccoonLogin(accountID, cred); err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		credJSON, _ := json.Marshal(cred)
		deliver(result, LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      RaccoonExpiresAtMs(cred),
			Refreshable:    RaccoonRefreshable(cred),
		})
	}()

	return &StartedLogin{
		LoginURL: authorizeURL,
		Result:   result,
		Extra:    flow,
	}, nil
}
