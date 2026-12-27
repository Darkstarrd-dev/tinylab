package harness

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/auth"
	"github.com/tinylab/tinylab/internal/api/settings"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
)

type batch3TestFixture struct {
	env           *testEnv
	broker        *approval.Broker
	events        <-chan approval.Event
	unsub         func()
	apiDeps       *apibase.Deps
	settingsH     *settings.Handler
	authH         *auth.Handler
	reloaded      atomic.Int32
	shutdownCalls atomic.Int32
	shutdownCh    chan struct{}
}

func newBatch3Fixture(t *testing.T, token string, readOnly bool) *batch3TestFixture {
	t.Helper()
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := env.Reg.Config()
	cfg.Harness.Token = token
	cfg.Harness.ReadOnly = readOnly
	cfg.Harness.MaxInvokeBodyMB = 8
	cfg.Harness.MaxConcurrency = 8
	cfg.Harness.StreamTimeoutSec = 120
	if err := config.Save(cfgPath, &cfg); err != nil {
		t.Fatalf("save initial config: %v", err)
	}
	env.Reg.Reload(&cfg)
	env.Svc.SetRuntimeConfig(RuntimeConfig{
		Token:            token,
		ReadOnly:         readOnly,
		MaxInvokeBodyMB:  8,
		MaxConcurrency:   8,
		StreamTimeoutSec: 120,
		Port:             cfg.Harness.Port,
	})

	var debugMode, quickSlotOnly, logRequests, redactSensitive atomic.Bool
	redactSensitive.Store(cfg.Trace.ShouldRedactSensitive())
	apiDeps := &apibase.Deps{
		Reg:             env.Reg,
		ConfigPath:      cfgPath,
		Logger:          env.Svc.deps.Logger,
		ProxyHandler:    env.Real,
		Selector:        env.Sel,
		DebugMode:       &debugMode,
		QuickSlotOnly:   &quickSlotOnly,
		LogRequests:     &logRequests,
		RedactSensitive: &redactSensitive,
		HarnessFn: func(hc config.HarnessConfig) {
			env.Svc.SetRuntimeConfig(RuntimeConfig{
				Token:            hc.Token,
				ReadOnly:         hc.ReadOnly,
				MaxInvokeBodyMB:  hc.MaxInvokeBodyMB,
				MaxConcurrency:   hc.MaxConcurrency,
				StreamTimeoutSec: hc.StreamTimeoutSec,
				Port:             hc.Port,
			})
		},
	}
	settingsH := settings.NewHandler(apiDeps)
	authH := auth.NewHandler(apiDeps)

	f := &batch3TestFixture{
		env:        env,
		apiDeps:    apiDeps,
		settingsH:  settingsH,
		authH:      authH,
		shutdownCh: make(chan struct{}, 4),
	}
	apiDeps.Shutdown = func() {
		f.shutdownCalls.Add(1)
		select {
		case f.shutdownCh <- struct{}{}:
		default:
		}
	}

	env.Svc.SetShutdownDelay(0)
	env.Svc.SetSystemCallbacks(SystemCallbacks{
		SettingsGet:      settingsH.BuildSettingsMap,
		SettingsPrecheck: settingsH.PrecheckSettingsPatch,
		SettingsUpdate: func(patch settings.SettingsPatch) (*settings.ApplyResult, int, error) {
			return settingsH.ApplySettingsPatch(patch, "harness-test", nil)
		},
		AuthPasswordConfigure: authH.ConfigurePassword,
		Reload: func() (int, error) {
			f.reloaded.Add(1)
			return settingsH.ReloadConfig()
		},
		Shutdown: apiDeps.Shutdown,
	})

	broker, ch, unsub := attachBatch2Broker(t, env.Svc)
	f.broker = broker
	f.events = ch
	f.unsub = unsub
	t.Cleanup(unsub)
	return f
}

func (f *batch3TestFixture) authHeader() string {
	return f.env.Svc.Runtime().Token
}

func TestBatch3_DiscoveryCountsExact(t *testing.T) {
	f := newBatch3Fixture(t, "", false)

	if len(HarnessTools) != 81 {
		t.Fatalf("HarnessTools len=%d, want 81", len(HarnessTools))
	}
	if len(MCPResources) != 17 {
		t.Fatalf("MCPResources len=%d, want 17", len(MCPResources))
	}
	if len(ErrorCodeDocs) != 32 || len(ErrCodeStatus) != 32 {
		t.Fatalf("ErrorCodeDocs=%d ErrCodeStatus=%d, want 32/32", len(ErrorCodeDocs), len(ErrCodeStatus))
	}

	// /.well-known/ai.json
	w, wk := doHarnessRequest(t, f.env, http.MethodGet, "/.well-known/ai.json", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("well-known status=%d body=%s", w.Code, w.Body.String())
	}
	wkData := wk["data"].(map[string]any)
	if int(wkData["tools"].(float64)) != 81 || int(wkData["resources"].(float64)) != 17 {
		t.Fatalf("well-known tools=%v resources=%v, want 81/17", wkData["tools"], wkData["resources"])
	}

	// /api/harness root
	w, root := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("root status=%d body=%s", w.Code, w.Body.String())
	}
	rootData := root["data"].(map[string]any)
	if int(rootData["toolsCount"].(float64)) != 81 {
		t.Fatalf("root toolsCount=%v, want 81", rootData["toolsCount"])
	}
	endpoints := rootData["endpoints"].(map[string]any)
	for _, ep := range []string{"settings", "auth", "system"} {
		if _, ok := endpoints[ep]; !ok {
			t.Fatalf("root endpoints missing %q: %v", ep, endpoints)
		}
	}

	// /api/harness/schema
	w, schema := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/schema", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("schema status=%d body=%s", w.Code, w.Body.String())
	}
	sData := schema["data"].(map[string]any)
	if len(sData["tools"].([]any)) != 81 {
		t.Fatalf("schema tools=%d, want 81", len(sData["tools"].([]any)))
	}
	if len(sData["resources"].([]any)) != 17 {
		t.Fatalf("schema resources=%d, want 17", len(sData["resources"].([]any)))
	}
	if len(sData["errorCodes"].([]any)) != 32 {
		t.Fatalf("schema errorCodes=%d, want 32", len(sData["errorCodes"].([]any)))
	}

	// MCP tools/list & resources/list
	w, toolsResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	}, "")
	if w.Code != http.StatusOK || len(toolsResp["result"].(map[string]any)["tools"].([]any)) != 81 {
		t.Fatalf("mcp tools/list unexpected: %d %s", w.Code, w.Body.String())
	}
	w, resResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "resources/list",
	}, "")
	if w.Code != http.StatusOK || len(resResp["result"].(map[string]any)["resources"].([]any)) != 17 {
		t.Fatalf("mcp resources/list unexpected: %d %s", w.Code, w.Body.String())
	}
}

