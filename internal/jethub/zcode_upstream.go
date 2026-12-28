package jethub

// ZCode 上游 HTTP：额度余额 / 模型目录 / captcha 配置 / 活跃上报 / 领取。
//
// 端点鉴权矩阵（ref src/zcode-upstream.ts，实测）：
//
//	GET  /zcode-plan/billing/balance   需要 Authorization（缺→401）+ X-Device-Mid（缺→400 code 3001）
//	GET  /zcode-plan/billing/preview   不需要 Authorization，但需要 X-Device-Mid
//	POST /api/v1/event/report          不需要 Authorization（活跃信号：不补则 preview 恒空）
//	POST /zcode-plan/billing/claim     需要 Authorization + X-Device-Mid + captcha 头
//	GET  /api/v1/client/configs        captcha 配置与模型目录（platform 必须是 `unknown`）
//
// ⚠️ 额度桶的单位是 **token**（`unit_type: "token"`，实测 1 亿），界面按 M 量级
// 显示；桶的 show_name 就是模型名 ⇒ 逐模型额度来自同一个端点。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// zcodeBalanceBucket is one `data.balances[]` entry.
type zcodeBalanceBucket struct {
	PlanID         string
	ShowName       string
	UnitType       string
	Meter          string
	TotalUnits     float64
	UsedUnits      float64
	RemainingUnits float64
	AvailableUnits float64
	HasAvailable   bool
	ExpiresAt      int64
}

// zcodeBalanceResult is the aggregated balance.
type zcodeBalanceResult struct {
	Enterprise bool
	Buckets    []zcodeBalanceBucket
	Remaining  float64
	Total      float64
	ExpiresAt  int64
	PlanName   string
}

// zcodeRemoteModel is one upstream catalog entry (builtinModels).
type zcodeRemoteModel struct {
	ID            string
	Name          string
	ContextWindow int
	MaxTokens     int
	SupportsImage bool
	Levels        []string
	DefaultLevel  string
}

// zcodeClaimablePlan is one claimable plan (from `billing/preview` or the
// marketing deliveries; ref ZcodeClaimablePlan).
type zcodeClaimablePlan struct {
	PlanID   string
	Priority float64
	Name     string
	// GrantUnits / UnitType describe the reward (marketing sums ALL same-unit
	// entitlements; preview takes only the first — see zcode_marketing.go).
	GrantUnits float64
	UnitType   string
	// MarketingCampaignID is set only for plans discovered through
	// `GET /api/v1/marketing/touch`; used to report `confirm` after a claim.
	MarketingCampaignID string
}

// zcodeClaimOutcome is one claim attempt.
type zcodeClaimOutcome struct {
	PlanID         string
	Code           int
	OK             bool
	AlreadyClaimed bool
	HTTPStatus     int
	Message        string
	// GrantUnits / UnitType describe what the plan grants (token, not credit —
	// 上游是额度制；前端按 unit 格式化，绝不把 token 当积分汇总).
	GrantUnits float64
	UnitType   string
}

// zcodeGet performs a GET with the zcode header family.
func (m *Manager) zcodeGet(ctx context.Context, cred *ZcodeCredential, endpoint string, captcha *zcodeCaptchaParam) (int, []byte, error) {
	return m.zcodeGetVersion(ctx, cred, endpoint, "", captcha)
}

// zcodeGetVersion is zcodeGet with an optional app-version override (only the
// version-gated paths pass one: marketing touch; ref buildZcodeHeaders).
func (m *Manager) zcodeGetVersion(ctx context.Context, cred *ZcodeCredential, endpoint, appVersion string, captcha *zcodeCaptchaParam) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	headers := zcodeHeaders(cred, false, captcha)
	if appVersion != "" {
		headers["X-ZCode-App-Version"] = appVersion
		headers["User-Agent"] = "ZCode/" + appVersion
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := m.zcodeClientFor().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}

