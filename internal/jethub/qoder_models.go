package jethub

// Qoder 远端模型目录（`/api/v2/model/list?Encode=1`）与动态模型表来源。
//
// 对齐 ref/src/qoder-catalog.ts 与 qoder-auth.ts：
//   - 通过 WASM `qodercontext_prepareRequest` 生成 `Bearer COSY.<载荷>.<签名>` GET 请求；
//   - 响应先走 `decryptQoderServerResponseOrRaw`（失败即明文，协议约定）；
//   - 合并 `chat` ∪ `app` 场景（按序去重，使 QoDuck/`lmodel` 可见）；
//   - 额外探测桌面 app 身份（10/app/app/app）并仅并入 CLI 缺失的 HungerG（`hmodel`，
//     标 `RequiresAppIdentity: true` 供推理侧切 `session_type=app`）；
//   - 拉取失败或无可用凭据时，安全回落至含 `fast` / `lmodel` / `hmodel` 的增强静态表。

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
	qoderModelListPath      = "/api/v2/model/list?Encode=1"
	qoderCatalogSuccessTTL  = 10 * time.Minute
	qoderCatalogFailureTTL  = 30 * time.Second
	qoderCatalogHTTPTimeout = 15 * time.Second
)

// qoderCatalogScenes 按优先级降序合并的场景键：chat 优先，补 app（含 QoDuck/lmodel）。
var qoderCatalogScenes = []string{"chat", "app"}

// qoderRemoteModel 是远端模型目录归一后的单条模型记录。
type qoderRemoteModel struct {
	ID                  string
	Name                string
	ContextWindow       int
	SupportsImage       bool
	SupportsThinking    bool
	IsFree              bool
	PriceFactor         *float64
	RequiresAppIdentity bool
	Efforts             []string
	DefaultEffort       string
	SupportsDisable     bool
}

// --- 远端目录解析（ref qoder-catalog.ts） ---

// parseQoderContextWindow 从 context_config 档位表或 available_context_windows 取最大档。
func parseQoderContextWindow(entry map[string]any) int {
	maxVal := 0
	scan := func(v any) {
		switch x := v.(type) {
		case float64:
			if !isInf(x) && int(x) > maxVal {
				maxVal = int(x)
			}
		case map[string]any:
			if f, ok := qoderReadFloat(x, "token_count"); ok && int(f) > maxVal {
				maxVal = int(f)
			}
		}
	}
	if cfg, ok := entry["context_config"].(map[string]any); ok {
		for _, v := range cfg {
			scan(v)
		}
		if maxVal > 0 {
			return maxVal
		}
	}
	for _, key := range []string{"available_context_windows", "availableContextWindows"} {
		if arr, ok := entry[key].([]any); ok {
			for _, v := range arr {
				scan(v)
			}
			if maxVal > 0 {
				return maxVal
			}
		}
	}
	return 0
}

// parseQoderRemoteModelEntry 将单条远端模型 JSON 归一为 qoderRemoteModel；
// 停用（enable === false）或缺少 key/display_name 时返回 ok=false。
func parseQoderRemoteModelEntry(raw any) (qoderRemoteModel, bool) {
	entry, ok := raw.(map[string]any)
	if !ok || entry == nil {
		return qoderRemoteModel{}, false
	}
	if en, ok := entry["enable"].(bool); ok && !en {
		return qoderRemoteModel{}, false
	}
	id := firstNonEmpty(jsonStringField(entry, "key"), jsonStringField(entry, "model_key"))
	name := jsonStringField(entry, "display_name")
	if id == "" || name == "" {
		return qoderRemoteModel{}, false
	}
	m := qoderRemoteModel{
		ID:               id,
		Name:             name,
		ContextWindow:    parseQoderContextWindow(entry),
		SupportsImage:    entry["is_vl"] == true,
		SupportsThinking: entry["is_reasoning"] == true,
		IsFree:           entry["is_free"] == true,
	}
	if pf, has := qoderReadFloat(entry, "price_factor"); has {
		v := pf
		m.PriceFactor = &v
	}
	return m, true
}

