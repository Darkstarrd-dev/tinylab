package jethub

// CodeArts 远端动态模型目录与 benefit（免费额度）模型集合缓存
// （对齐 ref src/models.ts）：
//   1. GET {opengw}/api/v1/gateway/config → result.models[]（benefit 模型集合 + 补充条目）；
//   2. GET {snap}/v1/model/builtin → builtinModels[]（常规模型、展示名、时段倍率、上下文窗口）；
//   3. best-effort GET {snap}/v1/agent-center/agents/useragents + detail → 补齐权威 context_window。
//
// 缓存策略：成功 10min / 失败 30s / 并发去重 / 兜底表绝不写进缓存，离线回落 codeartsModels。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	codeartsBuiltinModelsPath         = "/v1/model/builtin"
	codeartsGatewayConfigPath         = "/api/v1/gateway/config"
	codeartsAgentCenterUserAgentsPath = "/v1/agent-center/agents/useragents?offset=0&limit=100"
	codeartsAgentCenterDetailPath     = "/v1/agent-center/agents/detail"

	codeartsCatalogSuccessTTL  = 10 * time.Minute
	codeartsCatalogFailureTTL  = 30 * time.Second
	codeartsCatalogHTTPTimeout = 15 * time.Second
)

// codeartsCatalogCache 保存进程级远端模型目录缓存（目录与账号无关）。
var codeartsCatalogCache = struct {
	mu       sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

// codeartsBenefitModels 保存远端 opengw gateway/config 确认的 benefit 模型 id 集合。
// 默认空集（不盲带 maas_type: benefit，避免上游将模型改常规通道后触发 4004.200）。
var codeartsBenefitModels = struct {
	mu     sync.RWMutex
	models map[string]bool
}{}

func init() {
	RegisterCatalogInvalidator("codearts", InvalidateCodeArtsCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	// ⚠️ benefit 集合同步保留：取回成功才随目录一起替换。
	RegisterCatalogRefresher("codearts", func() {
		codeartsCatalogCache.mu.Lock()
		codeartsCatalogCache.fetched = time.Time{}
		codeartsCatalogCache.failed = false
		codeartsCatalogCache.mu.Unlock()
	})
}

// InvalidateCodeArtsCatalogCache 清空 CodeArts 远端模型目录与 benefit 集合的内存缓存。
func InvalidateCodeArtsCatalogCache() {
	codeartsCatalogCache.mu.Lock()
	codeartsCatalogCache.models = nil
	codeartsCatalogCache.fetched = time.Time{}
	codeartsCatalogCache.failed = false
	codeartsCatalogCache.mu.Unlock()

	setCodeArtsBenefitModels(nil)
}

// setCodeArtsBenefitModels 替换进程内 benefit 模型 id 集合（nil 或空切片表示空集）。
func setCodeArtsBenefitModels(ids []string) {
	codeartsBenefitModels.mu.Lock()
	defer codeartsBenefitModels.mu.Unlock()
	if len(ids) == 0 {
		codeartsBenefitModels.models = nil
		return
	}
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = true
		}
	}
	codeartsBenefitModels.models = next
}

// isCodeArtsBenefitModelCached 判断 model 是否位于远端确认的 benefit 集合中（默认空集返回 false）。
func isCodeArtsBenefitModelCached(model string) bool {
	if model == "" {
		return false
	}
	codeartsBenefitModels.mu.RLock()
	defer codeartsBenefitModels.mu.RUnlock()
	return codeartsBenefitModels.models[model]
}

// codeartsNormalizeModelID 去掉末尾 -NNNN（4 位数字日期后缀），仅用于判断
// gateway/config 的条目是否应记入 benefit 集合（对齐 ref models.ts normalizeModelId）。
func codeartsNormalizeModelID(id string) string {
	if len(id) > 5 && id[len(id)-5] == '-' {
		tail := id[len(id)-4:]
		allDigit := true
		for i := 0; i < 4; i++ {
			if tail[i] < '0' || tail[i] > '9' {
				allDigit = false
				break
			}
		}
		if allDigit {
			return id[:len(id)-5]
		}
	}
	return id
}

// codeartsIsVLModel 过滤不适合做对话主模型的视觉（VL）多模态模型（大小写不敏感）。
func codeartsIsVLModel(id string) bool {
	upper := strings.ToUpper(id)
	return strings.Contains(upper, "-VL-") || strings.HasSuffix(upper, "-VL")
}

