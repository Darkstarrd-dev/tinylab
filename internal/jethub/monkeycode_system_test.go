package jethub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// MonkeyCode 默认 System 注入（ref 253bc8a / bf4eb33）的回归。

func seedMonkeycodeForSystemTest(t *testing.T) (*Manager, string) {
	t.Helper()
	m := newTestManager(t).m
	id, _, err := m.AddMonkeycodeAccount("monkeycode", "oma_1234567890abcdef", "secret-key-48", "sess-val-1", "猴码测试")
	if err != nil {
		t.Fatal(err)
	}
	return m, id
}

func augmentMonkeycode(t *testing.T, m *Manager, id, body string) (map[string]any, *http.Request) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "https://tinylab.local/v1/chat/completions", nil)
	out, err := m.monkeycodeAugment(req, []byte(body), ProviderID("monkeycode"), id, "deepseek-flash")
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("augment output not JSON: %v", err)
	}
	return parsed, req
}

func TestMonkeycodeAugmentInjectsDefaultSystem(t *testing.T) {
	m, id := seedMonkeycodeForSystemTest(t)
	// 只发 user 消息（OpenAI 兼容客户端常见形态）⇒ 必须注入默认 system。
	parsed, req := augmentMonkeycode(t, m, id,
		`{"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}]}`)
	if got := parsed["system"]; got != monkeycodeDefaultSystemPrompt {
		t.Fatalf("⚠️ system must be injected: %v", got)
	}
	// 签名 = HMAC(secret, DEFAULT)，且 ≠ 签空串。
	want := monkeycodeGatewaySignature("secret-key-48", monkeycodeDefaultSystemPrompt)
	if got := req.Header.Get("X-OhMyAgent-Signature"); got != want {
		t.Fatalf("signature must sign the DEFAULT prompt: %q", got)
	}
	if got := monkeycodeGatewaySignature("secret-key-48", ""); got == want {
		t.Fatal("signing empty must differ from DEFAULT (guard the guard)")
	}
}

func TestMonkeycodeAugmentBlankSystemFallsToDefault(t *testing.T) {
	m, id := seedMonkeycodeForSystemTest(t)
	// 纯空白 system（顶层 / messages 内）⇒ TrimSpace 判空 ⇒ 落 DEFAULT
	// （bf4eb33：签空白原文会被服务端 trim 后判空，403 复发）。
	cases := []string{
		`{"model":"deepseek-flash","system":"   ","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"deepseek-flash","messages":[{"role":"system","content":"   "},{"role":"user","content":"hi"}]}`,
	}
	for i, body := range cases {
		parsed, req := augmentMonkeycode(t, m, id, body)
		if got := parsed["system"]; got != monkeycodeDefaultSystemPrompt {
			t.Fatalf("case %d: system must fall to DEFAULT: %v", i, got)
		}
		want := monkeycodeGatewaySignature("secret-key-48", monkeycodeDefaultSystemPrompt)
		if got := req.Header.Get("X-OhMyAgent-Signature"); got != want {
			t.Fatalf("case %d: signature must sign DEFAULT: %q", i, got)
		}
		blankSig := monkeycodeGatewaySignature("secret-key-48", "   ")
		if got := req.Header.Get("X-OhMyAgent-Signature"); got == blankSig {
			t.Fatalf("case %d: must NOT sign the blank original", i)
		}
	}
}

func TestMonkeycodeAugmentKeepsNonEmptySystem(t *testing.T) {
	m, id := seedMonkeycodeForSystemTest(t)
	// Anthropic 原生进站（/v1/messages）自带顶层 system ⇒ 原样保留。
	reqA := httptest.NewRequest(http.MethodPost, "https://tinylab.local/v1/messages", nil)
	outA, err := m.monkeycodeAugment(reqA, []byte(`{"model":"deepseek-flash","system":"be brief","messages":[{"role":"user","content":"hi"}]}`), ProviderID("monkeycode"), id, "deepseek-flash")
	if err != nil {
		t.Fatal(err)
	}
	var parsedA map[string]any
	_ = json.Unmarshal(outA, &parsedA)
	if got := parsedA["system"]; got != "be brief" {
		t.Fatalf("system must be preserved: %v", got)
	}
	want := monkeycodeGatewaySignature("secret-key-48", "be brief")
	if got := reqA.Header.Get("X-OhMyAgent-Signature"); got != want {
		t.Fatalf("signature must sign the client system: %q", got)
	}
	// OpenAI 进站的 system 消息（转换器提到顶层 system）同样保留、不注入。
	parsed2, req2 := augmentMonkeycode(t, m, id,
		`{"model":"deepseek-flash","messages":[{"role":"system","content":"msg-sys"},{"role":"user","content":"hi"}]}`)
	if s, _ := parsed2["system"].(string); s != "msg-sys" {
		t.Fatalf("converted system must survive, got %v (body=%s)", s, mustJSON2(t, parsed2))
	}
	want2 := monkeycodeGatewaySignature("secret-key-48", "msg-sys")
	if got := req2.Header.Get("X-OhMyAgent-Signature"); got != want2 {
		t.Fatalf("messages system signature: %q", got)
	}
}

func mustJSON2(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMonkeycodeSigningPromptTrimGuards(t *testing.T) {
	// 纯空白各级一律判空（返回 ""，交由 augment 注入 DEFAULT）。
	if got := monkeycodeSigningPrompt(map[string]any{"system": "   "}); got != "" {
		t.Fatalf("blank top-level system: %q", got)
	}
	if got := monkeycodeSigningPrompt(map[string]any{
		"messages": []any{map[string]any{"role": "system", "content": "  "}},
	}); got != "" {
		t.Fatalf("blank messages system: %q", got)
	}
	if got := monkeycodeSigningPrompt(map[string]any{
		"system": []any{map[string]any{"text": "  "}},
	}); got != "" {
		t.Fatalf("blank system array: %q", got)
	}
	// 非空各级仍按原优先级返回。
	if got := monkeycodeSigningPrompt(map[string]any{"system": "sys-top"}); got != "sys-top" {
		t.Fatalf("non-blank system: %q", got)
	}
}
