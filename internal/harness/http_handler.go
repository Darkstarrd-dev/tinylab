// http_handler.go — Harness REST API（/api/harness/*）路由与 HTTP 表面。
//
// 两种挂载模式共享同一组 handler：
//   - harness.port = 0（默认）：RegisterRoutes 把 /mcp + /api/harness/*
//     挂到主服务 chi router（跟随 server.port 热切换）。
//   - harness.port > 0：Handler 构造独立的轻量 router（仅 /mcp +
//     /api/harness/*），由 app 在 127.0.0.1:<port> 启动次级 http.Server。
//
// 鉴权（auth.go）独立于 Web UI Cookie/CSRF：Host/Origin 回环白名单 +
// Bearer token + passwordEnabled fail-closed。
package harness

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/tinylab/tinylab/internal/config"
)

// Version 是 Harness 协议版本（serverInfo / schema 共用）。
const Version = "1.0.0"

// RegisterRoutes 把 Harness 表面挂载到主服务 router（port=0 复用模式）。
func (s *Service) RegisterRoutes(r chi.Router) {
	s.mount(r)
}

// Handler 构造独立轻量 router（port>0 次级端口模式：仅 /mcp +
// /api/harness/*，无 Web UI 任何其他表面）。
func (s *Service) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	s.mount(r)
	return r
}

