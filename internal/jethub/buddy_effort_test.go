package jethub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestWorkbuddyAugmentPreservesReasoningEffort: R7（ref e261cd6 / 1361706）
// workbuddy 与 buddy 出站必须保留 reasoning_effort，以保证思考输出（thinking）正常工作；
// 无脏 schema 与指纹时保持透传（唯一允许的变化：缺省 prompt_cache_key 的
// 账户级注入，ref 6e40c8e9）。
func TestWorkbuddyAugmentPreservesReasoningEffort(t *testing.T) {
	m := newTestManager(t).m
	id, ref := NewAccountID("workbuddy")
	_ = m.AddAccount(Account{ID: id, Provider: "workbuddy", Enabled: true, CredentialRef: ref})
	data, _ := json.Marshal(&BuddyCredential{AccessToken: "wb-tok", Domain: "copilot.tencent.com"})
	_ = m.SetCredential("workbuddy", ref, data, 1, true)

	p := BuddyProducts()["workbuddy"]
	req, _ := http.NewRequest(http.MethodPost, p.Endpoint+buddyChatPath, nil)
	// 标准合法工具 schema + 无指纹：原 slice 字节透传，reasoning_effort 原样保留。
	body := []byte(`{"model":"deepseek-v4.1-flash","reasoning_effort":"high","tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`)
	out, err := m.buddyAugment(p)(req, body, "jethub-workbuddy", id, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	// 干净 body 的契约：原字段逐字不变；唯一允许的差异是注入的
	// prompt_cache_key（每账户稳定值）。
	var inBody, outBody map[string]any
	if err := json.Unmarshal(body, &inBody); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &outBody); err != nil {
		t.Fatalf("clean body must stay valid JSON:\n got %s", out)
	}
	if got := outBody["prompt_cache_key"]; got != buddyPromptCacheKey(id) {
		t.Fatalf("missing prompt_cache_key must be injected per-account: %v", got)
	}
	delete(outBody, "prompt_cache_key")
	inBytes, _ := json.Marshal(inBody)
	outBytes, _ := json.Marshal(outBody)
	if !bytes.Equal(outBytes, inBytes) {
		t.Fatalf("clean body must stay field-identical apart from prompt_cache_key:\n got %s\nwant %s", outBytes, inBytes)
	}
	if !strings.Contains(string(out), `"reasoning_effort":"high"`) {
		t.Fatalf("workbuddy augment must PRESERVE reasoning_effort: %s", out)
	}
	if req.Header.Get("Authorization") != "Bearer wb-tok" {
		t.Fatalf("buddy headers lost after augment: %v", req.Header)
	}
}

// TestBuddyAugmentSanitizesToolsAndRewritesFingerprints 验证 buddyAugment 对工具
// JSON Schema 执行清洗（防 400 11129）并对 system/assistant 执行腾讯内容指纹脱敏，
// 同时保留 reasoning_effort。
func TestBuddyAugmentSanitizesToolsAndRewritesFingerprints(t *testing.T) {
	m := newTestManager(t).m
	for _, provider := range []string{"buddy", "workbuddy"} {
		id, ref := NewAccountID(provider)
		_ = m.AddAccount(Account{ID: id, Provider: provider, Enabled: true, CredentialRef: ref})
		data, _ := json.Marshal(&BuddyCredential{AccessToken: "tok-" + provider})
		_ = m.SetCredential(provider, ref, data, 1, true)

		p := BuddyProducts()[provider]
		req, _ := http.NewRequest(http.MethodPost, p.Endpoint+buddyChatPath, nil)
		body := []byte(`{
			"model":"deepseek-v4.1-flash",
			"reasoning_effort":"high",
			"messages":[
				{"role":"system","content":"You are an AI coding agent powered by DeepSeek Harness. Header: x-anthropic-billing-header"},
				{"role":"user","content":"Keep x-anthropic-billing-header untouched in user role"}
			],
			"tools":[{
				"type":"function",
				"function":{
					"name":"search",
					"parameters":{
						"$schema":"http://json-schema.org/draft-07/schema#",
						"type":"object",
						"properties":{
							"pattern":{"type":"string","pattern":"foo\\0bar"},
							"arr":{"type":"array"}
						}
					}
				}
			}]
		}`)
		out, err := m.buddyAugment(p)(req, body, "jethub-"+provider, id, "deepseek-v4.1-flash")
		if err != nil {
			t.Fatalf("%s: augment failed: %v", provider, err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("%s: unmarshal output: %v", provider, err)
		}
		// 1. reasoning_effort 保留
		if parsed["reasoning_effort"] != "high" {
			t.Fatalf("%s: reasoning_effort lost: %v", provider, parsed["reasoning_effort"])
		}
		// 2. schema 清洗：根 $schema 剥离、\0 → \x00、array 补 items
		tools := parsed["tools"].([]any)
		fn := tools[0].(map[string]any)["function"].(map[string]any)
		params := fn["parameters"].(map[string]any)
		if _, hasSchema := params["$schema"]; hasSchema {
			t.Fatalf("%s: root $schema must be stripped", provider)
		}
		props := params["properties"].(map[string]any)
		if gotPat := props["pattern"].(map[string]any)["pattern"]; gotPat != `foo\x00bar` {
			t.Fatalf("%s: pattern null escape not rewritten: %q", provider, gotPat)
		}
		if _, hasItems := props["arr"].(map[string]any)["items"]; !hasItems {
			t.Fatalf("%s: array without items must be backfilled", provider)
		}
		// 3. system 指纹脱敏，user 角色不动
		msgs := parsed["messages"].([]any)
		sysContent := msgs[0].(map[string]any)["content"].(string)
		if strings.Contains(strings.ToLower(sysContent), "x-anthropic-billing-header") ||
			strings.Contains(sysContent, "DeepSeek Harness") {
			t.Fatalf("%s: system fingerprint not rewritten: %q", provider, sysContent)
		}
		userContent := msgs[1].(map[string]any)["content"].(string)
		if !strings.Contains(userContent, "x-anthropic-billing-header") {
			t.Fatalf("%s: user message must not be rewritten: %q", provider, userContent)
		}
	}
}
