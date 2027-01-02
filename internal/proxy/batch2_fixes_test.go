package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

func TestSweepStaleEntries_ExactProviderIDAndNoDoubleDecrement(t *testing.T) {
	cfg := config.DefaultConfig()
	// 故意构造两个同名但不同 ID 的 Provider，共享相同 KeyID，校验精准 ProviderID 匹配。
	cfg.Providers = []config.Provider{
		{
			ID:       "prov-1",
			Name:     "SameName",
			Prefix:   "p1",
			IsActive: true,
			Keys:     []config.Key{{ID: "k1", Key: "sk-1", Name: "K1", IsActive: true}},
		},
		{
			ID:       "prov-2",
			Name:     "SameName",
			Prefix:   "p2",
			IsActive: true,
			Keys:     []config.Key{{ID: "k1", Key: "sk-2", Name: "K1", IsActive: true}},
		},
	}
	reg := registry.New(cfg)
	sel := rotation.New(reg, &cfg.Rotation)
	rb := usage.New(50)
	qt := usage.NewQuotaTracker()
	logger := console.New(20)
	h := New(reg, sel, combo.New(reg), rb, qt, logger, 0)

	ks1 := reg.GetKeyState("prov-1", "k1")
	ks2 := reg.GetKeyState("prov-2", "k1")
	ks1.IncInFlight()
	ks2.IncInFlight()

	oldTS := time.Now().Add(-10 * time.Minute)
	h.EntryTracker.Register(usage.Entry{
		ID:         "req-p2",
		Timestamp:  oldTS,
		Provider:   "SameName",
		ProviderID: "prov-2",
		Model:      "m1",
		KeyID:      "k1",
		Status:     "processing",
	})
	h.EntryTracker.mu.Lock()
	h.EntryTracker.lastActive["req-p2"] = oldTS
	h.EntryTracker.mu.Unlock()

	swept := h.SweepStaleEntries(time.Minute)
	if swept != 1 {
		t.Fatalf("expected 1 swept entry, got %d", swept)
	}
	if got := ks1.GetInFlight(); got != 1 {
		t.Fatalf("prov-1/k1 inFlight must remain 1, got %d", got)
	}
	if got := ks2.GetInFlight(); got != 0 {
		t.Fatalf("prov-2/k1 inFlight must be decremented to 0, got %d", got)
	}

	// 模拟 forwardAttempt 退出时的 defer：条目已被 SweepStaleEntries 摘除，Remove 返回 false，不得再扣减。
	ks2.IncInFlight() // 假设另一条请求正在跑
	if h.EntryTracker.Remove("req-p2") {
		t.Fatal("expected Remove to return false after SweepStaleEntries")
	}
	if got := ks2.GetInFlight(); got != 1 {
		t.Fatalf("second request inFlight must remain 1 (no double decrement), got %d", got)
	}
}

func TestKeyProxyClients_EvictsOldestAtCapacity(t *testing.T) {
	h := newTestHandler(t)
	firstURL := "http://127.0.0.1:10000"
	secondURL := "http://127.0.0.1:10001"
	for i := 0; i < maxKeyProxyClients; i++ {
		raw := fmt.Sprintf("http://127.0.0.1:%d", 10000+i)
		if _, ok := h.keyProxyClientsFor(raw); !ok {
			t.Fatalf("expected proxy %s to be cached", raw)
		}
		// 拉开 lastUsed 时间戳，确保淘汰顺序确定
		h.keyProxyMu.Lock()
		h.keyProxyClients[raw].lastUsed = time.Unix(int64(100+i), 0)
		h.keyProxyMu.Unlock()
	}

	// 再次命中 firstURL，刷新其 lastUsed，使 secondURL 成为最旧项。
	if _, ok := h.keyProxyClientsFor(firstURL); !ok {
		t.Fatal("expected firstURL cache hit")
	}

	extraURL := "http://127.0.0.1:20000"
	if _, ok := h.keyProxyClientsFor(extraURL); !ok {
		t.Fatal("expected extraURL to be cached")
	}

	h.keyProxyMu.Lock()
	defer h.keyProxyMu.Unlock()
	if len(h.keyProxyClients) != maxKeyProxyClients {
		t.Fatalf("expected cache len %d, got %d", maxKeyProxyClients, len(h.keyProxyClients))
	}
	if _, ok := h.keyProxyClients[secondURL]; ok {
		t.Fatalf("expected oldest entry %s to be evicted", secondURL)
	}
	if _, ok := h.keyProxyClients[firstURL]; !ok {
		t.Fatalf("expected recently-hit entry %s to survive", firstURL)
	}
	if _, ok := h.keyProxyClients[extraURL]; !ok {
		t.Fatalf("expected new entry %s to be present", extraURL)
	}
}

