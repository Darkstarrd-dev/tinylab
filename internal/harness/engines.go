// engines.go — Harness 本地引擎控制面。
//
// REST 与 MCP 共用这里的 Service 方法。LocalEngineView 是窄接口：生产实现是
// *localengine.Manager，测试可以使用 fake view。Harness 不直接启动进程、不按
// PID/端口/进程名终止进程，所有 preflight、互斥组、singleflight 和 Job Object
// 行为都留在 localengine Manager。
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/localengine"
)

// LocalEngineView 是 Harness 与本地引擎 Manager 之间的窄接口。
// *localengine.Manager 直接满足该接口；nil 表示本地引擎控制未启用。
type LocalEngineView interface {
	Snapshot() map[string]localengine.Instance
	Get(string) (localengine.Instance, bool)
	Logs(string) []localengine.LogEntry
	Start(context.Context, string, ...localengine.StartOptions) error
	Stop(context.Context, string, ...bool) error
	ShutdownAll(context.Context) error
}

const defaultEngineControlTimeout = 2 * time.Minute

// localEngineControlTimeout is an optional manager capability. Fake views can
// provide a short budget in blocking tests; the production Manager supplies
// the same start/health budget used by proxy cold starts.
type localEngineControlTimeout interface {
	LocalEngineControlTimeout(engineID string) time.Duration
}

func (s *Service) engineControlContext(ctx context.Context, engineID string) (context.Context, context.CancelFunc) {
	budget := defaultEngineControlTimeout
	if view, ok := s.localEngineView().(localEngineControlTimeout); ok {
		if configured := view.LocalEngineControlTimeout(engineID); configured > 0 {
			budget = configured
		}
	}
	return context.WithTimeout(ctx, budget)
}

// EngineListResponse 是 engine_list 的响应。Enabled/ControlEnabled 在 Manager
// 未接线时均为 false，列表仍返回空数组，便于只读客户端区分“未配置”和“为空”。
type EngineListResponse struct {
	Enabled        bool                   `json:"enabled"`
	ControlEnabled bool                   `json:"controlEnabled"`
	ReadOnly       bool                   `json:"readOnly"`
	Engines        []localengine.Instance `json:"engines"`
	GuideEndpoint  string                 `json:"guideEndpoint,omitempty"`
	UsageHint      string                 `json:"usageHint,omitempty"`
}

const engineGuideEndpointPath = "/api/harness/engines/guide"

// EngineGuideRequest 是 engine_guide 的白名单参数。
type EngineGuideRequest struct {
	EngineID string `json:"engineId,omitempty"`
}

// EngineGuideModel 描述已绑定 local-engine Provider 下可供调用的模型条目。
type EngineGuideModel struct {
	ID       string `json:"id"`
	Alias    string `json:"alias,omitempty"`
	CallName string `json:"callName"`
}

// EngineGuideEntry 是面向 AI 智能体的单个本地引擎实时使用卡片。
type EngineGuideEntry struct {
	EngineID         string             `json:"engineId"`
	Enabled          bool               `json:"enabled"`
	CallName         string             `json:"callName"`
	State            string             `json:"state"`
	Endpoint         string             `json:"endpoint,omitempty"`
	UpstreamModel    string             `json:"upstreamModel,omitempty"`
	ExclusiveGroup   string             `json:"exclusiveGroup,omitempty"`
	ProviderID       string             `json:"providerId,omitempty"`
	ProviderPrefix   string             `json:"providerPrefix,omitempty"`
	ProviderActive   bool               `json:"providerActive,omitempty"`
	Profiles         []string           `json:"profiles,omitempty"`
	AllowedOverrides []string           `json:"allowedOverrides,omitempty"`
	KnownModels      []EngineGuideModel `json:"knownModels,omitempty"`
	ExampleStart     map[string]any     `json:"exampleStart,omitempty"`
	ExampleInvoke    map[string]any     `json:"exampleInvoke,omitempty"`
	Note             string             `json:"note,omitempty"`
}

