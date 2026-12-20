package jethub

// Magicrew（超级麦吉 / MagiCrew）远端模型目录与 27 条实测兜底快照。
// 对齐 ref/deepseek-harness-codearts/src/magicrew-catalog.ts & magicrew-product.ts。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

type magicrewFallbackItem struct {
	id    string
	name  string
	ctx   int
	image bool
}

// magicrewFallbackSnapshot 27 条实测模型目录快照（与 ref MAGICREW_FALLBACK_MODELS 一致）。
var magicrewFallbackSnapshot = []magicrewFallbackItem{
	{"deepseek-v4.1-flash", "DeepSeek V4.1 Flash", 1048576, true},
	{"deepseek-v4-flash", "DeepSeek V4 Flash", 1000000, true},
	{"kimi-k3.1-pro", "Kimi K3.1 Pro", 1048576, true},
	{"qwen3.8-max", "Qwen3.8 Max", 1000000, true},
	{"qwen-3.8-flash", "Qwen3.8 Flash", 1048576, true},
	{"qwen3.5-flash", "Qwen3.5 Flash", 1000000, true},
	{"qwen3.5-plus", "Qwen3.5 Plus", 262144, true},
	{"qwen3.6-plus", "Qwen3.6 Plus", 262144, true},
	{"qwen3.7-plus", "Qwen3.7 Plus", 1000000, true},
	{"minimax-m3", "MiniMax M3", 512000, true},
	{"minimax-m3.1-flash", "MiniMax M3.1 Flash", 1000000, true},
	{"minimax-m2.7", "MiniMax M2.7", 262100, true},
	{"minimax-m2.5", "MiniMax M2.5", 204800, true},
	{"minimax-m2.1", "MiniMax M2.1", 204800, true},
	{"glm-5.3", "GLM 5.3", 327680, false},
	{"glm-5.3-flash", "GLM 5.3 Flash", 327680, true},
	{"glm-5.1", "GLM 5.1", 200000, false},
	{"glm-5-turbo", "GLM 5 Turbo", 200000, true},
	{"glm-5", "GLM 5", 204800, false},
	{"glm-4.7", "GLM 4.7", 204800, false},
	{"glm-4.6", "GLM 4.6", 204800, false},
	{"glm-4.5", "GLM 4.5", 131072, false},
	{"mimo-v2.6-flash", "MiMo V2.6 Flash", 1048576, true},
	{"mimo-v2.6-pro", "MiMo V2.6 Pro", 1048576, false},
	{"doubao-seed-2.0-pro", "Seed 2.0 Pro", 256000, true},
	{"doubao-seed-2.0-code", "Seed 2.0 Code", 256000, true},
	{"doubao-seed-2.0-lite", "Seed 2.0 Lite", 256000, true},
}

func magicrewNoteOf(ctxWin int, image bool) string {
	if ctxWin <= 0 {
		ctxWin = 1048576
	}
	note := fmt.Sprintf("ctx %d", ctxWin)
	if image {
		note += "; image"
	}
	note += "; efforts none/high; default high"
	return note
}

func magicrewFallbackModels() ModelTable {
	out := make(ModelTable, 0, len(magicrewFallbackSnapshot))
	for _, it := range magicrewFallbackSnapshot {
		out = append(out, config.ModelDef{
			ID:        it.id,
			Alias:     it.name,
			QuotaType: "limited",
			Note:      magicrewNoteOf(it.ctx, it.image),
		})
	}
	return out
}

type magicrewCatalogSlot struct {
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}

var magicrewCatalogCache = struct {
	mu    sync.Mutex
	slots map[string]*magicrewCatalogSlot
}{
	slots: map[string]*magicrewCatalogSlot{},
}

func init() {
	RegisterCatalogInvalidator("magicrew", func() { InvalidateMagicrewCatalogCacheFor("magicrew") })
	RegisterCatalogInvalidator("magicrewintl", func() { InvalidateMagicrewCatalogCacheFor("magicrewintl") })
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("magicrew", func() { softRefreshMagicrewSlot("magicrew") })
	RegisterCatalogRefresher("magicrewintl", func() { softRefreshMagicrewSlot("magicrewintl") })
}

