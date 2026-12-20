package jethub

// DevEco 远端模型目录（ref deveco.ts parseDevecoCatalog / devecoExposedModels
// + deveco-product.ts DEVECO_FALLBACK_MODELS）。
//
// 目录形状（实测）：`{body:{version, inner_models:[{model_configs:[…],
// task_default_model_map:{blacklist}}], outer_models:[]}}`。
//
// ⚠️ 兜底表只承接「远端目录不可用且无缓存」的冷启动；运行期一律采信远端目录
// （目录**会变**：二手材料快照与 2026-12-12 实测已不同）。兜底表数字逐条照抄
// 实测目录（contextWindow 是压缩阈值分母，不编造、不取整）。
//
// 暴露列表 = 目录全部模型 − blacklist。blacklist 是「UI 暴露名单/合规名单」，
// **不是权限闸**（名单里的模型直调仍能成功）——本端只做官方 CLI 同款的展示
// 过滤，不越名单取能力。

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
	// 目录缓存：成功 10min / 失败 30s（与 loomy/raccoon 同档）。
	devecoCatalogSuccessTTL  = 10 * time.Minute
	devecoCatalogFailureTTL  = 30 * time.Second
	devecoCatalogHTTPTimeout = 15 * time.Second
)

// devecoCatalogModel 目录里的一份模型配置（三态纪律：指针 nil = 目录**没声明**，
// 不是「不支持」；尤其 InputModalities：省略 = 未知，绝不编数字/编模态）。
type devecoCatalogModel struct {
	ID              string   // 上游 model_id（唯一可信的模型 id）
	ContextWindow   int      // context_window；0 = 没给
	MaxOutputTokens int      // output（单次输出上限，不是上下文窗口）；0 = 没给
	Thinking        *bool    // thinking_mode: on/configurable ⇒ true，off/none ⇒ false
	ToolCalls       *bool    // tool_call_mode: tool_calls ⇒ true，none ⇒ false
	InputModalities []string // input_modalities；nil = 未知
}

// devecoCatalog 解析后的模型目录。
type devecoCatalog struct {
	Models    []devecoCatalogModel // 全部模型（含 blacklist 命中的）
	Blacklist []string             // task_default_model_map.blacklist
}

// devecoCatalogCache 进程级远端目录缓存（与 loomy 同款成功/失败新鲜度承载）。
var devecoCatalogCache = struct {
	mu       sync.Mutex
	models   []devecoCatalogModel
	fetched  time.Time
	failed   bool
	inflight bool
}{}

