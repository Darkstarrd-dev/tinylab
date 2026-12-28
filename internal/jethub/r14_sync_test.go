package jethub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// ── Wave 1: 存量渠道修复与行为护栏 ──────────────────────────────────────────

func TestR14Wave1DevecoQuotaResetAndBillingLock(t *testing.T) {
	m := newTestManager(t).m
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, loc)

	// 完整 YYYY-MM-DD HH:MM:SS（UTC+8）应精确解析
	got := devecoQuotaResetAtMs("QuotaExhausted, next reset at 2026-12-28 18:30:00", now.UnixMilli())
	want := time.Date(2026, 12, 28, 18, 30, 0, 0, loc).UnixMilli()
	if got != want {
		t.Fatalf("devecoQuotaResetAtMs exact = %d, want %d", got, want)
	}
	// 已过时刻或非法日期兜底到下一个 UTC+8 00:00
	gotFallback := devecoQuotaResetAtMs("QuotaExhausted, next reset at 2026-02-30 12:00:00", now.UnixMilli())
	wantFallback := NextUtc8DayStartMs(now.UnixMilli())
	if gotFallback != wantFallback {
		t.Fatalf("devecoQuotaResetAtMs fallback = %d, want %d", gotFallback, wantFallback)
	}

	resp := &http.Response{
		StatusCode: 429,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"QuotaExhausted","message":"daily quota exhausted, reset at 2026-12-28 23:00:00"}}`)),
		Header:     http.Header{},
	}
	_, _, err := m.devecoInterceptResponse(resp, "deepseek-v4", false)
	var bl *upstreamerr.BillingLockError
	if !errors.As(err, &bl) {
		t.Fatalf("expected BillingLockError for DevEco QuotaExhausted, got %T (%v)", err, err)
	}
}

func TestR14Wave1RaccoonPolicyBlockPriority(t *testing.T) {
	m := newTestManager(t).m
	resp := &http.Response{
		StatusCode: 403,
		Body:       io.NopCloser(strings.NewReader(`{"code":200109,"message":"检测到异常调用行为，当前账号已被临时限制使用"}`)),
		Header:     http.Header{},
	}
	_, _, err := m.raccoonInterceptResponse(resp, "deepseek-v4", false)
	if err == nil {
		t.Fatal("expected policy block error for Raccoon 200109")
	}
	if !strings.Contains(err.Error(), "200109") || !strings.Contains(err.Error(), "异常调用限制") {
		t.Fatalf("unexpected Raccoon policy block error: %v", err)
	}
}

func TestR14Wave1ModelscopeNoProviderSupportedLock(t *testing.T) {
	m := newTestManager(t).m
	resp := &http.Response{
		StatusCode: 503,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"model foo has no provider supported right now"}}`)),
		Header:     http.Header{},
	}
	_, _, err := m.modelscopeInterceptResponse(resp, "foo")
	var bl *upstreamerr.BillingLockError
	if !errors.As(err, &bl) {
		t.Fatalf("expected BillingLockError for ModelScope no provider supported, got %T (%v)", err, err)
	}
}