// codeartsRemoteModelEntry 是远端拉取合并阶段的中间模型结构。
type codeartsRemoteModelEntry struct {
	ID            string
	Name          string
	RateLabel     string
	ContextWindow int
	IsBenefit     bool
}

// codeartsReadContextWindow 从单条模型对象读取正整数 context_window（兼容顶层或 model_parameters）。
func codeartsReadContextWindow(m map[string]any) int {
	readPosInt := func(v any) int {
		if f, ok := v.(float64); ok && f > 0 && f == float64(int(f)) {
			return int(f)
		}
		return 0
	}
	if n := readPosInt(m["context_window"]); n > 0 {
		return n
	}
	if params, ok := m["model_parameters"].(map[string]any); ok {
		if n := readPosInt(params["context_window"]); n > 0 {
			return n
		}
	}
	return 0
}

// codeartsPickRateLabel 按 Asia/Shanghai (UTC+8) 当前时段从 credit[] 选取 ratio_display。
func codeartsPickRateLabel(m map[string]any, nowMs int64) string {
	creditRaw, ok := m["credit"].([]any)
	if !ok || len(creditRaw) == 0 {
		return ""
	}
	var entries []map[string]any
	for _, item := range creditRaw {
		if em, ok := item.(map[string]any); ok && em != nil {
			entries = append(entries, em)
		}
	}
	if len(entries) == 0 {
		return ""
	}
	picked := entries[0]
	if slots, ok := m["time_slots"].(map[string]any); ok && slots != nil {
		for _, entry := range entries {
			slotID, ok := entry["time_slot_id"].(string)
			if !ok || slotID == "" {
				continue
			}
			slot, ok := slots[slotID].(map[string]any)
			if !ok || slot == nil {
				continue
			}
			if codeartsTimeSlotActive(slot, nowMs) {
				picked = entry
				break
			}
		}
	}
	if display, ok := picked["ratio_display"].(string); ok {
		return strings.TrimSpace(display)
	}
	return ""
}

// codeartsTimeSlotActive 判断 6 段 cron（秒 分 时 日 月 周）+ hour 时长窗口在 UTC+8 下是否生效。
func codeartsTimeSlotActive(slot map[string]any, nowMs int64) bool {
	schedule, ok := slot["schedule"].(string)
	if !ok || strings.TrimSpace(schedule) == "" {
		return false
	}
	parts := strings.Fields(schedule)
	if len(parts) < 3 {
		return false
	}
	minute, errM := strconv.Atoi(parts[1])
	hour, errH := strconv.Atoi(parts[2])
	if errM != nil || errH != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return false
	}
	dur := numOf(slot["duration"])
	if dur <= 0 || strOf(slot["timeunit"]) != "hour" {
		return false
	}
	shanghaiMs := nowMs + 8*3600*1000
	dayMinutes := int((shanghaiMs / 60000) % (24 * 60))
	if dayMinutes < 0 {
		dayMinutes += 24 * 60
	}
	startMinutes := hour*60 + minute
	windowMinutes := int(dur * 60)
	offset := (dayMinutes - startMinutes + 24*60) % (24 * 60)
	return offset < windowMinutes
}

// codeartsSignedGetRaw 执行一次带 SDK-HMAC 签名的 GET 请求并返回原始响应体。
func (m *Manager) codeartsSignedGetRaw(ctx context.Context, cred *CodeArtsCredential, targetURL string, extraSigned, extraUnsigned map[string]string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, codeartsCatalogHTTPTimeout)
	defer cancel()
	signed, err := SignHuaweiRequest(cred.AccessKeyID, cred.SecretAccessKey, cred.SecurityToken, http.MethodGet, targetURL, nil, extraSigned)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	ApplySignedHeaders(req.Header.Set, signed)
	for k, v := range extraUnsigned {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("codearts").Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw)}
	}
	return raw, nil
}

