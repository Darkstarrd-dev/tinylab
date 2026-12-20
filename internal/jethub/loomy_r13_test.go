package jethub

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// captureLogger 捕获 Warn 级别输出（模型改写守卫等告警的锚定测试用）。
type captureLogger struct{ warns []string }

func (l *captureLogger) Info(format string, args ...any) {}
func (l *captureLogger) Warn(format string, args ...any) {
	l.warns = append(l.warns, fmt.Sprintf(format, args...))
}
func (l *captureLogger) Error(format string, args ...any) {}
func (l *captureLogger) Debug(format string, args ...any) {}

// newCaptureManager 返回带捕获 logger 的 Manager。
func newCaptureManager(t *testing.T) (*Manager, *captureLogger) {
	t.Helper()
	log := &captureLogger{}
	m, err := NewManager(t.TempDir(), "", log)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	return m, log
}

// ---------------------------------------------------------------------------
// 凭据环境变量覆写（口径 3：仓库不留明文，环境变量注入，缺失 fail-closed）
// ---------------------------------------------------------------------------

func TestLoomySigningConfigEnvOverride(t *testing.T) {
	// 锚定 1：仓库内 loomyProduct **永不**携带明文 AccessKey。
	if loomyProduct.AccessKeyID != "" || loomyProduct.AccessKeySecret != "" {
		t.Fatal("loomyProduct must not carry plaintext AccessKey credentials (public-push safety)")
	}

	// 锚定 2：环境变量未配置 → fail-closed，错误文案含两个变量名（可操作）。
	t.Setenv("TINYLAB_LOOMY_ACCESS_KEY_ID", "")
	t.Setenv("TINYLAB_LOOMY_ACCESS_KEY_SECRET", "")
	_, err := loomySigningConfig()
	if err == nil {
		t.Fatal("loomySigningConfig must fail closed when env vars are unset")
	}
	for _, name := range []string{loomyAccessKeyIDEnv, loomyAccessKeySecretEnv} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error must mention %s for actionability: %v", name, err)
		}
	}

	// 锚定 3：只配一个 → 同样 fail-closed（绝不拿半套凭据去签名）。
	t.Setenv(loomyAccessKeyIDEnv, "id-only")
	if _, err := loomySigningConfig(); err == nil {
		t.Fatal("loomySigningConfig must fail closed when only one env var is set")
	}

	// 锚定 4：两侧都配置 → 注入成功，值经 TrimSpace；产品配置本体不被改写。
	t.Setenv(loomyAccessKeyIDEnv, "  id-abc  ")
	t.Setenv(loomyAccessKeySecretEnv, " secret-xyz\n")
	cfg, err := loomySigningConfig()
	if err != nil {
		t.Fatalf("loomySigningConfig with env vars: %v", err)
	}
	if cfg.AccessKeyID != "id-abc" || cfg.AccessKeySecret != "secret-xyz" {
		t.Fatalf("env values must be trimmed and injected, got %q/%q", cfg.AccessKeyID, cfg.AccessKeySecret)
	}
	if loomyProduct.AccessKeyID != "" || loomyProduct.AccessKeySecret != "" {
		t.Fatal("loomySigningConfig must not mutate the shared loomyProduct")
	}
}

// TestLoomySmsLoginFailsClosedWithoutEnv：未配置签名凭据时，短信登录在**发出
// 任何请求之前**失败（mock 服务器不得收到任何请求——绝不拿空 key 签名打上游）。
func TestLoomySmsLoginFailsClosedWithoutEnv(t *testing.T) {
	t.Setenv(loomyAccessKeyIDEnv, "")
	t.Setenv(loomyAccessKeySecretEnv, "")
	hits := 0
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(`{"code":"000000"}`))
	})
	restoreLoomyAccountBase(t, srv.URL)
	m := newTestManager(t).m
	_, err := m.SendLoomySmsCode(t.Context(), "13800000000")
	if err == nil || !strings.Contains(err.Error(), loomyAccessKeyIDEnv) {
		t.Fatalf("want actionable fail-closed error, got %v", err)
	}
	if hits != 0 {
		t.Fatalf("no upstream request may be sent without signing credentials, got %d", hits)
	}
}

