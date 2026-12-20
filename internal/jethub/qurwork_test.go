package jethub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 凭据 / 登录会话 / 展示名
// ---------------------------------------------------------------------------

func TestQurworkChatSessionParse(t *testing.T) {
	raw := `{"session":{"llmToken":"llm-tok-1","accessToken":"at-1","expiresAt":1735000000000,"user":{"id":42,"username":"user1","displayName":"昵称","phone":"13811112222"}}}`
	session, ok := parseQurworkChatSession(raw)
	if !ok {
		t.Fatal("valid session must parse")
	}
	cred, ok := buildQurworkCredential(session)
	if !ok {
		t.Fatal("credential must build")
	}
	if cred.LLMToken != "llm-tok-1" || cred.UserID != "42" || cred.Username != "user1" ||
		cred.Nickname != "昵称" || cred.Phone != "13811112222" || cred.AccessExpiresAt != 1735000000000 {
		t.Fatalf("credential fields wrong: %+v", cred)
	}
	// 空 llmToken ⇒ 不产出半成品（空白 token = 已登录但永远 401）。
	session2, _ := parseQurworkChatSession(`{"session":{"llmToken":"  ","user":{"id":1}}}`)
	if _, ok := buildQurworkCredential(session2); ok {
		t.Fatal("blank llmToken must not build a credential")
	}
	// 非法 JSON / 缺 session ⇒ 不合法。
	if _, ok := parseQurworkChatSession("not json"); ok {
		t.Fatal("invalid JSON must not parse")
	}
	if _, ok := parseQurworkChatSession(`{"other":1}`); ok {
		t.Fatal("missing session must not parse")
	}
}

func TestQurworkDisplayNameAndPhoneMask(t *testing.T) {
	// nickname → username → 脱敏手机号 → 确定性哈希（绝不编造）。
	if got := qurworkDisplayName(&QurworkCredential{Nickname: " 昵称 ", LLMToken: "t"}); got != "昵称" {
		t.Fatalf("nickname must win: %q", got)
	}
	if got := qurworkDisplayName(&QurworkCredential{Username: "user1", LLMToken: "t"}); got != "user1" {
		t.Fatalf("username second: %q", got)
	}
	if got := qurworkDisplayName(&QurworkCredential{Phone: "13811112222", LLMToken: "t"}); got != "138****2222" {
		t.Fatalf("masked phone third: %q", got)
	}
	hashed := qurworkDisplayName(&QurworkCredential{LLMToken: "tok-x"})
	if !strings.HasPrefix(hashed, "QuWork-") || len(hashed) != len("QuWork-")+8 {
		t.Fatalf("deterministic hash fallback wrong: %q", hashed)
	}
	// 同 token 两次取值恒定（确定性）。
	if qurworkDisplayName(&QurworkCredential{LLMToken: "tok-x"}) != hashed {
		t.Fatal("hash fallback must be deterministic")
	}
	// 非大陆手机号形态：原样返回（不错误脱敏）。
	if got := maskQurworkPhone("12345"); got != "12345" {
		t.Fatalf("non-CN phone must pass through: %q", got)
	}
}

// ---------------------------------------------------------------------------
// CDP 捕获判据
// ---------------------------------------------------------------------------

func TestCheckQurworkLocalStorage(t *testing.T) {
	// 登录完成：session.llmToken 非空。
	vals, done := checkQurworkLocalStorage(`{"session":{"llmToken":"tok"}}`)
	if !done || vals["session"] == "" {
		t.Fatalf("llmToken present must complete capture: %v %v", vals, done)
	}
	// 还没登录 / 形状不对：继续等（绝不能误判完成）。
	for _, raw := range []string{"", "not json", `{"session":{}}`, `{"session":{"llmToken":""}}`, `{}`} {
		if _, done := checkQurworkLocalStorage(raw); done {
			t.Fatalf("raw %q must NOT complete capture", raw)
		}
	}
}

// ---------------------------------------------------------------------------
// 目录解析（聊天过滤 + 兜底合并）
// ---------------------------------------------------------------------------