// parseQoderRemoteModelsForScenes 解析多个场景并按场景顺序去重合并。
// 全部场景均非数组时返回 (nil, false) 表示响应形状非法（与空数组区分）。
func parseQoderRemoteModelsForScenes(body any, scenes []string) ([]qoderRemoteModel, bool) {
	record, ok := body.(map[string]any)
	if !ok || record == nil {
		return nil, false
	}
	if len(scenes) == 0 {
		scenes = qoderCatalogScenes
	}
	var out []qoderRemoteModel
	seen := make(map[string]bool)
	found := false
	for _, scene := range scenes {
		list, ok := record[scene].([]any)
		if !ok {
			continue
		}
		found = true
		for _, item := range list {
			m, ok := parseQoderRemoteModelEntry(item)
			if !ok || seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	if !found {
		return nil, false
	}
	return out, true
}

// mergeQoderAppOnlyModels 把桌面 app 目录中 CLI 缺失的 HungerG（hmodel）单独并入，
// 并标记 RequiresAppIdentity: true（普通模型仍沿用 CLI 身份）。
func mergeQoderAppOnlyModels(cliModels, appModels []qoderRemoteModel) []qoderRemoteModel {
	out := make([]qoderRemoteModel, 0, len(cliModels)+1)
	cliIDs := make(map[string]bool, len(cliModels))
	cliNames := make(map[string]bool, len(cliModels))
	for _, m := range cliModels {
		cliIDs[m.ID] = true
		cliNames[strings.ToLower(strings.TrimSpace(m.Name))] = true
		out = append(out, m)
	}
	for _, m := range appModels {
		nameLower := strings.ToLower(strings.TrimSpace(m.Name))
		if nameLower != "hungerg" && m.ID != "hmodel" {
			continue
		}
		if cliIDs[m.ID] || cliNames[nameLower] {
			continue
		}
		m.RequiresAppIdentity = true
		cliIDs[m.ID] = true
		cliNames[nameLower] = true
		out = append(out, m)
	}
	return out
}

// --- 进程级目录缓存（按 provider 分槽：qoder / qodercn） ---

type qoderCatalogSlot struct {
	models   []qoderRemoteModel
	fetched  time.Time
	failed   bool
	inflight bool
}

var qoderCatalogCache = struct {
	mu    sync.Mutex
	slots map[string]*qoderCatalogSlot
}{
	slots: map[string]*qoderCatalogSlot{},
}

func qoderCatalogSlotLocked(provider string) *qoderCatalogSlot {
	s, ok := qoderCatalogCache.slots[provider]
	if !ok {
		s = &qoderCatalogSlot{}
		qoderCatalogCache.slots[provider] = s
	}
	return s
}

// InvalidateQoderCatalogCache 清空 qoder 与 qodercn 的远端模型目录缓存。
func InvalidateQoderCatalogCache() {
	qoderCatalogCache.mu.Lock()
	defer qoderCatalogCache.mu.Unlock()
	for _, s := range qoderCatalogCache.slots {
		s.models = nil
		s.fetched = time.Time{}
		s.failed = false
	}
}

// InvalidateQoderCatalogCacheFor 仅清空单个 qoder 族产品（qoder / qodercn）的目录缓存。
func InvalidateQoderCatalogCacheFor(provider string) {
	qoderCatalogCache.mu.Lock()
	defer qoderCatalogCache.mu.Unlock()
	if s, ok := qoderCatalogCache.slots[provider]; ok {
		s.models = nil
		s.fetched = time.Time{}
		s.failed = false
	}
}

// qoderCachedRemoteMeta 从远端目录缓存查询单个模型的 meta（含 RequiresAppIdentity）。
func qoderCachedRemoteMeta(provider, id string) (qoderModelMeta, bool) {
	qoderCatalogCache.mu.Lock()
	defer qoderCatalogCache.mu.Unlock()
	s, ok := qoderCatalogCache.slots[provider]
	if !ok || len(s.models) == 0 {
		return qoderModelMeta{}, false
	}
	for _, m := range s.models {
		if m.ID == id {
			ctx := m.ContextWindow
			if ctx <= 0 {
				ctx = 200_000
			}
			return qoderModelMeta{
				Ctx:       ctx,
				Reasoning: m.SupportsThinking,
				Vl:        m.SupportsImage,
				AppOnly:   m.RequiresAppIdentity,
			}, true
		}
	}
	return qoderModelMeta{}, false
}

// qoderFetchRemoteModels 使用 WASM 签名拉取单次 /api/v2/model/list?Encode=1。
func (m *Manager) qoderFetchRemoteModels(
	ctx context.Context,
	provider string,
	cred *QoderCredential,
	metadata map[string]string,
	allowEmpty bool,
) ([]qoderRemoteModel, error) {
	p := qoderProduct(provider)
	if p == nil {
		return nil, fmt.Errorf("jethub: unknown qoder product %q", provider)
	}
	if cred == nil || cred.UID == "" || cred.MachineID == "" || QoderBearerToken(cred) == "" {
		return nil, fmt.Errorf("jethub: %s 凭据缺 uid/machine_id，无法签名目录请求", provider)
	}
	client, err := newQoderEncryptedInferWithMeta(QoderWasmUserInfo{
		UID:                cred.UID,
		SecurityOauthToken: QoderBearerToken(cred),
	}, cred.MachineID, p.EncryptedInferBase, metadata)
	if err != nil {
		return nil, err
	}
	defer client.dispose()

	prepared, err := client.prepareRequest(p.EncryptedInferBase, qoderModelListPath, http.MethodGet, "auth", nil, nil)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, qoderCatalogHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, prepared.URL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range prepared.Headers {
		req.Header.Set(k, v)
	}
	qoderAlignHeaders(req)

	resp, err := m.httpClient(p.ID).Do(req)
	if err != nil {
		return nil, fmt.Errorf("jethub: %s 目录请求失败：%w", provider, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("jethub: %s 目录请求 HTTP %d: %s", provider, resp.StatusCode, snippet)
	}
	plain := decryptQoderServerResponseOrRaw(string(raw))
	var parsed any
	if err := json.Unmarshal([]byte(plain), &parsed); err != nil {
		return nil, fmt.Errorf("jethub: %s 目录 JSON 解析失败：%w", provider, err)
	}
	models, valid := parseQoderRemoteModelsForScenes(parsed, qoderCatalogScenes)
	if !valid {
		return nil, fmt.Errorf("jethub: %s 目录响应形状非法（缺少 chat/app 场景数组）", provider)
	}
	if len(models) == 0 && !allowEmpty {
		return nil, fmt.Errorf("jethub: %s 目录响应为空", provider)
	}
	return models, nil
}

// qoderRemoteModels 返回指定产品（qoder / qodercn）的远端模型目录（带缓存/冷却/并发去重）。
// 失败或无可用凭据时返回 nil，由调用方安全回落增强静态表。
func (m *Manager) qoderRemoteModels(ctx context.Context, provider string) []qoderRemoteModel {
	qoderCatalogCache.mu.Lock()
	slot := qoderCatalogSlotLocked(provider)
	now := time.Now()
	if len(slot.models) > 0 && now.Sub(slot.fetched) < qoderCatalogSuccessTTL {
		models := slot.models
		qoderCatalogCache.mu.Unlock()
		return models
	}
	if slot.failed && now.Sub(slot.fetched) < qoderCatalogFailureTTL {
		qoderCatalogCache.mu.Unlock()
		return nil
	}
	if slot.inflight {
		qoderCatalogCache.mu.Unlock()
		return nil
	}
	// 收集具备完整签名材料（UID + MachineID + Bearer）的启用账号。
	var creds []*QoderCredential
	for _, acc := range m.Accounts(provider) {
		if !acc.Enabled {
			continue
		}
		if c, err := m.qoderCredentialFor(provider, acc.ID); err == nil && c != nil && c.UID != "" && c.MachineID != "" {
			creds = append(creds, c)
		}
	}
	if len(creds) == 0 {
		qoderCatalogCache.mu.Unlock()
		return nil
	}
	slot.inflight = true
	qoderCatalogCache.mu.Unlock()

	var cliModels, appModels []qoderRemoteModel
	var lastErr error
	for _, c := range creds {
		cm, cerr := m.qoderFetchRemoteModels(ctx, provider, c, qoderClientMetadata, false)
		if cerr != nil {
			lastErr = cerr
			continue
		}
		cliModels = cm
		// 第二腿：顺带探测桌面 app 目录，仅并入 CLI 缺失的 HungerG（失败不影响 CLI 目录）。
		if am, aerr := m.qoderFetchRemoteModels(ctx, provider, c, qoderAppClientMetadata, true); aerr == nil {
			appModels = am
		}
		break
	}
	merged := mergeQoderAppOnlyModels(cliModels, appModels)

	qoderCatalogCache.mu.Lock()
	slot = qoderCatalogSlotLocked(provider)
	slot.inflight = false
	slot.fetched = time.Now()
	slot.failed = len(merged) == 0
	if len(merged) > 0 {
		slot.models = merged
	}
	kept := slot.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	qoderCatalogCache.mu.Unlock()

	if len(merged) == 0 {
		if len(kept) > 0 {
			return kept // 旧比没有强：刷新失败保留既有目录
		}
		if lastErr != nil && m.logger != nil {
			m.logger.Warn("[jethub] %s 远端目录拉取失败（回落增强静态表）：%v", provider, lastErr)
		}
		return nil
	}
	return merged
}

// qoderRemoteModelTable 将远端模型列表转成桥接 ModelTable。
func qoderRemoteModelTable(models []qoderRemoteModel) ModelTable {
	out := make(ModelTable, 0, len(models))
	for _, e := range models {
		var parts []string
		if e.ContextWindow > 0 {
			parts = append(parts, fmt.Sprintf("ctx %d", e.ContextWindow))
		}
		if e.IsFree || (e.PriceFactor != nil && *e.PriceFactor == 0) {
			parts = append(parts, "FREE (x0)")
		} else if e.PriceFactor != nil && *e.PriceFactor > 0 {
			parts = append(parts, "x"+formatMultiplier(*e.PriceFactor))
		}
		if e.RequiresAppIdentity {
			parts = append(parts, "app-only")
		}
		out = append(out, config.ModelDef{
			ID:        e.ID,
			Alias:     e.Name,
			Note:      strings.Join(parts, "; "),
			QuotaType: "limited",
		})
	}
	return out
}

// qoderEnhancedFallbackModels 返回带 fast / lmodel (QoDuck) / hmodel (HungerG)
// 增补项的静态兜底表，供离线或远端目录拉取失败时安全回落（无需修改 trae_model.go）。
func qoderEnhancedFallbackModels(provider string) ModelTable {
	base := qoderFallbackModels()
	if provider == "qodercn" {
		base = qoderCNFallbackModels()
	}
	out := make(ModelTable, 0, len(base)+3)
	seen := make(map[string]bool, len(base)+3)
	for _, md := range base {
		seen[md.ID] = true
		out = append(out, md)
	}
	supplements := []config.ModelDef{
		{ID: "fast", Alias: "Fast", Note: "ctx 1000000; x0.8", QuotaType: "limited"},
		{ID: "lmodel", Alias: "QoDuck", Note: "ctx 1000000; FREE (x0); efforts low/high/xhigh; default high", QuotaType: "limited"},
		{ID: "hmodel", Alias: "HungerG", Note: "ctx 1000000; FREE (x0); app-only", QuotaType: "limited"},
	}
	for _, md := range supplements {
		if !seen[md.ID] {
			seen[md.ID] = true
			out = append(out, md)
		}
	}
	return out
}

// QoderModelsFor 返回指定产品（"qoder" 或 "qodercn"）的动态模型表来源（供 Product.ModelsFor 接线）：
// 远端目录优先，失败或无凭据时安全回落含 fast / lmodel / hmodel 的增强静态表。
func QoderModelsFor(provider string) func(*Manager) ModelTable {
	return func(m *Manager) ModelTable {
		if m != nil {
			if models := m.qoderRemoteModels(context.Background(), provider); len(models) > 0 {
				return qoderRemoteModelTable(models)
			}
		}
		return qoderEnhancedFallbackModels(provider)
	}
}

func init() {
	RegisterCatalogInvalidator("qoder", func() { InvalidateQoderCatalogCacheFor("qoder") })
	RegisterCatalogInvalidator("qodercn", func() { InvalidateQoderCatalogCacheFor("qodercn") })
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("qoder", func() { softRefreshQoderSlot("qoder") })
	RegisterCatalogRefresher("qodercn", func() { softRefreshQoderSlot("qodercn") })
}

// softRefreshQoderSlot 标记指定 qoder 族产品目录需要重取但保留既有目录。
func softRefreshQoderSlot(provider string) {
	qoderCatalogCache.mu.Lock()
	defer qoderCatalogCache.mu.Unlock()
	if s, ok := qoderCatalogCache.slots[provider]; ok {
		s.fetched = time.Time{}
		s.failed = false
	}
}
