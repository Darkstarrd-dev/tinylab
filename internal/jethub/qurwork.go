package jethub

// QuWork（quwork.cn）——R13 上游同步新增渠道（ref c8c8d222 族：
// qurwork-product.ts / qurwork.ts / qurwork-browser-login.ts）。
//
// ## 协议事实（2026-12-08 实测）
//
//   - 模型网关：`https://llm.quwork.cn/v1`，**标准 OpenAI Chat Completions**
//     （GET /v1/models 与 POST /v1/chat/completions 均 200）；
//   - 鉴权：`Authorization: Bearer <llm_token>`（账号网页登录后下发的模型令牌）；
//   - 账号接口：`https://llm.rrzu.com`（网页登录、/api/user/self 积分）；
//   - 网页登录页：`https://quwork.cn/chat/login`（手机号验证码 / 微信扫码 +
//     阿里云滑块）。登录成功后 `localStorage['quwork-chat-auth'].session.llmToken`
//     即模型令牌。
//
// ## 登录（CDP 捕获，仅用户显式点击「+新建账号」触发）
//
// 独立 profile 的可见 Chromium 窗口打开登录页，轮询 localStorage 直到
// llmToken 出现（上游 240s 预算）。⚠️ 红线：浏览器打开/CDP 捕获只允许在
// Web UI 用户显式点击「+新建账号」对应的登录启动 API 中触发——status /
// probe / balance / 后台轮询 / 启动阶段 / Harness 一律不得触发。
//
// ## 续期
//
// ⚠️ **refreshable: false**（任务口径）：llm_token 无刷新端点语义，过期即
// 重新走浏览器登录。上游 qurworkRefreshUrl 存在但本端不接（凭据只写不读，
// 登录态由网页会话承载）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// 端点常量（ref QURWORK 产品表，唯一真相源）。
const (
	qurworkAPIBase     = "https://llm.quwork.cn/v1"
	// 网页登录页（独立可见浏览器窗口打开）。
	qurworkLoginURL = "https://quwork.cn/chat/login"
	// 登录态 localStorage 键（session.llmToken 即模型令牌）。
	qurworkChatAuthStorageKey = "quwork-chat-auth"
	// CDP 捕获预算（上游 240s）。
	qurworkBrowserLoginTimeout = 4 * time.Minute
	// 请求超时（上游 30s）。
	qurworkRequestTimeout = 30 * time.Second
)

// qurworkAccountBase ref qurwork-credits.ts：积分接口 account 站点。
// var（非 const）：单测经 mock 站覆写。
var qurworkAccountBase = "https://llm.rrzu.com"

// QurworkCredential 是落盘凭据（snake_case 与上游字段同名；llm_token 进
// jethub 加密凭据容器，任何 API 响应/日志零输出明文）。
type QurworkCredential struct {
	// LLMToken 模型网关 Bearer（登录成功时从 localStorage 捕获）。
	LLMToken string `json:"llm_token"`
	// AccessToken 网页会话 access_token（仅展示/排障用，推理不依赖）。
	AccessToken string `json:"access_token,omitempty"`
	// AccessExpiresAt 网页会话过期时刻（毫秒；可缺省）。
	AccessExpiresAt int64 `json:"access_expires_at,omitempty"`
	// UserID 账号 id（判重与展示用）。
	UserID string `json:"user_id,omitempty"`
	// Username 用户名（可缺省）。
	Username string `json:"username,omitempty"`
	// Nickname 展示名（可缺省）。
	Nickname string `json:"nickname,omitempty"`
	// Phone 手机号（展示时脱敏）。
	Phone string `json:"phone,omitempty"`
}

// qurworkParseCredential 解析凭据 JSON；缺 llm_token 即不合法（不伪造空凭据）。
func qurworkParseCredential(raw []byte) (*QurworkCredential, bool) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, false
	}
	var cred QurworkCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil, false
	}
	if strings.TrimSpace(cred.LLMToken) == "" {
		return nil, false
	}
	return &cred, true
}

