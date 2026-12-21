package harness

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

func boolPtr(v bool) *bool       { return &v }
func intPtr(v int) *int          { return &v }
func strPtr(v string) *string    { return &v }
func strsPtr(v []string) *[]string { return &v }

// TestHarnessComboCRUDAndReorder 覆盖 Combo 完整生命周期：增删改查、组合级与单模型级开关、
// 组内模型重排、组合列表重排、删 Combo 自动清理 QuickSlot 陈旧引用。
func TestHarnessComboCRUDAndReorder(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{})
	svc := env.Svc

	// 初始为空。
	list, apiErr := svc.ComboList()
	if apiErr != nil || len(list) != 0 {
		t.Fatalf("initial ComboList = (%v, %v), want empty", list, apiErr)
	}

	// 创建两个 Combo。
	c1, apiErr := svc.ComboCreate(ComboCreateRequest{
		ID:       "cb-1",
		Name:     "fast-chat",
		Strategy: "fallback",
		Models:   []string{"tp/chat-a", "tp/chat-b"},
	})
	if apiErr != nil {
		t.Fatalf("ComboCreate c1 failed: %v", apiErr)
	}
	if c1.ID != "cb-1" || c1.Strategy != "fallback" || len(c1.Models) != 2 {
		t.Fatalf("unexpected c1: %+v", c1)
	}

	c2, apiErr := svc.ComboCreate(ComboCreateRequest{
		Name:   "smart-chat",
		Models: []string{"tp/chat-b"},
	})
	if apiErr != nil {
		t.Fatalf("ComboCreate c2 failed: %v", apiErr)
	}
	if c2.ID == "" || c2.Strategy != "fallback" {
		t.Fatalf("c2 auto defaults wrong: %+v", c2)
	}

	// 重名/重 ID/非法策略均被拦截。
	if _, err := svc.ComboCreate(ComboCreateRequest{Name: "fast-chat"}); err == nil || err.Code != ErrCodeConflict {
		t.Fatalf("duplicate name = %v, want CONFLICT", err)
	}
	if _, err := svc.ComboCreate(ComboCreateRequest{ID: "cb-1", Name: "other"}); err == nil || err.Code != ErrCodeConflict {
		t.Fatalf("duplicate id = %v, want CONFLICT", err)
	}
	if _, err := svc.ComboCreate(ComboCreateRequest{Name: "bad-st", Strategy: "bogus"}); err == nil || err.Code != ErrCodeValidation {
		t.Fatalf("bad strategy = %v, want VALIDATION_ERROR", err)
	}

	// ComboGet。
	got, apiErr := svc.ComboGet("cb-1")
	if apiErr != nil || got.Name != "fast-chat" {
		t.Fatalf("ComboGet = (%+v, %v)", got, apiErr)
	}
	if _, err := svc.ComboGet("no-such"); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("ComboGet missing = %v, want NOT_FOUND", err)
	}

	// ComboUpdate：重排组内模型 + 开关单模型 + 开关整个 Combo + 改策略。
	updated, apiErr := svc.ComboUpdate("cb-1", ComboPatch{
		Strategy:       strPtr("round-robin"),
		Models:         strsPtr([]string{"tp/chat-b", "tp/chat-a"}),
		DisabledModels: strsPtr([]string{"tp/chat-a"}),
		Disabled:       boolPtr(true),
	})
	if apiErr != nil {
		t.Fatalf("ComboUpdate failed: %v", apiErr)
	}
	if updated.Strategy != "round-robin" || !updated.Disabled ||
		!reflect.DeepEqual(updated.Models, []string{"tp/chat-b", "tp/chat-a"}) ||
		!reflect.DeepEqual(updated.DisabledModels, []string{"tp/chat-a"}) {
		t.Fatalf("ComboUpdate result mismatch: %+v", updated)
	}

	// 再建 c3，测试 ComboReorder（部分指定 ids：未列出的保留在末尾）。
	c3, apiErr := svc.ComboCreate(ComboCreateRequest{Name: "third-chat"})
	if apiErr != nil {
		t.Fatalf("ComboCreate c3: %v", apiErr)
	}
	reordered, apiErr := svc.ComboReorder([]string{c3.ID, "cb-1"})
	if apiErr != nil {
		t.Fatalf("ComboReorder failed: %v", apiErr)
	}
	gotOrder := []string{reordered[0].ID, reordered[1].ID, reordered[2].ID}
	wantOrder := []string{c3.ID, "cb-1", c2.ID}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("ComboReorder order = %v, want %v", gotOrder, wantOrder)
	}
	// 非法 reorder：空 / 重复 / 未知 ID。
	if _, err := svc.ComboReorder(nil); err == nil || err.Code != ErrCodeValidation {
		t.Fatalf("empty reorder = %v, want VALIDATION_ERROR", err)
	}
	if _, err := svc.ComboReorder([]string{"cb-1", "cb-1"}); err == nil || err.Code != ErrCodeValidation {
		t.Fatalf("dup reorder = %v, want VALIDATION_ERROR", err)
	}
	if _, err := svc.ComboReorder([]string{"nope"}); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("unknown reorder = %v, want NOT_FOUND", err)
	}

	// 建立引用 cb-1（fast-chat）的 QuickSlot，删除 cb-1 后该引用自动清理，存活模型 tp/gpt-4o 保留。
	qs, apiErr := svc.QuickSlotCreate(QuickSlotCreateRequest{
		ID:     "qs-ref",
		Name:   "slot-ref",
		Models: []string{"fast-chat", "tp/gpt-4o"},
	})
	if apiErr != nil {
		t.Fatalf("QuickSlotCreate: %v", apiErr)
	}
	if _, apiErr := svc.ComboDelete("cb-1"); apiErr != nil {
		t.Fatalf("ComboDelete: %v", apiErr)
	}
	qsAfter, apiErr := svc.QuickSlotGet(qs.ID)
	if apiErr != nil {
		t.Fatalf("QuickSlotGet after combo delete: %v", apiErr)
	}
	if !reflect.DeepEqual(qsAfter.Models, []string{"tp/gpt-4o"}) {
		t.Fatalf("QuickSlot stale combo ref not swept: %v", qsAfter.Models)
	}
}

