package jethub

// AutoClaw 国际版（autoclawintl）Z.ai OAuth 登录流实现。
//
// 对齐 ref/deepseek-harness-codearts/src/autoclaw-product.ts (AUTOCLAW_INTL) 与
// src/autoclaw-oauth.ts：
//   1. 白名单回调端口 [18432, 19654, 19723, 53699]（全被占用时回退 :0）；
//   2. 本地回调服务每个响应强制设置 Connection: close（防固定端口二次登录 keep-alive
//      复用上一轮已关闭连接导致 socket error，ref 2026-11-21 实测）；
//   3. 先向服务端申请授权 URL：POST /userapi/overseasv1/zai-oauth-url，拿到
//      (oauth_url, state)；服务端不可达时降级用固定 client_id + 自造 aosi.* state；
//   4. 回调路径 GET /auth/callback-zai 收到 (code, state) 后，调用
//      POST /userapi/overseasv1/zai-oauth-login 换取凭据（必带完整 managed 头）；
//   5. 过期时间严格 JWT exp 优先、响应声明值兜底、读不到不编造 7 天（留 0）。

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	autoclawZaiAuthURLPath    = "/userapi/overseasv1/zai-oauth-url"
	autoclawZaiExchangePath   = "/userapi/overseasv1/zai-oauth-login"
	autoclawOAuthCallbackPath = "/auth/callback-zai"
	autoclawZaiFallbackClient = "client_EnD0QI8bLRFT8cciLp389Q"
	autoclawZaiFallbackAuth   = "https://chat.z.ai/api/oauth/authorize"
)

// autoclawOAuthCallbackPorts 是 Z.ai OAuth 注册过的本地回调端口白名单（var 供单测覆盖）。
var autoclawOAuthCallbackPorts = []int{18432, 19654, 19723, 53699}

// autoclawZaiState 生成降级场景下的 aosi.<base64url> state。
func autoclawZaiState() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	payload, _ := json.Marshal(map[string]any{
		"n": hex.EncodeToString(b[:]),
		"t": time.Now().UnixMilli(),
	})
	return "aosi." + base64.RawURLEncoding.EncodeToString(payload)
}

func buildAutoclawZaiFallbackAuthURL(redirectURI, state string) string {
	u, _ := url.Parse(autoclawZaiFallbackAuth)
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", autoclawZaiFallbackClient)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String()
}

