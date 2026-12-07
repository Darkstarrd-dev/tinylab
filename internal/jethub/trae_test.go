package jethub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// --- SOLO body 转换（OpenAI → SOLO 协议改写） ---

func TestTransformToSOLOBodyBasics(t *testing.T) {
	body, err := transformToSOLOBody(map[string]any{
		"model":    "glm-5.2__dev",
		"stream":   false,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, "solo_work_lite")
	if err != nil {
		t.Fatal(err)
	}
	if body["stream"] != true {
		t.Fatal("SOLO forces stream:true (upstream 500s without it)")
	}
	if body["function"] != "solo_work_lite" {
		t.Fatalf("channel → function wrong: %v", body["function"])
	}
	if body["config_name"] != "glm-5.2" || body["model"] != "glm-5.2" {
		t.Fatalf("config_name/model wrong: %v / %v", body["config_name"], body["model"])
	}
}

func TestTransformToSOLOBodyContentParts(t *testing.T) {
	body, _ := transformToSOLOBody(map[string]any{
		"model": "glm-5.2",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "x"}}},
		},
	}, "solo_work_lite")
	msgs := body["messages"].([]any)
	first := msgs[0].(map[string]any)
	content, ok := first["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("string content must become text-parts array: %v", first["content"])
	}
	part := content[0].(map[string]any)
	if part["type"] != "text" || part["text"] != "hi" {
		t.Fatalf("text part wrong: %v", part)
	}
	if _, isArr := msgs[1].(map[string]any)["content"].([]any); !isArr {
		t.Fatal("array content must pass through")
	}
}

// ⚠️ TRAE 实测坑（AGENTS.md 反复强调）：assistant content=null 的 tool_calls
// 消息绝不能丢——丢了模型就看不到自己调用过什么。
func TestTransformToSOLOBodyKeepsToolMessages(t *testing.T) {
	body, err := transformToSOLOBody(map[string]any{
		"model": "glm-5.2",
		"messages": []any{
			map[string]any{
				"role": "assistant", "content": nil,
				"tool_calls": []any{map[string]any{
					"id": "c1", "type": "function",
					"function": map[string]any{"name": "bash", "arguments": `{"cmd":"ls"}`},
				}},
			},
			map[string]any{"role": "tool", "content": "out", "tool_call_id": "c1"},
		},
		"tools": []any{map[string]any{
			"type":     "function",
			"function": map[string]any{"name": "bash", "parameters": map[string]any{"type": "object"}},
		}},
	}, "solo_work_lite")
	if err != nil {
		t.Fatal(err)
	}
	msgs := body["messages"].([]any)
	assistant := msgs[0].(map[string]any)
	if _, has := assistant["content"]; !has {
		t.Fatal("assistant message must be kept even with null content")
	}
	tcs, ok := assistant["tool_calls"].([]any)
	if !ok || len(tcs) != 1 {
		t.Fatalf("tool_calls must survive: %v", assistant["tool_calls"])
	}
	tc := tcs[0].(map[string]any)
	if _, hasFn := tc["function"]; hasFn {
		t.Fatal("function must be renamed to function_call")
	}
	if fc := tc["function_call"].(map[string]any); fc["name"] != "bash" {
		t.Fatalf("function_call wrong: %v", fc)
	}
	tool := msgs[1].(map[string]any)
	if tool["tool_call_id"] != "c1" {
		t.Fatalf("tool_result tool_call_id lost: %v", tool)
	}
	params := body["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"]
	if s, isStr := params.(string); !isStr || !strings.Contains(s, `"type":"object"`) {
		t.Fatalf("parameters must be serialized: %v", params)
	}
}

func TestTransformToSOLOBodyToolChoice(t *testing.T) {
	body, _ := transformToSOLOBody(map[string]any{
		"model":       "glm-5.2",
		"tool_choice": "none",
		"tools":       []any{map[string]any{"type": "function", "function": map[string]any{"name": "x"}}},
	}, "solo_work_lite")
	if _, has := body["tool_choice"]; has {
		t.Fatal("tool_choice none must be deleted")
	}
	if _, has := body["tools"]; has {
		t.Fatal("tools must be suppressed with none")
	}
	body2, _ := transformToSOLOBody(map[string]any{
		"model":       "glm-5.2",
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "bash"}},
	}, "solo_work_lite")
	if body2["tool_choice"] != "bash" {
		t.Fatalf("function tool_choice extracts name: %v", body2["tool_choice"])
	}
}

