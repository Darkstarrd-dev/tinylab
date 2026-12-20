package jethub

// Buddy / WorkBuddy 远端动态模型目录（对齐 ref src/buddy-oauth.ts fetchModels 与
// src/buddy.ts parseModelsFromConfig / parsePromotions / displayNameFor）：
//   1. 第一优先：GET {endpoint}/console/enterprises/personal/models（个人企业作用域模型表）
//      并与 GET {endpoint}/v3/config 合并并集（同 id 以 scoped 为准，并从 /v3/config
//      补充促销折扣率 discountedCreditsRate 与独有变体如 hy4-preview-f）；
//   2. 回退：scoped 不可用时直接使用 GET {endpoint}/v3/config；
//   3. 离线/无凭据/冷却/并发在途：回落既有静态兜底表 buddyFallbackModels(provider)（绝不把兜底写进缓存）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	buddyCatalogSuccessTTL  = 10 * time.Minute
	buddyCatalogFailureTTL  = 30 * time.Second
	buddyCatalogHTTPTimeout = 15 * time.Second
)

type buddyCatalogState struct {
	mu       sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}

var buddyCatalogCaches = map[string]*buddyCatalogState{
	"buddy":     {},
	"workbuddy": {},
}

var (
	buddyRatePrefixedRe = regexp.MustCompile(`(?i)^x(\d+(?:\.\d+)?)\b`)
	buddyRateSuffixedRe = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)x\b`)
	buddyHHMMRe         = regexp.MustCompile(`^(\d{1,2}):(\d{2})$`)
)

func init() {
	RegisterCatalogInvalidator("buddy", func() { InvalidateBuddyCatalogCacheFor("buddy") })
	RegisterCatalogInvalidator("workbuddy", func() { InvalidateBuddyCatalogCacheFor("workbuddy") })
	RegisterCatalogRefresher("buddy", func() { softRefreshBuddyCatalogFor("buddy") })
	RegisterCatalogRefresher("workbuddy", func() { softRefreshBuddyCatalogFor("workbuddy") })
}

// softRefreshBuddyCatalogFor 标记指定产品的目录需要重取但**保留既有目录**
// （ref badd46fa：刷新失败不清空——取到才替换，取不到旧目录继续服役）。
func softRefreshBuddyCatalogFor(provider string) {
	if st := buddyCatalogCaches[provider]; st != nil {
		st.mu.Lock()
		st.fetched = time.Time{}
		st.failed = false
		st.mu.Unlock()
	}
}

// InvalidateBuddyCatalogCache 清空 buddy 与 workbuddy 两个产品的远端模型目录缓存。
func InvalidateBuddyCatalogCache() {
	InvalidateBuddyCatalogCacheFor("")
}

// InvalidateBuddyCatalogCacheFor 清空指定 buddy-family provider 的远端目录缓存；空串清空全部。
func InvalidateBuddyCatalogCacheFor(provider string) {
	if provider != "" {
		if st := buddyCatalogCaches[provider]; st != nil {
			st.mu.Lock()
			st.models = nil
			st.fetched = time.Time{}
			st.failed = false
			st.mu.Unlock()
		}
		return
	}
	for _, st := range buddyCatalogCaches {
		st.mu.Lock()
		st.models = nil
		st.fetched = time.Time{}
		st.failed = false
		st.mu.Unlock()
	}
}

// buddyRemoteModel 表示从 /console/enterprises/personal/models 或 /v3/config 解析出的单条模型。
type buddyRemoteModel struct {
	ID                    string
	Name                  string
	ContextWindow         int
	MaxOutputTokens       int
	CreditsRate           string
	DiscountedCreditsRate string
}

// buddyNormalizeRate 将 "x0.29" / "x0.03 credits" / "0.50x" 归一化为 "x<num>"；无法解析返回 ""。
func buddyNormalizeRate(raw any) string {
	s, ok := raw.(string)
	if !ok {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return ""
	}
	head := fields[0]
	if m := buddyRatePrefixedRe.FindStringSubmatch(head); len(m) == 2 {
		return "x" + m[1]
	}
	if m := buddyRateSuffixedRe.FindStringSubmatch(head); len(m) == 2 {
		return "x" + m[1]
	}
	return ""
}

func buddyParseHHMM(raw any, allowEndOfDay bool) (int, bool) {
	s, ok := raw.(string)
	if !ok {
		return 0, false
	}
	m := buddyHHMMRe.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) != 3 {
		return 0, false
	}
	h, errH := strconv.Atoi(m[1])
	min, errM := strconv.Atoi(m[2])
	if errH != nil || errM != nil || min >= 60 || h > 24 {
		return 0, false
	}
	if h == 24 {
		if allowEndOfDay && min == 0 {
			return 24 * 60, true
		}
		return 0, false
	}
	return h*60 + min, true
}

// buddyZonedMinutes 获取指定时区下的当日分钟数（默认 Asia/Shanghai，无法加载时区时回退 UTC+8）。
func buddyZonedMinutes(now time.Time, tz any) int {
	zone := "Asia/Shanghai"
	if s, ok := tz.(string); ok && strings.TrimSpace(s) != "" {
		zone = strings.TrimSpace(s)
	}
	if loc, err := time.LoadLocation(zone); err == nil {
		lt := now.In(loc)
		return lt.Hour()*60 + lt.Minute()
	}
	// Windows 无 tzdata 时按 Asia/Shanghai UTC+8 算术平移。
	lt := now.UTC().Add(8 * time.Hour)
	return lt.Hour()*60 + lt.Minute()
}

func buddyPromotionHasTimeWindow(schedule map[string]any) bool {
	if schedule == nil {
		return false
	}
	if daily, ok := schedule["daily"].([]any); ok && len(daily) > 0 {
		return true
	}
	if _, ok := schedule["validFrom"]; ok && schedule["validFrom"] != nil {
		return true
	}
	if _, ok := schedule["validUntil"]; ok && schedule["validUntil"] != nil {
		return true
	}
	return false
}

func buddyPromotionActiveNow(item map[string]any, now time.Time) bool {
	schedule, ok := item["schedule"].(map[string]any)
	if !ok || schedule == nil {
		return true
	}
	nowMs := now.UnixMilli()
	if fromStr, ok := schedule["validFrom"].(string); ok && fromStr != "" {
		if ms := parseISOTime(fromStr); ms > 0 && nowMs < ms {
			return false
		}
	}
	if untilStr, ok := schedule["validUntil"].(string); ok && untilStr != "" {
		if ms := parseISOTime(untilStr); ms > 0 && nowMs >= ms {
			return false
		}
	}
	daily, ok := schedule["daily"].([]any)
	if !ok || len(daily) == 0 {
		return true
	}
	minutes := buddyZonedMinutes(now, schedule["timezone"])
	for _, slotRaw := range daily {
		slot, ok := slotRaw.(map[string]any)
		if !ok || slot == nil {
			continue
		}
		start, okS := buddyParseHHMM(slot["start"], false)
		end, okE := buddyParseHHMM(slot["end"], true)
		if !okS || !okE {
			continue
		}
		if start <= end {
			if minutes >= start && minutes < end {
				return true
			}
		} else {
			if minutes >= start || minutes < end {
				return true
			}
		}
	}
	return false
}

// buddyParsePromotions 从 data.modelPromotions[] 提取当前生效的模型 id → 促销倍率映射。
func buddyParsePromotions(record map[string]any, now time.Time) map[string]string {
	out := map[string]string{}
	if record == nil {
		return out
	}
	rawPromos, ok := record["modelPromotions"].([]any)
	if !ok || len(rawPromos) == 0 {
		return out
	}
	type promoItem struct {
		priority float64
		m        map[string]any
	}
	var sorted []promoItem
	for _, item := range rawPromos {
		pm, ok := item.(map[string]any)
		if !ok || pm == nil {
			continue
		}
		sorted = append(sorted, promoItem{priority: jsonNumberField(pm, "priority"), m: pm})
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].priority < sorted[j].priority
	})
	chosen := map[string]float64{}
	for _, entry := range sorted {
		pm := entry.m
		if enabled, ok := pm["enabled"].(bool); ok && !enabled {
			continue
		}
		if !buddyPromotionActiveNow(pm, now) {
			continue
		}
		discount, ok := pm["discount"].(map[string]any)
		if !ok || discount == nil {
			continue
		}
		schedule, _ := pm["schedule"].(map[string]any)
		windowed := buddyPromotionHasTimeWindow(schedule)

		var rate string
		if factor, hasFactor := discount["factor"].(float64); hasFactor && factor == 0 {
			if !windowed {
				continue
			}
			rate = "免费"
		} else {
			rate = buddyNormalizeRate(discount["discountedCredits"])
			if rate == "" || rate == "x0" {
				continue
			}
		}
		modelIDs, ok := pm["modelIds"].([]any)
		if !ok {
			continue
		}
		for _, idRaw := range modelIDs {
			id, ok := idRaw.(string)
			if !ok || id == "" {
				continue
			}
			if prev, exists := chosen[id]; exists && prev > entry.priority {
				continue
			}
			chosen[id] = entry.priority
			out[id] = rate
		}
	}
	return out
}

func buddyIsAutoSelectAlias(id string) bool {
	return id == "auto" || id == "default"
}

func buddyIsChatModel(id string, meta map[string]any) bool {
	if strings.HasPrefix(id, "nes-") || strings.HasPrefix(id, "completion-") || strings.HasPrefix(id, "codewise-") {
		return false
	}
	if meta != nil {
		if extra, ok := meta["supportsExtra"].(bool); ok && extra {
			return false
		}
		if maxOut, ok := meta["maxOutputTokens"].(float64); ok && maxOut > 0 && maxOut <= 256 {
			return false
		}
		if tags, ok := meta["tags"].([]any); ok {
			for _, t := range tags {
				if s, ok := t.(string); ok && s == "text-to-image" {
					return false
				}
			}
		}
	}
	return true
}

// buddyFallbackNameMap 生成静态兜底表的 id → name 映射，在远端未给 name 时兜底。
func buddyFallbackNameMap(provider string) map[string]string {
	out := map[string]string{}
	for _, m := range buddyFallbackModels(provider) {
		name := m.Alias
		if idx := strings.Index(name, " · "); idx > 0 {
			name = name[:idx]
		}
		if name != "" {
			out[m.ID] = name
		}
	}
	return out
}

// buddyParseModelsFromConfig 解析 /console/enterprises/personal/models 或 /v3/config 响应体。
func buddyParseModelsFromConfig(body map[string]any, provider string, now time.Time) ([]buddyRemoteModel, map[string]string) {
	if body == nil {
		return nil, nil
	}
	data := bodyData(body)
	if data == nil {
		return nil, nil
	}
	fallbackNames := buddyFallbackNameMap(provider)
	metaByID := map[string]map[string]any{}
	var modelOrder []string
	if rawModels, ok := data["models"].([]any); ok {
		for _, item := range rawModels {
			mm, ok := item.(map[string]any)
			if !ok || mm == nil {
				continue
			}
			id := strings.TrimSpace(strOf(mm["id"]))
			if id == "" {
				continue
			}
			if _, exists := metaByID[id]; !exists {
				modelOrder = append(modelOrder, id)
			}
			metaByID[id] = mm
		}
	}
	promotions := buddyParsePromotions(data, now)

	var out []buddyRemoteModel
	seen := map[string]bool{}
	push := func(id string, fromTrial bool) {
		id = strings.TrimSpace(id)
		if id == "" || buddyIsAutoSelectAlias(id) || seen[id] {
			return
		}
		meta := metaByID[id]
		if !fromTrial && !buddyIsChatModel(id, meta) {
			return
		}
		seen[id] = true
		name := ""
		if meta != nil {
			name = strings.TrimSpace(strOf(meta["name"]))
		}
		if name == "" {
			name = fallbackNames[id]
		}
		if name == "" {
			name = id
		}
		var cw, maxOut int
		if meta != nil {
			if f, ok := meta["maxInputTokens"].(float64); ok && f > 0 {
				cw = int(f)
			}
			if f, ok := meta["maxOutputTokens"].(float64); ok && f > 0 {
				maxOut = int(f)
			}
		}
		out = append(out, buddyRemoteModel{
			ID:                    id,
			Name:                  name,
			ContextWindow:         cw,
			MaxOutputTokens:       maxOut,
			CreditsRate:           buddyNormalizeRate(meta["credits"]),
			DiscountedCreditsRate: promotions[id],
		})
	}

	// 1. 优先主对话 agent（cli / craft）引用的模型顺序。
	if rawAgents, ok := data["agents"].([]any); ok {
		for _, preferred := range []string{"cli", "craft"} {
			found := false
			for _, agRaw := range rawAgents {
				ag, ok := agRaw.(map[string]any)
				if !ok || strOf(ag["name"]) != preferred {
					continue
				}
				if ids, ok := ag["models"].([]any); ok {
					for _, idRaw := range ids {
						if id, ok := idRaw.(string); ok {
							push(id, false)
						}
					}
				}
				found = true
				break
			}
			if found {
				break
			}
		}
	}

	// 2. 补齐 data.models[] 其余可对话模型。
	for _, id := range modelOrder {
		push(id, false)
	}

	// 3. 追加试用横幅模型（productFeaturesConfig.ModelTrialBanner.banners[].targetModelId）。
	if features, ok := data["productFeaturesConfig"].(map[string]any); ok && features != nil {
		if banner, ok := features["ModelTrialBanner"].(map[string]any); ok && banner != nil {
			if banners, ok := banner["banners"].([]any); ok {
				for _, bRaw := range banners {
					if bm, ok := bRaw.(map[string]any); ok {
						if target := strOf(bm["targetModelId"]); target != "" {
							push(target, true)
						}
					}
				}
			}
		}
	}

	return out, promotions
}

// buddyMergeRemoteModels 按 id 合并两个端点的模型列表（同 id 以 primary 为准，extra 新增追加在后）。
func buddyMergeRemoteModels(primary, extra []buddyRemoteModel, promos map[string]string) []buddyRemoteModel {
	known := make(map[string]bool, len(primary))
	merged := make([]buddyRemoteModel, 0, len(primary)+len(extra))
	for _, m := range primary {
		known[m.ID] = true
		if m.DiscountedCreditsRate == "" && promos[m.ID] != "" {
			m.DiscountedCreditsRate = promos[m.ID]
		}
		merged = append(merged, m)
	}
	for _, m := range extra {
		if known[m.ID] {
			continue
		}
		known[m.ID] = true
		if m.DiscountedCreditsRate == "" && promos[m.ID] != "" {
			m.DiscountedCreditsRate = promos[m.ID]
		}
		merged = append(merged, m)
	}
	return merged
}

// buddyFormatCreditsRate 组装倍率文案：有促销价时 "原价→促销价"，否则原价或促销价。
func buddyFormatCreditsRate(rate, discounted string) string {
	if rate == "" {
		return discounted
	}
	if discounted != "" {
		return rate + "→" + discounted
	}
	return rate
}

// buddyCommonPrefix 求一组字符串的逐字节公共前缀。
func buddyCommonPrefix(values []string) string {
	if len(values) == 0 {
		return ""
	}
	prefix := values[0]
	for _, v := range values[1:] {
		i := 0
		for i < len(prefix) && i < len(v) && prefix[i] == v[i] {
			i++
		}
		prefix = prefix[:i]
		if prefix == "" {
			break
		}
	}
	return prefix
}

// buddyVariantLabelFor 对同名撞车模型组计算公共前缀之外的大写变体标记（如 X / SG / F）。
func buddyVariantLabelFor(m buddyRemoteModel, all []buddyRemoteModel) string {
	var ids []string
	for _, c := range all {
		if c.Name == m.Name {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) <= 1 {
		return ""
	}
	prefix := buddyCommonPrefix(ids)
	variant := strings.TrimLeft(m.ID[len(prefix):], "-")
	return strings.ToUpper(variant)
}

// buddyToModelTable 将解析后的远端模型列表转换为桥接层 ModelTable。
func buddyToModelTable(models []buddyRemoteModel) ModelTable {
	out := make(ModelTable, 0, len(models))
	for _, m := range models {
		var suffixParts []string
		if rate := buddyFormatCreditsRate(m.CreditsRate, m.DiscountedCreditsRate); rate != "" {
			suffixParts = append(suffixParts, rate)
		}
		if variant := buddyVariantLabelFor(m, models); variant != "" {
			suffixParts = append(suffixParts, variant)
		}
		alias := m.Name
		if len(suffixParts) > 0 {
			alias = m.Name + " · " + strings.Join(suffixParts, " ")
		}
		var note string
		if m.ContextWindow > 0 {
			note = fmt.Sprintf("ctx %d", m.ContextWindow)
		}
		out = append(out, config.ModelDef{
			ID:        m.ID,
			Alias:     alias,
			QuotaType: "limited",
			Note:      note,
		})
	}
	return out
}

// buddyCatalogHeaders 构造 /console/enterprises/personal/models 与 /v3/config 共享的请求头。
func buddyCatalogHeaders(cred *BuddyCredential, p *BuddyProduct) map[string]string {
	headers := map[string]string{
		"Authorization":        "Bearer " + cred.AccessToken,
		"Accept":               "application/json",
		buddyHeaderDomain:      firstNonEmpty(p.APIDomain, cred.Domain),
		"User-Agent":           p.UserAgent,
		buddyHeaderProduct:     buddyDeploymentType,
		buddyHeaderProductCode: p.ProductCode,
	}
	if cred.UserID != "" {
		headers["X-User-Id"] = cred.UserID
	}
	if cred.EnterpriseID != "" {
		headers[buddyHeaderEnterpriseID] = cred.EnterpriseID
		headers[buddyHeaderTenantID] = cred.EnterpriseID
	}
	return headers
}

// buddyFetchCatalog 拉取 scoped 企业个人模型列表与 /v3/config 并合并转换。
func (m *Manager) buddyFetchCatalog(ctx context.Context, p *BuddyProduct, cred *BuddyCredential) (ModelTable, error) {
	headers := buddyCatalogHeaders(cred, p)
	client := m.httpClient(p.ID)
	now := time.Now()

	fetchOne := func(path string) ([]buddyRemoteModel, map[string]string, bool) {
		tctx, cancel := context.WithTimeout(ctx, buddyCatalogHTTPTimeout)
		defer cancel()
		status, body, err := buddyGetJSON(tctx, client, p.Endpoint+path, headers)
		if err != nil || status != http.StatusOK || body == nil {
			return nil, nil, false
		}
		models, promos := buddyParseModelsFromConfig(body, p.ID, now)
		return models, promos, bodyData(body) != nil
	}

	// 第一优先：/console/enterprises/personal/models；成功时补拉 /v3/config 合并并集与促销。
	scopedModels, _, scopedOK := fetchOne(buddyScopedModelsPath)
	if scopedOK && len(scopedModels) > 0 {
		configModels, configPromos, _ := fetchOne(buddyConfigPath)
		merged := buddyMergeRemoteModels(scopedModels, configModels, configPromos)
		return buddyToModelTable(merged), nil
	}

	// 第二优先：/v3/config。
	configModels, _, configOK := fetchOne(buddyConfigPath)
	if configOK && len(configModels) > 0 {
		return buddyToModelTable(configModels), nil
	}
	return nil, fmt.Errorf("%s: 远端模型目录为空或不可用", p.ID)
}

// buddyRemoteModels 返回指定 buddy/workbuddy 产品的远端缓存目录；
// 失败冷却、并发在途或无凭据时返回 nil（由调用方回落静态表，兜底不进缓存）。
func (m *Manager) buddyRemoteModels(ctx context.Context, provider string) ModelTable {
	p, ok := BuddyProducts()[provider]
	if !ok {
		return nil
	}
	st := buddyCatalogCaches[provider]
	if st == nil {
		return nil
	}

	st.mu.Lock()
	now := time.Now()
	if len(st.models) > 0 && now.Sub(st.fetched) < buddyCatalogSuccessTTL {
		models := st.models
		st.mu.Unlock()
		return models
	}
	if st.failed && now.Sub(st.fetched) < buddyCatalogFailureTTL {
		st.mu.Unlock()
		return nil
	}
	if st.inflight {
		st.mu.Unlock()
		return nil // 并发去重：后来者直接回落静态兜底表，不排队
	}
	var cred *BuddyCredential
	for _, acc := range m.Accounts(provider) {
		if !acc.Enabled {
			continue
		}
		if c, err := m.buddyCredentialFor(provider, acc.ID); err == nil && c != nil {
			cred = c
			break
		}
	}
	if cred == nil {
		st.mu.Unlock()
		return nil
	}
	st.inflight = true
	st.mu.Unlock()

	models, err := m.buddyFetchCatalog(ctx, p, cred)

	st.mu.Lock()
	st.inflight = false
	st.fetched = time.Now()
	st.failed = err != nil || len(models) == 0
	if err == nil && len(models) > 0 {
		st.models = models
	}
	kept := st.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	st.mu.Unlock()

	if err != nil && m.logger != nil {
		m.logger.Warn("[jethub] %s 远端目录拉取失败（回落兜底表）：%v", provider, err)
	}
	if err != nil || len(models) == 0 {
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		return nil
	}
	return models
}

// BuddyModelsFor 返回适用于 Product.ModelsFor 的动态目录解析函数（远端优先，离线回落静态表）。
func BuddyModelsFor(provider string) func(*Manager) ModelTable {
	return func(m *Manager) ModelTable {
		if m != nil {
			if models := m.buddyRemoteModels(context.Background(), provider); len(models) > 0 {
				return models
			}
		}
		return buddyFallbackModels(provider)
	}
}

// silence unused import check if any
var _ = json.Unmarshal
