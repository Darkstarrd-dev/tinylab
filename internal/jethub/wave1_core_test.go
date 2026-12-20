package jethub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/registry"
)

func TestSanitizeToolSchema_Comprehensive(t *testing.T) {
	// 1. GitHub #221: 根级 authoring 裸属性表搬运 + required:true 提升
	raw := map[string]any{
		"url":  map[string]any{"type": "string", "required": true},
		"page": map[string]any{"type": "integer"},
	}
	cleaned, changed := sanitizeToolSchema(raw, true)
	if !changed {
		t.Fatalf("expected authoring property map to be rewritten")
	}
	cm := cleaned.(map[string]any)
	if cm["type"] != "object" {
		t.Fatalf("want type=object, got %v", cm["type"])
	}
	props := cm["properties"].(map[string]any)
	if _, ok := props["url"].(map[string]any)["required"]; ok {
		t.Fatalf("required:true should be stripped from child property")
	}
	reqs := cm["required"].([]string)
	if len(reqs) != 1 || reqs[0] != "url" {
		t.Fatalf("want required=[url], got %v", reqs)
	}

	// 2. \0 → \x00 递归到 $defs，根级剥 $schema/$id，嵌套 $id 保留
	nested := map[string]any{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"$id":     "root-id",
		"type":    "object",
		"$defs": map[string]any{
			"item": map[string]any{
				"$id":     "nested-id",
				"type":    "string",
				"pattern": `^[^\0]+$`,
			},
		},
	}
	cleaned2, changed2 := sanitizeToolSchema(nested, true)
	if !changed2 {
		t.Fatalf("expected nested schema to change")
	}
	cm2 := cleaned2.(map[string]any)
	if _, has := cm2["$schema"]; has {
		t.Fatalf("root $schema must be stripped")
	}
	if _, has := cm2["$id"]; has {
		t.Fatalf("root $id must be stripped")
	}
	if _, hasProps := cm2["properties"]; !hasProps {
		t.Fatalf("type=object must gain properties:{}")
	}
	itemDef := cm2["$defs"].(map[string]any)["item"].(map[string]any)
	if itemDef["$id"] != "nested-id" {
		t.Fatalf("nested $id must NOT be stripped")
	}
	if itemDef["pattern"] != `^[^\x00]+$` {
		t.Fatalf("want \\x00 pattern, got %q", itemDef["pattern"])
	}

	// 3. 带约束关键字（minimum）的节点不得盲目补 type:object
	numOnly := map[string]any{"minimum": 0}
	cleaned3, changed3 := sanitizeToolSchema(numOnly, true)
	if changed3 {
		t.Fatalf("constraint-only schema should stay unchanged, got %v", cleaned3)
	}

	// 4. forceObjectSchema 保留 properties/required
	forced := forceObjectSchema(map[string]any{
		"properties": map[string]any{"a": map[string]any{"type": "string"}},
		"required":   []string{"a"},
	})
	if forced["type"] != "object" || forced["properties"] == nil {
		t.Fatalf("forceObjectSchema lost shape: %v", forced)
	}
}

func TestRewriteTencentContentFingerprints(t *testing.T) {
	in := "x-anthropic-billing-header: cc_version=2.1\nYou are an AI coding agent powered by DeepSeek Harness."
	outBuddy := rewriteTencentContentFingerprints(in, "buddy")
	if strings.Contains(outBuddy, "x-anthropic-billing-header") {
		t.Fatalf("billing header was not rewritten: %s", outBuddy)
	}
	if !strings.Contains(outBuddy, "x-client-billing-header") {
		t.Fatalf("expected x-client-billing-header: %s", outBuddy)
	}
	if strings.Contains(strings.ToLower(outBuddy), "deepseek harness") {
		t.Fatalf("identity sentence was not rewritten: %s", outBuddy)
	}
	// 非腾讯系原样不动
	if rewriteTencentContentFingerprints(in, "codearts") != in {
		t.Fatalf("non-tencent provider must be untouched")
	}
}

func TestCapPoWSolver_MatchesRefSpec(t *testing.T) {
	// 验证 UTF-16 FNV-1a + xorshift32 PRNG + 1-based 题号求解正确性
	ch := CapChallenge{Count: 3, SaltLength: 16, TargetLength: 2}
	sols, err := capSolveChallenge(context.Background(), "tok_test_中文", ch)
	if err != nil {
		t.Fatalf("capSolveChallenge failed: %v", err)
	}
	if len(sols) != 3 {
		t.Fatalf("want 3 solutions, got %d", len(sols))
	}
	for i, n := range sols {
		ord := strconv.Itoa(i + 1)
		target := capPRNG("tok_test_中文"+ord+"d", 2)
		salt := capPRNG("tok_test_中文"+ord, 16)
		sum := sha256.Sum256([]byte(salt + strconv.Itoa(n)))
		h := hex.EncodeToString(sum[:])
		if !strings.HasPrefix(h, target) {
			t.Fatalf("q%d solution %d invalid: hash=%s target=%s", i+1, n, h, target)
		}
	}
}

