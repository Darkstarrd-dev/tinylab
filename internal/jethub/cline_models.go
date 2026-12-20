package jethub

// Cline 远端模型目录（ref src/cline-models.ts）。
//
// 两个端点协同获取：
//   1. `GET {apiBase}/api/v1/ai/cline/recommended-models`（无需认证）：权威 free /
//      recommended / clinePass 集合；
//   2. `GET {apiBase}/api/v1/models`（需认证，有可用凭据时可选并读）：全量模型 id。
//
// 合并顺序：远端 free 在前 → 兜底表（仅保留远端仍认识的条目，剔除已下架免费模型）
// → recommended/clinePass 其余条目 → /models 其余条目。
// 缓存策略：成功 10min / 失败 30s / 并发去重 / 兜底表不缓存。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	clineRecommendedModelsPath = "/api/v1/ai/cline/recommended-models"
	clineCatalogSuccessTTL     = 10 * time.Minute
	clineCatalogFailureTTL     = 30 * time.Second
	clineModelsTimeout         = 20 * time.Second
)

type clineRecommendedEntry struct {
	ID          string
	Name        string
	Description string
}

type clineRecommendedPayload struct {
	Free        []clineRecommendedEntry
	Recommended []clineRecommendedEntry
	ClinePass   []clineRecommendedEntry
}

var clineCatalogCache = struct {
	sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

func init() {
	RegisterCatalogInvalidator("cline", InvalidateClineCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("cline", func() {
		clineCatalogCache.Lock()
		clineCatalogCache.fetched = time.Time{}
		clineCatalogCache.failed = false
		clineCatalogCache.Unlock()
	})
}

// InvalidateClineCatalogCache 清空 Cline 远端模型目录缓存。
func InvalidateClineCatalogCache() {
	clineCatalogCache.Lock()
	clineCatalogCache.models = nil
	clineCatalogCache.fetched = time.Time{}
	clineCatalogCache.failed = false
	clineCatalogCache.Unlock()
}

func clineParseEntryList(raw any) []clineRecommendedEntry {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]clineRecommendedEntry, 0, len(list))
	for _, item := range list {
		rec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := strings.TrimSpace(jsonStringField(rec, "id"))
		if id == "" {
			continue
		}
		out = append(out, clineRecommendedEntry{
			ID:          id,
			Name:        strings.TrimSpace(jsonStringField(rec, "name")),
			Description: strings.TrimSpace(jsonStringField(rec, "description")),
		})
	}
	return out
}

// parseClineRecommendedModels 解析 /api/v1/ai/cline/recommended-models 响应。
// 返回 (parsed, recognizable)：至少有一个 free/recommended/clinePass 数组才算形状可识别。
func parseClineRecommendedModels(raw []byte) (clineRecommendedPayload, bool) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return clineRecommendedPayload{}, false
	}
	_, hasFree := doc["free"].([]any)
	_, hasRec := doc["recommended"].([]any)
	_, hasPass := doc["clinePass"].([]any)
	if !hasFree && !hasRec && !hasPass {
		return clineRecommendedPayload{}, false
	}
	return clineRecommendedPayload{
		Free:        clineParseEntryList(doc["free"]),
		Recommended: clineParseEntryList(doc["recommended"]),
		ClinePass:   clineParseEntryList(doc["clinePass"]),
	}, true
}

// parseClineModelsIDs 解析 /api/v1/models 的 data[].id；data 非数组返回 false。
func parseClineModelsIDs(raw []byte) ([]string, bool) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil, false
	}
	data, ok := doc["data"].([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(data))
	for _, item := range data {
		rec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id := strings.TrimSpace(jsonStringField(rec, "id")); id != "" {
			out = append(out, id)
		}
	}
	return out, true
}

func clineIsFreeID(id string, remoteFree map[string]bool, fb *config.ModelDef) bool {
	if remoteFree[id] {
		return true
	}
	if strings.HasSuffix(id, ":free") || strings.HasPrefix(id, "cline-free/") {
		return true
	}
	if fb != nil && fb.QuotaType == "unlimited" {
		return true
	}
	return false
}

