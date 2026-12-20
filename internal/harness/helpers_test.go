// helpers_test.go — internal/harness 测试共享基础设施。
//
// 两种模式：
//   - 真实 proxy：httptest 上游 + 真实 proxy.Handler（多模态/钉选探活
//     /combo 回退等端到端路径）。
//   - 替身 proxy：fakeProxy 记录调用并合成 trace 记录（FreeHub 就绪路径
//     等无需真实上游的场景）。
package harness

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

// testEnv 捆绑一次测试所需的完整运行时。
type testEnv struct {
	Svc   *Service
	Reg   *registry.Registry
	Sel   *rotation.Selector
	Combo *combo.Resolver
	Usage *usage.RingBuffer
	Quota *usage.QuotaTracker
	// Real 非 nil = 真实 proxy.Handler 模式。
	Real *proxy.Handler
	// Fake 非 nil = 替身 proxy 模式。
	Fake *fakeProxy
	FH   *fakeFreeHub
	// UpstreamURL 是 httptest 上游地址（真实模式）。
	UpstreamURL string
	cfgPath     string
}

type testEnvOpts struct {
	// WithRealProxy 启动 httptest 上游 + 真实 proxy.Handler。
	WithRealProxy bool
	// FakeProxy 使用替身 proxy（记录调用 + 合成 trace）。
	FakeProxy bool
	// FreeHub 注入 FreeHub 就绪/视图替身。
	FreeHub FreeHubView
	// UpstreamHandler 覆盖默认上游行为。
	UpstreamHandler http.HandlerFunc
	// Providers/Combos 注入注册表（缺省建一个双 key 测试 provider）。
	Providers []config.Provider
	Combos    []config.Combo
	ReadOnly  bool
	Token     string
	// MaxConcurrency 探测/调用并发上限（429 测试用 1）。
	MaxConcurrency int
	// PasswordEnabled 模拟管理 UI 密码保护开启（fail-closed 测试）。
	PasswordEnabled bool
}

// newTestEnv 构造测试环境。t.Cleanup 负责关闭 httptest 上游。
func newTestEnv(t *testing.T, opts testEnvOpts) *testEnv {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Harness.MaxInvokeBodyMB = 8
	cfg.Harness.MaxConcurrency = 8
	cfg.Harness.StreamTimeoutSec = 120
	if opts.PasswordEnabled {
		cfg.Security.PasswordEnabled = true
		cfg.Security.PasswordEncrypted = "x"
		cfg.Security.EncryptionKey = ""
	}
	reg := registry.New(cfg)
	if len(opts.Providers) > 0 {
		for _, p := range opts.Providers {
			reg.AddProvider(p)
		}
	} else {
		reg.AddProvider(defaultTestProvider())
	}
	for _, c := range opts.Combos {
		cfg.Combos = append(cfg.Combos, c)
	}
	if len(opts.Combos) > 0 {
		// combo.Resolver 读取 registry 配置：重建一个带 combo 的注册表视图。
		// （registry.New 持有 cfg 指针，直接改 cfg.Combos 即生效。）
		_ = reg
	}
	sel := rotation.New(reg, &cfg.Rotation)
	comboRes := combo.New(reg)
	usageBuf := usage.New(cfg.UsageRingSize)
	quota := usage.NewQuotaTracker()
	logger := console.New(50)

	env := &testEnv{Reg: reg, Sel: sel, Combo: comboRes, Usage: usageBuf, Quota: quota}

	deps := Deps{
		Reg:          reg,
		Selector:     sel,
		ComboRes:     comboRes,
		Usage:        usageBuf,
		QuotaTracker: quota,
		Logger:       logger,
		SaveConfig:   func(c *config.Config) error { return nil },
	}
	if opts.WithRealProxy {
		handler := opts.UpstreamHandler
		if handler == nil {
			handler = defaultUpstreamHandler()
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		env.UpstreamURL = srv.URL
		// 把上游地址写进所有 provider 的 BaseURL（registry 持有 cfg 指针，
		// 直接改即生效；Reload 仅重置 key 运行时状态）。
		for i := range cfg.Providers {
			cfg.Providers[i].BaseURL = srv.URL
		}
		reg.Reload(cfg)
		real := proxy.New(reg, sel, comboRes, usageBuf, quota, logger, 30)
		env.Real = real
		deps.Proxy = real
	} else if opts.FakeProxy {
		fake := &fakeProxy{}
		env.Fake = fake
		deps.Proxy = fake
	}
	if opts.FreeHub != nil {
		deps.FreeHub = opts.FreeHub
		if fh, ok := opts.FreeHub.(*fakeFreeHub); ok {
			env.FH = fh
		}
	}
	maxConc := opts.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 8
	}
	svc := NewService(deps)
	svc.SetRuntimeConfig(RuntimeConfig{
		Token:            opts.Token,
		ReadOnly:         opts.ReadOnly,
		MaxInvokeBodyMB:  8,
		MaxConcurrency:   maxConc,
		StreamTimeoutSec: 120,
	})
	env.Svc = svc
	return env
}