// UnboundLocalProviderHint 描述尚未绑定到具体引擎的 local-engine Provider。
type UnboundLocalProviderHint struct {
	ProviderID   string `json:"providerId"`
	Prefix       string `json:"prefix"`
	BindEndpoint string `json:"bindEndpoint"`
	Note         string `json:"note"`
}

// EngineGuideResponse 是 GET /api/harness/engines/guide 与 engine_guide 的响应，
// 为无文档 AI 智能体提供自包含的本地引擎使用方式、实时配置与示例。
type EngineGuideResponse struct {
	Enabled               bool                       `json:"enabled"`
	ControlEnabled        bool                       `json:"controlEnabled"`
	ReadOnly              bool                       `json:"readOnly"`
	Summary               string                     `json:"summary"`
	Endpoints             map[string]string          `json:"endpoints"`
	Workflow              []string                   `json:"workflow"`
	Rules                 []string                   `json:"rules"`
	Engines               []EngineGuideEntry         `json:"engines"`
	UnboundLocalProviders []UnboundLocalProviderHint `json:"unboundLocalProviders,omitempty"`
}

// EngineLogsResponse 是 engine_logs 的响应，日志始终是 Manager 返回的副本。
type EngineLogsResponse struct {
	EngineID       string                 `json:"engineId"`
	ControlEnabled bool                   `json:"controlEnabled"`
	Logs           []localengine.LogEntry `json:"logs"`
}

// EngineStartRequest 是 engine_start 的白名单参数。
type EngineStartRequest struct {
	EngineID    string            `json:"engineId,omitempty"`
	Profile     string            `json:"profile,omitempty"`
	ModelID     string            `json:"modelId,omitempty"`
	ForceSwitch bool              `json:"forceSwitch,omitempty"`
	Overrides   map[string]string `json:"overrides,omitempty"`
}

// EngineStopRequest 是 engine_stop 的白名单参数。
type EngineStopRequest struct {
	EngineID string `json:"engineId,omitempty"`
}

// EngineLogsRequest 是 engine_logs 的白名单参数。
type EngineLogsRequest struct {
	EngineID string `json:"engineId,omitempty"`
}

// EngineSetEnabledRequest 是 engine_set_enabled 的白名单参数。
type EngineSetEnabledRequest struct {
	EngineID string `json:"engineId,omitempty"`
	Enabled  *bool  `json:"enabled"`
}

// EngineConfigResponse 是 GET /api/harness/engines/config 的响应，
// 返回完整的配置参数（供无文档 AI 或 Web UI 编辑回显）。
type EngineConfigResponse struct {
	Enabled        bool                        `json:"enabled"`
	ControlEnabled bool                        `json:"controlEnabled"`
	ReadOnly       bool                        `json:"readOnly"`
	Engines        map[string]config.EngineSpec `json:"engines"`
}

// EngineList 实现 engine_list，返回按 ID 排序的只读快照。
func (s *Service) EngineList() *EngineListResponse {
	out := &EngineListResponse{
		ReadOnly:      s.Runtime().ReadOnly,
		Engines:       make([]localengine.Instance, 0),
		GuideEndpoint: engineGuideEndpointPath,
	}
	view := s.localEngineView()
	if view == nil {
		out.UsageHint = "Local engine control is disabled. Call GET /api/harness/engines/guide (or tool engine_guide) for setup and usage instructions."
		return out
	}
	out.Enabled = true
	out.ControlEnabled = true
	snapshot := view.Snapshot()
	ids := make([]string, 0, len(snapshot))
	for id := range snapshot {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out.Engines = append(out.Engines, snapshot[id])
	}
	switch {
	case len(out.Engines) == 0:
		out.UsageHint = "No local engines are configured. Call GET /api/harness/engines/guide (or tool engine_guide) for configuration and usage details."
	case out.ReadOnly:
		out.UsageHint = "Harness is read-only: start/stop is blocked, but ready engines can still serve inference. Call engine_guide for bound provider prefixes and call examples."
	default:
		out.UsageHint = "Invoke any enabled local engine via 'localengine/<engineId>' (auto-starts if stopped), or start explicitly via engine_start. Name engines as '<enginename>-<modelname>-<ctx>' (e.g. 'llama-qwen35-256'). Call engine_guide for profiles, allowedOverrides, and examples."
	}
	return out
}