// FetchZcodeBalance queries the per-model token buckets.
func (m *Manager) FetchZcodeBalance(ctx context.Context, cred *ZcodeCredential) (*zcodeBalanceResult, error) {
	status, raw, err := m.zcodeGet(ctx, cred, zcodeBillingBalanceURL, nil)
	if err != nil {
		return nil, fmt.Errorf("zcode: 查询额度失败：%w", err)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("zcode: 查询额度失败（HTTP %d）：%.200s", status, string(raw))
	}
	return zcodeParseBalance(raw)
}

// zcodeParseBalance is the pure parse step (split out for tests).
func zcodeParseBalance(raw []byte) (*zcodeBalanceResult, error) {
	var parsed struct {
		Data *struct {
			DisplayMode string `json:"displayMode"`
			Balances    []struct {
				PlanID         string   `json:"plan_id"`
				ShowName       string   `json:"show_name"`
				UnitType       string   `json:"unit_type"`
				Meter          string   `json:"meter"`
				TotalUnits     *float64 `json:"total_units"`
				UsedUnits      *float64 `json:"used_units"`
				RemainingUnits *float64 `json:"remaining_units"`
				AvailableUnits *float64 `json:"available_units"`
				ExpiresAt      *float64 `json:"expires_at"`
			} `json:"balances"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == nil {
		return nil, fmt.Errorf("zcode: 额度响应无法解析")
	}
	result := &zcodeBalanceResult{}
	if parsed.Data.DisplayMode == "enterprise" {
		// 企业版不下发额度数字 —— 显示成 0 是错的（0 是"已用光"的语义）。
		result.Enterprise = true
		return result, nil
	}
	for _, item := range parsed.Data.Balances {
		bucket := zcodeBalanceBucket{
			PlanID:   item.PlanID,
			ShowName: item.ShowName,
			UnitType: item.UnitType,
			Meter:    item.Meter,
		}
		if item.TotalUnits != nil {
			bucket.TotalUnits = *item.TotalUnits
		}
		if item.UsedUnits != nil {
			bucket.UsedUnits = *item.UsedUnits
		}
		if item.RemainingUnits != nil {
			bucket.RemainingUnits = *item.RemainingUnits
		}
		if item.AvailableUnits != nil {
			bucket.AvailableUnits = *item.AvailableUnits
			bucket.HasAvailable = true
		}
		if item.ExpiresAt != nil {
			bucket.ExpiresAt = int64(*item.ExpiresAt)
		}
		result.Buckets = append(result.Buckets, bucket)
		// 优先用 available（若给了），否则用 remaining（ref 聚合口径）。
		if bucket.HasAvailable {
			result.Remaining += bucket.AvailableUnits
		} else {
			result.Remaining += bucket.RemainingUnits
		}
		result.Total += bucket.TotalUnits
		if bucket.ExpiresAt > 0 && (result.ExpiresAt == 0 || bucket.ExpiresAt < result.ExpiresAt) {
			result.ExpiresAt = bucket.ExpiresAt
		}
	}
	if len(result.Buckets) > 0 {
		result.PlanName = result.Buckets[0].ShowName
	}
	return result, nil
}

// FetchZcodeCaptchaConfig fetches the Aliyun captcha init params (60s TTL in
// the reference; config-fetch failure must not block anything → fallback).
// ⚠️ platform 必须是 `unknown`（实测其他取值一律 400 code 3001）。
func (m *Manager) FetchZcodeCaptchaConfig(ctx context.Context, cred *ZcodeCredential) zcodeCaptchaConfig {
	endpoint := zcodeClientConfigsURL + "?app_version=" + url.QueryEscape(cred.zcodeAppVersion()) + "&platform=unknown"
	status, raw, err := m.zcodeGet(ctx, cred, endpoint, nil)
	if err != nil || status < 200 || status >= 300 {
		return zcodeCaptchaFallback
	}
	var parsed struct {
		Data *struct {
			Configs *struct {
				Captcha *struct {
					Region  string `json:"region"`
					Prefix  string `json:"prefix"`
					SceneID string `json:"sceneId"`
				} `json:"captcha"`
			} `json:"configs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == nil || parsed.Data.Configs == nil ||
		parsed.Data.Configs.Captcha == nil {
		return zcodeCaptchaFallback
	}
	captcha := parsed.Data.Configs.Captcha
	if captcha.Region == "" || captcha.Prefix == "" || captcha.SceneID == "" {
		return zcodeCaptchaFallback
	}
	return zcodeCaptchaConfig{Region: captcha.Region, Prefix: captcha.Prefix, SceneID: captcha.SceneID}
}

// zcodeIsSafeCDNURL 仅放行 https 协议下的 z.ai 及其子域（SSRF 防护，ref 22f3b3eb）。
func zcodeIsSafeCDNURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "z.ai" || strings.HasSuffix(host, ".z.ai")
}

// FetchZcodeModels fetches the upstream model catalog using 4.1.2 version gate
// and merges the optional CDN `builtin_provider_config_json` list (where GLM-5.4
// is published, ref c11dd030/22f3b3eb/3b854201).
func (m *Manager) FetchZcodeModels(ctx context.Context, cred *ZcodeCredential) []zcodeRemoteModel {
	ver := cred.zcodeGatedAppVersionAt(zcodeModelCatalogMinAppVersion)
	endpoint := zcodeClientConfigsURL + "?app_version=" + url.QueryEscape(ver) + "&platform=unknown"
	status, raw, err := m.zcodeGet(ctx, cred, endpoint, nil)
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	models := zcodeParseModels(raw)
	// 并读 data.configs.builtin_provider_config_json 指向的 CDN 清单（SSRF 白名单）。
	var cfgWrap struct {
		Data *struct {
			Configs *struct {
				BuiltinProviderConfigJSON string `json:"builtin_provider_config_json"`
			} `json:"configs"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &cfgWrap) == nil && cfgWrap.Data != nil && cfgWrap.Data.Configs != nil {
		cdnURL := strings.TrimSpace(cfgWrap.Data.Configs.BuiltinProviderConfigJSON)
		if zcodeIsSafeCDNURL(cdnURL) {
			if cdnModels := m.zcodeFetchCDNModels(ctx, cdnURL); len(cdnModels) > 0 {
				seen := map[string]bool{}
				for _, item := range models {
					seen[strings.ToLower(item.ID)] = true
				}
				for _, cm := range cdnModels {
					if !seen[strings.ToLower(cm.ID)] {
						seen[strings.ToLower(cm.ID)] = true
						models = append(models, cm)
					}
				}
				sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
			}
		}
	}
	return models
}

// zcodeFetchCDNModels 解析 z.ai CDN 托管的 builtin_provider_config_json 模型列表。
func (m *Manager) zcodeFetchCDNModels(ctx context.Context, cdnURL string) []zcodeRemoteModel {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, cdnURL, nil)
	if err != nil {
		return nil
	}
	resp, err := m.zcodeClientFor().Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil
	}
	return zcodeParseCDNModels(raw)
}

// zcodeParseCDNModels 从 CDN provider config JSON 提取模型条目，并对 GLM-5.4 校准实测能力值。
func zcodeParseCDNModels(raw []byte) []zcodeRemoteModel {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var out []zcodeRemoteModel
	seen := map[string]bool{}
	collect := func(id, name string, ctxWin, maxOut int, vision bool) {
		id = strings.TrimSpace(id)
		if id == "" || seen[strings.ToLower(id)] {
			return
		}
		seen[strings.ToLower(id)] = true
		if name == "" {
			name = id
		}
		// GLM-5.4 官方客户端实测校准（ref 3b854201，GitHub #222）
		if strings.EqualFold(id, "glm-5.4") {
			if ctxWin <= 0 {
				ctxWin = 524288
			}
			if maxOut <= 0 {
				maxOut = 131072
			}
			vision = true
		}
		if ctxWin <= 0 {
			ctxWin = 200000
		}
		if maxOut <= 0 {
			maxOut = 32768
		}
		out = append(out, zcodeRemoteModel{
			ID:            id,
			Name:          name,
			ContextWindow: ctxWin,
			MaxTokens:     maxOut,
			SupportsImage: vision,
			Levels:        []string{"low", "high", "max"},
			DefaultLevel:  "max",
		})
	}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case []any:
			for _, item := range t {
				walk(item)
			}
		case map[string]any:
			if id, _ := t["modelId"].(string); id != "" {
				name, _ := t["name"].(string)
				cw, _ := t["contextWindow"].(float64)
				mo, _ := t["maxCompletionTokens"].(float64)
				if mo <= 0 {
					mo, _ = t["maxTokens"].(float64)
				}
				vis := false
				if caps, ok := t["capabilities"].(map[string]any); ok {
					vis, _ = caps["vision"].(bool)
				}
				collect(id, name, int(cw), int(mo), vis)
				return
			}
			for _, child := range t {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
}

// ── ZCode 远端模型目录进程内缓存（R12，接入 Product.ModelsFor） ──

var zcodeCatalogCache = struct {
	mu       sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

// InvalidateZcodeCatalogCache 清空 ZCode 远端模型目录缓存。
func InvalidateZcodeCatalogCache() {
	zcodeCatalogCache.mu.Lock()
	zcodeCatalogCache.models = nil
	zcodeCatalogCache.fetched = time.Time{}
	zcodeCatalogCache.failed = false
	zcodeCatalogCache.mu.Unlock()
}

// ZcodeModelsFor 是挂在 Product.ModelsFor 的动态目录入口（远端优先，离线回落静态兜底表）。
func ZcodeModelsFor(m *Manager) ModelTable {
	if m == nil {
		return zcodeFallbackModels()
	}
	zcodeCatalogCache.mu.Lock()
	now := time.Now()
	if len(zcodeCatalogCache.models) > 0 && now.Sub(zcodeCatalogCache.fetched) < 10*time.Minute {
		out := zcodeCatalogCache.models
		zcodeCatalogCache.mu.Unlock()
		return out
	}
	if zcodeCatalogCache.failed && now.Sub(zcodeCatalogCache.fetched) < 30*time.Second {
		zcodeCatalogCache.mu.Unlock()
		return zcodeFallbackModels()
	}
	if zcodeCatalogCache.inflight {
		zcodeCatalogCache.mu.Unlock()
		return zcodeFallbackModels()
	}
	var cred *ZcodeCredential
	for _, acc := range m.Accounts("zcode") {
		if !acc.Enabled {
			continue
		}
		if c, err := m.zcodeCredentialFor(acc.ID); err == nil && c.usable() {
			cred = c
			break
		}
	}
	if cred == nil {
		zcodeCatalogCache.mu.Unlock()
		return zcodeFallbackModels()
	}
	zcodeCatalogCache.inflight = true
	zcodeCatalogCache.mu.Unlock()

	remote := m.FetchZcodeModels(context.Background(), cred)
	var table ModelTable
	for _, rm := range remote {
		note := fmt.Sprintf("ctx %d; max %d", rm.ContextWindow, rm.MaxTokens)
		if rm.SupportsImage {
			note += "; vision"
		}
		if len(rm.Levels) > 0 {
			note += "; efforts " + strings.Join(rm.Levels, "/")
		}
		table = append(table, config.ModelDef{
			ID:        rm.ID,
			Alias:     rm.Name,
			QuotaType: "limited",
			Note:      note,
		})
	}
	zcodeCatalogCache.mu.Lock()
	zcodeCatalogCache.inflight = false
	zcodeCatalogCache.fetched = time.Now()
	zcodeCatalogCache.failed = len(table) == 0
	if len(table) > 0 {
		zcodeCatalogCache.models = table
	}
	kept := zcodeCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	zcodeCatalogCache.mu.Unlock()
	if len(table) > 0 {
		return table
	}
	if len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return zcodeFallbackModels()
}

// zcodeParseModels is the pure parse step.
//
// ⚠️ `data.builtinModels` 有**两种实测形状**：参考实现记录的是「对象（键为
// 序号字串）」`{"0":{…}}`，而本端 2026-10-02 对真实端点抓到的却是**数组**
// `[{…},{…}]`。两种都必须接受（ref 自己也是 `Array.isArray ? raw :
// Object.values(raw)`）—— 只认一种会得到"0 个模型"的假阴性。
func zcodeParseModels(raw []byte) []zcodeRemoteModel {
	var parsed struct {
		Data *struct {
			BuiltinModels json.RawMessage `json:"builtinModels"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == nil {
		return nil
	}
	entries := decodeZcodeCatalogEntries(parsed.Data.BuiltinModels)
	var models []zcodeRemoteModel
	for _, item := range entries {
		id := item.ModelID
		if id == "" {
			id = item.ID
		}
		if id == "" {
			continue
		}
		name := item.Name
		if name == "" {
			name = id
		}
		contextWindow := int(item.ContextWindow)
		if contextWindow <= 0 {
			contextWindow = 200_000
		}
		maxTokens := int(item.MaxCompletionTokens)
		if maxTokens <= 0 {
			maxTokens = int(item.MaxTokens)
		}
		if maxTokens <= 0 {
			maxTokens = 32_768
		}
		model := zcodeRemoteModel{
			ID:            id,
			Name:          name,
			ContextWindow: contextWindow,
			MaxTokens:     maxTokens,
			SupportsImage: item.Capabilities.Vision,
			DefaultLevel:  item.Reasoning.DefaultLevel,
		}
		if len(item.Reasoning.Levels) > 0 {
			keys := make([]string, 0, len(item.Reasoning.Levels))
			for key := range item.Reasoning.Levels {
				keys = append(keys, key)
			}
			model.Levels = zcodeOrderReasoningLevels(keys)
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models
}

// zcodeCatalogEntry is one `builtinModels` entry.
type zcodeCatalogEntry struct {
	ModelID             string  `json:"modelId"`
	ID                  string  `json:"id"`
	Name                string  `json:"name"`
	ContextWindow       float64 `json:"contextWindow"`
	MaxCompletionTokens float64 `json:"maxCompletionTokens"`
	MaxTokens           float64 `json:"maxTokens"`
	Capabilities        struct {
		Vision bool `json:"vision"`
	} `json:"capabilities"`
	Reasoning struct {
		Levels       map[string]any `json:"levels"`
		DefaultLevel string         `json:"defaultLevel"`
	} `json:"reasoning"`
}

// decodeZcodeCatalogEntries accepts both catalog shapes: the live endpoint
// serves an ARRAY (2026-10-02 capture) while the reference implementation
// recorded an OBJECT keyed by ordinal strings — ref itself does
// `Array.isArray(raw) ? raw : Object.values(raw)`.
func decodeZcodeCatalogEntries(raw json.RawMessage) []zcodeCatalogEntry {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []zcodeCatalogEntry
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	byKey := map[string]zcodeCatalogEntry{}
	if err := json.Unmarshal(raw, &byKey); err != nil {
		return nil
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]zcodeCatalogEntry, 0, len(byKey))
	for _, key := range keys {
		out = append(out, byKey[key])
	}
	return out
}

// zcodeOrderReasoningLevels sorts levels into the IDE display order
// (upstream's raw insertion order is low,max,high; the IDE shows low,high,max).
func zcodeOrderReasoningLevels(keys []string) []string {
	order := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, level := range order {
		for _, key := range keys {
			if key == level {
				out = append(out, key)
				seen[key] = true
			}
		}
	}
	for _, key := range keys {
		if !seen[key] {
			out = append(out, key)
		}
	}
	return out
}

// ReportZcodeActivation posts the two client-activity events. ⚠️ 不补这两条，
// `preview` 恒为空 plans[] —— 用户会以为签到坏了（实测）。幂等（服务端按
// device_mid + 日期去重），失败不阻塞。
func (m *Manager) ReportZcodeActivation(ctx context.Context, cred *ZcodeCredential) {
	for _, event := range []string{"app_launch", "app_daily_active"} {
		payload, _ := json.Marshal(map[string]any{
			"event":       event,
			"device_mid":  cred.DeviceMid,
			"platform":    "win32",
			"app_version": cred.zcodeAppVersion(),
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, zcodeEventReportURL, bytes.NewReader(payload))
		if err != nil {
			continue
		}
		for k, v := range zcodeHeaders(cred, true, nil) {
			req.Header.Set(k, v)
		}
		resp, err := m.zcodeClientFor().Do(req)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
	}
}

// FetchZcodeClaimablePlans lists the plans the account can claim right now,
// merging the billing preview with the marketing deliveries (the 1024-style
// campaigns live ONLY in marketing/touch — preview reports an empty array for
// them, indistinguishable from "no campaign today").
// R14 (ref 3e9c7bb / 3d3c22c): preview 失败时仍尝试 marketing，有营销计划则回退返回。
func (m *Manager) FetchZcodeClaimablePlans(ctx context.Context, cred *ZcodeCredential) ([]zcodeClaimablePlan, error) {
	preview, err := m.fetchZcodePreviewPlans(ctx, cred)
	if err != nil {
		marketing := m.FetchZcodeMarketingPlans(ctx, cred)
		if len(marketing) > 0 {
			return zcodeMergeClaimablePlans(nil, marketing), nil
		}
		return nil, err
	}
	// 营销是补充来源：失败一律降级为空（绝不影响 preview 主路径）。
	return zcodeMergeClaimablePlans(preview, m.FetchZcodeMarketingPlans(ctx, cred)), nil
}

// fetchZcodePreviewPlans is the billing/preview source (the original path).
// R14 (ref 3d3c22c / 4ed17e3): 补齐 Authorization Bearer 鉴权头，并对非 0 业务码报错。
func (m *Manager) fetchZcodePreviewPlans(ctx context.Context, cred *ZcodeCredential) ([]zcodeClaimablePlan, error) {
	endpoint := zcodeBillingPreviewURL + "?app_version=" + url.QueryEscape(cred.zcodeAppVersion()) + "&platform=win32"
	status, raw, err := m.zcodeGet(ctx, cred, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("zcode: 查询可领活动失败：%w", err)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("zcode: 查询可领活动失败（HTTP %d）：%.200s", status, string(raw))
	}
	var env struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Msg     string          `json:"msg"`
		Data    *struct {
			Plans json.RawMessage `json:"plans"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("zcode: 查询可领活动响应不是有效 JSON：%w", err)
	}
	if len(env.Code) > 0 {
		cs := strings.Trim(strings.TrimSpace(string(env.Code)), `"`)
		if cs != "" && cs != "0" && cs != "null" {
			detail := firstNonEmpty(strings.TrimSpace(env.Message), strings.TrimSpace(env.Msg), cs)
			return nil, fmt.Errorf("zcode: 查询可领活动失败（code=%s）：%.200s", cs, detail)
		}
	}
	if env.Data != nil && len(env.Data.Plans) > 0 {
		trimmed := strings.TrimSpace(string(env.Data.Plans))
		if trimmed != "null" && !strings.HasPrefix(trimmed, "[") {
			return nil, fmt.Errorf("zcode: 查询可领活动响应 data.plans 非数组")
		}
	}
	return zcodeParseClaimablePlans(raw), nil
}

// zcodeParseClaimablePlans is the pure parse step.
//
// 额度取自 `entitlements[0].grant_units`（plan 顶层没有额度字段）——
// 不读它 ⇒ 面板显示「+0」（ref 2026-10-03 实测）。preview 每个 plan 实测只有
// 一条 entitlement；营销来源另有求和口径，见 zcode_marketing.go。
func zcodeParseClaimablePlans(raw []byte) []zcodeClaimablePlan {
	var parsed struct {
		Data *struct {
			Plans []struct {
				PlanID       string  `json:"plan_id"`
				Priority     float64 `json:"priority"`
				Name         string  `json:"name"`
				Entitlements []struct {
					UnitType   string   `json:"unit_type"`
					GrantUnits *float64 `json:"grant_units"`
				} `json:"entitlements"`
			} `json:"plans"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == nil {
		return nil
	}
	plans := make([]zcodeClaimablePlan, 0, len(parsed.Data.Plans))
	for _, item := range parsed.Data.Plans {
		if strings.TrimSpace(item.PlanID) == "" {
			continue
		}
		plan := zcodeClaimablePlan{PlanID: item.PlanID, Priority: item.Priority, Name: item.Name}
		if len(item.Entitlements) > 0 {
			plan.UnitType = item.Entitlements[0].UnitType
			if item.Entitlements[0].GrantUnits != nil {
				plan.GrantUnits = *item.Entitlements[0].GrantUnits
			}
		}
		plans = append(plans, plan)
	}
	zcodeSortPlansByPriority(plans)
	return plans
}

// ClaimZcodePlan claims one plan. ⚠️ captcha 是一次性的：每个 plan 都必须
// **现产一个新 param**（复用同一 param 在索要验证的窗口里必得 3007）。
func (m *Manager) ClaimZcodePlan(ctx context.Context, cred *ZcodeCredential, planID string, captcha zcodeCaptchaParam) (*zcodeClaimOutcome, error) {
	payload, _ := json.Marshal(map[string]any{"plan_id": planID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, zcodeBillingClaimURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	for k, v := range zcodeHeaders(cred, true, &captcha) {
		req.Header.Set(k, v)
	}
	resp, err := m.zcodeClientFor().Do(req)
	if err != nil {
		return &zcodeClaimOutcome{PlanID: planID, Message: err.Error()}, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		Code    json.RawMessage `json:"code"`
		Msg     string          `json:"msg"`
		Message string          `json:"message"`
	}
	outcome := &zcodeClaimOutcome{PlanID: planID, HTTPStatus: resp.StatusCode}
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if len(parsed.Code) > 0 {
			var num float64
			var str string
			if json.Unmarshal(parsed.Code, &num) == nil {
				outcome.Code = int(num)
			} else if json.Unmarshal(parsed.Code, &str) == nil {
				if n, nerr := strconv.Atoi(strings.TrimSpace(str)); nerr == nil {
					outcome.Code = n
				}
			}
		}
		outcome.Message = parsed.Msg
		if outcome.Message == "" {
			outcome.Message = parsed.Message
		}
	} else {
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(strings.ToLower(trimmed), "<!doctype") || strings.HasPrefix(strings.ToLower(trimmed), "<html") {
			outcome.Message = fmt.Sprintf("上游返回 HTML 风控/网关页（HTTP %d）", resp.StatusCode)
		} else {
			outcome.Message = trimmed
		}
	}
	if outcome.Code == 0 && strings.Contains(strings.ToLower(outcome.Message), "unusual activity") {
		outcome.Code = 3012
	}
	// 1003 = 已领取过（幂等成功，不是错误）。
	outcome.AlreadyClaimed = outcome.Code == 1003
	outcome.OK = resp.StatusCode >= 200 && resp.StatusCode < 300 && (outcome.Code == 0 || outcome.AlreadyClaimed)
	return outcome, nil
}

// zcodeDescribeClaimCode renders the claim business codes into Chinese
// (ref src/zcode-upstream.ts:345-355 的表).
func zcodeDescribeClaimCode(code int) string {
	switch code {
	case 0:
		return "领取成功"
	case 1001:
		return "plan 不存在"
	case 1002:
		return "活动已结束"
	case 1003:
		return "已领取过（幂等）"
	case 1004:
		return "不符合条件"
	case 1005:
		return "名额用完"
	case 3007:
		return "captcha 校验失败（param 无效或已用）"
	case 3012:
		return "触发风控拦截（3012 unusual activity），请检查版本门控或稍后再试"
	default:
		return fmt.Sprintf("未知业务码 %d", code)
	}
}

// ZcodeBalance queries the balance of one account (by id).
func (m *Manager) ZcodeBalance(ctx context.Context, accountID string) (*zcodeBalanceResult, error) {
	cred, err := m.zcodeCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	return m.FetchZcodeBalance(ctx, cred)
}

// ZcodeModels fetches the upstream catalog of one account (nil when the
// account has no usable credential or the fetch fails — callers fall back to
// the static table).
func (m *Manager) ZcodeModels(ctx context.Context, accountID string) []zcodeRemoteModel {
	cred, err := m.zcodeCredentialFor(accountID)
	if err != nil {
		return nil
	}
	return m.FetchZcodeModels(ctx, cred)
}
