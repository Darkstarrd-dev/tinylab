// Package pet provides the HTTP and SSE API endpoints for TinyLab's in-window
// multi-pet desktop companion (/api/pet/*).
package pet

import (
	"bytes"
	"crypto/rand"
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
	"github.com/tinylab/tinylab/internal/fsutil"
	domainpet "github.com/tinylab/tinylab/internal/pet"
)

// PetCreationGuideURL 是硬编码的宠物制作指南白名单 URL（绝不接受客户端传入任意 URL）。
const PetCreationGuideURL = "https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/"

const (
	maxUploadBodyBytes = domainpet.MaxBundleTotalBytes + 2*1024*1024 // 128 MiB bundle payload + multipart overhead
	maxJSONBodyBytes   = 1 << 20
	svgSandboxCSP      = "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox"
)

// Handler serves /api/pet/* REST, SSE, manifest, memory, and asset routes.
type Handler struct {
	d           *apibase.Deps
	svc         *domainpet.Service
	openGuideFn func(string) error
}

// NewHandler constructs a Handler for the desktop pet API.
func NewHandler(d *apibase.Deps, svc *domainpet.Service) *Handler {
	return &Handler{d: d, svc: svc}
}

// SetURLOpener 允许测试注入 URL 打开桩函数，避免单元测试实际拉起系统浏览器。
func (h *Handler) SetURLOpener(fn func(string) error) {
	h.openGuideFn = fn
}

func (h *Handler) requireService(w http.ResponseWriter) (*domainpet.Service, bool) {
	if h.svc == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "pet service is not wired")
		return nil, false
	}
	return h.svc, true
}

func newInstanceUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func isValidPetID(cfg config.PetConfig, petID string) bool {
	for _, b := range domainpet.BuiltinPets() {
		if b.ID == petID {
			return true
		}
	}
	for _, cp := range cfg.CustomPets {
		if cp.ID == petID {
			return true
		}
	}
	return false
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
	if id == config.DefaultBuiltinID {
		data, mimeType, err := domainpet.ReadBuiltinAsset(fileName)
		if err != nil {
			if errors.Is(err, domainpet.ErrNotFound) {
				apibase.WriteAPIError(w, http.StatusNotFound, "asset not found")
				return
			}
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeContent(w, r, fileName, time.Time{}, bytes.NewReader(data))
		return
	}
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

// exportPet 处理 GET /api/pet/export/{id}，支持导出内置默认宠、自定义多图集 bundle 及自定义栅格单图。
func (h *Handler) exportPet(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	var (
		zipBytes   []byte
		exportName string
		err        error
	)
	if id == config.DefaultBuiltinID {
		zipBytes, exportName, err = domainpet.ExportBuiltinZIP()
	} else {
		if !domainpet.IsValidUUID(id) {
			apibase.WriteAPIError(w, http.StatusBadRequest, "invalid pet id")
			return
		}
		customPet, found := svc.FindCustomPet(id)
		if !found {
			apibase.WriteAPIError(w, http.StatusNotFound, "pet not found")
			return
		}
		zipBytes, exportName, err = svc.Store().ExportPetZIP(customPet)
	}
	if err != nil {
		switch {
		case errors.Is(err, domainpet.ErrNotFound):
			apibase.WriteAPIError(w, http.StatusNotFound, "pet asset not found")
		case errors.Is(err, domainpet.ErrTooLarge):
			apibase.WriteAPIError(w, http.StatusRequestEntityTooLarge, err.Error())
		case errors.Is(err, domainpet.ErrBadUUID), errors.Is(err, domainpet.ErrBadPath), errors.Is(err, domainpet.ErrSymlink):
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		default:
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, exportName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}

// openGuide 处理 POST /api/pet/open-guide，仅允许打开硬编码白名单 URL，完全忽略客户端输入。
func (h *Handler) openGuide(w http.ResponseWriter, _ *http.Request) {
	opener := h.openGuideFn
	if opener == nil {
		opener = fsutil.OpenInBrowser
	}
	if err := opener(PetCreationGuideURL); err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"url":   PetCreationGuideURL,
			"error": "failed to open guide URL",
		})
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":  true,
		"url": PetCreationGuideURL,
	})
}