// mount 是两种模式共享的挂载逻辑。
func (s *Service) mount(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(AuthMiddleware(s.AuthConfig))
		// --- 机器可读自发现入口（黑盒补强第 1 项）---
		r.Get("/.well-known/ai.json", s.handleWellKnownAI)
		// --- MCP Streamable HTTP（规范 2025-03-26） ---
		r.Post("/mcp", s.handleMCP)
		r.Get("/mcp", s.handleMCPGetStream)
		r.Delete("/mcp", s.handleMCPDelete)
		// --- Harness REST API ---
		r.Route("/api/harness", func(r chi.Router) {
			// 根摘要路由：GET /api/harness 与 /api/harness/ 均命中
			// （chi Route 组内 "/" 同时匹配带/不带尾斜杠）。
			r.Get("/", s.handleHarnessRoot)
			r.Get("/schema", s.handleSchema)
			r.Get("/availability", s.handleAvailability)
			r.Get("/engines", s.handleEngineList)
			r.Get("/engines/guide", s.handleEngineGuide)
			r.Get("/engines/config", s.handleEngineConfig)
			r.Put("/engines/{id}", s.handleEngineUpsert)
			r.Put("/engines/{id}/enabled", s.handleEngineSetEnabled)
			r.Delete("/engines/{id}", s.handleEngineDelete)
			r.Get("/engines/{id}/status", s.handleEngineStatus)
			r.Post("/engines/{id}/start", s.handleEngineStart)
			r.Post("/engines/{id}/stop", s.handleEngineStop)
			r.Post("/engines/stop-all", s.handleEngineStopAll)
			r.Get("/engines/{id}/logs", s.handleEngineLogs)
			r.Get("/freehub", s.handleFreeHub)
			r.Get("/freehub/balance", s.handleFreeHubBalance)
			r.Post("/freehub/claim", s.handleFreeHubClaim)
			r.Post("/freehub/claim-all", s.handleFreeHubClaimAll)
			r.Get("/providers", s.handleProviderList)
			r.Post("/providers", s.handleProviderCreate)
			r.Post("/providers/validate", s.handleProviderValidate)
			r.Get("/providers/{id}", s.handleProviderGet)
			r.Patch("/providers/{id}", s.handleProviderUpdate)
			r.Put("/providers/{id}/reorder", s.handleProviderReorder)
			r.Post("/providers/{id}/local-engine/bind", s.handleProviderBindLocalEngine)
			r.Delete("/providers/{id}", s.handleProviderDelete)
			r.Get("/providers/{providerId}/keys", s.handleKeyList)
			r.Post("/providers/{providerId}/keys", s.handleKeyAdd)
			r.Patch("/providers/{providerId}/keys/{keyId}", s.handleKeyUpdate)
			r.Get("/providers/{providerId}/keys/{keyId}/state", s.handleKeyState)
			r.Post("/providers/{providerId}/keys/{keyId}/activate", s.handleKeyActivate)
			r.Delete("/providers/{providerId}/keys", s.handleKeyDeleteBulk)
			r.Delete("/providers/{providerId}/keys/{keyId}", s.handleKeyDelete)
			r.Get("/models", s.handleModelList)
			r.Put("/providers/{providerId}/models/{modelId}", s.handleModelUpsert)
			r.Delete("/providers/{providerId}/models/{modelId}", s.handleModelDelete)
			r.Post("/probe", s.handleProbe)
			r.Post("/invoke", s.handleInvoke)
			r.Get("/monitor/snapshot", s.handleMonitorSnapshot)
			r.Delete("/monitor/usage", s.handleMonitorClearUsage)
			r.Post("/monitor/reset-quota", s.handleMonitorResetQuota)
			r.Get("/traces", s.handleTraceList)
			r.Get("/traces/dates", s.handleTraceDates)
			r.Get("/traces/diagnose", s.handleTraceDiagnose)
			r.Get("/traces/sessions/{sessionKey}", s.handleTraceSession)
			r.Post("/traces/clear", s.handleTraceClear)
			r.Get("/traces/{id}", s.handleTraceGet)
			r.Get("/console-logs", s.handleConsoleLogsList)
			r.Delete("/console-logs", s.handleConsoleLogsClear)
			r.Get("/combos", s.handleComboList)
			r.Post("/combos", s.handleComboCreate)
			r.Post("/combos/reorder", s.handleComboReorder)
			r.Post("/combos/cleanup", s.handleComboCleanup)
			r.Get("/combos/{id}", s.handleComboGet)
			r.Patch("/combos/{id}", s.handleComboUpdate)
			r.Delete("/combos/{id}", s.handleComboDelete)
			r.Post("/combos/{id}/speed-test", s.handleComboSpeedTest)
			r.Get("/combos/{id}/speed-results", s.handleComboSpeedResults)
			r.Get("/quickslots", s.handleQuickSlotList)
			r.Post("/quickslots", s.handleQuickSlotCreate)
			r.Post("/quickslots/reorder", s.handleQuickSlotReorder)
			r.Post("/quickslots/cleanup", s.handleQuickSlotCleanup)
			r.Get("/quickslots/presets", s.handleQuickSlotPresetList)
			r.Post("/quickslots/presets", s.handleQuickSlotPresetSave)
			r.Post("/quickslots/presets/{id}/apply", s.handleQuickSlotPresetApply)
			r.Delete("/quickslots/presets/{id}", s.handleQuickSlotPresetDelete)
			r.Get("/quickslots/{id}", s.handleQuickSlotGet)
			r.Patch("/quickslots/{id}", s.handleQuickSlotUpdate)
			r.Patch("/quickslots/{id}/selected-index", s.handleQuickSlotSelect)
			r.Delete("/quickslots/{id}", s.handleQuickSlotDelete)
			r.Get("/approvals", s.handleApprovalList)
			r.Get("/approvals/{id}", s.handleApprovalStatus)
			r.Post("/approvals/{id}/wait", s.handleApprovalWait)
			r.Post("/approvals/{id}/cancel", s.handleApprovalCancel)
			r.Get("/settings", s.handleSettingsGet)
			r.Patch("/settings", s.handleSettingsUpdate)
			r.Get("/auth/status", s.handleAuthStatus)
			r.Post("/auth/password", s.handleAuthPasswordConfigure)
			r.Post("/system/reload", s.handleSystemReload)
			r.Post("/system/shutdown", s.handleSystemShutdown)
			r.Get("/ui/catalog", s.handleUICatalog)
			r.Get("/ui/state", s.handleUIState)
			r.Post("/ui/navigate", s.handleUINavigate)
			r.Post("/ui/modal", s.handleUIModal)
		})
	})
}

// ---------------------------------------------------------------------------
// 信封与请求解析工具
// ---------------------------------------------------------------------------

// writeEnvelope 以统一信封写出响应。
func writeEnvelope(w http.ResponseWriter, status int, env Envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(env)
}

func writeOK(w http.ResponseWriter, data any) {
	writeEnvelope(w, http.StatusOK, Envelope{OK: true, Data: data})
}

func writeErr(w http.ResponseWriter, e *APIError) {
	writeEnvelope(w, e.Status(), Envelope{OK: false, Error: e})
}