type countingListerProvider struct {
	ProviderResolver
	listCalls atomic.Int64
}

func (c *countingListerProvider) ListProviders() []config.Provider {
	c.listCalls.Add(1)
	return c.ProviderResolver.ListProviders()
}

type countingComboLister struct {
	ComboLister
	listCalls atomic.Int64
}

func (c *countingComboLister) ListCombos() []config.Combo {
	c.listCalls.Add(1)
	return c.ComboLister.ListCombos()
}

func TestListModels_QuickSlotOnlySkipsProviderAndComboListing(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QuickSlots = []config.QuickSlot{{ID: "qs1", Name: "fast", Models: []string{"p/m"}}}
	reg := registry.New(cfg)
	h := New(reg, rotation.New(reg, &cfg.Rotation), combo.New(reg), usage.New(10), usage.NewQuotaTracker(), console.New(10), 0)
	cp := &countingListerProvider{ProviderResolver: reg}
	cc := &countingComboLister{ComboLister: reg}
	h.providers = cp
	h.comboList = cc
	h.SetQuickSlotOnlyProvider(func() bool { return true })

	rr := httptest.NewRecorder()
	h.ListModels(rr, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("ListModels status = %d: %s", rr.Code, rr.Body.String())
	}
	if cp.listCalls.Load() != 0 || cc.listCalls.Load() != 0 {
		t.Fatalf("quickSlotOnly should skip ListProviders/ListCombos, got providers=%d combos=%d",
			cp.listCalls.Load(), cc.listCalls.Load())
	}
}

func TestForwardAttempt_HardLimitReleasesUnreconciledAndIsolatesRetries(t *testing.T) {
	var upstreamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamCalls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unsupported stream_options"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ok","usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	defer srv.Close()

	provider := config.Provider{
		ID:               "hl-p",
		Name:             "HL",
		Prefix:           "hl",
		BaseURL:          srv.URL,
		IsActive:         true,
		InjectStreamOpts: true,
		HardLimit: &config.HardLimitSettings{
			RPMEnabled: true,
			RPM:        10,
			TPMEnabled: true,
			TPM:        1000,
		},
		Keys:   []config.Key{{ID: "k1", Key: "sk-1", Name: "K1", IsActive: true, Priority: 1}},
		Models: []config.ModelDef{{ID: "m1"}},
	}
	h := newTestHandlerWithCustomProvider(t, provider, config.RotationConfig{Strategy: "fill-first", MaxRetries: 2})
	h.hardLimit.window = 5 * time.Second

	rawBody := []byte(`{"model":"hl/m1","stream":true,"messages":[{"role":"user","content":"` + strings.Repeat("a", 80) + `"}]}`)
	var parsed map[string]any
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		t.Fatal(err)
	}
	// stream=true 但 mock 返回非 SSE JSON（200）：这里验证第 1 次 attempt 400 strip 未走 recordUsage 时自动 Release，
	// 第 2 次 attempt 走 recordUsage 后精确对账。
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawBody))
	ok, _ := h.forwardWithRetry(rr, req, "hl-p", "m1", "/v1/chat/completions", rawBody, parsed, true, 1, "", "HL", combo.EntryFormatOpenAI, "m1", "")
	if !ok {
		t.Fatalf("expected forwardWithRetry success, code=%d body=%s", rr.Code, rr.Body.String())
	}

	// 验证第 1 次 attempt（400 strip，未调用 recordUsage）的预留已被 defer Release，窗口仅保留第 2 次 attempt！
	w := h.hardLimit.lookupWindow("hl-p")
	if w == nil {
		t.Fatal("expected hardLimit window to exist")
	}
	w.mu.Lock()
	eventCount := len(w.events)
	sum := w.sum
	w.mu.Unlock()
	if eventCount != 1 {
		t.Fatalf("expected exactly 1 surviving reservation after strip retry, got %d", eventCount)
	}
	if sum != 0 {
		// 非 SSE mock 返回 JSON，streamResponse 无 data: 行故 actualTokens=0
		t.Fatalf("expected reconciled sum=0, got %d", sum)
	}
	if len(h.hlReservations) != 0 {
		t.Fatalf("expected active hlReservations map empty, got %+v", h.hlReservations)
	}
}

