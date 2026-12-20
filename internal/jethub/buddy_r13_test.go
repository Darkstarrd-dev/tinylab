package jethub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// WWW-Authenticate 解析（ref a783d35e / d82e01ce）
// ---------------------------------------------------------------------------

func TestReadWwwAuthenticateErrorDescription(t *testing.T) {
	cases := []struct {
		name   string
		header string
		want   string
	}{
		{
			name:   "引号值含逗号（会话撤销原句）",
			header: `Bearer realm="copilot", error="invalid_token", error_description="Session has been revoked, please login again"`,
			want:   "Session has been revoked, please login again",
		},
		{
			name:   "属性名大小写不敏感",
			header: `Bearer Error_Description="boom"`,
			want:   "boom",
		},
		{
			name:   "不带引号的值",
			header: `Bearer error="invalid_token", error_description=plain-value`,
			want:   "plain-value",
		},
		{
			name:   "反斜杠转义",
			header: `Bearer error_description="say \"hi\", ok"`,
			want:   `say "hi", ok`,
		},
		{
			name:   "头缺失",
			header: ``,
			want:   "",
		},
		{
			name:   "没有该参数",
			header: `Bearer realm="copilot", error="invalid_token"`,
			want:   "",
		},
		{
			name:   "值为空 ⇒ 当没拿到",
			header: `Bearer error_description=""`,
			want:   "",
		},
		{
			name:   "只有 scheme token（无等号参数）不崩",
			header: `Bearer`,
			want:   "",
		},
		{
			name:   "参数在 realm 之后（逐段扫描不吞值）",
			header: `Basic realm="x, y", error_description="third"`,
			want:   "third",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := readWwwAuthenticateErrorDescription(tc.header); got != tc.want {
				t.Fatalf("readWwwAuthenticateErrorDescription(%q) = %q, want %q", tc.header, got, tc.want)
			}
		})
	}
}

func TestDescribeCredentialFailure(t *testing.T) {
	// revoked ⇒ 带「会话已撤销」+ 服务端原文。
	revoked := describeCredentialFailure(401, `Bearer error_description="Session has been revoked, please login again"`)
	if !strings.Contains(revoked, "会话已撤销") || !strings.Contains(revoked, "Session has been revoked") {
		t.Fatalf("revoked description missing: %q", revoked)
	}
	// 非 revoked ⇒ 只附服务端原文，不编造「撤销」。
	other := describeCredentialFailure(403, `Bearer error_description="token expired"`)
	if strings.Contains(other, "会话已撤销") || !strings.Contains(other, "token expired") {
		t.Fatalf("non-revoked description wrong: %q", other)
	}
	// 无头 ⇒ 维持原文案（与改造前逐字一致——反向锚定）。
	plain := describeCredentialFailure(401, "")
	if plain != "凭据已失效（HTTP 401），请重新登录该账号" {
		t.Fatalf("no-header description changed: %q", plain)
	}
}

// TestBuddyPostCreditSurfacesRevoked：网关 HTML 401 + WWW-Authenticate 撤销头
// ⇒ 错误透出「会话已撤销」与上游原句（余额/签到失败原因透出的锚定）。
func TestBuddyPostCreditSurfacesRevoked(t *testing.T) {
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="copilot", error="invalid_token", error_description="Session has been revoked, please login again"`)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`<html><head><title>401</title></head><body>revoked</body></html>`))
	})
	defer srv.Close()
	old := buddyProductsMap
	buddyProductsMap = map[string]*BuddyProduct{
		"buddy": {ID: "buddy", Endpoint: srv.URL, APIDomain: "x", ProductCode: "codebuddy", UserAgent: testUA},
	}
	defer func() { buddyProductsMap = old }()

	m := newTestManager(t).m
	id, ref := NewAccountID("buddy")
	_ = m.AddAccount(Account{ID: id, Provider: "buddy", Enabled: true, CredentialRef: ref})
	data, _ := json.Marshal(&BuddyCredential{AccessToken: "t"})
	_ = m.SetCredential("buddy", ref, data, 1, true)

	_, err := m.BuddyBalance(context.Background(), "buddy", id)
	if err == nil {
		t.Fatal("want error for revoked session")
	}
	msg := err.Error()
	for _, want := range []string{"会话已撤销", "Session has been revoked, please login again", "HTTP 401"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error must carry %q, got %q", want, msg)
		}
	}
	// ⚠️ HTML 片段不得吐给用户（401/403 走凭据文案）。
	if strings.Contains(msg, "<html>") {
		t.Fatalf("401/403 must not surface HTML body: %q", msg)
	}
}

// ---------------------------------------------------------------------------
// prompt_cache_key 账户级隔离（ref 6e40c8e9）
// ---------------------------------------------------------------------------

func TestEnsureBuddyPromptCacheKey(t *testing.T) {
	// 缺省 ⇒ 注入每账户稳定 hex；同账户两次取值恒定，跨账户不同。
	body := map[string]any{"model": "x"}
	if !ensureBuddyPromptCacheKey(body, "acct-1") {
		t.Fatal("missing prompt_cache_key must be injected")
	}
	first := body["prompt_cache_key"].(string)
	if len(first) != 32 {
		t.Fatalf("cache key must be 32-hex, got %q", first)
	}
	body2 := map[string]any{}
	ensureBuddyPromptCacheKey(body2, "acct-1")
	if body2["prompt_cache_key"] != first {
		t.Fatal("same account must yield the same cache key (prefix-cache stable)")
	}
	body3 := map[string]any{}
	ensureBuddyPromptCacheKey(body3, "acct-2")
	if body3["prompt_cache_key"] == first {
		t.Fatal("different accounts must get different cache keys (isolation)")
	}

	// 客户端显式带值 ⇒ 不覆盖（尊重客户端会话语义）。
	body4 := map[string]any{"prompt_cache_key": "client-own"}
	if ensureBuddyPromptCacheKey(body4, "acct-1") || body4["prompt_cache_key"] != "client-own" {
		t.Fatal("client-supplied prompt_cache_key must not be overwritten")
	}
	// 非字符串形态（异常）⇒ 不动。
	body5 := map[string]any{"prompt_cache_key": 42}
	if ensureBuddyPromptCacheKey(body5, "acct-1") || body5["prompt_cache_key"] != 42 {
		t.Fatal("non-string prompt_cache_key must be left alone")
	}
}