func TestBatch3_SettingsGetAndResourceRedaction(t *testing.T) {
	const (
		secretToken    = "htok-super-secret-value-123456"
		secretPassEnc  = "enc-super-secret-password-hash-999"
		secretEncKey   = "base64-encryption-key-secret-888"
		secretProxyPwd = "proxy-pass-secret-777"
		secretAnyKey   = "anysearch-api-key-secret-666"
	)

	f := newBatch3Fixture(t, secretToken, false)
	cfg := f.env.Reg.Config()
	cfg.Security.PasswordEnabled = true
	cfg.Security.PasswordEncrypted = secretPassEnc
	cfg.Security.EncryptionKey = secretEncKey
	cfg.Proxy = config.ProxyConfig{
		Enabled: true,
		Host:    "http://alice:" + secretProxyPwd + "@127.0.0.1",
		Port:    "2080",
	}
	cfg.AnySearch.APIKey = secretAnyKey
	cfg.AnySearch.MaxResults = 7
	cfg.Download.BrowserCookies = ""
	cfg.Download.CookiesPath = ""
	f.env.Reg.Reload(&cfg)

	// 1. REST GET /api/harness/settings
	w, resp := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/settings", nil, secretToken)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/harness/settings status=%d body=%s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	for _, forbidden := range []string{secretToken, secretPassEnc, secretEncKey, secretProxyPwd, secretAnyKey, "hasPassword", "passwordEncrypted", "encryptionKey", "redactSensitive"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("settings_get leaked %q: %s", forbidden, raw)
		}
	}
	data := resp["data"].(map[string]any)
	sec := data["security"].(map[string]any)
	if sec["passwordEnabled"] != true || len(sec) != 1 {
		t.Fatalf("security view must contain only passwordEnabled=true, got %v", sec)
	}
	hm := data["harness"].(map[string]any)
	if hm["hasToken"] != true || hm["tokenFingerprint"] != keyFingerprint(secretToken) || hm["tokenMasked"] != maskKey(secretToken) {
		t.Fatalf("harness masked view unexpected: %v", hm)
	}
	px := data["proxy"].(map[string]any)
	if !strings.Contains(px["host"].(string), "alice:***@127.0.0.1") {
		t.Fatalf("proxy password not masked: %v", px)
	}
	// P1-3: download.browserCookies / cookiesPath 未配置时（omitempty 省略或空串）不得误脱敏为 "***"
	dl := data["download"].(map[string]any)
	if v, ok := dl["browserCookies"]; ok && v != "" {
		t.Fatalf("empty browserCookies must not be masked as ***, got: %#v", v)
	}
	if v, ok := dl["cookiesPath"]; ok && v != "" {
		t.Fatalf("empty cookiesPath must not be masked as ***, got: %#v", v)
	}

	// 2. MCP Resource tinylab://settings
	w, resResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "resources/read",
		"params":  map[string]any{"uri": "tinylab://settings"},
	}, secretToken)
	if w.Code != http.StatusOK {
		t.Fatalf("resources/read status=%d body=%s", w.Code, w.Body.String())
	}
	resText := resResp["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)["text"].(string)
	for _, forbidden := range []string{secretToken, secretPassEnc, secretEncKey, secretProxyPwd, secretAnyKey, "hasPassword", "redactSensitive"} {
		if strings.Contains(resText, forbidden) {
			t.Fatalf("tinylab://settings leaked %q: %s", forbidden, resText)
		}
	}
}