// qurworkCredentialFor 读取并解析指定账号的凭据。
func (m *Manager) qurworkCredentialFor(accountID string) (*QurworkCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "qurwork" {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential("qurwork", acc.CredentialRef)
	if !ok {
		return nil, fmt.Errorf("jethub: qurwork credential missing for account %s", accountID)
	}
	cred, ok := qurworkParseCredential(raw)
	if !ok {
		return nil, fmt.Errorf("jethub: qurwork credential invalid for account %s (re-login required)", accountID)
	}
	return cred, nil
}

// QurworkChatSession 是登录页 localStorage['quwork-chat-auth'] 的 JSON 形状。
type QurworkChatSession struct {
	AccessToken string `json:"accessToken,omitempty"`
	ExpiresAt   int64  `json:"expiresAt,omitempty"`
	LLMToken    string `json:"llmToken,omitempty"`
	User        *struct {
		ID          any    `json:"id,omitempty"`
		Username    string `json:"username,omitempty"`
		DisplayName string `json:"displayName,omitempty"`
		Phone       string `json:"phone,omitempty"`
	} `json:"user,omitempty"`
}

// parseQurworkChatSession 解析 localStorage['quwork-chat-auth'] 原始值
// （完整包裹 `{"session":{…}}`，上游 parseQurworkChatSession 同款）；
// 形状不合法（非法 JSON / 缺 session / session 为 null）返回 false。
func parseQurworkChatSession(raw string) (*QurworkChatSession, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	var doc struct {
		Session *QurworkChatSession `json:"session"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc.Session == nil {
		return nil, false
	}
	return doc.Session, true
}

// buildQurworkCredential 把登录会话归一成凭据；llmToken 为空返回 false
// （**不伪造空凭据**：空白 token 等于「已登录但永远 401」——上游同款判据，
// 此时应提示「账号未下发模型令牌，请在网页端确认已激活/已开通模型权限」）。
func buildQurworkCredential(session *QurworkChatSession) (*QurworkCredential, bool) {
	if session == nil || strings.TrimSpace(session.LLMToken) == "" {
		return nil, false
	}
	cred := &QurworkCredential{
		LLMToken:        strings.TrimSpace(session.LLMToken),
		AccessToken:     session.AccessToken,
		AccessExpiresAt: session.ExpiresAt,
	}
	if session.User != nil {
		switch id := session.User.ID.(type) {
		case string:
			cred.UserID = id
		case float64:
			cred.UserID = fmt.Sprintf("%.0f", id)
		}
		cred.Username = strings.TrimSpace(session.User.Username)
		cred.Nickname = strings.TrimSpace(session.User.DisplayName)
		cred.Phone = strings.TrimSpace(session.User.Phone)
	}
	return cred, true
}

// qurworkDisplayName 账号展示名：nickname → username → 脱敏手机号 →
// QuWork-<sha256(llm_token)[:8]>（绝不编造，末档是确定性哈希）。
func qurworkDisplayName(cred *QurworkCredential) string {
	if cred == nil {
		return "QuWork"
	}
	if strings.TrimSpace(cred.Nickname) != "" {
		return strings.TrimSpace(cred.Nickname)
	}
	if strings.TrimSpace(cred.Username) != "" {
		return strings.TrimSpace(cred.Username)
	}
	if strings.TrimSpace(cred.Phone) != "" {
		return maskQurworkPhone(cred.Phone)
	}
	sum := sha256.Sum256([]byte(cred.LLMToken))
	return "QuWork-" + hex.EncodeToString(sum[:])[:8]
}

var qurworkPhoneRe = regexp.MustCompile(`^1\d{10}$`)

// maskQurworkPhone 手机号脱敏（138****1234）；非大陆手机号形态原样返回。
func maskQurworkPhone(phone string) string {
	trimmed := strings.TrimSpace(phone)
	if qurworkPhoneRe.MatchString(trimmed) {
		return trimmed[:3] + "****" + trimmed[len(trimmed)-4:]
	}
	return trimmed
}

// qurworkIdentity 账号身份键：user_id → phone → llm_token（判重与对账用）。
func qurworkIdentity(cred *QurworkCredential) string {
	if cred.UserID != "" {
		return cred.UserID
	}
	if cred.Phone != "" {
		return cred.Phone
	}
	return cred.LLMToken
}

// qurworkHeaders 网关请求头。⚠️ Content-Type 恒为 application/json（请求体是
// JSON）；Accept 才是「接受什么响应」的声明位置（上游 b3b86c1：Content-Type
// 写错会让网关把 model 读成空串）。
func qurworkHeaders(llmToken, accept string) map[string]string {
	if accept == "" {
		accept = "application/json"
	}
	return map[string]string{
		"Authorization": "Bearer " + llmToken,
		"Content-Type":  "application/json",
		"Accept":        accept,
	}
}

// qurworkChatURL / qurworkModelsURL / qurworkSelfURL 端点。
func qurworkChatURL() string   { return qurworkAPIBase + "/chat/completions" }
func qurworkModelsURL() string { return qurworkAPIBase + "/models" }
func qurworkSelfURL() string   { return qurworkAccountBase + "/api/user/self" }

// qurworkLocalStorageJS 原子读取登录态（每轮在页面执行；空串 = 还没有）。
const qurworkLocalStorageJS = `(() => {
  try {
    return localStorage.getItem('` + qurworkChatAuthStorageKey + `') || '';
  } catch (e) {
    return '';
  }
})()`

// checkQurworkLocalStorage 轮询判据：session.llmToken 非空即登录完成。
func checkQurworkLocalStorage(raw string) (map[string]string, bool) {
	session, ok := parseQurworkChatSession(raw)
	if !ok {
		return nil, false
	}
	if strings.TrimSpace(session.LLMToken) == "" {
		return nil, false
	}
	return map[string]string{"session": raw}, true
}

// StartQurworkBrowserLogin 启动独立 profile 的 Chromium 窗口打开 QuWork 登录页，
// 轮询 localStorage 捕获 llmToken。
//
// ⚠️ 只允许在用户显式点击「+新建账号」的登录启动 API 中调用（红线）。
func (m *Manager) StartQurworkBrowserLogin(ctx context.Context) (*StartedLogin, error) {
	resultCh := make(chan LoginOutcome, 1)
	runCtx, cancel := context.WithCancel(ctx)

	var proxyURL string
	if m.ProxyEnabled("qurwork") && m.proxyURL != nil {
		proxyURL = m.proxyURL.String()
	}

	go func() {
		defer cancel()
		vals, err := runCDPCaptureFn(runCtx, cdpCaptureSpec{
			LoginURL:          qurworkLoginURL,
			ProxyURL:          proxyURL,
			Timeout:           qurworkBrowserLoginTimeout,
			LocalStorageJS:    qurworkLocalStorageJS,
			CheckLocalStorage: checkQurworkLocalStorage,
		})
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		raw := vals["session"]
		session, ok := parseQurworkChatSession(raw)
		if !ok {
			resultCh <- LoginOutcome{Err: fmt.Errorf("qurwork: 登录态解析失败（localStorage['%s'] 不是合法 JSON）", qurworkChatAuthStorageKey)}
			return
		}
		cred, ok := buildQurworkCredential(session)
		if !ok {
			// 登录成功但没拿到模型令牌：提示激活/开通（上游同款文案）。
			resultCh <- LoginOutcome{Err: fmt.Errorf("qurwork: 登录成功但账号未下发模型令牌（llm_token 为空）。请在 QuWork 网页端确认账号已激活/已开通模型权限后重试")}
			return
		}
		credJSON, _ := json.Marshal(cred)
		resultCh <- LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      cred.AccessExpiresAt,
			// ⚠️ refreshable: false（任务口径）：llm_token 无刷新语义，
			// 过期重新走浏览器登录。
			Refreshable: false,
		}
	}()

	return &StartedLogin{
		LoginURL: qurworkLoginURL,
		Result:   resultCh,
		cancel:   cancel,
	}, nil
}

// CompleteQurworkLogin 登录流收尾：写凭据 + 回填昵称（与 baizhi/magicrew 同款）。
func (m *Manager) CompleteQurworkLogin(accountID string, credentialJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credentialJSON, expiresAt, refreshable); err != nil {
		return err
	}
	var cred QurworkCredential
	if err := jsonUnmarshal(credentialJSON, &cred); err == nil {
		if name := qurworkDisplayName(&cred); name != "" && name != "QuWork" {
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = name })
		}
	}
	return nil
}
