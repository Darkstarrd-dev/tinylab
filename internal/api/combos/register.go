// Package combos provides HTTP handlers for combo CRUD and speed-test endpoints.
package combos

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/customheaders"
	"github.com/tinylab/tinylab/internal/outbound"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/sse"
	"github.com/tinylab/tinylab/internal/urlutil"
	"github.com/tinylab/tinylab/internal/util"
)

const (
	speedTestPrompt        = "请写一篇约1000字的短篇小说"
	speedTestMaxTokens     = 1200
	speedTestMinChunks     = 60 // early-stop: enough chunks for a meaningful speed measurement
	speedTestMaxSec        = 30 // early-stop: max streaming seconds per model
	speedTestTotalMaxSec   = 60 // overall budget: the whole test cannot run longer (docs/audit_fix.md F-15)
	speedTestMaxModels     = 50 // cap: refuse absurdly large combos instead of probing hundreds of models
	speedTestMaxConcurrent = 8  // semaphore: at most this many probes run at once
)

var comboSpeedCache = struct {
	mu      sync.RWMutex
	results map[string][]comboSpeedTestResult
}{results: make(map[string][]comboSpeedTestResult)}

// comboSpeedTestInput is a resolved probe input for a single model in the combo.
type comboSpeedTestInput struct {
	fullId   string // "prefix/modelId"
	provider *config.Provider
	modelId  string // resolved real model ID (from ModelDef.ID or the original)
	key      *config.Key
}

// ComboSpeedTestResult is the measurement result for one model, streamed to the
// frontend as a JSON-serialized SSE event payload and returned by Harness API.
type ComboSpeedTestResult struct {
	FullId       string  `json:"fullId"`
	ProviderId   string  `json:"providerId"`
	Ok           bool    `json:"ok"`
	TTFTMs       int64   `json:"ttftMs"`
	LatencyMs    int64   `json:"latencyMs"`
	InputTokens  int     `json:"inputTokens"`
	OutputTokens int     `json:"outputTokens"`
	TokensPerSec float64 `json:"tokensPerSec"`
	Score        float64 `json:"score"`
	Status       int     `json:"status"`
	Error        string  `json:"error,omitempty"`
}

// ComboSpeedTestSummary aggregates the completed combo speed test results and
// the persisted model ordering.
type ComboSpeedTestSummary struct {
	OK          int                    `json:"ok"`
	Fail        int                    `json:"fail"`
	Total       int                    `json:"total"`
	Results     []ComboSpeedTestResult `json:"results"`
	NewOrder    []string               `json:"newOrder"`
	NewModels   []string               `json:"newModels"`
	NewDisabled []string               `json:"newDisabled"`
	Warning     string                 `json:"warning,omitempty"`
}

// SpeedTestDeps supplies the minimal dependencies needed to run a combo speed test
// from either the Web UI handler or the Harness Service.
type SpeedTestDeps struct {
	Reg                 *registry.Registry
	Logger              *console.Logger
	SaveConfigAndReload func(*config.Config) error
	ManagementClient    func(config.Provider) *http.Client
	TraceMgmtCall       func(traceID, source, reqType, model, provider, url string, reqHeaders http.Header, reqBody []byte, status int, respHeaders http.Header, respBody []byte, errMsg string, latencyMs int64)
}

type comboSpeedTestResult = ComboSpeedTestResult

// GetComboSpeedResults returns a copy of the latest cached speed-test results
// for the given combo ID.
func GetComboSpeedResults(comboID string) []ComboSpeedTestResult {
	comboSpeedCache.mu.RLock()
	results, ok := comboSpeedCache.results[comboID]
	comboSpeedCache.mu.RUnlock()
	if !ok || len(results) == 0 {
		return nil
	}
	out := make([]ComboSpeedTestResult, len(results))
	copy(out, results)
	return out
}