func TestR14Wave1WorkbuddyConversationIDScope(t *testing.T) {
	m := newTestManager(t).m
	wb := BuddyProducts()["workbuddy"]
	if wb == nil {
		t.Fatal("workbuddy product missing")
	}
	if err := m.AddAccount(Account{
		ID: "wb-1", Provider: "workbuddy", Nickname: "wb-1",
		CredentialRef: "workbuddy/wb-1.json", Enabled: true,
	}); err != nil {
		t.Fatalf("add workbuddy account: %v", err)
	}
	if err := m.CompleteBuddyLoginFromJSON("wb-1", []byte(`{"access_token":"tok","uid":"u1"}`), 0, false); err != nil {
		t.Fatalf("save workbuddy cred: %v", err)
	}
	aug := m.buddyAugment(wb)

	// hy4.1-flash 必须注入稳定 X-Conversation-ID
	req1 := httptest.NewRequest(http.MethodPost, "http://example.test/v1/chat/completions", nil)
	_, err := aug(req1, []byte(`{"model":"hy4.1-flash","messages":[{"role":"user","content":"hi"}]}`), "workbuddy", "wb-1", "hy4.1-flash")
	if err != nil {
		t.Fatalf("workbuddy hy4.1-flash augment err: %v", err)
	}
	cid1 := req1.Header.Get("X-Conversation-ID")
	if cid1 == "" {
		t.Fatal("expected X-Conversation-ID for workbuddy hy4.1-flash")
	}

	// 同账号重复请求保持稳定
	req1b := httptest.NewRequest(http.MethodPost, "http://example.test/v1/chat/completions", nil)
	_, _ = aug(req1b, []byte(`{"model":"hy4.1-flash","messages":[{"role":"user","content":"hi"}]}`), "workbuddy", "wb-1", "hy4.1-flash")
	if req1b.Header.Get("X-Conversation-ID") != cid1 {
		t.Fatalf("expected stable X-Conversation-ID, got %q vs %q", req1b.Header.Get("X-Conversation-ID"), cid1)
	}

	// hy4flash / hy4flash-free 必须排除
	for _, excluded := range []string{"hy4flash", "hy4flash-free"} {
		reqEx := httptest.NewRequest(http.MethodPost, "http://example.test/v1/chat/completions", nil)
		_, _ = aug(reqEx, []byte(`{"model":"`+excluded+`","messages":[{"role":"user","content":"hi"}]}`), "workbuddy", "wb-1", excluded)
		if got := reqEx.Header.Get("X-Conversation-ID"); got != "" {
			t.Fatalf("expected NO X-Conversation-ID for %s, got %q", excluded, got)
		}
	}
}

func TestR14Wave1MonkeycodeMaxTokensClampAnd5xxIntercept(t *testing.T) {
	m := newTestManager(t).m
	if err := m.AddAccount(Account{
		ID: "mc-1", Provider: "monkeycode", Nickname: "mc-1",
		CredentialRef: "mc-1", Enabled: true,
	}); err != nil {
		t.Fatalf("add monkeycode account: %v", err)
	}
	if err := m.SetCredential("monkeycode", "mc-1", []byte(`{"access_token":"sk-mc-1","api_key":"sk-mc-1","signing_secret":"secret-1","cookie":"sid=1"}`), 0, false); err != nil {
		t.Fatalf("save monkeycode cred: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://example.test/v1/chat/completions", nil)
	out, err := m.monkeycodeAugment(req, []byte(`{"model":"monkeycode-basic/deepseek-v4-flash","max_tokens":131072,"messages":[{"role":"user","content":"hi"}]}`), "monkeycode", "mc-1", "monkeycode-basic/deepseek-v4-flash")
	if err != nil {
		t.Fatalf("monkeycodeAugment err: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal augmented body: %v", err)
	}
	if mt, _ := parsed["max_tokens"].(float64); mt != 65536 {
		t.Fatalf("expected max_tokens clamped to 65536, got %v", parsed["max_tokens"])
	}

	respCtx := &http.Response{
		StatusCode: 500,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"This model's maximum context length is 1048576 tokens"}}`)),
		Header:     http.Header{},
	}
	_, _, ierrCtx := m.monkeycodeInterceptResponse(req, respCtx, "monkeycode-basic/deepseek-v4-flash", false)
	if ierrCtx == nil || !strings.Contains(ierrCtx.Error(), "上下文长度超出模型上限") {
		t.Fatalf("expected MonkeyCode 5xx context overflow error, got %v", ierrCtx)
	}

	respParam := &http.Response{
		StatusCode: 502,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"InvalidParameter","message":"max_tokens should be in range of [1, 65536]"}}`)),
		Header:     http.Header{},
	}
	_, _, ierrParam := m.monkeycodeInterceptResponse(req, respParam, "monkeycode-basic/deepseek-v4-flash", false)
	if ierrParam == nil || !strings.Contains(ierrParam.Error(), "上游参数校验失败") {
		t.Fatalf("expected MonkeyCode 502 InvalidParameter error, got %v", ierrParam)
	}
}

// ── Wave 2: TRAE create_agent_task 协议 ───────────────────────────────────

