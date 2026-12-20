package jethub

// LobsterAI 远端模型目录（ref src/lobsterai-adapter.ts parseLobsteraiModels / displayNameFor）。
//
// `GET {endpoint}/api/models/available?{keyfromQuery}`（带能力头 `X-LobsterAI-Client-Capabilities`
// 与 `X-LobsterAI-Client-Version`，query 严禁带 `refreshToken`）。
// 解析 `costMultiplier`、订阅闸门 `accessible`（及 `subscriptionPriority`）、限时免费窗口
// （两端齐全才按窗口判免费），缓存 10min / 失败 30s / 并发去重 / 兜底不缓存。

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
	lobsteraiCatalogSuccessTTL = 10 * time.Minute
	lobsteraiCatalogFailureTTL = 30 * time.Second
)

type lobsteraiRemoteModel struct {
	ID                         string
	Name                       string
	ContextWindow              int
	MaxTokens                  int
	HasCostMultiplier          bool
	CostMultiplier             float64
	HasAccessible              bool
	Accessible                 bool
	HasSubscriptionPriority    bool
	SubscriptionPriority       bool
	RestrictionHint            string
	HasLimitedFreeActive       bool
	LimitedFreeActive          bool
	HasLimitedFreeStart        bool
	LimitedFreeStartMs         int64
	HasLimitedFreeEnd          bool
	LimitedFreeEndMs           int64
	LimitedFreeWindowUnreadable bool
}

