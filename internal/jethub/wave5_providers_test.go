package jethub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMonkeycodePromptSignatureAndWalletCheckin(t *testing.T) {
	// 1. 4 级 prompt 提取优先级验证
	p1 := map[string]any{"system": "sys-top", "instructions": []any{"i1", "i2"}}
	if got := monkeycodeSigningPrompt(p1); got != "sys-top" {
		t.Fatalf("level 1 system mismatch: %q", got)
	}
	p2 := map[string]any{"instructions": []any{map[string]any{"text": "a"}, map[string]any{"text": "b"}}}
	if got := monkeycodeSigningPrompt(p2); got != "a\nb" {
		t.Fatalf("level 2 instructions join mismatch: %q", got)
	}
	p3 := map[string]any{"messages": []any{map[string]any{"role": "system", "content": "msg-sys"}}}
	if got := monkeycodeSigningPrompt(p3); got != "msg-sys" {
		t.Fatalf("level 3 messages system mismatch: %q", got)
	}
	p4 := map[string]any{"input": []any{map[string]any{"role": "developer", "content": "dev-in"}}}
	if got := monkeycodeSigningPrompt(p4); got != "dev-in" {
		t.Fatalf("level 4 input developer mismatch: %q", got)
	}
	if got := monkeycodeSigningPrompt(map[string]any{}); got != "" {
		t.Fatalf("empty payload must yield empty string, got %q", got)
	}

	// 2. 增广签名 + 钱包 1/1000 换算 + PoW 签到余额增量
	walletCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case monkeycodeWalletPath:
			walletCalls++
			bal := 12500
			if walletCalls >= 3 {
				bal = 112500 // 签到后 +100 积分（+100000 千分积分）
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"balance":` + stringInt(bal) + `,"daily_token_balance":8000000,"daily_token_limit":10000000}}`))
		case monkeycodeCheckinPath:
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"code":0,"data":{"checked_in":false}}`))
			} else {
				_, _ = w.Write([]byte(`{"code":0,"data":{"checked_in":true}}`))
			}
		case monkeycodeCaptchaChallengePath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"token":"tok-mc","challenge":{"c":2,"s":8,"d":1}}}`))
		case monkeycodeCaptchaRedeemPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"token":"cap-mc-ok","success":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origPlat := monkeycodeProducts["monkeycode"].PlatformBaseURL
	monkeycodeProducts["monkeycode"].PlatformBaseURL = srv.URL
	defer func() { monkeycodeProducts["monkeycode"].PlatformBaseURL = origPlat }()

	m := newTestManager(t).m
	id, _, err := m.AddMonkeycodeAccount("monkeycode", "oma_1234567890abcdef", "secret-key-48", "sess-val-1", "猴码测试")
	if err != nil {
		t.Fatalf("AddMonkeycodeAccount: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "https://tinylab.local/v1/chat/completions", nil)
	out, err := m.monkeycodeAugment(req, []byte(`{"model":"deepseek-flash","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`), ProviderID("monkeycode"), id, "deepseek-flash")
	if err != nil {
		t.Fatalf("monkeycodeAugment: %v", err)
	}
	wantSig := monkeycodeGatewaySignature("secret-key-48", "be brief")
	if got := req.Header.Get("X-OhMyAgent-Signature"); got != wantSig {
		t.Fatalf("signature = %q, want %q (body=%s)", got, wantSig, string(out))
	}

	bal, err := m.MonkeycodeBalance(context.Background(), id)
	if err != nil {
		t.Fatalf("MonkeycodeBalance: %v", err)
	}
	if bal.Total != 12.5 || len(bal.Packages) != 2 || bal.Packages[1].Unit != "token" {
		t.Fatalf("unexpected monkeycode balance: %+v", bal)
	}

	claim, err := m.ClaimMonkeycodeDaily(context.Background(), id)
	if err != nil || claim.Kind != "claimed" || claim.Credit != 100 {
		t.Fatalf("unexpected monkeycode claim: %+v err=%v", claim, err)
	}
}

func stringInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestMagicrewUAHeadersClampInterceptRefreshBalanceCheckinAndLocalStorage(t *testing.T) {
	// 1. 无时区 UTC+8 到期解析 + 越界日期拒绝
	if ms := magicrewParseExpiresAt("2026-11-27 13:47:42"); ms <= 0 {
		t.Fatal("valid timestamp must parse")
	}
	if ms := magicrewParseExpiresAt("2026-13-45 25:99:99"); ms != 0 {
		t.Fatalf("invalid overflow timestamp must return 0, got %d", ms)
	}

	// 2. localStorage 逐对回退（绝不混配裸键与 MAGIC:user: 前缀键）
	jwt, org, ok := parseMagicrewLocalStorage(`{"a":"","ao":"jwt-pref","o":"bare-org","oo":"pref-org"}`, true)
	if !ok || jwt != "jwt-pref" || org != "pref-org" {
		t.Fatalf("pair fallback mismatch: jwt=%q org=%q ok=%v", jwt, org, ok)
	}

	// 3. 完整 mock 上游校验 UA/Origin/Referer、空串 body 签到、200 JSON code:403 拦截、续期与余额
	var seenGiftBody string
	var seenGiftUA string
	var seenGiftReferer string
	var putCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == magicrewGatewayTokensPath && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"code":1000,"data":{"api_key":"mgw_initial_1","refresh_token":"rt_1","api_key_expires_at":` + stringInt(int(time.Now().Add(2*time.Hour).Unix())) + `}}`))
		case r.URL.Path == magicrewGatewayTokensPath && r.Method == http.MethodPut:
			putCalled = true
			if r.Header.Get("Authorization") != "" {
				t.Errorf("PUT /tokens must NOT carry Authorization JWT")
			}
			_, _ = w.Write([]byte(`{"code":1000,"data":{"api_key":"mgw_refreshed_2","refresh_token":"rt_2","api_key_expires_at":` + stringInt(int(time.Now().Add(2*time.Hour).Unix())) + `}}`))
		case r.URL.Path == magicrewPointsPath:
			_, _ = w.Write([]byte(`{"code":1000,"data":{"total_points":"1093","expiring_quota_details":[{"remaining_points":"93","expires_at":"2026-11-27 13:47:42"}]}}`))
		case r.URL.Path == magicrewLoginGiftPath:
			raw, _ := io.ReadAll(r.Body)
			seenGiftBody = string(raw)
			seenGiftUA = r.Header.Get("User-Agent")
			seenGiftReferer = r.Header.Get("Referer")
			_, _ = w.Write([]byte(`{"code":1000,"data":{"granted":true,"point_amount":200,"message":"成功领取"}}`))
		case r.URL.Path == magicrewOnboardingTasksPath:
			_, _ = w.Write([]byte(`{"code":1000,"data":{"tasks":[{"code":"t1","points":50,"status":"PENDING"},{"code":"first_ai_work","points":100,"status":"PENDING"}]}}`))
		case r.URL.Path == magicrewOnboardingTasksPath+"/t1/completion" && r.Method == http.MethodPut:
			_, _ = w.Write([]byte(`{"code":1000,"data":{"points":50}}`))
		case r.URL.Path == magicrewProfilePath:
			_, _ = w.Write([]byte(`{"code":1000,"data":{"items":[{"nickname":"麦吉昵称"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origHost := magicrewProducts["magicrew"].Host
	magicrewProducts["magicrew"].Host = srv.URL
	defer func() { magicrewProducts["magicrew"].Host = origHost }()

	m := newTestManager(t).m
	id, _, err := m.AddMagicrewAccount("magicrew", "eyJhbGciOiJIUzI1NiJ9.e30.sig", "org-cn", "")
	if err != nil {
		t.Fatalf("AddMagicrewAccount: %v", err)
	}

	// 推理增广：UA 禁止 .0.0.0、max_tokens 抬至 512、reasoning_effort 剔除非法档
	req := httptest.NewRequest(http.MethodPost, "https://tinylab.local/v1/chat/completions", nil)
	out, err := m.magicrewAugment(req, []byte(`{"model":"deepseek-v4.1-flash","max_tokens":64,"reasoning_effort":"medium","messages":[{"role":"user","content":"hi"}]}`), ProviderID("magicrew"), id, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatalf("magicrewAugment: %v", err)
	}
	if strings.Contains(req.Header.Get("User-Agent"), ".0.0.0") || req.Header.Get("User-Agent") != magicrewUserAgent {
		t.Fatalf("bad magicrew UA: %q", req.Header.Get("User-Agent"))
	}
	var payload map[string]any
	_ = json.Unmarshal(out, &payload)
	if int(payload["max_tokens"].(float64)) != magicrewMinMaxTokens {
		t.Fatalf("max_tokens must clamp up to 512, got %v", payload["max_tokens"])
	}
	if _, exists := payload["reasoning_effort"]; exists {
		t.Fatalf("invalid reasoning_effort medium must be stripped, got %v", payload["reasoning_effort"])
	}

	// 200 + application/json {code:403, message:"token无效"} 必须被拦截
	resp200Err := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":403,"message":"token无效"}`)),
	}
	if _, _, err := m.magicrewInterceptResponse(resp200Err, id, "deepseek-v4.1-flash", true); err == nil {
		t.Fatal("HTTP 200 + code:403 must be intercepted as error")
	}

	// 串行续期 PUT
	if err := m.RefreshMagicrewAccount(context.Background(), id); err != nil {
		t.Fatalf("RefreshMagicrewAccount: %v", err)
	}
	if !putCalled {
		t.Fatal("expected PUT /api/v1/model-gateway/tokens to be called")
	}

	// 余额（限时 93 + 永久残差 1000 = 1093）
	bal, err := m.MagicrewBalance(context.Background(), id)
	if err != nil {
		t.Fatalf("MagicrewBalance: %v", err)
	}
	if bal.Total != 1093 || len(bal.Packages) != 2 || bal.Packages[0].Remaining != 93 || bal.Packages[1].Remaining != 1000 {
		t.Fatalf("unexpected magicrew balance: %+v", bal)
	}

	// 每日签到（空串 body + 真实 UA + Referer）
	claim, err := m.ClaimMagicrewDaily(context.Background(), id)
	if err != nil || claim.Kind != "claimed" || claim.Credit != 200 {
		t.Fatalf("unexpected magicrew claim: %+v err=%v", claim, err)
	}
	if seenGiftBody != "" || seenGiftUA != magicrewUserAgent || !strings.HasSuffix(seenGiftReferer, "/") {
		t.Fatalf("login-gift headers/body mismatch: body=%q ua=%q ref=%q", seenGiftBody, seenGiftUA, seenGiftReferer)
	}

	// 新人任务（跳过 first_ai_work、完成 t1 +50）
	ob, err := m.ClaimMagicrewOnboarding(context.Background(), id)
	if err != nil || ob["claimed"] != 1 || ob["earned"] != 50.0 {
		t.Fatalf("unexpected magicrew onboarding: %+v err=%v", ob, err)
	}
}
