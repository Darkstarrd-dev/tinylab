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
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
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
	if view, ok := s.deps.LocalEngine.(localEngineControlTimeout); ok {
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

// EngineList 实现 engine_list，返回按 ID 排序的只读快照。
func (s *Service) EngineList() *EngineListResponse {
	out := &EngineListResponse{
		ReadOnly: s.Runtime().ReadOnly,
		Engines:  make([]localengine.Instance, 0),
	}
	view := s.deps.LocalEngine
	if view == nil {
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
	return out
}

// EngineStatus 实现 engine_status，只读查询单个引擎。
func (s *Service) EngineStatus(engineID string) (localengine.Instance, *APIError) {
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return localengine.Instance{}, NewAPIError(ErrCodeValidation, "engineId is required")
	}
	if s.deps.LocalEngine == nil {
		return localengine.Instance{}, NewAPIError(ErrCodeNotFound, "local engine control is disabled")
	}
	instance, ok := s.deps.LocalEngine.Get(engineID)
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
	if s.deps.LocalEngine == nil {
		return out, nil
	}
	out.ControlEnabled = true
	if engineID != "" {
		if _, ok := s.deps.LocalEngine.Get(engineID); !ok {
			return nil, NewAPIError(ErrCodeNotFound, "local engine "+engineID+" not found")
		}
	}
	if entries := s.deps.LocalEngine.Logs(engineID); len(entries) > 0 {
		out.Logs = append(out.Logs, entries...)
	}
	return out, nil
}

// checkEngineWrite 是启停共同的守卫：readOnly 优先，未启用控制次之。
func (s *Service) checkEngineWrite() *APIError {
	if apiErr := s.checkWrite(); apiErr != nil {
		return apiErr
	}
	if s.deps.LocalEngine == nil {
		return NewAPIError(ErrCodeEngineControlDisabled, "local engine control is disabled; start/stop is rejected")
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
	ctx, cancel := s.engineControlContext(ctx, req.EngineID)
	defer cancel()
	overrides := make(map[string]string, len(req.Overrides))
	for key, value := range req.Overrides {
		overrides[key] = value
	}
	if err := s.deps.LocalEngine.Start(ctx, req.EngineID, localengine.StartOptions{
		Profile: req.Profile, ModelID: req.ModelID, ForceSwitch: req.ForceSwitch, Overrides: overrides,
	}); err != nil {
		return localengine.Instance{}, engineLifecycleError(err, "start", req.EngineID)
	}
	instance, ok := s.deps.LocalEngine.Get(req.EngineID)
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
	ctx, cancel := s.engineControlContext(ctx, engineID)
	defer cancel()
	err := s.deps.LocalEngine.Stop(ctx, engineID)
	if err != nil && !errors.Is(err, localengine.ErrNotRunning) {
		return localengine.Instance{}, engineLifecycleError(err, "stop", engineID)
	}
	instance, ok := s.deps.LocalEngine.Get(engineID)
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
	ctx, cancel := s.engineControlContext(ctx, "")
	defer cancel()
	if err := s.deps.LocalEngine.ShutdownAll(ctx); err != nil && !errors.Is(err, localengine.ErrNotRunning) {
		return nil, engineLifecycleError(err, "stop-all", "")
	}
	return s.EngineList(), nil
}

// engineLifecycleError 把 Manager 的稳定错误映射到 Harness 统一错误语义。
func engineLifecycleError(err error, operation, engineID string) *APIError {
	code := ErrCodeEngineStartFailed
	if operation == "stop" || operation == "stop-all" {
		code = ErrCodeEngineStopFailed
	}
	switch {
	case errors.Is(err, localengine.ErrReadOnly):
		code = ErrCodeReadOnlyMode
	case errors.Is(err, localengine.ErrEngineNotFound):
		code = ErrCodeNotFound
	case errors.Is(err, localengine.ErrPreflight), errors.Is(err, localengine.ErrInvalidOverride):
		code = ErrCodeEnginePreflightFailed
	case errors.Is(err, localengine.ErrExternalOccupied):
		if operation == "stop" || operation == "stop-all" {
			code = ErrCodeEngineExternalNotManaged
		} else {
			code = ErrCodeEnginePortOccupiedExternal
		}
	case errors.Is(err, localengine.ErrPortOccupied), errors.Is(err, localengine.ErrSwitchRejected):
		code = ErrCodeEngineBusy
	case errors.Is(err, localengine.ErrHealthTimeout):
		code = ErrCodeEngineNotReady
	}
	return NewAPIError(code, err.Error()).WithDetails(map[string]any{
		"engineId":  engineID,
		"operation": operation,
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
	data, apiErr := s.EngineStart(r.Context(), req)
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
	data, apiErr := s.EngineStop(r.Context(), id)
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
	data, apiErr := s.EngineStopAll(r.Context())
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
