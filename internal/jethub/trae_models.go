package jethub

// TRAE 远端模型目录（ref src/trae.ts parseTraeBatchModelList / trae-auth.ts fetchModels）。
//
// `POST {traeAgentHost}/api/ide/v1/batch_get_detail_param` 一次拉取全部 22 个
// function 的目录配置，解析时只消费白名单内 15 个可调用通道，过滤隐藏/停用/自定义/
// 非 chat_completion 条目，同时解析 `display_contact_config` 内的消耗倍率与活动折扣，
// 并将每个模型所属的真实通道写入 `traeModelChannels` 供 `traeAugment` 动态路由。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	traeCatalogSuccessTTL = 10 * time.Minute
	traeCatalogFailureTTL = 30 * time.Second
)

// traeBatchAllFunctions 是真实 CN IDE 请求 batch_get_detail_param 时发送的全量 22 个 function。
var traeBatchAllFunctions = []string{
	"ui_builder_v2", "solo_coder", "chat_v3", "solo_builder",
	"builder_v3", "builder", "chat", "inline_chat", "git_ai",
	"custom_agent_generation", "utils", "code_reviewer",
	"code_review_summary", "solo_agent", "solo_agent_remote",
	"solo_work_remote", "solo_agent_lite", "solo_work_lite",
	"solo_design_lite", "solo_design_remote", "multimodal",
	"system_diagnosis",
}

// traeCallableChannels 是经实测可调用的 15 个通道白名单（下标越小优先级越高，
// 对齐 ref trae-product.ts TRAE_CHANNELS）。不在白名单内的通道直接丢弃。
var traeCallableChannels = []string{
	"solo_agent",
	"solo_work_lite",
	"solo_agent_remote",
	"solo_work_remote",
	"solo_agent_lite",
	"solo_design_lite",
	"solo_design_remote",
	"solo_coder",
	"chat_v3",
	"builder_v3",
	"git_ai",
	"code_reviewer",
	"code_review_summary",
	"multimodal",
	"system_diagnosis",
}

type traeRemoteModel struct {
	ID                  string
	Name                string
	Channel             string
	ContextWindow       int
	MaxOutputTokens     int
	HasCreditsRate      bool
	CreditsRate         float64
	HasOriginalRate     bool
	OriginalCreditsRate float64
	HasReasoningOptions bool
	IsHidden            bool
	IsEnabled           bool
	IsCustomModel       bool
	Usage               string
}

// traeCatalogCache 保存远端模型目录与 model→channel 映射（进程级缓存）。
// 失败/空结果不覆盖已缓存模型，离线/兜底表不写入缓存。
var traeCatalogCache = struct {
	sync.RWMutex
	models   ModelTable
	channels map[string]string
	fetched  time.Time
	failed   bool
	inflight bool
}{
	channels: map[string]string{},
}

func init() {
	RegisterCatalogInvalidator("trae", InvalidateTraeCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	// ⚠️ channels 通道映射随目录同步保留：成功路径里 channels 与 models
	// 一起替换；刷新失败时旧映射继续为旧目录服务。
	RegisterCatalogRefresher("trae", func() {
		traeCatalogCache.Lock()
		traeCatalogCache.fetched = time.Time{}
		traeCatalogCache.failed = false
		traeCatalogCache.Unlock()
	})
}

// InvalidateTraeCatalogCache 清空 TRAE 远端模型目录缓存及通道映射。
func InvalidateTraeCatalogCache() {
	traeCatalogCache.Lock()
	traeCatalogCache.models = nil
	traeCatalogCache.channels = map[string]string{}
	traeCatalogCache.fetched = time.Time{}
	traeCatalogCache.failed = false
	traeCatalogCache.Unlock()
}

// traeChannelForModel 查询模型在远端目录中声明的真实通道名；未知返回空串。
func traeChannelForModel(modelID string) string {
	if modelID == "" {
		return ""
	}
	base := modelID
	if idx := strings.Index(base, "__"); idx >= 0 {
		base = base[:idx]
	}
	traeCatalogCache.RLock()
	ch := traeCatalogCache.channels[modelID]
	if ch == "" && base != modelID {
		ch = traeCatalogCache.channels[base]
	}
	traeCatalogCache.RUnlock()
	return ch
}

func traeChannelRank(ch string) int {
	for i, c := range traeCallableChannels {
		if c == ch {
			return i
		}
	}
	return -1
}

func traeReadBoolField(src map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		v, exists := src[k]
		if !exists || v == nil {
			continue
		}
		switch b := v.(type) {
		case bool:
			return b, true
		case float64:
			if b == 1 {
				return true, true
			}
			if b == 0 {
				return false, true
			}
		case string:
			switch strings.ToLower(strings.TrimSpace(b)) {
			case "true", "1":
				return true, true
			case "false", "0":
				return false, true
			}
		}
	}
	return false, false
}