// listenAutoclawCallbackPorts 按白名单依次监听 127.0.0.1:<port>，全部被占用时回退 :0。
func listenAutoclawCallbackPorts() (net.Listener, error) {
	for _, port := range autoclawOAuthCallbackPorts {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

// autoclawManagedHeaders 构造 AutoClaw 国际版登录/换码必需的完整 managed 头。
func autoclawManagedHeaders(req *http.Request, ts int64, sign string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Version", autoclawClientVersion)
	req.Header.Set("X-Tm", "win")
	req.Header.Set("X-Product", autoclawProductName)
	req.Header.Set("X-Auth-Appid", autoclawAppID)
	req.Header.Set("X-Auth-TimeStamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Auth-Sign", sign)
	req.Header.Set("X-Lang", "en-US")
	req.Header.Set("X-Channel", "official")
	req.Header.Set("User-Agent", "AutoClaw/"+autoclawClientVersion+" (win)")
}

// fetchAutoclawZaiAuthURL 向国际站申请本次流程的 (oauth_url, state)。
func (m *Manager) fetchAutoclawZaiAuthURL(ctx context.Context, navigateURI, deviceID string) (string, string, error) {
	ts := time.Now().Unix()
	sign := calculateAutoclawSign(autoclawAppID, ts, autoclawAppKey)
	body, _ := json.Marshal(map[string]any{
		"navigate_uri": navigateURI,
		"source_id":    autoclawSourceID,
		"device_id":    deviceID,
	})
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, autoclawIntlAPIBase+autoclawZaiAuthURLPath, strings.NewReader(string(body)))
	if err != nil {
		return "", "", err
	}
	autoclawManagedHeaders(req, ts, sign)
	resp, err := m.httpClient("autoclawintl").Do(req)
	if err != nil {
		return "", "", fmt.Errorf("申请授权地址网络失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("申请授权地址失败（HTTP %d）：%.160s", resp.StatusCode, string(raw))
	}
	var payload struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			OAuthURL string `json:"oauth_url"`
			State    string `json:"state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", "", fmt.Errorf("解析授权地址响应失败：%w", err)
	}
	authURL := strings.TrimSpace(payload.Data.OAuthURL)
	state := strings.TrimSpace(payload.Data.State)
	if payload.Code != 0 || authURL == "" || state == "" {
		return "", "", fmt.Errorf("服务端未返回授权地址（code=%d %s）", payload.Code, payload.Msg)
	}
	return authURL, state, nil
}

// autoclawJwtUserID 从 JWT payload 提取稳定的数字/字符串 user_id（兜底用）。
func autoclawJwtUserID(token string) any {
	token = strings.TrimPrefix(strings.TrimSpace(token), "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		b64 := parts[1]
		if mod := len(b64) % 4; mod != 0 {
			b64 += strings.Repeat("=", 4-mod)
		}
		raw, err = base64.URLEncoding.DecodeString(b64)
		if err != nil {
			return nil
		}
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	return data["user_id"]
}

// exchangeAutoclawZaiCode 用回调收到的授权码换取 AutoClaw 国际版凭据。
func (m *Manager) exchangeAutoclawZaiCode(ctx context.Context, code, state, navigateURI, deviceID string) (*AutoclawCredential, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, fmt.Errorf("授权码不能为空")
	}
	ts := time.Now().Unix()
	sign := calculateAutoclawSign(autoclawAppID, ts, autoclawAppKey)
	body, _ := json.Marshal(map[string]any{
		"code":         code,
		"state":        state,
		"navigate_uri": navigateURI,
		"source_id":    autoclawSourceID,
		"device_id":    deviceID,
	})
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, autoclawIntlAPIBase+autoclawZaiExchangePath, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	autoclawManagedHeaders(req, ts, sign)
	resp, err := m.httpClient("autoclawintl").Do(req)
	if err != nil {
		return nil, fmt.Errorf("Z.ai 授权网络失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Z.ai 授权失败（HTTP %d）：%.160s", resp.StatusCode, string(raw))
	}
	var payload struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
			ExpiresAt    int64  `json:"expires_at"`
			UserID       any    `json:"user_id"`
			UserName     string `json:"user_name"`
			UserPhone    string `json:"user_phone"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析 Z.ai 授权响应失败：%w", err)
	}
	if payload.Code != 0 || strings.TrimSpace(payload.Data.AccessToken) == "" {
		return nil, fmt.Errorf("Z.ai 授权失败（code=%d %s）", payload.Code, payload.Msg)
	}
	cleanAccess := strings.TrimPrefix(strings.TrimSpace(payload.Data.AccessToken), "Bearer ")
	cleanRefresh := strings.TrimPrefix(strings.TrimSpace(payload.Data.RefreshToken), "Bearer ")
	// JWT exp 优先 → 响应声明值兜底 → 读不到留 0（绝不编造 7 天）。
	expiresAt := autoclawJwtExpiresAtMs(cleanAccess)
	if expiresAt <= 0 {
		if payload.Data.ExpiresAt > 0 {
			if payload.Data.ExpiresAt > 1e12 {
				expiresAt = payload.Data.ExpiresAt
			} else {
				expiresAt = payload.Data.ExpiresAt * 1000
			}
		} else if payload.Data.ExpiresIn > 0 {
			expiresAt = time.Now().UnixMilli() + payload.Data.ExpiresIn*1000
		}
	}
	resolvedUID := payload.Data.UserID
	if resolvedUID == nil {
		resolvedUID = autoclawJwtUserID(cleanAccess)
	}
	uidStr := ""
	if resolvedUID != nil {
		uidStr = fmt.Sprint(resolvedUID)
	}
	return &AutoclawCredential{
		AccessToken:  cleanAccess,
		RefreshToken: cleanRefresh,
		ExpiresAt:    expiresAt,
		DeviceID:     deviceID,
		AccountID:    uidStr,
		UserID:       resolvedUID,
		UserName:     strings.TrimSpace(payload.Data.UserName),
		UserPhone:    strings.TrimSpace(payload.Data.UserPhone),
	}, nil
}

// StartAutoclawIntlLogin 启动 AutoClaw 国际版 Z.ai OAuth 本地回调服务并签发授权 URL。
func (m *Manager) StartAutoclawIntlLogin(ctx context.Context) (*StartedLogin, error) {
	ln, err := listenAutoclawCallbackPorts()
	if err != nil {
		return nil, fmt.Errorf("autoclawintl: 监听本地回调端口失败：%w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d%s", port, autoclawOAuthCallbackPath)
	deviceID := qoderRandomID()

	authURL, expectedState, issueErr := m.fetchAutoclawZaiAuthURL(ctx, redirectURI, deviceID)
	if issueErr != nil {
		expectedState = autoclawZaiState()
		authURL = buildAutoclawZaiFallbackAuthURL(redirectURI, expectedState)
	}

	resultCh := make(chan LoginOutcome, 1)
	var once sync.Once
	var srv *http.Server

	finish := func(out LoginOutcome) {
		once.Do(func() {
			resultCh <- out
			if srv != nil {
				go func() {
					sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer scancel()
					_ = srv.Shutdown(sctx)
				}()
			}
		})
	}

	renderHTML := func(ok bool, text string) string {
		title := "❌ 授权失败"
		color := "#f87171"
		if ok {
			title = "✅ 授权已完成"
			color = "#4ade80"
		}
		return fmt.Sprintf(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"/><title>AutoClaw 国际版登录</title>`+
			`<style>body{font-family:system-ui,sans-serif;background:#0f172a;color:#f8fafc;display:flex;justify-content:center;align-items:center;min-height:100vh;margin:0}`+
			`.card{background:#1e293b;border:1px solid #334155;border-radius:12px;padding:28px;max-width:420px}h2{margin:0 0 10px;color:%s}p{color:#cbd5e1;font-size:13px;line-height:1.6}</style>`+
			`</head><body><div class="card"><h2>%s</h2><p>%s</p></div></body></html>`, color, title, html.EscapeString(text))
	}

	mux := http.NewServeMux()
	mux.HandleFunc(autoclawOAuthCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		// 固定回调端口必须强制 Connection: close，防止下次登录复用已关闭连接。
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		if expectedState != "" && state != "" && state != expectedState && m.logger != nil {
			m.logger.Warn("[jethub] autoclawintl callback state mismatch (继续认领)")
		}
		if code == "" {
			errCode := r.URL.Query().Get("error")
			msg := "回调未携带授权码，请重新发起登录。"
			if errCode == "access_denied" {
				msg = "你取消了 Z.ai 授权，请返回重试。"
			} else if errCode != "" {
				msg = fmt.Sprintf("授权页返回错误：%s", errCode)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(renderHTML(false, msg)))
			return
		}
		cred, exErr := m.exchangeAutoclawZaiCode(context.Background(), code, state, redirectURI, deviceID)
		if exErr != nil {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(renderHTML(false, exErr.Error())))
			return
		}
		credJSON, _ := json.Marshal(cred)
		finish(LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      cred.ExpiresAt,
			Refreshable:    cred.RefreshToken != "",
		})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(renderHTML(true, "授权已完成，正在绑定 AutoClaw 国际版账号，请返回 TinyLab 查看。")))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		http.NotFound(w, r)
	})

	srv = &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(ln)
	}()

	// 4 分钟超时保护
	go func() {
		timer := time.NewTimer(4 * time.Minute)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			finish(LoginOutcome{Err: fmt.Errorf("AutoClaw 国际版登录已取消")})
		case <-timer.C:
			finish(LoginOutcome{Err: fmt.Errorf("AutoClaw 国际版登录超时（240 秒内未完成）")})
		}
	}()

	return &StartedLogin{
		LoginURL: authURL,
		Result:   resultCh,
		cancel: func() {
			finish(LoginOutcome{Err: fmt.Errorf("AutoClaw 国际版登录已取消")})
		},
	}, nil
}

// CompleteAutoclawIntlLogin 将换得的凭据写入账号并回填昵称。
func (m *Manager) CompleteAutoclawIntlLogin(accountID string, credJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return errAccountNotFound(accountID)
	}
	var cred AutoclawCredential
	_ = json.Unmarshal(credJSON, &cred)
	if nick := strings.TrimSpace(cred.UserName); nick != "" {
		_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = nick })
	}
	return m.SetCredential("autoclawintl", acc.CredentialRef, credJSON, expiresAt, refreshable)
}
