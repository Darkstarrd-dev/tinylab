package logredact

import (
	"net/http"
	"testing"
)

func TestMaskHeaderMap(t *testing.T) {
	headers := http.Header{
		"Authorization": {"Bearer sk-secret"},
		"X-Api-Key":     {"sk-secret"},
		"Cookie":        {"session=secret-cookie"},
		"Set-Cookie":    {"sid=secret-set-cookie; HttpOnly"},
		"X-Csrf-Token":  {"csrf-abc"},
		"X-Xsrf-Token":  {"xsrf-def"},
		"X-Trace":       {"sk-secret and visible"},
	}
	got := MaskHTTPHeaders(headers, "sk-secret")
	if got.Get("Authorization") != "Bearer ******" {
		t.Fatalf("authorization = %q", got.Get("Authorization"))
	}
	if got.Get("X-Api-Key") != "******" {
		t.Fatalf("x-api-key = %q", got.Get("X-Api-Key"))
	}
	if got.Get("Cookie") != "******" {
		t.Fatalf("cookie = %q", got.Get("Cookie"))
	}
	if got.Get("Set-Cookie") != "******" {
		t.Fatalf("set-cookie = %q", got.Get("Set-Cookie"))
	}
	if got.Get("X-Csrf-Token") != "******" {
		t.Fatalf("x-csrf-token = %q", got.Get("X-Csrf-Token"))
	}
	if got.Get("X-Xsrf-Token") != "******" {
		t.Fatalf("x-xsrf-token = %q", got.Get("X-Xsrf-Token"))
	}
	if got.Get("X-Trace") != "****** and visible" {
		t.Fatalf("ordinary header = %q", got.Get("X-Trace"))
	}
}

func TestMaskHeaderMapLegacyCredentialHeader(t *testing.T) {
	headers := map[string][]string{
		"Authorization": {"Bearer ***wxyz"},
		"X-Api-Key":     {"***alue"},
		"Cookie":        {"session=secret"},
		"X-Custom":      {"visible"},
	}
	got := MaskHeaderMap(headers, "")
	if got["Authorization"][0] != "Bearer ******" {
		t.Fatalf("authorization = %q", got["Authorization"][0])
	}
	if got["X-Api-Key"][0] != "******" {
		t.Fatalf("x-api-key = %q", got["X-Api-Key"][0])
	}
	if got["Cookie"][0] != "******" {
		t.Fatalf("cookie = %q", got["Cookie"][0])
	}
	if got["X-Custom"][0] != "visible" {
		t.Fatalf("x-custom = %q", got["X-Custom"][0])
	}
}

func TestMaskURL(t *testing.T) {
	got := MaskURL("https://user:sk-secret@example.com/v1?key=sk-secret&model=gpt-4", "sk-secret")
	want := "https://user:******@example.com/v1?key=******&model=gpt-4"
	if got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}

	legacy := MaskURL("https://user:sekrit@example.com/v1?token=old-secret&model=gpt-4", "")
	wantLegacy := "https://user:******@example.com/v1?model=gpt-4&token=******"
	if legacy != wantLegacy {
		t.Fatalf("legacy url = %q, want %q", legacy, wantLegacy)
	}
}

func TestRedactText_PreservesNaturalLanguageAndRedactsSecrets(t *testing.T) {
	// 正常自然语言必须原样保留
	natural := []string{
		"Check today's token usage, max token limit, invalid token error, and basic settings.",
		"请查看今天的 token 用量和 basic 配置",
		"Explain basic auth flow and token count metrics.",
	}
	for _, s := range natural {
		if got := RedactText(s); got != s {
			t.Fatalf("natural language altered:\ngot:  %q\nwant: %q", got, s)
		}
	}

	// 真实凭据必须全部脱敏
	cases := []struct {
		in   string
		want string
	}{
		{"Authorization: Bearer abcdef12345", "Authorization: Bearer ******"},
		{"Authorization: Basic dXNlcjpwYXNz", "Authorization: Basic ******"},
		{"Authorization: Token abc123456", "Authorization: Token ******"},
		{"Proxy-Authorization: Bearer tok_xyz98765", "Proxy-Authorization: Bearer ******"},
		{"Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig", "Bearer ******"},
		{"token eyJhbGciOiJIUzI1NiJ9.payload", "token ******"},
		{"key is sk-proj-abc1234567890", "key is sk-******"},
		{"http://user:pass@127.0.0.1:2080", "http://user:******@127.0.0.1:2080"},
		{`{"apiKey":"my-real-secret","password":"pw-value"}`, `{"apiKey":"******","password":"******"}`},
	}
	for _, tc := range cases {
		if got := RedactText(tc.in); got != tc.want {
			t.Fatalf("RedactText(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactText_PreservesSecretRefsAndRuneMask(t *testing.T) {
	preserved := []string{
		`{"baseUrl":"https://example.com","apiKey":"tl_secret_ref_1"}`,
		`http://user:tl_secret_ref_1@proxy.local:8080`,
		`Authorization: Bearer tl_secret_ref_1`,
		`api_key=tl_secret_ref_1`,
	}
	for _, s := range preserved {
		if got := RedactText(s); got != s {
			t.Fatalf("RedactText altered tl_secret_ref token:\ngot:  %q\nwant: %q", got, s)
		}
	}

	// Single Unicode bullet (3 UTF-8 bytes, 1 rune) must NOT be treated as an existing mask.
	if got := RedactText(`{"password":"•"}`); got != `{"password":"******"}` {
		t.Fatalf("single bullet rune should be redacted, got %q", got)
	}
	if got := RedactText(`{"password":"••"}`); got != `{"password":"••"}` {
		t.Fatalf("two bullet runes should stay preserved, got %q", got)
	}
}
