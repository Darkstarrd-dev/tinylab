// Package monitor provides HTTP handlers for the monitor management API
// (usage ring, quotas, model-keys, reset-quota).
package monitor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	internalusage "github.com/tinylab/tinylab/internal/usage"
)

// Handler exposes the monitor API endpoints.
type Handler struct {
	d *apibase.Deps
}

// NewHandler creates a new Handler.
func NewHandler(d *apibase.Deps) *Handler {
	return &Handler{d: d}
}

// Register registers monitor routes on the given router.
func (h *Handler) Register(r chi.Router) {
	r.Get("/monitor", h.getUsage)
	r.Get("/monitor/playground", h.getPlaygroundUsage)
	r.Get("/monitor/entry/{id}", h.getUsageEntry)
	r.Get("/monitor/summary", h.getUsageSummary)
	r.Get("/monitor/quotas", h.getQuotas)
	r.Get("/monitor/model-keys", h.getModelKeys)
	r.Delete("/monitor", h.clearUsage)
	r.Post("/monitor/reset-quota", h.resetQuota)
}

// decInFlightForKeyID decrements InFlight on the key runtime state whose ID
// matches keyID. The usage entry only carries the key ID, not its provider,
// so matching scans the providers' keys; key IDs are unique per provider in
// practice, and DecInFlight clamps at 0, so an incidental cross-provider
// collision can only under-count, never go negative.
func (h *Handler) decInFlightForKeyID(keyID string) {
	// deprecated wrapper: keep for tests that call with single arg
	h.decInFlightForKey(keyID, "")
}

func (h *Handler) decInFlightForKey(keyID, providerID string) {
	for _, p := range h.d.Reg.ListProviders() {
		if providerID != "" && p.ID != providerID && p.Name != providerID {
			continue
		}
		for _, k := range p.Keys {
			if k.ID == keyID {
				if st := h.d.Reg.GetKeyState(p.ID, k.ID); st != nil {
					st.DecInFlight()
				}
				return
			}
		}
	}
}

// --- Usage ---

func (h *Handler) getUsage(w http.ResponseWriter, r *http.Request) {
	limit := apibase.GetIntQuery(r, "limit", 500)
	offset := apibase.GetIntQuery(r, "offset", 0)

	// 兜底清理：将超过 10 分钟仍未完成的 processing 条目标记为 error，
	// 统一委托 ProxyHandler.SweepStaleEntries，保证按 Source 分流（playground
	// 不污染主 Ring）、按 ProviderID 释放 in-flight、同步通知 TraceSink 与落盘。
	if h.d.ProxyHandler != nil {
		h.d.ProxyHandler.SweepStaleEntries(10 * time.Minute)
	}

	ringEntries := h.d.Usage.All()

	// Merge inflight (processing) entries from the entry tracker so the REST
	// response shows both completed and currently processing requests in a
	// single time-sorted list. The frontend uses each entry's ID for dedup.
	// 排除 playground 来源：那些归 /monitor/playground，避免串入 Recent Requests。
	var inflightEntries []internalusage.Entry
	if h.d.ProxyHandler != nil && h.d.ProxyHandler.EntryTracker != nil {
		for _, e := range h.d.ProxyHandler.EntryTracker.All() {
			if e.Source != "playground" && e.Source != "assistant" {
				inflightEntries = append(inflightEntries, e)
			}
		}
	}

	total := len(ringEntries) + len(inflightEntries)
	if offset >= total {
		offset = 0
	}
	end := offset + limit
	if end > total {
		end = total
	}

	// Sort merged entries by Timestamp DESC before slicing [offset:end] so
	// active in-flight entries are never truncated off the tail when the ring
	// is at capacity.
	combined := make([]internalusage.Entry, 0, total)
	combined = append(combined, inflightEntries...)
	combined = append(combined, ringEntries...)
	sort.SliceStable(combined, func(i, j int) bool {
		return combined[i].Timestamp.After(combined[j].Timestamp)
	})

	// Strip heavy payload fields for the list response to prevent OOM
	// in the browser. Individual entries can be fetched via
	// GET /monitor/entry/{id} when the user opens the detail modal.
	stripped := make([]internalusage.Entry, len(combined[offset:end]))
	for i, e := range combined[offset:end] {
		stripped[i] = e
		stripped[i].ReqPayload = nil
		stripped[i].RespPayload = nil
		stripped[i].ReqHeaders = nil
		stripped[i].RespHeaders = nil
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{
		"total":   total,
		"entries": stripped,
	})
}