func init() {
	RegisterCatalogInvalidator("deveco", InvalidateDevecoCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("deveco", func() {
		devecoCatalogCache.mu.Lock()
		devecoCatalogCache.fetched = time.Time{}
		devecoCatalogCache.failed = false
		devecoCatalogCache.mu.Unlock()
	})
}

// InvalidateDevecoCatalogCache 清空 DevEco 远端目录缓存（账号登录/变动用）。
func InvalidateDevecoCatalogCache() {
	devecoCatalogCache.mu.Lock()
	defer devecoCatalogCache.mu.Unlock()
	devecoCatalogCache.models = nil
	devecoCatalogCache.fetched = time.Time{}
	devecoCatalogCache.failed = false
}

// devecoExposedModels 暴露列表 = 全部模型 − blacklist（精确匹配，不做大小写归一）。
func devecoExposedModels(catalog *devecoCatalog) []devecoCatalogModel {
	if catalog == nil {
		return nil
	}
	blacklisted := map[string]bool{}
	for _, id := range catalog.Blacklist {
		blacklisted[id] = true
	}
	var out []devecoCatalogModel
	for _, model := range catalog.Models {
		if !blacklisted[model.ID] {
			out = append(out, model)
		}
	}
	return out
}

// devecoModelByID 在暴露列表里精确查找模型（大小写敏感：上游 model id 是
// 大小写敏感的精确串）。
func devecoModelByID(catalog *devecoCatalog, id string) (devecoCatalogModel, bool) {
	for _, model := range devecoExposedModels(catalog) {
		if model.ID == id {
			return model, true
		}
	}
	return devecoCatalogModel{}, false
}

// devecoSupportsImage 模型是否声明支持图片输入（三态：未知 ⇒ false，宁严勿松
// ——非多模态模型带图会被上游**整条请求**拒掉）。
func devecoSupportsImage(model devecoCatalogModel) bool {
	for _, modality := range model.InputModalities {
		if strings.EqualFold(modality, "image") {
			return true
		}
	}
	return false
}

// devecoRemoteModels 拉取远端目录（带缓存与并发去重；无账号不打公网）。
func (m *Manager) devecoRemoteModels(ctx context.Context) []devecoCatalogModel {
	devecoCatalogCache.mu.Lock()
	now := time.Now()
	if len(devecoCatalogCache.models) > 0 && now.Sub(devecoCatalogCache.fetched) < devecoCatalogSuccessTTL {
		models := devecoCatalogCache.models
		devecoCatalogCache.mu.Unlock()
		return models
	}
	if devecoCatalogCache.failed && now.Sub(devecoCatalogCache.fetched) < devecoCatalogFailureTTL {
		devecoCatalogCache.mu.Unlock()
		return nil
	}
	if devecoCatalogCache.inflight {
		devecoCatalogCache.mu.Unlock()
		return nil // 并发去重：等待者直接回落兜底表，不排队
	}
	// 目录请求需要任一可用账号的 access_token（无账号不打公网）。
	var cred *DevecoCredential
	for _, acc := range m.Accounts("deveco") {
		if !acc.Enabled {
			continue
		}
		if c, err := m.devecoCredentialFor(acc.ID); err == nil && strings.TrimSpace(c.AccessToken) != "" {
			cred = c
			break
		}
	}
	if cred == nil {
		devecoCatalogCache.mu.Unlock()
		return nil
	}
	devecoCatalogCache.inflight = true
	devecoCatalogCache.mu.Unlock()

	catalog, err := m.devecoFetchCatalog(ctx, cred)

	models := devecoExposedModels(catalog)
	devecoCatalogCache.mu.Lock()
	devecoCatalogCache.inflight = false
	devecoCatalogCache.fetched = time.Now()
	devecoCatalogCache.failed = err != nil || len(models) == 0
	if err == nil && len(models) > 0 {
		devecoCatalogCache.models = models
	}
	kept := devecoCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	devecoCatalogCache.mu.Unlock()
	if err != nil || len(models) == 0 {
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		if m.logger != nil {
			m.logger.Warn("[jethub] deveco 远端模型目录拉取失败（回落兜底表）：%v", err)
		}
		return nil
	}
	return models
}

// devecoFetchCatalog 拉取并解析一次目录。
func (m *Manager) devecoFetchCatalog(ctx context.Context, cred *DevecoCredential) (*devecoCatalog, error) {
	tctx, cancel := context.WithTimeout(ctx, devecoCatalogHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, devecoModelConfigURL(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range devecoAuthHeaders(cred) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("deveco").Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("deveco: 目录拉取 HTTP %d: %s", resp.StatusCode, devecoSnippet(strings.TrimSpace(string(raw)), 160))
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("deveco: 目录响应不是 JSON")
	}
	return parseDevecoCatalog(payload)
}

// parseDevecoCatalog 解析目录 envelope。只认**结构**：body.inner_models 是数组
// 即可解析，不看 code/success（业务失败形态交给错误归一，这里不重复判）；
// 整个 envelope 不合法时返回 nil（调用方回退兜底表）。
func parseDevecoCatalog(payload map[string]any) (*devecoCatalog, error) {
	body, ok := payload["body"].(map[string]any)
	if !ok {
		return nil, nil
	}
	innerModels, ok := body["inner_models"].([]any)
	if !ok {
		return nil, nil
	}
	catalog := &devecoCatalog{}
	seen := map[string]bool{}
	for _, groupRaw := range innerModels {
		group, ok := groupRaw.(map[string]any)
		if !ok {
			continue
		}
		if configs, ok := group["model_configs"].([]any); ok {
			for _, configRaw := range configs {
				model := parseDevecoCatalogModel(configRaw)
				if model == nil || seen[model.ID] {
					continue
				}
				seen[model.ID] = true
				catalog.Models = append(catalog.Models, *model)
			}
		}
		if taskMap, ok := group["task_default_model_map"].(map[string]any); ok {
			for _, id := range parseDevecoBlacklist(taskMap) {
				duplicate := false
				for _, existing := range catalog.Blacklist {
					if existing == id {
						duplicate = true
						break
					}
				}
				if !duplicate {
					catalog.Blacklist = append(catalog.Blacklist, id)
				}
			}
		}
	}
	return catalog, nil
}

// parseDevecoCatalogModel 解析单条 model_configs；缺 model_id 时丢弃该条。
func parseDevecoCatalogModel(raw any) *devecoCatalogModel {
	record, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	id := devecoTrimmedString(record["model_id"])
	if id == "" {
		return nil
	}
	model := &devecoCatalogModel{ID: id}
	model.ContextWindow = devecoPositiveInt(record["context_window"])
	model.MaxOutputTokens = devecoPositiveInt(record["output"])
	model.Thinking = parseDevecoThinkingMode(record["thinking_mode"])
	model.ToolCalls = parseDevecoToolCallMode(record["tool_call_mode"])
	if mods, ok := record["input_modalities"].([]any); ok {
		for _, item := range mods {
			if s, ok := item.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					model.InputModalities = append(model.InputModalities, s)
				}
			}
		}
	}
	return model
}

