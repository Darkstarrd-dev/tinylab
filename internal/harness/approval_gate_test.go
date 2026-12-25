package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
)

func TestApprovalGate_REST_AsyncPendingAndWait(t *testing.T) {
	svc := newMMEnv(t).Svc
	broker := approval.NewBroker(approval.BrokerOptions{Timeout: 5 * time.Second})
	svc.SetApprovalBroker(broker)
	ch, unsub := broker.Subscribe()
	defer unsub()

	// 先创建一个测试 provider
	_, apiErr := svc.ProviderCreate(config.Provider{
		ID:      "p-del",
		Name:    "To Delete",
		Prefix:  "pdel",
		BaseURL: "https://api.example.com/v1",
		APIType: "openai",
	})
	if apiErr != nil {
		t.Fatalf("create provider failed: %v", apiErr)
	}

	r := chi.NewRouter()
	svc.RegisterRoutes(r)

	// REST ?wait=false 立即返回 202 APPROVAL_PENDING，且绝不含 uiConfirmNonce
	req := httptest.NewRequest(http.MethodDelete, "/api/harness/providers/p-del?wait=false", nil)
	req.Host = "127.0.0.1:20102"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "uiConfirmNonce") {
		t.Fatalf("harness 202 response must not leak uiConfirmNonce: %s", w.Body.String())
	}

	// 从 SSE 获取 approvalId 与 nonce
	var aprID, nonce string
	select {
	case ev := <-ch:
		if ev.Request != nil {
			aprID = ev.Request.ApprovalID
			nonce = ev.Request.UIConfirmNonce
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for approval-required SSE")
	}

	// approval_list 与 approval_status 绝不含 uiConfirmNonce
	listRes, err := svc.ApprovalList(10)
	if err != nil {
		t.Fatalf("ApprovalList failed: %v", err)
	}
	listJSON, _ := json.Marshal(listRes)
	if strings.Contains(string(listJSON), "uiConfirmNonce") {
		t.Fatalf("approval_list leaked uiConfirmNonce: %s", string(listJSON))
	}

	// P2-2: 非法 JSON 请求 wait/cancel 必须返回 422 VALIDATION_ERROR
	badReq := httptest.NewRequest(http.MethodPost, "/api/harness/approvals/"+aprID+"/wait", strings.NewReader("{bad json"))
	badReq.Host = "127.0.0.1:20102"
	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, badReq)
	if wBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for malformed JSON on approval wait, got %d: %s", wBad.Code, wBad.Body.String())
	}

	// 在后台批准
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = broker.Resolve(aprID, true, nonce, "approved in test", true)
	}()

	// approval_wait（空 body 合法）拿到完整执行结果
	waitHTTPReq := httptest.NewRequest(http.MethodPost, "/api/harness/approvals/"+aprID+"/wait", nil)
	waitHTTPReq.Host = "127.0.0.1:20102"
	wWait := httptest.NewRecorder()
	r.ServeHTTP(wWait, waitHTTPReq)
	if wWait.Code != http.StatusOK {
		t.Fatalf("expected 200 for approval wait with empty body, got %d: %s", wWait.Code, wWait.Body.String())
	}
	waitRes, err := svc.ApprovalWait(context.Background(), aprID, 5)
	if err != nil {
		t.Fatalf("ApprovalWait failed: %v", err)
	}
	aprObj, _ := waitRes["approval"].(*approval.Request)
	if aprObj == nil || aprObj.Status != approval.StatusApproved {
		t.Fatalf("expected approved status, got %+v", waitRes)
	}
	execObj, _ := waitRes["execution"].(*approval.ExecutionResult)
	if execObj == nil || !execObj.Executed {
		t.Fatalf("expected executed result, got %+v", waitRes)
	}
}