func TestR14Wave2TraeSealUnsealRoundTrip(t *testing.T) {
	plain := []byte(`{"hello":"trae","n":42}`)
	salt := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	nonce := []byte{11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22}
	bodyB64, pinHex, atStr, err := traeSealPayload(plain, salt, nonce, 1735300000)
	if err != nil {
		t.Fatalf("traeSealPayload err: %v", err)
	}
	if bodyB64 == "" || len(pinHex) == 0 || atStr != "1735300000" {
		t.Fatalf("unexpected seal output: pin=%q at=%q", pinHex, atStr)
	}
	got, err := traeUnsealPayload(bodyB64, pinHex, atStr)
	if err != nil {
		t.Fatalf("traeUnsealPayload err: %v", err)
	}
	if string(got) != string(plain) {
		t.Fatalf("round-trip mismatch: got %q, want %q", string(got), string(plain))
	}
}

func TestR14Wave2TraeSessionRotationAndRejection(t *testing.T) {
	key := "test-trae-rot-" + time.Now().Format("150405.000000")
	s1 := traeAcquireAgentSessionID(key)
	s2 := traeAcquireAgentSessionID(key)
	s3 := traeAcquireAgentSessionID(key)
	s4 := traeAcquireAgentSessionID(key)
	if s1 == "" || s1 != s2 || s2 != s3 {
		t.Fatalf("expected same session_id for 3 turns, got %q / %q / %q", s1, s2, s3)
	}
	if s4 == s1 {
		t.Fatalf("expected session_id rotation on 4th turn, still got %q", s4)
	}

	if !isTraeEndpointRejection(403, `{"message":"access_rejected: model not allowed"}`) {
		t.Fatal("expected 403 access_rejected to be classified as endpoint rejection")
	}
	if isTraeEndpointRejection(200, `{"ok":true}`) {
		t.Fatal("200 must not be endpoint rejection")
	}

	toks := estimateTraeMessageTokens(map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "你好世界这是中文上下文估算测试"},
		},
	})
	if toks <= 0 {
		t.Fatalf("expected positive CJK token estimate, got %d", toks)
	}
}

// ── Wave 3: QwenWork CN & Global ──────────────────────────────────────────

func TestR14Wave3QwenworkPKCECatalogAndProtocols(t *testing.T) {
	verifier, challenge := qwenworkCreatePKCE()
	if len(verifier) < 32 || len(challenge) < 32 || verifier == challenge {
		t.Fatalf("invalid PKCE pair: verifier=%q challenge=%q", verifier, challenge)
	}
	for _, pid := range []string{"qwenwork", "qwenworkintl"} {
		prod := qwenworkProductFor(pid)
		if prod == nil {
			t.Fatalf("missing qwenwork product %s", pid)
		}
		authURL := qwenworkBuildAuthURL(prod, challenge, "nonce-123", "machine-456")
		if !strings.Contains(authURL, prod.GatewayBaseURL) || !strings.Contains(authURL, challenge) {
			t.Fatalf("unexpected auth URL for %s: %s", pid, authURL)
		}
		models := qwenworkFallbackModelTable(pid)
		if len(models) == 0 {
			t.Fatalf("empty fallback models for %s", pid)
		}
	}
	parsed := parseQwenworkChatModes("qwenwork", map[string]any{
		"catalog": []any{
			map[string]any{
				"key":          "qwen3.5-plus",
				"display_name": "Qwen 3.5 Plus",
				"format":       "anthropic/messages",
				"enabled":      true,
			},
		},
	})
	if len(parsed) != 1 || parsed[0].ID != "qwen3.5-plus" {
		t.Fatalf("unexpected parsed chat modes: %+v", parsed)
	}
	if got := qwenworkProtocolFor("qwenwork", "qwen3.5-plus"); got != qwenworkProtoAnthropic {
		t.Fatalf("expected anthropic protocol cached, got %q", got)
	}
}

// ── Wave 4: Marvis 纯 Go 密码学与接口协议 ─────────────────────────────────