// codeartsFetchAgentCenterWindows 尽力而为地从 AgentCenter 拉取动态上下文窗口映射。
func (m *Manager) codeartsFetchAgentCenterWindows(ctx context.Context, cred *CodeArtsCredential) map[string]int {
	out := map[string]int{}
	signedExtras := map[string]string{
		"agent-type": "AgentCenter",
		"x-language": "zh-cn",
	}
	listRaw, err := m.codeartsSignedGetRaw(ctx, cred, codeartsSnapBase()+codeartsAgentCenterUserAgentsPath, signedExtras, nil)
	if err != nil {
		return out
	}
	var listDoc struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.Unmarshal(listRaw, &listDoc); err != nil || len(listDoc.Agents) == 0 {
		return out
	}
	var agentID string
	for _, a := range listDoc.Agents {
		id := firstNonEmpty(strOf(a["agent_id"]), strOf(a["id"]))
		if id == "" {
			continue
		}
		if boolOf(a["is_primary_agent"]) {
			agentID = id
			break
		}
		if agentID == "" {
			agentID = id
		}
	}
	if agentID == "" {
		return out
	}
	detailURL := codeartsSnapBase() + codeartsAgentCenterDetailPath + "?agent_id=" + url.QueryEscape(agentID)
	detailRaw, err := m.codeartsSignedGetRaw(ctx, cred, detailURL, signedExtras, nil)
	if err != nil {
		return out
	}
	var detailDoc struct {
		GPTs struct {
			Models []map[string]any `json:"models"`
		} `json:"gpts"`
	}
	if err := json.Unmarshal(detailRaw, &detailDoc); err != nil {
		return out
	}
	for _, item := range detailDoc.GPTs.Models {
		id := strings.TrimSpace(firstNonEmpty(strOf(item["model_id"]), strOf(item["model_alias"]), strOf(item["model_name"])))
		if id == "" {
			continue
		}
		if cw := codeartsReadContextWindow(item); cw > 0 {
			out[id] = cw
		}
	}
	return out
}