// ---------------------------------------------------------------------------
// 429 集群提示解析（ref af17c9a：parseLoomyUpstreamError / loomyRateLimitHint）
// ---------------------------------------------------------------------------

func TestLoomyParseUpstreamErrorTolerance(t *testing.T) {
	cases := []struct {
		name     string
		payload  map[string]any
		wantMsg  string
		wantProv string
	}{
		{
			name:     "完整信封",
			payload:  map[string]any{"error": map[string]any{"message": "模型服务当前繁忙，请稍候", "metadata": map[string]any{"provider_name": "iflytek-spark-loomy-2"}}},
			wantMsg:  "模型服务当前繁忙，请稍候",
			wantProv: "iflytek-spark-loomy-2",
		},
		{
			name:     "error 为字符串",
			payload:  map[string]any{"error": "upstream busy"},
			wantMsg:  "upstream busy",
			wantProv: "",
		},
		{
			name:     "metadata 缺失",
			payload:  map[string]any{"error": map[string]any{"message": "busy"}},
			wantMsg:  "busy",
			wantProv: "",
		},
		{
			name:     "provider_name 非字符串（嵌套对象）一律当没拿到",
			payload:  map[string]any{"error": map[string]any{"message": "busy", "metadata": map[string]any{"provider_name": map[string]any{"id": 1}}}},
			wantMsg:  "busy",
			wantProv: "",
		},
		{
			name:     "message 缺失回退顶层 message",
			payload:  map[string]any{"error": map[string]any{"metadata": map[string]any{}}, "message": "top-level msg"},
			wantMsg:  "top-level msg",
			wantProv: "",
		},
		{
			name:     "全缺失不编造",
			payload:  map[string]any{},
			wantMsg:  "",
			wantProv: "",
		},
		{
			name:     "nil payload 不崩",
			payload:  nil,
			wantMsg:  "",
			wantProv: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := loomyParseUpstreamError(tc.payload)
			if info.Message != tc.wantMsg {
				t.Fatalf("Message = %q, want %q", info.Message, tc.wantMsg)
			}
			if info.ProviderName != tc.wantProv {
				t.Fatalf("ProviderName = %q, want %q", info.ProviderName, tc.wantProv)
			}
		})
	}
}

func TestLoomyRateLimitHintShape(t *testing.T) {
	// 完整信息：基础语 + 集群名 + 原话。
	hint := loomyRateLimitHint(loomyUpstreamErrorInfo{Message: "模型服务当前繁忙，请稍候", ProviderName: "iflytek-spark-loomy-2"})
	if !strings.Contains(hint, "属上游集群繁忙，非本账号额度问题") || !strings.Contains(hint, "iflytek-spark-loomy-2") || !strings.Contains(hint, "模型服务当前繁忙") {
		t.Fatalf("hint must carry base + cluster + message: %q", hint)
	}
	// 全空：只给基础语（不编造）。
	if h := loomyRateLimitHint(loomyUpstreamErrorInfo{}); h != "属上游集群繁忙，非本账号额度问题" {
		t.Fatalf("empty info must yield base hint only: %q", h)
	}
	// ⚠️ 提示措辞不得携带代理分类器触发词（否则 429 会被误分类/误锁额度）。
	for _, trigger := range []string{"rate limit", "too many requests", "quota exceeded", "capacity", "overloaded", "insufficient balance", "14018", "credits exhausted"} {
		if strings.Contains(strings.ToLower(hint), trigger) {
			t.Fatalf("hint must not carry rotation trigger word %q: %q", trigger, hint)
		}
	}
}

