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

	// 在后台批准
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = broker.Resolve(aprID, true, nonce, "approved in test", true)
	}()

	// approval_wait 拿到执行结果
	waitRes, err := svc.ApprovalWait(context.Background(), aprID, 5)
	if err != nil {
		t.Fatalf("ApprovalWait failed: %v", err)
	}
	aprObj, _ := waitRes["approval"].(*approval.Request)
	if aprObj == nil || aprObj.Status != approval.StatusApproved {
		t.Fatalf("expected approved status, got %+v", waitRes)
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

	// 1. provider_update 不改 allowPrivateNetwork -> L1 放行
	_, _ = svc.ProviderCreate(config.Provider{
		ID:      "p-dyn",
		Name:    "Dyn",
		Prefix:  "pdyn",
		BaseURL: "https://api.example.com/v1",
		APIType: "openai",
	})
	newName := "Dyn Renamed"
	if _, err := svc.ProviderUpdateApproved(context.Background(), "p-dyn", ProviderPatch{Name: &newName}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err != nil {
		t.Fatalf("expected L1 provider_update to pass without UI, got %v", err)
	}

	// 2. provider_update 开启 allowPrivateNetwork -> L2 拦截（无 UI 返回 APPROVAL_NO_UI_CLIENT）
	allowPriv := true
	if _, err := svc.ProviderUpdateApproved(context.Background(), "p-dyn", ProviderPatch{AllowPrivateNetwork: &allowPriv}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeApprovalNoUIClient {
		t.Fatalf("expected APPROVAL_NO_UI_CLIENT for allowPrivateNetwork=true, got %v", err)
	}

	// 3. engine_upsert 创建新引擎 -> L3 拦截
	if _, err := svc.EngineUpsertApproved(context.Background(), "eng-1", config.EngineSpec{
		ID:         "eng-1",
		Executable: "/usr/bin/echo",
		Args:       []string{"hello"},
	}, ApprovalWaitOptions{Source: "mcp", Wait: true}); err == nil || err.Code != ErrCodeApprovalNoUIClient {
		t.Fatalf("expected APPROVAL_NO_UI_CLIENT for new engine_upsert, got %v", err)
	}

	// 4. SanitizeArgsPreview 脱敏检查
	preview := SanitizeArgsPreview(map[string]any{
		"apiKey":   "sk-secret-123",
		"password": "my-password",
		"token":    "bearer-tok",
		"nested":   map[string]any{"secretKey": "abc"},
		"safe":     "ok",
	}).(map[string]any)
	if preview["apiKey"] != "***" || preview["password"] != "***" || preview["token"] != "***" || preview["safe"] != "ok" {
		t.Fatalf("redaction failed: %+v", preview)
	}
	if preview["nested"].(map[string]any)["secretKey"] != "***" {
		t.Fatalf("nested redaction failed: %+v", preview["nested"])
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
	if len(schemaEnv.Data.Tools) != 52 {
		t.Fatalf("expected 52 tools in schema, got %d", len(schemaEnv.Data.Tools))
	}

	// 2. MCP tools/list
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
			Tools []ToolMeta `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(wMCP.Body).Decode(&mcpResp); err != nil {
		t.Fatalf("decode mcp tools/list failed: %v", err)
	}
	if len(mcpResp.Result.Tools) != 52 {
		t.Fatalf("expected 52 tools in mcp tools/list, got %d", len(mcpResp.Result.Tools))
	}
}