func TestParseQurworkModels(t *testing.T) {
	body := map[string]any{
		"data": []any{
			// 已知模型（兜底表有窗口）：远端不给窗口 ⇒ 兜底合并。
			map[string]any{"id": "qwen4-max"},
			// 远端给窗口 ⇒ 远端优先。
			map[string]any{"id": "deepseek-flash", "name": "DS Flash", "context_length": 500000, "max_tokens": 1000},
			// ability_tags 非聊天 ⇒ 剔除。
			map[string]any{"id": "wan2.1-t2v", "ability_tags": []any{"video"}},
			// id 子串非聊天 ⇒ 剔除。
			map[string]any{"id": "text-embedding-3"},
			// 重复 id ⇒ 去重。
			map[string]any{"id": "qwen4-max"},
			// 缺 id ⇒ 丢弃。
			map[string]any{"name": "no-id"},
		},
	}
	models := parseQurworkModels(body)
	if len(models) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(models), models)
	}
	byID := map[string]qurworkModelEntry{}
	for _, m := range models {
		byID[m.ID] = m
	}
	q4 := byID["qwen4-max"]
	if q4.ContextWindow != 1_000_000 || q4.MaxTokens != 128_000 {
		t.Fatalf("fallback merge wrong for qwen4-max: %+v", q4)
	}
	if q4.Name != "Qwen4-Max" {
		t.Fatalf("fallback name wrong: %q", q4.Name)
	}
	ds := byID["deepseek-flash"]
	if ds.ContextWindow != 500000 || ds.MaxTokens != 1000 || ds.Name != "DS Flash" {
		t.Fatalf("remote fields must win: %+v", ds)
	}
	// 大小写不敏感查兜底表（上游同款）。
	if _, ok := qurworkFallbackModelOf("QWEN4-MAX"); !ok {
		t.Fatal("fallback lookup must be case-insensitive")
	}
	// 未知模型不虚构窗口（硬约定）。
	unknown := parseQurworkModels(map[string]any{"data": []any{map[string]any{"id": "brand-new-model"}}})
	if len(unknown) != 1 || unknown[0].ContextWindow != 0 || unknown[0].MaxTokens != 0 {
		t.Fatalf("unknown model must not invent windows: %+v", unknown)
	}
}

// ---------------------------------------------------------------------------
// 积分解析
// ---------------------------------------------------------------------------

func TestBuildQurworkBalance(t *testing.T) {
	// 完整形状：订阅 + 长期 + 临时。
	body := map[string]any{
		"data": map[string]any{
			"points_entitlement": map[string]any{
				"total_points":     1500,
				"permanent_points": 500,
				"limited_points":   200,
				"active_subscription": map[string]any{
					"plan_name":        "Pro",
					"total_points":     1000,
					"used_points":      300,
					"remaining_points": 800,
					"expires_at":       "2027-01-01T00:00:00Z",
				},
			},
		},
	}
	balance := buildQurworkBalance(body)
	if balance == nil || balance.Total != 1500 || !balance.IsCredit {
		t.Fatalf("balance wrong: %+v", balance)
	}
	if len(balance.Packages) != 3 {
		t.Fatalf("packages = %d, want 3: %+v", len(balance.Packages), balance.Packages)
	}
	if balance.Packages[0].Name != "QuWork Pro" || balance.Packages[0].Remaining != 800 {
		t.Fatalf("subscription package wrong: %+v", balance.Packages[0])
	}
	// total_points 缺失 ⇒ 三桶之和。
	body2 := map[string]any{
		"data": map[string]any{
			"points_entitlement": map[string]any{"permanent_points": 10, "limited_points": 5},
		},
	}
	if b := buildQurworkBalance(body2); b == nil || b.Total != 15 || len(b.Packages) != 2 {
		t.Fatalf("sum fallback wrong: %+v", b)
	}
	// 四桶全缺 ⇒ nil（「查不到」≠「余额 0」）。
	if b := buildQurworkBalance(map[string]any{"data": map[string]any{}}); b != nil {
		t.Fatalf("empty entitlement must be nil: %+v", b)
	}
	// remaining <= 0 的包不进列表。
	body3 := map[string]any{
		"data": map[string]any{
			"points_entitlement": map[string]any{
				"total_points":        0,
				"active_subscription": map[string]any{"remaining_points": 0},
			},
		},
	}
	if b := buildQurworkBalance(body3); b == nil || len(b.Packages) != 0 {
		t.Fatalf("zero packages must be dropped: %+v", b)
	}
}