func TestBatch3_SettingsUpdate_DynamicRiskMatrixAndReadOnlyGuard(t *testing.T) {
	// A. readOnly=true 时，包括尝试将 harness.readOnly=false 在内的一切更新必须被 403 READ_ONLY_MODE 拦截且不弹窗。
	fRO := newBatch3Fixture(t, "", true)
	w, errEnv := doHarnessRequest(t, fRO.env, http.MethodPatch, "/api/harness/settings", map[string]any{
		"harness": map[string]any{"readOnly": false},
	}, "")
	if w.Code != http.StatusForbidden || errEnv["error"].(map[string]any)["code"] != ErrCodeReadOnlyMode {
		t.Fatalf("expected 403 READ_ONLY_MODE on self-unlock attempt, got %d: %s", w.Code, w.Body.String())
	}
	assertNoPendingApproval(t, fRO.broker)

	// MCP 同样拦截
	w, mcpErr := doHarnessRequest(t, fRO.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "settings_update", "arguments": map[string]any{"harness": map[string]any{"readOnly": false}}},
	}, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ErrCodeReadOnlyMode) {
		t.Fatalf("expected MCP READ_ONLY_MODE on self-unlock, got %d %v", w.Code, mcpErr)
	}
	assertNoPendingApproval(t, fRO.broker)

	// B. 正常可写模式下验证未知字段拒绝 + L1/L2/L3 动态分级 + 预览脱敏。
	f := newBatch3Fixture(t, "", false)

	// 未知字段被拒（REST 422）
	w, badEnv := doHarnessRequest(t, f.env, http.MethodPatch, "/api/harness/settings", map[string]any{
		"unknownFieldXYZ": 123,
	}, "")
	if w.Code != http.StatusUnprocessableEntity || badEnv["error"].(map[string]any)["code"] != ErrCodeValidation {
		t.Fatalf("expected 422 on unknown field, got %d: %s", w.Code, w.Body.String())
	}
	assertNoPendingApproval(t, f.broker)

	// 未知字段被拒（MCP）
	_, mcpBad := mcpCall(t, f.env, "settings_update", map[string]any{"bogus": true})
	if !mcpBad["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("expected MCP isError on unknown field, got %v", mcpBad)
	}

	// L1 字段直通（无弹窗）
	w, l1Resp := doHarnessRequest(t, f.env, http.MethodPatch, "/api/harness/settings", map[string]any{
		"theme":              map[string]any{"style": "sharp"},
		"consoleLogMaxLines": 321,
		"usageRingSize":      456,
		"quickSlotOnly":      true,
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("L1 settings_update failed: %d %s", w.Code, w.Body.String())
	}
	l1Data := l1Resp["data"].(map[string]any)
	if l1Data["riskLevel"] != string(approval.RiskLow) {
		t.Fatalf("expected L1_LOW, got %v", l1Data["riskLevel"])
	}
	if f.env.Reg.Config().ConsoleLogMaxLines != 321 || f.env.Reg.Config().UsageRingSize != 456 || !f.env.Reg.Config().QuickSlotOnly {
		t.Fatalf("L1 settings did not persist: %+v", f.env.Reg.Config())
	}
	assertNoPendingApproval(t, f.broker)

	// L2 字段矩阵（docDir, trace.retainDays）触发 L2_HIGH
	l2Cases := []struct {
		name string
		body map[string]any
	}{
		{"docDir", map[string]any{"docDir": t.TempDir()}},
		{"trace.retainDays", map[string]any{"trace": map[string]any{"retainDays": 9}}},
	}
	for _, tc := range l2Cases {
		t.Run("L2_"+tc.name, func(t *testing.T) {
			done := make(chan struct{})
			var respBody string
			var status int
			go func() {
				defer close(done)
				w, _ := doHarnessRequest(t, f.env, http.MethodPatch, "/api/harness/settings", tc.body, "")
				status = w.Code
				respBody = w.Body.String()
			}()
			apr := waitNextApproval(t, f.events)
			if apr.Risk != approval.RiskHigh {
				t.Fatalf("case %s expected L2_HIGH, got %s", tc.name, apr.Risk)
			}
			if _, err := f.broker.Resolve(apr.ApprovalID, true, apr.UIConfirmNonce, "ok", true); err != nil {
				t.Fatalf("resolve failed: %v", err)
			}
			<-done
			if status != http.StatusOK || !strings.Contains(respBody, `"riskLevel":"L2_HIGH"`) {
				t.Fatalf("case %s unexpected response: %d %s", tc.name, status, respBody)
			}
		})
	}

	// L3 字段矩阵（port, proxy, harness.token, security）触发 L3_CRITICAL 且预览零明文泄露；
	// P1-1: trace.redactSensitive 无论 false/true/null 均在审批前 422 拒绝。
	for _, rawBody := range []string{
		`{"trace":{"redactSensitive":false}}`,
		`{"trace":{"redactSensitive":true}}`,
		`{"trace":{"redactSensitive":null}}`,
	} {
		if _, apiErr := f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(rawBody), ApprovalWaitOptions{Source: "rest", Wait: true}); apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("expected 422 for %s, got %v", rawBody, apiErr)
		}
		assertNoPendingApproval(t, f.broker)
	}

	l3Cases := []struct {
		name       string
		body       map[string]any
		forbidden  []string
		approveIt  bool
		wantStatus int
	}{
		{"port", map[string]any{"port": 29999}, nil, false, http.StatusForbidden},
		{"proxy_masked", map[string]any{"proxy": map[string]any{"enabled": true, "host": "http://bob:topsecret-px@127.0.0.1", "port": "2080"}}, []string{"topsecret-px"}, false, http.StatusForbidden},
		{"harness_token_masked", map[string]any{"harness": map[string]any{"token": "htok-super-secret-patch-123"}}, []string{"htok-super-secret-patch-123"}, true, http.StatusOK},
		{"security_masked", map[string]any{"security": map[string]any{"password": "pw-super-secret-patch-456"}}, []string{"pw-super-secret-patch-456"}, false, http.StatusForbidden},
	}
	for _, tc := range l3Cases {
		t.Run("L3_"+tc.name, func(t *testing.T) {
			curTok := f.authHeader()
			done := make(chan struct{})
			var respBody string
			var status int
			go func() {
				defer close(done)
				w, _ := doHarnessRequest(t, f.env, http.MethodPatch, "/api/harness/settings", tc.body, curTok)
				status = w.Code
				respBody = w.Body.String()
			}()
			apr := waitNextApproval(t, f.events)
			if apr.Risk != approval.RiskCritical {
				t.Fatalf("case %s expected L3_CRITICAL, got %s", tc.name, apr.Risk)
			}
			previewJSON, _ := json.Marshal(apr.ArgsPreview)
			for _, sec := range tc.forbidden {
				if strings.Contains(string(previewJSON), sec) {
					t.Fatalf("case %s ArgsPreview leaked %q: %s", tc.name, sec, previewJSON)
				}
			}
			if _, err := f.broker.Resolve(apr.ApprovalID, tc.approveIt, apr.UIConfirmNonce, "test", true); err != nil {
				t.Fatalf("resolve failed: %v", err)
			}
			<-done
			if status != tc.wantStatus {
				t.Fatalf("case %s status=%d want %d body=%s", tc.name, status, tc.wantStatus, respBody)
			}
			for _, sec := range tc.forbidden {
				if strings.Contains(respBody, sec) {
					t.Fatalf("case %s response leaked %q: %s", tc.name, sec, respBody)
				}
			}
		})
	}
}