func clineEnsureFreeAlias(name string, isFree bool) string {
	clean := strings.TrimSuffix(strings.TrimSpace(name), " · 免费")
	if isFree {
		return clean + " · 免费"
	}
	return clean
}

func clineNameFromID(id string) string {
	tail := id
	if idx := strings.IndexByte(id, '/'); idx >= 0 {
		tail = id[idx+1:]
	}
	tail = strings.TrimSuffix(tail, ":free")
	parts := strings.Split(tail, "-")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// mergeClineRemoteCatalog 按 ref mergeClineModels 规则合并远端数据与静态兜底元数据。
func mergeClineRemoteCatalog(rec clineRecommendedPayload, remoteIDs []string) ModelTable {
	fallback := clineFallbackModels()
	fbIndex := make(map[string]config.ModelDef, len(fallback))
	for _, f := range fallback {
		fbIndex[f.ID] = f
	}

	remoteFree := make(map[string]bool, len(rec.Free))
	entryIndex := make(map[string]clineRecommendedEntry, len(rec.Free)+len(rec.Recommended)+len(rec.ClinePass))
	allEntries := make([]clineRecommendedEntry, 0, len(rec.Free)+len(rec.Recommended)+len(rec.ClinePass))
	for _, e := range rec.Free {
		remoteFree[e.ID] = true
		entryIndex[e.ID] = e
		allEntries = append(allEntries, e)
	}
	for _, e := range rec.Recommended {
		if _, exists := entryIndex[e.ID]; !exists {
			entryIndex[e.ID] = e
		}
		allEntries = append(allEntries, e)
	}
	for _, e := range rec.ClinePass {
		if _, exists := entryIndex[e.ID]; !exists {
			entryIndex[e.ID] = e
		}
		allEntries = append(allEntries, e)
	}

	var remoteKnown map[string]bool
	if len(allEntries) > 0 {
		remoteKnown = make(map[string]bool, len(allEntries)+len(remoteIDs))
		for _, e := range allEntries {
			remoteKnown[e.ID] = true
		}
		for _, id := range remoteIDs {
			remoteKnown[id] = true
		}
	}

	seen := map[string]bool{}
	out := make(ModelTable, 0, len(allEntries)+len(remoteIDs))
	push := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		fb, hasFB := fbIndex[id]
		var fbPtr *config.ModelDef
		if hasFB {
			fbPtr = &fb
		}
		entry, hasEntry := entryIndex[id]
		isFree := clineIsFreeID(id, remoteFree, fbPtr)

		var baseName string
		switch {
		case hasFB && fb.Alias != "":
			baseName = fb.Alias
		case hasEntry && entry.Name != "":
			baseName = entry.Name
		default:
			baseName = clineNameFromID(id)
		}
		alias := clineEnsureFreeAlias(baseName, isFree)
		quotaType := "limited"
		if isFree {
			quotaType = "unlimited"
		}
		note := ""
		if hasFB {
			note = fb.Note
		} else if isFree {
			note = "free"
		}
		out = append(out, config.ModelDef{
			ID:        id,
			Alias:     alias,
			QuotaType: quotaType,
			Note:      note,
		})
	}

	// 1) 远端权威免费模型排最前。
	for _, e := range rec.Free {
		push(e.ID)
	}
	// 2) 兜底表条目：远端有权威列表时过滤掉已下架模型，仅保留远端仍认识的条目。
	for _, f := range fallback {
		if remoteKnown != nil && !remoteKnown[f.ID] {
			continue
		}
		push(f.ID)
	}
	// 3) recommended / clinePass 其余条目。
	for _, e := range allEntries {
		push(e.ID)
	}
	// 4) /api/v1/models 其余条目放最后。
	for _, id := range remoteIDs {
		push(id)
	}
	return out
}