// --- SOLO SSE 解析与聚合 ---

func TestParseTraeSSELine(t *testing.T) {
	out := parseTraeSSELine("output", `{"response":"hi","reasoning_content":"think"}`)
	if out.Response != "hi" || out.ReasoningContent != "think" {
		t.Fatalf("output wrong: %+v", out)
	}
	if ev := parseTraeSSELine("error", `{"code":4001,"message":"param is invalid"}`); ev.ErrorCode != 4001 {
		t.Fatalf("error wrong: %+v", ev)
	}
	if done := parseTraeSSELine("done", `{"finish_reason":"stop"}`); done.FinishReason != "stop" {
		t.Fatalf("done wrong: %+v", done)
	}
	// 空 data 行：只回事件名。
	if ev := parseTraeSSELine("metadata", ""); ev == nil || ev.Event != "metadata" {
		t.Fatal("bare event line must parse")
	}
}

func TestNormalizeTraeToolCallsWire(t *testing.T) {
	calls := normalizeTraeToolCallsWire([]any{
		map[string]any{"index": 0.0, "function_call": map[string]any{
			"name": "bash", "arguments": "{}", "namespace": "ns", "partial_arguments": "pa",
		}},
	})
	c0 := calls[0].(map[string]any)
	fn := c0["function"].(map[string]any)
	if fn["name"] != "bash" || fn["arguments"] != "{}" {
		t.Fatalf("function_call → function failed: %v", c0)
	}
	if _, has := fn["namespace"]; has {
		t.Fatal("SOLO namespace must be stripped")
	}
	if _, has := c0["function_call"]; has {
		t.Fatal("function_call key must be removed")
	}
}

func TestAggregateTraeSSE(t *testing.T) {
	lines := []string{
		"event: metadata", "data: {}", "",
		"event: output", `data: {"response":"你"}`, "",
		"event: output", `data: {"reasoning_content":"思考中"}`, "",
		"event: token_usage", `data: {"input_tokens":10,"output_tokens":5}`, "",
		"event: done", `data: {"finish_reason":"stop"}`, "",
	}
	got := aggregateTraeSSE(lines)
	if got.Content != "你" || got.ReasoningContent != "思考中" {
		t.Fatalf("aggregate wrong: %+v", got)
	}
	if got.Usage == nil || got.Usage["input_tokens"].(float64) != 10 {
		t.Fatalf("usage missing: %+v", got.Usage)
	}
	if got.FinishReason != "stop" {
		t.Fatalf("finish wrong: %q", got.FinishReason)
	}
	if got := aggregateTraeSSE([]string{"event: error", `data: {"code":4001,"message":"x"}`, ""}); !got.HasError || got.ErrCode != 4001 {
		t.Fatal("error frame must surface")
	}
}

// --- 回调解析（token 直传下无 code；PKCE 并行流程探测；乱码修复） ---

func TestParseTraeCallbackTokenDirect(t *testing.T) {
	raw := "/authorize?refreshToken=rt-1&userInfo=" + url.QueryEscape(`{"UserID":"u-1","ScreenName":"用户1234","TenantID":"t-1"}`) +
		"&userJwt=" + url.QueryEscape(`{"Token":"tok-1","RefreshToken":"rt-jwt"}`)
	info, reason, acFlow := parseTraeCallback(raw)
	if info == nil {
		t.Fatalf("parse failed: %s (pkce=%v)", reason, acFlow)
	}
	if info.UID != "u-1" || info.EnterpriseID != "t-1" {
		t.Fatalf("fields wrong: %+v", info)
	}
	if info.RefreshToken != "rt-1" {
		t.Fatalf("query.refreshToken wins: %q", info.RefreshToken)
	}
}

func TestParseTraeCallbackJWTRefreshFallback(t *testing.T) {
	raw := "/authorize?userInfo=" + url.QueryEscape(`{"UserID":"u-2"}`) +
		"&userJwt=" + url.QueryEscape(`{"Token":"tk","RefreshToken":"rt-j"}`)
	info, _, _ := parseTraeCallback(raw)
	if info == nil || info.RefreshToken != "rt-j" {
		t.Fatalf("query 缺 refreshToken 时回退 userJwt.RefreshToken: %+v", info)
	}
	if info.AccessToken != "" {
		t.Fatalf("accessToken 只在无 refreshToken 时才取 userJwt.Token: %+v", info)
	}
}

