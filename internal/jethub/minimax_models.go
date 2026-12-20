package jethub

// MiniMax / MiniMax Intl 远端模型目录（复用已声明常量 minimaxModelsPath = "/mavis/api/v1/models"）。
// 成功 10min / 失败 30s / 并发去重 / 兜底不缓存，离线回落 minimaxFallbackModels()。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

type minimaxCatalogSlot struct {
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}

var minimaxCatalogCache = struct {
	mu    sync.Mutex
	slots map[string]*minimaxCatalogSlot
}{
	slots: map[string]*minimaxCatalogSlot{},
}

func init() {
	RegisterCatalogInvalidator("minimax", func() { InvalidateMinimaxCatalogCacheFor("minimax") })
	RegisterCatalogInvalidator("minimaxintl", func() { InvalidateMinimaxCatalogCacheFor("minimaxintl") })
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("minimax", func() { softRefreshMinimaxSlot("minimax") })
	RegisterCatalogRefresher("minimaxintl", func() { softRefreshMinimaxSlot("minimaxintl") })
}

// softRefreshMinimaxSlot 标记指定站点目录需要重取但保留既有目录。
func softRefreshMinimaxSlot(provider string) {
	minimaxCatalogCache.mu.Lock()
	defer minimaxCatalogCache.mu.Unlock()
	if slot, ok := minimaxCatalogCache.slots[provider]; ok {
		slot.fetched = time.Time{}
		slot.failed = false
	}
}

// InvalidateMinimaxCatalogCacheFor 清空指定 MiniMax 站点的远端目录缓存（空串清全部）。
func InvalidateMinimaxCatalogCacheFor(provider string) {
	minimaxCatalogCache.mu.Lock()
	defer minimaxCatalogCache.mu.Unlock()
	if provider == "" {
		minimaxCatalogCache.slots = map[string]*minimaxCatalogSlot{}
		return
	}
	delete(minimaxCatalogCache.slots, provider)
}

// minimaxRemoteCatalog 是 providers[] 单个条目里目录解析器消费的部分：
// providerId + config.models（**保持 wire key 序**）+ config.model_order。
// encoding/json 的 map 会丢对象插入序，而上游 parseMinimaxModelsPayload 在
// model_order 缺省时回退对象插入序（ref minimax-auth.ts），故用 token 流扫描。
type minimaxRemoteCatalog struct {
	providerID string
	keys       []string         // config.models 的 key 序（模型长名 id）
	vals       []map[string]any // 解码后的 config.models 条目，与 keys 平行
	order      []string         // config.model_order（nil = 缺省）
	seen       map[string]bool  // 扫描期去重（重复 key 容错）
}

// skipJSONValue 跳过 dec 当前位置的下一个完整 JSON 值。
func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	return consumeValueAfterToken(dec, tok)
}

// consumeValueAfterToken 消费一个「首 token 已读出」的 JSON 值的剩余部分
// （标量/null 已消费完；对象/数组消费到收尾 delim）。
func consumeValueAfterToken(dec *json.Decoder, first json.Token) error {
	d, isDelim := first.(json.Delim)
	if !isDelim {
		return nil
	}
	switch d {
	case '{':
		for dec.More() {
			if _, err := dec.Token(); err != nil { // key
				return err
			}
			if err := skipJSONValue(dec); err != nil { // value
				return err
			}
		}
		_, err := dec.Token() // }
		return err
	case '[':
		for dec.More() {
			if err := skipJSONValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // ]
		return err
	}
	return nil
}

// scanMinimaxProviders 扫描原始目录响应，提取每个 providers[] 条目的
// providerId 与 config.models/model_order。结构错误返回 error（调用方按
// 「解析 0 条」处理并留日志）。
func scanMinimaxProviders(raw []byte) ([]minimaxRemoteCatalog, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("catalog payload: expected top-level object")
	}
	var out []minimaxRemoteCatalog
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := keyTok.(string)
		if key != "providers" {
			if err := skipJSONValue(dec); err != nil {
				return nil, err
			}
			continue
		}
		tok, err = dec.Token()
		if err != nil {
			return nil, err
		}
		if d, ok := tok.(json.Delim); !ok || d != '[' {
			return nil, fmt.Errorf("catalog payload: providers is not an array")
		}
		for dec.More() {
			cat, err := scanMinimaxProviderEntry(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, cat)
		}
		if _, err := dec.Token(); err != nil { // 消费 ]
			return nil, err
		}
	}
	if _, err := dec.Token(); err != nil { // 消费 }
		return nil, err
	}
	return out, nil
}

// scanMinimaxProviderEntry 扫描 providers[] 的单个条目对象。
func scanMinimaxProviderEntry(dec *json.Decoder) (minimaxRemoteCatalog, error) {
	var cat minimaxRemoteCatalog
	tok, err := dec.Token()
	if err != nil {
		return cat, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		// 非对象条目：上游 find 跳过 typeof !== 'object' 的条目（空 cat
		// 无 providerID 无 keys，永远不会被选中）。
		return cat, consumeValueAfterToken(dec, tok)
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return cat, err
		}
		key, _ := keyTok.(string)
		switch key {
		case "providerId":
			var v any
			if err := dec.Decode(&v); err != nil {
				return cat, err
			}
			if s, ok := v.(string); ok {
				cat.providerID = s
			}
		case "config":
			if err := scanMinimaxConfig(dec, &cat); err != nil {
				return cat, err
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return cat, err
			}
		}
	}
	if _, err := dec.Token(); err != nil { // 消费 }
		return cat, err
	}
	return cat, nil
}