// defaultTestProvider 是双 key 三模型的常规测试 provider。
func defaultTestProvider() config.Provider {
	return config.Provider{
		ID:       "prov-test",
		Name:     "Test Provider",
		Prefix:   "tp",
		BaseURL:  "http://127.0.0.1:1", // 真实模式会覆盖
		APIType:  "openai",
		IsActive: true,
		Keys: []config.Key{
			{ID: "key-a", Key: "sk-test-a", Name: "Key A", IsActive: true, Priority: 1},
			{ID: "key-b", Key: "sk-test-b", Name: "Key B", IsActive: true, Priority: 2},
		},
		Models: []config.ModelDef{
			{ID: "gpt-4o", QuotaType: "limited"},
			{ID: "gpt-4o-vision", QuotaType: "limited", Capabilities: []string{"text", "vision"}},
			{ID: "text-embedding-3", QuotaType: "limited", Kind: "text", Capabilities: []string{"embedding"}},
		},
	}
}

// defaultUpstreamHandler 是 OpenAI 兼容的默认测试上游：
//   - Authorization 含 sk-test-b 且为 chat → 429（钉选探活 429 用例）。
//   - model 含 "bad" → 500（combo 回退用例）。
//   - /v1/images/generations → b64_json 响应。
//   - /v1/images/edits → 回显收到的 model 字段与 content-type。
//   - /v1/embeddings → 向量响应。
//   - 其余 chat → 200 chat completion（请求体原样回显于 message.content，
//     供断言路由/重写结果）。
func defaultUpstreamHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		writeJSON := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch {
		case strings.Contains(auth, "sk-test-b") && r.URL.Path == "/v1/chat/completions":
			writeJSON(http.StatusTooManyRequests, map[string]any{"error": map[string]any{"message": "rate limited"}})
		case r.URL.Path == "/v1/images/generations":
			writeJSON(http.StatusOK, map[string]any{
				"created": 1,
				"data":    []any{map[string]any{"b64_json": strings.Repeat("A", 512) + "=="}},
			})
		case r.URL.Path == "/v1/images/edits":
			model := extractMultipartField(string(body), "model")
			writeJSON(http.StatusOK, map[string]any{
				"created": 1,
				"data":    []any{map[string]any{"b64_json": strings.Repeat("B", 256)}},
				"echo": map[string]any{
					"model":       model,
					"contentType": r.Header.Get("Content-Type"),
					"isMultipart": strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/"),
				},
			})
		case r.URL.Path == "/v1/embeddings":
			writeJSON(http.StatusOK, map[string]any{
				"object": "list",
				"data":   []any{map[string]any{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2, 0.3}}},
			})
		case r.URL.Path == "/v1/chat/completions":
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			model, _ := parsed["model"].(string)
			if strings.Contains(model, "bad") {
				writeJSON(http.StatusInternalServerError, map[string]any{"error": map[string]any{"message": "boom"}})
				return
			}
			writeJSON(http.StatusOK, map[string]any{
				"id":      "chatcmpl-test",
				"object":  "chat.completion",
				"model":   model,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "pong"}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 1, "total_tokens": 6},
			})
		default:
			writeJSON(http.StatusNotFound, map[string]any{"error": map[string]any{"message": "unknown path " + r.URL.Path}})
		}
	}
}

// extractMultipartField 从 multipart 体提取指定字段的值（测试断言用）。
func extractMultipartField(body, field string) string {
	pat := `name="` + field + `"`
	i := strings.Index(body, pat)
	if i < 0 {
		return ""
	}
	rest := body[i:]
	sep := strings.Index(rest, "\r\n\r\n")
	if sep < 0 {
		return ""
	}
	val := rest[sep+4:]
	if end := strings.Index(val, "\r\n--"); end >= 0 {
		val = val[:end]
	}
	return val
}

// ---------------------------------------------------------------------------
// fakeProxy：记录调用 + 合成 trace 记录
// ---------------------------------------------------------------------------

type fakeCall struct {
	Kind      string // chat | images | edits | embeddings
	Path      string
	Model     string
	KeyID     string // 钉选 Key（context）
	Body      []byte
	CallID    string
	SourceHdr string
}

type fakeProxy struct {
	mu          sync.Mutex
	calls       []fakeCall
	sink        proxy.TraceSink
	blockCh     chan struct{} // 非 nil 时 chat 调用阻塞直至关闭（429 限流测试）
	blocking    bool
	nextID      int
	respStatus  int
	respBody    string
	contentType string
	// respHeaders 非 nil 时随响应一并写出（Retry-After 等头测试）。
	respHeaders http.Header
}

func (f *fakeProxy) SetTraceSink(s proxy.TraceSink) {
	f.mu.Lock()
	f.sink = s
	f.mu.Unlock()
}

func (f *fakeProxy) TracesDir() string { return "" }
func (f *fakeProxy) FlushTraces()      {}
func (f *fakeProxy) ManagementClient(p config.Provider) *http.Client {
	return http.DefaultClient
}

