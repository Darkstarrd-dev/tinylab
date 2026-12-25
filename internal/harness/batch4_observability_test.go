package harness

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/console_logs"
	apimonitor "github.com/tinylab/tinylab/internal/api/monitor"
	apitrace "github.com/tinylab/tinylab/internal/api/trace"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/usage"
)

type batch4Fixture struct {
	env           *testEnv
	broker        *approval.Broker
	logger        *console.Logger
	tracesDir     string
	stateSavedCnt atomic.Int32
}

func newBatch4Fixture(t *testing.T, readOnly bool) *batch4Fixture {
	t.Helper()
	p2 := config.Provider{
		ID:       "prov-second",
		Name:     "Second Provider",
		Prefix:   "sp",
		BaseURL:  "https://api.second.example/v1",
		APIType:  "openai",
		IsActive: true,
		Keys: []config.Key{
			{ID: "k-s1", Name: "Key S1", Key: "sk-second-provider-secret-9999", IsActive: true, Priority: 1},
		},
		Models: []config.ModelDef{
			{ID: "gpt-4o", QuotaType: "limited"},
			{ID: "claude-3-5", QuotaType: "limited"},
		},
	}
	env := newTestEnv(t, testEnvOpts{
		WithRealProxy: true,
		Providers:     []config.Provider{defaultTestProvider(), p2},
		ReadOnly:      readOnly,
	})
	tracesDir := t.TempDir()
	env.Real.SetRequestLogDir(tracesDir)
	env.Real.SetLogRequestsProvider(func() bool { return true })

	logger := console.New(600)
	f := &batch4Fixture{
		env:       env,
		broker:    approval.NewBroker(approval.BrokerOptions{Timeout: 5 * time.Second}),
		logger:    logger,
		tracesDir: tracesDir,
	}
	apiDeps := &apibase.Deps{
		Reg:          env.Reg,
		Selector:     env.Sel,
		ComboRes:     env.Combo,
		Usage:        env.Usage,
		QuotaTracker: env.Quota,
		Logger:       logger,
		ProxyHandler: env.Real,
		StateSaveFn: func() {
			f.stateSavedCnt.Add(1)
		},
	}
	monH := apimonitor.NewHandler(apiDeps)
	trH := apitrace.NewHandler(apiDeps)
	logH := console_logs.NewHandler(apiDeps)

	env.Svc.SetApprovalBroker(f.broker)
	env.Svc.SetObservabilityCallbacks(ObservabilityCallbacks{
		ClearUsage:       monH.ClearUsage,
		ResetQuota:       monH.ResetQuota,
		ClearTraces:      trH.ClearTraces,
		ConsoleLogsList:  logH.GetLines,
		ConsoleLogsClear: logH.ClearLogs,
	})
	return f
}

func (f *batch4Fixture) startAutoResolver(t *testing.T, approve bool, reason string) (chan approval.UIRequest, func()) {
	t.Helper()
	sub, unsub := f.broker.Subscribe()
	seen := make(chan approval.UIRequest, 8)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			case ev, ok := <-sub:
				if !ok {
					return
				}
				if ev.Type != "approval-required" || ev.Request == nil {
					continue
				}
				reqCopy := *ev.Request
				select {
				case seen <- reqCopy:
				default:
				}
				resolved, err := f.broker.Resolve(reqCopy.ApprovalID, approve, reqCopy.UIConfirmNonce, reason, true)
				if err != nil {
					t.Errorf("broker.Resolve(%s) failed: %v", reqCopy.ApprovalID, err)
				} else if resolved != nil && reqCopy.UIConfirmNonce != "" && strings.Contains(resolved.DecisionReason, reqCopy.UIConfirmNonce) {
					t.Errorf("DecisionReason must never contain UIConfirmNonce")
				}
			}
		}
	}()
	return seen, func() {
		close(done)
		unsub()
		wg.Wait()
	}
}