// getManifest handles GET /api/pet/manifest/{id} and exposes only allowlisted
// v3 extension sections for builtin pets and custom bundles.
func (h *Handler) getManifest(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if extras, isBuiltin := domainpet.BuiltinManifestExtras(id); isBuiltin {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=300")
		apibase.WriteJSON(w, http.StatusOK, extras)
		return
	}
	if !domainpet.IsValidUUID(id) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid pet id")
		return
	}
	customPet, found := svc.FindCustomPet(id)
	if !found {
		apibase.WriteAPIError(w, http.StatusNotFound, "pet not found")
		return
	}
	extras, err := svc.Store().ReadManifestExtras(customPet)
	if err != nil {
		switch {
		case errors.Is(err, domainpet.ErrNotFound):
			apibase.WriteAPIError(w, http.StatusNotFound, "manifest not found")
		case errors.Is(err, domainpet.ErrTooLarge):
			apibase.WriteAPIError(w, http.StatusRequestEntityTooLarge, "manifest exceeds size limit")
		case errors.Is(err, domainpet.ErrBadUUID), errors.Is(err, domainpet.ErrBadPath), errors.Is(err, domainpet.ErrSymlink):
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		default:
			apibase.WriteAPIError(w, http.StatusBadRequest, "invalid manifest")
		}
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	apibase.WriteJSON(w, http.StatusOK, extras)
}

type socialPatchBody struct {
	AutonomousEnabled *bool `json:"autonomousEnabled"`
	CooldownSec       *int  `json:"cooldownSec"`
	MaxTurns          *int  `json:"maxTurns"`
	MemoryCompactAt   *int  `json:"memoryCompactAt"`
}

// patchConfig handles PATCH /api/pet/config with presence-aware fields.
func (h *Handler) patchConfig(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		Enabled   *bool                       `json:"enabled"`
		Visible   *bool                       `json:"visible"`
		StageMode *string                     `json:"stageMode"`
		Social    *socialPatchBody            `json:"social"`
		Instances *[]config.PetInstanceConfig `json:"instances"`
		PetID     *string                     `json:"petId"`
		Model     *string                     `json:"model"`
		Size      *int                        `json:"size"`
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
	if body.StageMode != nil {
		cfg.Pet.StageMode = *body.StageMode
	}
	if body.Social != nil {
		if body.Social.AutonomousEnabled != nil {
			cfg.Pet.Social.AutonomousEnabled = *body.Social.AutonomousEnabled
		}
		if body.Social.CooldownSec != nil {
			cfg.Pet.Social.CooldownSec = *body.Social.CooldownSec
		}
		if body.Social.MaxTurns != nil {
			cfg.Pet.Social.MaxTurns = *body.Social.MaxTurns
		}
		if body.Social.MemoryCompactAt != nil {
			cfg.Pet.Social.MemoryCompactAt = *body.Social.MemoryCompactAt
		}
	}
	if body.Instances != nil {
		cfg.Pet.Instances = config.ClonePetInstances(*body.Instances)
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
	if body.PetID != nil || body.Model != nil || body.Size != nil {
		config.SyncPrimaryPetInstance(&cfg.Pet, body.PetID != nil, body.Model != nil, body.Size != nil)
	}
	config.FinalizePetConfig(&cfg.Pet)

	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, svc.Snapshot())
}

