// Package pet provides the HTTP and SSE API endpoints for TinyLab's desktop
// pet visual companion (/api/pet/*).
package pet

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	domainpet "github.com/tinylab/tinylab/internal/pet"
)

const (
	maxUploadBodyBytes = domainpet.MaxBundleTotalBytes + 2*1024*1024 // 128 MiB bundle payload + multipart overhead
	maxJSONBodyBytes   = 1 << 20
	svgSandboxCSP      = "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox"
)

// Handler serves /api/pet/* REST, SSE, and asset routes.
type Handler struct {
	d   *apibase.Deps
	svc *domainpet.Service
}

// NewHandler constructs a Handler for the desktop pet API.
func NewHandler(d *apibase.Deps, svc *domainpet.Service) *Handler {
	return &Handler{d: d, svc: svc}
}

func (h *Handler) requireService(w http.ResponseWriter) (*domainpet.Service, bool) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "pet service is not wired")
		return nil, false
	}
	return h.svc, true
}

// readAuthMiddleware permits read-only access either via the normal management
// auth middleware OR via the process-local window token injected into the
// standalone native WebView2 pet window.
func (h *Handler) readAuthMiddleware(authMW func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		protected := next
		if authMW != nil {
			protected = authMW(next)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h.svc != nil {
				tok := r.Header.Get("X-Pet-Token")
				if tok == "" {
					tok = r.URL.Query().Get("petToken")
				}
				if tok != "" && h.svc.ValidateWindowToken(tok) {
					next.ServeHTTP(w, r)
					return
				}
			}
			protected.ServeHTTP(w, r)
		})
	}
}

// getState handles GET /api/pet/state.
func (h *Handler) getState(w http.ResponseWriter, _ *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	apibase.WriteJSON(w, http.StatusOK, svc.Snapshot())
}