func TestParseTraeCallbackPKCEDetected(t *testing.T) {
	_, reason, acFlow := parseTraeCallback("/authorize?code=ac-9")
	if !acFlow {
		t.Fatalf("PKCE callback must be recognized as the parallel flow: %q", reason)
	}
	if !strings.Contains(reason, "PKCE") {
		t.Fatalf("must NAME the PKCE branch: %q", reason)
	}
}

func TestParseTraeCallbackNothingFails(t *testing.T) {
	_, reason, acFlow := parseTraeCallback("/authorize?x=1")
	if acFlow {
		t.Fatal("no code → not PKCE")
	}
	if !strings.Contains(reason, "refreshToken") {
		t.Fatalf("actionable reason expected: %q", reason)
	}
}

func TestFixNicknameMojibake(t *testing.T) {
	if got := fixNicknameMojibake("张三", "u1"); got != "张三" {
		t.Fatalf("clean CJK passes through: %q", got)
	}
	fixed := fixNicknameMojibake("Óû§8847309959", "40565642")
	if fixed == "Óû§8847309959" && !containsCJK(fixed) {
		t.Fatalf("unfixable non-CJK mojibake must fall back to 用户+uid末4: %q", fixed)
	}
}

// --- 设备派生（9074 设备级限流绕开的根基） ---

func TestDeriveCheckinDeviceID(t *testing.T) {
	base := strings.Repeat("ab", 16)
	if got := DeriveCheckinDeviceID(base, 0); got != base {
		t.Fatal("generation 0 → base verbatim")
	}
	g1 := DeriveCheckinDeviceID(base, 1)
	if len(g1) != 32 || g1 == base {
		t.Fatalf("derived must be 32 hex and differ: %q", g1)
	}
	if g1 != DeriveCheckinDeviceID(base, 1) {
		t.Fatal("derivation must be deterministic")
	}
	if g2 := DeriveCheckinDeviceID(base, 2); g2 == g1 {
		t.Fatal("generations must diverge")
	}
}

func TestTraeSeededStreamDeterministic(t *testing.T) {
	if string(traeSeededStream("user1", "devid", 32)) == string(traeSeededStream("user2", "devid", 32)) {
		t.Fatal("different seeds must diverge")
	}
	digits := traeSeededDigits(15, "user1", "devid")
	if len(digits) != 15 {
		t.Fatalf("digit length wrong: %q", digits)
	}
	for _, ch := range digits {
		if ch < '0' || ch > '9' {
			t.Fatalf("non-digit: %q", digits)
		}
	}
}

func TestTraeDisplayNickname(t *testing.T) {
	if got := TraeDisplayNickname("130******00", "", "用户8618", "u1", "fb"); got != "130******00" {
		t.Fatalf("phone wins: %q", got)
	}
	if got := TraeDisplayNickname("", "a@b.c", "用户x", "u1", "fb"); got != "a@b.c" {
		t.Fatalf("email second: %q", got)
	}
	if got := TraeDisplayNickname("", "", "", "", "fb"); got != "fb" {
		t.Fatalf("fallback last: %q", got)
	}
}

func TestBuildTraeCredentialExpiryOrdering(t *testing.T) {
	ex := &traeExchangeResult{AccessToken: "a", TokenExpireAt: 1786847930141}
	if got := traeExpiryString(ex, 1); got != "1786847930141" {
		t.Fatalf("ms value kept: %q", got)
	}
	ex.TokenExpireAt, ex.TokenExpireDur = 1786847930, 0
	if got := traeExpiryString(ex, 1); got != "1786847930000" {
		t.Fatalf("sec → ms: %q", got)
	}
	ex.TokenExpireAt, ex.TokenExpireDur = 0, 3600
	if got := traeExpiryString(ex, 1000); got != "3601000" {
		t.Fatalf("duration → now-based: %q", got)
	}
	tok := mustJWT(t, map[string]any{"exp": 2000000000.0})
	if got := traeExpiryString(&traeExchangeResult{AccessToken: tok}, 0); got != "2000000000000" {
		t.Fatalf("JWT fallback: %q", got)
	}
}

// --- ExchangeToken mock（轮换 + GetUserInfo 容错回填） ---