func TestForwardUpstream_GooglePreparedAndFallback(t *testing.T) {
	var seenBodies []string
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seenBodies = append(seenBodies, string(b))
		seenPaths = append(seenPaths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}))
	defer srv.Close()

	provider := config.Provider{
		ID:       "g",
		Name:     "Google",
		Prefix:   "g",
		BaseURL:  srv.URL,
		IsActive: true,
		Keys:     []config.Key{{ID: "k1", Key: "gk-1", Name: "K1", IsActive: true}},
		Models:   []config.ModelDef{{ID: "gemini-2.5-flash"}},
	}
	h := newTestHandlerWithCustomProvider(t, provider, config.RotationConfig{Strategy: "fill-first"})
	sel := &rotation.SelectedKey{Provider: provider, Key: provider.Keys[0], KeyName: "K1"}

	// 1. 经 forwardAttempt 预处理的 Google 请求：model/stream 已被剔除且原 parsed["stream"] 未被破坏。
	parsed := map[string]any{
		"model":    "g/gemini-2.5-flash",
		"stream":   false,
		"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}},
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/generateContent", nil)
	_, _ = h.forwardWithRetryOpt(rr, req, "g", "gemini-2.5-flash", "/v1/generateContent", nil, parsed, false, 1, "", "Google", combo.EntryFormatGoogle, "gemini-2.5-flash", "", nil, false)
	if _, stillHasStream := parsed["stream"]; !stillHasStream {
		t.Fatal("expected original parsed map to keep 'stream' key for safe reroute")
	}
	if strings.Contains(seenBodies[0], `"model"`) || strings.Contains(seenBodies[0], `"stream"`) {
		t.Fatalf("expected prepared Google body to omit model/stream, got %s", seenBodies[0])
	}

	// 2. 外部直接调用 forwardUpstream（无 prepared 标记）：兜底逻辑仍应剔除 model/stream 并采用 body 内 model。
	raw := []byte(`{"model":"gemini-override","stream":true,"contents":[]}`)
	resp, err := h.forwardUpstream(context.Background(), sel, raw, http.Header{}, false, "/v1/generateContent", combo.EntryFormatGoogle, "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("direct forwardUpstream failed: %v", err)
	}
	_ = resp.Body.Close()
	if strings.Contains(seenBodies[1], `"model"`) || strings.Contains(seenBodies[1], `"stream"`) {
		t.Fatalf("expected fallback Google body to omit model/stream, got %s", seenBodies[1])
	}
	if !strings.Contains(seenPaths[1], "gemini-override") {
		t.Fatalf("expected fallback Google path to use body model, got %s", seenPaths[1])
	}
}