// createInstance handles POST /api/pet/instances.
func (h *Handler) createInstance(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		PetID            string              `json:"petId"`
		Name             string              `json:"name"`
		Enabled          *bool               `json:"enabled"`
		Size             int                 `json:"size"`
		Model            string              `json:"model"`
		PersonaPrompt    string              `json:"personaPrompt"`
		Traits           *config.PetTraits   `json:"traits"`
		WebSearchEnabled bool                `json:"webSearchEnabled"`
		HarnessEnabled   *bool               `json:"harnessEnabled"`
		CombatArchetype  string              `json:"combatArchetype"`
		Position         *config.PetPosition `json:"position"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	cfg := h.d.Reg.Config()
	config.FinalizePetConfig(&cfg.Pet)
	if len(cfg.Pet.Instances) >= config.MaxPetInstances {
		apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("max pet instances (%d) reached", config.MaxPetInstances))
		return
	}
	petID := strings.TrimSpace(body.PetID)
	if petID == "" {
		petID = config.DefaultBuiltinID
	}
	if !isValidPetID(cfg.Pet, petID) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "unknown petId")
		return
	}
	id, err := newInstanceUUID()
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to allocate instance id")
		return
	}
	en := true
	if body.Enabled != nil {
		en = *body.Enabled
	}
	he := false
	if body.HarnessEnabled != nil {
		he = *body.HarnessEnabled
	}
	inst := config.PetInstanceConfig{
		ID:               id,
		PetID:            petID,
		Name:             body.Name,
		Enabled:          &en,
		IsPrimary:        false,
		Size:             body.Size,
		Model:            body.Model,
		PersonaPrompt:    body.PersonaPrompt,
		Traits:           body.Traits,
		WebSearchEnabled: body.WebSearchEnabled,
		HarnessEnabled:   &he,
		CombatArchetype:  body.CombatArchetype,
		Position:         body.Position,
	}
	cfg.Pet.Instances = append(cfg.Pet.Instances, inst)
	config.FinalizePetConfig(&cfg.Pet)

	var created config.PetInstanceConfig
	for _, item := range cfg.Pet.Instances {
		if item.ID == id {
			created = item
			break
		}
	}
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"instance": created,
		"state":    svc.Snapshot(),
	})
}

// patchInstance handles PATCH /api/pet/instances/{id} with presence-aware updates.
func (h *Handler) patchInstance(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !domainpet.IsValidInstanceID(id) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid instance id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		PetID            *string             `json:"petId"`
		Name             *string             `json:"name"`
		Enabled          *bool               `json:"enabled"`
		IsPrimary        *bool               `json:"isPrimary"`
		Size             *int                `json:"size"`
		Model            *string             `json:"model"`
		PersonaPrompt    *string             `json:"personaPrompt"`
		Traits           *config.PetTraits   `json:"traits"`
		WebSearchEnabled *bool               `json:"webSearchEnabled"`
		HarnessEnabled   *bool               `json:"harnessEnabled"`
		CombatArchetype  *string             `json:"combatArchetype"`
		Position         *config.PetPosition `json:"position"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	cfg := h.d.Reg.Config()
	config.FinalizePetConfig(&cfg.Pet)
	idx := -1
	for i, item := range cfg.Pet.Instances {
		if item.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		apibase.WriteAPIError(w, http.StatusNotFound, "instance not found")
		return
	}
	inst := &cfg.Pet.Instances[idx]
	if body.PetID != nil {
		nextPetID := strings.TrimSpace(*body.PetID)
		if !isValidPetID(cfg.Pet, nextPetID) {
			apibase.WriteAPIError(w, http.StatusBadRequest, "unknown petId")
			return
		}
		inst.PetID = nextPetID
	}
	if body.Name != nil {
		inst.Name = *body.Name
	}
	if body.Enabled != nil {
		v := *body.Enabled
		inst.Enabled = &v
	}
	if body.IsPrimary != nil && *body.IsPrimary {
		for i := range cfg.Pet.Instances {
			cfg.Pet.Instances[i].IsPrimary = (i == idx)
		}
	}
	if body.Size != nil {
		inst.Size = *body.Size
	}
	if body.Model != nil {
		inst.Model = *body.Model
	}
	if body.PersonaPrompt != nil {
		inst.PersonaPrompt = *body.PersonaPrompt
	}
	if body.Traits != nil {
		tr := *body.Traits
		inst.Traits = &tr
	}
	if body.WebSearchEnabled != nil {
		inst.WebSearchEnabled = *body.WebSearchEnabled
	}
	if body.HarnessEnabled != nil {
		v := *body.HarnessEnabled
		inst.HarnessEnabled = &v
	}
	if body.CombatArchetype != nil {
		inst.CombatArchetype = *body.CombatArchetype
	}
	if body.Position != nil {
		pos := *body.Position
		inst.Position = &pos
	}
	config.FinalizePetConfig(&cfg.Pet)

	var updated config.PetInstanceConfig
	for _, item := range cfg.Pet.Instances {
		if item.ID == id {
			updated = item
			break
		}
	}
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"instance": updated,
		"state":    svc.Snapshot(),
	})
}