// devecoPositiveInt 只接受**正整数**（float64/int/int64 形态都认；0/负数/小数
// 一律视为「没有」——三态纪律：目录没给就不给，绝不编数字）。
func devecoPositiveInt(v any) int {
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

// parseDevecoThinkingMode thinking_mode → 三态（新枚举值如实记「未知」，不猜成否定）。
func parseDevecoThinkingMode(v any) *bool {
	mode := strings.ToLower(devecoTrimmedString(v))
	if mode == "" {
		return nil
	}
	t := func(b bool) *bool { return &b }
	switch mode {
	case "on", "configurable":
		return t(true)
	case "off", "none":
		return t(false)
	}
	return nil
}

// parseDevecoToolCallMode tool_call_mode → 三态。
func parseDevecoToolCallMode(v any) *bool {
	mode := strings.ToLower(devecoTrimmedString(v))
	if mode == "" {
		return nil
	}
	t := func(b bool) *bool { return &b }
	switch mode {
	case "tool_calls":
		return t(true)
	case "none":
		return t(false)
	}
	return nil
}

// parseDevecoBlacklist 解析 task_default_model_map.blacklist（逗号分隔字符串；
// 防御性兼容数组形态）。
func parseDevecoBlacklist(taskMap map[string]any) []string {
	switch v := taskMap["blacklist"].(type) {
	case string:
		var out []string
		for _, item := range strings.Split(v, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	}
	return nil
}

// devecoFallbackModelTable 兜底模型表（2026-12-12 本机实测目录的暴露列表，
// 目录版本 19）。⚠️ 只用于冷启动占位；数字逐条照抄实测，不四舍五入。
func devecoFallbackModelTable() ModelTable {
	return ModelTable{
		// 上下文 1 048 576、输出 131 072、thinking_mode on；声明
		// input_modalities: [text,image,video]（data URL 图片实测能收）。
		{ID: "DeepSeek-V4.1-Flash-1017", Note: "ctx 1048576", QuotaType: "limited"},
		// 上下文 170 000、输出 32 000、thinking_mode on；纯文本模型（带图会被
		// 上游 BadRequest 整条拒掉）。
		{ID: "GLM-5.3", Note: "ctx 170000", QuotaType: "limited"},
	}
}

// devecoFallbackCatalog 冷启动兜底目录（无远端且无缓存时用）。
func devecoFallbackCatalog() *devecoCatalog {
	return &devecoCatalog{
		Models: []devecoCatalogModel{
			{ID: "DeepSeek-V4.1-Flash-1017", ContextWindow: 1048576, MaxOutputTokens: 131072, Thinking: new(true), InputModalities: []string{"text", "image", "video"}},
			{ID: "GLM-5.3", ContextWindow: 170000, MaxOutputTokens: 32000, Thinking: new(true)},
		},
	}
}

// DevecoModelsFor 是 Product.ModelsFor 的 DevEco 动态目录来源：远端优先，
// 离线/无账号回落兜底表（SyncKeys 与 /models API 共用这一份）。
func DevecoModelsFor(m *Manager) ModelTable {
	if m != nil {
		if models := m.devecoRemoteModels(context.Background()); len(models) > 0 {
			return devecoModelTable(models)
		}
	}
	return devecoFallbackModelTable()
}

// devecoModelTable 把目录条目转成桥接模型表：ID = 上游 model_id；Note =
// "ctx N"（目录没给就不给，绝不编数字）；无倍率信息 ⇒ 不编造倍率。
func devecoModelTable(models []devecoCatalogModel) ModelTable {
	out := make(ModelTable, 0, len(models))
	for _, e := range models {
		note := ""
		if e.ContextWindow > 0 {
			note = fmt.Sprintf("ctx %d", e.ContextWindow)
		}
		out = append(out, config.ModelDef{
			ID:        e.ID,
			Note:      note,
			QuotaType: "limited",
		})
	}
	return out
}