// ---------------------------------------------------------------------------
// 响应侧：402 锁 / 其余透传
// ---------------------------------------------------------------------------

func TestQurworkIntercept402(t *testing.T) {
	m := newTestManager(t).m
	resp := &http.Response{
		StatusCode: http.StatusPaymentRequired,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"message":"insufficient balance"}`)),
	}
	_, _, err := m.qurworkInterceptResponse(resp, "deepseek-flash")
	if err == nil {
		t.Fatal("402 must produce a billing lock error")
	}
	if !strings.Contains(err.Error(), "积分预算已耗尽") || !strings.Contains(err.Error(), "insufficient balance") {
		t.Fatalf("402 error wrong: %v", err)
	}
	// 非 402：原样透传（代理原生分类——401/403/429/5xx 退避+换号、400 不换号）。
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusBadRequest, http.StatusInternalServerError} {
		resp := &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"x"}}`)),
		}
		r, _, err := m.qurworkInterceptResponse(resp, "deepseek-flash")
		if err != nil || r != nil {
			t.Fatalf("status %d must pass through untouched: r=%v err=%v", status, r, err)
		}
	}
}

// ---------------------------------------------------------------------------
// 请求侧：只换头不改体（Content-Type 恒 application/json）
// ---------------------------------------------------------------------------

func TestQurworkAugmentHeadersOnly(t *testing.T) {
	m := newTestManager(t).m
	id, ref := NewAccountID("qurwork")
	if err := m.AddAccount(Account{ID: id, Provider: "qurwork", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(&QurworkCredential{LLMToken: "llm-tok"})
	if err := m.SetCredential("qurwork", ref, data, 0, false); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, qurworkChatURL(), nil)
	req.Header.Set("Accept", "text/event-stream")
	body := []byte(`{"model":"deepseek-flash","messages":[]}`)
	out, err := m.qurworkAugment(req, body, "jethub-qurwork", id, "deepseek-flash")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(body) {
		t.Fatalf("body must pass through unchanged: %s", out)
	}
	if req.Header.Get("Authorization") != "Bearer llm-tok" {
		t.Fatalf("Bearer header wrong: %q", req.Header.Get("Authorization"))
	}
	// ⚠️ b3b86c1：Content-Type 恒 application/json（写错 ⇒ 网关把 model 读成空串）。
	if req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type must stay application/json: %q", req.Header.Get("Content-Type"))
	}
	if req.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("Accept must follow the client request: %q", req.Header.Get("Accept"))
	}
}

// ---------------------------------------------------------------------------
// 余额端点全链路（mock 站）
// ---------------------------------------------------------------------------

func TestQurworkBalanceEndpoint(t *testing.T) {
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer llm-tok" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"data":{"points_entitlement":{"total_points":88,"permanent_points":88}}}`))
	})
	defer srv.Close()
	oldBase := qurworkAccountBase
	qurworkAccountBase = srv.URL
	t.Cleanup(func() { qurworkAccountBase = oldBase })

	m := newTestManager(t).m
	id, ref := NewAccountID("qurwork")
	if err := m.AddAccount(Account{ID: id, Provider: "qurwork", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(&QurworkCredential{LLMToken: "llm-tok"})
	if err := m.SetCredential("qurwork", ref, data, 0, false); err != nil {
		t.Fatal(err)
	}
	balance, err := m.QurworkBalance(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if balance.Total != 88 || len(balance.Packages) != 1 {
		t.Fatalf("balance wrong: %+v", balance)
	}
}