func TestHandleProxy_QuickSlotRerouteIsolatesParsedMap(t *testing.T) {
	var mu sync.Mutex
	var newTargetBodies []string
	var oldHits, newHits atomic.Int32
	var regRef *registry.Registry

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodyStr := string(b)
		if strings.Contains(bodyStr, `"model":"old-gem"`) {
			if oldHits.Add(1) == 1 && regRef != nil {
				// 触发 QuickSlot 切换至新目标（非 Gemini，且第 1 次拒绝注入的 stream_options）
				_, _ = regRef.SetQuickSlotSelectedIndex("qs-iso", 1)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit"}`))
			return
		}
		n := newHits.Add(1)
		mu.Lock()
		newTargetBodies = append(newTargetBodies, bodyStr)
		mu.Unlock()
		if n == 1 && strings.Contains(bodyStr, `"stream_options"`) {
			// 若新目标的 injectedStreamOpts 因共享 parsed 污染错置为 false，此处将无法 strip 重试成功
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unsupported stream_options"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	mockU, _ := url.Parse(srv.URL)
	cfg := &config.Config{
		Providers: []config.Provider{
			{
				ID:                  "gem",
				Name:                "GeminiCompat",
				Prefix:              "gem",
				BaseURL:             "http://generativelanguage.googleapis.com/v1beta/openai",
				IsActive:            true,
				AllowPrivateNetwork: true,
				InjectStreamOpts:    true,
				Keys:                []config.Key{{ID: "k1", Key: "sk-1", Name: "K1", IsActive: true}},
				Models:              []config.ModelDef{{ID: "old-gem"}},
			},
			{
				ID:                  "oai",
				Name:                "OpenAI",
				Prefix:              "oai",
				BaseURL:             srv.URL,
				IsActive:            true,
				AllowPrivateNetwork: true,
				InjectStreamOpts:    true,
				Keys:                []config.Key{{ID: "k2", Key: "sk-2", Name: "K2", IsActive: true}},
				Models:              []config.ModelDef{{ID: "new-oai"}},
			},
		},
		QuickSlots: []config.QuickSlot{
			{
				ID:            "qs-iso",
				Name:          "iso-slot",
				Models:        []string{"gem/old-gem", "oai/new-oai"},
				SelectedIndex: 0,
			},
		},
		Rotation: config.RotationConfig{Strategy: "fill-first", MaxRetries: 3, BackoffMaxSec: 30},
	}

	reg := registry.New(cfg)
	regRef = reg
	sel := rotation.New(reg, &cfg.Rotation)
	h := New(reg, sel, combo.New(reg), usage.New(50), usage.NewQuotaTracker(), console.New(50), 30)
	h.sigCache.Put("tc-1", "sig-secret-123")
	// 将 Gemini host 指向本地 mock server，使首个目标真正执行 backfillThoughtSignatures
	dialer := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, mockU.Host)
	}
	h.streamClient.Transport = &http.Transport{DialContext: dialer}

	reqBody := `{"model":"iso-slot","stream":true,"messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"tc-1","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ChatCompletions(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected final 200 after reroute + stream_options strip, got %d: %s", rr.Code, rr.Body.String())
	}
	if oldHits.Load() < 1 || newHits.Load() != 2 {
		t.Fatalf("expected oldHits>=1 and newHits==2 (400 strip then 200), got old=%d new=%d", oldHits.Load(), newHits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	for i, b := range newTargetBodies {
		if strings.Contains(b, "thought_signature") || strings.Contains(b, "extra_content") {
			t.Fatalf("new target body[%d] leaked Gemini thought_signature/extra_content: %s", i, b)
		}
	}
	if !strings.Contains(newTargetBodies[0], `"stream_options"`) {
		t.Fatalf("expected new target first attempt to inject its own stream_options, got %s", newTargetBodies[0])
	}
	if strings.Contains(newTargetBodies[1], `"stream_options"`) {
		t.Fatalf("expected new target retry attempt to strip stream_options, got %s", newTargetBodies[1])
	}
}

type captureBodyAugmenter struct {
	seenBody string
}

func (a *captureBodyAugmenter) Augment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	a.seenBody = string(body)
	return body, nil
}

func TestForwardAttempt_GoogleBridgedAugmenterKeepsOriginalBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}))
	defer srv.Close()

	provider := config.Provider{
		ID:       "jh-g",
		Name:     "JHGoogle",
		Prefix:   "jhg",
		APIType:  "jethub",
		BaseURL:  srv.URL,
		IsActive: true,
		Keys:     []config.Key{{ID: "k1", Key: "gk-1", Name: "K1", IsActive: true}},
		Models:   []config.ModelDef{{ID: "gemini-bridge"}},
	}
	h := newTestHandlerWithCustomProvider(t, provider, config.RotationConfig{Strategy: "fill-first"})
	aug := &captureBodyAugmenter{}
	h.SetRequestAugmenter(aug)

	parsed := map[string]any{
		"model":    "jhg/gemini-bridge",
		"stream":   false,
		"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}},
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/generateContent", nil)
	ok, _ := h.forwardWithRetry(rr, req, "jh-g", "gemini-bridge", "/v1/generateContent", nil, parsed, false, 1, "", "JHGoogle", combo.EntryFormatGoogle, "gemini-bridge", "")
	if !ok {
		t.Fatalf("expected forwardWithRetry success, code=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(aug.seenBody, `"model":"gemini-bridge"`) || !strings.Contains(aug.seenBody, `"stream":false`) {
		t.Fatalf("expected bridged augmenter to receive original body with model/stream, got %s", aug.seenBody)
	}
}