// EngineGuide 实现 engine_guide，向无文档的 AI 智能体返回自包含的本地引擎使用指南、
// 实时配置绑定、允许的 profile/overrides 以及可直接复用的调用示例。
func (s *Service) EngineGuide(engineID string) (*EngineGuideResponse, *APIError) {
	engineID = strings.TrimSpace(engineID)
	readOnly := s.Runtime().ReadOnly
	view := s.localEngineView()
	controlEnabled := view != nil

	var cfg config.Config
	if s.deps.Reg != nil {
		cfg = s.deps.Reg.Config()
	}
	enabled := controlEnabled || cfg.LocalEngines.Enabled

	var snapshot map[string]localengine.Instance
	if view != nil {
		snapshot = view.Snapshot()
	}

	// 合并配置与运行时快照中的 engine ID，确保无 Manager 或仅 fake view 时都能给出准确引导。
	idSet := make(map[string]struct{})
	for id := range cfg.LocalEngines.Engines {
		idSet[id] = struct{}{}
	}
	for id := range snapshot {
		idSet[id] = struct{}{}
	}
	if engineID != "" {
		if _, ok := idSet[engineID]; !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found").WithDetails(map[string]any{
				"engineId":      engineID,
				"guideEndpoint": engineGuideEndpointPath,
				"hint":          "Call GET /api/harness/engines/guide without engineId (or engine_list) to see all configured engine IDs.",
			})
		}
		idSet = map[string]struct{}{engineID: {}}
	}

	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	entries := make([]EngineGuideEntry, 0, len(ids))
	for _, id := range ids {
		spec, hasSpec := cfg.LocalEngines.Engines[id]
		inst, hasInst := snapshot[id]

		isEnabled := true
		if hasSpec {
			isEnabled = spec.IsEnabled()
		}
		callName := config.LocalEngineProviderID + "/" + id

		entry := EngineGuideEntry{
			EngineID:       id,
			Enabled:        isEnabled,
			CallName:       callName,
			State:          string(localengine.StateStopped),
			ProviderID:     config.LocalEngineProviderID,
			ProviderPrefix: config.LocalEngineProviderID,
			ProviderActive: enabled && isEnabled,
		}
		if hasInst {
			if inst.State != "" {
				entry.State = string(inst.State)
			}
			entry.Endpoint = inst.Endpoint
		}
		if hasSpec {
			entry.UpstreamModel = spec.UpstreamModel
			if entry.ExclusiveGroup == "" {
				entry.ExclusiveGroup = spec.ExclusiveGroup
			}
			if entry.Endpoint == "" && spec.Port > 0 {
				host := spec.Host
				if host == "" {
					host = "127.0.0.1"
				}
				entry.Endpoint = host + ":" + strconv.Itoa(spec.Port)
			}
			if len(spec.Profiles) > 0 {
				profiles := make([]string, 0, len(spec.Profiles))
				for name := range spec.Profiles {
					profiles = append(profiles, name)
				}
				sort.Strings(profiles)
				entry.Profiles = profiles
			}
			if len(spec.AllowedOverrides) > 0 {
				allowed := append([]string(nil), spec.AllowedOverrides...)
				sort.Strings(allowed)
				entry.AllowedOverrides = allowed
			}
		}

		exampleStart := map[string]any{"engineId": id}
		if len(entry.Profiles) > 0 {
			exampleStart["profile"] = entry.Profiles[0]
		}
		entry.ExampleStart = exampleStart
		entry.KnownModels = []EngineGuideModel{{
			ID:       id,
			CallName: callName,
		}}
		entry.ExampleInvoke = map[string]any{
			"endpoint": "/v1/chat/completions",
			"method":   "POST",
			"body": map[string]any{
				"model":    callName,
				"messages": []map[string]any{{"role": "user", "content": "Hello"}},
			},
		}
		if !isEnabled {
			entry.Note = "This engine is currently disabled (enabled=false). Enable it via PUT /api/harness/engines/" + id + "/enabled (or tool engine_set_enabled) before invoking " + callName + "."
		}

		entries = append(entries, entry)
	}

	summary := "All local engines are exposed under the unified gateway provider 'localengine' as 'localengine/<engineId>' (auto-starts on demand if stopped, no API key required). Name new engines using '<enginename>-<modelname>-<ctx>' (e.g. 'llama-qwen35-256')."
	if !controlEnabled {
		summary = "Local engine control is currently disabled (localEngines.enabled=false). Enable it in Settings (Local Engine toggle) or config.yaml to manage and invoke local engines."
	} else if readOnly {
		summary = "Local engine control is active in read-only mode: status/logs/guide are available and already-ready engines can serve inference via 'localengine/<engineId>', while start/stop is blocked."
	}

	return &EngineGuideResponse{
		Enabled:        enabled,
		ControlEnabled: controlEnabled,
		ReadOnly:       readOnly,
		Summary:        summary,
		Endpoints: map[string]string{
			"guide":                 "GET /api/harness/engines/guide (optional ?engineId=<id>; MCP tool: engine_guide; resource: tinylab://engines/guide)",
			"config":                "GET /api/harness/engines/config (MCP tool: engine_config)",
			"upsert":                "PUT /api/harness/engines/{id} (MCP tool: engine_upsert; hot-reloads manager & gateway model list)",
			"setEnabled":            "PUT /api/harness/engines/{id}/enabled (MCP tool: engine_set_enabled; body: {\"enabled\": true|false})",
			"delete":                "DELETE /api/harness/engines/{id} (MCP tool: engine_delete; requires stopped engine)",
			"list":                  "GET /api/harness/engines (MCP tool: engine_list; resource: tinylab://engines)",
			"status":                "GET /api/harness/engines/{id}/status (MCP tool: engine_status)",
			"start":                 "POST /api/harness/engines/{id}/start (MCP tool: engine_start)",
			"stop":                  "POST /api/harness/engines/{id}/stop (MCP tool: engine_stop)",
			"stopAll":               "POST /api/harness/engines/stop-all (MCP tool: engine_stop_all)",
			"logs":                  "GET /api/harness/engines/{id}/logs (MCP tool: engine_logs)",
			"invoke":                "POST /api/harness/invoke (MCP tool: model_invoke)",
			"openaiChatCompletions": "POST /v1/chat/completions",
		},
		Workflow: []string{
			"1. Inspect configured engines, enabled status, profiles, and allowedOverrides via engine_guide or engine_list.",
			"2. When registering a new engine via engine_upsert, name its ID using '<enginename>-<modelname>-<ctx>' (e.g. 'llama-qwen35-256', 'strata-qwen4-384'). It immediately appears in /api/models and /v1/models as 'localengine/<id>'.",
			"3. Call inference directly via model_invoke or POST /v1/chat/completions using model 'localengine/<engineId>' (no API key required; if the engine is stopped, TinyLab auto-starts it on demand). Or call engine_start explicitly (with forceSwitch=true when switching within the same exclusiveGroup).",
			"4. Toggle per-engine availability via engine_set_enabled (PUT /api/harness/engines/{id}/enabled); disabled engines are hidden from model lists and rejected by the gateway. Inspect engine_logs on startup failures and call engine_stop / engine_stop_all when finished.",
		},
		Rules: []string{
			"Naming convention: name local engine IDs as '<enginename>-<modelname>-<ctx>' (for example: 'llama-qwen35-256', 'strata-qwen4-384') so engine, model, and context length are immediately distinguishable.",
			"Unified provider prefix: all enabled local engines are invoked as 'localengine/<engineId>' (no per-engine provider binding or API key required); each engine routes to its own configured host:port.",
			"Disabled engines (enabled=false) cannot be accessed through the gateway or started until re-enabled via engine_set_enabled.",
			"Engines sharing an exclusiveGroup are mutually exclusive; switching requires forceSwitch=true, otherwise ENGINE_BUSY is returned.",
			"Only keys listed in allowedOverrides may be passed in engine_start.overrides; unknown JSON fields are rejected.",
			"TinyLab never terminates external unmanaged processes occupying a port (ENGINE_PORT_OCCUPIED_EXTERNAL / ENGINE_EXTERNAL_NOT_MANAGED).",
		},
		Engines: entries,
	}, nil
}