func TestTraeExchangeCallbackMock(t *testing.T) {
	var body map[string]any
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/ExchangeToken"):
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(`{"Result":{"Token":"tok-9","RefreshToken":"rt-9","TokenExpireDuration":3600}}`))
		case strings.HasSuffix(r.URL.Path, "/GetUserInfo"):
			if r.Header.Get("X-Cloudide-Token") != "tok-9" {
				t.Error("GetUserInfo must carry X-Cloudide-Token")
			}
			w.Write([]byte(`{"Result":{"UserID":"uid-9","ScreenName":"用户999","NonPlainTextMobile":"130******77"}}`))
		default:
			w.WriteHeader(404)
		}
	})
	restoreTraeOAuthHost(t, srv.URL)

	m := newTestManager(t).m
	info := &traeCallbackInfo{RefreshToken: "rt-callback", UID: "cb-uid", Nickname: "cb-name", EnterpriseID: "cb-t"}
	cred, err := m.exchangeTraeCallback(context.Background(), info, strings.Repeat("ab", 16), strings.Repeat("cd", 16), nowMillis())
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessToken != "tok-9" || cred.RefreshToken != "rt-9" {
		t.Fatalf("tokens wrong: %+v", cred)
	}
	if body["ClientID"] != traeProduct.ClientID || body["ClientSecret"] != "-" {
		t.Fatalf("exchange body wrong: %+v", body)
	}
	// uid/手机号以 GetUserInfo 为准（回调值仅兜底）。
	if cred.UID != "uid-9" || cred.Phone != "130******77" {
		t.Fatalf("GetUserInfo not applied: %+v", cred)
	}
	if TraeDisplayNickname(cred.Phone, cred.Email, cred.Nickname, cred.UID, "x") != "130******77" {
		t.Fatal("display nickname must prefer phone")
	}
	if cred.MachineID != strings.Repeat("ab", 16) || cred.DeviceID != strings.Repeat("cd", 16) {
		t.Fatalf("session ids not carried: %q %q", cred.MachineID, cred.DeviceID)
	}
}

func TestTraeExchangeNoRefreshTokenBranch(t *testing.T) {
	exchangeCalled := false
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ExchangeToken") {
			exchangeCalled = true
			t.Error("ExchangeToken must NOT be called in the jwt-token branch")
			w.WriteHeader(500)
			return
		}
		// GetUserInfo 容错回填照常提供（分支 2 也调 GetUserInfo）。
		w.Write([]byte(`{"Result":{"UserID":"uid-nojwt","ScreenName":"n2"}}`))
	})
	restoreTraeOAuthHost(t, srv.URL)
	info := &traeCallbackInfo{AccessToken: "jwt-tok", UID: "u-9", Nickname: "n"}
	m := &Manager{}
	cred, err := m.exchangeTraeCallback(context.Background(), info, "m", "d", nowMillis())
	if err != nil {
		t.Fatal(err)
	}
	_ = exchangeCalled
	if cred.AccessToken != "jwt-tok" || cred.RefreshToken != "" {
		t.Fatalf("branch-2 credential wrong: %+v", cred)
	}
}

// restoreTraeOAuthHost swaps the OAuth host for the current test.
func restoreTraeOAuthHost(t *testing.T, mockURL string) {
	t.Helper()
	old := traeOAuthHost
	traeOAuthHost = mockURL
	t.Cleanup(func() { traeOAuthHost = old })
}

func restoreTraeAgentHost(t *testing.T, mockURL string) {
	t.Helper()
	old := traeAgentHost
	traeAgentHost = mockURL
	t.Cleanup(func() { traeAgentHost = old })
}

func restoreTraeUGHost(t *testing.T, mockURL string) {
	t.Helper()
	old := traeUGHost
	traeUGHost = mockURL
	t.Cleanup(func() { traeUGHost = old })
}

// --- session_id 注入与工具 Schema 清洗（修复 2001 / 4027 / #221） ---

