package harness

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
)

func (s *Service) checkWritable() *APIError {
	return s.checkWrite()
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
	if patch.AllowPrivateNetwork != nil && *patch.AllowPrivateNetwork {
		if s.deps.Reg != nil {
			for _, p := range s.deps.Reg.Config().Providers {
				if p.ID == id {
					if IsFreeHubProvider(p) {
						return nil, NewAPIError(ErrCodeFreeHubReadOnly, "freehub provider is read-only")
					}
					if !p.AllowPrivateNetwork {
						risk = approval.RiskHigh
					}
					break
				}
			}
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
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "key_delete",
		Domain:      "keys",
		Risk:        approval.RiskHigh,
		Summary:     fmt.Sprintf("删除 Provider %s 下的 %d 个 API Key", providerID, len(keyIDs)),
		Target:      providerID,
		ArgsPreview: map[string]any{"providerId": providerID, "keyIds": keyIDs},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, apiErr := s.KeyDelete(providerID, keyIDs)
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
	if strings.TrimSpace(providerID) == "" || strings.TrimSpace(modelID) == "" {
		return nil, NewAPIError(ErrCodeValidation, "providerId and modelId are required")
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

// EngineUpsertApproved 带动态 L3_CRITICAL/L1_LOW 审批门控的 EngineUpsert。
func (s *Service) EngineUpsertApproved(ctx context.Context, engineID string, spec config.EngineSpec, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engine id is required")
	}

	risk := approval.RiskCritical
	if s.deps.Reg != nil {
		for _, existing := range s.deps.Reg.Config().LocalEngines.Engines {
			if existing.ID == engineID {
				// 若已有引擎且未修改任何可执行相关字段，则降为 L1_LOW
				if existing.Executable == spec.Executable &&
					reflect.DeepEqual(existing.Args, spec.Args) &&
					reflect.DeepEqual(existing.Env, spec.Env) &&
					existing.WorkingDir == spec.WorkingDir &&
					reflect.DeepEqual(existing.Profiles, spec.Profiles) {
					risk = approval.RiskLow
				}
				break
			}
		}
	}

	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "engine_upsert",
		Domain:      "engines",
		Risk:        risk,
		Summary:     fmt.Sprintf("创建或修改本地引擎 %s 执行配置", engineID),
		Target:      engineID,
		ArgsPreview: map[string]any{"id": engineID, "executable": spec.Executable, "args": spec.Args, "workingDir": spec.WorkingDir},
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
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.EngineID) == "" {
		return nil, NewAPIError(ErrCodeValidation, "engineId is required")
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
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engine id is required")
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
	if err := s.checkWritable(); err != nil {
		return nil, err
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
