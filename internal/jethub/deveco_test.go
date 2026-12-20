package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 登录 URL / JWT 形状判据
// ---------------------------------------------------------------------------

func TestDevecoLoginURLShape(t *testing.T) {
	u := devecoLoginURL(10101, "abc123")
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Path != devecoLoginApplyPath {
		t.Fatalf("login path = %q, want %q", parsed.Path, devecoLoginApplyPath)
	}
	q := parsed.Query()
	if q.Get("port") != "10101" || q.Get("appid") != devecoAppID || q.Get("code") != "abc123" {
		t.Fatalf("login query wrong: %v", q)
	}
}

func TestDevecoJwtShapeGuard(t *testing.T) {
	valid := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcDEF-_123"
	if !devecoLooksLikeJwt(valid) {
		t.Fatal("valid JWT rejected")
	}
	// 尾部容许 1–2 个 =（一律拒绝会把正常登录判成失败）。
	if !devecoLooksLikeJwt(valid + "=") || !devecoLooksLikeJwt(valid + "==") {
		t.Fatal("trailing = must be tolerated")
	}
	// 「JWT + 不含空白的尾巴」必须拒绝（评审 Y4 实测：旧判据会放过它，
	// 坏票被存进凭据后每一步都拿坏票打上游）。
	if devecoLooksLikeJwt(valid + "<html>oops") {
		t.Fatal("JWT+tail must be rejected")
	}
	if devecoLooksLikeJwt("aaa.bbb") || devecoLooksLikeJwt("") || devecoLooksLikeJwt("plain text") {
		t.Fatal("non-JWT shapes must be rejected")
	}
}

// ---------------------------------------------------------------------------
// 两步换证
// ---------------------------------------------------------------------------

// newDevecoExchangeMock 起一个 mock 站：① temptoken/check → 裸 JWT；
// ② jwToken/check → userInfo。step1/step2 可替换响应形态。
func newDevecoExchangeMock(t *testing.T, step1 func(w http.ResponseWriter), step2 func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "temptoken/check"):
			step1(w)
		case strings.Contains(r.URL.Path, "jwToken/check"):
			step2(w)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	old := devecoAPIBase
	devecoAPIBase = srv.URL
	t.Cleanup(func() { devecoAPIBase = old })
	return srv
}

const devecoTestJWT = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcDEF-_123"

func TestDevecoExchangeTempTokenOK(t *testing.T) {
	newDevecoExchangeMock(t,
		func(w http.ResponseWriter) {
			fmt.Fprint(w, devecoTestJWT) // 裸 JWT 文本（不是 JSON）
		},
		func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":true,"userInfo":{"accessToken":"tok-136","userId":"u-1","name":"demo****","realName":"false","refreshToken":""}}`)
		},
	)
	cred, err := devecoExchangeTempToken(context.Background(), "temp-tok")
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessToken != "tok-136" || cred.JWT != devecoTestJWT {
		t.Fatalf("credential wrong: %+v", cred)
	}
	if cred.UserID != "u-1" || cred.UserName != "demo****" || cred.SiteID != "1" {
		t.Fatalf("identity fields wrong: %+v", cred)
	}
	if cred.RealName == nil || *cred.RealName {
		t.Fatalf("realName must normalize to explicit false, got %+v", cred.RealName)
	}
	// access 过期 = 本地记账 now+30min。
	if cred.ExpiresAtMs < nowMillis()+devecoAccessTokenTTLMS-5000 || cred.ExpiresAtMs > nowMillis()+devecoAccessTokenTTLMS+5000 {
		t.Fatalf("expiresAt must be now+30m, got %d", cred.ExpiresAtMs)
	}
	// ⚠️ 上游 refreshToken 恒空 ⇒ 不塞进凭据（续期只靠 jwt）。
	if cred.RefreshToken != "" {
		t.Fatalf("refreshToken must stay empty: %q", cred.RefreshToken)
	}
}

