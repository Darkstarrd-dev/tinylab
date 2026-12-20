package jethub

// OpenCode 远端模型目录（GET https://opencode.ai/inference/openai/v1/models，
// 5min 成功 / 30s 失败 / 并发去重 / 兜底不缓存，离线回落 opencodeModels）。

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

var opencodeCatalogCache = struct {
	mu       sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

func init() {
	RegisterCatalogInvalidator("opencode", InvalidateOpencodeCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("opencode", func() {
		opencodeCatalogCache.mu.Lock()
		opencodeCatalogCache.fetched = time.Time{}
		opencodeCatalogCache.failed = false
		opencodeCatalogCache.mu.Unlock()
	})
}

// InvalidateOpencodeCatalogCache 清空 OpenCode 远端模型目录缓存。
func InvalidateOpencodeCatalogCache() {
	opencodeCatalogCache.mu.Lock()
	opencodeCatalogCache.models = nil
	opencodeCatalogCache.fetched = time.Time{}
	opencodeCatalogCache.failed = false
	opencodeCatalogCache.mu.Unlock()
}

// OpencodeModelsFor 是挂在 Product.ModelsFor 的动态目录入口。
func OpencodeModelsFor(m *Manager) ModelTable {
	if m == nil {
		return opencodeModels
	}
	opencodeCatalogCache.mu.Lock()
	now := time.Now()
	if len(opencodeCatalogCache.models) > 0 && now.Sub(opencodeCatalogCache.fetched) < 5*time.Minute {
		out := opencodeCatalogCache.models
		opencodeCatalogCache.mu.Unlock()
		return out
	}
	if opencodeCatalogCache.failed && now.Sub(opencodeCatalogCache.fetched) < 30*time.Second {
		opencodeCatalogCache.mu.Unlock()
		return opencodeModels
	}
	if opencodeCatalogCache.inflight {
		opencodeCatalogCache.mu.Unlock()
		return opencodeModels
	}
	// 无可用账号时不打公网（保持单测与未启用安装安静）
	var apiKey string
	for _, a := range m.Accounts("opencode") {
		if !a.Enabled {
			continue
		}
		if cred, _, err := m.opencodeCredentialFor(a.ID); err == nil && cred != nil && cred.APIKey != "" {
			apiKey = cred.APIKey
			if !isAnonymousOpencodeKey(apiKey) {
				break
			}
		}
	}
	if apiKey == "" {
		opencodeCatalogCache.mu.Unlock()
		return opencodeModels
	}
	opencodeCatalogCache.inflight = true
	opencodeCatalogCache.mu.Unlock()

	tctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, opencodeBaseURL+"/openai/v1/models", nil)
	var out ModelTable
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("User-Agent", opencodeDefaultUA)
		req.Header.Set("Accept", "application/json")
		if resp, rerr := m.httpClient("opencode").Do(req); rerr == nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
				var parsed struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &parsed) == nil && len(parsed.Data) > 0 {
					fbByID := map[string]config.ModelDef{}
					for _, md := range opencodeModels {
						fbByID[md.ID] = md
					}
					seen := map[string]bool{}
					for _, item := range parsed.Data {
						id := strings.TrimSpace(item.ID)
						if id == "" || seen[id] {
							continue
						}
						seen[id] = true
						if fb, ok := fbByID[id]; ok {
							out = append(out, fb)
							continue
						}
						isFree := isFreeOpencodeModel(id) || strings.HasSuffix(id, "-free")
						qt := "limited"
						alias := id
						if isFree {
							qt = "unlimited"
							alias = id + " · 免费"
						}
						out = append(out, config.ModelDef{ID: id, Alias: alias, QuotaType: qt, Note: "ctx 262144"})
					}
				}
			}
		}
	}
	opencodeCatalogCache.mu.Lock()
	opencodeCatalogCache.inflight = false
	opencodeCatalogCache.fetched = time.Now()
	opencodeCatalogCache.failed = len(out) == 0
	if len(out) > 0 {
		opencodeCatalogCache.models = out
	}
	kept := opencodeCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	opencodeCatalogCache.mu.Unlock()
	if len(out) > 0 {
		return out
	}
	if len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return opencodeModels
}