func TestTransformToSOLOBodySessionID(t *testing.T) {
	// 1. 优先保留调用方 body 已有 session_id
	b1, err := transformToSOLOBody(map[string]any{
		"model":      "glm-5.2",
		"session_id": "caller-sid-1",
	}, "solo_work_lite", "derived-sid-2")
	if err != nil {
		t.Fatal(err)
	}
	if b1["session_id"] != "caller-sid-1" {
		t.Fatalf("caller session_id must win, got %v", b1["session_id"])
	}

	// 2. 其次采用传入会话派生 id
	b2, err := transformToSOLOBody(map[string]any{
		"model": "glm-5.2",
	}, "solo_work_lite", "derived-sid-2")
	if err != nil {
		t.Fatal(err)
	}
	if b2["session_id"] != "derived-sid-2" {
		t.Fatalf("supplied sessionID must be used, got %v", b2["session_id"])
	}

	// 3. 均缺失时自动生成随机 UUID
	b3, err := transformToSOLOBody(map[string]any{"model": "glm-5.2"}, "solo_work_lite")
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := b3["session_id"].(string)
	if len(sid) < 32 || !strings.Contains(sid, "-") {
		t.Fatalf("fallback session_id must be UUID-like, got %q", sid)
	}
}

func TestNormalizeTraeToolsSanitizeAndForceObject(t *testing.T) {
	body, err := transformToSOLOBody(map[string]any{
		"model": "glm-5.2",
		"tools": []any{
			// 缺 parameters → 必须补 object schema（防 4027）
			map[string]any{"type": "function", "function": map[string]any{"name": "no_params"}},
			// 根级 array → 必须强转为 object schema（防 4027）
			map[string]any{"type": "function", "function": map[string]any{
				"name":       "arr_root",
				"parameters": map[string]any{"type": "array"},
			}},
			// GitHub #221 裸属性表 → 搬运进 properties 并提升 required
			map[string]any{"type": "function", "function": map[string]any{
				"name": "bare_props",
				"parameters": map[string]any{
					"url": map[string]any{"type": "string", "required": true},
				},
			}},
		},
	}, "solo_work_lite")
	if err != nil {
		t.Fatal(err)
	}
	tools := body["tools"].([]any)
	check := func(idx int) map[string]any {
		fn := tools[idx].(map[string]any)["function"].(map[string]any)
		raw, ok := fn["parameters"].(string)
		if !ok {
			t.Fatalf("tool[%d] parameters must be JSON string, got %T", idx, fn["parameters"])
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("tool[%d] parameters invalid JSON: %v", idx, err)
		}
		if parsed["type"] != "object" {
			t.Fatalf("tool[%d] root type = %v, want object", idx, parsed["type"])
		}
		return parsed
	}
	_ = check(0)
	_ = check(1)
	bare := check(2)
	props, ok := bare["properties"].(map[string]any)
	if !ok || props["url"] == nil {
		t.Fatalf("GitHub #221 bare prop map not lifted into properties: %+v", bare)
	}
	req, _ := bare["required"].([]any)
	if len(req) != 1 || req[0] != "url" {
		t.Fatalf("GitHub #221 required:true not lifted: %+v", bare)
	}
}

// --- latin1ToUTF8 双编码昵称修复 ---

func TestLatin1ToUTF8DoubleEncodedCJK(t *testing.T) {
	// 构造真正的双编码：把 "用户测试" 的 UTF-8 字节逐字节当 Latin-1 码点拼成字符串
	orig := "用户测试"
	var runes []rune
	for _, b := range []byte(orig) {
		runes = append(runes, rune(b))
	}
	mojibake := string(runes)
	if mojibake == orig {
		t.Fatal("test setup error: mojibake must differ from orig")
	}
	if got := latin1ToUTF8(mojibake); got != orig {
		t.Fatalf("latin1ToUTF8(%q) = %q, want %q", mojibake, got, orig)
	}
	if got := fixNicknameMojibake(mojibake, "123456"); got != orig {
		t.Fatalf("fixNicknameMojibake(%q) = %q, want %q", mojibake, got, orig)
	}
	// 纯 ASCII 与正常中文保持不变
	if got := latin1ToUTF8("alice_01"); got != "alice_01" {
		t.Fatalf("ASCII altered: %q", got)
	}
	if got := latin1ToUTF8("正常中文"); got != "正常中文" {
		t.Fatalf("clean CJK altered: %q", got)
	}
}

// --- traeInterceptResponse：流式转换 / 非流式聚合 / 流内错误分类 ---

