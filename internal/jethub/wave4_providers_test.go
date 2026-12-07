package jethub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

func TestAutoclawIntlOAuthLoginAndConnectionClose(t *testing.T) {
	var seenExchangeBody map[string]any
	var seenVersionHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case autoclawZaiAuthURLPath:
			seenVersionHeader = r.Header.Get("X-Version")
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			nav, _ := req["navigate_uri"].(string)
			u, _ := url.Parse("https://chat.z.ai/api/oauth/authorize")
			q := u.Query()
			q.Set("redirect_uri", nav)
			q.Set("state", "srv-state-123")
			u.RawQuery = q.Encode()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"oauth_url":"` + u.String() + `","state":"srv-state-123"}}`))
		case autoclawZaiExchangePath:
			_ = json.NewDecoder(r.Body).Decode(&seenExchangeBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"intl_at_1","refresh_token":"intl_rt_1","user_name":"IntlUser"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origBase := autoclawIntlAPIBase
	origPorts := autoclawOAuthCallbackPorts
	autoclawIntlAPIBase = srv.URL
	autoclawOAuthCallbackPorts = []int{0}
	defer func() {
		autoclawIntlAPIBase = origBase
		autoclawOAuthCallbackPorts = origPorts
	}()

	m := newTestManager(t).m
	started, err := m.StartAutoclawIntlLogin(context.Background())
	if err != nil {
		t.Fatalf("StartAutoclawIntlLogin: %v", err)
	}
	defer started.Close()

	if seenVersionHeader != autoclawClientVersion {
		t.Fatalf("X-Version = %q, want %q", seenVersionHeader, autoclawClientVersion)
	}
	parsedAuth, err := url.Parse(started.LoginURL)
	if err != nil {
		t.Fatalf("parse authURL: %v", err)
	}
	cbURI := parsedAuth.Query().Get("redirect_uri")
	if !strings.HasSuffix(cbURI, autoclawOAuthCallbackPath) {
		t.Fatalf("unexpected callback URI: %q", cbURI)
	}

	// 模拟浏览器回调，同时校验 Connection: close 响应头
	resp, err := http.Get(cbURI + "?code=auth-code-99&state=srv-state-123")
	if err != nil {
		t.Fatalf("callback GET: %v", err)
	}
	defer resp.Body.Close()
	if !strings.EqualFold(resp.Header.Get("Connection"), "close") && !resp.Close {
		t.Fatalf("callback response must enforce Connection: close, got headers=%v Close=%v", resp.Header, resp.Close)
	}

	select {
	case out := <-started.Result:
		if out.Err != nil {
			t.Fatalf("login outcome err: %v", out.Err)
		}
		if out.ExpiresAt != 0 {
			t.Fatalf("must NOT fabricate 7d expiresAt when upstream omits it, got %d", out.ExpiresAt)
		}
		if !out.Refreshable {
			t.Fatalf("expected refreshable=true")
		}
		if seenExchangeBody["code"] != "auth-code-99" || seenExchangeBody["state"] != "srv-state-123" {
			t.Fatalf("unexpected exchange body: %+v", seenExchangeBody)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for autoclawintl login outcome")
	}
}

func TestQiniuAugmentSanitizesToolsAndInterceptClassifies(t *testing.T) {
	m := newTestManager(t).m
	id, reused, err := m.AddQiniuAccount("sk-qiniu-1234567890abcdef", "七牛测试")
	if err != nil || reused {
		t.Fatalf("AddQiniuAccount: id=%q reused=%v err=%v", id, reused, err)
	}
	// 同 Key 再次添加应复用
	id2, reused2, err := m.AddQiniuAccount("sk-qiniu-1234567890abcdef", "")
	if err != nil || !reused2 || id2 != id {
		t.Fatalf("expected reuse: id2=%q reused2=%v err=%v", id2, reused2, err)
	}

	req := httptest.NewRequest(http.MethodPost, "https://api.qnaigc.com/v1/chat/completions", nil)
	rawBody := `{"model":"z-ai/glm-5.3","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"t","parameters":{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}}}]}`
	out, err := m.qiniuAugment(req, []byte(rawBody), ProviderID("qiniu"), id, "z-ai/glm-5.3")
	if err != nil {
		t.Fatalf("qiniuAugment: %v", err)
	}
	if req.Header.Get("Authorization") != "Bearer sk-qiniu-1234567890abcdef" {
		t.Fatalf("bad auth header: %q", req.Header.Get("Authorization"))
	}
	if strings.Contains(string(out), "$schema") || !strings.Contains(string(out), `"properties":{}`) {
		t.Fatalf("tools schema not sanitized: %s", string(out))
	}

	// 401 带 quota 文案 ⇒ 必须归 auth（不返回 BillingLockError，防封池）
	resp401 := &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"insufficient quota"}}`)), Header: http.Header{}}
	if _, _, err := m.qiniuInterceptResponse(resp401, "z-ai/glm-5.3", true); err != nil {
		t.Fatalf("401 with quota wording must NOT return BillingLockError, got %v", err)
	}
	// 402 ⇒ BillingLockError 锁到 UTC+8 次日零点
	resp402 := &http.Response{StatusCode: http.StatusPaymentRequired, Body: io.NopCloser(strings.NewReader(`{"error":"quota exceeded"}`)), Header: http.Header{}}
	_, _, err402 := m.qiniuInterceptResponse(resp402, "z-ai/glm-5.3", true)
	var lockErr *upstreamerr.BillingLockError
	if !errors.As(err402, &lockErr) {
		t.Fatalf("402 must return BillingLockError, got %v", err402)
	}
	// 200 + text/html ⇒ 风控拦截报错
	respHTML := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`<html>blocked</html>`)), Header: http.Header{"Content-Type": []string{"text/html"}}}
	if _, _, err := m.qiniuInterceptResponse(respHTML, "z-ai/glm-5.3", true); err == nil {
		t.Fatal("200 text/html must be rejected")
	}
}

func TestBaizhiAugmentClampBalanceCheckinAndBrowserLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case baizhiWalletBalancePath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"user_id":42,"temporary_credit_cents":9821,"permanent_credit_cents":13684,"frozen_credit_cents":0,"available_credit_cents":23505,"daily_temporary_credit_claimed":false}}`))
		case baizhiCaptchaChallengePath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"token":"tok-bz","challenge":{"c":2,"s":8,"d":1}}}`))
		case baizhiCaptchaRedeemPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"token":"cap-redeemed-bz","success":true}}`))
		case baizhiDailyTemporaryCreditPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"claimed":true,"amount_credit_cents":10000}}`))
		case baizhiConsoleAPIKeysPath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[{"name":"auto-key","api_key":"sk-baizhi-1234567890abcdef123456","status":"active"}]}}`))
		case baizhiProfilePath:
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":42,"name":"百智用户"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origPlat, origCons := baizhiPlatformBaseURL, baizhiConsoleBaseURL
	baizhiPlatformBaseURL, baizhiConsoleBaseURL = srv.URL, srv.URL
	defer func() {
		baizhiPlatformBaseURL, baizhiConsoleBaseURL = origPlat, origCons
	}()

	m := newTestManager(t).m
	id, _, err := m.AddBaizhiAccount("sk-baizhi-1234567890abcdef123456", "sl-session=s1; baizhi_session=b1", "测试")
	if err != nil {
		t.Fatalf("AddBaizhiAccount: %v", err)
	}

	// 1. max_tokens 逐模型夹取（大小写不敏感）+ Anthropic 头
	req := httptest.NewRequest(http.MethodPost, "https://tinylab.local/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer should-be-removed")
	out, err := m.baizhiAugment(req, []byte(`{"model":"Qwen3.6-Plus","max_tokens":100000,"messages":[{"role":"user","content":"hi"}]}`), ProviderID("baizhi"), id, "Qwen3.6-Plus")
	if err != nil {
		t.Fatalf("baizhiAugment: %v", err)
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("x-api-key") != "sk-baizhi-1234567890abcdef123456" {
		t.Fatalf("baizhi headers wrong: auth=%q x-api-key=%q", req.Header.Get("Authorization"), req.Header.Get("x-api-key"))
	}
	var parsed map[string]any
	_ = json.Unmarshal(out, &parsed)
	if int(parsed["max_tokens"].(float64)) != baizhiQwenMaxOutput {
		t.Fatalf("expected Qwen3.6-Plus max_tokens clamped to %d, got %v", baizhiQwenMaxOutput, parsed["max_tokens"])
	}

	// 2. 余额（1/100 积分换算）
	bal, err := m.BaizhiBalance(context.Background(), id)
	if err != nil {
		t.Fatalf("BaizhiBalance: %v", err)
	}
	if bal.Total != 235.05 || len(bal.Packages) != 2 || bal.Packages[0].Remaining != 98.21 || bal.Packages[1].Remaining != 136.84 {
		t.Fatalf("unexpected baizhi balance: %+v", bal)
	}

	// 3. Cap PoW 每日签到
	claim, err := m.ClaimBaizhiDaily(context.Background(), id)
	if err != nil || claim.Kind != "claimed" || claim.Credit != 100 {
		t.Fatalf("unexpected baizhi claim: %+v err=%v", claim, err)
	}

	// 4. CDP 浏览器捕获换 Key（使用注入替身）
	origCapture := runCDPCaptureFn
	runCDPCaptureFn = func(ctx context.Context, spec cdpCaptureSpec) (map[string]string, error) {
		return map[string]string{"cookie": "sl-session=s2; baizhi_session=b2"}, nil
	}
	defer func() { runCDPCaptureFn = origCapture }()

	started, err := m.StartBaizhiBrowserLogin(context.Background())
	if err != nil {
		t.Fatalf("StartBaizhiBrowserLogin: %v", err)
	}
	select {
	case outcome := <-started.Result:
		if outcome.Err != nil {
			t.Fatalf("browser login err: %v", outcome.Err)
		}
		var cred BaizhiCredential
		if err := json.Unmarshal(outcome.CredentialJSON, &cred); err != nil {
			t.Fatalf("unmarshal cred: %v", err)
		}
		if cred.AccessToken != "sk-baizhi-1234567890abcdef123456" || cred.Nickname != "百智用户" || cred.UserID != "42" {
			t.Fatalf("unexpected browser cred: %+v", cred)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for baizhi browser login")
	}
}