func TestBatch4_DiscoveryCountsExact(t *testing.T) {
	f := newBatch4Fixture(t, false)

	if len(HarnessTools) != 77 {
		t.Fatalf("HarnessTools len=%d, want 77", len(HarnessTools))
	}
	if len(MCPResources) != 16 {
		t.Fatalf("MCPResources len=%d, want 16", len(MCPResources))
	}
	if len(ErrorCodeDocs) != 28 || len(ErrCodeStatus) != 28 {
		t.Fatalf("ErrorCodeDocs=%d ErrCodeStatus=%d, want 28/28", len(ErrorCodeDocs), len(ErrCodeStatus))
	}

	// 1. /.well-known/ai.json
	w, wk := doHarnessRequest(t, f.env, http.MethodGet, "/.well-known/ai.json", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("well-known status=%d body=%s", w.Code, w.Body.String())
	}
	wkData := wk["data"].(map[string]any)
	if int(wkData["tools"].(float64)) != 77 || int(wkData["resources"].(float64)) != 16 {
		t.Fatalf("well-known tools=%v resources=%v, want 77/16", wkData["tools"], wkData["resources"])
	}

	// 2. /api/harness root
	w, root := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("root status=%d body=%s", w.Code, w.Body.String())
	}
	rootData := root["data"].(map[string]any)
	if int(rootData["toolsCount"].(float64)) != 77 {
		t.Fatalf("root toolsCount=%v, want 77", rootData["toolsCount"])
	}
	endpoints := rootData["endpoints"].(map[string]any)
	for _, ep := range []string{"monitor", "traces", "consoleLogs"} {
		if _, ok := endpoints[ep]; !ok {
			t.Fatalf("root endpoints missing %q: %v", ep, endpoints)
		}
	}

	// 3. /api/harness/schema
	w, schema := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/schema", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("schema status=%d body=%s", w.Code, w.Body.String())
	}
	sData := schema["data"].(map[string]any)
	if len(sData["tools"].([]any)) != 77 || len(sData["resources"].([]any)) != 16 || len(sData["errorCodes"].([]any)) != 28 {
		t.Fatalf("schema counts unexpected: tools=%d resources=%d errorCodes=%d",
			len(sData["tools"].([]any)), len(sData["resources"].([]any)), len(sData["errorCodes"].([]any)))
	}

	// 4. MCP tools/list & resources/list
	w, toolsResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	}, "")
	if w.Code != http.StatusOK || len(toolsResp["result"].(map[string]any)["tools"].([]any)) != 77 {
		t.Fatalf("mcp tools/list unexpected: %d %s", w.Code, w.Body.String())
	}
	w, resResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "resources/list",
	}, "")
	if w.Code != http.StatusOK || len(resResp["result"].(map[string]any)["resources"].([]any)) != 16 {
		t.Fatalf("mcp resources/list unexpected: %d %s", w.Code, w.Body.String())
	}
}

