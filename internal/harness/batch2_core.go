// batch2_core.go — Harness Batch 2 新增核心网关路由与资源管理工具实现。
//
// 覆盖 4 个模块的 14 个工具（REST + MCP 双协议共享）：
//   - Providers：provider_reorder / provider_validate / provider_bind_local_engine
//   - API Keys：key_state / key_activate
//   - Combos：combo_cleanup / combo_speed_test / combo_speed_results
//   - QuickSlots：quickslot_select / quickslot_cleanup / quickslot_preset_list /
//     quickslot_preset_save / quickslot_preset_apply / quickslot_preset_delete
//
// 所有明文只写不读红线：
//   - provider_validate：临时 apiKey 绝不回显在响应体、错误消息、日志或 Trace 中。
//   - key_state：绝不返回明文 Key，仅返回 ID / 掩码 / 指纹 / 运行态。
//   - provider_reorder：返回脱敏后的 []ProviderDTO。
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/combos"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/outbound"
	"github.com/tinylab/tinylab/internal/urlutil"
)

// redactSecret 将文本中的明文密钥替换为 ***，防止在响应、错误消息或日志中泄露。
func redactSecret(s, secret string) string {
	if s == "" || secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "***")
}

// ---------------------------------------------------------------------------
// 3.1 Providers 模块（3 项）
// ---------------------------------------------------------------------------

// ProviderReorderRequest 是 provider_reorder 的请求体。
type ProviderReorderRequest struct {
	ID    string `json:"id,omitempty"`
	Index int    `json:"index"`
}

// ProviderValidateRequest 是 provider_validate 的请求体。
// APIKey 仅用于本次连通性探测，绝不落盘、绝不回显。
type ProviderValidateRequest struct {
	BaseURL      string `json:"baseUrl"`
	APIKey       string `json:"apiKey"`
	ModelID      string `json:"modelId,omitempty"`
	UseProxy     bool   `json:"useProxy,omitempty"`
	AllowPrivate bool   `json:"allowPrivate,omitempty"`
}