var lobsteraiCatalogCache = struct {
	sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

func init() {
	RegisterCatalogInvalidator("lobsterai", InvalidateLobsteraiCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("lobsterai", func() {
		lobsteraiCatalogCache.Lock()
		lobsteraiCatalogCache.fetched = time.Time{}
		lobsteraiCatalogCache.failed = false
		lobsteraiCatalogCache.Unlock()
	})
}

// InvalidateLobsteraiCatalogCache 清空 LobsterAI 远端模型目录缓存。
func InvalidateLobsteraiCatalogCache() {
	lobsteraiCatalogCache.Lock()
	lobsteraiCatalogCache.models = nil
	lobsteraiCatalogCache.fetched = time.Time{}
	lobsteraiCatalogCache.failed = false
	lobsteraiCatalogCache.Unlock()
}

// lobsteraiBuildModelsQuery 构造 /api/models/available 的身份查询串（不含 refreshToken）。
func lobsteraiBuildModelsQuery(cred *LobsteraiCredential, clientVersion string) string {
	q := urlValues{
		"version": clientVersion,
	}
	if cred.FirstKeyfrom != "" {
		q["firstKeyfrom"] = cred.FirstKeyfrom
	}
	if cred.LatestKeyfrom != "" {
		q["latestKeyfrom"] = cred.LatestKeyfrom
	}
	if cred.UUID != "" {
		q["uuid"] = cred.UUID
	}
	if cred.UserID != "" {
		q["userId"] = cred.UserID
	}
	return q.encode()
}

// lobsteraiReadBoolTriState 三态布尔解析（仅认 true/false/1/0/"true"/"false"）。
func lobsteraiReadBoolTriState(v any) (val bool, ok bool) {
	if v == nil {
		return false, false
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
	return false, false
}

// lobsteraiReadInstantMs 解析时间字段（ISO 8601 / 空格分隔日期 / 秒或毫秒 epoch）。
// 返回 (ms, parsed, unreadable)：
//   - 缺省/nil/空串 ⇒ (0, false, false)；
//   - 有非空值且成功解析 ⇒ (ms, true, false)；
//   - 有非空值但无法解析 ⇒ (0, false, true)。
func lobsteraiReadInstantMs(v any) (int64, bool, bool) {
	if v == nil {
		return 0, false, false
	}
	switch t := v.(type) {
	case float64:
		if t <= 0 {
			return 0, false, true
		}
		if t < 1e12 {
			return int64(t) * 1000, true, false
		}
		return int64(t), true, false
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false, false
		}
		if isAllDigits(s) {
			n := parsePositiveInt(s)
			if n <= 0 {
				return 0, false, true
			}
			if n < 1e12 {
				return n * 1000, true, false
			}
			return n, true, false
		}
		if ms := parseISOTime(strings.Replace(s, " ", "T", 1)); ms > 0 {
			return ms, true, false
		}
		return 0, false, true
	default:
		return 0, false, true
	}
}

// lobsteraiEnvelopeCodeZero 对齐上游信封判据 `(readNumberField(record,'code') ?? -1) !== 0`：
// code 必须存在且为 0（数字或定点数字串形态；缺失/读不懂按失败，ref lobsterai.ts
// readNumberField 同口径）。
func lobsteraiEnvelopeCodeZero(obj map[string]any) bool {
	v, ok := obj["code"]
	if !ok {
		return false
	}
	switch t := v.(type) {
	case float64:
		return t == 0
	case string:
		s := strings.TrimSpace(t)
		if !isAllDigits(s) {
			return false
		}
		n, err := strconv.ParseUint(s, 10, 64)
		return err == nil && n == 0
	}
	return false
}

// lobsteraiExtractModelArray 提取 /api/models/available 的模型数组。信封判据与
// 上游 readLobsteraiModelArray（ref lobsterai-adapter.ts）对齐——code 必须为 0，
// data 为真机实测出现过的**两种**形状之一：
//
//	单层 {code:0, message:'success', data:[{modelId,...}]}  （2026-09-17 实测）
//	双层 {code:0, msg:'OK', data:{data:[{modelId,...}]}}   （internal/upstream/client.go 记录）
//
// ⚠️ 旧实现找 data.models/data.list/data.items（从未观测到的投机形状）且缺
// 双层 data.data 与 code 信封判定 ⇒ 双层形状恒解析 0 条、静默回落兜底表
// （MiniMax 同型缺陷）。不要改回去；形状单测
// TestLobsteraiExtractModelArrayShapes 反向锚定。
func lobsteraiExtractModelArray(raw []byte) []any {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil
	}
	if !lobsteraiEnvelopeCodeZero(obj) {
		return nil
	}
	if arr, ok := obj["data"].([]any); ok {
		return arr
	}
	if dataObj, ok := obj["data"].(map[string]any); ok {
		if arr, ok := dataObj["data"].([]any); ok {
			return arr
		}
	}
	return nil
}

// parseLobsteraiModels 解析 /api/models/available 响应（纯函数，便于单测）。
func parseLobsteraiModels(raw []byte) []lobsteraiRemoteModel {
	items := lobsteraiExtractModelArray(raw)
	if len(items) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]lobsteraiRemoteModel, 0, len(items))
	for _, item := range items {
		rec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := strings.TrimSpace(jsonStringField(rec, "modelId"))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(jsonStringField(rec, "modelName"))
		if name == "" {
			name = id
		}
		m := lobsteraiRemoteModel{
			ID:              id,
			Name:            name,
			ContextWindow:   int(jsonNumberField(rec, "contextWindow")),
			MaxTokens:       int(jsonNumberField(rec, "maxTokens")),
			RestrictionHint: strings.TrimSpace(jsonStringField(rec, "restrictionHint")),
		}
		if cm := jsonNumberField(rec, "costMultiplier"); cm > 0 {
			m.HasCostMultiplier = true
			m.CostMultiplier = cm
		}
		if acc, ok := lobsteraiReadBoolTriState(rec["accessible"]); ok {
			m.HasAccessible = true
			m.Accessible = acc
		}
		if sp, ok := lobsteraiReadBoolTriState(rec["subscriptionPriority"]); ok {
			m.HasSubscriptionPriority = true
			m.SubscriptionPriority = sp
		}
		if lfa, ok := lobsteraiReadBoolTriState(rec["limitedFreeActive"]); ok {
			m.HasLimitedFreeActive = true
			m.LimitedFreeActive = lfa
		}
		startMs, hasStart, startBad := lobsteraiReadInstantMs(rec["limitedFreeStartAt"])
		endMs, hasEnd, endBad := lobsteraiReadInstantMs(rec["limitedFreeEndAt"])
		if hasStart {
			m.HasLimitedFreeStart = true
			m.LimitedFreeStartMs = startMs
		}
		if hasEnd {
			m.HasLimitedFreeEnd = true
			m.LimitedFreeEndMs = endMs
		}
		if startBad || endBad {
			m.LimitedFreeWindowUnreadable = true
		}
		out = append(out, m)
	}
	return out
}

