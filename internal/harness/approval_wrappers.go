package harness

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/localengine"
)

func (s *Service) checkWritable() *APIError {
	return s.checkWrite()
}

// ProviderCreateApproved 带动态风险审批门控的 ProviderCreate：
// 当 AllowPrivateNetwork == true 时升级为 L2_HIGH 强制弹窗确认，否则为 L1_LOW 直接执行。
func (s *Service) ProviderCreateApproved(ctx context.Context, in config.Provider, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	if IsFreeHubProvider(in) || config.IsBridgedAPIType(in.APIType) || strings.HasPrefix(in.ID, "jethub-") {
		return nil, NewAPIError(ErrCodeFreeHubReadOnly, "Free Hub providers are bridge-managed; they cannot be created/modified via the harness")
	}
	if strings.TrimSpace(in.Prefix) == "" {
		return nil, NewAPIError(ErrCodeValidation, "prefix is required")
	}
	if !strings.HasPrefix(in.BaseURL, "http://") && !strings.HasPrefix(in.BaseURL, "https://") {
		return nil, NewAPIError(ErrCodeValidation, "baseUrl must be an http(s) URL")
	}
	if s.deps.Reg != nil {
		for _, existing := range s.deps.Reg.ListProviders() {
			if existing.Prefix == in.Prefix {
				return nil, NewAPIError(ErrCodeConflict, "prefix "+in.Prefix+" already used by provider "+existing.ID)
			}
		}
		if in.ID != "" && s.deps.Reg.HasProvider(in.ID) {
			return nil, NewAPIError(ErrCodeConflict, "provider "+in.ID+" already exists")
		}
	}

	risk := approval.RiskLow
	if in.AllowPrivateNetwork {
		risk = approval.RiskHigh
	}
	target := in.ID
	if target == "" {
		target = in.Prefix
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "provider_create",
		Domain:      "providers",
		Risk:        risk,
		Summary:     fmt.Sprintf("创建 Provider %s（开启允许私网访问 allowPrivateNetwork）", target),
		Target:      target,
		ArgsPreview: in,
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ProviderCreate(in)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ProviderUpdateApproved 带高危审批门控的 ProviderUpdate（仅当将 allowPrivateNetwork 从 false 改为 true 时触发 L2_HIGH）。
func (s *Service) ProviderUpdateApproved(ctx context.Context, id string, patch ProviderPatch, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "provider id is required")
	}
	risk := approval.RiskLow
	if s.deps.Reg != nil {
		cur, ok := s.deps.Reg.GetProvider(id)
		if !ok {
			return nil, NewAPIError(ErrCodeNotFound, "provider "+id+" not found")
		}
		if err := s.checkFreeHubWrite(*cur); err != nil {
			return nil, err
		}
		if patch.APIType != nil && config.IsBridgedAPIType(*patch.APIType) {
			return nil, NewAPIError(ErrCodeFreeHubReadOnly, "apiType jethub is bridge-managed")
		}
		if patch.AllowPrivateNetwork != nil && *patch.AllowPrivateNetwork && !cur.AllowPrivateNetwork {
			risk = approval.RiskHigh
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "provider_update",
		Domain:      "providers",
		Risk:        risk,
		Summary:     fmt.Sprintf("更新 Provider %s（开启允许私网访问 allowPrivateNetwork）", id),
		Target:      id,
		ArgsPreview: map[string]any{"id": id, "patch": patch},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ProviderUpdate(id, patch)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ProviderDeleteApproved 带 L2_HIGH 审批门控的 ProviderDelete。
func (s *Service) ProviderDeleteApproved(ctx context.Context, id string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "provider id is required")
	}
	if s.deps.Reg != nil {
		p, ok := s.deps.Reg.GetProvider(id)
		if !ok {
			return nil, NewAPIError(ErrCodeNotFound, "provider "+id+" not found")
		}
		if err := s.checkFreeHubWrite(*p); err != nil {
			return nil, err
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "provider_delete",
		Domain:      "providers",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除 Provider %s", id),
		Target:      id,
		ArgsPreview: map[string]any{"id": id},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ProviderDelete(id)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// KeyDeleteApproved 带 L2_HIGH 审批门控的 KeyDelete。
func (s *Service) KeyDeleteApproved(ctx context.Context, providerID string, keyIDs []string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	providerID = strings.TrimSpace(providerID)
	if providerID == "" || len(keyIDs) == 0 {
		return nil, NewAPIError(ErrCodeValidation, "providerId and keyIds are required")
	}
	if s.deps.Reg != nil {
		p, ok := s.deps.Reg.GetProvider(providerID)
		if !ok {
			return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
		}
		if err := s.checkFreeHubWrite(*p); err != nil {
			return nil, err
		}
	}
	// 防御性拷贝 slice，防止调用方在审批等待期间篡改底层数组
	idsCopy := append([]string(nil), keyIDs...)
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "key_delete",
		Domain:      "keys",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除 Provider %s 下的 %d 个 API Key", providerID, len(idsCopy)),
		Target:      providerID,
		ArgsPreview: map[string]any{"providerId": providerID, "keyIds": idsCopy},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.KeyDelete(providerID, idsCopy)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ModelDeleteApproved 带 L2_HIGH 审批门控的 ModelDelete。
func (s *Service) ModelDeleteApproved(ctx context.Context, providerID, modelID string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	if providerID == "" || modelID == "" {
		return nil, NewAPIError(ErrCodeValidation, "providerId and modelId are required")
	}
	if s.deps.Reg != nil {
		p, ok := s.deps.Reg.GetProvider(providerID)
		if !ok {
			return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
		}
		if err := s.checkFreeHubWrite(*p); err != nil {
			return nil, err
		}
		foundModel := false
		for _, m := range p.Models {
			if m.ID == modelID {
				foundModel = true
				break
			}
		}
		if !foundModel {
			return nil, NewAPIError(ErrCodeNotFound, "model "+modelID+" not found on provider "+providerID)
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "model_delete",
		Domain:      "models",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除模型 %s/%s", providerID, modelID),
		Target:      providerID + "/" + modelID,
		ArgsPreview: map[string]any{"providerId": providerID, "modelId": modelID},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ModelDelete(providerID, modelID)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ComboDeleteApproved 带 L2_HIGH 审批门控的 ComboDelete。
func (s *Service) ComboDeleteApproved(ctx context.Context, id string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "combo id is required")
	}
	if s.deps.Reg != nil && !s.deps.Reg.HasCombo(id) {
		return nil, NewAPIError(ErrCodeNotFound, "combo "+id+" not found")
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "combo_delete",
		Domain:      "combos",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除 Combo %s", id),
		Target:      id,
		ArgsPreview: map[string]any{"id": id},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ComboDelete(id)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// QuickSlotDeleteApproved 带 L2_HIGH 审批门控的 QuickSlotDelete。
func (s *Service) QuickSlotDeleteApproved(ctx context.Context, id string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "quickslot id is required")
	}
	if s.deps.Reg != nil && !s.deps.Reg.HasQuickSlot(id) {
		return nil, NewAPIError(ErrCodeNotFound, "quickslot "+id+" not found")
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "quickslot_delete",
		Domain:      "quickslots",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除 QuickSlot %s", id),
		Target:      id,
		ArgsPreview: map[string]any{"id": id},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.QuickSlotDelete(id)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// classifyEngineUpsertRisk 依据新建与字段变更精细分级：
// - 新建引擎，或修改任何命令/执行/安全相关字段（Executable/Args/Env/WorkingDir/AllowedOverrides/RequiredPaths/HealthCheck/Profiles）-> L3_CRITICAL
// - 未改上述字段，但修改 Enabled/Host/Port -> L2_HIGH（封堵经 engine_upsert 绕过 engine_set_enabled 的旁路）
// - 仅修改纯元信息（如 UpstreamModel/ExclusiveGroup/StartTimeoutSec）-> L1_LOW
func classifyEngineUpsertRisk(existing *config.EngineSpec, spec config.EngineSpec) approval.RiskLevel {
	if existing == nil {
		return approval.RiskCritical
	}
	if existing.Executable != spec.Executable ||
		!stringSlicesEqual(existing.Args, spec.Args) ||
		!stringMapsEqual(existing.Env, spec.Env) ||
		existing.WorkingDir != spec.WorkingDir ||
		!stringSlicesEqual(existing.AllowedOverrides, spec.AllowedOverrides) ||
		!stringSlicesEqual(existing.RequiredPaths, spec.RequiredPaths) ||
		existing.HealthCheck != spec.HealthCheck ||
		!reflect.DeepEqual(normalizeProfiles(existing.Profiles), normalizeProfiles(spec.Profiles)) {
		return approval.RiskCritical
	}

	nextEnabled := existing.IsEnabled()
	if spec.Enabled != nil {
		nextEnabled = *spec.Enabled
	}
	existingHost := strings.TrimSpace(existing.Host)
	if existingHost == "" {
		existingHost = "127.0.0.1"
	}
	nextHost := strings.TrimSpace(spec.Host)
	if nextHost == "" {
		nextHost = "127.0.0.1"
	}
	if nextEnabled != existing.IsEnabled() || existingHost != nextHost || existing.Port != spec.Port {
		return approval.RiskHigh
	}
	return approval.RiskLow
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func stringMapsEqual(a, b map[string]string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func normalizeProfiles(p config.ProfileMap) config.ProfileMap {
	if len(p) == 0 {
		return nil
	}
	return p
}

// EngineUpsertApproved 带动态 L3_CRITICAL / L2_HIGH / L1_LOW 审批门控的 EngineUpsert。
func (s *Service) EngineUpsertApproved(ctx context.Context, engineID string, spec config.EngineSpec, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		engineID = strings.TrimSpace(spec.ID)
	}
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engine id is required")
	}

	// 前置结构化校验，避免非法配置先弹窗打扰用户
	specCheck := spec
	specCheck.ID = engineID
	if specCheck.Host == "" {
		specCheck.Host = "127.0.0.1"
	}
	if err := config.ValidateEngineSpec(&specCheck); err != nil {
		return nil, NewAPIError(ErrCodeValidation, err.Error())
	}

	var existingPtr *config.EngineSpec
	if s.deps.Reg != nil {
		cfg := s.deps.Reg.Config()
		if cur, ok := cfg.LocalEngines.Engines[engineID]; ok {
			curCopy := cur
			existingPtr = &curCopy
		}
	}

	risk := classifyEngineUpsertRisk(existingPtr, specCheck)
	summary := fmt.Sprintf("创建或修改本地引擎 %s 执行配置", engineID)
	if risk == approval.RiskHigh {
		summary = fmt.Sprintf("修改本地引擎 %s 启用状态或监听地址", engineID)
	}

	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_upsert",
		Domain:      "engines",
		Risk:        risk,
		Summary:     summary,
		Target:      engineID,
		ArgsPreview: specCheck,
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.EngineUpsert(engineID, spec)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// EngineSetEnabledApproved 带 L2_HIGH 审批门控的 EngineSetEnabled。
func (s *Service) EngineSetEnabledApproved(ctx context.Context, engineID string, enabled bool, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engine id is required")
	}
	if s.deps.Reg != nil {
		if _, ok := s.deps.Reg.Config().LocalEngines.Engines[engineID]; !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_set_enabled",
		Domain:      "engines",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("切换本地引擎 %s 启用状态为 %v", engineID, enabled),
		Target:      engineID,
		ArgsPreview: map[string]any{"id": engineID, "enabled": enabled},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.EngineSetEnabled(engineID, enabled)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// EngineDeleteApproved 带 L2_HIGH 审批门控的 EngineDelete。
func (s *Service) EngineDeleteApproved(ctx context.Context, engineID string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engine id is required")
	}
	if view := s.localEngineView(); view != nil {
		if inst, ok := view.Get(engineID); ok && (inst.State == localengine.StateStarting || inst.State == localengine.StateReady || inst.State == localengine.StateStopping) {
			return nil, NewAPIError(ErrCodeEngineBusy, "local engine "+engineID+" is currently "+string(inst.State)+"; stop it before deleting").WithDetails(map[string]any{
				"engineId":      engineID,
				"state":         inst.State,
				"hint":          "Call engine_stop first, then retry engine_delete.",
				"guideEndpoint": engineGuideEndpointPath,
			})
		}
	}
	if s.deps.Reg != nil {
		if _, ok := s.deps.Reg.Config().LocalEngines.Engines[engineID]; !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_delete",
		Domain:      "engines",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除本地引擎 %s", engineID),
		Target:      engineID,
		ArgsPreview: map[string]any{"id": engineID},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.EngineDelete(engineID)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// EngineStartApproved 带 L2_HIGH 审批门控的 EngineStart。
func (s *Service) EngineStartApproved(ctx context.Context, req EngineStartRequest, opts ApprovalWaitOptions) (any, *APIError) {
	req.EngineID = strings.TrimSpace(req.EngineID)
	if req.EngineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	if apiErr := s.checkEngineWrite(); apiErr != nil {
		return nil, apiErr
	}
	if view := s.localEngineView(); view != nil {
		if _, ok := view.Get(req.EngineID); !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+req.EngineID+" not found")
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_start",
		Domain:      "engines",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("启动本地引擎 %s", req.EngineID),
		Target:      req.EngineID,
		ArgsPreview: req,
		WaitOpts:    opts,
	}, func(execCtx context.Context) (any, error) {
		res, apiErr := s.EngineStart(execCtx, req)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// EngineStopApproved 带 L2_HIGH 审批门控的 EngineStop。
func (s *Service) EngineStopApproved(ctx context.Context, engineID string, opts ApprovalWaitOptions) (any, *APIError) {
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	if apiErr := s.checkEngineWrite(); apiErr != nil {
		return nil, apiErr
	}
	if view := s.localEngineView(); view != nil {
		if _, ok := view.Get(engineID); !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
		}
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_stop",
		Domain:      "engines",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("停止本地引擎 %s", engineID),
		Target:      engineID,
		ArgsPreview: map[string]any{"id": engineID},
		WaitOpts:    opts,
	}, func(execCtx context.Context) (any, error) {
		res, apiErr := s.EngineStop(execCtx, engineID)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// EngineStopAllApproved 带 L2_HIGH 审批门控的 EngineStopAll。
func (s *Service) EngineStopAllApproved(ctx context.Context, opts ApprovalWaitOptions) (any, *APIError) {
	if apiErr := s.checkEngineWrite(); apiErr != nil {
		return nil, apiErr
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_stop_all",
		Domain:      "engines",
		Risk:        approval.RiskHigh,
		Summary:     "停止全部运行中的本地引擎",
		Target:      "all",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(execCtx context.Context) (any, error) {
		res, apiErr := s.EngineStopAll(execCtx)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ---------------------------------------------------------------------------
// Batch 2 新增审批包装函数（REST 与 MCP 双入口共用）
// ---------------------------------------------------------------------------

// ProviderValidateApproved 带动态风险审批门控的 ProviderValidate：
//   - 当 req.AllowPrivate == true 或 req.UseProxy == true 时：
//     1. 先检查 readOnly（harness.readOnly == true 返回 403 READ_ONLY_MODE）；
//     2. 动态升级为 L2_HIGH 强制 UI 弹窗审批；
//     3. 审批单 ArgsPreview 显式将 apiKey 脱敏为 "***"，绝不暴露明文。
//   - 纯公网直连（!AllowPrivate && !UseProxy）维持 L1_LOW 低危无需弹窗，仍受严格 SSRF 防护。
func (s *Service) ProviderValidateApproved(ctx context.Context, req ProviderValidateRequest, opts ApprovalWaitOptions) (any, *APIError) {
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" || strings.TrimSpace(req.APIKey) == "" {
		return nil, NewAPIError(ErrCodeValidation, "baseUrl and apiKey are required")
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return nil, NewAPIError(ErrCodeValidation, "baseUrl must be an http(s) URL")
	}

	risk := approval.RiskLow
	summary := fmt.Sprintf("校验公网 Provider %s 连通性", baseURL)
	if req.AllowPrivate || req.UseProxy {
		if err := s.checkWritable(); err != nil {
			return nil, err
		}
		risk = approval.RiskHigh
		var flags []string
		if req.AllowPrivate {
			flags = append(flags, "allowPrivate=true")
		}
		if req.UseProxy {
			flags = append(flags, "useProxy=true")
		}
		summary = fmt.Sprintf("校验 Provider %s 连通性（%s）", baseURL, strings.Join(flags, ", "))
	}

	// 显式脱敏 apiKey，不依赖下游兜底，确保审批卡片与规范哈希均不含明文密钥。
	preview := map[string]any{
		"baseUrl":      baseURL,
		"apiKey":       "***",
		"modelId":      strings.TrimSpace(req.ModelID),
		"useProxy":     req.UseProxy,
		"allowPrivate": req.AllowPrivate,
	}
	reqCopy := req
	reqCopy.BaseURL = baseURL

	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "provider_validate",
		Domain:      "providers",
		Risk:        risk,
		Summary:     summary,
		Target:      baseURL,
		ArgsPreview: preview,
		WaitOpts:    opts,
	}, func(execCtx context.Context) (any, error) {
		res, apiErr := s.ProviderValidate(execCtx, reqCopy)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ProviderBindLocalEngineApproved 带 L2_HIGH 审批门控的 ProviderBindLocalEngine。
func (s *Service) ProviderBindLocalEngineApproved(ctx context.Context, providerID, engineID string, opts ApprovalWaitOptions) (any, *APIError) {
	providerID = strings.TrimSpace(providerID)
	engineID = strings.TrimSpace(engineID)
	if _, _, apiErr := s.precheckLocalEngineBinding(providerID, engineID); apiErr != nil {
		return nil, apiErr
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "provider_bind_local_engine",
		Domain:      "providers",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("将 Provider %s 绑定到本地引擎 %s", providerID, engineID),
		Target:      providerID,
		ArgsPreview: map[string]any{"providerId": providerID, "engineId": engineID},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ProviderBindLocalEngine(providerID, engineID)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// ComboCleanupApproved 带 L2_HIGH 审批门控的 ComboCleanup。
func (s *Service) ComboCleanupApproved(ctx context.Context, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "combo_cleanup",
		Domain:      "combos",
		Risk:        approval.RiskHigh,
		Summary:     "清理所有 Combo 中失效的 Provider/Model 引用",
		Target:      "combos",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.ComboCleanup()
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// QuickSlotCleanupApproved 带 L2_HIGH 审批门控的 QuickSlotCleanup。
func (s *Service) QuickSlotCleanupApproved(ctx context.Context, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "quickslot_cleanup",
		Domain:      "quickslots",
		Risk:        approval.RiskHigh,
		Summary:     "清理所有 QuickSlot 中失效的模型与 Combo 引用",
		Target:      "quickslots",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.QuickSlotCleanup()
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// QuickSlotPresetApplyApproved 带 L2_HIGH 审批门控的 QuickSlotPresetApply。
func (s *Service) QuickSlotPresetApplyApproved(ctx context.Context, name string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "preset name is required")
	}
	if s.deps.Reg != nil && !s.hasQuickSlotPreset(name) {
		return nil, NewAPIError(ErrCodeNotFound, "preset "+name+" not found")
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "quickslot_preset_apply",
		Domain:      "quickslots",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("应用 QuickSlot 预设 %s（覆盖当前槽位路由并触发重路由）", name),
		Target:      name,
		ArgsPreview: map[string]any{"name": name},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.QuickSlotPresetApply(name)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}

// QuickSlotPresetDeleteApproved 带 L2_HIGH 审批门控的 QuickSlotPresetDelete。
func (s *Service) QuickSlotPresetDeleteApproved(ctx context.Context, name string, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, NewAPIError(ErrCodeValidation, "preset name is required")
	}
	if s.deps.Reg != nil && !s.hasQuickSlotPreset(name) {
		return nil, NewAPIError(ErrCodeNotFound, "preset "+name+" not found")
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "quickslot_preset_delete",
		Domain:      "quickslots",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除 QuickSlot 预设 %s", name),
		Target:      name,
		ArgsPreview: map[string]any{"name": name},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.QuickSlotPresetDelete(name)
		if apiErr != nil {
			return nil, apiErr
		}
		return res, nil
	})
}