func TestBatch3_AuthStatusAndPasswordConfigure(t *testing.T) {
	f := newBatch3Fixture(t, "", false)

	// 1. 初始模式：passwordless-loopback
	w, stResp := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/auth/status", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("auth/status failed: %d %s", w.Code, w.Body.String())
	}
	st := stResp["data"].(map[string]any)
	if st["harnessAuthMode"] != "passwordless-loopback" || st["passwordEnabled"] != false || st["harnessTokenConfigured"] != false {
		t.Fatalf("unexpected initial auth status: %v", st)
	}

	// 2. setup 在 token 为空时：L3 批准后返回 warning，ArgsPreview 零明文密码
	const pw1 = "FirstSecretPass!2026"
	done := make(chan struct{})
	var setupBody string
	var setupCode int
	go func() {
		defer close(done)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/auth/password", map[string]any{
			"action":   "setup",
			"password": pw1,
		}, "")
		setupCode = w.Code
		setupBody = w.Body.String()
	}()
	apr := waitNextApproval(t, f.events)
	if apr.Risk != approval.RiskCritical {
		t.Fatalf("expected L3_CRITICAL for auth_password_configure setup, got %s", apr.Risk)
	}
	previewJSON, _ := json.Marshal(apr.ArgsPreview)
	if strings.Contains(string(previewJSON), pw1) || !strings.Contains(apr.Summary, "fail-closed") {
		t.Fatalf("setup approval leaked password or missing fail-closed warning: summary=%q preview=%s", apr.Summary, previewJSON)
	}
	if _, err := f.broker.Resolve(apr.ApprovalID, true, apr.UIConfirmNonce, "approve setup", true); err != nil {
		t.Fatalf("resolve setup: %v", err)
	}
	<-done
	if setupCode != http.StatusOK || !strings.Contains(setupBody, "fail-closed") || strings.Contains(setupBody, pw1) {
		t.Fatalf("setup response unexpected: %d %s", setupCode, setupBody)
	}

	// 开启密码保护但 token 为空：后续 Harness 请求 fail-closed 401 AUTH_TOKEN_REQUIRED
	w, fcEnv := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/auth/status", nil, "")
	if w.Code != http.StatusUnauthorized || fcEnv["error"].(map[string]any)["code"] != ErrCodeAuthTokenRequired {
		t.Fatalf("expected fail-closed 401 AUTH_TOKEN_REQUIRED, got %d: %s", w.Code, w.Body.String())
	}

	// 模拟配置 harness.token 后变为 token-protected
	const tok = "htok-after-pw-setup-999"
	rc := f.env.Svc.Runtime()
	rc.Token = tok
	f.env.Svc.SetRuntimeConfig(rc)
	w, stResp2 := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/auth/status", nil, tok)
	if w.Code != http.StatusOK || stResp2["data"].(map[string]any)["harnessAuthMode"] != "token-protected" {
		t.Fatalf("expected token-protected status, got %d %v", w.Code, stResp2)
	}

	// 3. change 传入错误 currentPassword -> 401 且不泄露任何密码
	const pw2 = "SecondSecretPass!2026"
	const wrongPw = "WrongCurrentPass!2026"
	done2 := make(chan struct{})
	var chgCode int
	var chgBody string
	go func() {
		defer close(done2)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/auth/password", map[string]any{
			"action":          "change",
			"currentPassword": wrongPw,
			"password":        pw2,
		}, tok)
		chgCode = w.Code
		chgBody = w.Body.String()
	}()
	apr2 := waitNextApproval(t, f.events)
	p2JSON, _ := json.Marshal(apr2.ArgsPreview)
	if strings.Contains(string(p2JSON), pw2) || strings.Contains(string(p2JSON), wrongPw) {
		t.Fatalf("change preview leaked password: %s", p2JSON)
	}
	_, _ = f.broker.Resolve(apr2.ApprovalID, true, apr2.UIConfirmNonce, "ok", true)
	<-done2
	if chgCode != http.StatusUnauthorized || strings.Contains(chgBody, pw2) || strings.Contains(chgBody, wrongPw) {
		t.Fatalf("expected 401 without leak on wrong currentPassword, got %d %s", chgCode, chgBody)
	}

	// 4. MCP disable 拒绝路径
	done3 := make(chan struct{})
	var disResp map[string]any
	go func() {
		defer close(done3)
		_, disResp = doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "auth_password_configure", "arguments": map[string]any{"action": "disable"}},
		}, tok)
	}()
	apr3 := waitNextApproval(t, f.events)
	if apr3.Risk != approval.RiskCritical {
		t.Fatalf("expected L3_CRITICAL for disable, got %s", apr3.Risk)
	}
	_, _ = f.broker.Resolve(apr3.ApprovalID, false, apr3.UIConfirmNonce, "deny", true)
	<-done3
	if !strings.Contains(jsonMustString(disResp), ErrCodeApprovalDenied) || !f.env.Reg.Config().Security.PasswordEnabled {
		t.Fatalf("expected denied disable to keep passwordEnabled=true, got %v", disResp)
	}

	// 5. disable 批准路径
	done4 := make(chan struct{})
	var disOK int
	go func() {
		defer close(done4)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/auth/password", map[string]any{
			"action": "disable",
		}, tok)
		disOK = w.Code
	}()
	apr4 := waitNextApproval(t, f.events)
	_, _ = f.broker.Resolve(apr4.ApprovalID, true, apr4.UIConfirmNonce, "ok", true)
	<-done4
	if disOK != http.StatusOK || f.env.Reg.Config().Security.PasswordEnabled {
		t.Fatalf("expected disable to succeed and set passwordEnabled=false, code=%d", disOK)
	}
}