// getPlaygroundUsage 返回 Playground 来源的请求列表（独立 ring + playground
// 来源的在途条目），供 Playground 页面左侧列表消费。与 /api/monitor 物理隔离。
func (h *Handler) getPlaygroundUsage(w http.ResponseWriter, r *http.Request) {
	limit := apibase.GetIntQuery(r, "limit", 50)
	offset := apibase.GetIntQuery(r, "offset", 0)

	var ringEntries []internalusage.Entry
	if h.d.PgUsage != nil {
		ringEntries = h.d.PgUsage.All()
	}

	var inflightEntries []internalusage.Entry
	if h.d.ProxyHandler != nil && h.d.ProxyHandler.EntryTracker != nil {
		for _, e := range h.d.ProxyHandler.EntryTracker.All() {
			if e.Source == "playground" || e.Source == "assistant" {
				inflightEntries = append(inflightEntries, e)
			}
		}
	}

	total := len(ringEntries) + len(inflightEntries)
	if offset >= total {
		offset = 0
	}
	end := offset + limit
	if end > total {
		end = total
	}

	combined := make([]internalusage.Entry, 0, total)
	combined = append(combined, inflightEntries...)
	combined = append(combined, ringEntries...)
	sort.SliceStable(combined, func(i, j int) bool {
		return combined[i].Timestamp.After(combined[j].Timestamp)
	})

	// Strip heavy payload fields for the list response to prevent OOM.
	stripped := make([]internalusage.Entry, len(combined[offset:end]))
	for i, e := range combined[offset:end] {
		stripped[i] = e
		stripped[i].ReqPayload = nil
		stripped[i].RespPayload = nil
		stripped[i].ReqHeaders = nil
		stripped[i].RespHeaders = nil
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{
		"total":   total,
		"entries": stripped,
	})
}

// getUsageEntry returns a single usage entry by ID with full payload,
// sourced from the ring buffer or the in-flight entry tracker.
func (h *Handler) getUsageEntry(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "id is required")
		return
	}

	// Check main ring buffer first
	if h.d.Usage != nil {
		if e, ok := h.d.Usage.ByID(id); ok {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(e)
			return
		}
	}

	// Check playground ring buffer
	if h.d.PgUsage != nil {
		if e, ok := h.d.PgUsage.ByID(id); ok {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(e)
			return
		}
	}

	// Check in-flight tracker (processing entries)
	if h.d.ProxyHandler != nil && h.d.ProxyHandler.EntryTracker != nil {
		if e, ok := h.d.ProxyHandler.EntryTracker.Get(id); ok {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(e)
			return
		}
	}

	apibase.WriteAPIError(w, http.StatusNotFound, "entry not found")
}

func (h *Handler) getUsageSummary(w http.ResponseWriter, r *http.Request) {
	summary := h.d.Usage.Summary()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(summary)
}

// ClearUsage 清空内存用量环形缓冲并返回清理前的记录条数，供 Web UI 与 Harness 共享复用。
func (h *Handler) ClearUsage() int {
	if h.d == nil || h.d.Usage == nil {
		return 0
	}
	return h.d.Usage.ClearAndCount()
}

