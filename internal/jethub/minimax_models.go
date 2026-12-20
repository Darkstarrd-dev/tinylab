package jethub

// MiniMax / MiniMax Intl 远端模型目录（复用已声明常量 minimaxModelsPath = "/mavis/api/v1/models"）。
// 成功 10min / 失败 30s / 并发去重 / 兜底不缓存，离线回落 minimaxFallbackModels()。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

func parseMinimaxRemoteModels(payload map[string]any) ModelTable {
	data := unwrapEnvelopeData(payload)
	var rawList []any
	if list, ok := data["models"].([]any); ok {
		rawList = list
	} else if list, ok := data["data"].([]any); ok {
		rawList = list
	} else if list, ok := payload["models"].([]any); ok {
		rawList = list
	}
	if len(rawList) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out ModelTable
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := firstNonEmpty(jsonStringField(m, "id"), jsonStringField(m, "model_id"), jsonStringField(m, "model"), jsonStringField(m, "name"))
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := firstNonEmpty(jsonStringField(m, "display_name"), jsonStringField(m, "name"), id)
		ctxWin := int(jsonNumberField(m, "context_window"))
		if ctxWin <= 0 {
			ctxWin = int(jsonNumberField(m, "context_length"))
		}
		note := ""
		if ctxWin > 0 {
			note = fmt.Sprintf("ctx %d", ctxWin)
		}
		out = append(out, config.ModelDef{
			ID:        id,
			Alias:     name,
			QuotaType: "limited",
			Note:      note,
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
		payload, _, _, ok := m.minimaxEnvelope(context.Background(), provider, cred, http.MethodGet, endpoint, "")
		var parsed ModelTable
		if ok && payload != nil {
			parsed = parseMinimaxRemoteModels(payload)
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
		// 保持 json import 干净使用
		_ = json.Valid(nil)
		return minimaxFallbackModels()
	}
}