func TestBatch4_ConsoleLogsListAndResource_FilterPagingAndRedaction(t *testing.T) {
	f := newBatch4Fixture(t, false)
	const (
		harnessTok    = "htok-console-secret-998877"
		bearerSecret  = "eyJhbGciOiJIUzI1NiJ9.supersecretpayload"
		openaiKey     = "sk-proj-LiveSecretKey1234567890"
		proxyPass     = "p@ssW0rdProxy!"
		queryAPIKey   = "queryApiKeySecret8888"
		cookieSecret  = "sid=raw-session-secret-777; theme=dark"
		pwdSecret     = "UltraSecretPassword123"
	)
	f.env.Svc.SetRuntimeConfig(RuntimeConfig{
		Token:            harnessTok,
		MaxInvokeBodyMB:  8,
		MaxConcurrency:   8,
		StreamTimeoutSec: 120,
	})
	cfg := f.env.Reg.Config()
	configuredKey := cfg.Providers[0].Keys[0].Key

	f.logger.Info("startup completed token=%s", harnessTok)
	f.logger.Warn("proxy request via http://admin:%s@127.0.0.1:8080/v1?api_key=%s", proxyPass, queryAPIKey)
	f.logger.Error("upstream auth failed Authorization: Bearer %s key=%s configured=%s", bearerSecret, openaiKey, configuredKey)
	f.logger.Debug("request headers Cookie: %s password=%s", cookieSecret, pwdSecret)
	f.logger.Info("normal health check ok")

	secrets := []string{
		harnessTok, bearerSecret, openaiKey, configuredKey, proxyPass, queryAPIKey,
		"raw-session-secret-777", pwdSecret,
	}

	// 1. REST GET /api/harness/console-logs 默认返回全部 5 条（最新优先）且 100% 脱敏
	w, envResp := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs", nil, harnessTok)
	if w.Code != http.StatusOK {
		t.Fatalf("console-logs status=%d body=%s", w.Code, w.Body.String())
	}
	rawBody := w.Body.String()
	for _, sec := range secrets {
		if strings.Contains(rawBody, sec) {
			t.Fatalf("REDLINE VIOLATION: console-logs leaked secret %q in body: %s", sec, rawBody)
		}
	}
	data := envResp["data"].(map[string]any)
	if int(data["total"].(float64)) != 5 || int(data["returned"].(float64)) != 5 || data["hasMore"].(bool) {
		t.Fatalf("unexpected pagination meta: %+v", data)
	}

	// 2. 按 level（大小写宽容）与 q 过滤
	w, errOnly := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs?level=error", nil, harnessTok)
	if w.Code != http.StatusOK {
		t.Fatalf("level=error status=%d body=%s", w.Code, w.Body.String())
	}
	errData := errOnly["data"].(map[string]any)
	if int(errData["total"].(float64)) != 1 || errData["level"].(string) != "ERROR" {
		t.Fatalf("level=error unexpected: %+v", errData)
	}

	// q 过滤在脱敏后执行：用明文 secret 搜不到，用公开关键字 "HEALTH" 可命中
	w, qSecret := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs?q="+pwdSecret, nil, harnessTok)
	if w.Code != http.StatusOK || int(qSecret["data"].(map[string]any)["total"].(float64)) != 0 {
		t.Fatalf("q filter must run after redaction (no side-channel): %d %s", w.Code, w.Body.String())
	}
	w, qPublic := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs?q=HEALTH", nil, harnessTok)
	if w.Code != http.StatusOK || int(qPublic["data"].(map[string]any)["total"].(float64)) != 1 {
		t.Fatalf("q=HEALTH expected 1 match: %d %s", w.Code, w.Body.String())
	}

	// 3. limit / offset 分页 + 超界 limit 钳制为 500
	w, page1 := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs?limit=2&offset=1", nil, harnessTok)
	if w.Code != http.StatusOK {
		t.Fatalf("paging status=%d body=%s", w.Code, w.Body.String())
	}
	p1 := page1["data"].(map[string]any)
	if int(p1["total"].(float64)) != 5 || int(p1["returned"].(float64)) != 2 || !p1["hasMore"].(bool) {
		t.Fatalf("paging meta unexpected: %+v", p1)
	}
	w, clamped := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs?limit=999", nil, harnessTok)
	if w.Code != http.StatusOK || int(clamped["data"].(map[string]any)["limit"].(float64)) != 500 {
		t.Fatalf("limit=999 should clamp to 500: %d %s", w.Code, w.Body.String())
	}

	// 4. 非法参数 -> 422 VALIDATION_ERROR
	for _, bad := range []string{
		"/api/harness/console-logs?level=TRACE",
		"/api/harness/console-logs?limit=0",
		"/api/harness/console-logs?limit=abc",
		"/api/harness/console-logs?offset=-1",
	} {
		wBad, errBad := doHarnessRequest(t, f.env, http.MethodGet, bad, nil, harnessTok)
		if wBad.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s expected 422, got %d: %s", bad, wBad.Code, wBad.Body.String())
		}
		if errBad["error"].(map[string]any)["code"] != ErrCodeValidation {
			t.Fatalf("%s expected VALIDATION_ERROR, got %v", bad, errBad["error"])
		}
	}

	// 5. MCP tool console_logs_list 参数校验（P2-1: limit=0 双协议一致 422）与三入口 100% 脱敏
	for _, badArgs := range []map[string]any{{"limit": 0}, {"limit": -5}, {"level": "BOGUS"}} {
		_, mcpBad := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 9, "method": "tools/call",
			"params": map[string]any{"name": "console_logs_list", "arguments": badArgs},
		}, harnessTok)
		resObj := mcpBad["result"].(map[string]any)
		if !resObj["isError"].(bool) {
			t.Fatalf("mcp console_logs_list(%v) expected isError=true: %+v", badArgs, mcpBad)
		}
		scErr := resObj["structuredContent"].(map[string]any)["error"].(map[string]any)
		if scErr["code"] != ErrCodeValidation {
			t.Fatalf("mcp console_logs_list(%v) expected VALIDATION_ERROR, got %+v", badArgs, scErr)
		}
	}

	wMCP, mcpResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 10, "method": "tools/call",
		"params": map[string]any{"name": "console_logs_list", "arguments": map[string]any{"level": "warn", "limit": 10}},
	}, harnessTok)
	if wMCP.Code != http.StatusOK {
		t.Fatalf("mcp console_logs_list status=%d", wMCP.Code)
	}
	for _, sec := range secrets {
		if strings.Contains(wMCP.Body.String(), sec) {
			t.Fatalf("REDLINE VIOLATION: mcp console_logs_list leaked %q", sec)
		}
	}
	sc := mcpResp["result"].(map[string]any)["structuredContent"].(map[string]any)
	if int(sc["total"].(float64)) != 1 {
		t.Fatalf("mcp console_logs_list level=warn expected 1, got %+v", sc)
	}

	wRes, resResp := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": "resources/read",
		"params": map[string]any{"uri": "tinylab://console/logs"},
	}, harnessTok)
	if wRes.Code != http.StatusOK {
		t.Fatalf("mcp resources/read console/logs status=%d body=%s", wRes.Code, wRes.Body.String())
	}
	for _, sec := range secrets {
		if strings.Contains(wRes.Body.String(), sec) {
			t.Fatalf("REDLINE VIOLATION: tinylab://console/logs leaked %q", sec)
		}
	}
	contents := resResp["result"].(map[string]any)["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("expected 1 resource content, got %d", len(contents))
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(contents[0].(map[string]any)["text"].(string)), &parsed); err != nil {
		t.Fatalf("unmarshal console/logs resource failed: %v", err)
	}
	if int(parsed["total"].(float64)) != 5 {
		t.Fatalf("resource total=%v, want 5", parsed["total"])
	}
}