func TestR14Wave4MarvisUskeyAndHeadersSeparation(t *testing.T) {
	dev18, err := marvisDeriveDev18("openid_test_123", "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6")
	if err != nil || len(dev18) != 18 {
		t.Fatalf("marvisDeriveDev18 failed: len=%d err=%v", len(dev18), err)
	}
	uskey, err := marvisMintUskey("a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6", "businfo", nil)
	if err != nil {
		t.Fatalf("marvisMintUskey err: %v", err)
	}
	if len(uskey) != 504 {
		t.Fatalf("expected 504-char uskey, got len=%d", len(uskey))
	}

	sig1 := marvisUALSignature("q=1", "1735300000000", "1234")
	sig2 := marvisUALSignature("q=1", "1735300000000", "1234")
	if len(sig1) != 32 || sig1 != sig2 {
		t.Fatalf("invalid UAL signature: %q", sig1)
	}

	cred := &MarvisCredential{
		AccessToken: "tok-abc",
		OpenID:      "oid-123",
		GUID:        "guid-456",
		LoginType:   "1",
	}
	biz := marvisBusinessHeaders(cred, "")
	if biz["Ual-Access-Signature"] == "" || biz["Ual-Access-Businessid"] != marvisBusinessID {
		t.Fatalf("business headers missing UAL signature: %+v", biz)
	}

	prevHook := marvisFreshQimei36Fn
	marvisFreshQimei36Fn = func(ctx context.Context, client *http.Client) (string, error) {
		return "0123456789abcdef0123456789abcdef0123", nil
	}
	defer func() { marvisFreshQimei36Fn = prevHook }()

	llm, err := marvisLLMHeaders(context.Background(), http.DefaultClient, cred, "deepseek-v4.1-flash-external", "text/event-stream")
	if err != nil {
		t.Fatalf("marvisLLMHeaders err: %v", err)
	}
	if llm["User-Agent"] != "AsyncOpenAI/Python 2.32.0" {
		t.Fatalf("unexpected LLM User-Agent: %q", llm["User-Agent"])
	}
	if llm["Ual-Access-MarvisExt"] == "" {
		t.Fatal("missing Ual-Access-MarvisExt header")
	}
	for _, forbidden := range []string{"Ual-Access-Signature", "Ual-Access-Businessid", "Ual-Access-Timestamp", "Ual-Access-Nonce"} {
		if _, exists := llm[forbidden]; exists {
			t.Fatalf("LLM headers must NOT carry business header %s", forbidden)
		}
	}
}

func TestR14Wave4MarvisCredentialImportAndStaticCatalog(t *testing.T) {
	if got := len(marvisFallbackModels()); got != 11 {
		t.Fatalf("expected 11 static Marvis models, got %d", got)
	}
	raw := `{"marvis":{"access":"at1","refresh":"rt1","expires":1799999999,"metadata":{"openid":"oid1","guid":"guid1","loginType":"2","nickname":"Tester"}}}`
	cred, ok := ImportMarvisCredentialFromRaw(raw)
	if !ok || cred == nil {
		t.Fatal("expected ImportMarvisCredentialFromRaw to parse magpie plugin-auth.json")
	}
	if cred.AccessToken != "at1" || cred.LoginType != "2" || cred.Nickname != "Tester" {
		t.Fatalf("unexpected imported Marvis credential: %+v", cred)
	}
}

