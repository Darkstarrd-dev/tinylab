package jethub

// QuWork 远端模型目录（ref qurwork.ts parseQurworkModels / isQurworkChatModel +
// qurwork-product.ts QURWORK_FALLBACK_MODELS v11）。
//
// ## 目录来源与合并纪律
//
//   - 活体列表：`GET {apiBase}/models`（Bearer llm_token）——⚠️ 远端**不下发任何
//     上下文字段**（实测只有 id / ability_tags）；
//   - 兜底表 = 官方 `qurvis-desktop-model-config` **v11** 的 qurwork 投影
//     （https://img1.rrzuji.cn/qurvis-package/latest/qurvis-desktop-model-config.json
//     是取数地，公开静态 CDN）。「窗口 / 输出上限 / 是否支持识图」在兜底表是
//     **唯一来源**：远端目录里出现、而兜底表没有的模型，contextWindow 必然缺失。
//   - ⚠️ 未知模型不得虚构窗口/输出上限（硬约定）；上游上新模型时必须同步兜底表
//     （issue #240：qwen4-max 远端有、本地缺 ⇒ 切换被 no context capacity 拦下）。
//
// ## 非聊天模型过滤
//
// ability_tags 含 image/video/audio/embedding 的一律剔除；id 含
// embedding/tts/image/seedream/seedance/wan/happyhorse/viduq 的剔除
// （网关混布非聊天模型，桥接路由只服务 chat）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	qurworkCatalogSuccessTTL  = 10 * time.Minute
	qurworkCatalogFailureTTL  = 30 * time.Second
	qurworkCatalogHTTPTimeout = 15 * time.Second
)

// qurworkModelEntry 目录条目（远端与兜底共用）。
type qurworkModelEntry struct {
	ID            string
	Name          string
	ContextWindow int // 0 = 未知（绝不编造）
	MaxTokens     int // 0 = 未知
	SupportsImage bool
	Efforts       []string
}

// qurworkCatalogCache 进程级远端目录缓存（与 loomy/deveco 同款新鲜度承载）。
var qurworkCatalogCache = struct {
	mu       sync.Mutex
	models   []qurworkModelEntry
	fetched  time.Time
	failed   bool
	inflight bool
}{}

func init() {
	RegisterCatalogInvalidator("qurwork", InvalidateQurworkCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("qurwork", func() {
		qurworkCatalogCache.mu.Lock()
		qurworkCatalogCache.fetched = time.Time{}
		qurworkCatalogCache.failed = false
		qurworkCatalogCache.mu.Unlock()
	})
}

// InvalidateQurworkCatalogCache 清空 QuWork 远端目录缓存（账号登录/变动用）。
func InvalidateQurworkCatalogCache() {
	qurworkCatalogCache.mu.Lock()
	defer qurworkCatalogCache.mu.Unlock()
	qurworkCatalogCache.models = nil
	qurworkCatalogCache.fetched = time.Time{}
	qurworkCatalogCache.failed = false
}

// qurworkFallbackModelOf 按 id 查兜底表（**大小写不敏感**——上游同款）。
func qurworkFallbackModelOf(id string) (qurworkModelEntry, bool) {
	needle := strings.ToLower(strings.TrimSpace(id))
	for _, model := range qurworkFallbackModels {
		if strings.ToLower(model.ID) == needle {
			return model, true
		}
	}
	return qurworkModelEntry{}, false
}

// qurworkFallbackModels 已知模型兜底表（官方 v11 的 qurwork 投影，
// updatedAt 2026-12-11）。⚠️ 刻意保留 v11 里 enabled:false 的条目
// （kimi-k2.7-code/glm-5.3/MiniMax-M2.5/kimi-k2.6/glm-5.2）：本表只服务
// 「远端目录不可用时的兜底」，远端目录（正常态）永远优先。
var qurworkFallbackModels = []qurworkModelEntry{
	{ID: "deepseek-flash", Name: "DeepSeek-V4.1-Flash", ContextWindow: 1_000_000, MaxTokens: 384_000, SupportsImage: true, Efforts: []string{"off", "low", "high", "max"}},
	{ID: "deepseek-v4-pro", Name: "DeepSeek-V4-Pro", ContextWindow: 1_000_000, MaxTokens: 384_000, Efforts: []string{"off", "low", "high", "max"}},
	{ID: "kimi-k2.7-code", Name: "Kimi-K2.7-Code", ContextWindow: 1_000_000, MaxTokens: 128_000},
	{ID: "kimi-k2.6", Name: "Kimi-K2.6", ContextWindow: 1_000_000, MaxTokens: 262_144, SupportsImage: true},
	{ID: "glm-5.2", Name: "GLM-5.2", ContextWindow: 1_000_000, MaxTokens: 128_000},
	{ID: "glm-5.4", Name: "GLM-5.4", ContextWindow: 1_000_000, MaxTokens: 128_000, SupportsImage: true},
	{ID: "glm-5.3-flash", Name: "GLM-5.3 Flash", ContextWindow: 1_000_000, MaxTokens: 128_000, SupportsImage: true},
	{ID: "qwen3.7-plus", Name: "Qwen3.7-Plus", ContextWindow: 1_000_000, MaxTokens: 128_000, SupportsImage: true},
	{ID: "qwen3.8-flash", Name: "Qwen3.8-Flash", ContextWindow: 1_000_000, MaxTokens: 128_000, SupportsImage: true},
	{ID: "qwen3.8-max", Name: "Qwen3.8-Max", ContextWindow: 1_000_000, MaxTokens: 128_000},
	// ⚠️ qwen4-max / MiniMax-M4 是 v11 新增（issue #240 同类隐患：远端有、
	// 本表曾缺 ⇒ 切换被 no context capacity 拦下）。
	{ID: "qwen4-max", Name: "Qwen4-Max", ContextWindow: 1_000_000, MaxTokens: 128_000},
	{ID: "MiniMax-M2.5", Name: "MiniMax-M2.5", ContextWindow: 1_000_000, MaxTokens: 32_768},
	{ID: "MiniMax-M4", Name: "MiniMax-M4", ContextWindow: 1_000_000, MaxTokens: 32_768, SupportsImage: true},
}

// qurworkNonChatIDPatterns 非聊天模型 id 子串（剔除用）。
var qurworkNonChatIDPatterns = []string{
	"embedding", "tts", "image", "seedream", "seedance", "wan", "happyhorse", "viduq",
}

// isQurworkChatModel 聊天模型判据（ability_tags 与 id 子串双重过滤）。
func isQurworkChatModel(record map[string]any) bool {
	id, _ := record["id"].(string)
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if tags, ok := record["ability_tags"].([]any); ok {
		for _, tag := range tags {
			s, ok := tag.(string)
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "image", "video", "audio", "embedding":
				return false
			}
		}
	}
	lowerID := strings.ToLower(id)
	for _, needle := range qurworkNonChatIDPatterns {
		if strings.Contains(lowerID, needle) {
			return false
		}
	}
	return true
}