func traeReadFloatField(src map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, exists := src[k]
		if !exists || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			return n, true
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

func traeReadDisplayContactConfig(entry map[string]any) map[string]any {
	raw := firstNonEmpty(traeJSONString(entry, "display_contact_config"), traeJSONString(entry, "DisplayContactConfig"))
	if raw == "" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil
	}
	return obj
}

// traeReadConsumptionRate 从 display_contact_config JSON 字符串解析消耗倍率。
// 注意 rate=0 是合法值（免费），必须用 bool 区分「0 倍」与「未提供」。
func traeReadConsumptionRate(cfg map[string]any) (float64, bool) {
	if cfg == nil {
		return 0, false
	}
	rateObj, _ := cfg["consumption_rate"].(map[string]any)
	if rateObj == nil {
		rateObj, _ = cfg["ConsumptionRate"].(map[string]any)
	}
	if rateObj == nil {
		return 0, false
	}
	if en, ok := traeReadBoolField(rateObj, "enable", "Enable"); ok && !en {
		return 0, false
	}
	data, _ := rateObj["data"].(map[string]any)
	if data == nil {
		data, _ = rateObj["Data"].(map[string]any)
	}
	if data == nil {
		return 0, false
	}
	val, ok := traeReadFloatField(data, "rate", "Rate")
	if !ok || val < 0 {
		return 0, false
	}
	return val, true
}

// traeReadActiveDiscount 从 display_contact_config 解析当前生效的活动折扣原价。
func traeReadActiveDiscount(cfg map[string]any, nowSec int64) (float64, bool) {
	if cfg == nil {
		return 0, false
	}
	disc, _ := cfg["activity_discount"].(map[string]any)
	if disc == nil {
		disc, _ = cfg["ActivityDiscount"].(map[string]any)
	}
	if disc == nil {
		return 0, false
	}
	if en, ok := traeReadBoolField(disc, "enable", "Enable"); ok && !en {
		return 0, false
	}
	data, _ := disc["data"].(map[string]any)
	if data == nil {
		data, _ = disc["Data"].(map[string]any)
	}
	if data == nil {
		return 0, false
	}
	cur, _ := data["current"].(map[string]any)
	if cur == nil {
		cur, _ = data["Current"].(map[string]any)
	}
	if cur == nil {
		return 0, false
	}
	typ := strings.ToLower(strings.TrimSpace(firstNonEmpty(traeJSONString(cur, "discount_type"), traeJSONString(cur, "discountType"))))
	if typ == "" || typ == "none" {
		return 0, false
	}
	before, ok := traeReadFloatField(cur, "before_consumption_rate", "beforeConsumptionRate")
	if !ok || before <= 0 {
		return 0, false
	}
	if after, ok := traeReadFloatField(cur, "consumption_rate", "consumptionRate"); ok && before <= after {
		return 0, false
	}
	// 若存在活动截止时间且已过期，则不视为生效折扣。
	for _, v := range data {
		sub, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if endAt, hasEnd := traeReadFloatField(sub, "end_at", "endAt"); hasEnd && endAt > 0 {
			if int64(endAt) <= nowSec {
				return 0, false
			}
			break
		}
	}
	return before, true
}

func traeHasReasoningOptions(entry map[string]any) bool {
	rc, _ := entry["reasoning_effort_config"].(map[string]any)
	if rc == nil {
		rc, _ = entry["ReasoningEffortConfig"].(map[string]any)
	}
	if rc == nil {
		return false
	}
	if st, ok := traeReadBoolField(rc, "support_thinking", "SupportThinking"); ok && !st {
		return false
	}
	opts, _ := rc["options"].([]any)
	if len(opts) == 0 {
		opts, _ = rc["Options"].([]any)
	}
	return len(opts) > 0
}

func traeReadContextWindow(entry map[string]any) int {
	cw, _ := entry["context_window_tokens"].(map[string]any)
	if cw == nil {
		cw, _ = entry["ContextWindowTokens"].(map[string]any)
	}
	if cw == nil {
		return 0
	}
	if v, ok := traeReadFloatField(cw, "dev", "Dev", "max", "Max"); ok && v > 0 {
		return int(v)
	}
	return 0
}

func traeReadMaxOutputTokens(entry map[string]any) int {
	list, _ := entry["model_detail_list"].([]any)
	if len(list) == 0 {
		list, _ = entry["ModelDetailList"].([]any)
	}
	var fallback int
	for _, item := range list {
		rec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		mt, has := traeReadFloatField(rec, "max_tokens", "MaxTokens")
		if !has || mt <= 0 {
			continue
		}
		if strings.HasSuffix(traeJSONString(rec, "model_name"), "__dev") {
			return int(mt)
		}
		if fallback == 0 {
			fallback = int(mt)
		}
	}
	return fallback
}