// RunComboSpeedTest probes all models in a combo concurrently under a bounded
// timeout, reorders and persists the combo, caches the results, and waits for
// all probe goroutines to finish before returning.
func RunComboSpeedTest(ctx context.Context, deps SpeedTestDeps, comboID string, onMeta func(total int), onResult func(ComboSpeedTestResult)) (*ComboSpeedTestSummary, int, error) {
	combo, ok := deps.Reg.GetComboByID(comboID)
	if !ok {
		return nil, http.StatusNotFound, fmt.Errorf("combo not found")
	}

	// Collect all models to probe — including disabled models.
	allModels := make([]string, 0, len(combo.Models)+len(combo.DisabledModels))
	allModels = append(allModels, combo.Models...)
	allModels = append(allModels, combo.DisabledModels...)
	if len(allModels) == 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("combo has no models to test")
	}
	if len(allModels) > speedTestMaxModels {
		return nil, http.StatusBadRequest, fmt.Errorf("combo has too many models to speed-test (max %d)", speedTestMaxModels)
	}

	// Resolve each model string to a probe input.
	inputs := make([]comboSpeedTestInput, 0, len(allModels))
	providers := deps.Reg.ListProviders()

	for _, m := range allModels {
		prefix, modelId, found := strings.Cut(m, "/")
		if !found {
			inputs = append(inputs, comboSpeedTestInput{fullId: m, modelId: m})
			continue
		}
		var provider *config.Provider
		for i := range providers {
			if providers[i].Prefix == prefix {
				provider = &providers[i]
				break
			}
		}
		if provider == nil {
			inputs = append(inputs, comboSpeedTestInput{fullId: m, modelId: modelId})
			continue
		}
		realModelId := modelId
		for _, md := range provider.Models {
			if md.ID == modelId || md.Alias == modelId {
				realModelId = md.ID
				break
			}
		}
		key := apibase.FirstActiveKey(provider)
		if key == nil {
			inputs = append(inputs, comboSpeedTestInput{fullId: m, provider: provider, modelId: realModelId})
			continue
		}
		inputs = append(inputs, comboSpeedTestInput{fullId: m, provider: provider, modelId: realModelId, key: key})
	}

	if onMeta != nil {
		onMeta(len(inputs))
	}

	probeCtx, cancel := context.WithTimeout(ctx, speedTestTotalMaxSec*time.Second)
	defer cancel()

	type resultWithIndex struct {
		idx    int
		result ComboSpeedTestResult
	}
	ch := make(chan resultWithIndex, len(inputs))

	var wg sync.WaitGroup
	sem := make(chan struct{}, speedTestMaxConcurrent)
	for i, in := range inputs {
		if in.provider == nil || in.key == nil {
			ch <- resultWithIndex{idx: i, result: ComboSpeedTestResult{
				FullId: in.fullId,
				Ok:     false,
				Error:  "no provider or no active key",
			}}
			continue
		}
		wg.Add(1)
		go func(idx int, input comboSpeedTestInput) {
			defer wg.Done()
			// 信号量等待响应取消，防止调用方取消后 goroutine 卡死。
			select {
			case sem <- struct{}{}:
			case <-probeCtx.Done():
				ch <- resultWithIndex{idx: idx, result: ComboSpeedTestResult{
					FullId:     input.fullId,
					ProviderId: input.provider.ID,
					Ok:         false,
					Error:      redactComboSecret(probeCtx.Err().Error(), input.key.Key),
				}}
				return
			}
			defer func() { <-sem }()
			// 单模型探测上下文受 speedTestMaxSec(30s) 与总预算 probeCtx(60s) 共同约束。
			modelCtx, modelCancel := context.WithTimeout(probeCtx, speedTestMaxSec*time.Second)
			defer modelCancel()
			chatURL := urlutil.BuildUpstreamURL(input.provider.BaseURL, "/v1/chat/completions")
			res := probeComboModelWithDeps(modelCtx, deps, input, chatURL)
			ch <- resultWithIndex{idx: idx, result: res}
		}(i, in)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	results := make([]ComboSpeedTestResult, len(inputs))
	for rwi := range ch {
		results[rwi.idx] = rwi.result
		if onResult != nil {
			onResult(rwi.result)
		}
	}

	okCount, failCount := 0, 0
	for _, res := range results {
		if res.Ok {
			okCount++
		} else {
			failCount++
		}
	}

	sort.SliceStable(results, func(i, j int) bool {
		ri, rj := results[i], results[j]
		if ri.Ok != rj.Ok {
			return ri.Ok
		}
		if !ri.Ok {
			return false
		}
		if ri.Score != rj.Score {
			return ri.Score > rj.Score
		}
		if ri.TokensPerSec != rj.TokensPerSec {
			return ri.TokensPerSec > rj.TokensPerSec
		}
		return ri.LatencyMs < rj.LatencyMs
	})

	// 若调用方已取消/超时，绝不写缓存或将未测完的正常模型误标禁用写回 config.yaml。
	if ctx.Err() != nil {
		return nil, http.StatusRequestTimeout, ctx.Err()
	}

	// 防 TOCTOU：写回前重新读取最新 Combo；若期间已被删除则中止且不污染缓存。
	latestCombo, ok := deps.Reg.GetComboByID(comboID)
	if !ok {
		return nil, http.StatusNotFound, fmt.Errorf("combo not found")
	}

	comboSpeedCache.mu.Lock()
	comboSpeedCache.results[comboID] = append([]ComboSpeedTestResult{}, results...)
	comboSpeedCache.mu.Unlock()

	latestEnabled := make(map[string]bool, len(latestCombo.Models))
	for _, m := range latestCombo.Models {
		latestEnabled[m] = true
	}
	latestDisabled := make(map[string]bool, len(latestCombo.DisabledModels))
	for _, m := range latestCombo.DisabledModels {
		latestDisabled[m] = true
	}
	seenTested := make(map[string]bool, len(results))

	newModels := make([]string, 0, len(latestCombo.Models))
	newDisabledModels := make([]string, 0, len(latestCombo.DisabledModels))
	for _, res := range results {
		seenTested[res.FullId] = true
		if !latestEnabled[res.FullId] && !latestDisabled[res.FullId] {
			continue
		}
		if !res.Ok {
			newDisabledModels = append(newDisabledModels, res.FullId)
		} else {
			newModels = append(newModels, res.FullId)
		}
	}
	// 保留测速期间并发新增的模型，避免覆盖丢失。
	for _, m := range latestCombo.Models {
		if !seenTested[m] {
			newModels = append(newModels, m)
		}
	}
	for _, m := range latestCombo.DisabledModels {
		if !seenTested[m] {
			newDisabledModels = append(newDisabledModels, m)
		}
	}

	deps.Reg.UpdateCombo(comboID, config.Combo{
		Name:           latestCombo.Name,
		Strategy:       latestCombo.Strategy,
		Models:         newModels,
		Disabled:       latestCombo.Disabled,
		DisabledModels: newDisabledModels,
	})
	summary := &ComboSpeedTestSummary{
		OK:          okCount,
		Fail:        failCount,
		Total:       len(results),
		Results:     results,
		NewOrder:    fullSortedOrder(results),
		NewModels:   newModels,
		NewDisabled: newDisabledModels,
	}
	if deps.SaveConfigAndReload != nil {
		cfg := deps.Reg.Config()
		if err := deps.SaveConfigAndReload(&cfg); err != nil {
			summary.Warning = fmt.Sprintf("speed test completed but failed to persist: %v", err)
			if deps.Logger != nil {
				deps.Logger.Error("SPEED-TEST %s | %s", latestCombo.Name, summary.Warning)
			}
			return summary, http.StatusOK, nil
		}
	}
	if deps.Logger != nil {
		deps.Logger.Info("SPEED-TEST %s | ok=%d fail=%d total=%d | saved %d models", latestCombo.Name, okCount, failCount, len(results), len(newModels))
	}
	return summary, http.StatusOK, nil
}