// parseQurworkModels 解析 GET /models 响应体（data[] → 聊天模型 → 兜底合并）。
func parseQurworkModels(body map[string]any) []qurworkModelEntry {
	dataRaw, ok := body["data"].([]any)
	if !ok {
		return nil
	}
	var out []qurworkModelEntry
	seen := map[string]bool{}
	for _, item := range dataRaw {
		record, ok := item.(map[string]any)
		if !ok || !isQurworkChatModel(record) {
			continue
		}
		id, _ := record["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		fallback, hasFallback := qurworkFallbackModelOf(id)
		entry := qurworkModelEntry{ID: id}
		// name：远端优先，缺省用兜底表展示名，再缺省用 id（不编造）。
		if name, ok := record["name"].(string); ok && strings.TrimSpace(name) != "" {
			entry.Name = strings.TrimSpace(name)
		} else if hasFallback {
			entry.Name = fallback.Name
		} else {
			entry.Name = id
		}
		// 窗口/输出：远端优先（实测远端不下发），缺省用兜底表，再缺省 0（未知）。
		entry.ContextWindow = qurworkPositiveInt(record["context_length"])
		if entry.ContextWindow == 0 {
			entry.ContextWindow = qurworkPositiveInt(record["context_window"])
		}
		if entry.ContextWindow == 0 && hasFallback {
			entry.ContextWindow = fallback.ContextWindow
		}
		entry.MaxTokens = qurworkPositiveInt(record["max_tokens"])
		if entry.MaxTokens == 0 && hasFallback {
			entry.MaxTokens = fallback.MaxTokens
		}
		// 识图：远端 modalities.input 优先；缺省用兜底表。
		if modalities, ok := record["modalities"].(map[string]any); ok {
			if inputs, ok := modalities["input"].([]any); ok {
				supports := false
				for _, input := range inputs {
					if s, ok := input.(string); ok && strings.EqualFold(strings.TrimSpace(s), "image") {
						supports = true
						break
					}
				}
				entry.SupportsImage = supports
			} else if hasFallback {
				entry.SupportsImage = fallback.SupportsImage
			}
		} else if hasFallback {
			entry.SupportsImage = fallback.SupportsImage
		}
		if hasFallback {
			entry.Efforts = fallback.Efforts
		}
		out = append(out, entry)
	}
	return out
}

// qurworkPositiveInt 正整数（float64/int/int64 都认；其它 0 = 未知）。
func qurworkPositiveInt(v any) int {
	switch x := v.(type) {
	case float64:
		if x > 0 && x == float64(int64(x)) {
			return int(x)
		}
	case int:
		if x > 0 {
			return x
		}
	case int64:
		if x > 0 {
			return int(x)
		}
	}
	return 0
}

// qurworkRemoteModels 拉取远端目录（带缓存与并发去重；无账号不打公网）。
func (m *Manager) qurworkRemoteModels(ctx context.Context) []qurworkModelEntry {
	qurworkCatalogCache.mu.Lock()
	now := time.Now()
	if len(qurworkCatalogCache.models) > 0 && now.Sub(qurworkCatalogCache.fetched) < qurworkCatalogSuccessTTL {
		models := qurworkCatalogCache.models
		qurworkCatalogCache.mu.Unlock()
		return models
	}
	if qurworkCatalogCache.failed && now.Sub(qurworkCatalogCache.fetched) < qurworkCatalogFailureTTL {
		qurworkCatalogCache.mu.Unlock()
		return nil
	}
	if qurworkCatalogCache.inflight {
		qurworkCatalogCache.mu.Unlock()
		return nil // 并发去重：等待者直接回落兜底表，不排队
	}
	// /models 需要任一可用账号的 llm_token（无账号不打公网）。
	var cred *QurworkCredential
	for _, acc := range m.Accounts("qurwork") {
		if !acc.Enabled {
			continue
		}
		if c, err := m.qurworkCredentialFor(acc.ID); err == nil && strings.TrimSpace(c.LLMToken) != "" {
			cred = c
			break
		}
	}
	if cred == nil {
		qurworkCatalogCache.mu.Unlock()
		return nil
	}
	qurworkCatalogCache.inflight = true
	qurworkCatalogCache.mu.Unlock()

	models, err := m.qurworkFetchModels(ctx, cred)

	qurworkCatalogCache.mu.Lock()
	qurworkCatalogCache.inflight = false
	qurworkCatalogCache.fetched = time.Now()
	qurworkCatalogCache.failed = err != nil || len(models) == 0
	if err == nil && len(models) > 0 {
		qurworkCatalogCache.models = models
	}
	kept := qurworkCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	qurworkCatalogCache.mu.Unlock()
	if err != nil || len(models) == 0 {
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		if m.logger != nil {
			m.logger.Warn("[jethub] qurwork 远端模型目录拉取失败（回落兜底表）：%v", err)
		}
		return nil
	}
	return models
}

// qurworkFetchModels 拉取并解析一次目录。
func (m *Manager) qurworkFetchModels(ctx context.Context, cred *QurworkCredential) ([]qurworkModelEntry, error) {
	tctx, cancel := context.WithTimeout(ctx, qurworkCatalogHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, qurworkModelsURL(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.LLMToken)
	resp, err := m.httpClient("qurwork").Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("qurwork: models HTTP %d: %s", resp.StatusCode, devecoSnippet(strings.TrimSpace(string(raw)), 160))
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("qurwork: models 响应不是 JSON")
	}
	models := parseQurworkModels(payload)
	if len(models) == 0 {
		return nil, fmt.Errorf("qurwork: 模型目录为空")
	}
	return models, nil
}

// QurworkModelsFor 是 Product.ModelsFor 的 QuWork 动态目录来源：远端优先，
// 离线/无账号回落兜底表。
func QurworkModelsFor(m *Manager) ModelTable {
	if m != nil {
		if models := m.qurworkRemoteModels(context.Background()); len(models) > 0 {
			return qurworkModelTable(models)
		}
	}
	return qurworkModelTable(qurworkFallbackModels)
}

// qurworkModelTable 把目录条目转成桥接模型表：ID = 模型 id；Alias = 展示名
// （远端缺省用兜底表展示名）；Note = "ctx N"（未知就不给，绝不编数字）。
// 无倍率信息 ⇒ 不编造倍率。
func qurworkModelTable(models []qurworkModelEntry) ModelTable {
	out := make(ModelTable, 0, len(models))
	for _, e := range models {
		note := ""
		if e.ContextWindow > 0 {
			note = fmt.Sprintf("ctx %d", e.ContextWindow)
		}
		alias := e.Name
		if alias == "" {
			alias = e.ID
		}
		out = append(out, config.ModelDef{
			ID:        e.ID,
			Alias:     alias,
			Note:      note,
			QuotaType: "limited",
		})
	}
	return out
}