// softRefreshMagicrewSlot 标记指定站点目录需要重取但保留既有目录。
func softRefreshMagicrewSlot(provider string) {
	magicrewCatalogCache.mu.Lock()
	defer magicrewCatalogCache.mu.Unlock()
	if slot, ok := magicrewCatalogCache.slots[provider]; ok {
		slot.fetched = time.Time{}
		slot.failed = false
	}
}

// InvalidateMagicrewCatalogCacheFor 清空指定 Magicrew 站点的模型目录缓存。
func InvalidateMagicrewCatalogCacheFor(provider string) {
	magicrewCatalogCache.mu.Lock()
	defer magicrewCatalogCache.mu.Unlock()
	if provider == "" {
		magicrewCatalogCache.slots = map[string]*magicrewCatalogSlot{}
		return
	}
	delete(magicrewCatalogCache.slots, provider)
}

// MagicrewModelsFor 返回挂在 Product.ModelsFor 的动态目录入口（5min 成功 / 60s 负缓存，无账号不打公网）。
func MagicrewModelsFor(provider string) func(*Manager) ModelTable {
	return func(m *Manager) ModelTable {
		if m == nil {
			return magicrewFallbackModels()
		}
		magicrewCatalogCache.mu.Lock()
		if magicrewCatalogCache.slots == nil {
			magicrewCatalogCache.slots = map[string]*magicrewCatalogSlot{}
		}
		slot := magicrewCatalogCache.slots[provider]
		if slot == nil {
			slot = &magicrewCatalogSlot{}
			magicrewCatalogCache.slots[provider] = slot
		}
		now := time.Now()
		if len(slot.models) > 0 && now.Sub(slot.fetched) < 5*time.Minute {
			out := slot.models
			magicrewCatalogCache.mu.Unlock()
			return out
		}
		if slot.failed && now.Sub(slot.fetched) < 60*time.Second {
			magicrewCatalogCache.mu.Unlock()
			return magicrewFallbackModels()
		}
		if slot.inflight {
			magicrewCatalogCache.mu.Unlock()
			return magicrewFallbackModels()
		}
		var cred *MagicrewCredential
		var prod *magicrewProduct
		for _, acc := range m.Accounts(provider) {
			if !acc.Enabled {
				continue
			}
			if c, p, err := m.magicrewCredentialFor(acc.ID); err == nil && c != nil && strings.TrimSpace(c.JWT) != "" {
				cred, prod = c, p
				break
			}
		}
		if cred == nil || prod == nil {
			magicrewCatalogCache.mu.Unlock()
			return magicrewFallbackModels()
		}
		slot.inflight = true
		magicrewCatalogCache.mu.Unlock()

		var parsed ModelTable
		if _, env, err := m.magicrewCallJSON(context.Background(), prod, http.MethodGet, magicrewModelsPath, cred.JWT, cred.OrganizationCode, nil); err == nil {
			data, _ := env["data"].(map[string]any)
			rawModels, _ := data["models"].([]any)
			fbByID := map[string]magicrewFallbackItem{}
			for _, it := range magicrewFallbackSnapshot {
				fbByID[it.id] = it
			}
			seen := map[string]bool{}
			for _, item := range rawModels {
				rec, ok := item.(map[string]any)
				if !ok {
					continue
				}
				id := strings.TrimSpace(jsonStringField(rec, "value"))
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				label := strings.TrimSpace(jsonStringField(rec, "label"))
				if label == "" {
					label = id
				}
				vision, _ := rec["vision"].(bool)
				ctxWin := 1048576
				if fb, ok := fbByID[id]; ok {
					ctxWin = fb.ctx
				}
				parsed = append(parsed, config.ModelDef{
					ID:        id,
					Alias:     label,
					QuotaType: "limited",
					Note:      magicrewNoteOf(ctxWin, vision),
				})
			}
		}
		magicrewCatalogCache.mu.Lock()
		slot.inflight = false
		slot.fetched = time.Now()
		slot.failed = len(parsed) == 0
		if len(parsed) > 0 {
			slot.models = parsed
		}
		kept := slot.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
		magicrewCatalogCache.mu.Unlock()
		if len(parsed) > 0 {
			return parsed
		}
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		return magicrewFallbackModels()
	}
}