// scanMinimaxConfig 扫描单个 provider 条目的 config 对象，把 models 与
// model_order 写进 cat（其余键跳过）。
func scanMinimaxConfig(dec *json.Decoder, cat *minimaxRemoteCatalog) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		// config 非对象（含 null）：上游视为无目录，消费完该值继续。
		return consumeValueAfterToken(dec, tok)
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := keyTok.(string)
		switch key {
		case "models":
			if err := scanMinimaxModelsObject(dec, cat); err != nil {
				return err
			}
		case "model_order":
			var v any
			if err := dec.Decode(&v); err != nil {
				return err
			}
			if arr, ok := v.([]any); ok {
				for _, item := range arr {
					if s, ok := item.(string); ok {
						cat.order = append(cat.order, s)
					}
				}
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return err
			}
		}
	}
	if _, err := dec.Token(); err != nil { // 消费 }
		return err
	}
	return nil
}

// scanMinimaxModelsObject 扫描 config.models 对象：key 序即 wire 序（模型
// 长名 id），value 解码为条目对象。条目非对象时跳过（上游 normalizeMinimaxModel
// 对非对象返回 undefined）。
func scanMinimaxModelsObject(dec *json.Decoder, cat *minimaxRemoteCatalog) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		// models 非对象（数组/标量/null）：上游视为无目录。
		return consumeValueAfterToken(dec, tok)
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		id, _ := keyTok.(string)
		id = strings.TrimSpace(id)
		var rawVal json.RawMessage
		if err := dec.Decode(&rawVal); err != nil {
			return err
		}
		// ⚠️ 必须先消费 value 再跳过：解码器位置停在 value 起点，
		// 提前 continue 会让后续 Token() 读到 value 的碎片、流失步。
		if id == "" {
			continue
		}
		if cat.seen == nil {
			cat.seen = map[string]bool{}
		}
		if cat.seen[id] {
			continue // 重复 key（非法 JSON 的容错）：TS Object.entries 天然去重
		}
		cat.seen[id] = true
		var val map[string]any
		if err := json.Unmarshal(rawVal, &val); err != nil {
			continue // 条目非对象：跳过该条（上游同口径）
		}
		cat.keys = append(cat.keys, id)
		cat.vals = append(cat.vals, val)
	}
	_, err = dec.Token() // 消费 }
	return err
}

// minimaxCatalogContextWindow：窗口 = context_window_options 档位表最大档
// 优先，缺省回退 limit.context（ref minimax.ts normalizeMinimaxModel 的实测
// 口径；positiveInt 判据 = 整数且 > 0）。
func minimaxCatalogContextWindow(v map[string]any) int {
	best := 0.0
	if opts, ok := v["context_window_options"].([]any); ok {
		for _, o := range opts {
			f, ok := o.(float64)
			if !ok || f <= 0 || f != math.Trunc(f) {
				continue
			}
			if f > best {
				best = f
			}
		}
	}
	if best == 0 {
		if limit, ok := v["limit"].(map[string]any); ok {
			if f := jsonNumberField(limit, "context"); f > 0 && f == math.Trunc(f) {
				best = f
			}
		}
	}
	return int(best)
}