func TestIsTerminalRefreshHTTP(t *testing.T) {
	// 5xx / 429 / 401 绝不能误标终态
	if isTerminalRefreshHTTP(503, []byte(`{"error":"invalid_grant"}`)) {
		t.Fatalf("503 must never be terminal")
	}
	if isTerminalRefreshHTTP(429, []byte(`{"error":"invalid_grant"}`)) {
		t.Fatalf("429 must never be terminal")
	}
	if isTerminalRefreshHTTP(401, []byte(`{"error":"unauthorized"}`)) {
		t.Fatalf("401 unauthorized must not be terminal")
	}
	// 400 + invalid_grant 确凿终态
	if !isTerminalRefreshHTTP(400, []byte(`{"error":"invalid_grant"}`)) {
		t.Fatalf("400 invalid_grant must be terminal")
	}
	if !isTerminalRefreshHTTP(400, []byte(`{"error_code":"STS5.1806"}`)) {
		t.Fatalf("400 STS5.1806 must be terminal")
	}
}

func TestPermanentLockFiltersBridgedKeys(t *testing.T) {
	ResetAccountBalanceSnapshots()
	t.Cleanup(ResetAccountBalanceSnapshots)

	m, err := NewManager(t.TempDir(), "", nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	reg := registry.New(&config.Config{})
	b := NewBridge(m, reg)
	RegisterDefaultProducts(b)
	if err := b.SetPrefix("loomy", "lm"); err != nil {
		t.Fatalf("SetPrefix: %v", err)
	}

	// 两个启用账号：a1 仅剩永久积分，a2 有每日赠送积分
	for _, id := range []string{"a1", "a2"} {
		if err := m.AddAccount(Account{ID: id, Provider: "loomy", Nickname: id, Enabled: true, CredentialRef: id}); err != nil {
			t.Fatalf("AddAccount: %v", err)
		}
		cred, _ := json.Marshal(map[string]string{"access_token": "tok-" + id})
		if err := m.SetCredential("loomy", id, cred, 0, false); err != nil {
			t.Fatalf("SetCredential: %v", err)
		}
	}
	m.RecordAccountBalance("loomy", "a1", &CreditBalance{
		Total: 500,
		Packages: []CreditPackage{
			{Name: "永久积分", Remaining: 500, Active: true},
			{Name: "每日赠送", Remaining: 0, Active: true},
		},
	})
	m.RecordAccountBalance("loomy", "a2", &CreditBalance{
		Total: 600,
		Packages: []CreditPackage{
			{Name: "永久积分", Remaining: 500, Active: true},
			{Name: "每日赠送", Remaining: 100, Active: true},
		},
	})

	// 开关落地：一次性迁移把 loomy grandfather 开启（前缀+可路由账号）并
	// 种子目录模型；随后 SyncKeys 才能桥接。
	b.MigrateEnableState()

	// 未锁定：两个账号都在路由池
	if err := b.SyncKeys("loomy"); err != nil {
		t.Fatalf("SyncKeys unlocked: %v", err)
	}
	p, ok := reg.GetProvider(ProviderID("loomy"))
	if !ok || len(p.Keys) != 2 {
		t.Fatalf("unlocked want 2 keys, got %d", len(p.Keys))
	}

	// 开启永久积分锁：仅剩永久积分的 a1 被过滤，只保留 a2
	if err := m.SetPermanentLocked("loomy", true); err != nil {
		t.Fatalf("SetPermanentLocked: %v", err)
	}
	if err := b.SyncKeys("loomy"); err != nil {
		t.Fatalf("SyncKeys locked: %v", err)
	}
	p, ok = reg.GetProvider(ProviderID("loomy"))
	if !ok || len(p.Keys) != 1 || p.Keys[0].ID != "a2" {
		t.Fatalf("locked want only [a2], got %+v", p.Keys)
	}
}

func TestClearModelRateLimitsPreservesBookkeepingKeys(t *testing.T) {
	m, err := NewManager(t.TempDir(), "", nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := m.AddAccount(Account{
		ID: "t1", Provider: "trae", Nickname: "t1", Enabled: true, CredentialRef: "t1",
		ModelRateLimits: map[string]int64{
			"__trae_checkin_gen__": 2,
			"deepseek-v4-flash":    time.Now().Add(time.Hour).UnixMilli(),
		},
	}); err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	cleared, err := m.ClearModelRateLimits("trae", "t1")
	if err != nil || cleared != 1 {
		t.Fatalf("want cleared=1 err=nil, got %d %v", cleared, err)
	}
	acc, ok := m.FindAccount("t1")
	if !ok {
		t.Fatalf("account missing")
	}
	if acc.ModelRateLimits["__trae_checkin_gen__"] != 2 {
		t.Fatalf("bookkeeping key was wiped: %+v", acc.ModelRateLimits)
	}
	if _, exists := acc.ModelRateLimits["deepseek-v4-flash"]; exists {
		t.Fatalf("real model limit should be cleared")
	}
}

func TestDeadModels_DottedIDAndModelScope(t *testing.T) {
	if !isModelGoneError("Model deepseek-ai/DeepSeek-V4.1-Flash does not exist") {
		t.Fatalf("dotted/slashed model id must match")
	}
	if !isModelGoneError("model deepseek-ai/DeepSeek-V4.1-Flash has no provider supported") {
		t.Fatalf("modelscope has no provider supported must match")
	}
	// not available / not supported 不再误判为模型下架
	if isModelGoneError("model gpt-5 is not available in your region") {
		t.Fatalf("not available must NOT mark model gone")
	}
	if isModelGoneError("model claude is not supported on free plan") {
		t.Fatalf("not supported must NOT mark model gone")
	}
}

func TestProbeEntryPathAndIntercepts200InStreamError(t *testing.T) {
	// WorkBuddy 必须带 system；minimaxintl 走 /v1/messages
	path, body := probeEntryPath("workbuddy", "deepseek-v4-flash")
	if path != "/v1/chat/completions" || !strings.Contains(string(body), `"role":"system"`) {
		t.Fatalf("workbuddy probe must include system message: path=%s body=%s", path, string(body))
	}
	mPath, _ := probeEntryPath("minimaxintl", "MiniMax-M3")
	if mPath != "/v1/messages" {
		t.Fatalf("minimaxintl probe want /v1/messages, got %s", mPath)
	}

	// CodeArts 返回 HTTP 200 + 流内错误帧时探针必须失败（不能误判恢复）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"error_code\":\"InferHub.4291.200\",\"error_msg\":\"insufficient quota\"}\n\n"))
	}))
	defer srv.Close()

	m, _ := NewManager(t.TempDir(), "", nil)
	reg := registry.New(&config.Config{})
	b := NewBridge(m, reg)
	m.SetInferURL("codearts", srv.URL)
	m.SetAugmenter("codearts", func(r *http.Request, body []byte, providerID, keyID, model string) ([]byte, error) {
		return body, nil
	})
	_ = m.AddAccount(Account{ID: "c1", Provider: "codearts", Nickname: "c1", Enabled: true, CredentialRef: "c1"})
	cred, _ := json.Marshal(map[string]string{"access_key_id": "ak", "secret_access_key": "sk", "security_token": "st"})
	_ = m.SetCredential("codearts", "c1", cred, 0, false)

	err := b.ProbeAccountModel(context.Background(), "codearts", "c1", "deepseek-v4-flash")
	if err == nil {
		t.Fatalf("probe must fail on HTTP 200 in-stream error, got nil")
	}
}