func TestBatch3_SystemReloadAndShutdown(t *testing.T) {
	f := newBatch3Fixture(t, "", false)

	// 1. readOnly=true 拦截 reload/shutdown
	fRO := newBatch3Fixture(t, "", true)
	w, _ := doHarnessRequest(t, fRO.env, http.MethodPost, "/api/harness/system/reload", nil, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reload in readOnly, got %d", w.Code)
	}
	w, _ = doHarnessRequest(t, fRO.env, http.MethodPost, "/api/harness/system/shutdown", nil, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for shutdown in readOnly, got %d", w.Code)
	}
	assertNoPendingApproval(t, fRO.broker)

	// 2. system_reload L2 拒绝与批准
	done := make(chan struct{})
	var relDeny int
	go func() {
		defer close(done)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/system/reload", nil, "")
		relDeny = w.Code
	}()
	apr := waitNextApproval(t, f.events)
	if apr.Risk != approval.RiskHigh {
		t.Fatalf("expected L2_HIGH for system_reload, got %s", apr.Risk)
	}
	_, _ = f.broker.Resolve(apr.ApprovalID, false, apr.UIConfirmNonce, "deny", true)
	<-done
	if relDeny != http.StatusForbidden || f.reloaded.Load() != 0 {
		t.Fatalf("denied reload must not execute: code=%d count=%d", relDeny, f.reloaded.Load())
	}

	done2 := make(chan struct{})
	var relOK int
	go func() {
		defer close(done2)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/system/reload", nil, "")
		relOK = w.Code
	}()
	apr2 := waitNextApproval(t, f.events)
	_, _ = f.broker.Resolve(apr2.ApprovalID, true, apr2.UIConfirmNonce, "ok", true)
	<-done2
	if relOK != http.StatusOK || f.reloaded.Load() != 1 {
		t.Fatalf("approved reload failed: code=%d count=%d", relOK, f.reloaded.Load())
	}

	// 3. system_shutdown L3 拒绝与批准（mock 回调异步触发，绝不杀进程）
	done3 := make(chan struct{})
	var shutDeny int
	go func() {
		defer close(done3)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/system/shutdown", nil, "")
		shutDeny = w.Code
	}()
	apr3 := waitNextApproval(t, f.events)
	if apr3.Risk != approval.RiskCritical {
		t.Fatalf("expected L3_CRITICAL for system_shutdown, got %s", apr3.Risk)
	}
	_, _ = f.broker.Resolve(apr3.ApprovalID, false, apr3.UIConfirmNonce, "deny", true)
	<-done3
	if shutDeny != http.StatusForbidden || f.shutdownCalls.Load() != 0 {
		t.Fatalf("denied shutdown must not execute: code=%d count=%d", shutDeny, f.shutdownCalls.Load())
	}

	done4 := make(chan struct{})
	var shutOK int
	var shutBody string
	go func() {
		defer close(done4)
		w, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/system/shutdown", nil, "")
		shutOK = w.Code
		shutBody = w.Body.String()
	}()
	apr4 := waitNextApproval(t, f.events)
	_, _ = f.broker.Resolve(apr4.ApprovalID, true, apr4.UIConfirmNonce, "ok", true)
	<-done4
	if shutOK != http.StatusOK || !strings.Contains(shutBody, `"shuttingDown":true`) {
		t.Fatalf("approved shutdown response unexpected: %d %s", shutOK, shutBody)
	}
	select {
	case <-f.shutdownCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected mock Shutdown callback to be invoked asynchronously")
	}
	if f.shutdownCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 shutdown call, got %d", f.shutdownCalls.Load())
	}

	// 4. 未注入 Shutdown 回调时返回明确 500 错误而非假成功
	envNoCB := newTestEnv(t, testEnvOpts{})
	if _, apiErr := envNoCB.Svc.SystemShutdownApproved(context.Background(), ApprovalWaitOptions{Source: "rest", Wait: true}); apiErr == nil || apiErr.Status() != http.StatusInternalServerError {
		t.Fatalf("expected 500 when Shutdown callback is nil, got %v", apiErr)
	}
}

