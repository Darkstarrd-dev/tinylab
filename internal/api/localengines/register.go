// Package localengines exposes Web UI management endpoints for Local Engines
// under /api/local-engines*, reusing the Harness Service single-core engine
// config and lifecycle methods so UI and Harness API stay 100% in sync without
// requiring the Web UI to supply a Harness bearer token.
package localengines

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/localengine"
)

// Handler serves /api/local-engines* for the Settings Local Engine modal.
type Handler struct {
	d   *apibase.Deps
	svc *harness.Service
}

// NewHandler constructs a localengines Handler. svc may be nil in minimal tests.
func NewHandler(d *apibase.Deps, svc *harness.Service) *Handler {
	return &Handler{d: d, svc: svc}
}

// Register mounts the local engine Web UI routes on r (already under /api).
func (h *Handler) Register(r chi.Router) {
	r.Get("/local-engines", h.list)
	r.Put("/local-engines/{id}", h.upsert)
	r.Put("/local-engines/{id}/enabled", h.setEnabled)
	r.Delete("/local-engines/{id}", h.delete)
	r.Post("/local-engines/{id}/start", h.start)
	r.Post("/local-engines/{id}/stop", h.stop)
	r.Post("/local-engines/stop-all", h.stopAll)
	r.Get("/local-engines/{id}/logs", h.logs)
}

type engineItemDTO struct {
	ID       string                `json:"id"`
	Spec     config.EngineSpec     `json:"spec"`
	Instance *localengine.Instance `json:"instance,omitempty"`
}

func writeHarnessErr(w http.ResponseWriter, apiErr *harness.APIError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(apiErr.Status())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":   apiErr.Message,
		"code":    apiErr.Code,
		"details": apiErr.Details,
	})
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		cfg := h.d.Reg.Config()
		items := make([]engineItemDTO, 0, len(cfg.LocalEngines.Engines))
		ids := make([]string, 0, len(cfg.LocalEngines.Engines))
		for id := range cfg.LocalEngines.Engines {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			spec := cfg.LocalEngines.Engines[id]
			spec.ID = id
			items = append(items, engineItemDTO{ID: id, Spec: spec})
		}
		apibase.WriteJSON(w, http.StatusOK, map[string]any{
			"enabled":        cfg.LocalEngines.Enabled,
			"controlEnabled": false,
			"readOnly":       false,
			"engines":        items,
		})
		return
	}

	cfgResp := h.svc.EngineConfig()
	listResp := h.svc.EngineList()
	instByID := make(map[string]localengine.Instance, len(listResp.Engines))
	for _, inst := range listResp.Engines {
		instByID[inst.EngineID] = inst
	}

	idSet := make(map[string]struct{}, len(cfgResp.Engines)+len(instByID))
	for id := range cfgResp.Engines {
		idSet[id] = struct{}{}
	}
	for id := range instByID {
		idSet[id] = struct{}{}
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	items := make([]engineItemDTO, 0, len(ids))
	for _, id := range ids {
		spec := cfgResp.Engines[id]
		spec.ID = id
		item := engineItemDTO{ID: id, Spec: spec}
		if inst, ok := instByID[id]; ok {
			cp := inst
			item.Instance = &cp
		}
		items = append(items, item)
	}

	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"enabled":        cfgResp.Enabled,
		"controlEnabled": listResp.ControlEnabled,
		"readOnly":       listResp.ReadOnly,
		"engines":        items,
	})
}

func (h *Handler) upsert(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	id := chi.URLParam(r, "id")
	var spec config.EngineSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	saved, apiErr := h.svc.EngineUpsert(id, spec)
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "engine": saved})
}

func (h *Handler) setEnabled(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.Enabled == nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	res, apiErr := h.svc.EngineSetEnabled(chi.URLParam(r, "id"), *req.Enabled)
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	res, apiErr := h.svc.EngineDelete(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	var req harness.EngineStartRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
	}
	req.EngineID = chi.URLParam(r, "id")
	inst, apiErr := h.svc.EngineStart(r.Context(), req)
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, inst)
}

func (h *Handler) stop(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	inst, apiErr := h.svc.EngineStop(r.Context(), chi.URLParam(r, "id"))
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, inst)
}

func (h *Handler) stopAll(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	res, apiErr := h.svc.EngineStopAll(r.Context())
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) logs(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "local engine service unavailable")
		return
	}
	res, apiErr := h.svc.EngineLogs(chi.URLParam(r, "id"))
	if apiErr != nil {
		writeHarnessErr(w, apiErr)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, res)
}