// decodeHarnessJSON 解析请求体（带体积上限；CRUD/MCP 1 MiB，invoke 可配）。
func decodeHarnessJSON(w http.ResponseWriter, r *http.Request, target any, maxMB int) *APIError {
	if maxMB <= 0 {
		maxMB = 1
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(maxMB)<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(target); err != nil {
		return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
	}
	return nil
}

func boolQuery(q string) bool { return q == "true" || q == "1" || q == "yes" }

// decodeHarnessJSONOptional 解析请求体并容忍空 body（claim-all 的零参
// 便利入口：{} 与空体等价；其余非法 JSON 仍 422）。
func decodeHarnessJSONOptional(w http.ResponseWriter, r *http.Request, target any, maxMB int) *APIError {
	if maxMB <= 0 {
		maxMB = 1
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(maxMB)<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
	}
	return nil
}

// ---------------------------------------------------------------------------
// A. 可用性与 FreeHub
// ---------------------------------------------------------------------------

func (s *Service) handleAvailability(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.AvailabilityOverview()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleFreeHub(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.FreeHubList()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// handleFreeHubBalance GET /api/harness/freehub/balance?providerId=（省略 =
// 全部已启用且有余额数据面的渠道）。
func (s *Service) handleFreeHubBalance(w http.ResponseWriter, r *http.Request) {
	var req FreeHubBalanceRequest
	req.ProviderID = r.URL.Query().Get("providerId")
	data, apiErr := s.FreeHubBalance(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// handleFreeHubClaim POST /api/harness/freehub/claim {providerId, accountId?,
// includeOnboardingTasks?, dryRun?}。
func (s *Service) handleFreeHubClaim(w http.ResponseWriter, r *http.Request) {
	var req FreeHubClaimRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.FreeHubClaim(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// handleFreeHubClaimAll POST /api/harness/freehub/claim-all {dryRun?,
// includeOnboardingTasks?}（空 body 合法）。
func (s *Service) handleFreeHubClaimAll(w http.ResponseWriter, r *http.Request) {
	var req FreeHubClaimAllRequest
	if err := decodeHarnessJSONOptional(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.FreeHubClaimAll(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// B. Provider CRUD
// ---------------------------------------------------------------------------

func (s *Service) handleProviderList(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ProviderList()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleProviderGet(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ProviderGet(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleProviderCreate(w http.ResponseWriter, r *http.Request) {
	var in config.Provider
	if err := decodeHarnessJSON(w, r, &in, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ProviderCreateApproved(r.Context(), in, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeEnvelope(w, http.StatusCreated, Envelope{OK: true, Data: data})
}

func (s *Service) handleProviderUpdate(w http.ResponseWriter, r *http.Request) {
	var patch ProviderPatch
	if err := decodeHarnessJSON(w, r, &patch, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ProviderUpdateApproved(r.Context(), chi.URLParam(r, "id"), patch, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleProviderDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ProviderDeleteApproved(r.Context(), chi.URLParam(r, "id"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// C. Key 管理（只写不读明文）
// ---------------------------------------------------------------------------

func (s *Service) handleKeyList(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.KeyList(chi.URLParam(r, "providerId"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleKeyAdd(w http.ResponseWriter, r *http.Request) {
	var req KeyAddRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.KeyAdd(chi.URLParam(r, "providerId"), req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeEnvelope(w, http.StatusCreated, Envelope{OK: true, Data: data})
}

func (s *Service) handleKeyUpdate(w http.ResponseWriter, r *http.Request) {
	var req KeyUpdateRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.KeyUpdate(chi.URLParam(r, "providerId"), chi.URLParam(r, "keyId"), req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleKeyDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.KeyDeleteApproved(r.Context(), chi.URLParam(r, "providerId"), []string{chi.URLParam(r, "keyId")}, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// handleKeyDeleteBulk 是 DELETE /providers/{providerId}/keys?keyIds=a,b,c
// 的批量删除入口（与单删共享清理闭环）。
func (s *Service) handleKeyDeleteBulk(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("keyIds")
	var ids []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			ids = append(ids, p)
		}
	}
	if len(ids) == 0 {
		writeErr(w, NewAPIError(ErrCodeValidation, "keyIds query parameter is required (comma-separated)"))
		return
	}
	data, apiErr := s.KeyDeleteApproved(r.Context(), chi.URLParam(r, "providerId"), ids, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// D. Model CRUD 与筛选
// ---------------------------------------------------------------------------

func (s *Service) handleModelList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := ModelListFilter{
		ProviderID:      q.Get("providerId"),
		ManagementMode:  q.Get("managementMode"),
		OnlyAvailable:   boolQuery(q.Get("onlyAvailable")),
		Protocol:        q.Get("protocol"),
		Capability:      q.Get("capability"),
		ModalityProfile: q.Get("modalityProfile"),
		Kind:            q.Get("kind"),
		QuotaType:       q.Get("quotaType"),
		IncludeCombos:   boolQuery(q.Get("includeCombos")),
	}
	data, apiErr := s.ModelList(f)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleModelUpsert(w http.ResponseWriter, r *http.Request) {
	var req ModelUpsertRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ModelUpsert(chi.URLParam(r, "providerId"), chi.URLParam(r, "modelId"), req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleModelDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ModelDeleteApproved(r.Context(), chi.URLParam(r, "providerId"), chi.URLParam(r, "modelId"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// E. 探测与调用
// ---------------------------------------------------------------------------

func (s *Service) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req ProbeRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ModelProbe(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleInvoke(w http.ResponseWriter, r *http.Request) {
	var req InvokeRequest
	if err := decodeHarnessJSON(w, r, &req, s.rt.Load().MaxInvokeBodyMB); err != nil {
		writeErr(w, err)
		return
	}
	if req.Stream {
		// SSE 实时流：handler 内部自管响应（含 tinylab_trace 尾事件）。
		if apiErr := s.InvokeStreamHTTP(w, r, &req); apiErr != nil {
			writeErr(w, apiErr)
		}
		return
	}
	result, apiErr := s.Invoke(&req)
	if apiErr != nil {
		// 上游错误：把已捕获的结果（状态/traceId）合并进 details 供诊断
		// （合并而非覆盖：保留 Invoke 侧已放入的上游 body 等字段）。
		if result != nil {
			merged := make(map[string]any, 4)
			if dm, ok := apiErr.Details.(map[string]any); ok {
				for k, v := range dm {
					merged[k] = v
				}
			}
			merged["status"] = result.Status
			if result.TraceID != "" {
				merged["traceId"] = result.TraceID
			}
			merged["latencyMs"] = result.LatencyMs
			apiErr.Details = merged
		}
		writeErr(w, apiErr)
		return
	}
	writeOK(w, result)
}

// ---------------------------------------------------------------------------
// F. Monitor & Trace
// ---------------------------------------------------------------------------

func (s *Service) handleMonitorSnapshot(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := MonitorSnapshotRequest{
		IncludePlayground: boolQuery(q.Get("includePlayground")),
	}
	if v := q.Get("recentErrorLimit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			req.RecentErrorLimit = n
		}
	}
	data, apiErr := s.MonitorSnapshot(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleTraceDates(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.TraceDates()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleTraceDiagnose(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := TraceDiagnoseRequest{
		Date:     q.Get("date"),
		Provider: q.Get("provider"),
		Model:    q.Get("model"),
	}
	if v := q.Get("windowMinutes"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			req.WindowMinutes = n
		}
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			req.Limit = n
		}
	}
	data, apiErr := s.TraceDiagnose(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleTraceSession(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := TraceSessionRequest{
		SessionKey: chi.URLParam(r, "sessionKey"),
		Date:       q.Get("date"),
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			req.Limit = n
		}
	}
	data, apiErr := s.TraceSession(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleTraceList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	var dedupPtr *bool
	if v := strings.ToLower(strings.TrimSpace(q.Get("dedup"))); v != "" {
		b := v != "false" && v != "0" && v != "no"
		dedupPtr = &b
	}
	f := TraceListFilter{
		Source:          q.Get("source"),
		Date:            q.Get("date"),
		Origin:          q.Get("origin"),
		Provider:        q.Get("provider"),
		Model:           q.Get("model"),
		KeyID:           q.Get("keyId"),
		SessionKey:      q.Get("sessionKey"),
		Provenance:      q.Get("provenance"),
		Status:          q.Get("status"),
		OnlyErrors:      boolQuery(q.Get("onlyErrors")),
		IncludeInflight: boolQuery(q.Get("includeInflight")),
		Dedup:           dedupPtr,
		Limit:           limit,
		Offset:          offset,
		Q:               q.Get("q"),
	}
	data, apiErr := s.TraceList(f)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleTraceGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := TraceGetOptions{
		Format:         q.Get("format"),
		IncludeHeaders: boolQuery(q.Get("includeHeaders")),
		BodyView:       q.Get("bodyView"),
	}
	if v := strings.ToLower(strings.TrimSpace(q.Get("includeBodies"))); v != "" {
		b := v != "false" && v != "0" && v != "no"
		opts.IncludeBodies = &b
	}
	if v := q.Get("maxBodyBytes"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			opts.MaxBodyBytes = n
		}
	}
	if v := q.Get("attempt"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			opts.Attempt = n
		}
	}
	data, apiErr := s.TraceGetWithOptions(chi.URLParam(r, "id"), opts)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// G. Combo CRUD 与排序
// ---------------------------------------------------------------------------

func (s *Service) handleComboList(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ComboList()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboGet(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ComboGet(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboCreate(w http.ResponseWriter, r *http.Request) {
	var req ComboCreateRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ComboCreate(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeEnvelope(w, http.StatusCreated, Envelope{OK: true, Data: data})
}

func (s *Service) handleComboUpdate(w http.ResponseWriter, r *http.Request) {
	var patch ComboPatch
	if err := decodeHarnessJSON(w, r, &patch, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ComboUpdate(chi.URLParam(r, "id"), patch)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.ComboDeleteApproved(r.Context(), chi.URLParam(r, "id"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleComboReorder(w http.ResponseWriter, r *http.Request) {
	var req ReorderRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.ComboReorder(req.IDs)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// H. QuickSlot CRUD 与排序
// ---------------------------------------------------------------------------

func (s *Service) handleQuickSlotList(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.QuickSlotList()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotGet(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.QuickSlotGet(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotCreate(w http.ResponseWriter, r *http.Request) {
	var req QuickSlotCreateRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.QuickSlotCreate(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeEnvelope(w, http.StatusCreated, Envelope{OK: true, Data: data})
}

func (s *Service) handleQuickSlotUpdate(w http.ResponseWriter, r *http.Request) {
	var patch QuickSlotPatch
	if err := decodeHarnessJSON(w, r, &patch, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.QuickSlotUpdate(chi.URLParam(r, "id"), patch)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotDelete(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.QuickSlotDeleteApproved(r.Context(), chi.URLParam(r, "id"), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleQuickSlotReorder(w http.ResponseWriter, r *http.Request) {
	var req ReorderRequest
	if err := decodeHarnessJSON(w, r, &req, 1); err != nil {
		writeErr(w, err)
		return
	}
	data, apiErr := s.QuickSlotReorder(req.IDs)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// ---------------------------------------------------------------------------
// 自发现
// ---------------------------------------------------------------------------

func (s *Service) handleSchema(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.Schema())
}

// buildCommitID 读取构建期嵌入的 VCS 修订（go build 的 buildvcs 戳
// vcs.revision），返回前 7 位短哈希；无戳（go run / 非 VCS 构建 /
// go test 二进制）返回 "dev"。供自发现入口暴露 buildCommit 字段，
// 方便外部测试与排障一眼确认当前运行版本（三轮黑盒精修 P3）。
func buildCommitID() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok || bi == nil {
		return "dev"
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			if len(s.Value) > 7 {
				return s.Value[:7]
			}
			return s.Value
		}
	}
	return "dev"
}

// handleWellKnownAI 处理 GET /.well-known/ai.json：机器可读引导文档
// （黑盒补强第 1 项）。仅回环可达（AuthMiddleware 的 Host/Origin 校验），
// 不泄露任何敏感信息（token 只暴露 authRequired 布尔）。
func (s *Service) handleWellKnownAI(w http.ResponseWriter, r *http.Request) {
	token, passwordEnabled := s.AuthConfig()
	authRequired := token != "" || passwordEnabled
	doc := map[string]any{
		"name":                 "TinyLab Harness",
		"version":              Version,
		"buildCommit":          buildCommitID(),
		"description":          "TinyLab AI 友好可用性管理端口：MCP Streamable HTTP + Harness REST API（Provider/Key/Model 管理、本地引擎控制、探测、全模态调用、Trace）。",
		"mcpEndpoint":          "/mcp",
		"mcpTransport":         "streamable-http",
		"mcpMethods":           "POST /mcp（JSON-RPC 2.0：initialize、ping、tools/list、tools/call、resources/list、resources/read；GET /mcp 为 SSE 通道，DELETE /mcp 关闭会话）",
		"protocolVersion":      "2025-03-26",
		"schemaEndpoint":       "/api/harness/schema",
		"rootEndpoint":         "/api/harness",
		"enginesGuideEndpoint": "/api/harness/engines/guide",
		"approvalsEndpoint":    "/api/harness/approvals",
		"uiEndpoint":           "/api/harness/ui",
		"authRequired":         authRequired,
		"auth": map[string]any{
			"type": "bearer",
			"note": "authRequired=true 时请求需携带 Authorization: Bearer <harness.token>；Host/Origin 必须为本机回环（127.0.0.1/localhost/[::1]）",
		},
		"trustBoundary":        "loopback-only：仅绑定 127.0.0.1，Host/Origin 回环白名单防 DNS Rebinding，不向局域网暴露",
		"directConnectionNote": "Connect directly to loopback bypassing any system HTTP proxy",
		"tools":                len(HarnessTools),
		"resources":            len(MCPResources),
	}
	writeOK(w, doc)
}

// handleHarnessRoot 处理 GET /api/harness（与 /api/harness/）：根摘要
// 路由，指引机器客户端到自发现入口（黑盒补强第 1 项）。
func (s *Service) handleHarnessRoot(w http.ResponseWriter, r *http.Request) {
	writeOK(w, map[string]any{
		"name":            "TinyLab Harness",
		"version":         Version,
		"buildCommit":     buildCommitID(),
		"protocolVersion": "2025-03-26",
		"endpoints": map[string]any{
			"mcp":          "POST /mcp（Streamable HTTP, JSON-RPC 2.0）",
			"mcpStream":    "GET /mcp（Accept: text/event-stream 建立 SSE；否则返回能力元信息 JSON）",
			"schema":       "GET /api/harness/schema",
			"wellKnown":    "GET /.well-known/ai.json",
			"availability": "GET /api/harness/availability",
			"engines":      "GET /api/harness/engines；POST /api/harness/engines/{id}/start|stop、POST /api/harness/engines/stop-all",
			"enginesGuide": "GET /api/harness/engines/guide（本地引擎自包含使用指南、绑定前缀、profile/overrides 与调用示例）",
			"combos":       "GET /api/harness/combos",
			"quickslots":   "GET /api/harness/quickslots",
			"approvals":    "GET /api/harness/approvals；GET /api/harness/approvals/{id}；POST /api/harness/approvals/{id}/wait|cancel（高危操作审批查询、等待与撤销）",
			"settings":     "GET/PATCH /api/harness/settings（系统配置脱敏读取与动态分级更新）",
			"auth":         "GET /api/harness/auth/status；POST /api/harness/auth/password（鉴权状态与管理密码配置）",
			"system":       "POST /api/harness/system/reload|shutdown（配置热重载与优雅关闭）",
			"monitor":      "GET /api/harness/monitor/snapshot；DELETE /api/harness/monitor/usage；POST /api/harness/monitor/reset-quota（监控快照、用量清空与配额锁重置）",
			"traces":       "GET /api/harness/traces|dates|diagnose|sessions/{sessionKey}|{id}；POST /api/harness/traces/clear（请求追踪查询、诊断与清空）",
			"consoleLogs":  "GET/DELETE /api/harness/console-logs（控制台脱敏日志读取与清空）",
			"ui":           "GET /api/harness/ui/catalog|state；POST /api/harness/ui/navigate|modal（受控 Web UI 页面/弹窗导航与状态查询）",
			"invoke":       "POST /api/harness/invoke",
			"probe":        "POST /api/harness/probe",
		},
		"toolsCount": len(HarnessTools),
	})
}

// ---------------------------------------------------------------------------
// 审批辅助端点与 REST 等待参数解析
// ---------------------------------------------------------------------------

func approvalWaitOptsFromRequest(r *http.Request) ApprovalWaitOptions {
	wait := true
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("wait")), "false") {
		wait = false
	}
	waitDur := 60 * time.Second
	if raw := strings.TrimSpace(r.URL.Query().Get("waitSec")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			if sec > 120 {
				sec = 120
			}
			waitDur = time.Duration(sec) * time.Second
		}
	}
	return ApprovalWaitOptions{
		Source:  "rest",
		Wait:    wait,
		WaitDur: waitDur,
	}
}

func (s *Service) handleApprovalList(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	res, apiErr := s.ApprovalList(limit)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, res)
}

func (s *Service) handleApprovalStatus(w http.ResponseWriter, r *http.Request) {
	res, apiErr := s.ApprovalStatus(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, res)
}

func (s *Service) handleApprovalWait(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WaitSec int `json:"waitSec"`
	}
	if err := decodeHarnessJSONOptional(w, r, &body, 1); err != nil {
		writeErr(w, err)
		return
	}
	res, apiErr := s.ApprovalWait(r.Context(), chi.URLParam(r, "id"), body.WaitSec)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, res)
}

func (s *Service) handleApprovalCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeHarnessJSONOptional(w, r, &body, 1); err != nil {
		writeErr(w, err)
		return
	}
	res, apiErr := s.ApprovalCancel(chi.URLParam(r, "id"), body.Reason)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, res)
}