func TestDevecoExchangeFailures(t *testing.T) {
	// ① 响应不是 JWT（上游错误报文）：挡在第一步，给出可读原因。
	newDevecoExchangeMock(t,
		func(w http.ResponseWriter) { fmt.Fprint(w, `{"code":500,"message":"boom"}`) },
		func(w http.ResponseWriter) { t.Error("step 2 must not be reached") },
	)
	if _, err := devecoExchangeTempToken(context.Background(), "t"); err == nil || !strings.Contains(err.Error(), "不是 JWT") {
		t.Fatalf("non-JWT step1 must fail with readable error: %v", err)
	}

	// ② status != true：换证被拒。
	newDevecoExchangeMock(t,
		func(w http.ResponseWriter) { fmt.Fprint(w, devecoTestJWT) },
		func(w http.ResponseWriter) { fmt.Fprint(w, `{"status":false,"message":"jwt expired"}`) },
	)
	if _, err := devecoExchangeTempToken(context.Background(), "t"); err == nil || !strings.Contains(err.Error(), "status 不为 true") {
		t.Fatalf("status=false must fail: %v", err)
	}

	// ③ 缺 accessToken：不产出半成品（空白 token = 已登录但永远 401）。
	newDevecoExchangeMock(t,
		func(w http.ResponseWriter) { fmt.Fprint(w, devecoTestJWT) },
		func(w http.ResponseWriter) { fmt.Fprint(w, `{"status":true,"userInfo":{"accessToken":""}}`) },
	)
	if _, err := devecoExchangeTempToken(context.Background(), "t"); err == nil || !strings.Contains(err.Error(), "accessToken") {
		t.Fatalf("missing accessToken must fail: %v", err)
	}
}