func TestBatch4_MonitorClearUsage_RESTAndMCP(t *testing.T) {
	// 1. readOnly=true 拦截（REST + MCP）
	fRO := newBatch4Fixture(t, true)
	w, envErr := doHarnessRequest(t, fRO.env, http.MethodDelete, "/api/harness/monitor/usage", nil, "")
	if w.Code != http.StatusForbidden || envErr["error"].(map[string]any)["code"] != ErrCodeReadOnlyMode {
		t.Fatalf("REST readOnly expected 403 READ_ONLY_MODE, got %d %s", w.Code, w.Body.String())
	}
	_, mcpRO := mcpCall(t, fRO.env, "monitor_clear_usage", map[string]any{})
	if !mcpRO["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP readOnly expected isError=true: %+v", mcpRO)
	}

	// 2. 未知字段 422 拦截（REST + MCP）
	f := newBatch4Fixture(t, false)
	wBad, _ := doHarnessRequest(t, f.env, http.MethodDelete, "/api/harness/monitor/usage", map[string]any{"extra": true}, "")
	if wBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("REST unknown field expected 422, got %d %s", wBad.Code, wBad.Body.String())
	}
	_, mcpBad := mcpCall(t, f.env, "monitor_clear_usage", map[string]any{"Extra": 1})
	if !mcpBad["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP unknown field expected isError=true: %+v", mcpBad)
	}

	// 3. UI 拒绝零副作用
	f.env.Usage.Add(usage.Entry{ID: "u-1", Provider: "Test Provider", Model: "gpt-4o", Status: "success"})
	seenDeny, stopDeny := f.startAutoResolver(t, false, "user rejected")
	wDeny, denyEnv := doHarnessRequest(t, f.env, http.MethodDelete, "/api/harness/monitor/usage", nil, "")
	stopDeny()
	if wDeny.Code != http.StatusForbidden || denyEnv["error"].(map[string]any)["code"] != ErrCodeApprovalDenied {
		t.Fatalf("expected 403 APPROVAL_DENIED, got %d %s", wDeny.Code, wDeny.Body.String())
	}
	reqDeny := <-seenDeny
	if reqDeny.Risk != approval.RiskHigh || !strings.Contains(reqDeny.Summary, "Monitor") {
		t.Fatalf("unexpected approval spec: %+v", reqDeny)
	}
	if len(f.env.Usage.All()) != 1 {
		t.Fatalf("denied clear must not wipe usage, got %d entries", len(f.env.Usage.All()))
	}

	// 4. UI 批准执行成功（REST）
	_, stopApprove := f.startAutoResolver(t, true, "ok")
	wOK, okEnv := doHarnessRequest(t, f.env, http.MethodDelete, "/api/harness/monitor/usage", nil, "")
	if wOK.Code != http.StatusOK {
		stopApprove()
		t.Fatalf("REST approved expected 200, got %d %s", wOK.Code, wOK.Body.String())
	}
	if int(okEnv["data"].(map[string]any)["clearedEntries"].(float64)) != 1 {
		stopApprove()
		t.Fatalf("expected clearedEntries=1, got %+v", okEnv["data"])
	}
	if len(f.env.Usage.All()) != 0 {
		stopApprove()
		t.Fatalf("usage ring must be empty after clear, got %d", len(f.env.Usage.All()))
	}

	// 5. MCP 入口批准执行成功
	f.env.Usage.Add(usage.Entry{ID: "u-2", Provider: "Test Provider", Model: "gpt-4o", Status: "success"})
	_, mcpOK := mcpCall(t, f.env, "monitor_clear_usage", map[string]any{})
	stopApprove()
	if mcpOK["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP approved expected success, got %+v", mcpOK)
	}
	if len(f.env.Usage.All()) != 0 {
		t.Fatalf("usage ring must be empty after MCP clear, got %d", len(f.env.Usage.All()))
	}
}