func TestTraeInterceptResponseStreamSuccess(t *testing.T) {
	soloSSE := strings.Join([]string{
		"event: metadata",
		`data: {"request_id":"r1"}`,
		"",
		"event: output",
		`data: {"response":"你好","reasoning_content":"想一下"}`,
		"",
		"event: output",
		`data: {"tool_calls":[{"index":0,"id":"call_1","type":"function","function_call":{"name":"bash","arguments":"{\"cmd\":\"ls\"}","namespace":"ns"}}]}`,
		"",
		"event: token_usage",
		`data: {"input_tokens":12,"output_tokens":8}`,
		"",
		"event: done",
		`data: {"finish_reason":"stop"}`,
		"",
	}, "\n")
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(soloSSE)),
	}
	m := &Manager{}
	reader, retryMs, err := m.traeInterceptResponse(resp, "glm-5.2", true)
	if err != nil || retryMs != 0 || reader == nil {
		t.Fatalf("unexpected intercept result: reader=%v retryMs=%d err=%v", reader, retryMs, err)
	}
	outBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	out := string(outBytes)
	for _, want := range []string{
		`"object":"chat.completion.chunk"`,
		`"role":"assistant"`,
		`"content":"你好"`,
		`"reasoning_content":"想一下"`,
		`"function":{"arguments":"{\"cmd\":\"ls\"}","name":"bash"}`,
		`"prompt_tokens":12`,
		`"completion_tokens":8`,
		`"finish_reason":"tool_calls"`,
		"data: [DONE]\n\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("converted SSE missing %q\nfull:\n%s", want, out)
		}
	}
	if strings.Contains(out, `"namespace"`) {
		t.Fatalf("SOLO namespace must be stripped: %s", out)
	}
}

func TestTraeInterceptResponseNonStreamAggregate(t *testing.T) {
	soloSSE := strings.Join([]string{
		"event: output",
		`data: {"response":"hello "}`,
		"",
		"event: output",
		`data: {"response":"world","reasoning_content":"ok"}`,
		"",
		"event: token_usage",
		`data: {"input_tokens":5,"output_tokens":3}`,
		"",
		"event: done",
		`data: {"finish_reason":"stop"}`,
		"",
	}, "\n")
	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Length": []string{"999"}},
		ContentLength: 999,
		Body:          io.NopCloser(strings.NewReader(soloSSE)),
	}
	m := &Manager{}
	reader, _, err := m.traeInterceptResponse(resp, "glm-5.2", false)
	if err != nil || reader == nil {
		t.Fatalf("non-stream intercept failed: reader=%v err=%v", reader, err)
	}
	if resp.Header.Get("Content-Length") != "" || resp.ContentLength != -1 {
		t.Fatalf("Content-Length must be cleared, header=%q len=%d", resp.Header.Get("Content-Length"), resp.ContentLength)
	}
	raw, _ := io.ReadAll(reader)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("non-stream body not valid JSON: %v (%s)", err, string(raw))
	}
	if doc["object"] != "chat.completion" || doc["model"] != "glm-5.2" {
		t.Fatalf("unexpected completion envelope: %+v", doc)
	}
	msg := doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "hello world" || msg["reasoning_content"] != "ok" {
		t.Fatalf("aggregated message wrong: %+v", msg)
	}
}

func TestTraeInterceptResponseStreamErrorClassification(t *testing.T) {
	m := &Manager{}

	// 4001 与 4027 → 确定性错误（改写 HTTP 400，不可重试）
	for _, code := range []int{4001, 4027} {
		body := "event: metadata\ndata: {}\n\nevent: error\ndata: {\"code\":" +
			strconv.Itoa(code) + ",\"message\":\"bad param\"}\n\n"
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		reader, retryMs, err := m.traeInterceptResponse(resp, "glm-5.2", true)
		if err != nil || retryMs != 0 || reader != nil {
			t.Fatalf("code=%d should rewrite to 400 client error, got reader=%v retry=%d err=%v", code, reader, retryMs, err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("code=%d status = %d, want 400", code, resp.StatusCode)
		}
		rewritten, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(rewritten), "bad param") {
			t.Fatalf("code=%d rewritten body missing reason: %s", code, string(rewritten))
		}
	}

	// 4006 / 1005 / 4008 → BillingLockError{Until: NextUtc8DayStartMs}
	for _, code := range []string{"4006", "1005", "4008"} {
		body := "event: error\ndata: {\"code\":" + code + ",\"message\":\"quota limit\"}\n\n"
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		_, _, err := m.traeInterceptResponse(resp, "glm-5.2", true)
		var ble *upstreamerr.BillingLockError
		if !errors.As(err, &ble) {
			t.Fatalf("code=%s must yield BillingLockError, got %T (%v)", code, err, err)
		}
		if ble.Until.IsZero() {
			t.Fatalf("code=%s BillingLockError.Until must be set", code)
		}
	}

	// 其余错误码 → 透出真实错误码与文案
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("event: error\ndata: {\"code\":5099,\"message\":\"upstream boom\"}\n\n")),
	}
	_, _, err := m.traeInterceptResponse(resp, "glm-5.2", true)
	if err == nil || !strings.Contains(err.Error(), "5099") || !strings.Contains(err.Error(), "upstream boom") {
		t.Fatalf("other error must surface real code & message, got %v", err)
	}
}