func TestBackupPreservesNewFieldsAndWritesLegacyLoomyLock(t *testing.T) {
	m, _ := NewManager(t.TempDir(), "", nil)
	_ = m.AddAccount(Account{
		ID: "acc1", Provider: "qoder", Nickname: "q1", Enabled: true, CredentialRef: "ref1",
		PolicyBlockedAtMs:           1700000000000,
		PolicyBlockedMessage:        "restricted",
		TraeCheckinDeviceGeneration: 3,
		QoderProxy:                  "socks5://127.0.0.1:1080",
		MinimaxIntlProxy:            "http://127.0.0.1:8080",
	})
	_ = m.SetPermanentLocked("loomy", true)
	payload, _ := m.ExportBackup()
	if payload.LoomyPermanentLocked == nil || !*payload.LoomyPermanentLocked {
		t.Fatalf("export must dual-write loomyPermanentLocked=true")
	}

	m2, _ := NewManager(t.TempDir(), "", nil)
	if _, _, _, err := m2.ImportBackup(payload); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}
	got, ok := m2.FindAccount("acc1")
	if !ok {
		t.Fatalf("imported account missing")
	}
	if got.PolicyBlockedAtMs != 1700000000000 || got.PolicyBlockedMessage != "restricted" ||
		got.TraeCheckinDeviceGeneration != 3 || got.QoderProxy != "socks5://127.0.0.1:1080" ||
		got.MinimaxIntlProxy != "http://127.0.0.1:8080" {
		t.Fatalf("backup lost new upstream fields: %+v", got)
	}
}