// TestDevecoLoginCallbackFlow 端到端：起回调 server → 错 code 只等不失败 →
// 正确回调（siteId=1 + tempToken）→ 换证落定；quit 回调 = 终态失败。
func TestDevecoLoginCallbackFlow(t *testing.T) {
	newDevecoExchangeMock(t,
		func(w http.ResponseWriter) { fmt.Fprint(w, devecoTestJWT) },
		func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":true,"userInfo":{"accessToken":"tok-flow","userId":"u-flow"}}`)
		},
	)
	flow, err := StartDevecoLogin(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer flow.cancel()

	// 从登录 URL 提取实际端口与 nonce。
	parsed, err := url.Parse(flow.LoginURL)
	if err != nil {
		t.Fatal(err)
	}
	port := parsed.Query().Get("port")
	nonce := parsed.Query().Get("code")
	if port == "" || len(nonce) != 32 {
		t.Fatalf("login URL malformed: %s", flow.LoginURL)
	}
	callbackBase := "http://127.0.0.1:" + port + devecoCallbackPath

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// 错 code：只能继续等（绝不能判失败）。
	rec := httptest.NewRecorder()
	resp, err := noRedirect.Get(callbackBase + "?code=WRONG&tempToken=x&siteId=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp
	if rec.Code != 0 { // recorder unused; use direct client below
		_ = rec
	}
	r2, err := noRedirect.Get(callbackBase + "?code=WRONG&tempToken=x&siteId=1")
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Body.Close()
	if r2.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong code must answer 400 (keep waiting), got %d", r2.StatusCode)
	}
	select {
	case outcome := <-flow.Result:
		t.Fatalf("wrong code must NOT settle the flow: %+v", outcome)
	case <-time.After(150 * time.Millisecond):
	}

	// quit 回调 = 用户取消（终态失败）。
	r3, err := noRedirect.Get(callbackBase + "?code=" + nonce + "&quit=1")
	if err != nil {
		t.Fatal(err)
	}
	defer r3.Body.Close()
	select {
	case outcome := <-flow.Result:
		if outcome.Err == nil {
			t.Fatal("quit must fail the flow")
		}
		if !strings.Contains(outcome.Err.Error(), "取消") {
			t.Fatalf("quit error wrong: %v", outcome.Err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("quit callback must settle the flow")
	}
}

func TestDevecoLoginCallbackSuccess(t *testing.T) {
	newDevecoExchangeMock(t,
		func(w http.ResponseWriter) { fmt.Fprint(w, devecoTestJWT) },
		func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":true,"userInfo":{"accessToken":"tok-success","userId":"u-ok","name":"nick"}}`)
		},
	)
	flow, err := StartDevecoLogin(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer flow.cancel()
	parsed, _ := url.Parse(flow.LoginURL)
	port := parsed.Query().Get("port")
	nonce := parsed.Query().Get("code")

	// tempToken 带 `&` 尾巴的畸形形态：截断到第一个 & 后仍能换证。
	callback := fmt.Sprintf("http://127.0.0.1:%s%s?code=%s&tempToken=temp-abc&extra=1&siteId=1", port, devecoCallbackPath, nonce)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("success must redirect to the login-success page, got %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Location"), devecoLoginSuccessPath) {
		t.Fatalf("redirect target wrong: %q", resp.Header.Get("Location"))
	}
	select {
	case outcome := <-flow.Result:
		if outcome.Err != nil {
			t.Fatalf("flow must succeed: %v", outcome.Err)
		}
		var cred DevecoCredential
		if err := json.Unmarshal(outcome.CredentialJSON, &cred); err != nil {
			t.Fatal(err)
		}
		if cred.AccessToken != "tok-success" || cred.JWT != devecoTestJWT {
			t.Fatalf("credential wrong: %+v", cred)
		}
		if !outcome.Refreshable {
			t.Fatal("jwt present ⇒ refreshable must be true")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("success callback must settle the flow")
	}
}

// TestDevecoLoginCallbackSiteGuard 非中国站回调：终态失败（只支持 siteId=1）。
func TestDevecoLoginCallbackSiteGuard(t *testing.T) {
	flow, err := StartDevecoLogin(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer flow.cancel()
	parsed, _ := url.Parse(flow.LoginURL)
	port := parsed.Query().Get("port")
	nonce := parsed.Query().Get("code")
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(fmt.Sprintf("http://127.0.0.1:%s%s?code=%s&tempToken=x&siteId=2", port, devecoCallbackPath, nonce))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case outcome := <-flow.Result:
		if outcome.Err == nil || !strings.Contains(outcome.Err.Error(), "siteId") {
			t.Fatalf("site guard must fail with siteId reason: %+v", outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("site guard must settle the flow")
	}
}

// ---------------------------------------------------------------------------
// 目录解析
// ---------------------------------------------------------------------------

func TestDevecoCatalogParse(t *testing.T) {
	payload := map[string]any{
		"body": map[string]any{
			"version": 19,
			"inner_models": []any{
				map[string]any{
					"model_configs": []any{
						map[string]any{"model_id": "DeepSeek-V4.1-Flash-1017", "context_window": 1048576, "output": 131072, "thinking_mode": "on", "input_modalities": []any{"text", "image", "video"}},
						map[string]any{"model_id": "GLM-5.3", "context_window": 170000, "output": 32000, "thinking_mode": "on"},
						map[string]any{"model_id": "Qwen3_5_397B", "context_window": 200000, "output": 64000, "thinking_mode": "off"},
						map[string]any{"context_window": 1}, // 缺 model_id ⇒ 丢弃
					},
					"task_default_model_map": map[string]any{"blacklist": "Qwen3_5_397B, Other"},
				},
			},
		},
	}
	catalog, err := parseDevecoCatalog(payload)
	if err != nil || catalog == nil {
		t.Fatalf("parse: %v", err)
	}
	if len(catalog.Models) != 3 {
		t.Fatalf("models = %d, want 3 (id-less entry dropped)", len(catalog.Models))
	}
	if len(catalog.Blacklist) != 2 || catalog.Blacklist[0] != "Qwen3_5_397B" {
		t.Fatalf("blacklist wrong: %v", catalog.Blacklist)
	}
	exposed := devecoExposedModels(catalog)
	if len(exposed) != 2 {
		t.Fatalf("exposed = %d, want 2 (blacklist filtered)", len(exposed))
	}
	m, ok := devecoModelByID(catalog, "DeepSeek-V4.1-Flash-1017")
	if !ok || m.ContextWindow != 1048576 || m.MaxOutputTokens != 131072 || m.Thinking == nil || !*m.Thinking {
		t.Fatalf("model fields wrong: %+v", m)
	}
	// 三态纪律：thinking_mode off ⇒ 明确 false；缺失 ⇒ nil（未知）。
	// ⚠️ Qwen3_5_397B 在 blacklist 里（暴露列表外）——三态判据查**全量** Models。
	var qwen *devecoCatalogModel
	for i := range catalog.Models {
		if catalog.Models[i].ID == "Qwen3_5_397B" {
			qwen = &catalog.Models[i]
		}
	}
	if qwen == nil || qwen.Thinking == nil || *qwen.Thinking {
		t.Fatalf("thinking off must be explicit false: %+v", qwen)
	}
	if g, _ := devecoModelByID(catalog, "GLM-5.3"); len(g.InputModalities) != 0 {
		t.Fatalf("missing input_modalities must stay unknown (nil), got %v", g.InputModalities)
	}
	// 大小写敏感：上游 model id 是精确串。
	if _, ok := devecoModelByID(catalog, "deepseek-v4.1-flash-1017"); ok {
		t.Fatal("model id lookup must be case-sensitive")
	}
}

// ---------------------------------------------------------------------------
// 会话池
// ---------------------------------------------------------------------------

func TestDevecoSessionPool(t *testing.T) {
	resetDevecoSessionPool()
	oldTTL, oldGap := devecoSessionTTLMS, devecoNewSessionMinGapMS
	devecoSessionTTLMS, devecoNewSessionMinGapMS = 120, 60 // ms：测试尺度
	t.Cleanup(func() {
		devecoSessionTTLMS, devecoNewSessionMinGapMS = oldTTL, oldGap
		resetDevecoSessionPool()
	})

	s1, c1 := devecoAcquireSession("acct-a")
	if !strings.HasPrefix(s1, "ses_") || len(s1) != 30 || len(c1) != 32 {
		t.Fatalf("session/chat id shape wrong: %q/%q", s1, c1)
	}
	// TTL 内复用同一会话（连续对话落同一上游会话）。
	s2, c2 := devecoAcquireSession("acct-a")
	if s2 != s1 || c2 != c1 {
		t.Fatalf("TTL hit must reuse the session: %q vs %q", s2, s1)
	}
	// 不同账号互相隔离。
	s3, _ := devecoAcquireSession("acct-b")
	if s3 == s1 {
		t.Fatal("different accounts must get different sessions")
	}
	// TTL 过期 ⇒ 轮换（新建间隔 60ms 内第二次创建会等待——这里测形状与变化）。
	time.Sleep(140 * time.Millisecond)
	s4, _ := devecoAcquireSession("acct-a")
	if s4 == s1 {
		t.Fatal("expired session must rotate")
	}
	if !strings.HasPrefix(s4, "ses_") || len(s4) != 30 {
		t.Fatalf("rotated session shape wrong: %q", s4)
	}
}

// ---------------------------------------------------------------------------
// 请求侧 tuning（max_tokens 夹取 + 结构化思考门限）
// ---------------------------------------------------------------------------

func TestDevecoTuneBody(t *testing.T) {
	m := newTestManager(t).m
	// 无账号 ⇒ 目录走兜底表（GLM-5.3: output 32000, thinking on）。
	tune := func(model string, body map[string]any) map[string]any {
		m.devecoTuneBody(body, model)
		return body
	}

	// ① 小预算（< 512）：夹取到地板 128，**不开思考**（否则「想了很久一个字没回」）。
	body := tune("GLM-5.3", map[string]any{"max_tokens": 200})
	if body["max_tokens"] != 200 {
		t.Fatalf("200 >= floor 128 must stay, got %v", body["max_tokens"])
	}
	if _, ok := body["thinking"]; ok {
		t.Fatal("budget < 512 must NOT enable thinking")
	}

	// ② 超目录上限：夹到 32000；预算 ≥ 512 ⇒ 注入结构化思考。
	body = tune("GLM-5.3", map[string]any{"max_tokens": 1000000})
	if body["max_tokens"] != 32000 {
		t.Fatalf("max_tokens must clamp to catalog output cap, got %v", body["max_tokens"])
	}
	thinking, ok := body["thinking"].(map[string]any)
	if !ok || thinking["type"] != "enabled" {
		t.Fatalf("thinking must be injected for big budgets: %v", body["thinking"])
	}

	// ③ 地板：max_tokens 低于 128 ⇒ 夹到 128。
	body = tune("GLM-5.3", map[string]any{"max_tokens": 10})
	if body["max_tokens"] != devecoMinMaxTokens {
		t.Fatalf("floor clamp wrong: %v", body["max_tokens"])
	}

	// ④ 客户端显式带 thinking ⇒ 尊重（不覆盖）。
	body = tune("GLM-5.3", map[string]any{"max_tokens": 2000, "thinking": map[string]any{"type": "disabled"}})
	if thinking, _ := body["thinking"].(map[string]any); thinking["type"] != "disabled" {
		t.Fatalf("client-supplied thinking must be respected: %v", body["thinking"])
	}

	// ⑤ 未知模型：不按目录夹取（绝不编数字），也不开思考。
	body = tune("totally-unknown", map[string]any{"max_tokens": 999999})
	if body["max_tokens"] != 999999 {
		t.Fatalf("unknown model must not be clamped by an invented cap: %v", body["max_tokens"])
	}
	if _, ok := body["thinking"]; ok {
		t.Fatal("unknown model must not get thinking")
	}
}

// ---------------------------------------------------------------------------
// 响应侧拦截
// ---------------------------------------------------------------------------

func devecoSSEResponse(t *testing.T, frames string) *http.Response {
	t.Helper()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(frames)),
	}
}

func TestDevecoInterceptInStreamErrors(t *testing.T) {
	m := newTestManager(t).m

	// 形态 3：200 + 流内 error 帧（新会话限流）——不拦截就会被当成功空流吞掉。
	resp := devecoSSEResponse(t, "id: 1\nevent: error\ndata: {\"error\":{\"message\":\"Request failed. Please switch models and retry\",\"type\":\"UserSessionLimitExceeded\",\"code\":\"403\"}}\n\n")
	_, _, err := m.devecoInterceptResponse(resp, "GLM-5.3", true)
	if err == nil || !strings.Contains(err.Error(), "新建会话限流") {
		t.Fatalf("session limit frame must classify as rate limit: %v", err)
	}

	// 形态 2：200 + 裸 errorCode 4016（access 失效）⇒ 认证类（换号/重登）。
	resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"errorCode":4016,"errorMsg":"invalid accessToken."}`)),
	}
	_, _, err = m.devecoInterceptResponse(resp, "GLM-5.3", false)
	if err == nil || !strings.Contains(err.Error(), "凭据已失效") {
		t.Fatalf("4016 must classify as auth: %v", err)
	}

	// 形态 1：4xx + {error}（InvalidModel，code "403" **不能**当认证失败）。
	resp = &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"generic","type":"InvalidModel","code":"403","param":{"originalMessage":"model not found: foo"}}}`)),
	}
	_, _, err = m.devecoInterceptResponse(resp, "foo", true)
	if err == nil || !strings.Contains(err.Error(), "模型不在当前可用目录") {
		t.Fatalf("InvalidModel must classify as invalid model (not auth): %v", err)
	}
	if strings.Contains(err.Error(), "凭据已失效") {
		t.Fatal("InvalidModel code 403 must NOT be treated as auth failure")
	}
	// 文案合并：originalMessage 必须进错误文案（通用话术没有信息量）。
	if !strings.Contains(err.Error(), "model not found: foo") {
		t.Fatalf("originalMessage must be merged into the error: %v", err)
	}
}