// --- ClaimTraeDaily：完整客户端头 + 从持久化代次起跑 ---

func TestClaimTraeDailyCheckinHeadersAndPersistedGeneration(t *testing.T) {
	m := newTestManager(t).m
	id, ref := NewAccountID("trae")
	_ = m.AddAccount(Account{
		ID: id, Provider: "trae", Enabled: true, CredentialRef: ref,
		TraeCheckinDeviceGeneration: 2,
	})
	cred := &TraeCredential{AccessToken: "tok", RefreshToken: "rt", UID: "uid-42", DeviceID: "devbase"}
	data, _ := json.Marshal(cred)
	_ = m.SetCredential("trae", ref, data, 1, true)

	baseDev := traeCheckinHeaders(cred, cred.UID)["X-Device-Id"]
	wantGen2 := DeriveCheckinDeviceID(baseDev, 2)
	wantGen3 := DeriveCheckinDeviceID(baseDev, 3)

	var gotDevIDs []string
	var calls int
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-Market-Client-Id") == "" || r.Header.Get("X-Lscbd-Aid") == "" {
			t.Errorf("ClaimTraeDaily must use traeCheckinHeaders, got headers=%v", r.Header)
		}
		gotDevIDs = append(gotDevIDs, r.Header.Get("X-Device-Id"))
		if calls == 1 {
			w.Write([]byte(`{"code":9074,"message":"too many users"}`))
			return
		}
		w.Write([]byte(`{"code":0,"data":{"credit":150}}`))
	})
	restoreTraeUGHost(t, srv.URL)

	outcome, err := m.ClaimTraeDaily(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "claimed" || outcome.Credit != 150 {
		t.Fatalf("unexpected claim outcome: %+v", outcome)
	}
	if len(gotDevIDs) != 2 || gotDevIDs[0] != wantGen2 || gotDevIDs[1] != wantGen3 {
		t.Fatalf("device generation sequence = %v, want [%s, %s]", gotDevIDs, wantGen2, wantGen3)
	}
	acc, _ := m.FindAccount(id)
	if acc.TraeCheckinDeviceGeneration != 3 {
		t.Fatalf("persisted generation = %d, want 3", acc.TraeCheckinDeviceGeneration)
	}
}

// --- RefreshTraeAccount 终态/瞬态判据与 RefreshAllTrae ---