// Handler implements HTTP handlers for the combos API.
type Handler struct {
	d *apibase.Deps
}

// NewHandler creates a new combos Handler.
func NewHandler(d *apibase.Deps) *Handler {
	return &Handler{d: d}
}

// Register registers all combo routes on the given router.
func (h *Handler) Register(r chi.Router) {
	r.Get("/combos", h.listCombos)
	r.Post("/combos", h.createCombo)
	r.Put("/combos/{id}", h.updateCombo)
	r.Delete("/combos/{id}", h.deleteCombo)
	r.Post("/combos/cleanup", h.cleanupCombos)
	r.Post("/combos/{id}/speed-test", h.speedTestCombo)
	r.Get("/combos/{id}/speed-results", h.getComboSpeedResults)
}

// --- Combos ---

func (h *Handler) listCombos(w http.ResponseWriter, r *http.Request) {
	combos := h.d.Reg.ListCombos()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"combos": combos})
}

func (h *Handler) createCombo(w http.ResponseWriter, r *http.Request) {
	var c config.Combo
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if c.ID == "" {
		c.ID = apibase.GenerateID("combo")
	}
	for h.d.Reg.HasCombo(c.ID) {
		c.ID = apibase.GenerateID("combo")
	}
	h.d.Reg.AddCombo(c)
	cfg := h.d.Reg.Config()
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(c)
}