// TestHarnessQuickSlotCRUDAndReorder 覆盖 QuickSlot 完整生命周期：增删改查、
// 槽位级与单模型级开关、槽内模型重排并跟随选中模型、selectedIndex/selectedModel 切换、
// 槽位列表重排并重赋 1..N order。
func TestHarnessQuickSlotCRUDAndReorder(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{})
	svc := env.Svc

	q1, apiErr := svc.QuickSlotCreate(QuickSlotCreateRequest{
		ID:            "qs-1",
		Name:          "primary",
		Models:        []string{"tp/m1", "tp/m2", "tp/m3"},
		SelectedModel: strPtr("tp/m2"),
	})
	if apiErr != nil {
		t.Fatalf("QuickSlotCreate q1: %v", apiErr)
	}
	if q1.Order != 1 || q1.SelectedIndex != 1 || q1.SelectedModel != "tp/m2" {
		t.Fatalf("q1 unexpected: %+v", q1)
	}

	q2, apiErr := svc.QuickSlotCreate(QuickSlotCreateRequest{
		ID:     "qs-2",
		Name:   "secondary",
		Models: []string{"tp/m1"},
	})
	if apiErr != nil {
		t.Fatalf("QuickSlotCreate q2: %v", apiErr)
	}
	if q2.Order != 2 {
		t.Fatalf("q2 auto order = %d, want 2", q2.Order)
	}

	// 重排 q1 内部模型：原选中 tp/m2 移到 index 2，selectedIndex 应自动跟随为 2。
	q1Upd, apiErr := svc.QuickSlotUpdate("qs-1", QuickSlotPatch{
		Models:         strsPtr([]string{"tp/m3", "tp/m1", "tp/m2"}),
		Disabled:       boolPtr(true),
		DisabledModels: strsPtr([]string{"tp/m3"}),
	})
	if apiErr != nil {
		t.Fatalf("QuickSlotUpdate reorder models: %v", apiErr)
	}
	if q1Upd.SelectedIndex != 2 || q1Upd.SelectedModel != "tp/m2" || !q1Upd.Disabled ||
		!reflect.DeepEqual(q1Upd.DisabledModels, []string{"tp/m3"}) {
		t.Fatalf("q1Upd mismatch: %+v", q1Upd)
	}

	// 通过 selectedModel 切换活跃模型；不存在的模型报 422。
	q1Sel, apiErr := svc.QuickSlotUpdate("qs-1", QuickSlotPatch{
		SelectedModel: strPtr("tp/m1"),
		Disabled:      boolPtr(false),
	})
	if apiErr != nil || q1Sel.SelectedIndex != 1 || q1Sel.SelectedModel != "tp/m1" || q1Sel.Disabled {
		t.Fatalf("q1Sel switch failed: (%+v, %v)", q1Sel, apiErr)
	}
	if _, err := svc.QuickSlotUpdate("qs-1", QuickSlotPatch{SelectedModel: strPtr("tp/missing")}); err == nil || err.Code != ErrCodeValidation {
		t.Fatalf("missing selectedModel = %v, want VALIDATION_ERROR", err)
	}

	// selectedIndex 越界自动钳制。
	q1Clamp, apiErr := svc.QuickSlotUpdate("qs-1", QuickSlotPatch{SelectedIndex: intPtr(99)})
	if apiErr != nil || q1Clamp.SelectedIndex != 2 {
		t.Fatalf("selectedIndex clamp = (%+v, %v), want 2", q1Clamp, apiErr)
	}

	// QuickSlotReorder：把 qs-2 排在 qs-1 前，Order 重赋 1, 2。
	reordered, apiErr := svc.QuickSlotReorder([]string{"qs-2", "qs-1"})
	if apiErr != nil {
		t.Fatalf("QuickSlotReorder: %v", apiErr)
	}
	if len(reordered) != 2 || reordered[0].ID != "qs-2" || reordered[0].Order != 1 ||
		reordered[1].ID != "qs-1" || reordered[1].Order != 2 {
		t.Fatalf("QuickSlotReorder result wrong: %+v", reordered)
	}

	// Delete。
	if _, apiErr := svc.QuickSlotDelete("qs-2"); apiErr != nil {
		t.Fatalf("QuickSlotDelete: %v", apiErr)
	}
	if _, err := svc.QuickSlotGet("qs-2"); err == nil || err.Code != ErrCodeNotFound {
		t.Fatalf("QuickSlotGet deleted = %v, want NOT_FOUND", err)
	}
}