// clearUsage wipes the in-memory usage ring. Kept alongside the other usage
// endpoints rather than in a separate file because it shares the usage domain.
func (h *Handler) clearUsage(w http.ResponseWriter, r *http.Request) {
	h.ClearUsage()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// --- Quota ---

func (h *Handler) getQuotas(w http.ResponseWriter, r *http.Request) {
	bars := h.d.QuotaTracker.All()
	modelStats := h.d.Usage.ModelStats()

	// Build a map of quota bars by "provider/model"
	barMap := make(map[string]int)
	for i := range bars {
		bars[i].HasQuota = true
		barMap[bars[i].Provider+"/"+bars[i].Model] = i
	}

	// Merge usage stats into quota bars; add non-quota models.
	for _, ms := range modelStats {
		key := ms.Provider + "/" + ms.Model
		if idx, ok := barMap[key]; ok {
			bars[idx].SuccessCount = ms.SuccessCount
			bars[idx].ErrorCount = ms.ErrorCount
			bars[idx].InputTokens = ms.InputTokens
			bars[idx].OutputTokens = ms.OutputTokens
		} else {
			newBar := internalusage.QuotaBar{
				Provider:     ms.Provider,
				Model:        ms.Model,
				HasQuota:     false,
				SuccessCount: ms.SuccessCount,
				ErrorCount:   ms.ErrorCount,
				InputTokens:  ms.InputTokens,
				OutputTokens: ms.OutputTokens,
			}
			bars = append(bars, newBar)
			barMap[key] = len(bars) - 1
		}
	}

	// Include models with only in-flight requests. Recent Requests already
	// exposes these entries through EntryTracker, but completed usage has not
	// reached the accumulator yet, so without this provisional bar the quota
	// table stays empty until the first request finishes.
	if h.d.ProxyHandler != nil && h.d.ProxyHandler.EntryTracker != nil {
		for _, entry := range h.d.ProxyHandler.EntryTracker.All() {
			if entry.Source == "playground" || entry.Source == "assistant" || entry.Provider == "" || entry.Model == "" {
				continue
			}
			key := entry.Provider + "/" + entry.Model
			if _, ok := barMap[key]; ok {
				continue
			}
			bars = append(bars, internalusage.QuotaBar{
				Provider: entry.Provider,
				Model:    entry.Model,
				HasQuota: false,
			})
			barMap[key] = len(bars) - 1
		}
	}

	// Fill currentKeyName for each bar (the key the effective rotation strategy
	// would pick next), so the UI can show "in-use" next to the quota progress
	// without requiring an expand.
	for i := range bars {
		// Resolve model alias for display
		bars[i].Alias = h.d.Reg.ResolveModelAliasByID(bars[i].Provider, bars[i].Model)

		ck := h.currentKey(bars[i].Provider, bars[i].Model)
		bars[i].CurrentKeyName = ck.Name
		bars[i].CurrentKeyID = ck.ID

		// Collect key names+IDs that have in-flight requests for this provider/model.
		names := make([]string, 0)
		ids := make([]string, 0)
		for _, p := range h.d.Reg.ListProviders() {
			if p.Name != bars[i].Provider {
				continue
			}
			for _, k := range p.Keys {
				if !k.IsActive {
					continue
				}
				state := h.d.Reg.GetKeyState(p.ID, k.ID)
				if state != nil && state.GetInFlight() > 0 {
					names = append(names, k.Name)
					ids = append(ids, k.ID)
				}
			}
			break
		}
		bars[i].InFlightKeyNames = names
		bars[i].InFlightKeyIDs = ids
	}

	// Recompute TotalUsed/TotalCapacity from per-key runtime states so that
	// exhausted keys (persisted via ExhaustedModelLimits and restored with
	// ModelRemaining==0) are counted even after a restart when QuotaTracker is
	// empty. This overwrites QuotaTracker's in-session aggregates with the
	// authoritative key-state view.
	for i := range bars {
		totalCapacity := 0
		totalUsed := 0
		for _, p := range h.d.Reg.ListProviders() {
			if p.Name != bars[i].Provider && p.ID != bars[i].Provider {
				continue
			}
			for _, k := range p.Keys {
				if !k.IsActive {
					continue
				}
				st := h.d.Reg.GetKeyState(p.ID, k.ID)
				if st == nil {
					continue
				}
				q := st.GetQuota(bars[i].Model)
				if q != nil && q.ModelLimit > 0 {
					totalCapacity += q.ModelLimit
					totalUsed += q.ModelLimit - q.ModelRemaining
				}
			}
			break
		}
		if totalCapacity > 0 {
			bars[i].TotalCapacity = totalCapacity
			bars[i].TotalUsed = totalUsed
			bars[i].HasQuota = true
		}
	}

	// Sort by provider + model for stable ordering
	sort.Slice(bars, func(i, j int) bool {
		ki := bars[i].Provider + "/" + bars[i].Model
		kj := bars[j].Provider + "/" + bars[j].Model
		return ki < kj
	})

	// Inline per-key model detail for every bar (review Bug1/U1: eliminates the
	// frontend's N+1 /monitor/model-keys fetches and their 3s TTL staleness —
	// the dominant contributor to Quota lagging Recent). The frontend reads
	// details[key] directly and only falls back to GET /monitor/model-keys for
	// a bar whose provider was just renamed/added between refreshes.
	details := make(map[string]modelKeysResult, len(bars))
	for i := range bars {
		if res, ok := h.buildModelKeys(bars[i].Provider, bars[i].Model); ok {
			details[bars[i].Provider+"/"+bars[i].Model] = res
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{
		"quotas":    bars,
		"keyDetail": details,
	})
}

// currentKey holds the ID+Name of the key selected by the rotation strategy.
type currentKey struct {
	ID   string
	Name string
}

// currentKey returns the ID and Name of the key that the provider's effective
// rotation strategy would pick right now for the given model. Mirrors the
// ordering logic of getModelKeys so the value shown on the unexpanded quota
// bar matches the top row after expand. Returns zero value when no usable key exists.
func (h *Handler) currentKey(providerName, model string) currentKey {
	var provider *config.Provider
	for _, p := range h.d.Reg.ListProviders() {
		if p.Name == providerName || p.ID == providerName {
			pp := p
			provider = &pp
			break
		}
	}
	if provider == nil {
		return currentKey{}
	}
	strategy := provider.RotationStrategy
	if strategy == "" && h.d.Selector != nil {
		strategy = h.d.Selector.Settings().Strategy
	}
	nimEnabled := h.d.Selector != nil && h.d.Selector.IsNIMEnabled(provider.ID, model)
	nimReqCount := 0
	if nimEnabled {
		nimReqCount = h.d.Selector.EffectiveNIMRequestCount(provider.ID, model)
	}
	type sk struct {
		id          string
		name        string
		usable      bool
		priority    int
		configIdx   int
		rotatedAt   time.Time
		lastUsed    time.Time
		consecCount int
		nimEligible bool
	}
	allUsable := make([]sk, 0, len(provider.Keys))
	nimCands := make([]sk, 0, len(provider.Keys))
	now := time.Now()
	for idx, k := range provider.Keys {
		entry := sk{id: k.ID, name: k.Name, priority: k.Priority, configIdx: idx, nimEligible: true}
		state := h.d.Reg.GetKeyState(provider.ID, k.ID)
		if state != nil {
			func() {
				state.Lock()
				defer state.Unlock()
				entry.usable = k.IsActive
				if unlock, ok := state.ModelLocks[model]; ok && now.Before(unlock) {
					entry.usable = false
				}
				entry.rotatedAt = state.RotatedAt
				entry.lastUsed = state.LastUsedAt
				entry.consecCount = state.ConsecCount
				if nimEnabled {
					entry.nimEligible = state.NIMRequestCount < nimReqCount
				}
			}()
		} else {
			entry.usable = k.IsActive
			if nimEnabled {
				entry.nimEligible = false
			}
		}
		if !entry.usable {
			continue
		}
		allUsable = append(allUsable, entry)
		if nimEnabled && entry.nimEligible {
			nimCands = append(nimCands, entry)
		}
	}
	cands := allUsable
	// 与 filterNIMCandidates 保持一致：仅当仍有未达轮转上限的候选时收窄；全部达上限时回退全集。
	if nimEnabled && len(nimCands) > 0 {
		cands = nimCands
	}
	if len(cands) == 0 {
		return currentKey{}
	}
	// A manually pinned key (Shift+click in the monitor UI) wins while usable,
	// matching SelectKey's preference order.
	if h.d.Selector != nil {
		if pin := h.d.Selector.ManualKey(provider.ID); pin != "" {
			for _, c := range cands {
				if c.id == pin {
					return currentKey{ID: c.id, Name: c.name}
				}
			}
		}
	}
	if strategy == "round-robin" {
		stickyLimit := provider.StickyLimit
		if stickyLimit <= 0 && h.d.Selector != nil {
			stickyLimit = h.d.Selector.Settings().StickyLimit
		}
		if stickyLimit <= 0 {
			stickyLimit = 3
		}
		var current *sk
		var currentLastUsed time.Time
		oldest := &cands[0]
		var oldestTime time.Time
		oldestSet := false
		for i := range cands {
			if cands[i].lastUsed.After(currentLastUsed) {
				currentLastUsed = cands[i].lastUsed
				current = &cands[i]
			}
			if !oldestSet || cands[i].lastUsed.Before(oldestTime) {
				oldestTime = cands[i].lastUsed
				oldest = &cands[i]
				oldestSet = true
			}
		}
		// 尊重粘性上限：未满则保持当前 Key，已满则切换至 LRU oldest。
		if current != nil && current.consecCount < stickyLimit {
			return currentKey{ID: current.id, Name: current.name}
		}
		return currentKey{ID: oldest.id, Name: oldest.name}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if strategy == "failover" {
			if !cands[i].rotatedAt.Equal(cands[j].rotatedAt) {
				return cands[i].rotatedAt.Before(cands[j].rotatedAt)
			}
		}
		if cands[i].priority != cands[j].priority {
			return cands[i].priority < cands[j].priority
		}
		return cands[i].configIdx < cands[j].configIdx
	})
	return currentKey{ID: cands[0].id, Name: cands[0].name}
}

// modelKeysResult is the shared payload shape for per-key model detail,
// returned both by the standalone GET /monitor/model-keys endpoint and
// inlined into GET /monitor/quotas (eliminating the frontend's N+1 detail
// fetches — review Bug1/U1).
type modelKeysResult struct {
	ProviderName     string      `json:"provider"`
	ProviderID       string      `json:"providerId"`
	Model            string      `json:"model"`
	HasQuota         bool        `json:"hasQuota"`
	Keys             []keyDetail `json:"keys"`
	InUseKeyName     string      `json:"inUseKeyName"`
	InUseKeyID       string      `json:"inUseKeyID"`
	RotationStrategy string      `json:"rotationStrategy"`
}

type keyDetail struct {
	KeyID        string  `json:"keyId"`
	KeyName      string  `json:"keyName"`
	IsActive     bool    `json:"isActive"`
	Status       string  `json:"status"`
	HasQuota     bool    `json:"hasQuota"`
	ModelLimit   int     `json:"modelLimit"`
	ModelRemain  int     `json:"modelRemaining"`
	ModelLock    *string `json:"modelLock"`
	LastError    string  `json:"lastError"`
	LastUsedAt   string  `json:"lastUsedAt"`
	RotatedAt    string  `json:"rotatedAt"`
	Priority     int     `json:"priority"`
	ConfigIdx    int     `json:"configIdx"`
	SuccessCount int     `json:"successCount"`
	ErrorCount   int     `json:"errorCount"`
	InputTokens  int     `json:"inputTokens"`
	OutputTokens int     `json:"outputTokens"`
	AvgTTFTMs    int64   `json:"avgTtftMs"`
	AvgSpeed     float64 `json:"avgSpeed"`
	InFlight     int     `json:"inFlight"`
	LiveSpeed    float64 `json:"liveSpeed"`
}

// buildModelKeys computes the per-key model detail for a provider/model,
// sorted by the provider's effective rotation strategy (review Bug1/U1
// refactor: shared by getModelKeys and getQuotas so the frontend gets detail
// inline and never issues N+1 fetches).
func (h *Handler) buildModelKeys(providerName, model string) (modelKeysResult, bool) {
	var provider *config.Provider
	for _, p := range h.d.Reg.ListProviders() {
		if p.Name == providerName || p.ID == providerName {
			pp := p
			provider = &pp
			break
		}
	}
	if provider == nil {
		return modelKeysResult{}, false
	}
	hasQuota := false
	details := make([]keyDetail, 0, len(provider.Keys))

	// Fetch per-key usage stats
	keyStatEntries := h.d.Usage.Accumulator().KeyStatsFor(provider.Name, model)
	keyStatByID := make(map[string]internalusage.KeyStatEntry, len(keyStatEntries))
	for _, kse := range keyStatEntries {
		keyStatByID[kse.KeyID] = kse
	}

	// Fetch live speeds from inflight tracker
	liveSpeeds := make(map[string]float64)
	if h.d.ProxyHandler != nil && h.d.ProxyHandler.Inflight != nil {
		liveSpeeds = h.d.ProxyHandler.Inflight.LiveSpeedForKeys()
	}

	for idx, k := range provider.Keys {
		kd := keyDetail{
			KeyID:     k.ID,
			KeyName:   k.Name,
			IsActive:  k.IsActive,
			Status:    "active",
			Priority:  k.Priority,
			ConfigIdx: idx,
		}
		state := h.d.Reg.GetKeyState(provider.ID, k.ID)
		if state != nil {
			func() {
				state.Lock()
				defer state.Unlock()
				kd.InFlight = state.InFlight
				if unlock, ok := state.ModelLocks[model]; ok {
					if time.Now().Before(unlock) {
						s := unlock.Format("2006-01-02T15:04:05Z07:00")
						kd.ModelLock = &s
						kd.Status = state.ModelStatus[model]
						if kd.Status == "" {
							kd.Status = "cooldown"
						}
					}
				}
				if kd.Status == "" {
					kd.Status = "active"
				}
				kd.LastError = state.ModelErrors[model]
				if !state.LastUsedAt.IsZero() {
					kd.LastUsedAt = state.LastUsedAt.Format("2006-01-02T15:04:05Z07:00")
				}
				if !state.RotatedAt.IsZero() {
					kd.RotatedAt = state.RotatedAt.Format("2006-01-02T15:04:05Z07:00")
				}
				if q := state.ModelQuotas[model]; q != nil {
					kd.HasQuota = true
					kd.ModelLimit = q.ModelLimit
					kd.ModelRemain = q.ModelRemaining
					hasQuota = true
				}
			}()
		}
		if kse, ok := keyStatByID[k.ID]; ok {
			kd.SuccessCount = kse.SuccessCount
			kd.ErrorCount = kse.ErrorCount
			kd.InputTokens = kse.InputTokens
			kd.OutputTokens = kse.OutputTokens
			kd.AvgTTFTMs = kse.AvgTTFTMs
			kd.AvgSpeed = kse.AvgSpeed
		}
		if liveSpeed, ok := liveSpeeds[provider.ID+"/"+k.ID]; ok {
			kd.LiveSpeed = liveSpeed
		}
		details = append(details, kd)
	}

	// Sort details by the provider's effective rotation strategy so the "currently
	// in-use" key lands at the top. Unavailable keys (inactive / cooldown / locked
	// for this model) always sink to the bottom.
	strategy := provider.RotationStrategy
	if strategy == "" {
		strategy = h.d.Selector.Settings().Strategy
	}

	type sortKey struct {
		usable    bool
		t1        time.Time // primary compare, interpretation depends on strategy
		priority  int
		configIdx int
		lastUsed  time.Time
		idx       int // position in details, for stable reassembly
	}
	keys := make([]sortKey, len(details))
	for i, d := range details {
		var lu, rot time.Time
		if d.LastUsedAt != "" {
			var parseErr error
			lu, parseErr = time.Parse(time.RFC3339, d.LastUsedAt)
			if parseErr != nil {
				h.d.Logger.Debug("parse LastUsedAt failed for %s: %v", d.KeyID, parseErr)
			}
		}
		if d.RotatedAt != "" {
			rot, _ = time.Parse(time.RFC3339, d.RotatedAt)
		}
		usable := d.IsActive && d.ModelLock == nil
		keys[i] = sortKey{
			usable:    usable,
			t1:        rot, // failover: RotatedAt asc; never-rotated = zero = front
			priority:  d.Priority,
			configIdx: d.ConfigIdx,
			lastUsed:  lu,
			idx:       i,
		}
	}

	sort.SliceStable(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.usable != b.usable {
			return a.usable
		}
		switch strategy {
		case "round-robin":
			// Most-recently-used usable key first; never-used sinks to bottom.
			if !a.lastUsed.Equal(b.lastUsed) {
				return a.lastUsed.After(b.lastUsed)
			}
			return a.configIdx < b.configIdx
		case "failover":
			// Never-rotated (zero RotatedAt) first, then RotatedAt asc.
			if !a.t1.Equal(b.t1) {
				return a.t1.Before(b.t1)
			}
			if a.priority != b.priority {
				return a.priority < b.priority
			}
			return a.configIdx < b.configIdx
		default: // fill-first
			if a.priority != b.priority {
				return a.priority < b.priority
			}
			return a.configIdx < b.configIdx
		}
	})

	sorted := make([]keyDetail, len(details))
	for i, k := range keys {
		sorted[i] = details[k.idx]
	}
	// Identify the in-use key so the frontend can badge it. A manually pinned
	// key (Shift+click in the monitor UI) wins while usable; otherwise the top
	// usable entry in strategy order is the key SelectKey would pick next.
	inUseKeyName := ""
	inUseKeyID := ""
	if pin := h.d.Selector.ManualKey(provider.ID); pin != "" {
		for _, d := range sorted {
			if d.KeyID == pin && d.IsActive && d.ModelLock == nil {
				inUseKeyName = d.KeyName
				inUseKeyID = d.KeyID
				break
			}
		}
	}
	if inUseKeyID == "" {
		for _, d := range sorted {
			if d.IsActive && d.ModelLock == nil {
				inUseKeyName = d.KeyName
				inUseKeyID = d.KeyID
				break
			}
		}
	}

	return modelKeysResult{
		ProviderName:     providerName,
		ProviderID:       provider.ID,
		Model:            model,
		HasQuota:         hasQuota,
		Keys:             sorted,
		InUseKeyName:     inUseKeyName,
		InUseKeyID:       inUseKeyID,
		RotationStrategy: strategy,
	}, true
}