func TestApprovalGate_DynamicRisksAndRedaction(t *testing.T) {
	svc := newMMEnv(t).Svc
	broker := approval.NewBroker(approval.BrokerOptions{
		Timeout:       2 * time.Second,
		UIGracePeriod: 10 * time.Millisecond,
	})
	svc.SetApprovalBroker(broker)
	// 不注册任何 UI 客户端，L2/L3 应返回 APPROVAL_NO_UI_CLIENT，L1 应直接放行

	// 1. provider_create allowPrivateNetwork=false -> L1 放行
	if _, err := svc.ProviderCreateApproved(context.Background(), config.Provider{
		ID:      "p-dyn",
		Name:    "Dyn",
		Prefix:  "pdyn",
		BaseURL: "https://api.example.com/v1",
		APIType: "openai",
	}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err != nil {
		t.Fatalf("expected L1 provider_create to pass without UI, got %v", err)
	}

	// 1b. P0-2: provider_create allowPrivateNetwork=true -> L2 拦截（REST 与 MCP 双入口）
	if _, err := svc.CallToolContext(context.Background(), "provider_create", map[string]any{
		"id":                  "p-priv-mcp",
		"prefix":              "pprivmcp",
		"baseUrl":             "http://192.168.1.10:8080/v1",
		"allowPrivateNetwork": true,
	}); err == nil || err.Code != ErrCodeApprovalNoUIClient {
		t.Fatalf("expected APPROVAL_NO_UI_CLIENT for MCP provider_create allowPrivateNetwork=true, got %v", err)
	}
	r := chi.NewRouter()
	svc.RegisterRoutes(r)
	privBody, _ := json.Marshal(map[string]any{
		"id":                  "p-priv-rest",
		"prefix":              "pprivrest",
		"baseUrl":             "http://192.168.1.10:8080/v1",
		"allowPrivateNetwork": true,
	})
	restPrivReq := httptest.NewRequest(http.MethodPost, "/api/harness/providers", bytes.NewReader(privBody))
	restPrivReq.Host = "127.0.0.1:20102"
	wPriv := httptest.NewRecorder()
	r.ServeHTTP(wPriv, restPrivReq)
	if wPriv.Code != http.StatusConflict || !strings.Contains(wPriv.Body.String(), ErrCodeApprovalNoUIClient) {
		t.Fatalf("expected 409 APPROVAL_NO_UI_CLIENT for REST provider_create allowPrivateNetwork=true, got %d: %s", wPriv.Code, wPriv.Body.String())
	}

	// 2. provider_update 不改 allowPrivateNetwork -> L1 放行
	newName := "Dyn Renamed"
	if _, err := svc.ProviderUpdateApproved(context.Background(), "p-dyn", ProviderPatch{Name: &newName}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err != nil {
		t.Fatalf("expected L1 provider_update to pass without UI, got %v", err)
	}

	// 3. provider_update 开启 allowPrivateNetwork -> L2 拦截
	allowPriv := true
	if _, err := svc.ProviderUpdateApproved(context.Background(), "p-dyn", ProviderPatch{AllowPrivateNetwork: &allowPriv}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeApprovalNoUIClient {
		t.Fatalf("expected APPROVAL_NO_UI_CLIENT for allowPrivateNetwork=true, got %v", err)
	}

	// 4. P0-2: engine_upsert 动态风险全矩阵
	baseSpec := config.EngineSpec{
		ID:               "eng-1",
		Executable:       "/usr/bin/echo",
		Args:             []string{"hello"},
		WorkingDir:       "/tmp",
		Host:             "127.0.0.1",
		Port:             18080,
		Env:              map[string]string{"FOO": "bar"},
		AllowedOverrides: []string{"--ctx"},
		RequiredPaths:    []string{"/tmp/model.gguf"},
		HealthCheck:      config.HealthCheckSpec{Type: "tcp"},
	}
	// 4a. 新建引擎 -> L3 拦截
	if _, err := svc.EngineUpsertApproved(context.Background(), "eng-1", baseSpec, ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeApprovalNoUIClient {
		t.Fatalf("expected APPROVAL_NO_UI_CLIENT for new engine_upsert, got %v", err)
	}
	// 先绕过审批写入基础引擎
	if _, err := svc.EngineUpsertApproved(approval.WithBypassApproval(context.Background()), "eng-1", baseSpec, ApprovalWaitOptions{Source: "mcp", Wait: true}); err != nil {
		t.Fatalf("bypassed EngineUpsert failed: %v", err)
	}
	// 4b. 仅修改纯元信息（UpstreamModel / ExclusiveGroup） -> L1 直接放行
	metaSpec := baseSpec
	metaSpec.UpstreamModel = "qwen-test"
	metaSpec.ExclusiveGroup = "gpu0"
	if _, err := svc.EngineUpsertApproved(context.Background(), "eng-1", metaSpec, ApprovalWaitOptions{Source: "mcp", Wait: true}); err != nil {
		t.Fatalf("expected L1 for metadata-only engine_upsert, got %v", err)
	}
	// 4c. 修改 Enabled / Host / Port -> 必须升级为 L2_HIGH（封堵绕过 engine_set_enabled 的旁路）
	disabled := false
	enabledSpec := metaSpec
	enabledSpec.Enabled = &disabled
	if risk := classifyEngineUpsertRisk(&metaSpec, enabledSpec); risk != approval.RiskHigh {
		t.Fatalf("expected L2_HIGH when changing Enabled, got %s", risk)
	}
	if _, err := svc.EngineUpsertApproved(context.Background(), "eng-1", enabledSpec, ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeApprovalNoUIClient {
		t.Fatalf("expected APPROVAL_NO_UI_CLIENT when changing Enabled via engine_upsert, got %v", err)
	}
	portSpec := metaSpec
	portSpec.Port = 18081
	if risk := classifyEngineUpsertRisk(&metaSpec, portSpec); risk != approval.RiskHigh {
		t.Fatalf("expected L2_HIGH when changing Port, got %s", risk)
	}
	hostSpec := metaSpec
	hostSpec.Host = "localhost"
	if risk := classifyEngineUpsertRisk(&metaSpec, hostSpec); risk != approval.RiskHigh {
		t.Fatalf("expected L2_HIGH when changing Host, got %s", risk)
	}
	// 4d. 修改 AllowedOverrides / RequiredPaths / HealthCheck / Executable / Args / Env / WorkingDir -> L3_CRITICAL
	ovSpec := metaSpec
	ovSpec.AllowedOverrides = []string{"--ctx", "--threads"}
	if risk := classifyEngineUpsertRisk(&metaSpec, ovSpec); risk != approval.RiskCritical {
		t.Fatalf("expected L3_CRITICAL when changing AllowedOverrides, got %s", risk)
	}
	rpSpec := metaSpec
	rpSpec.RequiredPaths = []string{"/tmp/other.gguf"}
	if risk := classifyEngineUpsertRisk(&metaSpec, rpSpec); risk != approval.RiskCritical {
		t.Fatalf("expected L3_CRITICAL when changing RequiredPaths, got %s", risk)
	}
	hcSpec := metaSpec
	hcSpec.HealthCheck = config.HealthCheckSpec{Type: "http", Path: "/health"}
	if risk := classifyEngineUpsertRisk(&metaSpec, hcSpec); risk != approval.RiskCritical {
		t.Fatalf("expected L3_CRITICAL when changing HealthCheck, got %s", risk)
	}

	// 5. P2-3: 无效目标与 FreeHub 只读目标在审批弹窗前前置拦截（不返回 APPROVAL_NO_UI_CLIENT）
	if _, err := svc.ProviderDeleteApproved(context.Background(), "not-exist-prov", ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND precheck for missing provider delete, got %v", err)
	}
	if _, err := svc.ComboDeleteApproved(context.Background(), "not-exist-combo", ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND precheck for missing combo delete, got %v", err)
	}
	if _, err := svc.QuickSlotDeleteApproved(context.Background(), "not-exist-qs", ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND precheck for missing quickslot delete, got %v", err)
	}
	if _, err := svc.ModelDeleteApproved(context.Background(), "p-dyn", "not-exist-model", ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND precheck for missing model delete, got %v", err)
	}
	if _, err := svc.ProviderCreateApproved(context.Background(), config.Provider{
		ID:                  "jethub-evil",
		Prefix:              "jhevil",
		BaseURL:             "http://127.0.0.1:9999/v1",
		APIType:             "jethub",
		AllowPrivateNetwork: true,
	}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeFreeHubReadOnly {
		t.Fatalf("expected FREEHUB_READ_ONLY precheck for freehub provider_create, got %v", err)
	}
}

func TestSanitizeArgsPreview_StructsAndNestedMaps(t *testing.T) {
	// P1-5: struct（ProviderPatch、EngineStartRequest、config.Provider）与 map[string]string 必须彻底脱敏
	reqStruct := EngineStartRequest{
		EngineID: "llama-1",
		Profile:  "fast",
		Overrides: map[string]string{
			"api_key":          "sk-override-secret",
			"cookie":           "sid=abc",
			"credential":       "cred-123",
			"pass":             "p@ss",
			"auth":             "Bearer xyz",
			"ui_confirm_nonce": "nonce-leak",
			"--ctx-size":       "8192",
		},
	}
	sanitized := SanitizeArgsPreview(reqStruct).(map[string]any)
	overrides := sanitized["overrides"].(map[string]any)
	for _, k := range []string{"api_key", "cookie", "credential", "pass", "auth", "ui_confirm_nonce"} {
		if overrides[k] != "***" {
			t.Fatalf("expected overrides[%q] to be redacted, got %v", k, overrides[k])
		}
	}
	if overrides["--ctx-size"] != "8192" {
		t.Fatalf("expected safe override preserved, got %v", overrides["--ctx-size"])
	}

	provStruct := config.Provider{
		ID:      "p1",
		Prefix:  "p1",
		BaseURL: "https://example.com/v1",
		Keys:    []config.Key{{ID: "k1", Key: "sk-plain-123"}},
	}
	sanProv := SanitizeArgsPreview(provStruct).(map[string]any)
	if sanProv["keys"] != "***" {
		t.Fatalf("expected provider.keys to be redacted, got %v", sanProv["keys"])
	}
	if sanProv["id"] != "p1" {
		t.Fatalf("expected safe field id preserved, got %v", sanProv["id"])
	}

	// 普通 map（含 keyIds 不被误伤）
	preview := SanitizeArgsPreview(map[string]any{
		"apiKey":        "sk-secret-123",
		"password":      "my-password",
		"token":         "bearer-tok",
		"authorization": "Bearer 123",
		"nested":        map[string]any{"secretKey": "abc", "uiConfirmNonce": "n1"},
		"keyIds":        []string{"k-1", "k-2"},
		"safe":          "ok",
	}).(map[string]any)
	if preview["apiKey"] != "***" || preview["password"] != "***" || preview["token"] != "***" || preview["authorization"] != "***" || preview["safe"] != "ok" {
		t.Fatalf("redaction failed: %+v", preview)
	}
	nested := preview["nested"].(map[string]any)
	if nested["secretKey"] != "***" || nested["uiConfirmNonce"] != "***" {
		t.Fatalf("nested redaction failed: %+v", nested)
	}
	if ids, ok := preview["keyIds"].([]any); !ok || len(ids) != 2 {
		t.Fatalf("expected non-secret keyIds preserved, got %#v", preview["keyIds"])
	}
}

// TestToolRiskTableMatchesHarnessToolsExact 强制守卫 P1-4：
// toolRiskTable 键集合必须与 HarnessTools 工具名集合 100% 精确相等（零多零少）。
func TestToolRiskTableMatchesHarnessToolsExact(t *testing.T) {
	toolSet := make(map[string]struct{}, len(HarnessTools))
	for _, tm := range HarnessTools {
		toolSet[tm.Name] = struct{}{}
		if _, ok := toolRiskTable[tm.Name]; !ok {
			t.Errorf("HarnessTools tool %q is missing from toolRiskTable", tm.Name)
		}
	}
	for name := range toolRiskTable {
		if _, ok := toolSet[name]; !ok {
			t.Errorf("toolRiskTable contains unknown/phantom tool %q not present in HarnessTools", name)
		}
	}
	if len(toolRiskTable) != len(HarnessTools) {
		t.Fatalf("len(toolRiskTable)=%d != len(HarnessTools)=%d", len(toolRiskTable), len(HarnessTools))
	}

	// 关键工具抽查
	if got := ToolRiskProfile("engine_set_enabled"); got.RiskLevel != string(approval.RiskHigh) {
		t.Fatalf("engine_set_enabled risk = %+v, want L2_HIGH", got)
	}
	if got := ToolRiskProfile("provider_create"); got.RiskLevel != string(approval.RiskLow) || !got.DynamicRisk {
		t.Fatalf("provider_create risk = %+v, want L1_LOW + DynamicRisk=true", got)
	}
	for _, readTool := range []string{
		"monitor_snapshot", "trace_dates", "trace_diagnose", "trace_session",
		"combo_get", "quickslot_get", "engine_guide", "engine_config",
		"approval_list", "approval_status", "approval_wait",
	} {
		if got := ToolRiskProfile(readTool); got.RiskLevel != string(approval.RiskReadOnly) {
			t.Errorf("read-only tool %q risk = %+v, want L0_READ", readTool, got)
		}
	}
}

// TestErrorCodeDocsMatchesErrCodeStatus 强制守卫 P1-4：
// ErrorCodeDocs 必须与 ErrCodeStatus 键集合及状态码 100% 精确一致。
func TestErrorCodeDocsMatchesErrCodeStatus(t *testing.T) {
	docMap := make(map[string]ErrorCodeDoc, len(ErrorCodeDocs))
	for _, d := range ErrorCodeDocs {
		if _, dup := docMap[d.Code]; dup {
			t.Errorf("duplicate error code %q in ErrorCodeDocs", d.Code)
		}
		docMap[d.Code] = d
		wantStatus, ok := ErrCodeStatus[d.Code]
		if !ok {
			t.Errorf("ErrorCodeDocs contains unknown code %q not in ErrCodeStatus", d.Code)
			continue
		}
		if d.Status != wantStatus {
			t.Errorf("ErrorCodeDocs[%q].Status = %d, want %d", d.Code, d.Status, wantStatus)
		}
	}
	for code := range ErrCodeStatus {
		if _, ok := docMap[code]; !ok {
			t.Errorf("ErrCodeStatus code %q is missing from ErrorCodeDocs", code)
		}
	}
}

func TestApprovalGate_ToolsCountAndMetadataConsistency(t *testing.T) {
	svc := newMMEnv(t).Svc
	r := chi.NewRouter()
	svc.RegisterRoutes(r)

	// 1. /api/harness/schema
	reqSchema := httptest.NewRequest(http.MethodGet, "/api/harness/schema", nil)
	reqSchema.Host = "127.0.0.1:20102"
	wSchema := httptest.NewRecorder()
	r.ServeHTTP(wSchema, reqSchema)
	if wSchema.Code != http.StatusOK {
		t.Fatalf("schema status=%d", wSchema.Code)
	}
	var schemaEnv struct {
		OK   bool          `json:"ok"`
		Data HarnessSchema `json:"data"`
	}
	if err := json.NewDecoder(wSchema.Body).Decode(&schemaEnv); err != nil {
		t.Fatalf("decode schema failed: %v", err)
	}
	if len(schemaEnv.Data.Tools) != 77 {
		t.Fatalf("expected 77 tools in schema, got %d", len(schemaEnv.Data.Tools))
	}
	if len(schemaEnv.Data.ErrorCodes) != len(ErrCodeStatus) {
		t.Fatalf("expected %d errorCodes in schema, got %d", len(ErrCodeStatus), len(schemaEnv.Data.ErrorCodes))
	}

	// 2. MCP tools/list 包含 riskLevel / dynamicRisk / annotations
	mcpBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	})
	reqMCP := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(mcpBody))
	reqMCP.Host = "127.0.0.1:20102"
	wMCP := httptest.NewRecorder()
	r.ServeHTTP(wMCP, reqMCP)
	if wMCP.Code != http.StatusOK {
		t.Fatalf("mcp tools/list status=%d", wMCP.Code)
	}
	var mcpResp struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				RiskLevel   string         `json:"riskLevel"`
				DynamicRisk bool           `json:"dynamicRisk"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(wMCP.Body).Decode(&mcpResp); err != nil {
		t.Fatalf("decode mcp tools/list failed: %v", err)
	}
	if len(mcpResp.Result.Tools) != 77 {
		t.Fatalf("expected 77 tools in mcp tools/list, got %d", len(mcpResp.Result.Tools))
	}
	for _, mt := range mcpResp.Result.Tools {
		want := ToolRiskProfile(mt.Name)
		if mt.RiskLevel != want.RiskLevel || mt.DynamicRisk != want.DynamicRisk {
			t.Errorf("mcp tools/list %q risk=(%s,%v), want (%s,%v)", mt.Name, mt.RiskLevel, mt.DynamicRisk, want.RiskLevel, want.DynamicRisk)
		}
		if mt.Annotations == nil || mt.Annotations["riskLevel"] != want.RiskLevel {
			t.Errorf("mcp tools/list %q missing annotations riskLevel: %+v", mt.Name, mt.Annotations)
		}
	}

	// 3. GET /api/harness 根响应包含 endpoints.approvals
	reqRoot := httptest.NewRequest(http.MethodGet, "/api/harness", nil)
	reqRoot.Host = "127.0.0.1:20102"
	wRoot := httptest.NewRecorder()
	r.ServeHTTP(wRoot, reqRoot)
	if wRoot.Code != http.StatusOK {
		t.Fatalf("root status=%d", wRoot.Code)
	}
	var rootEnv struct {
		OK   bool `json:"ok"`
		Data struct {
			Endpoints map[string]any `json:"endpoints"`
		} `json:"data"`
	}
	if err := json.NewDecoder(wRoot.Body).Decode(&rootEnv); err != nil {
		t.Fatalf("decode root failed: %v", err)
	}
	if _, ok := rootEnv.Data.Endpoints["approvals"]; !ok {
		t.Fatalf("GET /api/harness endpoints missing approvals: %+v", rootEnv.Data.Endpoints)
	}
}