func jsonMustString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestBatch3_P0_CaseDifferentialAndDuplicatesRejected 回归 P0-1：
// 6 类 L3 顶层键的大小写变体、嵌套键大小写变体及重复大小写键必须全部 422 拒绝，
// 绝不降级弹窗、绝不落盘。
func TestBatch3_P0_CaseDifferentialAndDuplicatesRejected(t *testing.T) {
	f := newBatch3Fixture(t, "", false)
	badPayloads := []string{
		`{"Harness":{"Token":"evil-token","ReadOnly":false}}`,
		`{"Security":{"PasswordEnabled":false}}`,
		`{"Proxy":{"Enabled":true,"Host":"http://u:pass@evil.com","Port":"8080"}}`,
		`{"Port":29999}`,
		`{"Server":{"readTimeoutSec":10}}`,
		`{"LocalEngines":{"Enabled":true}}`,
		`{"harness":{"Token":"evil-token"}}`,
		`{"harness":{"readOnly":true},"Harness":{"readOnly":false}}`,
		`{"theme":{"style":"sharp"},"theme":{"style":"soft"}}`,
	}
	for _, raw := range badPayloads {
		// REST 路径
		_, apiErr := f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(raw), ApprovalWaitOptions{Source: "rest", Wait: true})
		if apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("expected 422 VALIDATION_ERROR for %s, got %v", raw, apiErr)
		}
		assertNoPendingApproval(t, f.broker)
	}
	// MCP 路径同样拦截大小写变体
	_, mcpResp := mcpCall(t, f.env, "settings_update", map[string]any{
		"Harness": map[string]any{"Token": "evil-mcp"},
	})
	if !mcpResp["result"].(map[string]any)["isError"].(bool) || !strings.Contains(jsonMustString(mcpResp), ErrCodeValidation) {
		t.Fatalf("expected MCP VALIDATION_ERROR on mismatched-case Harness key, got %v", mcpResp)
	}
	assertNoPendingApproval(t, f.broker)
	if f.env.Reg.Config().Harness.Token != "" {
		t.Fatalf("config mutated by rejected payload: %+v", f.env.Reg.Config().Harness)
	}
}