func (h *Handler) updateCombo(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var updates config.Combo
	if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if h.d.Reg.UpdateCombo(id, updates) {
		cfg := h.d.Reg.Config()
		if err := h.d.SaveConfigAndReload(&cfg); err != nil {
			apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
	} else {
		apibase.WriteAPIError(w, http.StatusNotFound, "combo not found")
	}
}

func (h *Handler) deleteCombo(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.d.Reg.DeleteCombo(id) {
		cfg := h.d.Reg.Config()
		if err := h.d.SaveConfigAndReload(&cfg); err != nil {
			apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
	} else {
		apibase.WriteAPIError(w, http.StatusNotFound, "combo not found")
	}
}

// cleanupCombos removes stale combo model references (deleted providers or
// models) and persists the result.
// POST /api/combos/cleanup
func (h *Handler) cleanupCombos(w http.ResponseWriter, r *http.Request) {
	removed := h.d.Reg.SweepStaleComboModels()
	cfg := h.d.Reg.Config()
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "removed": removed})
}

// speedTestCombo is an SSE-streaming handler that measures the output speed of every
// model in a combo concurrently, reorders the Models list from fastest to slowest
// (failures at the end), and persists the new order to config.yaml.
func (h *Handler) speedTestCombo(w http.ResponseWriter, r *http.Request) {
	comboID := chi.URLParam(r, "id")
	if _, ok := h.d.Reg.GetComboByID(comboID); !ok {
		apibase.WriteAPIError(w, http.StatusNotFound, "combo not found")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	started := false
	startSSE := func(total int) {
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		if metaJSON, err := json.Marshal(map[string]int{"total": total}); err == nil {
			fmt.Fprintf(w, "event: meta\ndata: %s\n\n", metaJSON)
			flusher.Flush()
		}
	}

	deps := SpeedTestDeps{
		Reg:                 h.d.Reg,
		Logger:              h.d.Logger,
		SaveConfigAndReload: h.d.SaveConfigAndReload,
		ManagementClient:    h.d.ManagementClient,
	}
	if h.d.ProxyHandler != nil {
		deps.TraceMgmtCall = h.d.ProxyHandler.TraceMgmtCall
	}

	summary, status, err := RunComboSpeedTest(r.Context(), deps, comboID, startSSE, func(res ComboSpeedTestResult) {
		if b, jErr := json.Marshal(res); jErr == nil {
			fmt.Fprintf(w, "event: model\ndata: %s\n\n", b)
			flusher.Flush()
		}
	})
	if err != nil {
		if !started {
			apibase.WriteAPIError(w, status, err.Error())
		}
		return
	}

	donePayload := map[string]any{
		"ok":          summary.OK,
		"fail":        summary.Fail,
		"total":       summary.Total,
		"results":     summary.Results,
		"newOrder":    summary.NewOrder,
		"newModels":   summary.NewModels,
		"newDisabled": summary.NewDisabled,
	}
	if summary.Warning != "" {
		donePayload["warning"] = summary.Warning
	}
	if doneJSON, jErr := json.Marshal(donePayload); jErr == nil {
		fmt.Fprintf(w, "event: done\ndata: %s\n\n", doneJSON)
		flusher.Flush()
	}
}

func (h *Handler) getComboSpeedResults(w http.ResponseWriter, r *http.Request) {
	comboID := chi.URLParam(r, "id")
	results := GetComboSpeedResults(comboID)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"results": results})
}

// fullSortedOrder returns the full sorted FullId list (enabled followed by
// disabled), preserving the speed-test ordering computed by speedTestCombo.
func fullSortedOrder(results []comboSpeedTestResult) []string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.FullId
	}
	return out
}

