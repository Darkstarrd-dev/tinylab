package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
)

func attachBatch2Broker(t *testing.T, svc *Service) (*approval.Broker, <-chan approval.Event, func()) {
	t.Helper()
	broker := approval.NewBroker(approval.BrokerOptions{Timeout: 5 * time.Second})
	svc.SetApprovalBroker(broker)
	ch, unsub := broker.Subscribe()
	return broker, ch, unsub
}

func waitNextApproval(t *testing.T, ch <-chan approval.Event) approval.UIRequest {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Request != nil && ev.Type == "approval-required" {
				return *ev.Request
			}
		case <-timeout:
			t.Fatal("timeout waiting for approval-required event")
		}
	}
}

func assertNoPendingApproval(t *testing.T, broker *approval.Broker) {
	t.Helper()
	for _, item := range broker.List(50) {
		if item.Status == approval.StatusPending {
			t.Fatalf("expected no pending approval after precheck failure, found %s (%s)", item.ApprovalID, item.ToolName)
		}
	}
}

func mcpCall(t *testing.T, env *testEnv, name string, args map[string]any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	return doHarnessRequest(t, env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}, "")
}

func TestBatch2_DiscoveryAndEngineAlignment(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{})
	wantCount := len(HarnessTools)
	if wantCount != 66 {
		t.Fatalf("expected 66 harness tools after Batch 2, got %d", wantCount)
	}

	// /.well-known/ai.json
	w, wk := doHarnessRequest(t, env, http.MethodGet, "/.well-known/ai.json", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("well-known status=%d body=%s", w.Code, w.Body.String())
	}
	wkData := wk["data"].(map[string]any)
	if int(wkData["tools"].(float64)) != wantCount {
		t.Fatalf("well-known tools=%v want %d", wkData["tools"], wantCount)
	}

	// /api/harness root
	w, root := doHarnessRequest(t, env, http.MethodGet, "/api/harness", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("root status=%d body=%s", w.Code, root["error"])
	}
	rootData := root["data"].(map[string]any)
	if int(rootData["toolsCount"].(float64)) != wantCount {
		t.Fatalf("root toolsCount=%v want %d", rootData["toolsCount"], wantCount)
	}

	// /api/harness/schema
	w, schema := doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("schema status=%d body=%s", w.Code, w.Body.String())
	}
	schemaTools := schema["data"].(map[string]any)["tools"].([]any)
	if len(schemaTools) != wantCount {
		t.Fatalf("schema tools len=%d want %d", len(schemaTools), wantCount)
	}

	// MCP tools/list + engine_set_enabled 完整对齐检查
	w, mcpResp := doHarnessRequest(t, env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("mcp tools/list status=%d body=%s", w.Code, w.Body.String())
	}
	mcpTools := mcpResp["result"].(map[string]any)["tools"].([]any)
	if len(mcpTools) != wantCount {
		t.Fatalf("mcp tools/list len=%d want %d", len(mcpTools), wantCount)
	}

	foundEngineSetEnabled := false
	for _, raw := range mcpTools {
		tm := raw.(map[string]any)
		if tm["name"] == "engine_set_enabled" {
			foundEngineSetEnabled = true
			if tm["riskLevel"] != string(approval.RiskHigh) {
				t.Fatalf("engine_set_enabled riskLevel=%v want %s", tm["riskLevel"], approval.RiskHigh)
			}
		}
	}
	if !foundEngineSetEnabled {
		t.Fatal("engine_set_enabled missing from MCP tools/list")
	}
}