// lobsteraiIsLimitedFreeAt 判定模型在 nowMs 时刻是否处于限时免费状态。
// 两端齐全（limitedFreeStartAt 与 limitedFreeEndAt 均有效且 start < end）才按窗口判免费；
// 任一端存在但不可解析 ⇒ 不判免费；只给单端（缺另一端）⇒ 不判窗口免费；
// 两端均未声明时回退 limitedFreeActive。
func lobsteraiIsLimitedFreeAt(m lobsteraiRemoteModel, nowMs int64) bool {
	if m.LimitedFreeWindowUnreadable {
		return false
	}
	if m.HasLimitedFreeStart && m.HasLimitedFreeEnd {
		if m.LimitedFreeStartMs >= m.LimitedFreeEndMs {
			return false
		}
		return nowMs >= m.LimitedFreeStartMs && nowMs < m.LimitedFreeEndMs
	}
	// 只给单端窗口（半开无界）⇒ 不按窗口判免费，避免活动结束后永久显示免费。
	if m.HasLimitedFreeStart || m.HasLimitedFreeEnd {
		return false
	}
	return m.HasLimitedFreeActive && m.LimitedFreeActive
}

func lobsteraiDisplayNameFor(m lobsteraiRemoteModel, freeNow bool) string {
	parts := []string{firstNonEmpty(m.Name, m.ID)}
	if m.HasAccessible && !m.Accessible {
		if m.HasSubscriptionPriority && m.SubscriptionPriority {
			parts = append(parts, "需订阅")
		} else {
			parts = append(parts, "不可用")
		}
	}
	if freeNow {
		parts = append(parts, "x0")
	} else if m.HasCostMultiplier {
		parts = append(parts, "x"+strconv.FormatFloat(m.CostMultiplier, 'f', -1, 64))
	}
	return strings.Join(parts, " · ")
}

func lobsteraiModelsToTable(models []lobsteraiRemoteModel, nowMs int64) ModelTable {
	table := make(ModelTable, 0, len(models))
	for _, item := range models {
		freeNow := lobsteraiIsLimitedFreeAt(item, nowMs)
		var noteParts []string
		if item.ContextWindow > 0 {
			noteParts = append(noteParts, fmt.Sprintf("ctx %d", item.ContextWindow))
		}
		if item.MaxTokens > 0 {
			noteParts = append(noteParts, fmt.Sprintf("max %d", item.MaxTokens))
		}
		if item.HasAccessible && !item.Accessible {
			if item.HasSubscriptionPriority && item.SubscriptionPriority {
				noteParts = append(noteParts, "subscription-required")
			} else {
				noteParts = append(noteParts, "inaccessible")
			}
		}
		quotaType := "limited"
		if freeNow {
			quotaType = "unlimited"
			noteParts = append(noteParts, "limited-free")
		}
		table = append(table, config.ModelDef{
			ID:        item.ID,
			Alias:     lobsteraiDisplayNameFor(item, freeNow),
			QuotaType: quotaType,
			Note:      strings.Join(noteParts, "; "),
		})
	}
	return table
}