func TestRefreshTraeAccountTerminalVsTransient(t *testing.T) {
	m := newTestManager(t).m
	id, ref := NewAccountID("trae")
	_ = m.AddAccount(Account{ID: id, Provider: "trae", Enabled: true, CredentialRef: ref})
	cred := &TraeCredential{AccessToken: "tok", RefreshToken: "rt-1", UID: "u1"}
	data, _ := json.Marshal(cred)
	_ = m.SetCredential("trae", ref, data, nowMillis()+10*60*1000, true)

	// 502 瞬态错误不能标死 Refreshable
	srv502 := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"upstream timeout"}`))
	})
	restoreTraeOAuthHost(t, srv502.URL)
	if err := m.RefreshTraeAccount(context.Background(), id); err == nil || errors.Is(err, ErrRefreshTokenExpired) {
		t.Fatalf("502 must be non-terminal error, got %v", err)
	}
	if acc, _ := m.FindAccount(id); !acc.Refreshable {
		t.Fatal("502 must NOT mark Refreshable=false")
	}

	// 400 + invalid_grant 终态标记 Refreshable=false
	srv400 := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	restoreTraeOAuthHost(t, srv400.URL)
	if err := m.RefreshTraeAccount(context.Background(), id); !errors.Is(err, ErrRefreshTokenExpired) {
		t.Fatalf("invalid_grant must yield ErrRefreshTokenExpired, got %v", err)
	}
	if acc, _ := m.FindAccount(id); acc.Refreshable {
		t.Fatal("invalid_grant must mark Refreshable=false")
	}
}

// --- TraeModelsFor 动态目录 + traeAugment 真实通道路由 ---

func TestTraeModelsForAndChannelRouting(t *testing.T) {
	InvalidateTraeCatalogCache()
	t.Cleanup(InvalidateTraeCatalogCache)

	m := newTestManager(t).m
	// 无账号时离线回落静态兜底表（且不缓存）
	if fb := TraeModelsFor(m); len(fb) != len(traeFallbackModels()) {
		t.Fatalf("offline fallback len = %d, want %d", len(fb), len(traeFallbackModels()))
	}

	id, ref := NewAccountID("trae")
	_ = m.AddAccount(Account{ID: id, Provider: "trae", Enabled: true, CredentialRef: ref})
	cred := &TraeCredential{AccessToken: "tok", RefreshToken: "rt", UID: "u1", MachineID: "m1", DeviceID: "d1"}
	data, _ := json.Marshal(cred)
	_ = m.SetCredential("trae", ref, data, time.Now().Add(2*time.Hour).UnixMilli(), true)

	var hits atomic.Int32
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !strings.HasSuffix(r.URL.Path, traeBatchModelsPath) {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(`{"function_configs":[
			{"function":"chat","config_info_list":[
				{"config_name":"non-callable","usage":"chat_completion","config_switch":true,"display_config":{"display_name":"Bad"}}
			]},
			{"function":"solo_coder","config_info_list":[
				{"config_name":"minimax-m2.7","usage":"chat_completion","config_switch":true,"is_invisible_to_user":false,
				 "display_config":{"display_name":"MiniMax M2.7"},
				 "display_contact_config":"{\"consumption_rate\":{\"enable\":true,\"data\":{\"rate\":0.2}}}",
				 "context_window_tokens":{"dev":200000}},
				{"config_name":"hidden-agent","usage":"chat_completion","config_switch":true,"is_invisible_to_user":true,
				 "display_config":{"display_name":"Hidden"}}
			]},
			{"function":"solo_agent","config_info_list":[
				{"config_name":"free-promo","usage":"chat_completion","config_switch":true,
				 "display_config":{"display_name":"Free Promo"},
				 "display_contact_config":"{\"consumption_rate\":{\"enable\":true,\"data\":{\"rate\":0}}}"}
			]}
		]}`))
	})
	restoreTraeAgentHost(t, srv.URL)

	models := TraeModelsFor(m)
	if len(models) != 2 {
		t.Fatalf("expected 2 callable visible models, got %+v", models)
	}
	// 第二次走缓存
	_ = TraeModelsFor(m)
	if hits.Load() != 1 {
		t.Fatalf("catalog should be cached, hits=%d", hits.Load())
	}
	byID := map[string]string{}
	for _, md := range models {
		byID[md.ID] = md.Alias
	}
	if byID["minimax-m2.7"] != "MiniMax M2.7 · x0.2" {
		t.Fatalf("minimax-m2.7 alias wrong: %q", byID["minimax-m2.7"])
	}
	if byID["free-promo"] != "Free Promo · 免费" {
		t.Fatalf("free-promo alias wrong: %q", byID["free-promo"])
	}

	// 验证 traeAugment 路由到真实通道 solo_coder 而非硬编码 solo_work_lite
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/chat", nil)
	out, err := m.traeAugment(req, []byte(`{"model":"minimax-m2.7","messages":[{"role":"user","content":"hi"}]}`), "jethub-trae", id, "minimax-m2.7")
	if err != nil {
		t.Fatal(err)
	}
	var solo map[string]any
	_ = json.Unmarshal(out, &solo)
	if solo["function"] != "solo_coder" {
		t.Fatalf("traeAugment function = %v, want solo_coder", solo["function"])
	}
	if sid, _ := solo["session_id"].(string); sid == "" {
		t.Fatal("traeAugment must inject session_id")
	}

	// 未知模型仍回落 solo_work_lite
	out2, err := m.traeAugment(req, []byte(`{"model":"unknown-model","messages":[]}`), "jethub-trae", id, "unknown-model")
	if err != nil {
		t.Fatal(err)
	}
	var solo2 map[string]any
	_ = json.Unmarshal(out2, &solo2)
	if solo2["function"] != "solo_work_lite" {
		t.Fatalf("unknown model function = %v, want solo_work_lite", solo2["function"])
	}
	_ = bytes.NewReader
}