// EngineConfig 返回完整的 localEngines 配置（只读）。
func (s *Service) EngineConfig() *EngineConfigResponse {
	view := s.localEngineView()
	out := &EngineConfigResponse{
		ControlEnabled: view != nil,
		ReadOnly:       s.Runtime().ReadOnly,
		Engines:        make(map[string]config.EngineSpec),
	}
	if s.deps.Reg != nil {
		cfg := s.deps.Reg.Config()
		out.Enabled = cfg.LocalEngines.Enabled
		for id, spec := range cfg.LocalEngines.Engines {
			spec.ID = id
			out.Engines[id] = spec
		}
	}
	return out
}

// EngineUpsert 新增或更新一个本地引擎配置，持久化到 config.yaml 并热更新 Manager。
func (s *Service) EngineUpsert(engineID string, spec config.EngineSpec) (config.EngineSpec, *APIError) {
	if apiErr := s.checkWrite(); apiErr != nil {
		return config.EngineSpec{}, apiErr
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		engineID = strings.TrimSpace(spec.ID)
	}
	if engineID == "" {
		return config.EngineSpec{}, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	spec.ID = engineID
	if spec.Host == "" {
		spec.Host = "127.0.0.1"
	}
	if err := config.ValidateEngineSpec(&spec); err != nil {
		return config.EngineSpec{}, NewAPIError(ErrCodeValidation, err.Error())
	}
	if s.deps.Reg == nil {
		return config.EngineSpec{}, NewAPIError(ErrCodeInternal, "registry unavailable")
	}
	cfg := s.deps.Reg.Config()
	if cfg.LocalEngines.Engines == nil {
		cfg.LocalEngines.Engines = make(config.EngineMap)
	}
	// Preserve existing enabled state when updating without specifying enabled.
	if spec.Enabled == nil {
		if prev, exists := cfg.LocalEngines.Engines[engineID]; exists && prev.Enabled != nil {
			v := *prev.Enabled
			spec.Enabled = &v
		}
	}
	spec.ProviderID = ""
	cfg.LocalEngines.Engines[engineID] = spec
	if s.deps.SaveConfig != nil {
		if err := s.deps.SaveConfig(&cfg); err != nil {
			return config.EngineSpec{}, NewAPIError(ErrCodeInternal, "failed to save config: "+err.Error())
		}
	}
	s.deps.Reg.Reload(&cfg)
	if s.deps.LocalEnginesApplyFn != nil {
		s.deps.LocalEnginesApplyFn(cfg.LocalEngines)
	}
	return spec, nil
}

// EngineSetEnabled 切换单个已注册本地引擎的启用开关，持久化到 config.yaml 并
// 热更新 Registry（立即反映到 /api/models 和 /v1/models）与 Manager。
func (s *Service) EngineSetEnabled(engineID string, enabled bool) (map[string]any, *APIError) {
	if apiErr := s.checkWrite(); apiErr != nil {
		return nil, apiErr
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	if s.deps.Reg == nil {
		return nil, NewAPIError(ErrCodeInternal, "registry unavailable")
	}
	cfg := s.deps.Reg.Config()
	spec, ok := cfg.LocalEngines.Engines[engineID]
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
	}
	v := enabled
	spec.Enabled = &v
	cfg.LocalEngines.Engines[engineID] = spec
	if s.deps.SaveConfig != nil {
		if err := s.deps.SaveConfig(&cfg); err != nil {
			return nil, NewAPIError(ErrCodeInternal, "failed to save config: "+err.Error())
		}
	}
	s.deps.Reg.Reload(&cfg)
	if s.deps.LocalEnginesApplyFn != nil {
		s.deps.LocalEnginesApplyFn(cfg.LocalEngines)
	}
	return map[string]any{
		"ok":       true,
		"engineId": engineID,
		"enabled":  enabled,
		"callName": config.LocalEngineProviderID + "/" + engineID,
	}, nil
}

// EngineDelete 删除已停止的本地引擎配置，持久化并热更新 Manager。
func (s *Service) EngineDelete(engineID string) (map[string]any, *APIError) {
	if apiErr := s.checkWrite(); apiErr != nil {
		return nil, apiErr
	}
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return nil, NewAPIError(ErrCodeValidation, "engineId is required")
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
	if s.deps.Reg == nil {
		return nil, NewAPIError(ErrCodeInternal, "registry unavailable")
	}
	cfg := s.deps.Reg.Config()
	if _, ok := cfg.LocalEngines.Engines[engineID]; !ok {
		return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
	}
	delete(cfg.LocalEngines.Engines, engineID)
	if s.deps.SaveConfig != nil {
		if err := s.deps.SaveConfig(&cfg); err != nil {
			return nil, NewAPIError(ErrCodeInternal, "failed to save config: "+err.Error())
		}
	}
	s.deps.Reg.Reload(&cfg)
	if s.deps.LocalEnginesApplyFn != nil {
		s.deps.LocalEnginesApplyFn(cfg.LocalEngines)
	}
	return map[string]any{"deleted": true, "engineId": engineID}, nil
}

// EngineStatus 实现 engine_status，只读查询单个引擎。
func (s *Service) EngineStatus(engineID string) (localengine.Instance, *APIError) {
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return localengine.Instance{}, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	view := s.localEngineView()
	if view == nil {
		return localengine.Instance{}, NewAPIError(ErrCodeNotFound, "local engine control is disabled")
	}
	instance, ok := view.Get(engineID)
	if !ok {
		return localengine.Instance{}, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
	}
	return instance, nil
}

// EngineLogs 实现 engine_logs。未接线 Manager 时返回空日志和 controlEnabled=false，
// 不把只读查询转换成写操作守卫错误。
func (s *Service) EngineLogs(engineID string) (*EngineLogsResponse, *APIError) {
	engineID = strings.TrimSpace(engineID)
	out := &EngineLogsResponse{EngineID: engineID, Logs: make([]localengine.LogEntry, 0)}
	view := s.localEngineView()
	if view == nil {
		return out, nil
	}
	out.ControlEnabled = true
	if engineID != "" {
		if _, ok := view.Get(engineID); !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
		}
	}
	if entries := view.Logs(engineID); len(entries) > 0 {
		out.Logs = append(out.Logs, entries...)
	}
	return out, nil
}