func parseTraeConfigEntry(entry map[string]any, channel string, nowSec int64) *traeRemoteModel {
	id := firstNonEmpty(traeJSONString(entry, "config_name"), traeJSONString(entry, "ConfigName"))
	if id == "" {
		return nil
	}
	display, _ := entry["display_config"].(map[string]any)
	if display == nil {
		display, _ = entry["DisplayConfig"].(map[string]any)
	}
	name := id
	isCustom := false
	if display != nil {
		if dn := firstNonEmpty(traeJSONString(display, "display_name"), traeJSONString(display, "DisplayName")); dn != "" {
			name = dn
		}
		if cm, ok := traeReadBoolField(display, "is_custom_model", "IsCustomModel"); ok {
			isCustom = cm
		}
	}
	isHidden, _ := traeReadBoolField(entry, "is_invisible_to_user", "IsInvisibleToUser")
	isEnabled := true
	if sw, ok := traeReadBoolField(entry, "config_switch", "ConfigSwitch"); ok {
		isEnabled = sw
	}
	usage := firstNonEmpty(traeJSONString(entry, "usage"), traeJSONString(entry, "Usage"))
	contactCfg := traeReadDisplayContactConfig(entry)
	rate, hasRate := traeReadConsumptionRate(contactCfg)
	origRate, hasOrig := traeReadActiveDiscount(contactCfg, nowSec)

	return &traeRemoteModel{
		ID:                  id,
		Name:                name,
		Channel:             channel,
		ContextWindow:       traeReadContextWindow(entry),
		MaxOutputTokens:     traeReadMaxOutputTokens(entry),
		HasCreditsRate:      hasRate,
		CreditsRate:         rate,
		HasOriginalRate:     hasOrig,
		OriginalCreditsRate: origRate,
		HasReasoningOptions: traeHasReasoningOptions(entry),
		IsHidden:            isHidden,
		IsEnabled:           isEnabled,
		IsCustomModel:       isCustom,
		Usage:               usage,
	}
}