func TestBatch2_ProvidersAndKeys_NormalAndSecretRedaction(t *testing.T) {
	const tempSecret = "sk-temp-validate-SUPER-SECRET-9876"
	const storedSecret = "sk-stored-key-SUPER-SECRET-1234"

	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") == "Bearer "+tempSecret {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/v1/chat/completions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeUpstream.Close()

	env := newTestEnv(t, testEnvOpts{})
	cfg := env.Reg.Config()
	cfg.Providers = []config.Provider{
		{
			ID:       "p1",
			Name:     "P1",
			Prefix:   "p1",
			BaseURL:  "https://p1.example.com",
			IsActive: true,
			Keys: []config.Key{
				{ID: "k1", Name: "K1", Key: storedSecret, IsActive: true},
				{ID: "k2", Name: "K2", Key: "sk-second-key-5678", IsActive: true},
			},
			Models: []config.ModelDef{{ID: "m1"}},
		},
		{
			ID:       "p2",
			Name:     "P2",
			Prefix:   "p2",
			BaseURL:  "https://p2.example.com",
			IsActive: true,
		},
		{
			ID:       "jethub-demo",
			Name:     "JetHub Demo",
			Prefix:   "jh",
			APIType:  "jethub",
			BaseURL:  "https://jethub.example.com",
			IsActive: true,
			Keys:     []config.Key{{ID: "jk1", Name: "JK1", Key: "sk-jethub-secret", IsActive: true}},
		},
	}
	env.Reg.Reload(&cfg)

	// 1. provider_reorder (REST + MCP)
	w, resp := doHarnessRequest(t, env, http.MethodPut, "/api/harness/providers/p2/reorder", map[string]any{"index": 1}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("REST provider_reorder failed: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), storedSecret) {
		t.Fatalf("provider_reorder leaked plaintext key: %s", w.Body.String())
	}
	if env.Reg.ListProviders()[0].ID != "p2" {
		t.Fatalf("expected p2 first after reorder, got %s", env.Reg.ListProviders()[0].ID)
	}
	_ = resp

	w, mcpOut := mcpCall(t, env, "provider_reorder", map[string]any{"id": "p1", "index": 1})
	if w.Code != http.StatusOK || mcpOut["result"].(map[string]any)["isError"] == true {
		t.Fatalf("MCP provider_reorder failed: %d %v", w.Code, mcpOut)
	}
	if env.Reg.ListProviders()[0].ID != "p1" {
		t.Fatalf("expected p1 first after MCP reorder, got %s", env.Reg.ListProviders()[0].ID)
	}

	// 2. provider_validate: allowPrivate=false 拦截回环；allowPrivate=true 通过且零明文泄露
	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/validate", map[string]any{
		"baseUrl":      fakeUpstream.URL,
		"apiKey":       tempSecret,
		"allowPrivate": false,
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("provider_validate blocked status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), tempSecret) {
		t.Fatalf("provider_validate leaked temp apiKey on block: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"valid":false`) {
		t.Fatalf("expected valid=false when allowPrivate=false: %s", w.Body.String())
	}

	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/validate", map[string]any{
		"baseUrl":      fakeUpstream.URL,
		"apiKey":       tempSecret,
		"allowPrivate": true,
	}, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"valid":true`) {
		t.Fatalf("provider_validate allowPrivate=true failed: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), tempSecret) {
		t.Fatalf("provider_validate leaked temp apiKey on success: %s", w.Body.String())
	}

	// MCP provider_validate 失败路径也不泄露明文
	w, mcpVal := mcpCall(t, env, "provider_validate", map[string]any{
		"baseUrl":      fakeUpstream.URL,
		"apiKey":       tempSecret + "-bad",
		"allowPrivate": true,
	})
	rawVal, _ := json.Marshal(mcpVal)
	if w.Code != http.StatusOK || strings.Contains(string(rawVal), tempSecret) {
		t.Fatalf("MCP provider_validate failed or leaked secret: %d %s", w.Code, string(rawVal))
	}

	// 3. key_state：写入包含明文的 modelErrors，验证被脱敏且状态为 cooldown
	ks := env.Reg.GetKeyState("p1", "k1")
	ks.Lock()
	ks.BackoffLevel = 2
	ks.ModelLocks = map[string]time.Time{"m1": time.Now().Add(time.Minute)}
	ks.ModelStatus = map[string]string{"m1": "cooldown"}
	ks.ModelErrors = map[string]string{"m1": "bad key " + storedSecret}
	ks.Unlock()

	w, stateResp := doHarnessRequest(t, env, http.MethodGet, "/api/harness/providers/p1/keys/k1/state", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("REST key_state failed: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), storedSecret) {
		t.Fatalf("REST key_state leaked plaintext key: %s", w.Body.String())
	}
	stateData := stateResp["data"].(map[string]any)
	if stateData["status"] != "cooldown" {
		t.Fatalf("expected cooldown status, got %v", stateData["status"])
	}

	// 4. key_activate：重置冷却并钉选；FreeHub 被 403 FREEHUB_READ_ONLY 拦截
	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/jethub-demo/keys/jk1/activate", nil, "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), ErrCodeFreeHubReadOnly) {
		t.Fatalf("expected FREEHUB_READ_ONLY for jethub key_activate, got %d %s", w.Code, w.Body.String())
	}

	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/p1/keys/k1/activate", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("REST key_activate failed: %d %s", w.Code, w.Body.String())
	}
	if env.Sel.ManualKey("p1") != "k1" {
		t.Fatalf("expected manual pin k1, got %q", env.Sel.ManualKey("p1"))
	}
	w, stateAfter := doHarnessRequest(t, env, http.MethodGet, "/api/harness/providers/p1/keys/k1/state", nil, "")
	if w.Code != http.StatusOK || stateAfter["data"].(map[string]any)["status"] != "active" {
		t.Fatalf("expected active after key_activate, got %d %v", w.Code, stateAfter)
	}

	// readOnly 守卫检查
	rc := env.Svc.Runtime()
	rc.ReadOnly = true
	env.Svc.SetRuntimeConfig(rc)
	w, _ = doHarnessRequest(t, env, http.MethodPut, "/api/harness/providers/p1/reorder", map[string]any{"index": 1}, "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), ErrCodeReadOnlyMode) {
		t.Fatalf("expected READ_ONLY_MODE on provider_reorder, got %d %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/p1/keys/k1/activate", nil, "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), ErrCodeReadOnlyMode) {
		t.Fatalf("expected READ_ONLY_MODE on key_activate, got %d %s", w.Code, w.Body.String())
	}
}

func TestBatch2_L2ApprovalGates_DualProtocol(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{})
	broker, ch, unsub := attachBatch2Broker(t, env.Svc)
	defer unsub()

	cfg := env.Reg.Config()
	cfg.Providers = []config.Provider{
		{
			ID:       "p1",
			Name:     "P1",
			Prefix:   "p1",
			BaseURL:  "https://p1.example.com",
			IsActive: true,
			Models:   []config.ModelDef{{ID: "m1"}, {ID: "m2"}},
		},
		{
			ID:       "le-1",
			Name:     "LocalEngine",
			Prefix:   "le-1",
			APIType:  config.APITypeLocalEngine,
			IsActive: true,
		},
	}
	cfg.LocalEngines = config.LocalEnginesConfig{
		Enabled: true,
		Engines: map[string]config.EngineSpec{
			"eng-a": {ID: "eng-a", Host: "127.0.0.1", Port: 19991, Executable: "fake.exe"},
		},
	}
	cfg.Combos = []config.Combo{
		{ID: "cb-1", Name: "cb1", Strategy: "fallback", Models: []string{"p1/m1", "gone/bad"}},
	}
	cfg.QuickSlots = []config.QuickSlot{
		{ID: "qs-1", Name: "qs1", Models: []string{"p1/m1", "gone/bad"}, SelectedIndex: 0},
	}
	cfg.QuickSlotPresets = []config.QuickSlotPreset{
		{
			Name:  "preset-a",
			Slots: []config.QuickSlotPresetSlot{{QsID: "qs-1", Models: []string{"p1/m2", "p1/m1"}, SelectedIndex: 0}},
		},
	}
	env.Reg.Reload(&cfg)

	// 1. 不存在目标在审批前预检失败，不弹窗
	w, _ := doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/le-1/local-engine/bind", map[string]any{"engineId": "missing-eng"}, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing engine, got %d %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/quickslots/presets/no-such/apply", nil, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing preset apply, got %d %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, http.MethodDelete, "/api/harness/quickslots/presets/no-such", nil, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing preset delete, got %d %s", w.Code, w.Body.String())
	}
	assertNoPendingApproval(t, broker)

	// Helper：验证拒绝拦截与批准执行
	testApproveDeny := func(name string, trigger func() (int, string), wantApproveOK func()) {
		t.Helper()
		// Deny
		errCh := make(chan struct {
			code int
			body string
		}, 1)
		go func() {
			c, b := trigger()
			errCh <- struct {
				code int
				body string
			}{c, b}
		}()
		req := waitNextApproval(t, ch)
		if req.ToolName != name || req.Risk != approval.RiskHigh {
			t.Fatalf("unexpected approval req: %+v", req)
		}
		if _, err := broker.Resolve(req.ApprovalID, false, req.UIConfirmNonce, "denied by test", true); err != nil {
			t.Fatalf("resolve deny failed: %v", err)
		}
		res := <-errCh
		if !strings.Contains(res.body, ErrCodeApprovalDenied) {
			t.Fatalf("%s deny expected APPROVAL_DENIED, got code=%d body=%s", name, res.code, res.body)
		}

		// Approve
		go func() {
			c, b := trigger()
			errCh <- struct {
				code int
				body string
			}{c, b}
		}()
		req = waitNextApproval(t, ch)
		if _, err := broker.Resolve(req.ApprovalID, true, req.UIConfirmNonce, "approved by test", true); err != nil {
			t.Fatalf("resolve approve failed: %v", err)
		}
		res = <-errCh
		if res.code != http.StatusOK || strings.Contains(res.body, `"isError":true`) {
			t.Fatalf("%s approve failed: code=%d body=%s", name, res.code, res.body)
		}
		wantApproveOK()
	}

	// provider_bind_local_engine (REST)
	testApproveDeny("provider_bind_local_engine", func() (int, string) {
		w, _ := doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers/le-1/local-engine/bind", map[string]any{"engineId": "eng-a"}, "")
		return w.Code, w.Body.String()
	}, func() {
		if env.Reg.Config().LocalEngines.Engines["eng-a"].ProviderID != "le-1" {
			t.Fatal("expected eng-a bound to le-1")
		}
	})

	// combo_cleanup (MCP)
	testApproveDeny("combo_cleanup", func() (int, string) {
		w, _ := mcpCall(t, env, "combo_cleanup", map[string]any{})
		return w.Code, w.Body.String()
	}, func() {
		cb, _ := env.Reg.GetComboByID("cb-1")
		if len(cb.Models) != 1 || cb.Models[0] != "p1/m1" {
			t.Fatalf("expected stale combo ref removed, got %v", cb.Models)
		}
	})

	// quickslot_cleanup (REST)
	testApproveDeny("quickslot_cleanup", func() (int, string) {
		w, _ := doHarnessRequest(t, env, http.MethodPost, "/api/harness/quickslots/cleanup", nil, "")
		return w.Code, w.Body.String()
	}, func() {
		qs, _ := env.Reg.GetQuickSlot("qs-1")
		if len(qs.Models) != 1 || qs.Models[0] != "p1/m1" {
			t.Fatalf("expected stale quickslot ref removed, got %v", qs.Models)
		}
	})

	// quickslot_preset_apply (MCP)
	testApproveDeny("quickslot_preset_apply", func() (int, string) {
		w, _ := mcpCall(t, env, "quickslot_preset_apply", map[string]any{"id": "preset-a"})
		return w.Code, w.Body.String()
	}, func() {
		qs, _ := env.Reg.GetQuickSlot("qs-1")
		if len(qs.Models) != 2 || qs.Models[0] != "p1/m2" {
			t.Fatalf("expected preset-a applied, got %v", qs.Models)
		}
	})

	// quickslot_preset_delete (REST)
	testApproveDeny("quickslot_preset_delete", func() (int, string) {
		w, _ := doHarnessRequest(t, env, http.MethodDelete, "/api/harness/quickslots/presets/preset-a", nil, "")
		return w.Code, w.Body.String()
	}, func() {
		if len(env.Reg.ListQuickSlotPresets()) != 0 {
			t.Fatal("expected preset-a deleted")
		}
	})
}

func TestBatch2_CombosSpeedAndQuickSlotPresets(t *testing.T) {
	fakeSpeedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello world\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":20}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer fakeSpeedSrv.Close()

	env := newTestEnv(t, testEnvOpts{})
	cfg := env.Reg.Config()
	cfg.Providers = []config.Provider{{
		ID:                  "p1",
		Name:                "P1",
		Prefix:              "p1",
		BaseURL:             fakeSpeedSrv.URL,
		IsActive:            true,
		AllowPrivateNetwork: true,
		Keys:                []config.Key{{ID: "k1", Name: "K1", Key: "sk-speed-secret", IsActive: true}},
		Models:              []config.ModelDef{{ID: "m1"}, {ID: "m2"}},
	}}
	cfg.Combos = []config.Combo{{
		ID:       "cb-speed",
		Name:     "cb-speed",
		Strategy: "fallback",
		Models:   []string{"p1/m1"},
	}}
	cfg.QuickSlots = []config.QuickSlot{{
		ID:            "qs-sel",
		Name:          "qs-sel",
		Models:        []string{"p1/m1", "p1/m2"},
		SelectedIndex: 0,
	}}
	env.Reg.Reload(&cfg)

	// 1. combo_speed_test + combo_speed_results
	w, speedResp := doHarnessRequest(t, env, http.MethodPost, "/api/harness/combos/cb-speed/speed-test", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("combo_speed_test failed: %d %s", w.Code, w.Body.String())
	}
	if int(speedResp["data"].(map[string]any)["ok"].(float64)) != 1 {
		t.Fatalf("expected 1 ok result, got %v", speedResp["data"])
	}
	w, resResp := doHarnessRequest(t, env, http.MethodGet, "/api/harness/combos/cb-speed/speed-results", nil, "")
	if w.Code != http.StatusOK || resResp["data"].(map[string]any)["results"] == nil {
		t.Fatalf("combo_speed_results failed: %d %s", w.Code, w.Body.String())
	}

	// 2. quickslot_select 切换并验证即时重路由通知
	_, routeCh := env.Reg.WatchQuickSlot("qs-sel")

	w, selResp := doHarnessRequest(t, env, http.MethodPatch, "/api/harness/quickslots/qs-sel/selected-index", map[string]any{"selectedIndex": 1}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("quickslot_select failed: %d %s", w.Code, w.Body.String())
	}
	if int(selResp["data"].(map[string]any)["selectedIndex"].(float64)) != 1 {
		t.Fatalf("expected selectedIndex=1, got %v", selResp["data"])
	}
	select {
	case <-routeCh:
	case <-time.After(time.Second):
		t.Fatal("expected quickslot reroute watch channel closed on quickslot_select")
	}

	// 3. quickslot_preset_save + quickslot_preset_list (REST + MCP)
	w, _ = doHarnessRequest(t, env, http.MethodPost, "/api/harness/quickslots/presets", map[string]any{"name": "saved-1"}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("quickslot_preset_save failed: %d %s", w.Code, w.Body.String())
	}
	w, listResp := doHarnessRequest(t, env, http.MethodGet, "/api/harness/quickslots/presets", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("quickslot_preset_list failed: %d %s", w.Code, w.Body.String())
	}
	presets := listResp["data"].(map[string]any)["presets"].([]any)
	if len(presets) != 1 {
		t.Fatalf("expected 1 preset, got %d", len(presets))
	}

	// 参数校验错误路径
	if _, apiErr := env.Svc.CallToolContext(context.Background(), "quickslot_preset_save", map[string]any{"name": "   "}); apiErr == nil || apiErr.Code != ErrCodeValidation {
		t.Fatalf("expected VALIDATION_ERROR for empty preset name, got %v", apiErr)
	}
	if _, apiErr := env.Svc.CallToolContext(context.Background(), "quickslot_select", map[string]any{"id": "qs-sel"}); apiErr == nil || apiErr.Code != ErrCodeValidation {
		t.Fatalf("expected VALIDATION_ERROR for missing selectedIndex, got %v", apiErr)
	}
}