// checkEngineWrite 是启停共同的守卫：readOnly 优先，未启用控制次之。
func (s *Service) checkEngineWrite() *APIError {
	if apiErr := s.checkWrite(); apiErr != nil {
		return apiErr.WithDetails(map[string]any{
			"guideEndpoint": engineGuideEndpointPath,
			"hint":          "Harness is in readOnly mode. Already-ready engines can still serve inference, but start/stop is blocked.",
		})
	}
	if s.localEngineView() == nil {
		return NewAPIError(ErrCodeEngineControlDisabled, "local engine control is disabled; start/stop is rejected").WithDetails(map[string]any{
			"guideEndpoint": engineGuideEndpointPath,
			"hint":          "Enable localEngines.enabled in Settings (or config.yaml) to allow engine start/stop.",
		})
	}
	return nil
}

// EngineStart 实现 engine_start，并将结构化选项完整交给 Manager。
func (s *Service) EngineStart(ctx context.Context, req EngineStartRequest) (localengine.Instance, *APIError) {
	req.EngineID = strings.TrimSpace(req.EngineID)
	if req.EngineID == "" {
		return localengine.Instance{}, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	if apiErr := s.checkEngineWrite(); apiErr != nil {
		return localengine.Instance{}, apiErr
	}
	view := s.localEngineView()
	ctx, cancel := s.engineControlContext(ctx, req.EngineID)
	defer cancel()
	overrides := make(map[string]string, len(req.Overrides))
	for key, value := range req.Overrides {
		overrides[key] = value
	}
	if err := view.Start(ctx, req.EngineID, localengine.StartOptions{
		Profile: req.Profile, ModelID: req.ModelID, ForceSwitch: req.ForceSwitch, Overrides: overrides,
	}); err != nil {
		return localengine.Instance{}, engineLifecycleError(err, "start", req.EngineID)
	}
	instance, ok := view.Get(req.EngineID)
	if !ok {
		return localengine.Instance{}, NewAPIError(ErrCodeNotFound, "local engine "+req.EngineID+" disappeared after start")
	}
	return instance, nil
}

// EngineStop 实现 engine_stop。ErrNotRunning 是幂等成功；外部占用仍返回错误，
// 并由 Manager 保证不会 terminate 外部进程。
func (s *Service) EngineStop(ctx context.Context, engineID string) (localengine.Instance, *APIError) {
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return localengine.Instance{}, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	if apiErr := s.checkEngineWrite(); apiErr != nil {
		return localengine.Instance{}, apiErr
	}
	view := s.localEngineView()
	ctx, cancel := s.engineControlContext(ctx, engineID)
	defer cancel()
	err := view.Stop(ctx, engineID)
	if err != nil && !errors.Is(err, localengine.ErrNotRunning) {
		return localengine.Instance{}, engineLifecycleError(err, "stop", engineID)
	}
	instance, ok := view.Get(engineID)
	if !ok {
		return localengine.Instance{}, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found after stop")
	}
	return instance, nil
}

// EngineStopAll 实现 engine_stop_all，复用 Manager 的 ShutdownAll 所有权逻辑。
func (s *Service) EngineStopAll(ctx context.Context) (*EngineListResponse, *APIError) {
	if apiErr := s.checkEngineWrite(); apiErr != nil {
		return nil, apiErr
	}
	view := s.localEngineView()
	ctx, cancel := s.engineControlContext(ctx, "")
	defer cancel()
	if err := view.ShutdownAll(ctx); err != nil && !errors.Is(err, localengine.ErrNotRunning) {
		return nil, engineLifecycleError(err, "stop-all", "")
	}
	return s.EngineList(), nil
}

// engineLifecycleError 把 Manager 的稳定错误映射到 Harness 统一错误语义，
// 并附带面向 AI 智能体的可执行恢复建议（details.hint + details.guideEndpoint）。
func engineLifecycleError(err error, operation, engineID string) *APIError {
	code := ErrCodeEngineStartFailed
	hint := "Inspect recent process output via engine_logs and verify configuration via engine_guide."
	if operation == "stop" || operation == "stop-all" {
		code = ErrCodeEngineStopFailed
		hint = "Check current engine state via engine_list or engine_logs."
	}
	switch {
	case errors.Is(err, localengine.ErrReadOnly):
		code = ErrCodeReadOnlyMode
		hint = "Harness is in readOnly mode. Already-ready engines can still serve inference, but start/stop is blocked."
	case errors.Is(err, localengine.ErrEngineNotFound):
		code = ErrCodeNotFound
		hint = "Call engine_list or engine_guide to list valid configured engine IDs."
	case errors.Is(err, localengine.ErrEngineDisabled):
		code = ErrCodeEngineDisabled
		hint = "This local engine is disabled. Enable it via engine_set_enabled (PUT /api/harness/engines/" + engineID + "/enabled) first."
	case errors.Is(err, localengine.ErrPreflight), errors.Is(err, localengine.ErrInvalidOverride):
		code = ErrCodeEnginePreflightFailed
		hint = "Check executable, workingDir, requiredPaths, and allowedOverrides via engine_guide (GET /api/harness/engines/guide)."
	case errors.Is(err, localengine.ErrExternalOccupied):
		if operation == "stop" || operation == "stop-all" {
			code = ErrCodeEngineExternalNotManaged
			hint = "Target process is not owned by TinyLab Manager and will never be terminated automatically."
		} else {
			code = ErrCodeEnginePortOccupiedExternal
			hint = "Target port is occupied by an unmanaged external process. Stop that process manually or configure a different port."
		}
	case errors.Is(err, localengine.ErrPortOccupied), errors.Is(err, localengine.ErrSwitchRejected):
		code = ErrCodeEngineBusy
		hint = "Another managed engine in the same exclusiveGroup is running or switching. Retry engine_start with forceSwitch=true to switch, or wait and retry."
	case errors.Is(err, localengine.ErrHealthTimeout):
		code = ErrCodeEngineNotReady
		hint = "Engine process started but health check timed out. Inspect startup output via engine_logs."
	}
	return NewAPIError(code, err.Error()).WithDetails(map[string]any{
		"engineId":      engineID,
		"operation":     operation,
		"hint":          hint,
		"guideEndpoint": engineGuideEndpointPath,
	})
}

// decodeEngineJSON 是引擎请求的严格白名单解码器：拒绝未知字段和多个 JSON 值。
func decodeEngineJSON(w http.ResponseWriter, r *http.Request, target any, optional bool) *APIError {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return nil
		}
		return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return NewAPIError(ErrCodeValidation, "multiple JSON values are not allowed")
		}
		return NewAPIError(ErrCodeValidation, "invalid trailing JSON: "+err.Error())
	}
	return nil
}