// ProviderValidateResponse 是 provider_validate 的响应体（不含 apiKey）。
type ProviderValidateResponse struct {
	Valid  bool   `json:"valid"`
	Method string `json:"method,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ProviderBindLocalEngineRequest 是 provider_bind_local_engine 的请求体。
type ProviderBindLocalEngineRequest struct {
	ID       string `json:"id,omitempty"`
	EngineID string `json:"engineId"`
}

// ProviderReorder 按目标索引（1-based 显示序）重排 Provider 并持久化。
func (s *Service) ProviderReorder(id string, targetIndex int) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "provider id is required")
	}
	p, ok := s.deps.Reg.GetProvider(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+id+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	if err := s.deps.Reg.ReorderProvider(id, targetIndex); err != nil {
		return nil, NewAPIError(ErrCodeValidation, err.Error())
	}
	if err := s.saveConfigAndReload(); err != nil {
		return nil, err
	}
	providers, apiErr := s.ProviderList()
	if apiErr != nil {
		return nil, apiErr
	}
	s.logf("provider reordered: %s -> index %d", id, targetIndex)
	return map[string]any{
		"ok":        true,
		"providers": providers,
	}, nil
}

// ProviderValidate 校验未落盘的 Provider 配置连通性（不写入配置、不回显明文 apiKey）。
// REST/MCP 对外入口必须通过 ProviderValidateApproved 调用以执行动态风险审批与 readOnly 守卫。
func (s *Service) ProviderValidate(ctx context.Context, req ProviderValidateRequest) (*ProviderValidateResponse, *APIError) {
	baseURL := strings.TrimSpace(req.BaseURL)
	apiKey := req.APIKey
	if baseURL == "" || strings.TrimSpace(apiKey) == "" {
		return nil, NewAPIError(ErrCodeValidation, "baseUrl and apiKey are required")
	}
	if IsRedactedSecretPlaceholder(apiKey) {
		return nil, NewAPIError(ErrCodeValidation, "apiKey looks like a redacted placeholder (e.g. *** or sk-******); provide the full plaintext API key")
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return nil, NewAPIError(ErrCodeValidation, "baseUrl must be an http(s) URL")
	}

	ok, release := s.acquireSlot()
	if !ok {
		return nil, NewAPIError(ErrCodeRateLimited, "too many concurrent probe/invoke operations")
	}
	defer release()

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	modelsURL := urlutil.BuildUpstreamURL(baseURL, "/v1/models")
	u, err := outbound.ValidateURL(modelsURL)
	if err != nil {
		return &ProviderValidateResponse{
			Valid: false,
			Error: "blocked baseUrl: " + redactSecret(err.Error(), apiKey),
		}, nil
	}
	// 即使开启 useProxy，只要未显式允许私网，也必须对目标主机执行私网/回环拦截。
	if !req.AllowPrivate {
		if err := (outbound.Policy{AllowPrivate: false}).CheckHost(probeCtx, u.Hostname()); err != nil {
			return &ProviderValidateResponse{
				Valid: false,
				Error: "blocked baseUrl: " + redactSecret(err.Error(), apiKey),
			}, nil
		}
	}

	client := s.validationHTTPClient(config.Provider{
		UseProxy:            req.UseProxy,
		AllowPrivateNetwork: req.AllowPrivate,
	})

	httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return &ProviderValidateResponse{
			Valid: false,
			Error: "invalid URL: " + redactSecret(err.Error(), apiKey),
		}, nil
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(httpReq)
	if err != nil {
		return &ProviderValidateResponse{
			Valid: false,
			Error: "request failed: " + redactSecret(err.Error(), apiKey),
		}, nil
	}
	resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return &ProviderValidateResponse{Valid: true, Method: "models"}, nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &ProviderValidateResponse{
			Valid: false,
			Error: fmt.Sprintf("authentication failed (status %s)", http.StatusText(resp.StatusCode)),
		}, nil
	}

	if modelID := strings.TrimSpace(req.ModelID); modelID != "" {
		chatURL := urlutil.BuildUpstreamURL(baseURL, "/v1/chat/completions")
		payloadBytes, _ := json.Marshal(map[string]any{
			"model":      modelID,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
			"max_tokens": 16,
			"stream":     false,
		})
		chatReq, err := http.NewRequestWithContext(probeCtx, http.MethodPost, chatURL, strings.NewReader(string(payloadBytes)))
		if err != nil {
			return &ProviderValidateResponse{
				Valid: false,
				Error: "invalid URL: " + redactSecret(err.Error(), apiKey),
			}, nil
		}
		chatReq.Header.Set("Content-Type", "application/json")
		chatReq.Header.Set("Authorization", "Bearer "+apiKey)

		chatResp, err := client.Do(chatReq)
		if err != nil {
			return &ProviderValidateResponse{
				Valid: false,
				Error: "chat request failed: " + redactSecret(err.Error(), apiKey),
			}, nil
		}
		chatResp.Body.Close()

		if chatResp.StatusCode == http.StatusUnauthorized || chatResp.StatusCode == http.StatusForbidden {
			return &ProviderValidateResponse{
				Valid: false,
				Error: fmt.Sprintf("authentication failed (status %s)", http.StatusText(chatResp.StatusCode)),
			}, nil
		}
		if chatResp.StatusCode >= 200 && chatResp.StatusCode < 300 {
			return &ProviderValidateResponse{Valid: true, Method: "chat"}, nil
		}
		return &ProviderValidateResponse{
			Valid: false,
			Error: fmt.Sprintf("upstream chat returned status %s", http.StatusText(chatResp.StatusCode)),
		}, nil
	}

	return &ProviderValidateResponse{
		Valid: false,
		Error: fmt.Sprintf("upstream returned status %s", http.StatusText(resp.StatusCode)),
	}, nil
}

// validationHTTPClient 构建 provider_validate 专用客户端：
//   - 直连路径强制走 outbound.Policy.Client()（DialContext IP 钉选 + CheckRedirect 逐跳重检）；
//   - 代理路径复用 Proxy.ManagementClient 的 Transport，并挂载 CheckRedirect 逐跳重检与 15s 超时。
func (s *Service) validationHTTPClient(p config.Provider) *http.Client {
	return s.outboundHTTPClient(p, p.AllowPrivateNetwork, 15*time.Second)
}

// speedTestHTTPClient 构建 combo_speed_test 专用客户端：
// 不设 15s 短硬截断（Timeout=0，由单模型 30s modelCtx 与总 60s probeCtx 驱动），
// 且直连路径严格遵守 outbound.Policy 私网策略与重定向/DNS-Rebinding 防护。
func (s *Service) speedTestHTTPClient(p config.Provider) *http.Client {
	return s.outboundHTTPClient(p, p.PrivateNetworkAllowed(), 0)
}

func (s *Service) outboundHTTPClient(p config.Provider, allowPrivate bool, timeout time.Duration) *http.Client {
	policy := outbound.Policy{AllowPrivate: allowPrivate, Timeout: timeout}
	if p.UseProxy && s.deps.Proxy != nil {
		if c := s.deps.Proxy.ManagementClient(p); c != nil {
			return &http.Client{
				Transport:     c.Transport,
				Timeout:       timeout,
				CheckRedirect: policy.CheckRedirect(),
			}
		}
	}
	return policy.Client()
}

func localEngineBaseURL(spec config.EngineSpec) string {
	host := strings.TrimSpace(spec.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d", host, spec.Port)
}

// precheckLocalEngineBinding 在审批弹窗前校验 Provider/Engine 存在性与绑定冲突。
func (s *Service) precheckLocalEngineBinding(providerID, engineID string) (*config.Provider, config.EngineSpec, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, config.EngineSpec{}, err
	}
	providerID = strings.TrimSpace(providerID)
	engineID = strings.TrimSpace(engineID)
	if providerID == "" || engineID == "" {
		return nil, config.EngineSpec{}, NewAPIError(ErrCodeValidation, "provider id and engineId are required")
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, config.EngineSpec{}, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, config.EngineSpec{}, err
	}
	if !p.IsLocalEngine() {
		return nil, config.EngineSpec{}, NewAPIError(ErrCodeValidation, "provider is not a local engine provider")
	}
	cfg := s.deps.Reg.Config()
	spec, ok := cfg.LocalEngines.Engines[engineID]
	if !ok {
		return nil, config.EngineSpec{}, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
	}
	if spec.ProviderID != "" && spec.ProviderID != providerID {
		return nil, config.EngineSpec{}, NewAPIError(ErrCodeConflict, fmt.Sprintf("local engine %q is already bound to provider %s", engineID, spec.ProviderID))
	}
	for id, other := range cfg.LocalEngines.Engines {
		if id != engineID && other.ProviderID == providerID {
			return nil, config.EngineSpec{}, NewAPIError(ErrCodeConflict, fmt.Sprintf("provider %s is already bound to local engine %q", providerID, id))
		}
	}
	return p, spec, nil
}

// ProviderBindLocalEngine 将 local-engine Provider 绑定到指定本地引擎（不启停引擎）。
func (s *Service) ProviderBindLocalEngine(providerID, engineID string) (map[string]any, *APIError) {
	providerID = strings.TrimSpace(providerID)
	engineID = strings.TrimSpace(engineID)
	p, spec, apiErr := s.precheckLocalEngineBinding(providerID, engineID)
	if apiErr != nil {
		return nil, apiErr
	}
	if s.deps.SaveConfig == nil {
		return nil, NewAPIError(ErrCodeInternal, "config persistence is not wired")
	}
	// 在 cfg 深拷贝副本内原子合并 Providers 与 LocalEngines 更新，落盘成功后再 Reload。
	cfg := s.deps.Reg.Config()
	if p.BaseURL == "" {
		baseURL := localEngineBaseURL(spec)
		for i := range cfg.Providers {
			if cfg.Providers[i].ID == providerID {
				cfg.Providers[i].BaseURL = baseURL
				break
			}
		}
	}
	if cfg.LocalEngines.Engines == nil {
		cfg.LocalEngines.Engines = make(map[string]config.EngineSpec)
	}
	spec = cfg.LocalEngines.Engines[engineID]
	spec.ProviderID = providerID
	cfg.LocalEngines.Engines[engineID] = spec
	if err := s.deps.SaveConfig(&cfg); err != nil {
		return nil, NewAPIError(ErrCodeInternal, "failed to save config: "+err.Error())
	}
	s.deps.Reg.Reload(&cfg)
	if s.deps.LocalEnginesApplyFn != nil {
		s.deps.LocalEnginesApplyFn(cfg.LocalEngines)
	}
	updated, _ := s.deps.Reg.GetProvider(providerID)
	dto := s.providerDTO(*updated, false)
	s.logf("provider bound to local engine: %s -> %s", providerID, engineID)
	return map[string]any{
		"ok":              true,
		"localEngineId":   engineID,
		"restartRequired": s.deps.LocalEnginesApplyFn == nil,
		"provider":        dto,
	}, nil
}

// ---------------------------------------------------------------------------
// 3.2 API Keys 模块（2 项）
// ---------------------------------------------------------------------------

// KeyStateDTO 是单 Key 运行态视图，绝不含明文 Key。
type KeyStateDTO struct {
	ProviderID   string            `json:"providerId"`
	KeyID        string            `json:"keyId"`
	MaskedKey    string            `json:"maskedKey"`
	Fingerprint  string            `json:"fingerprint"`
	IsActive     bool              `json:"isActive"`
	Status       string            `json:"status"`
	BackoffLevel int               `json:"backoffLevel"`
	InFlight     int               `json:"inFlight"`
	ConsecCount  int               `json:"consecCount"`
	LastUsedAt   string            `json:"lastUsedAt,omitempty"`
	ModelLocks   map[string]string `json:"modelLocks"`
	ModelStatus  map[string]string `json:"modelStatus"`
	ModelErrors  map[string]string `json:"modelErrors"`
	LastError    string            `json:"lastError"`
}

func findProviderKey(p *config.Provider, keyID string) (config.Key, bool) {
	for _, k := range p.Keys {
		if k.ID == keyID {
			return k, true
		}
	}
	return config.Key{}, false
}

// KeyState 返回单 Key 的冷却/锁定/失败次数等运行态信息（严禁返回明文 Key）。
func (s *Service) KeyState(providerID, keyID string) (*KeyStateDTO, *APIError) {
	providerID = strings.TrimSpace(providerID)
	keyID = strings.TrimSpace(keyID)
	if providerID == "" || keyID == "" {
		return nil, NewAPIError(ErrCodeValidation, "providerId and keyId are required")
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	k, ok := findProviderKey(p, keyID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "key "+keyID+" not found on provider "+providerID)
	}
	out := &KeyStateDTO{
		ProviderID:  providerID,
		KeyID:       k.ID,
		MaskedKey:   maskKey(k.Key),
		Fingerprint: keyFingerprint(k.Key),
		IsActive:    k.IsActive,
		Status:      "active",
		ModelLocks:  map[string]string{},
		ModelStatus: map[string]string{},
		ModelErrors: map[string]string{},
	}
	ks := s.deps.Reg.GetKeyState(providerID, keyID)
	if ks == nil {
		return out, nil
	}
	ks.Lock()
	defer ks.Unlock()

	now := time.Now()
	active := true
	out.BackoffLevel = ks.BackoffLevel
	out.InFlight = ks.InFlight
	out.ConsecCount = ks.ConsecCount
	if !ks.LastUsedAt.IsZero() {
		out.LastUsedAt = ks.LastUsedAt.Format(time.RFC3339)
	}
	models := make([]string, 0, len(ks.ModelLocks))
	for m := range ks.ModelLocks {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		t := ks.ModelLocks[m]
		out.ModelLocks[m] = t.Format(time.RFC3339)
		st := ks.ModelStatus[m]
		if st == "" {
			st = "cooldown"
		}
		out.ModelStatus[m] = st
		if now.Before(t) {
			active = false
		}
		if errMsg, exists := ks.ModelErrors[m]; exists {
			redacted := redactSecret(errMsg, k.Key)
			out.ModelErrors[m] = redacted
			if out.LastError == "" && redacted != "" {
				out.LastError = redacted
			}
		}
	}
	if !active {
		out.Status = "cooldown"
	}
	return out, nil
}

// KeyActivate 手动重置单 Key 的冷却状态并钉选为当前活跃 Key。
func (s *Service) KeyActivate(providerID, keyID string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	providerID = strings.TrimSpace(providerID)
	keyID = strings.TrimSpace(keyID)
	if providerID == "" || keyID == "" {
		return nil, NewAPIError(ErrCodeValidation, "providerId and keyId are required")
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	k, ok := findProviderKey(p, keyID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "key "+keyID+" not found on provider "+providerID)
	}
	if !k.IsActive {
		return nil, NewAPIError(ErrCodeValidation, "key "+keyID+" is disabled and cannot be activated")
	}
	clearedState := false
	if ks := s.deps.Reg.GetKeyState(providerID, keyID); ks != nil {
		ks.Lock()
		clearedState = ks.BackoffLevel != 0 || len(ks.ModelLocks) > 0 || len(ks.ModelStatus) > 0 || len(ks.ModelErrors) > 0
		ks.BackoffLevel = 0
		ks.ModelLocks = make(map[string]time.Time)
		ks.ModelStatus = make(map[string]string)
		ks.ModelErrors = make(map[string]string)
		ks.Unlock()
	}
	if clearedState && s.deps.SaveState != nil {
		s.deps.SaveState()
	}
	if s.deps.Selector != nil {
		s.deps.Selector.SetManualKey(providerID, keyID)
	}
	s.logf("key activated and cooldown reset: %s/%s", providerID, keyID)
	return map[string]any{
		"ok":           true,
		"providerId":   providerID,
		"keyId":        keyID,
		"manualPinned": s.deps.Selector != nil,
	}, nil
}

// ---------------------------------------------------------------------------
// 3.3 Combos 模块（3 项）
// ---------------------------------------------------------------------------

// ComboCleanup 清理所有失效的 Combo 模型引用并持久化。
func (s *Service) ComboCleanup() (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	removed := s.deps.Reg.SweepStaleComboModels()
	if err := s.saveConfigAndReload(); err != nil {
		return nil, err
	}
	s.logf("combos cleaned up: removed=%d", removed)
	return map[string]any{"ok": true, "removed": removed}, nil
}

// redactComboSpeedResults 对测速结果中的错误文本执行防御性密钥脱敏，
// 防止任意历史缓存或上游异常回显明文 API Key。
func (s *Service) redactComboSpeedResults(results []combos.ComboSpeedTestResult) []combos.ComboSpeedTestResult {
	if len(results) == 0 {
		return results
	}
	var secrets []string
	if s.deps.Reg != nil {
		for _, p := range s.deps.Reg.ListProviders() {
			for _, k := range p.Keys {
				if k.Key != "" {
					secrets = append(secrets, k.Key)
				}
			}
		}
	}
	out := make([]combos.ComboSpeedTestResult, len(results))
	copy(out, results)
	if len(secrets) == 0 {
		return out
	}
	for i := range out {
		if out[i].Error == "" {
			continue
		}
		for _, secret := range secrets {
			out[i].Error = redactSecret(out[i].Error, secret)
		}
	}
	return out
}

// ComboSpeedTest 复用 internal/api/combos 的并发测速实现，按结果重排 Combo 模型并持久化。
func (s *Service) ComboSpeedTest(ctx context.Context, comboID string) (*combos.ComboSpeedTestSummary, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	comboID = strings.TrimSpace(comboID)
	if comboID == "" {
		return nil, NewAPIError(ErrCodeValidation, "combo id is required")
	}
	if !s.deps.Reg.HasCombo(comboID) {
		return nil, NewAPIError(ErrCodeNotFound, "combo "+comboID+" not found")
	}
	ok, release := s.acquireSlot()
	if !ok {
		return nil, NewAPIError(ErrCodeRateLimited, "too many concurrent probe/invoke operations")
	}
	defer release()

	summary, status, err := combos.RunComboSpeedTest(ctx, combos.SpeedTestDeps{
		Reg:    s.deps.Reg,
		Logger: s.deps.Logger,
		SaveConfigAndReload: func(cfg *config.Config) error {
			if s.deps.SaveConfig == nil {
				return fmt.Errorf("config persistence is not wired")
			}
			if err := s.deps.SaveConfig(cfg); err != nil {
				return err
			}
			s.deps.Reg.Reload(cfg)
			return nil
		},
		ManagementClient: s.speedTestHTTPClient,
	}, comboID, nil, nil)
	if err != nil {
		switch status {
		case http.StatusNotFound:
			return nil, NewAPIError(ErrCodeNotFound, err.Error())
		case http.StatusBadRequest:
			return nil, NewAPIError(ErrCodeValidation, err.Error())
		case http.StatusRequestTimeout:
			return nil, NewAPIError(ErrCodeUpstreamTimeout, err.Error())
		default:
			return nil, NewAPIError(ErrCodeInternal, err.Error())
		}
	}
	summary.Results = s.redactComboSpeedResults(summary.Results)
	return summary, nil
}

// ComboSpeedResults 返回指定 Combo 最近一次测速结果。
func (s *Service) ComboSpeedResults(comboID string) (map[string]any, *APIError) {
	comboID = strings.TrimSpace(comboID)
	if comboID == "" {
		return nil, NewAPIError(ErrCodeValidation, "combo id is required")
	}
	if !s.deps.Reg.HasCombo(comboID) {
		return nil, NewAPIError(ErrCodeNotFound, "combo "+comboID+" not found")
	}
	results := s.redactComboSpeedResults(combos.GetComboSpeedResults(comboID))
	if len(results) == 0 {
		return map[string]any{"comboId": comboID, "results": nil}, nil
	}
	return map[string]any{"comboId": comboID, "results": results}, nil
}

// ---------------------------------------------------------------------------
// 3.4 QuickSlots 模块（6 项）
// ---------------------------------------------------------------------------

// QuickSlotSelectRequest 是 quickslot_select 的请求体。
type QuickSlotSelectRequest struct {
	ID            string `json:"id,omitempty"`
	SelectedIndex *int   `json:"selectedIndex"`
}

// QuickSlotPresetNameRequest 是 quickslot_preset_save / apply / delete 的请求体。
type QuickSlotPresetNameRequest struct {
	Name string `json:"name,omitempty"`
	ID   string `json:"id,omitempty"`
}

// QuickSlotSelect 原子切换 QuickSlot 当前选中槽位并触发即时重路由。
func (s *Service) QuickSlotSelect(id string, selectedIndex int) (*QuickSlotDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "quickslot id is required")
	}
	qs, ok := s.deps.Reg.SetQuickSlotSelectedIndex(id, selectedIndex)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "quickslot "+id+" not found")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	dto := quickSlotDTO(qs)
	s.logf("quickslot selected index switched: %s -> %d", id, dto.SelectedIndex)
	return &dto, nil
}

// QuickSlotCleanup 清理失效的 QuickSlot 模型引用并持久化。
func (s *Service) QuickSlotCleanup() (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	removed := s.deps.Reg.SweepStaleQuickSlotModels()
	if err := s.saveConfigAndReload(); err != nil {
		return nil, err
	}
	s.logf("quickslots cleaned up: removed=%d", removed)
	return map[string]any{"ok": true, "removed": removed}, nil
}

// QuickSlotPresetList 列出全部 QuickSlot 预设。
func (s *Service) QuickSlotPresetList() (map[string]any, *APIError) {
	presets := s.deps.Reg.ListQuickSlotPresets()
	if presets == nil {
		presets = []config.QuickSlotPreset{}
	}
	return map[string]any{"presets": presets}, nil
}

func (s *Service) hasQuickSlotPreset(name string) bool {
	for _, p := range s.deps.Reg.ListQuickSlotPresets() {
		if p.Name == name {
			return true
		}
	}
	return false
}

// QuickSlotPresetSave 将当前 QuickSlot 配置快照保存为命名预设（同名覆盖）。
func (s *Service) QuickSlotPresetSave(name string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "preset name is required")
	}
	s.deps.Reg.AddQuickSlotPreset(name)
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslot preset saved: %s", name)
	return map[string]any{
		"ok":      true,
		"name":    name,
		"presets": s.deps.Reg.ListQuickSlotPresets(),
	}, nil
}

// QuickSlotPresetApply 应用指定 QuickSlot 预设（内部触发变更槽位的即时重路由）。
func (s *Service) QuickSlotPresetApply(name string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "preset name is required")
	}
	if !s.deps.Reg.ApplyQuickSlotPreset(name) {
		return nil, NewAPIError(ErrCodeNotFound, "preset "+name+" not found")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslot preset applied: %s", name)
	return map[string]any{"ok": true, "name": name}, nil
}

// QuickSlotPresetDelete 删除指定 QuickSlot 预设。
func (s *Service) QuickSlotPresetDelete(name string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "preset name is required")
	}
	if !s.deps.Reg.DeleteQuickSlotPreset(name) {
		return nil, NewAPIError(ErrCodeNotFound, "preset "+name+" not found")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("quickslot preset deleted: %s", name)
	return map[string]any{"ok": true, "name": name}, nil
}

// ---------------------------------------------------------------------------
// REST handlers（挂载在 r.Route("/api/harness", ...) 内部）
// ---------------------------------------------------------------------------

func (s *Service) handleProviderReorder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int `json:"index"`
	}
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ProviderReorder(chi.URLParam(r, "id"), req.Index)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleProviderValidate(w http.ResponseWriter, r *http.Request) {
	var req ProviderValidateRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ProviderValidateApproved(r.Context(), req, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleProviderBindLocalEngine(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EngineID string `json:"engineId"`
	}
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ProviderBindLocalEngineApproved(r.Context(), chi.URLParam(r, "id"), req.EngineID, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleKeyState(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.KeyState(chi.URLParam(r, "providerId"), chi.URLParam(r, "keyId"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleKeyActivate(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.KeyActivate(chi.URLParam(r, "providerId"), chi.URLParam(r, "keyId"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboCleanup(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeHarnessJSONOptional(w, r, &body, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ComboCleanupApproved(r.Context(), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboSpeedTest(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeHarnessJSONOptional(w, r, &body, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ComboSpeedTest(r.Context(), chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboSpeedResults(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ComboSpeedResults(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SelectedIndex *int `json:"selectedIndex"`
	}
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	if req.SelectedIndex == nil {
		writeErr(w, NewAPIError(ErrCodeValidation, "selectedIndex is required"))
		return
	}
	data, apiErr := s.QuickSlotSelect(chi.URLParam(r, "id"), *req.SelectedIndex)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotCleanup(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeHarnessJSONOptional(w, r, &body, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.QuickSlotCleanupApproved(r.Context(), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotPresetList(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.QuickSlotPresetList()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotPresetSave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.QuickSlotPresetSave(req.Name)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotPresetApply(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeHarnessJSONOptional(w, r, &body, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.QuickSlotPresetApplyApproved(r.Context(), chi.URLParam(r, "id"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotPresetDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.QuickSlotPresetDeleteApproved(r.Context(), chi.URLParam(r, "id"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}