// streamEvents handles GET /api/pet/events (SSE stream of pet Snapshot updates).
func (h *Handler) streamEvents(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch, unsub := svc.Subscribe()
	defer unsub()

	sendSnap := func(snap domainpet.Snapshot) bool {
		raw, err := json.Marshal(snap)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: state\ndata: %s\n\n", raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// Send initial authoritative snapshot immediately on connect.
	if !sendSnap(svc.Snapshot()) {
		return
	}

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case snap, open := <-ch:
			if !open {
				return
			}
			if !sendSnap(snap) {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// serveAsset handles GET /api/pet/assets/{id}/{fileName}.
func (h *Handler) serveAsset(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	fileName := chi.URLParam(r, "fileName")
	if !domainpet.IsValidUUID(id) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid pet id")
		return
	}
	customPet, found := svc.FindCustomPet(id)
	if !found {
		apibase.WriteAPIError(w, http.StatusNotFound, "pet not found")
		return
	}
	absPath, mimeType, err := svc.Store().ResolveAssetPath(customPet, fileName)
	if err != nil {
		if errors.Is(err, domainpet.ErrNotFound) {
			apibase.WriteAPIError(w, http.StatusNotFound, "asset not found")
			return
		}
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := os.Open(absPath)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusNotFound, "asset unreadable")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > domainpet.MaxImageBytes {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid asset file")
		return
	}

	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if mimeType == "image/svg+xml" {
		w.Header().Set("Content-Security-Policy", svgSandboxCSP)
	}
	http.ServeContent(w, r, fileName, info.ModTime(), f)
}

// patchConfig handles PATCH /api/pet/config with presence-aware fields.
func (h *Handler) patchConfig(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		Enabled       *bool             `json:"enabled"`
		Visible       *bool             `json:"visible"`
		OutsideWindow *bool             `json:"outsideWindow"`
		PetID         *string           `json:"petId"`
		Model         *string           `json:"model"`
		Size          *int              `json:"size"`
		Anchor        *config.PetAnchor `json:"anchor"`
		ClearAnchor   *bool             `json:"clearAnchor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	cfg := h.d.Reg.Config()
	if body.Enabled != nil {
		cfg.Pet.Enabled = *body.Enabled
	}
	if body.Visible != nil {
		v := *body.Visible
		cfg.Pet.Visible = &v
	}
	if body.OutsideWindow != nil {
		cfg.Pet.OutsideWindow = *body.OutsideWindow
	}
	if body.PetID != nil {
		cfg.Pet.PetID = strings.TrimSpace(*body.PetID)
	}
	if body.Model != nil {
		cfg.Pet.Model = strings.TrimSpace(*body.Model)
	}
	if body.Size != nil {
		cfg.Pet.Size = *body.Size
	}
	if body.ClearAnchor != nil && *body.ClearAnchor {
		cfg.Pet.Anchor = nil
	} else if body.Anchor != nil {
		a := *body.Anchor
		cfg.Pet.Anchor = &a
	}
	config.FinalizePetConfig(&cfg.Pet)

	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, svc.Snapshot())
}

// wake handles POST /api/pet/wake.
func (h *Handler) wake(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		DurationMs int `json:"durationMs"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var d time.Duration
	if body.DurationMs > 0 {
		d = time.Duration(body.DurationMs) * time.Millisecond
	}
	snap := svc.Wake(d)
	apibase.WriteJSON(w, http.StatusOK, snap)
}

// triggerAction handles POST /api/pet/action to play or clear a dynamic pet animation.
func (h *Handler) triggerAction(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		Action     string `json:"action"`
		DurationMs int    `json:"durationMs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	var d time.Duration
	if body.DurationMs > 0 {
		d = time.Duration(body.DurationMs) * time.Millisecond
	}
	snap := svc.TriggerAction(body.Action, d)
	apibase.WriteJSON(w, http.StatusOK, snap)
}

// acknowledge handles POST /api/pet/ack.
func (h *Handler) acknowledge(w http.ResponseWriter, _ *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	snap := svc.Acknowledge()
	apibase.WriteJSON(w, http.StatusOK, snap)
}

// importImage handles POST /api/pet/import/image (multipart/form-data: file + optional label).
func (h *Handler) importImage(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, domainpet.MaxImageBytes+1))
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "failed to read uploaded file")
		return
	}
	if len(data) > domainpet.MaxImageBytes {
		apibase.WriteAPIError(w, http.StatusRequestEntityTooLarge, "image exceeds 64 MiB limit")
		return
	}

	label := r.FormValue("label")
	customPet, err := svc.Store().ImportImage(header.Filename, data, label)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}

	cfg := h.d.Reg.Config()
	cfg.Pet.CustomPets = append(cfg.Pet.CustomPets, customPet)
	cfg.Pet.PetID = customPet.ID
	config.FinalizePetConfig(&cfg.Pet)
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		_ = svc.Store().DeletePetFiles(customPet)
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"pet":   customPet,
		"state": svc.Snapshot(),
	})
}

// importBundle handles POST /api/pet/import/bundle.
// Supports both:
//   - multipart/form-data (`file` = .codex-pet / .zip archive)
//   - application/json (`{"path": "<local directory or pet.json path>"}`)
func (h *Handler) importBundle(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var (
		customPet config.CustomPet
		err       error
	)
	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
		if parseErr := r.ParseMultipartForm(16 << 20); parseErr != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, "invalid multipart upload: "+parseErr.Error())
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		file, header, fErr := r.FormFile("file")
		if fErr != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, "file field is required")
			return
		}
		defer file.Close()
		data, readErr := io.ReadAll(io.LimitReader(file, maxUploadBodyBytes+1))
		if readErr != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, "failed to read uploaded bundle")
			return
		}
		if len(data) > maxUploadBodyBytes {
			apibase.WriteAPIError(w, http.StatusRequestEntityTooLarge, "bundle exceeds size limit")
			return
		}
		customPet, err = svc.Store().ImportBundleFromZIP(data, header.Filename)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		var body struct {
			Path string `json:"path"`
		}
		if decErr := json.NewDecoder(r.Body).Decode(&body); decErr != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		customPet, err = svc.Store().ImportBundleFromDir(body.Path)
	}
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}

	cfg := h.d.Reg.Config()
	cfg.Pet.CustomPets = append(cfg.Pet.CustomPets, customPet)
	cfg.Pet.PetID = customPet.ID
	config.FinalizePetConfig(&cfg.Pet)
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		_ = svc.Store().DeletePetFiles(customPet)
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"pet":   customPet,
		"state": svc.Snapshot(),
	})
}

// deleteCustomPet handles DELETE /api/pet/custom/{id}.
func (h *Handler) deleteCustomPet(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !domainpet.IsValidUUID(id) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid pet id")
		return
	}

	cfg := h.d.Reg.Config()
	idx := -1
	var target config.CustomPet
	for i, cp := range cfg.Pet.CustomPets {
		if cp.ID == id {
			idx = i
			target = cp
			break
		}
	}
	if idx < 0 {
		apibase.WriteAPIError(w, http.StatusNotFound, "custom pet not found")
		return
	}
	cfg.Pet.CustomPets = append(cfg.Pet.CustomPets[:idx], cfg.Pet.CustomPets[idx+1:]...)
	if cfg.Pet.PetID == id {
		cfg.Pet.PetID = config.DefaultBuiltinID
	}
	config.FinalizePetConfig(&cfg.Pet)

	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	_ = svc.Store().DeletePetFiles(target)
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"id":    id,
		"state": svc.Snapshot(),
	})
}