func (m *Manager) lobsteraiFetchRemoteModels(ctx context.Context, accountID string, cred *LobsteraiCredential) (ModelTable, error) {
	urlStr := lobsteraiProduct.Endpoint + lobsteraiModelsPath
	if q := lobsteraiBuildModelsQuery(cred, lobsteraiProduct.ClientVersion); q != "" {
		urlStr += "?" + q
	}
	tctx, cancel := context.WithTimeout(ctx, lobsteraiRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range lobsteraiModelsHeaders(cred, lobsteraiProduct.ClientVersion) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("lobsterai").Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 403 + 40302（accountAccess 受限）⇒ 结构化限制错误（ref 1710a0c：
		// 目录 40302 是**账号级**限制，不是网络/凭据故障）。⚠️ 只认
		// code=40302 的 JSON 信封；普通 403 仍按状态码报错（dd7878f：
		// 403 恢复旧路径）。
		if resp.StatusCode == http.StatusForbidden {
			var body map[string]any
			if json.Unmarshal(raw, &body) == nil {
				if reason := lobsteraiRestrictionReason(body); reason != "" {
					// 目录侧的账号级限制：就地标该账号 policyBlockedAtMs
					// （下一轮目录与访问/续期都会跳过它），返回安全文案。
					m.markLobsteraiPolicyBlocked(accountID, reason)
					return nil, fmt.Errorf("%s", reason)
				}
			}
		}
		return nil, fmt.Errorf("lobsterai: 远端模型目录 HTTP %d", resp.StatusCode)
	}
	parsed := parseLobsteraiModels(raw)
	if len(parsed) == 0 {
		return nil, fmt.Errorf("lobsterai: 远端模型目录为空（HTTP %d）", resp.StatusCode)
	}
	return lobsteraiModelsToTable(parsed, nowMillis()), nil
}

func (m *Manager) lobsteraiRemoteModels(ctx context.Context) ModelTable {
	lobsteraiCatalogCache.Lock()
	now := time.Now()
	if len(lobsteraiCatalogCache.models) > 0 && now.Sub(lobsteraiCatalogCache.fetched) < lobsteraiCatalogSuccessTTL {
		out := lobsteraiCatalogCache.models
		lobsteraiCatalogCache.Unlock()
		return out
	}
	if lobsteraiCatalogCache.failed && now.Sub(lobsteraiCatalogCache.fetched) < lobsteraiCatalogFailureTTL {
		lobsteraiCatalogCache.Unlock()
		return nil
	}
	if lobsteraiCatalogCache.inflight {
		lobsteraiCatalogCache.Unlock()
		return nil // 并发去重：后来者直接回落兜底表
	}
	var cred *LobsteraiCredential
	var credAccount string
	for _, acc := range m.Accounts("lobsterai") {
		if !acc.Enabled {
			continue
		}
		// 受限账号跳过（ref 1710a0c：恢复前暂停重查——它的目录查询必然
		// 再撞 40302）。
		if acc.PolicyBlockedAtMs > 0 {
			continue
		}
		if c, err := m.lobsteraiCredentialFor(acc.ID); err == nil && c.AccessToken != "" {
			cred = c
			credAccount = acc.ID
			break
		}
	}
	if cred == nil {
		lobsteraiCatalogCache.Unlock()
		// Debug（R2）：无凭据回落必须留日志（同 minimax_models.go 的理由）。
		if m.logger != nil {
			m.logger.Debug("[jethub] lobsterai 无可用凭据，模型目录回落静态兜底表（未实时刷新）")
		}
		return nil // 无凭据不缓存兜底
	}
	lobsteraiCatalogCache.inflight = true
	lobsteraiCatalogCache.Unlock()

	table, err := m.lobsteraiFetchRemoteModels(ctx, credAccount, cred)

	lobsteraiCatalogCache.Lock()
	lobsteraiCatalogCache.inflight = false
	lobsteraiCatalogCache.fetched = time.Now()
	lobsteraiCatalogCache.failed = err != nil || len(table) == 0
	if err == nil && len(table) > 0 {
		lobsteraiCatalogCache.models = table
	}
	kept := lobsteraiCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	lobsteraiCatalogCache.Unlock()
	if err != nil && m.logger != nil {
		m.logger.Warn("[jethub] lobsterai 远端模型目录拉取失败（回落兜底表）：%v", err)
	}
	if len(table) == 0 && len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return table
}

// LobsteraiModelsFor 是 Product.ModelsFor 的 LobsterAI 动态目录来源：远端优先，离线回落 lobsteraiFallbackModels。
func LobsteraiModelsFor(m *Manager) ModelTable {
	if m != nil {
		if remote := m.lobsteraiRemoteModels(context.Background()); len(remote) > 0 {
			return remote
		}
	}
	return lobsteraiFallbackModels()
}