func TestBatch4_MonitorResetQuota_RESTAndMCP(t *testing.T) {
	// 1. readOnly=true 拦截（REST + MCP）
	fRO := newBatch4Fixture(t, true)
	w, envErr := doHarnessRequest(t, fRO.env, http.MethodPost, "/api/harness/monitor/reset-quota", map[string]any{}, "")
	if w.Code != http.StatusForbidden || envErr["error"].(map[string]any)["code"] != ErrCodeReadOnlyMode {
		t.Fatalf("REST readOnly expected 403 READ_ONLY_MODE, got %d %s", w.Code, w.Body.String())
	}
	_, mcpRO := mcpCall(t, fRO.env, "monitor_reset_quota", map[string]any{})
	if !mcpRO["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP readOnly expected isError=true: %+v", mcpRO)
	}

	f := newBatch4Fixture(t, false)
	// 2. 大小写异常/未知字段 422 拦截（REST + MCP）
	wBad, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/monitor/reset-quota", map[string]any{"Provider": "prov-test"}, "")
	if wBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("REST mismatched-case field expected 422, got %d %s", wBad.Code, wBad.Body.String())
	}
	_, mcpBad := mcpCall(t, f.env, "monitor_reset_quota", map[string]any{"unknownField": "x"})
	if !mcpBad["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP unknown field expected isError=true: %+v", mcpBad)
	}

	// 3. 审批前参数预检：不存在的 provider 返回 404 且不触发弹窗
	wNF, nfEnv := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/monitor/reset-quota", map[string]any{"provider": "no-such-prov"}, "")
	if wNF.Code != http.StatusNotFound || nfEnv["error"].(map[string]any)["code"] != ErrCodeNotFound {
		t.Fatalf("unknown provider expected 404 NOT_FOUND, got %d %s", wNF.Code, wNF.Body.String())
	}

	// 构造两个 Provider 下的模型锁
	lockUntil := time.Now().Add(10 * time.Minute)
	seedLocks := func() {
		ks1 := f.env.Reg.GetKeyState("prov-test", "key-a")
		ks1.Lock()
		ks1.ModelLocks["gpt-4o"] = lockUntil
		ks1.ModelLocks["gpt-4o-mini"] = lockUntil
		ks1.ModelStatus["gpt-4o"] = "cooldown"
		ks1.BackoffLevel = 3
		ks1.Unlock()

		ks2 := f.env.Reg.GetKeyState("prov-second", "k-s1")
		ks2.Lock()
		ks2.ModelLocks["gpt-4o"] = lockUntil
		ks2.ModelLocks["claude-3-5"] = lockUntil
		ks2.BackoffLevel = 2
		ks2.Unlock()
	}
	seedLocks()

	// 4. UI 拒绝零副作用
	_, stopDeny := f.startAutoResolver(t, false, "deny")
	wDeny, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/monitor/reset-quota", map[string]any{"provider": "prov-test", "model": "gpt-4o"}, "")
	stopDeny()
	if wDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on deny, got %d", wDeny.Code)
	}
	ks1 := f.env.Reg.GetKeyState("prov-test", "key-a")
	ks1.Lock()
	_, stillLocked := ks1.ModelLocks["gpt-4o"]
	ks1.Unlock()
	if !stillLocked {
		t.Fatal("denied reset must not clear model lock")
	}

	// 5. 按 provider+model 重置（仅清 prov-test/gpt-4o，保留 prov-test/gpt-4o-mini 与 prov-second/gpt-4o）
	seenApprove, stopApprove := f.startAutoResolver(t, true, "ok")
	wScoped, scopedEnv := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/monitor/reset-quota", map[string]any{
		"provider": "prov-test",
		"model":    "gpt-4o",
	}, "")
	if wScoped.Code != http.StatusOK {
		stopApprove()
		t.Fatalf("scoped reset expected 200, got %d %s", wScoped.Code, wScoped.Body.String())
	}
	reqScoped := <-seenApprove
	if !strings.Contains(reqScoped.Summary, "prov-test") || !strings.Contains(reqScoped.Summary, "gpt-4o") {
		stopApprove()
		t.Fatalf("approval summary must describe scope: %q", reqScoped.Summary)
	}
	if scopedEnv["data"].(map[string]any)["scope"] != "provider+model" {
		stopApprove()
		t.Fatalf("expected scope=provider+model, got %+v", scopedEnv["data"])
	}
	ks1.Lock()
	_, hasGPT4o := ks1.ModelLocks["gpt-4o"]
	_, hasMini := ks1.ModelLocks["gpt-4o-mini"]
	ks1.Unlock()
	if hasGPT4o || !hasMini {
		stopApprove()
		t.Fatalf("prov-test locks unexpected after scoped reset: gpt-4o=%v mini=%v", hasGPT4o, hasMini)
	}
	ks2 := f.env.Reg.GetKeyState("prov-second", "k-s1")
	ks2.Lock()
	_, hasS2GPT4o := ks2.ModelLocks["gpt-4o"]
	ks2.Unlock()
	if !hasS2GPT4o {
		stopApprove()
		t.Fatal("prov-second/gpt-4o lock must remain intact after prov-test scoped reset")
	}

	// 6. MCP 全量重置
	_, mcpAll := mcpCall(t, f.env, "monitor_reset_quota", map[string]any{})
	reqAll := <-seenApprove
	stopApprove()
	if mcpAll["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP reset all failed: %+v", mcpAll)
	}
	if !strings.Contains(reqAll.Summary, "全部") {
		t.Fatalf("all-scope summary should mention 全部: %q", reqAll.Summary)
	}
	ks1.Lock()
	rem1 := len(ks1.ModelLocks)
	ks1.Unlock()
	ks2.Lock()
	rem2 := len(ks2.ModelLocks)
	ks2.Unlock()
	if rem1 != 0 || rem2 != 0 {
		t.Fatalf("all locks must be cleared after full reset: rem1=%d rem2=%d", rem1, rem2)
	}
	if f.stateSavedCnt.Load() < 2 {
		t.Fatalf("expected StateSaveFn called on each reset, got %d", f.stateSavedCnt.Load())
	}
}