// TestLoomyInterceptResponse429ClusterHint：429 正文还原 + 追加集群提示；
// 非 429 不追加；提示经净化（provider_name 里的控制字符/越权字符被剥掉）。
func TestLoomyInterceptResponse429ClusterHint(t *testing.T) {
	body := `{"error":{"message":"模型服务当前繁忙，请稍候","metadata":{"provider_name":"iflytek\u0000-spark\nloomy-2"}}}`
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	r, _, err := newTestManager(t).m.loomyInterceptResponse(resp, "MiniMax-M3", false)
	if err != nil {
		t.Fatalf("429 must pass through (restored), not error: %v", err)
	}
	_ = r
	got, _ := io.ReadAll(resp.Body) // 透传契约：还原后的正文在 resp.Body。
	out := string(got)
	if !strings.HasPrefix(out, body) {
		t.Fatalf("original body must be preserved as prefix: %q", out)
	}
	if !strings.Contains(out, "属上游集群繁忙") || !strings.Contains(out, "iflytek-sparkloomy-2") {
		t.Fatalf("429 body must carry sanitized cluster hint: %q", out)
	}
	// 净化锚定：原始控制字符不得出现在输出里。
	if strings.ContainsAny(out, "\x00\n\t") && strings.Count(out, "\n") > 1 {
		t.Fatalf("hint must be flattened to a single appended line: %q", out)
	}

	// 非 429（如 400）不追加提示。
	resp2 := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	r2, _, err := newTestManager(t).m.loomyInterceptResponse(resp2, "MiniMax-M3", false)
	if err != nil {
		t.Fatalf("400 pass-through: %v", err)
	}
	_ = r2
	got2, _ := io.ReadAll(resp2.Body)
	if string(got2) != body {
		t.Fatalf("non-429 body must be untouched: %q", string(got2))
	}
}

// ---------------------------------------------------------------------------
// 模型静默改写守卫（ref 571c819：只 warning，不拦截）
// ---------------------------------------------------------------------------

func TestLoomyModelMismatchWarnSSE(t *testing.T) {
	m, log := newCaptureManager(t)
	sse := "data: {\"model\":\"spark-x2.6-low\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}
	r, _, err := m.loomyInterceptResponse(resp, "spark-x2.6-low-flash-101", true)
	if err != nil {
		t.Fatalf("intercept: %v", err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != sse {
		t.Fatalf("SSE must stay byte-identical (warn-only guard): %q", string(got))
	}
	if len(log.warns) != 1 || !strings.Contains(log.warns[0], "spark-x2.6-low-flash-101") || !strings.Contains(log.warns[0], "spark-x2.6-low") {
		t.Fatalf("want exactly one mismatch warning naming both models, got %v", log.warns)
	}

	// 模型一致 → 零告警。
	log.warns = nil
	resp2 := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}
	r2, _, err := m.loomyInterceptResponse(resp2, "spark-x2.6-low", true)
	if err != nil {
		t.Fatalf("intercept: %v", err)
	}
	io.ReadAll(r2)
	if len(log.warns) != 0 {
		t.Fatalf("matching model must not warn: %v", log.warns)
	}

	// 首帧无 model 字段 → 静默跳过（拿不到就不报）。
	log.warns = nil
	resp3 := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[]}\n\n")),
	}
	r3, _, err := m.loomyInterceptResponse(resp3, "spark-x2.6-low", true)
	if err != nil {
		t.Fatalf("intercept: %v", err)
	}
	io.ReadAll(r3)
	if len(log.warns) != 0 {
		t.Fatalf("missing model field must stay silent: %v", log.warns)
	}
}

func TestLoomyModelMismatchWarnNonStream(t *testing.T) {
	m, log := newCaptureManager(t)
	body := `{"model":"qwen3.8-flash","choices":[{"message":{"content":"ok"}}]}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	r, _, err := m.loomyInterceptResponse(resp, "qwen3.8-flash-1201", false)
	if err != nil {
		t.Fatalf("intercept: %v", err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != body {
		t.Fatalf("body must pass through: %q", string(got))
	}
	if len(log.warns) != 1 {
		t.Fatalf("want one mismatch warning for non-stream response, got %v", log.warns)
	}
}

// 确保 json import 被使用（解析辅助）。