func TestDevecoInterceptPassthrough(t *testing.T) {
	m := newTestManager(t).m

	// 正常 SSE：字节级还原（含每帧 usage / id: 行——一字节不差）。
	sse := "id: 1\ndata: {\"model\":\"GLM-5.3\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"total_tokens\":9}}\n\ndata: [DONE]\n\n"
	resp := devecoSSEResponse(t, sse)
	r, _, err := m.devecoInterceptResponse(resp, "GLM-5.3", true)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != sse {
		t.Fatalf("valid SSE must pass through byte-identical:\n got %q\nwant %q", got, sse)
	}

	// 正常非流式 JSON：body 还原透传。
	jsonBody := `{"id":"x","choices":[{"message":{"content":"ok"}}]}`
	resp2 := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(jsonBody)),
	}
	_, _, err = m.devecoInterceptResponse(resp2, "GLM-5.3", false)
	if err != nil {
		t.Fatalf("valid JSON must pass through: %v", err)
	}
	rest, _ := io.ReadAll(resp2.Body)
	if string(rest) != jsonBody {
		t.Fatalf("JSON body must be restored: %q", rest)
	}
}

// ---------------------------------------------------------------------------
// 积分/配额
// ---------------------------------------------------------------------------

func TestDevecoShouldFallbackToQuota(t *testing.T) {
	cases := []struct {
		status int
		body   map[string]any
		want   bool
	}{
		{404, nil, true},
		{501, nil, true},
		{409, nil, true},
		{200, map[string]any{"code": "409"}, true},
		{200, map[string]any{"code": 409}, true}, // 数字形态也认
		{401, nil, true},                          // 无业务码的 401
		{401, map[string]any{"code": "124002"}, true},
		{401, map[string]any{"code": "403"}, false}, // 其它 401 不回退
		{500, nil, false},                            // 5xx 故障不得藏进回退
		{200, map[string]any{"code": 200, "data": map[string]any{}}, false},
	}
	for _, tc := range cases {
		if got := devecoShouldFallbackToQuota(tc.status, tc.body); got != tc.want {
			t.Errorf("fallback(%d, %v) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestDevecoParseCreditAndQuotaBalance(t *testing.T) {
	// 积分形态。
	balance := devecoParseCreditBalance(map[string]any{
		"code": 200,
		"data": map[string]any{"availableCredit": 123.5, "totalGrantedCredit": 500, "totalUsedCredit": 376.5},
	})
	if balance == nil || balance.Total != 123.5 || !balance.IsCredit || len(balance.Packages) != 1 {
		t.Fatalf("credit balance wrong: %+v", balance)
	}
	if balance.Packages[0].Total != 500 || balance.Packages[0].Used != 376.5 {
		t.Fatalf("credit package wrong: %+v", balance.Packages[0])
	}
	// 配额窗口形态：总数取**最宽窗口**（不相加成数倍）。
	balance = devecoParseQuotaBalance(map[string]any{
		"windows": []any{
			map[string]any{"name": "daily", "used": 10, "total": 100, "nextResetTime": "2026-12-21"},
			map[string]any{"name": "monthly", "used": 50, "total": 1000},
		},
	})
	if balance == nil || balance.Total != 950 {
		t.Fatalf("quota balance must use the widest window: %+v", balance)
	}
	if len(balance.Packages) != 2 || balance.Packages[0].Unit != "token" || balance.Packages[0].CycleEndTime != "2026-12-21" {
		t.Fatalf("quota packages wrong: %+v", balance.Packages)
	}
}