// parseMinimaxRemoteModels 解析远端目录响应的**真实形状**（ref badd46fa
// src/minimax-auth.ts parseMinimaxModelsPayload）：
//
//	providers[] → providerId=="minimax" 条目 → config.models = 以模型长名 id
//	为 key 的对象（条目 name 是短展示名）+ config.model_order 排序数组。
//
// ID = 对象 key（长名），Alias = 条目 name（缺省回退 key），
// Note = ctx（max(context_window_options, limit.context)）。
// 排序按 model_order（缺省保持对象 wire 序）。
//
// ⚠️ 旧解析器按顶层 models/data JSON 数组解析——真实响应无此形状，恒解析
// 0 条并静默回落兜底表（列表面貌永久冻结）。不要改回去；形状单测
// TestParseMinimaxRemoteModelsRealShape 反向锚定。
func parseMinimaxRemoteModels(raw []byte) ModelTable {
	catalogs, err := scanMinimaxProviders(raw)
	if err != nil || len(catalogs) == 0 {
		return nil
	}
	picked := -1
	for i := range catalogs {
		if catalogs[i].providerID == "minimax" && len(catalogs[i].keys) > 0 {
			picked = i
			break
		}
	}
	if picked < 0 {
		// 容错：minimaxintl 与 minimax 站共享模型命名空间
		// （ref minimax-model-access.ts:16）——找不到 providerId=="minimax"
		// 条目时取首个含 config.models 的条目。
		for i := range catalogs {
			if len(catalogs[i].keys) > 0 {
				picked = i
				break
			}
		}
	}
	if picked < 0 {
		return nil
	}
	cat := &catalogs[picked]
	out := make(ModelTable, 0, len(cat.keys))
	for i, id := range cat.keys {
		v := cat.vals[i]
		alias := strings.TrimSpace(jsonStringField(v, "name"))
		if alias == "" {
			alias = id
		}
		note := ""
		if ctxWin := minimaxCatalogContextWindow(v); ctxWin > 0 {
			note = fmt.Sprintf("ctx %d", ctxWin)
		}
		out = append(out, config.ModelDef{
			ID:        id,
			Alias:     alias,
			QuotaType: "limited",
			Note:      note,
		})
	}
	// 按远端 model_order 排序（ref parseMinimaxModelsPayload）；缺省时保持
	// 对象 wire 序。order 未收录的模型排到末尾且保持相对序（JS 侧同为
	// stable sort + MAX_SAFE_INTEGER 哨兵）。重复项以最后出现为准（Map.set 语义）。
	if len(cat.order) > 0 {
		rank := make(map[string]int, len(cat.order))
		for i, id := range cat.order {
			rank[id] = i
		}
		sort.SliceStable(out, func(a, b int) bool {
			ra, okA := rank[out[a].ID]
			rb, okB := rank[out[b].ID]
			if !okA {
				ra = len(cat.order)
			}
			if !okB {
				rb = len(cat.order)
			}
			return ra < rb
		})
	}
	return out
}

// MinimaxModelsFor 返回挂在 Product.ModelsFor 的动态目录入口。
func MinimaxModelsFor(provider string) func(*Manager) ModelTable {
	return func(m *Manager) ModelTable {
		if m == nil {
			return minimaxFallbackModels()
		}
		minimaxCatalogCache.mu.Lock()
		if minimaxCatalogCache.slots == nil {
			minimaxCatalogCache.slots = map[string]*minimaxCatalogSlot{}
		}
		slot := minimaxCatalogCache.slots[provider]
		if slot == nil {
			slot = &minimaxCatalogSlot{}
			minimaxCatalogCache.slots[provider] = slot
		}
		now := time.Now()
		if len(slot.models) > 0 && now.Sub(slot.fetched) < 10*time.Minute {
			out := slot.models
			minimaxCatalogCache.mu.Unlock()
			return out
		}
		if slot.failed && now.Sub(slot.fetched) < 30*time.Second {
			minimaxCatalogCache.mu.Unlock()
			return minimaxFallbackModels()
		}
		if slot.inflight {
			minimaxCatalogCache.mu.Unlock()
			return minimaxFallbackModels()
		}
		var cred *MinimaxCredential
		for _, acc := range m.Accounts(provider) {
			if !acc.Enabled {
				continue
			}
			if c, err := m.minimaxCredentialFor(acc.ID); err == nil && c != nil && c.AccessToken != "" {
				cred = c
				break
			}
		}
		if cred == nil {
			minimaxCatalogCache.mu.Unlock()
			// Debug（R2）：无凭据回落必须留日志——否则用户无法区分「静态
			// 兜底表（未实时刷新）」与「实时目录」（对齐需求 3 杜绝静默
			// 不更新的意图）。
			if m.logger != nil {
				m.logger.Debug("[jethub] %s 无可用凭据，模型目录回落静态兜底表（未实时刷新）", provider)
			}
			return minimaxFallbackModels()
		}
		slot.inflight = true
		minimaxCatalogCache.mu.Unlock()

		cfg := MinimaxConfigFor(provider)
		region := "cn"
		if provider == "minimaxintl" {
			region = "en"
		}
		endpoint := cfg.APIHost + minimaxModelsPath + "?region=" + region + "&buildEnv=prod"
		_, raw, _, msg, ok := m.minimaxEnvelope(context.Background(), provider, cred, http.MethodGet, endpoint, "")
		var parsed ModelTable
		if ok {
			parsed = parseMinimaxRemoteModels(raw)
		}
		// ⚠️ 失败必须留日志（对齐 ref minimax-auth.ts fetchRawModels 的 warn）：
		// 否则「远端坏了」「远端返回 0 条」「形状不符」全部静默回退兜底表，
		// 用户只看到模型列表不对而无从排查（本次 MiniMax 缺陷的放大因素之一）。
		if m.logger != nil {
			if !ok {
				m.logger.Warn("[jethub] %s 远端模型目录获取失败，已回退兜底表: %s", provider, msg)
			} else if len(parsed) == 0 {
				m.logger.Warn("[jethub] %s 远端模型目录解析出 0 条，已回退兜底表", provider)
			}
		}
		minimaxCatalogCache.mu.Lock()
		slot.inflight = false
		slot.fetched = time.Now()
		slot.failed = len(parsed) == 0
		if len(parsed) > 0 {
			slot.models = parsed
		}
		kept := slot.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
		minimaxCatalogCache.mu.Unlock()
		if len(parsed) > 0 {
			return parsed
		}
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		return minimaxFallbackModels()
	}
}