// getModelKeys serves GET /monitor/model-keys: standalone per-key model
// detail. The frontend normally consumes the inlined copy inside
// GET /monitor/quotas (see getQuotas) and only falls back here for bars whose
// detail could not be inlined.
func (h *Handler) getModelKeys(w http.ResponseWriter, r *http.Request) {
	providerName := r.URL.Query().Get("provider")
	model := r.URL.Query().Get("model")
	if providerName == "" || model == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "provider and model are required")
		return
	}
	res, ok := h.buildModelKeys(providerName, model)
	if !ok {
		apibase.WriteAPIError(w, http.StatusNotFound, "provider not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{
		"provider":         res.ProviderName,
		"providerId":       res.ProviderID,
		"model":            res.Model,
		"hasQuota":         res.HasQuota,
		"keys":             res.Keys,
		"inUseKeyName":     res.InUseKeyName,
		"inUseKeyID":       res.InUseKeyID,
		"rotationStrategy": res.RotationStrategy,
	})
}

// --- Reset Quota ---

// ResetQuotaResult 描述配额与冷却重置的范围和影响统计。
type ResetQuotaResult struct {
	Scope      string `json:"scope"`
	ProviderID string `json:"providerId,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	ResetKeys  int    `json:"resetKeys"`
}

// ResetQuota 共享重置入口：支持全量、按 provider（ID 或名称）或按 model 重置冷却/配额锁并持久化状态。
func (h *Handler) ResetQuota(provider, model string) (ResetQuotaResult, int, error) {
	if h.d == nil || h.d.Reg == nil {
		return ResetQuotaResult{}, http.StatusInternalServerError, fmt.Errorf("monitor handler is not initialized")
	}
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)

	var resolvedID, resolvedName string
	if provider != "" {
		found := false
		for _, p := range h.d.Reg.ListProviders() {
			if p.ID == provider || p.Name == provider {
				resolvedID = p.ID
				resolvedName = p.Name
				found = true
				break
			}
		}
		if !found {
			return ResetQuotaResult{}, http.StatusNotFound, fmt.Errorf("provider %q not found", provider)
		}
	}

	resetKeys := h.d.Reg.ResetCooldowns(resolvedID, model)
	if h.d.StateSaveFn != nil {
		h.d.StateSaveFn()
	}

	scope := "all"
	switch {
	case resolvedID != "" && model != "":
		scope = "provider+model"
	case resolvedID != "":
		scope = "provider"
	case model != "":
		scope = "model"
	}
	if h.d.Logger != nil {
		if scope == "all" {
			h.d.Logger.Info("all cooldowns and quota locks reset via API")
		} else {
			h.d.Logger.Info("cooldowns and quota locks reset via API (scope=%s, provider=%s, model=%s, keys=%d)", scope, resolvedID, model, resetKeys)
		}
	}
	return ResetQuotaResult{
		Scope:      scope,
		ProviderID: resolvedID,
		Provider:   resolvedName,
		Model:      model,
		ResetKeys:  resetKeys,
	}, http.StatusOK, nil
}

func (h *Handler) resetQuota(w http.ResponseWriter, r *http.Request) {
	_, _, _ = h.ResetQuota("", "")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