// TestHarnessComboQuickSlotReadOnly 验证 harness.readOnly 拦截所有 Combo/QuickSlot 写操作。
func TestHarnessComboQuickSlotReadOnly(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{ReadOnly: true})
	svc := env.Svc

	if _, err := svc.ComboCreate(ComboCreateRequest{Name: "c"}); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("ComboCreate readOnly = %v", err)
	}
	if _, err := svc.ComboUpdate("x", ComboPatch{Disabled: boolPtr(true)}); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("ComboUpdate readOnly = %v", err)
	}
	if _, err := svc.ComboDelete("x"); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("ComboDelete readOnly = %v", err)
	}
	if _, err := svc.ComboReorder([]string{"x"}); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("ComboReorder readOnly = %v", err)
	}
	if _, err := svc.QuickSlotCreate(QuickSlotCreateRequest{Name: "q"}); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("QuickSlotCreate readOnly = %v", err)
	}
	if _, err := svc.QuickSlotUpdate("x", QuickSlotPatch{Disabled: boolPtr(true)}); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("QuickSlotUpdate readOnly = %v", err)
	}
	if _, err := svc.QuickSlotDelete("x"); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("QuickSlotDelete readOnly = %v", err)
	}
	if _, err := svc.QuickSlotReorder([]string{"x"}); err == nil || err.Code != ErrCodeReadOnlyMode {
		t.Fatalf("QuickSlotReorder readOnly = %v", err)
	}
}