func (m *Manager) clineFetchRecommended(ctx context.Context) (clineRecommendedPayload, bool, error) {
	tctx, cancel := context.WithTimeout(ctx, clineModelsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, clineProduct.APIBase+clineRecommendedModelsPath, nil)
	if err != nil {
		return clineRecommendedPayload{}, false, err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range clineProduct.ClientHeaders {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("cline").Do(req)
	if err != nil {
		return clineRecommendedPayload{}, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return clineRecommendedPayload{}, false, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return clineRecommendedPayload{}, false, fmt.Errorf("cline: recommended-models HTTP %d", resp.StatusCode)
	}
	parsed, ok := parseClineRecommendedModels(raw)
	if !ok {
		return clineRecommendedPayload{}, false, fmt.Errorf("cline: recommended-models 响应形状不可识别")
	}
	return parsed, true, nil
}

func (m *Manager) clineFetchModelsList(ctx context.Context, cred *ClineCredential) ([]string, bool, error) {
	if cred == nil || cred.AccessToken == "" {
		return nil, false, nil
	}
	tctx, cancel := context.WithTimeout(ctx, clineModelsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, clineProduct.APIBase+clineModelsPath, nil)
	if err != nil {
		return nil, false, err
	}
	for k, v := range clineHeaders(cred, true) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("cline").Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("cline: models HTTP %d", resp.StatusCode)
	}
	ids, ok := parseClineModelsIDs(raw)
	if !ok {
		return nil, false, fmt.Errorf("cline: models 响应形状不可识别")
	}
	return ids, true, nil
}

func (m *Manager) clineFirstEnabledCredential() *ClineCredential {
	for _, acc := range m.Accounts("cline") {
		if !acc.Enabled {
			continue
		}
		raw, ok := m.Credential("cline", acc.CredentialRef)
		if !ok {
			continue
		}
		var cred ClineCredential
		if jsonUnmarshal(raw, &cred) == nil && cred.AccessToken != "" {
			return &cred
		}
	}
	return nil
}

func (m *Manager) clineRemoteModels(ctx context.Context) ModelTable {
	clineCatalogCache.Lock()
	now := time.Now()
	if len(clineCatalogCache.models) > 0 && now.Sub(clineCatalogCache.fetched) < clineCatalogSuccessTTL {
		out := clineCatalogCache.models
		clineCatalogCache.Unlock()
		return out
	}
	if clineCatalogCache.failed && now.Sub(clineCatalogCache.fetched) < clineCatalogFailureTTL {
		clineCatalogCache.Unlock()
		return nil
	}
	if clineCatalogCache.inflight {
		clineCatalogCache.Unlock()
		return nil // 并发去重：后来者回落兜底表
	}
	cred := m.clineFirstEnabledCredential()
	clineCatalogCache.inflight = true
	clineCatalogCache.Unlock()

	// recommended-models 与可选的 /api/v1/models 并发拉取，互不阻塞。
	var (
		rec      clineRecommendedPayload
		recOK    bool
		recErr   error
		ids      []string
		idsOK    bool
		idsErr   error
		fetchWG  sync.WaitGroup
	)
	fetchWG.Add(1)
	go func() {
		defer fetchWG.Done()
		rec, recOK, recErr = m.clineFetchRecommended(ctx)
	}()
	if cred != nil {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			ids, idsOK, idsErr = m.clineFetchModelsList(ctx, cred)
		}()
	}
	fetchWG.Wait()

	hasRemoteData := (recOK && (len(rec.Free)+len(rec.Recommended)+len(rec.ClinePass) > 0)) || (idsOK && len(ids) > 0)
	var table ModelTable
	if hasRemoteData {
		table = mergeClineRemoteCatalog(rec, ids)
	}

	clineCatalogCache.Lock()
	clineCatalogCache.inflight = false
	clineCatalogCache.fetched = time.Now()
	clineCatalogCache.failed = !hasRemoteData
	if hasRemoteData && len(table) > 0 {
		clineCatalogCache.models = table
	}
	kept := clineCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	clineCatalogCache.Unlock()

	if !hasRemoteData && m.logger != nil {
		m.logger.Warn("[jethub] cline 远端模型目录拉取失败（回落兜底表）：rec=%v models=%v", recErr, idsErr)
	}
	if len(table) == 0 && len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return table
}

// ClineModelsFor 是 Product.ModelsFor 的 Cline 动态目录来源：远端优先，离线回落 clineFallbackModels。
func ClineModelsFor(m *Manager) ModelTable {
	if m != nil {
		if remote := m.clineRemoteModels(context.Background()); len(remote) > 0 {
			return remote
		}
	}
	return clineFallbackModels()
}