func (f *fakeProxy) record(kind string, w http.ResponseWriter, r *http.Request) *fakeCall {
	body, _ := io.ReadAll(r.Body)
	model := ""
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil {
		model, _ = parsed["model"].(string)
	}
	call := fakeCall{
		Kind: kind, Path: r.URL.Path, Model: model, Body: body,
		KeyID:     proxy.PinnedKeyFromContext(r.Context()),
		CallID:    r.Header.Get(proxy.TraceCallHeader),
		SourceHdr: r.Header.Get("X-TinyLab-Source"),
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.nextID++
	id := "fake-trace-" + itoa(f.nextID)
	sink := f.sink
	blocking := f.blocking
	blockCh := f.blockCh
	status := f.respStatus
	respBody := f.respBody
	ct := f.contentType
	respHeaders := f.respHeaders
	f.mu.Unlock()
	if blocking && kind == "chat" && blockCh != nil {
		<-blockCh
	}
	if status == 0 {
		status = http.StatusOK
	}
	if respBody == "" {
		respBody = `{"id":"fake","choices":[{"message":{"content":"fake-pong"}}]}`
	}
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	for k, vs := range respHeaders {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, respBody)
	// 合成 trace 记录：驱动 callID 等待器 → TraceCache 的完整关联路径。
	if sink != nil && call.CallID != "" {
		sink.OnRequestRecord(usage.Entry{
			ID: id, Provider: "Fake Provider", Model: model, Status: "success",
			RespStatus: status, LatencyMs: 1,
		}, call.CallID)
	}
	return &call
}

func (f *fakeProxy) Calls() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func (f *fakeProxy) SetBlocking(block bool) {
	f.mu.Lock()
	f.blocking = block
	if block && f.blockCh == nil {
		f.blockCh = make(chan struct{})
	}
	f.mu.Unlock()
}

func (f *fakeProxy) Unblock() {
	f.mu.Lock()
	ch := f.blockCh
	f.blockCh = nil
	f.blocking = false
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (f *fakeProxy) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	f.record("chat", w, r)
}
func (f *fakeProxy) ImagesGenerations(w http.ResponseWriter, r *http.Request) {
	f.record("images", w, r)
}
func (f *fakeProxy) ImagesEdits(w http.ResponseWriter, r *http.Request) {
	f.record("edits", w, r)
}
func (f *fakeProxy) Embeddings(w http.ResponseWriter, r *http.Request) {
	f.record("embeddings", w, r)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// ---------------------------------------------------------------------------
// fakeFreeHub：可控就绪状态 + 只读查询计数
// ---------------------------------------------------------------------------

type fakeFreeHub struct {
	mu            sync.Mutex
	jethubReady   map[string]bool
	webhubReady   map[string]bool
	webhubQueries int
	browserLaunch int // 必须恒为 0：服务层绝不启动浏览器
	snapshot      []FreeHubInfo
}

func newFakeFreeHub() *fakeFreeHub {
	return &fakeFreeHub{
		jethubReady: make(map[string]bool),
		webhubReady: make(map[string]bool),
	}
}

func (f *fakeFreeHub) SetJethubReady(providerID string, ready bool) {
	f.mu.Lock()
	f.jethubReady[providerID] = ready
	f.mu.Unlock()
}

func (f *fakeFreeHub) SetWebhubReady(providerID string, ready bool) {
	f.mu.Lock()
	f.webhubReady[providerID] = ready
	f.mu.Unlock()
}

func (f *fakeFreeHub) SetSnapshot(s []FreeHubInfo) {
	f.mu.Lock()
	f.snapshot = s
	f.mu.Unlock()
}

func (f *fakeFreeHub) JethubReady(providerID string) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jethubReady[providerID] {
		return true, ""
	}
	return false, "jethub not ready (fake)"
}

func (f *fakeFreeHub) WebhubReady(providerID string) (bool, string) {
	f.mu.Lock()
	f.webhubQueries++
	ready := f.webhubReady[providerID]
	f.mu.Unlock()
	if ready {
		return true, ""
	}
	return false, "webhub browser session not ready (fake)"
}

func (f *fakeFreeHub) FreeHubSnapshot() []FreeHubInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FreeHubInfo(nil), f.snapshot...)
}

func (f *fakeFreeHub) WebhubQueries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.webhubQueries
}

func (f *fakeFreeHub) BrowserLaunches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.browserLaunch
}

// ---------------------------------------------------------------------------
// HTTP 断言工具
// ---------------------------------------------------------------------------

// doHarnessRequest 通过 Service 的独立 handler 发起请求（含鉴权头）。
func doHarnessRequest(t *testing.T, env *testEnv, method, path string, body any, token string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Host = "127.0.0.1:20128"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	env.Svc.Handler().ServeHTTP(w, req)
	var out map[string]any
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w, out
}

// errorCode 从信封响应提取错误码。
func errorCode(t *testing.T, envelope map[string]any) string {
	t.Helper()
	e, ok := envelope["error"].(map[string]any)
	if !ok {
		return ""
	}
	code, _ := e["code"].(string)
	return code
}