// deleteInstance handles DELETE /api/pet/instances/{id}.
func (h *Handler) deleteInstance(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !domainpet.IsValidInstanceID(id) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid instance id")
		return
	}

	cfg := h.d.Reg.Config()
	config.FinalizePetConfig(&cfg.Pet)
	if len(cfg.Pet.Instances) <= 1 {
		apibase.WriteAPIError(w, http.StatusBadRequest, "at least one pet instance must remain")
		return
	}
	idx := -1
	wasPrimary := false
	for i, item := range cfg.Pet.Instances {
		if item.ID == id {
			idx = i
			wasPrimary = item.IsPrimary
			break
		}
	}
	if idx < 0 {
		apibase.WriteAPIError(w, http.StatusNotFound, "instance not found")
		return
	}
	cfg.Pet.Instances = append(cfg.Pet.Instances[:idx], cfg.Pet.Instances[idx+1:]...)
	if wasPrimary && len(cfg.Pet.Instances) > 0 {
		cfg.Pet.Instances[0].IsPrimary = true
	}
	config.FinalizePetConfig(&cfg.Pet)

	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	_ = svc.MemoryStore().Delete(id)
	svc.UpdateConfig(cfg.Pet)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"id":    id,
		"state": svc.Snapshot(),
	})
}

func (h *Handler) requireInstance(w http.ResponseWriter, id string) bool {
	if !domainpet.IsValidInstanceID(id) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid instance id")
		return false
	}
	cfg := h.d.Reg.Config()
	config.FinalizePetConfig(&cfg.Pet)
	for _, inst := range cfg.Pet.Instances {
		if inst.ID == id {
			return true
		}
	}
	apibase.WriteAPIError(w, http.StatusNotFound, "instance not found")
	return false
}

// getInstanceMemory handles GET /api/pet/instances/{id}/memory.
func (h *Handler) getInstanceMemory(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !h.requireInstance(w, id) {
		return
	}
	mem, err := svc.MemoryStore().Load(id)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, mem)
}

// putInstanceMemory handles PUT /api/pet/instances/{id}/memory.
func (h *Handler) putInstanceMemory(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !h.requireInstance(w, id) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var mem domainpet.PetMemoryFile
	if err := json.NewDecoder(r.Body).Decode(&mem); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	saved, err := svc.MemoryStore().Save(id, mem)
	if err != nil {
		if errors.Is(err, domainpet.ErrBadInstanceID) || errors.Is(err, domainpet.ErrBadPath) || errors.Is(err, domainpet.ErrSymlink) {
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save memory")
		return
	}
	apibase.WriteJSON(w, http.StatusOK, saved)
}

// resetInstanceMemory handles POST /api/pet/instances/{id}/memory/reset.
func (h *Handler) resetInstanceMemory(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !h.requireInstance(w, id) {
		return
	}
	empty, err := svc.MemoryStore().Reset(id)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to reset memory")
		return
	}
	apibase.WriteJSON(w, http.StatusOK, empty)
}

// wake handles POST /api/pet/wake with optional instanceId.
func (h *Handler) wake(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body struct {
		InstanceID string `json:"instanceId"`
		DurationMs int    `json:"durationMs"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	instID := strings.TrimSpace(body.InstanceID)
	if instID != "" && !domainpet.IsValidInstanceID(instID) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid instance id")
		return
	}
	var d time.Duration
	if body.DurationMs > 0 {
		d = time.Duration(body.DurationMs) * time.Millisecond
	}
	snap := svc.WakeInstance(instID, d)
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
		InstanceID string `json:"instanceId"`
		Action     string `json:"action"`
		DurationMs int    `json:"durationMs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	instID := strings.TrimSpace(body.InstanceID)
	if instID != "" && !domainpet.IsValidInstanceID(instID) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid instance id")
		return
	}
	var d time.Duration
	if body.DurationMs > 0 {
		d = time.Duration(body.DurationMs) * time.Millisecond
	}
	snap := svc.TriggerInstanceAction(instID, body.Action, d)
	apibase.WriteJSON(w, http.StatusOK, snap)
}

// acknowledge handles POST /api/pet/ack with optional instanceId.
func (h *Handler) acknowledge(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.requireService(w)
	if !ok {
		return
	}
	instID := ""
	if r != nil && r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		var body struct {
			InstanceID string `json:"instanceId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		instID = strings.TrimSpace(body.InstanceID)
	}
	if instID != "" && !domainpet.IsValidInstanceID(instID) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid instance id")
		return
	}
	snap := svc.AcknowledgeInstance(instID)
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
	config.SyncPrimaryPetInstance(&cfg.Pet, true, false, false)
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
	config.SyncPrimaryPetInstance(&cfg.Pet, true, false, false)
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

// deleteCustomPet handles DELETE /api/pet/custom/{id} and resets any instance
// referencing that custom appearance back to the default built-in pet.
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
	for i := range cfg.Pet.Instances {
		if cfg.Pet.Instances[i].PetID == id {
			cfg.Pet.Instances[i].PetID = config.DefaultBuiltinID
		}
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
