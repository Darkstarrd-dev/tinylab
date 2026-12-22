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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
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
	// LocalEngine 注入本地引擎 Manager 替身。
	LocalEngine LocalEngineView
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
	if opts.LocalEngine != nil {
		deps.LocalEngine = opts.LocalEngine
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
	mu             sync.Mutex
	jethubReady    map[string]bool
	jethubDisabled map[string]bool
	// claim/余额数据面（harness claim/credit 轮）：可注入元数据/聚合/队列
	// 结果/余额/快照错误，并记录 ClaimDaily 调用序列与落盘快照。
	metas       map[string]ClaimMeta
	summaries   map[string]BalanceSummaryView
	summaryErrs map[string]error
	claimQueue  map[string][]fakeClaimEntry
	balances    map[string]BalanceView
	balanceErrs map[string]error
	recorded    []ClaimSnapshotView
	recordErr   error
	claimCalls  []fakeClaimCall
}

// fakeClaimEntry 是一次排队的 ClaimDaily 结果。
type fakeClaimEntry struct {
	view ClaimOutcomeView
	err  error
}

// fakeClaimCall 记录一次 ClaimDaily 调用。
type fakeClaimCall struct {
	ProviderID        string
	AccountID         string
	IncludeOnboarding bool
}

func newFakeFreeHub() *fakeFreeHub {
	return &fakeFreeHub{
		jethubReady:    make(map[string]bool),
		jethubDisabled: make(map[string]bool),
		metas:          make(map[string]ClaimMeta),
		summaries:      make(map[string]BalanceSummaryView),
		summaryErrs:    make(map[string]error),
		claimQueue:     make(map[string][]fakeClaimEntry),
		balances:       make(map[string]BalanceView),
		balanceErrs:    make(map[string]error),
	}
}

// SetJethubEnabled 控制启用开关态（feat/freehub-adjust E）。默认开启：
// 旧 fixture 无需感知开关即可继续断言枚举行为。
func (f *fakeFreeHub) SetJethubEnabled(providerID string, enabled bool) {
	f.mu.Lock()
	f.jethubDisabled[providerID] = !enabled
	f.mu.Unlock()
}

func (f *fakeFreeHub) JethubEnabled(providerID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.jethubDisabled[providerID]
}

func (f *fakeFreeHub) SetJethubReady(providerID string, ready bool) {
	f.mu.Lock()
	f.jethubReady[providerID] = ready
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

// --- claim/余额数据面注入与记录（harness claim/credit 轮）---

// SetClaimMeta 注入渠道 claim 元数据（未注入的 providerID → ok=false）。
func (f *fakeFreeHub) SetClaimMeta(providerID string, meta ClaimMeta) {
	f.mu.Lock()
	f.metas[providerID] = meta
	f.mu.Unlock()
}

// SetBalanceSummary 注入渠道级余额聚合读数（err 非 nil = 聚合失败）。
func (f *fakeFreeHub) SetBalanceSummary(providerID string, sum BalanceSummaryView, err error) {
	f.mu.Lock()
	f.summaries[providerID] = sum
	f.summaryErrs[providerID] = err
	f.mu.Unlock()
}

// QueueClaim 按调用顺序追加一个 ClaimDaily 结果；队列耗尽后 ClaimDaily 返回
// 错误——测试恰好排队预期调用次数即可同时验证调用次数。
func (f *fakeFreeHub) QueueClaim(accountID string, view ClaimOutcomeView, err error) {
	f.mu.Lock()
	f.claimQueue[accountID] = append(f.claimQueue[accountID], fakeClaimEntry{view: view, err: err})
	f.mu.Unlock()
}

// SetAccountBalance 注入单账号余额读数（err 非 nil = 查询失败）。
func (f *fakeFreeHub) SetAccountBalance(accountID string, bal BalanceView, err error) {
	f.mu.Lock()
	f.balances[accountID] = bal
	f.balanceErrs[accountID] = err
	f.mu.Unlock()
}

// SetRecordSnapshotErr 让 RecordClaimSnapshot 失败（快照落盘降级测试）。
func (f *fakeFreeHub) SetRecordSnapshotErr(err error) {
	f.mu.Lock()
	f.recordErr = err
	f.mu.Unlock()
}

// ClaimCalls 返回 ClaimDaily 调用序列副本（dryRun 零调用断言）。
func (f *fakeFreeHub) ClaimCalls() []fakeClaimCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeClaimCall(nil), f.claimCalls...)
}

// RecordedSnapshots 返回 RecordClaimSnapshot 落盘快照副本。
func (f *fakeFreeHub) RecordedSnapshots() []ClaimSnapshotView {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ClaimSnapshotView(nil), f.recorded...)
}

func (f *fakeFreeHub) ProviderClaimMeta(providerID string) (ClaimMeta, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.metas[providerID]
	return m, ok
}

func (f *fakeFreeHub) ProviderBalanceSummary(providerID string) (BalanceSummaryView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.summaries[providerID], f.summaryErrs[providerID]
}

func (f *fakeFreeHub) ClaimDaily(providerID, accountID string, includeOnboarding bool) (ClaimOutcomeView, error) {
	f.mu.Lock()
	f.claimCalls = append(f.claimCalls, fakeClaimCall{ProviderID: providerID, AccountID: accountID, IncludeOnboarding: includeOnboarding})
	q := f.claimQueue[accountID]
	if len(q) == 0 {
		f.mu.Unlock()
		return ClaimOutcomeView{}, fmt.Errorf("fake: no queued claim for account %s", accountID)
	}
	f.claimQueue[accountID] = q[1:]
	entry := q[0]
	f.mu.Unlock()
	return entry.view, entry.err
}

func (f *fakeFreeHub) AccountBalance(providerID, accountID string) (BalanceView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.balances[accountID]; ok {
		return b, f.balanceErrs[accountID]
	}
	return BalanceView{}, fmt.Errorf("fake: no balance configured for account %s", accountID)
}

func (f *fakeFreeHub) RecordClaimSnapshot(snap ClaimSnapshotView) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordErr != nil {
		return f.recordErr
	}
	f.recorded = append(f.recorded, snap)
	return nil
}

func (f *fakeFreeHub) LastClaimSnapshots(providerID string) []ClaimSnapshotView {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ClaimSnapshotView
	for _, s := range f.recorded {
		if s.Provider == providerID {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out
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