// codeartsFetchCatalog 从 gateway/config、/v1/model/builtin 与 AgentCenter 拉取并合并目录，
// 同时更新进程内 codeartsBenefitModels 缓存。
func (m *Manager) codeartsFetchCatalog(ctx context.Context, cred *CodeArtsCredential) (ModelTable, error) {
	nowMs := nowMillis()
	var entries []*codeartsRemoteModelEntry
	byID := map[string]*codeartsRemoteModelEntry{}
	var benefitIDs []string
	gatewayOK := false
	builtinOK := false

	appendRow := func(row map[string]any, fromGateway bool) {
		id := strings.TrimSpace(strOf(row["model_id"]))
		if id == "" || codeartsIsVLModel(id) {
			return
		}
		name := strings.TrimSpace(strOf(row["model_name"]))
		if name == "" {
			name = id
		}
		rate := codeartsPickRateLabel(row, nowMs)
		cw := codeartsReadContextWindow(row)
		if existing, ok := byID[id]; ok {
			if existing.RateLabel == "" && rate != "" {
				existing.RateLabel = rate
			}
			if existing.ContextWindow == 0 && cw > 0 {
				existing.ContextWindow = cw
			}
			return
		}
		isBenefit := fromGateway && codeartsNormalizeModelID(id) == id
		if isBenefit {
			benefitIDs = append(benefitIDs, id)
		}
		entry := &codeartsRemoteModelEntry{
			ID:            id,
			Name:          name,
			RateLabel:     rate,
			ContextWindow: cw,
			IsBenefit:     isBenefit,
		}
		byID[id] = entry
		entries = append(entries, entry)
	}

	// 1. opengw gateway/config（benefit 模型集合）
	if raw, err := m.codeartsSignedGetRaw(ctx, cred, codeartsOpengwBase()+codeartsGatewayConfigPath, nil, nil); err == nil {
		var gwDoc struct {
			Result *struct {
				Models []map[string]any `json:"models"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &gwDoc) == nil && gwDoc.Result != nil && gwDoc.Result.Models != nil {
			gatewayOK = true
			for _, row := range gwDoc.Result.Models {
				appendRow(row, true)
			}
		}
	}

	// 2. snap-access /v1/model/builtin（常规模型目录）
	if raw, err := m.codeartsSignedGetRaw(ctx, cred, codeartsSnapBase()+codeartsBuiltinModelsPath, nil, map[string]string{
		"Content-Type": "application/json",
		"Agent-Type":   "PromptCenter",
		"X-Language":   "zh-cn",
	}); err == nil {
		var snapDoc struct {
			BuiltinModels []map[string]any `json:"builtinModels"`
		}
		if json.Unmarshal(raw, &snapDoc) == nil && snapDoc.BuiltinModels != nil {
			builtinOK = true
			for _, row := range snapDoc.BuiltinModels {
				appendRow(row, false)
			}
		}
	}

	// gateway 形状可识别时（包括合法空数组 []）才更新 benefit 集合；请求失败保留原缓存。
	if gatewayOK {
		setCodeArtsBenefitModels(benefitIDs)
	}

	if !gatewayOK && !builtinOK {
		return nil, fmt.Errorf("codearts: 远端目录端点（gateway/config 与 /v1/model/builtin）均不可用")
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("codearts: 远端模型目录为空")
	}

	// 3. best-effort 补全 AgentCenter 动态上下文窗口（失败不阻断目录）。
	if windows := m.codeartsFetchAgentCenterWindows(ctx, cred); len(windows) > 0 {
		for _, e := range entries {
			if cw := windows[e.ID]; cw > 0 {
				e.ContextWindow = cw
			}
		}
	}

	out := make(ModelTable, 0, len(entries))
	for _, e := range entries {
		alias := e.Name
		if e.RateLabel != "" {
			alias = e.Name + " · " + e.RateLabel
		}
		var notes []string
		if e.ContextWindow > 0 {
			notes = append(notes, fmt.Sprintf("ctx %d", e.ContextWindow))
		}
		if e.IsBenefit {
			notes = append(notes, "benefit")
		}
		quotaType := "limited"
		if e.IsBenefit {
			quotaType = "unlimited"
		}
		out = append(out, config.ModelDef{
			ID:        e.ID,
			Alias:     alias,
			QuotaType: quotaType,
			Note:      strings.Join(notes, "; "),
		})
	}
	return out, nil
}

// codeartsRemoteModels 返回缓存的远端目录；过期/未加载时发远端请求刷新；
// 失败冷却、无可用凭据或并发在途时返回 nil（调用方回落静态兜底表，绝不把兜底写进缓存）。
func (m *Manager) codeartsRemoteModels(ctx context.Context) ModelTable {
	codeartsCatalogCache.mu.Lock()
	now := time.Now()
	if len(codeartsCatalogCache.models) > 0 && now.Sub(codeartsCatalogCache.fetched) < codeartsCatalogSuccessTTL {
		models := codeartsCatalogCache.models
		codeartsCatalogCache.mu.Unlock()
		return models
	}
	if codeartsCatalogCache.failed && now.Sub(codeartsCatalogCache.fetched) < codeartsCatalogFailureTTL {
		codeartsCatalogCache.mu.Unlock()
		return nil
	}
	if codeartsCatalogCache.inflight {
		codeartsCatalogCache.mu.Unlock()
		return nil // 并发去重：后来者直接回落兜底表，不排队
	}
	var cred *CodeArtsCredential
	for _, acc := range m.Accounts("codearts") {
		if !acc.Enabled {
			continue
		}
		if c, err := m.credentialForAccount("codearts", acc.ID); err == nil && c != nil {
			cred = c
			break
		}
	}
	if cred == nil {
		codeartsCatalogCache.mu.Unlock()
		return nil
	}
	codeartsCatalogCache.inflight = true
	codeartsCatalogCache.mu.Unlock()

	models, err := m.codeartsFetchCatalog(ctx, cred)

	codeartsCatalogCache.mu.Lock()
	codeartsCatalogCache.inflight = false
	codeartsCatalogCache.fetched = time.Now()
	codeartsCatalogCache.failed = err != nil || len(models) == 0
	if err == nil && len(models) > 0 {
		codeartsCatalogCache.models = models
	}
	kept := codeartsCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	codeartsCatalogCache.mu.Unlock()

	if err != nil && m.logger != nil {
		m.logger.Warn("[jethub] codearts 远端目录拉取失败（回落兜底表）：%v", err)
	}
	if err != nil || len(models) == 0 {
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		return nil
	}
	return models
}

// CodeArtsModelsFor 是 Product.ModelsFor 的动态来源：远端优先，离线/失败时回落 codeartsModels。
func CodeArtsModelsFor(m *Manager) ModelTable {
	if m != nil {
		if models := m.codeartsRemoteModels(context.Background()); len(models) > 0 {
			return models
		}
	}
	return codeartsModels
}