func TestBatch4_TraceClear_RESTAndMCP_NoHostPathLeak(t *testing.T) {
	// 1. readOnly=true 拦截（REST + MCP）
	fRO := newBatch4Fixture(t, true)
	w, envErr := doHarnessRequest(t, fRO.env, http.MethodPost, "/api/harness/traces/clear", nil, "")
	if w.Code != http.StatusForbidden || envErr["error"].(map[string]any)["code"] != ErrCodeReadOnlyMode {
		t.Fatalf("REST readOnly expected 403 READ_ONLY_MODE, got %d %s", w.Code, w.Body.String())
	}
	_, mcpRO := mcpCall(t, fRO.env, "trace_clear", map[string]any{})
	if !mcpRO["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP readOnly expected isError=true: %+v", mcpRO)
	}

	f := newBatch4Fixture(t, false)
	// 2. 未知字段 422 拦截（REST + MCP）
	wBad, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/traces/clear", map[string]any{"dir": "/tmp"}, "")
	if wBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("REST unknown field expected 422, got %d %s", wBad.Code, wBad.Body.String())
	}
	_, mcpBad := mcpCall(t, f.env, "trace_clear", map[string]any{"force": true})
	if !mcpBad["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP unknown field expected isError=true: %+v", mcpBad)
	}

	seedTraces := func() {
		f.env.Svc.Traces().OnRequestRecord(usage.Entry{
			ID: "tr-mem-1", Timestamp: time.Now(), Provider: "Test Provider", Model: "gpt-4o", Status: "success",
		}, "")
		reqDir := filepath.Join(f.tracesDir, "req")
		if err := os.MkdirAll(reqDir, 0755); err != nil {
			t.Fatalf("mkdir req: %v", err)
		}
		if err := os.WriteFile(filepath.Join(f.tracesDir, "index-20261226.jsonl"), []byte(`{"reqID":"tr-disk-1"}`+"\n"), 0600); err != nil {
			t.Fatalf("write index: %v", err)
		}
		if err := os.WriteFile(filepath.Join(reqDir, "tr-disk-1.jsonl"), []byte(`{"reqID":"tr-disk-1","type":"request"}`+"\n"), 0600); err != nil {
			t.Fatalf("write req: %v", err)
		}
	}
	seedTraces()

	// 3. UI 拒绝零副作用
	_, stopDeny := f.startAutoResolver(t, false, "deny")
	wDeny, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/traces/clear", nil, "")
	stopDeny()
	if wDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on deny, got %d", wDeny.Code)
	}
	if _, err := os.Stat(filepath.Join(f.tracesDir, "index-20261226.jsonl")); err != nil {
		t.Fatalf("denied trace_clear must keep disk files: %v", err)
	}
	if len(f.env.Svc.Traces().SnapshotAll()) != 1 {
		t.Fatalf("denied trace_clear must keep memory traces")
	}

	// 4. UI 批准执行成功（REST）且绝不泄露 tracesDir 宿主机路径
	_, stopApprove := f.startAutoResolver(t, true, "ok")
	wOK, okEnv := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/traces/clear", nil, "")
	if wOK.Code != http.StatusOK {
		stopApprove()
		t.Fatalf("REST trace_clear expected 200, got %d %s", wOK.Code, wOK.Body.String())
	}
	if strings.Contains(wOK.Body.String(), f.tracesDir) {
		stopApprove()
		t.Fatalf("REDLINE VIOLATION: trace_clear leaked host tracesDir %q: %s", f.tracesDir, wOK.Body.String())
	}
	d := okEnv["data"].(map[string]any)
	if int(d["clearedFiles"].(float64)) != 2 || int(d["clearedMemory"].(float64)) != 1 {
		stopApprove()
		t.Fatalf("unexpected trace_clear counts: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(f.tracesDir, "index-20261226.jsonl")); !os.IsNotExist(err) {
		stopApprove()
		t.Fatalf("expected index file removed")
	}
	if len(f.env.Svc.Traces().SnapshotAll()) != 0 {
		stopApprove()
		t.Fatalf("expected memory TraceCache emptied")
	}

	// 5. MCP 入口批准执行成功且同样绝不泄露路径
	seedTraces()
	wMCP, mcpOK := mcpCall(t, f.env, "trace_clear", map[string]any{})
	stopApprove()
	if mcpOK["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP trace_clear failed: %+v", mcpOK)
	}
	if strings.Contains(wMCP.Body.String(), f.tracesDir) {
		t.Fatalf("REDLINE VIOLATION: MCP trace_clear leaked host tracesDir")
	}
	if len(f.env.Svc.Traces().SnapshotAll()) != 0 {
		t.Fatalf("expected memory TraceCache emptied after MCP clear")
	}
}

