package jethub

// ModelScope 远端模型目录（GET {apiBase}/models，按站点 cn/intl 分槽缓存 5min/30s，
// 并过滤实测已下线的 8 条 retired 模型，对齐 ref 70f5d396 / a89ae06c）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// modelscopeRetiredModelIDs 是上游实测已下架/恒 400 has no provider supported 的模型集。
var modelscopeRetiredModelIDs = map[string]bool{
	"deepseek-ai/deepseek-v4.1-flash":     true,
	"deepseek-ai/deepseek-v4-pro":         true,
	"deepseek-ai/deepseek-v4-flash-0731":  true,
	"minimax/minimax-m3":                  true,
	"stepfun-ai/step-3.7-flash":           true,
	"stepfun-ai/step-3.5-flash":           true,
	"qwen/qwen3-235b-a22b":                true,
	"zhipuai/glm-4.5":                     true,
}

func isModelscopeRetired(id string) bool {
	return modelscopeRetiredModelIDs[strings.ToLower(strings.TrimSpace(id))]
}

type modelscopeCatalogSlot struct {
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}

var modelscopeCatalogCache = struct {
	mu    sync.Mutex
	slots map[string]*modelscopeCatalogSlot
}{
	slots: map[string]*modelscopeCatalogSlot{},
}

func init() {
	RegisterCatalogInvalidator("modelscope", InvalidateModelscopeCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	// 槽按 region 划分：全部标记重取，既有目录保留。
	RegisterCatalogRefresher("modelscope", func() {
		modelscopeCatalogCache.mu.Lock()
		for _, slot := range modelscopeCatalogCache.slots {
			slot.fetched = time.Time{}
			slot.failed = false
		}
		modelscopeCatalogCache.mu.Unlock()
	})
}

// InvalidateModelscopeCatalogCache 清空魔搭远端模型目录缓存。
func InvalidateModelscopeCatalogCache() {
	modelscopeCatalogCache.mu.Lock()
	modelscopeCatalogCache.slots = map[string]*modelscopeCatalogSlot{}
	modelscopeCatalogCache.mu.Unlock()
}

func (m *Manager) modelscopeFetchRemote(ctx context.Context, cred *ModelscopeCredential) ModelTable {
	site := modelscopeSiteOf(cred.Region)
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, site.APIBase+"/models", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpClient("modelscope").Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Data) == 0 {
		return nil
	}
	// 用静态兜底表给远端仍认识的模型补元数据（Alias/Note），不复活已下架项。
	fbByID := map[string]config.ModelDef{}
	for _, md := range modelscopeFallbackModels() {
		fbByID[strings.ToLower(md.ID)] = md
	}
	seen := map[string]bool{}
	var out ModelTable
	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || isModelscopeRetired(id) || seen[strings.ToLower(id)] {
			continue
		}
		seen[strings.ToLower(id)] = true
		if fb, ok := fbByID[strings.ToLower(id)]; ok {
			fb.ID = id
			out = append(out, fb)
			continue
		}
		out = append(out, config.ModelDef{ID: id, QuotaType: "limited"})
	}
	return out
}

// ModelscopeModelsFor 是挂在 Product.ModelsFor 的动态目录入口（按 cn/intl 合并去重）。
func ModelscopeModelsFor(m *Manager) ModelTable {
	if m == nil {
		return modelscopeFallbackModels()
	}
	byRegion := map[string]*ModelscopeCredential{}
	order := []string{}
	for _, acc := range m.Accounts("modelscope") {
		if !acc.Enabled {
			continue
		}
		if cred, err := m.modelscopeCredentialFor(acc.ID); err == nil && cred != nil && cred.AccessToken != "" {
			rk := normalizeModelscopeRegion(cred.Region)
			if _, seen := byRegion[rk]; !seen {
				byRegion[rk] = cred
				order = append(order, rk)
			}
		}
	}
	if len(order) == 0 {
		return modelscopeFallbackModels()
	}
	var merged ModelTable
	seen := map[string]bool{}
	for _, rk := range order {
		list := m.modelscopeModelsForRegion(context.Background(), rk, byRegion[rk])
		for _, md := range list {
			key := strings.ToLower(md.ID)
			if !seen[key] {
				seen[key] = true
				merged = append(merged, md)
			}
		}
	}
	if len(merged) > 0 {
		return merged
	}
	return modelscopeFallbackModels()
}

func (m *Manager) modelscopeModelsForRegion(ctx context.Context, rk string, cred *ModelscopeCredential) ModelTable {
	modelscopeCatalogCache.mu.Lock()
	if modelscopeCatalogCache.slots == nil {
		modelscopeCatalogCache.slots = map[string]*modelscopeCatalogSlot{}
	}
	slot := modelscopeCatalogCache.slots[rk]
	if slot == nil {
		slot = &modelscopeCatalogSlot{}
		modelscopeCatalogCache.slots[rk] = slot
	}
	now := time.Now()
	if len(slot.models) > 0 && now.Sub(slot.fetched) < 5*time.Minute {
		out := slot.models
		modelscopeCatalogCache.mu.Unlock()
		return out
	}
	if slot.failed && now.Sub(slot.fetched) < 30*time.Second {
		modelscopeCatalogCache.mu.Unlock()
		return nil
	}
	if slot.inflight {
		modelscopeCatalogCache.mu.Unlock()
		return nil
	}
	slot.inflight = true
	modelscopeCatalogCache.mu.Unlock()

	remote := m.modelscopeFetchRemote(ctx, cred)
	modelscopeCatalogCache.mu.Lock()
	slot.inflight = false
	slot.fetched = time.Now()
	slot.failed = len(remote) == 0
	if len(remote) > 0 {
		slot.models = remote
	}
	kept := slot.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	modelscopeCatalogCache.mu.Unlock()
	if len(remote) == 0 && len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return remote
}