// parseTraeBatchModelList 解析 batch_get_detail_param 响应（纯函数，便于单测）。
// 同步执行四项硬性过滤（白名单通道、chat_completion、config_switch!=false、
// !isHidden、!isCustomModel）与三步合并优先级。
func parseTraeBatchModelList(raw []byte, nowSec int64) []traeRemoteModel {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil
	}
	groups, _ := doc["function_configs"].([]any)
	if len(groups) == 0 {
		groups, _ = doc["FunctionConfigs"].([]any)
	}
	if len(groups) == 0 {
		return nil
	}

	var order []string
	byID := map[string]traeRemoteModel{}
	chosenRank := map[string]int{}

	for _, gItem := range groups {
		g, ok := gItem.(map[string]any)
		if !ok {
			continue
		}
		channel := firstNonEmpty(traeJSONString(g, "function"), traeJSONString(g, "Function"))
		rank := traeChannelRank(channel)
		if channel == "" || rank < 0 {
			continue
		}
		list, _ := g["config_info_list"].([]any)
		if len(list) == 0 {
			list, _ = g["ConfigInfoList"].([]any)
		}
		for _, item := range list {
			rec, ok := item.(map[string]any)
			if !ok {
				continue
			}
			m := parseTraeConfigEntry(rec, channel, nowSec)
			if m == nil {
				continue
			}
			if m.Usage != "" && m.Usage != "chat_completion" {
				continue
			}
			if !m.IsEnabled || m.IsHidden || m.IsCustomModel {
				continue
			}
			inc, exists := byID[m.ID]
			if !exists {
				order = append(order, m.ID)
				byID[m.ID] = *m
				chosenRank[m.ID] = rank
				continue
			}
			// 规则 1：空思考档位不得覆盖有思考档位。
			if inc.HasReasoningOptions && !m.HasReasoningOptions {
				continue
			}
			// 规则 2：两侧都有思考档位时按白名单通道优先级取靠前者。
			if inc.HasReasoningOptions && m.HasReasoningOptions {
				if rank >= chosenRank[m.ID] {
					continue
				}
			}
			// 规则 3：其余情形后覆盖前。
			byID[m.ID] = *m
			chosenRank[m.ID] = rank
		}
	}
	out := make([]traeRemoteModel, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

func formatTraeRate(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// traeModelDisplayName 组装 TRAE 模型展示名：`模型名 · x倍率` / `模型名 · 免费` / `模型名 · x原价→折后`。
func traeModelDisplayName(m traeRemoteModel) string {
	if !m.HasCreditsRate {
		return m.Name
	}
	cur := "免费"
	if m.CreditsRate > 0 {
		cur = "x" + formatTraeRate(m.CreditsRate)
	}
	if m.HasOriginalRate && m.OriginalCreditsRate > m.CreditsRate {
		return fmt.Sprintf("%s · x%s→%s", m.Name, formatTraeRate(m.OriginalCreditsRate), cur)
	}
	return fmt.Sprintf("%s · %s", m.Name, cur)
}

func traeModelsToTable(models []traeRemoteModel) (ModelTable, map[string]string) {
	table := make(ModelTable, 0, len(models))
	channels := make(map[string]string, len(models))
	for _, item := range models {
		channels[item.ID] = item.Channel
		var noteParts []string
		if item.ContextWindow > 0 {
			noteParts = append(noteParts, fmt.Sprintf("ctx %d", item.ContextWindow))
		}
		if item.MaxOutputTokens > 0 {
			noteParts = append(noteParts, fmt.Sprintf("max %d", item.MaxOutputTokens))
		}
		quotaType := "limited"
		if item.HasCreditsRate && item.CreditsRate == 0 {
			quotaType = "unlimited"
			noteParts = append(noteParts, "free")
		}
		table = append(table, config.ModelDef{
			ID:        item.ID,
			Alias:     traeModelDisplayName(item),
			QuotaType: quotaType,
			Note:      strings.Join(noteParts, "; "),
		})
	}
	return table, channels
}

func (m *Manager) traeFetchRemoteModels(ctx context.Context, cred *TraeCredential) (ModelTable, map[string]string, error) {
	reqBody, err := json.Marshal(map[string]any{
		"functions":                 traeBatchAllFunctions,
		"agent_type":                "",
		"current_config_info":       map[string]any{"config_name": "", "is_custom_model": false},
		"mode_type":                 0,
		"access_type":               0,
		"ab_force_vids":             "",
		"ab_autotest_advanced_mode": 0,
		"show_custom_model":         true,
	})
	if err != nil {
		return nil, nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, traeRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, traeAgentHost+traeBatchModelsPath, strReader(string(reqBody)))
	if err != nil {
		return nil, nil, err
	}
	for k, v := range traeSOLOHeaders(cred, false, 0) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("trae").Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("trae: 远端模型目录 HTTP %d", resp.StatusCode)
	}
	parsed := parseTraeBatchModelList(raw, time.Now().Unix())
	if len(parsed) == 0 {
		return nil, nil, fmt.Errorf("trae: 远端模型目录为空（HTTP %d）", resp.StatusCode)
	}
	table, channels := traeModelsToTable(parsed)
	return table, channels, nil
}

func (m *Manager) traeRemoteModels(ctx context.Context) ModelTable {
	traeCatalogCache.Lock()
	now := time.Now()
	if len(traeCatalogCache.models) > 0 && now.Sub(traeCatalogCache.fetched) < traeCatalogSuccessTTL {
		out := traeCatalogCache.models
		traeCatalogCache.Unlock()
		return out
	}
	if traeCatalogCache.failed && now.Sub(traeCatalogCache.fetched) < traeCatalogFailureTTL {
		traeCatalogCache.Unlock()
		return nil
	}
	if traeCatalogCache.inflight {
		traeCatalogCache.Unlock()
		return nil // 并发去重：后来者直接回落兜底表
	}
	var cred *TraeCredential
	for _, acc := range m.Accounts("trae") {
		if !acc.Enabled {
			continue
		}
		if c, err := m.traeCredentialFor(acc.ID); err == nil && c.AccessToken != "" {
			cred = c
			break
		}
	}
	if cred == nil {
		traeCatalogCache.Unlock()
		return nil // 无凭据不缓存兜底
	}
	traeCatalogCache.inflight = true
	traeCatalogCache.Unlock()

	table, channels, err := m.traeFetchRemoteModels(ctx, cred)

	traeCatalogCache.Lock()
	traeCatalogCache.inflight = false
	traeCatalogCache.fetched = time.Now()
	traeCatalogCache.failed = err != nil || len(table) == 0
	if err == nil && len(table) > 0 {
		traeCatalogCache.models = table
		traeCatalogCache.channels = channels
	}
	kept := traeCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	traeCatalogCache.Unlock()
	if err != nil && m.logger != nil {
		m.logger.Warn("[jethub] trae 远端模型目录拉取失败（回落兜底表）：%v", err)
	}
	if len(table) == 0 && len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return table
}

// TraeModelsFor 是 Product.ModelsFor 的 TRAE 动态目录来源：远端优先，离线回落 traeFallbackModels。
func TraeModelsFor(m *Manager) ModelTable {
	if m != nil {
		if remote := m.traeRemoteModels(context.Background()); len(remote) > 0 {
			return remote
		}
	}
	return traeFallbackModels()
}