func TestBatch4_ConsoleLogsClear_RESTAndMCP(t *testing.T) {
	// 1. readOnly=true 拦截（REST + MCP）
	fRO := newBatch4Fixture(t, true)
	w, envErr := doHarnessRequest(t, fRO.env, http.MethodDelete, "/api/harness/console-logs", nil, "")
	if w.Code != http.StatusForbidden || envErr["error"].(map[string]any)["code"] != ErrCodeReadOnlyMode {
		t.Fatalf("REST readOnly expected 403 READ_ONLY_MODE, got %d %s", w.Code, w.Body.String())
	}
	_, mcpRO := mcpCall(t, fRO.env, "console_logs_clear", map[string]any{})
	if !mcpRO["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP readOnly expected isError=true: %+v", mcpRO)
	}

	f := newBatch4Fixture(t, false)
	// 2. 未知字段 422 拦截（REST + MCP）
	wBad, _ := doHarnessRequest(t, f.env, http.MethodDelete, "/api/harness/console-logs", map[string]any{"level": "INFO"}, "")
	if wBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("REST unknown field expected 422, got %d %s", wBad.Code, wBad.Body.String())
	}
	_, mcpBad := mcpCall(t, f.env, "console_logs_clear", map[string]any{"Unknown": true})
	if !mcpBad["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP unknown field expected isError=true: %+v", mcpBad)
	}

	// 3. UI 拒绝零副作用
	f.logger.Info("line one")
	f.logger.Error("line two")
	_, stopDeny := f.startAutoResolver(t, false, "deny")
	wDeny, _ := doHarnessRequest(t, f.env, http.MethodDelete, "/api/harness/console-logs", nil, "")
	stopDeny()
	if wDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on deny, got %d", wDeny.Code)
	}
	if len(f.logger.AllLines()) != 2 {
		t.Fatalf("denied console_logs_clear must keep lines, got %d", len(f.logger.AllLines()))
	}

	// 4. UI 批准执行成功（REST）
	_, stopApprove := f.startAutoResolver(t, true, "ok")
	wOK, okEnv := doHarnessRequest(t, f.env, http.MethodDelete, "/api/harness/console-logs", nil, "")
	if wOK.Code != http.StatusOK {
		stopApprove()
		t.Fatalf("REST console_logs_clear expected 200, got %d %s", wOK.Code, wOK.Body.String())
	}
	if int(okEnv["data"].(map[string]any)["clearedLines"].(float64)) != 2 {
		stopApprove()
		t.Fatalf("expected clearedLines=2, got %+v", okEnv["data"])
	}
	if len(f.logger.AllLines()) != 0 {
		stopApprove()
		t.Fatalf("logger buffer must be empty after clear, got %d", len(f.logger.AllLines()))
	}

	// 5. MCP 入口批准执行成功
	f.logger.Warn("line three")
	_, mcpOK := mcpCall(t, f.env, "console_logs_clear", map[string]any{})
	stopApprove()
	if mcpOK["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP console_logs_clear failed: %+v", mcpOK)
	}
	if len(f.logger.AllLines()) != 0 {
		t.Fatalf("logger buffer must be empty after MCP clear, got %d", len(f.logger.AllLines()))
	}
}

// TestBatch4_ConsoleLogsRedaction_SecurityAttackVectors 针对 P0-1 的 4 类真实泄露向量做三入口攻防回归：
//   1. JSON 引号键名（password/api_key/token/secret/Cookie/Set-Cookie）且不吞同行无害字段；
//   2. 非 Bearer/Basic 的 Authorization/Proxy-Authorization（Token/ApiKey/Digest/裸值）及含特殊字符的 Bearer；
//   3. 审批隔离令牌（WindowToken / EncryptionKey / uiConfirmNonce / X-UI-Approval-Token / tinylab_ui_session / tinylab_session / petToken）；
//   4. 含未编码 '@' 密码 + ?key=/?sig=/?signature=/?auth= 的 URL 以及无端口无路径 IPv6 URL。
func TestBatch4_ConsoleLogsRedaction_SecurityAttackVectors(t *testing.T) {
	f := newBatch4Fixture(t, false)
	const encKey = "Base64MasterEncryptionKeySecret123456"
	cfg := f.env.Reg.Config()
	cfg.Security.EncryptionKey = encKey
	f.env.Reg.Reload(&cfg)

	winToken := f.broker.WindowToken()
	secrets := []string{
		winToken,
		encKey,
		"JsonPassword999",
		"JsonApiKey888",
		"JsonToken777",
		"JsonSecret666",
		"JsonCookie555",
		"JsonSetCookie444",
		"rawTokenAuth111",
		"rawApiKeyAuth222",
		"rawBareAuth333",
		"digestSecret444",
		"colonSecret!555$end",
		"jsonAuthSecret666",
		"nonceSecret777",
		"winTokHeader888",
		"uiSessSecret999",
		"sessSecret000",
		"petSecret111",
		"p@ssW0rdAtURL",
		"qKeySecret222",
		"qSigSecret333",
		"qSignSecret444",
		"qAuthSecret555",
		"ipv6PassSecret666",
	}

	f.logger.Error(`upstream json {"password":"JsonPassword999","api_key":"JsonApiKey888","token":"JsonToken777","secret":"JsonSecret666","Cookie":"sid=JsonCookie555; HttpOnly","Set-Cookie":["a=JsonSetCookie444"],"status":200}`)
	f.logger.Warn(`headers Authorization: Token rawTokenAuth111 | Authorization: ApiKey rawApiKeyAuth222 | Authorization: rawBareAuth333`)
	f.logger.Warn(`proxy Proxy-Authorization: Digest username="u", response="digestSecret444"`)
	f.logger.Error(`bearer Authorization: Bearer org:colonSecret!555$end json={"Authorization":"Token jsonAuthSecret666"}`)
	f.logger.Debug(`approval windowToken=%s enc=%s uiConfirmNonce=nonceSecret777 X-UI-Approval-Token: winTokHeader888 tinylab_ui_session=uiSessSecret999 tinylab_session=sessSecret000 petToken=petSecret111`, winToken, encKey)
	f.logger.Info(`url1=http://admin:p@ssW0rdAtURL@127.0.0.1:8080/v1?key=qKeySecret222&sig=qSigSecret333&signature=qSignSecret444&auth=qAuthSecret555 url2=http://admin:ipv6PassSecret666@[::1]`)

	checkNoSecrets := func(label, body string) {
		t.Helper()
		for _, sec := range secrets {
			if sec != "" && strings.Contains(body, sec) {
				t.Fatalf("P0-1 REDLINE VIOLATION (%s): leaked secret %q in response: %s", label, sec, body)
			}
		}
	}

	// 1. REST GET /api/harness/console-logs
	wREST, _ := doHarnessRequest(t, f.env, http.MethodGet, "/api/harness/console-logs", nil, "")
	if wREST.Code != http.StatusOK {
		t.Fatalf("REST console-logs status=%d body=%s", wREST.Code, wREST.Body.String())
	}
	checkNoSecrets("REST", wREST.Body.String())
	if !strings.Contains(wREST.Body.String(), `\"status\":200`) {
		t.Fatalf("JSON Cookie redaction should preserve harmless sibling field status:200: %s", wREST.Body.String())
	}
	if !strings.Contains(wREST.Body.String(), `[::1]`) {
		t.Fatalf("IPv6 URL redaction should preserve host [::1]: %s", wREST.Body.String())
	}

	// 2. MCP tool console_logs_list
	wMCP, mcpResp := mcpCall(t, f.env, "console_logs_list", map[string]any{})
	if wMCP.Code != http.StatusOK || mcpResp["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("MCP console_logs_list failed: %d %s", wMCP.Code, wMCP.Body.String())
	}
	checkNoSecrets("MCP tool", wMCP.Body.String())

	// 3. MCP Resource tinylab://console/logs
	wRes, _ := doHarnessRequest(t, f.env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 99, "method": "resources/read",
		"params": map[string]any{"uri": "tinylab://console/logs"},
	}, "")
	if wRes.Code != http.StatusOK {
		t.Fatalf("MCP resource console/logs status=%d body=%s", wRes.Code, wRes.Body.String())
	}
	checkNoSecrets("MCP resource", wRes.Body.String())
}