// rebindEngineArguments 是 MCP 参数的严格白名单解码入口。
func rebindEngineArguments(arguments map[string]any, target any) *APIError {
	raw, err := json.Marshal(arguments)
	if err != nil {
		return NewAPIError(ErrCodeValidation, "invalid engine arguments")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return NewAPIError(ErrCodeValidation, "invalid engine arguments: "+err.Error())
	}
	return nil
}

func enginePathID(r *http.Request, bodyID string) (string, *APIError) {
	id := chi.URLParam(r, "id")
	if bodyID != "" && bodyID != id {
		return "", NewAPIError(ErrCodeValidation, "path id and engineId must match")
	}
	return id, nil
}

// ---------------------------------------------------------------------------
// REST handlers
// ---------------------------------------------------------------------------

func (s *Service) handleEngineList(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.EngineList())
}

func (s *Service) handleEngineGuide(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.EngineGuide(r.URL.Query().Get("engineId"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineConfig(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.EngineConfig())
}

func (s *Service) handleEngineUpsert(w http.ResponseWriter, r *http.Request) {
	var spec config.EngineSpec
	if apiErr := decodeEngineJSON(w, r, &spec, false); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	id, apiErr := enginePathID(r, spec.ID)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.EngineUpsertApproved(r.Context(), id, spec, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.EngineDeleteApproved(r.Context(), chi.URLParam(r, "id"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineSetEnabled(w http.ResponseWriter, r *http.Request) {
	var req EngineSetEnabledRequest
	if apiErr := decodeEngineJSON(w, r, &req, false); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	if req.Enabled == nil {
		writeErr(w, NewAPIError(ErrCodeValidation, "enabled is required"))
		return
	}
	id, apiErr := enginePathID(r, req.EngineID)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.EngineSetEnabledApproved(r.Context(), id, *req.Enabled, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineStatus(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.EngineStatus(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineStart(w http.ResponseWriter, r *http.Request) {
	var req EngineStartRequest
	if apiErr := decodeEngineJSON(w, r, &req, true); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	id, apiErr := enginePathID(r, req.EngineID)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	req.EngineID = id
	data, apiErr := s.EngineStartApproved(r.Context(), req, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineStop(w http.ResponseWriter, r *http.Request) {
	var req EngineStopRequest
	if apiErr := decodeEngineJSON(w, r, &req, true); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	id, apiErr := enginePathID(r, req.EngineID)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.EngineStopApproved(r.Context(), id, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineStopAll(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if apiErr := decodeEngineJSON(w, r, &req, true); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.EngineStopAllApproved(r.Context(), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleEngineLogs(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.EngineLogs(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}