// TestHarnessComboQuickSlotHTTPAndMCP 端到端验证 REST 端点与 MCP tools/call + resources/read。
func TestHarnessComboQuickSlotHTTPAndMCP(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{})

	// REST: 创建 Combo。
	w, _ := doHarnessRequest(t, env, "POST", "/api/harness/combos", map[string]any{
		"id": "c-http", "name": "http-combo", "models": []string{"tp/m1", "tp/m2"},
	}, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /combos = %d: %s", w.Code, w.Body.String())
	}
	// REST: PATCH 开关与排序。
	w, _ = doHarnessRequest(t, env, "PATCH", "/api/harness/combos/c-http", map[string]any{
		"disabled": true, "models": []string{"tp/m2", "tp/m1"},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH /combos/c-http = %d: %s", w.Code, w.Body.String())
	}
	// REST: 创建第二个并 reorder。
	w, _ = doHarnessRequest(t, env, "POST", "/api/harness/combos", map[string]any{
		"id": "c-http2", "name": "http-combo-2",
	}, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /combos 2 = %d: %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, "POST", "/api/harness/combos/reorder", map[string]any{
		"ids": []string{"c-http2", "c-http"},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("POST /combos/reorder = %d: %s", w.Code, w.Body.String())
	}
	var envResp struct {
		OK   bool       `json:"ok"`
		Data []ComboDTO `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envResp); err != nil || len(envResp.Data) != 2 || envResp.Data[0].ID != "c-http2" {
		t.Fatalf("reorder REST body unexpected: %s", w.Body.String())
	}

	// REST: 创建 QuickSlot 并切换开关与重排。
	w, _ = doHarnessRequest(t, env, "POST", "/api/harness/quickslots", map[string]any{
		"id": "q-http1", "name": "slot-1", "models": []string{"tp/m1", "tp/m2"},
	}, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /quickslots = %d: %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, "POST", "/api/harness/quickslots", map[string]any{
		"id": "q-http2", "name": "slot-2",
	}, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /quickslots 2 = %d: %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, "POST", "/api/harness/quickslots/reorder", map[string]any{
		"ids": []string{"q-http2", "q-http1"},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("POST /quickslots/reorder = %d: %s", w.Code, w.Body.String())
	}

	// MCP: tools/call quickslot_update + resources/read tinylab://combos & tinylab://quickslots。
	w, out := doHarnessRequest(t, env, "POST", "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "quickslot_update",
			"arguments": map[string]any{"id": "q-http1", "selectedModel": "tp/m2", "disabled": true},
		},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("MCP quickslot_update status = %d: %s", w.Code, w.Body.String())
	}
	resMap, _ := out["result"].(map[string]any)
	if isErr, _ := resMap["isError"].(bool); isErr {
		t.Fatalf("MCP quickslot_update errored: %v", resMap)
	}

	for _, uri := range []string{"tinylab://combos", "tinylab://quickslots"} {
		w, rOut := doHarnessRequest(t, env, "POST", "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "resources/read",
			"params": map[string]any{"uri": uri},
		}, "")
		if w.Code != http.StatusOK || rOut["error"] != nil {
			t.Fatalf("MCP resources/read %s failed (%d): %v", uri, w.Code, rOut["error"])
		}
	}

	// REST: DELETE。
	w, _ = doHarnessRequest(t, env, "DELETE", "/api/harness/quickslots/q-http2", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /quickslots/q-http2 = %d: %s", w.Code, w.Body.String())
	}
	w, _ = doHarnessRequest(t, env, "DELETE", "/api/harness/combos/c-http2", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /combos/c-http2 = %d: %s", w.Code, w.Body.String())
	}
}