// TestBatch4_BareProxyAtPasswordAndEmailSafety 验证 P2-4 裸代理含 '@' 密码脱敏且不误伤普通邮箱。
func TestBatch4_BareProxyAtPasswordAndEmailSafety(t *testing.T) {
	in := `proxy1=admin:p@ss@127.0.0.1:8080 proxy2=admin:p@ss@[::1]:8080 mail=contact:alice@example.com`
	got := redactURLPassword(in)
	if strings.Contains(got, "p@ss") {
		t.Fatalf("bare proxy password with '@' leaked: %s", got)
	}
	if !strings.Contains(got, "admin:***@127.0.0.1:8080") || !strings.Contains(got, "admin:***@[::1]:8080") {
		t.Fatalf("unexpected bare proxy redaction output: %s", got)
	}
	if !strings.Contains(got, "contact:alice@example.com") {
		t.Fatalf("ordinary email must not be mangled: %s", got)
	}
}

// TestBatch4_TraceClear_ConcurrentWriteAndListRace 验证 P1-2 并发高频写 Trace + 并发 trace_list / trace_clear
// 在 -race 下零竞态，且最后一次 trace_clear 后无旧记录复活。
func TestBatch4_TraceClear_ConcurrentWriteAndListRace(t *testing.T) {
	f := newBatch4Fixture(t, false)
	_, stopApprove := f.startAutoResolver(t, true, "ok")
	defer stopApprove()

	var wg sync.WaitGroup
	// 并发高频写入磁盘与内存 Trace
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				reqID := "tr-race-" + string(rune('a'+worker)) + "-" + string(rune('0'+(i%10)))
				f.env.Real.TraceMgmtCall("probe", "Test Provider", "gpt-4o", "POST", "https://api.example/v1", "", nil, []byte(`{}`), 200, nil, []byte(`{"ok":true}`), "", 12)
				f.env.Svc.Traces().OnRequestRecord(usage.Entry{
					ID: reqID, Timestamp: time.Now(), Provider: "Test Provider", Model: "gpt-4o", Status: "success",
				}, "")
			}
		}(g)
	}

	// 并发 trace_list + trace_clear
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				_, _ = f.env.Svc.TraceList(TraceListFilter{Source: "all", Limit: 20})
				_, _ = doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/traces/clear", nil, "")
			}
		}()
	}
	wg.Wait()

	// 所有并发写入结束后执行最终一次 trace_clear，验证磁盘与内存均彻底清空且无残留复活
	wFinal, _ := doHarnessRequest(t, f.env, http.MethodPost, "/api/harness/traces/clear", nil, "")
	if wFinal.Code != http.StatusOK {
		t.Fatalf("final trace_clear failed: %d %s", wFinal.Code, wFinal.Body.String())
	}
	if len(f.env.Svc.Traces().SnapshotAll()) != 0 {
		t.Fatalf("memory traces not empty after final clear")
	}
	if entries, err := os.ReadDir(f.tracesDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "index-") {
				t.Fatalf("disk index file resurrected after final clear: %s", e.Name())
			}
		}
	}
}