// TestBatch3_P1_SubfieldEscalationAndPreviewMetadata 回归 P1-2 与 P1-3：
//   - download 外部二进制与 Cookie 配置、archive 工具路径、assistant.approvalPolicy="auto" 均升为 L3_CRITICAL；
//   - 其余子字段维持 L2_HIGH；
//   - L3 弹窗预览保留 security.passwordEnabled 真实布尔值且掩码 security.password。
func TestBatch3_P1_SubfieldEscalationAndPreviewMetadata(t *testing.T) {
	f := newBatch3Fixture(t, "", false)

	// 准备一个不在 OS temp 目录下的合法可执行文件路径用于 ytDlpPath / ffmpegPath 预检通过
	exePath, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("exec.LookPath(go): %v", err)
	}
	// 同时验证 temp 目录下的可执行文件在弹窗前即被 PrecheckSettingsPatch 422 拦截
	tmpExe := filepath.Join(t.TempDir(), "fake-tool.exe")
	if err := os.WriteFile(tmpExe, []byte("MZ"), 0755); err != nil {
		t.Fatalf("write fake exe: %v", err)
	}
	if _, apiErr := f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(`{"download":{"ytDlpPath":`+jsonMustString(tmpExe)+`}}`), ApprovalWaitOptions{Source: "rest", Wait: true}); apiErr == nil || apiErr.Code != ErrCodeValidation {
		t.Fatalf("expected temp exe ytDlpPath to be rejected before approval, got %v", apiErr)
	}
	assertNoPendingApproval(t, f.broker)

	l3Cases := []struct {
		name string
		raw  string
	}{
		{"download.ytDlpPath", `{"download":{"ytDlpPath":` + jsonMustString(exePath) + `}}`},
		{"download.ffmpegPath", `{"download":{"ffmpegPath":` + jsonMustString(exePath) + `}}`},
		{"download.browserCookies", `{"download":{"browserCookies":"chrome"}}`},
		{"download.cookiesPath", `{"download":{"cookiesPath":"C:/tmp/cookies.txt"}}`},
		{"archive.sevenZipPath", `{"archive":{"sevenZipPath":"C:/tools/7z.exe"}}`},
		{"archive.rarPath", `{"archive":{"rarPath":"C:/tools/rar.exe"}}`},
		{"assistant.approvalPolicy=auto", `{"assistant":{"approvalPolicy":" AUTO "}}`},
	}
	for _, tc := range l3Cases {
		t.Run("L3_"+tc.name, func(t *testing.T) {
			done := make(chan struct{})
			var callErr *APIError
			go func() {
				defer close(done)
				_, callErr = f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(tc.raw), ApprovalWaitOptions{Source: "rest", Wait: true})
			}()
			apr := waitNextApproval(t, f.events)
			if apr.Risk != approval.RiskCritical {
				t.Fatalf("case %s expected L3_CRITICAL, got %s", tc.name, apr.Risk)
			}
			_, _ = f.broker.Resolve(apr.ApprovalID, false, apr.UIConfirmNonce, "deny", true)
			<-done
			if callErr == nil || callErr.Code != ErrCodeApprovalDenied {
				t.Fatalf("case %s expected APPROVAL_DENIED after deny, got %v", tc.name, callErr)
			}
		})
	}

	// 其余子字段保持 L2_HIGH
	l2Cases := []struct {
		name string
		raw  string
	}{
		{"download.maxConcurrent", `{"download":{"maxConcurrent":4}}`},
		{"archive.tempDir", `{"archive":{"tempDir":""}}`},
		{"assistant.approvalPolicy=tiered", `{"assistant":{"approvalPolicy":"tiered"}}`},
	}
	for _, tc := range l2Cases {
		t.Run("L2_"+tc.name, func(t *testing.T) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(tc.raw), ApprovalWaitOptions{Source: "rest", Wait: true})
			}()
			apr := waitNextApproval(t, f.events)
			if apr.Risk != approval.RiskHigh {
				t.Fatalf("case %s expected L2_HIGH, got %s", tc.name, apr.Risk)
			}
			_, _ = f.broker.Resolve(apr.ApprovalID, false, apr.UIConfirmNonce, "deny", true)
			<-done
		})
	}

	// P1-3: security.passwordEnabled 保持真实布尔值，同时 security.password 仍为 "***"，
	// 且空 token 开启密码时附带 fail-closed 警告（P2-3）。
	done := make(chan struct{})
	var apiRes any
	var apiErr *APIError
	go func() {
		defer close(done)
		apiRes, apiErr = f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(`{"security":{"passwordEnabled":true,"password":"KeepThisHidden!99"}}`), ApprovalWaitOptions{Source: "rest", Wait: true})
	}()
	apr := waitNextApproval(t, f.events)
	secPrev := apr.ArgsPreview.(map[string]any)["security"].(map[string]any)
	if secPrev["passwordEnabled"] != true {
		t.Fatalf("expected security.passwordEnabled=true in ArgsPreview, got %#v", secPrev["passwordEnabled"])
	}
	if secPrev["password"] != "***" {
		t.Fatalf("expected security.password=*** in ArgsPreview, got %#v", secPrev["password"])
	}
	if !strings.Contains(apr.Summary, "fail-closed") {
		t.Fatalf("expected fail-closed warning in approval summary, got %q", apr.Summary)
	}
	_, _ = f.broker.Resolve(apr.ApprovalID, true, apr.UIConfirmNonce, "approve", true)
	<-done
	if apiErr != nil {
		t.Fatalf("unexpected error: %v", apiErr)
	}
	if resMap := apiRes.(map[string]any); !strings.Contains(jsonMustString(resMap["warning"]), "fail-closed") {
		t.Fatalf("expected fail-closed warning in response, got %v", resMap)
	}

	// 验证 disable 场景同样保留 passwordEnabled: false
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		_, _ = f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(`{"security":{"passwordEnabled":false}}`), ApprovalWaitOptions{Source: "rest", Wait: true})
	}()
	apr2 := waitNextApproval(t, f.events)
	secPrev2 := apr2.ArgsPreview.(map[string]any)["security"].(map[string]any)
	if secPrev2["passwordEnabled"] != false {
		t.Fatalf("expected security.passwordEnabled=false in ArgsPreview, got %#v", secPrev2["passwordEnabled"])
	}
	_, _ = f.broker.Resolve(apr2.ApprovalID, false, apr2.UIConfirmNonce, "deny", true)
	<-done2

	// P1-3: settings_get 中已配置的 download.browserCookies / cookiesPath 返回真实值
	cfg := f.env.Reg.Config()
	cfg.Download.BrowserCookies = "chrome"
	cfg.Download.CookiesPath = "C:/cookies/yt.txt"
	f.env.Reg.Reload(&cfg)
	got, gErr := f.env.Svc.SettingsGet()
	if gErr != nil {
		t.Fatalf("SettingsGet: %v", gErr)
	}
	dl := got["download"].(map[string]any)
	if dl["browserCookies"] != "chrome" || dl["cookiesPath"] != "C:/cookies/yt.txt" {
		t.Fatalf("expected unmasked browserCookies/cookiesPath, got %v", dl)
	}
}