// redactComboSecret 将文本中的明文 API Key 替换为 ***，防止上游回显或网络错误泄露密钥。
func redactComboSecret(s, secret string) string {
	if s == "" || secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "***")
}

// probeComboModelWithDeps performs a single streaming probe against one model,
// measuring its output speed. Used by both Web UI SSE and Harness API.
func probeComboModelWithDeps(ctx context.Context, deps SpeedTestDeps, input comboSpeedTestInput, chatURL string) ComboSpeedTestResult {
	res := ComboSpeedTestResult{
		FullId:     input.fullId,
		ProviderId: input.provider.ID,
	}

	bodyMap := map[string]any{
		"model": input.modelId,
		"messages": []map[string]string{
			{"role": "user", "content": speedTestPrompt},
		},
		"max_tokens": speedTestMaxTokens,
		"stream":     true,
	}
	bodyBytes, _ := json.Marshal(bodyMap)
	if u, err := outbound.ValidateURL(chatURL); err != nil {
		res.Error = "blocked url: " + redactComboSecret(err.Error(), input.key.Key)
		return res
	} else if !input.provider.UseProxy {
		if err := (outbound.Policy{AllowPrivate: input.provider.PrivateNetworkAllowed()}).CheckHost(ctx, u.Hostname()); err != nil {
			res.Error = "blocked url: " + redactComboSecret(err.Error(), input.key.Key)
			return res
		}
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", chatURL, bytes.NewReader(bodyBytes))
	if err != nil {
		res.Error = redactComboSecret(err.Error(), input.key.Key)
		return res
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+input.key.Key)
	httpReq.Header.Set("Accept", "text/event-stream")
	customheaders.Apply(httpReq.Header, input.provider.UseCustomHeaders, input.provider.CustomHeaders)

	if deps.Logger != nil {
		deps.Logger.Debug("SPEED-TEST SEND %s/%s | url=%s", input.provider.Name, input.modelId, chatURL)
	}

	var client *http.Client
	if deps.ManagementClient != nil {
		client = deps.ManagementClient(*input.provider)
	}
	if client == nil {
		if !input.provider.UseProxy {
			// 直连默认走 outbound.Policy（IP 钉选 + 重定向校验），超时交由 modelCtx/probeCtx 驱动。
			client = (outbound.Policy{AllowPrivate: input.provider.PrivateNetworkAllowed()}).Client()
		} else {
			client = &http.Client{Timeout: speedTestTotalMaxSec * time.Second}
		}
	}
	traceID := "probe:combo:provider=" + input.provider.ID + ":model=" + input.modelId + ":key=" + input.key.ID

	t0 := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		errMsg := redactComboSecret(err.Error(), input.key.Key)
		if deps.Logger != nil {
			deps.Logger.Error("SPEED-TEST ERR %s/%s | %s", input.provider.Name, input.modelId, errMsg)
		}
		if deps.TraceMgmtCall != nil {
			deps.TraceMgmtCall(traceID, "probe", "probe", input.modelId, input.provider.Name, chatURL, httpReq.Header, bodyBytes, 0, nil, nil, errMsg, time.Since(t0).Milliseconds())
		}
		res.Error = errMsg
		res.LatencyMs = time.Since(t0).Milliseconds()
		return res
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 限制错误体读取上限为 4096 字节，防止异常上游触发 OOM。
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		// 先脱敏再截断，避免密钥刚好跨截断边界泄露前半段。
		errMsg := redactComboSecret(strings.TrimSpace(string(errBody)), input.key.Key)
		if len(errMsg) > 500 {
			errMsg = errMsg[:500]
		}
		if deps.Logger != nil {
			deps.Logger.Warn("SPEED-TEST %d %s/%s | body=%s", resp.StatusCode, input.provider.Name, input.modelId, util.TruncStr(errMsg, 200))
		}
		if deps.TraceMgmtCall != nil {
			deps.TraceMgmtCall(traceID, "probe", "probe", input.modelId, input.provider.Name, chatURL, httpReq.Header, bodyBytes, resp.StatusCode, resp.Header, nil, errMsg, time.Since(t0).Milliseconds())
		}
		res.Status = resp.StatusCode
		res.Error = errMsg
		res.LatencyMs = time.Since(t0).Milliseconds()
		return res
	}

	var ttftMs int64
	inputTokens := 0
	outputTokens := 0
	var contentChunks int
	var contentBuf strings.Builder
	buf := make([]byte, 32*1024)
	sb := sse.NewSSELineBuffer(0, 0)

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if ttftMs == 0 {
				ttftMs = time.Since(t0).Milliseconds()
				if deps.Logger != nil {
					deps.Logger.Debug("SPEED-TEST STREAM %s/%s | TTFT=%dms", input.provider.Name, input.modelId, ttftMs)
				}
			}
			lines, ferr := sb.Feed(buf[:n])
			if ferr != nil {
				res.Ok = false
				res.Status = resp.StatusCode
				res.Error = "upstream SSE exceeded line buffer budget: " + ferr.Error()
				res.LatencyMs = time.Since(t0).Milliseconds()
				resp.Body.Close()
				if deps.TraceMgmtCall != nil {
					deps.TraceMgmtCall(traceID, "probe", "probe", input.modelId, input.provider.Name, chatURL, httpReq.Header, bodyBytes, resp.StatusCode, resp.Header, nil, res.Error, time.Since(t0).Milliseconds())
				}
				return res
			}
			for _, payload := range sse.SSEDataPayloads(lines) {
				if in, out := util.ExtractTokens([]byte(payload)); in > 0 || out > 0 {
					inputTokens = in
					outputTokens = out
				}
				if text := extractContentFromSSE([]byte(payload)); text != "" {
					contentChunks++
					contentBuf.WriteString(text)
				}
			}
			// Early termination: enough content chunks or streamed long enough
			if contentChunks >= speedTestMinChunks || time.Since(t0).Seconds() > speedTestMaxSec {
				break
			}
		}
		if readErr != nil {
			for _, payload := range sse.SSEDataPayloads([]string{sb.Remaining()}) {
				if in, out := util.ExtractTokens([]byte(payload)); in > 0 || out > 0 {
					inputTokens = in
					outputTokens = out
				}
				if text := extractContentFromSSE([]byte(payload)); text != "" {
					contentChunks++
					contentBuf.WriteString(text)
				}
			}
			break
		}
	}
	resp.Body.Close()

	contentText := contentBuf.String()

	totalMs := time.Since(t0).Milliseconds()
	outputPhaseSec := float64(totalMs-ttftMs) / 1000.0
	var tokensPerSec float64
	if outputTokens == 0 && len(contentText) > 0 {
		outputTokens = len(contentText) / 4
		if outputTokens == 0 {
			outputTokens = 1
		}
	}
	if outputPhaseSec > 0 {
		tokensPerSec = float64(outputTokens) / outputPhaseSec
	}

	if deps.Logger != nil {
		deps.Logger.Info("SPEED-TEST %s/%s | OK | ttft=%dms out=%d | %.1f tok/s", input.provider.Name, input.modelId, ttftMs, outputTokens, tokensPerSec)
	}
	if deps.TraceMgmtCall != nil {
		deps.TraceMgmtCall(traceID, "probe", "probe", input.modelId, input.provider.Name, chatURL, httpReq.Header, bodyBytes, resp.StatusCode, resp.Header, nil, "", totalMs)
	}

	res.Ok = true
	res.Status = 200
	res.TTFTMs = ttftMs
	res.LatencyMs = totalMs
	res.InputTokens = inputTokens
	res.OutputTokens = outputTokens
	res.TokensPerSec = tokensPerSec
	res.Score = tokensPerSec / (1 + float64(ttftMs)/1500.0)
	return res
}

// extractContentFromSSE extracts the text content (both delta.content and
// delta.reasoning_content) from a single SSE data chunk JSON payload.
func extractContentFromSSE(body []byte) string {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return ""
	}
	choices, ok := resp["choices"].([]any)
	if !ok || len(choices) == 0 {
		return ""
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return ""
	}
	delta, ok := choice["delta"].(map[string]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	if c, ok := delta["content"].(string); ok {
		sb.WriteString(c)
	}
	if rc, ok := delta["reasoning_content"].(string); ok {
		sb.WriteString(rc)
	}
	return sb.String()
}