func TestR14ReviewFixesTraeSSEErrorAndU001Threshold(t *testing.T) {
	// event:error 必须返回错误，且不得伪造 finish_reason=stop 或 [DONE]
	src := "event: message\ndata: {\"content\":\"hi\"}\n\nevent: error\ndata: {\"code\":4000105,\"message\":\"upstream boom\"}\n\n"
	rd := newTraeAgentTaskSSEReader(strings.NewReader(src), "test-model")
	out, err := io.ReadAll(rd)
	if err == nil || !strings.Contains(err.Error(), "4000105") || !strings.Contains(err.Error(), "upstream boom") {
		t.Fatalf("expected SSE event:error to return structured error, got out=%q err=%v", string(out), err)
	}
	if strings.Contains(string(out), "[DONE]") || strings.Contains(string(out), `"finish_reason":"stop"`) {
		t.Fatalf("event:error must not emit fake stop/[DONE], got %q", string(out))
	}

	// 无 event: 前缀但带 code/error 的错误帧也必须拦截
	srcNoEvent := "data: {\"error\":{\"message\":\"hidden error\"}}\n\n"
	rd2 := newTraeAgentTaskSSEReader(strings.NewReader(srcNoEvent), "test-model")
	if out2, err2 := io.ReadAll(rd2); err2 == nil || !strings.Contains(err2.Error(), "hidden error") {
		t.Fatalf("expected eventless error frame to return error, got out=%q err=%v", string(out2), err2)
	}

	// [U001] 仅当请求级 context 中的估算 token >= 阈值时才改写为 413；低估算保持 422（同一模型名并发互不干扰）
	m := newTestManager(t).m
	reqLow := httptest.NewRequest(http.MethodPost, "http://example.com/v1/chat/completions", nil)
	reqLow = reqLow.WithContext(withTraeMessageTokens(reqLow.Context(), 500))
	respLow := &http.Response{
		StatusCode: http.StatusForbidden,
		Request:    reqLow,
		Body:       io.NopCloser(strings.NewReader(`{"message":"access_rejected [U001]"}`)),
		Header:     http.Header{},
	}
	reqHigh := httptest.NewRequest(http.MethodPost, "http://example.com/v1/chat/completions", nil)
	reqHigh = reqHigh.WithContext(withTraeMessageTokens(reqHigh.Context(), traeU001ContextThreshold+10))
	respHigh := &http.Response{
		StatusCode: http.StatusForbidden,
		Request:    reqHigh,
		Body:       io.NopCloser(strings.NewReader(`{"message":"access_rejected [U001]"}`)),
		Header:     http.Header{},
	}
	// 先检查高估算再检查低估算，验证相同模型名不会串值
	_, _, errHigh := m.traeInterceptResponse(respHigh, "trae-u001-same-model", false)
	if errHigh != nil || respHigh.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("high-token [U001] should rewrite to 413, got status=%d err=%v", respHigh.StatusCode, errHigh)
	}
	_, _, errLow := m.traeInterceptResponse(respLow, "trae-u001-same-model", false)
	if errLow != nil || respLow.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("low-token [U001] should stay 422, got status=%d err=%v", respLow.StatusCode, errLow)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestR14ReviewFixesZcodePreviewFallback(t *testing.T) {
	m := newTestManager(t).m
	cred := &ZcodeCredential{ZcodeJWT: "tok", DeviceMid: "mid-1"}

	// 1) preview 返回 HTTP 200 但业务 code 非 0 → FetchZcodeClaimablePlans 必须回退到 marketing
	m.httpClient("zcode").Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/billing/preview") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"code":4001,"message":"preview disabled","data":{"plans":[]}}`)),
				Header:     http.Header{"Content-Type": {"application/json"}},
			}, nil
		}
		if strings.Contains(r.URL.Path, "/marketing/touch") {
			body := `{"code":0,"data":{"deliveries":[{"campaign_id":"camp-1","priority":10,"banner":{"buttons":[{"action":{"type":"claim_zcode_plan","args":{"plan_id":"plan-mkt-1"}}}]}}]}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     http.Header{"Content-Type": {"application/json"}},
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	})
	plans, err := m.FetchZcodeClaimablePlans(context.Background(), cred)
	if err != nil {
		t.Fatalf("expected marketing fallback on non-0 preview code, got err=%v", err)
	}
	if len(plans) != 1 || plans[0].PlanID != "plan-mkt-1" {
		t.Fatalf("unexpected fallback plans: %+v", plans)
	}

	// 2) preview 返回 data.plans 非数组 → fetchZcodePreviewPlans 必须报错
	m.httpClient("zcode").Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"plans":"not-an-array"}}`)),
			Header:     http.Header{"Content-Type": {"application/json"}},
		}, nil
	})
	if _, err := m.fetchZcodePreviewPlans(context.Background(), cred); err == nil {
		t.Fatal("expected error when data.plans is not an array")
	}
}

func TestR14ReviewFixesMarvisErrorCodes(t *testing.T) {
	m := newTestManager(t).m
	respModel := &http.Response{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(`{"code":4130001,"message":"invalid model"}`)),
		Header:     http.Header{},
	}
	if _, _, err := m.marvisInterceptResponse(respModel, "bad-model"); err == nil || !strings.Contains(err.Error(), "model_unavailable") {
		t.Fatalf("expected model_unavailable for 4130001, got %v", err)
	}

	respUskey := &http.Response{
		StatusCode: http.StatusForbidden,
		Body:       io.NopCloser(strings.NewReader(`{"code":4100404,"message":"forbidden"}`)),
		Header:     http.Header{},
	}
	if _, _, err := m.marvisInterceptResponse(respUskey, "m1"); err == nil || !strings.Contains(err.Error(), "uskey/QIMEI") {
		t.Fatalf("expected uskey/QIMEI message for 4100404, got %v", err)
	}
}