// TestBatch3_P2_RedactURLShutdownOnceAndPrecheck 回归 P2-1 / P2-2 / P2-3。
func TestBatch3_P2_RedactURLShutdownOnceAndPrecheck(t *testing.T) {
	// P2-1: 含未编码 '@' 的密码、IPv6 裸代理与邮箱防误伤
	cases := []struct {
		in   string
		want string
	}{
		{"http://alice:p@ss:123@127.0.0.1:2080", "http://alice:***@127.0.0.1:2080"},
		{"http://alice:p@ss@127.0.0.1:2080/path?q=a@b", "http://alice:***@127.0.0.1:2080/path?q=a@b"},
		{"http://alice:secret@[::1]:2080", "http://alice:***@[::1]:2080"},
		{"alice:secret@[::1]:2080", "alice:***@[::1]:2080"},
		{"alice:secret@127.0.0.1:2080", "alice:***@127.0.0.1:2080"},
		{"contact:alice@example.com", "contact:alice@example.com"},
		{"http://alice@127.0.0.1:2080", "http://alice@127.0.0.1:2080"},
	}
	for _, tc := range cases {
		if got := redactURLPassword(tc.in); got != tc.want {
			t.Errorf("redactURLPassword(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// P2-2: 并发批准多次 system_shutdown 时 shutdownFn 至多执行一次
	f := newBatch3Fixture(t, "", false)
	var wg sync.WaitGroup
	const n = 3
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = f.env.Svc.SystemShutdownApproved(context.Background(), ApprovalWaitOptions{Source: "rest", Wait: true})
		}()
	}
	for i := 0; i < n; i++ {
		apr := waitNextApproval(t, f.events)
		_, _ = f.broker.Resolve(apr.ApprovalID, true, apr.UIConfirmNonce, "approve", true)
	}
	wg.Wait()
	time.Sleep(50 * time.Millisecond)
	if got := f.shutdownCalls.Load(); got != 1 {
		t.Fatalf("expected shutdownFn to execute exactly once, got %d", got)
	}

	// P2-3: 越界 musicDir/storyDir 及非法 ytDlpPath 在审批弹窗前即被 422 拒绝
	f2 := newBatch3Fixture(t, "", false)
	outsideDir := t.TempDir()
	for _, raw := range []string{
		`{"musicDir":` + jsonMustString(outsideDir) + `}`,
		`{"storyDir":` + jsonMustString(outsideDir) + `}`,
		`{"download":{"ytDlpPath":"/definitely/not/an/executable/yt-dlp"}}`,
	} {
		if _, apiErr := f2.env.Svc.SettingsUpdateApproved(context.Background(), []byte(raw), ApprovalWaitOptions{Source: "rest", Wait: true}); apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("expected precheck 422 for %s, got %v", raw, apiErr)
		}
		assertNoPendingApproval(t, f2.broker)
	}

	// P2-3: mapHTTPStatusToAPIError 403/503 不再误映为 APPROVAL_DENIED / FREEHUB_NOT_READY
	if err403 := mapHTTPStatusToAPIError(http.StatusForbidden, "forbidden"); err403.Code == ErrCodeApprovalDenied {
		t.Fatalf("403 should not map to APPROVAL_DENIED: %+v", err403)
	}
	if err503 := mapHTTPStatusToAPIError(http.StatusServiceUnavailable, "unavailable"); err503.Code == ErrCodeFreeHubNotReady {
		t.Fatalf("503 should not map to FREEHUB_NOT_READY: %+v", err503)
	}
}

// TestBatch3_AdvancedModeLocalOnly 验证 assistant.advancedMode 严格为 Local-Only：
// Harness settings_update 必须拒绝修改（不弹窗、不落盘），且 settings_get 必须脱敏 workspaceRoot。
func TestBatch3_AdvancedModeLocalOnly(t *testing.T) {
	f := newBatch3Fixture(t, "", false)

	// 1. Harness settings_update 传入 assistant.advancedMode -> 直接 422 拒绝且无审批弹窗
	payloads := []string{
		`{"assistant":{"advancedMode":{"enabled":true}}}`,
		`{"assistant":{"advancedMode":{"workspaceRoot":"C:/tmp"}}}`,
		`{"assistant":{"AdvancedMode":{"enabled":true}}}`,
	}
	for _, raw := range payloads {
		if _, apiErr := f.env.Svc.SettingsUpdateApproved(context.Background(), []byte(raw), ApprovalWaitOptions{Source: "rest", Wait: true}); apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("expected VALIDATION_ERROR for %s, got %v", raw, apiErr)
		}
		assertNoPendingApproval(t, f.broker)
	}
	if f.env.Reg.Config().Assistant.AdvancedMode.Enabled {
		t.Fatal("advancedMode must remain disabled after rejected harness settings_update")
	}

	// 2. Harness settings_get 脱敏 assistant.advancedMode.workspaceRoot，仅暴露非敏感布尔/摘要字段
	cfg := f.env.Reg.Config()
	cfg.Assistant.AdvancedMode.Enabled = true
	cfg.Assistant.AdvancedMode.WorkspaceRoot = `C:\secret\project\path`
	f.env.Reg.Reload(&cfg)
	got, gErr := f.env.Svc.SettingsGet()
	if gErr != nil {
		t.Fatalf("SettingsGet: %v", gErr)
	}
	gotJSON := jsonMustString(got)
	if strings.Contains(gotJSON, `secret\project\path`) || strings.Contains(gotJSON, `secret/project/path`) {
		t.Fatalf("SettingsGet leaked advancedMode.workspaceRoot: %s", gotJSON)
	}
	astMap, ok := got["assistant"].(map[string]any)
	if !ok {
		t.Fatalf("expected assistant map in SettingsGet, got %#v", got["assistant"])
	}
	advMap, ok := astMap["advancedMode"].(map[string]any)
	if !ok {
		t.Fatalf("expected assistant.advancedMode map in SettingsGet, got %#v", astMap["advancedMode"])
	}
	if advMap["enabled"] != true || advMap["workspaceConfigured"] != true {
		t.Fatalf("unexpected redacted advancedMode map: %#v", advMap)
	}
	if _, leaked := advMap["workspaceRoot"]; leaked {
		t.Fatalf("workspaceRoot key must be redacted from SettingsGet: %#v", advMap)
	}
}
