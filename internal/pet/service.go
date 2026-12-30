package pet

import (
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
)

type instanceTracker struct {
	activeRuns       map[string]struct{}
	pendingApprovals map[string]struct{} // runID + ":" + approvalID
	lastError        string
	lastErrorAt      int64
	lastErrorAckAt   int64
	lastCompletedAt  int64
	lastReviewedAt   int64
	wavingUntil      int64
	activeAction     string
	actionUntil      int64
	errorTimer       *time.Timer
	waveTimer        *time.Timer
	actionTimer      *time.Timer
}

func newInstanceTracker() *instanceTracker {
	return &instanceTracker{
		activeRuns:       make(map[string]struct{}),
		pendingApprovals: make(map[string]struct{}),
	}
}

func (tr *instanceTracker) stopTimers() {
	if tr.errorTimer != nil {
		tr.errorTimer.Stop()
		tr.errorTimer = nil
	}
	if tr.waveTimer != nil {
		tr.waveTimer.Stop()
		tr.waveTimer = nil
	}
	if tr.actionTimer != nil {
		tr.actionTimer.Stop()
		tr.actionTimer = nil
	}
}

func (tr *instanceTracker) isIdle() bool {
	return len(tr.activeRuns) == 0 && len(tr.pendingApprovals) == 0 &&
		tr.lastError == "" && tr.lastCompletedAt == 0 && tr.wavingUntil == 0 && tr.activeAction == ""
}

func (tr *instanceTracker) toState(now, errorHoldMs int64) InstanceRuntimeState {
	activeAction := tr.activeAction
	actionUntil := tr.actionUntil
	if activeAction != "" && actionUntil > 0 && actionUntil <= now {
		activeAction = ""
		actionUntil = 0
	}
	base := ReduceBaseAnimation(StateInput{
		PendingApprovals: len(tr.pendingApprovals),
		ActiveRuns:       len(tr.activeRuns),
		ActiveAction:     activeAction,
		ActionUntil:      actionUntil,
		LastErrorAt:      tr.lastErrorAt,
		LastErrorAckAt:   tr.lastErrorAckAt,
		ErrorHoldMs:      errorHoldMs,
		LastCompletedAt:  tr.lastCompletedAt,
		LastReviewedAt:   tr.lastReviewedAt,
		WavingUntil:      tr.wavingUntil,
		Now:              now,
	})
	return InstanceRuntimeState{
		BaseAnimation:    base,
		ActiveAction:     activeAction,
		ActionUntil:      actionUntil,
		ActiveRuns:       len(tr.activeRuns),
		PendingApprovals: len(tr.pendingApprovals),
		Unreviewed:       tr.lastCompletedAt > 0 && tr.lastCompletedAt > tr.lastReviewedAt,
		LastError:        tr.lastError,
		LastErrorAt:      tr.lastErrorAt,
		LastCompletedAt:  tr.lastCompletedAt,
		WavingUntil:      tr.wavingUntil,
	}
}

// Service tracks live Assistant activity per pet instance, computes canonical
// in-window desktop pet animation states, manages custom pet asset & compact
// memory storage, and fans out SSE updates.
type Service struct {
	mu          sync.RWMutex
	store       *Store
	memory      *MemoryStore
	logger      *console.Logger
	cfg         config.PetConfig
	version     int64
	instances   map[string]*instanceTracker
	errorHoldMs int64
	nowFn       func() time.Time
	subs        map[chan Snapshot]struct{}
}

// NewService constructs a Service backed by petsDir and initial cfg.
func NewService(petsDir string, cfg config.PetConfig, logger *console.Logger) *Service {
	config.FinalizePetConfig(&cfg)
	s := &Service{
		store:       NewStore(petsDir),
		memory:      NewMemoryStore(petsDir),
		logger:      logger,
		cfg:         clonePetConfig(cfg),
		version:     1,
		instances:   make(map[string]*instanceTracker),
		errorHoldMs: DefaultErrorHoldMs,
		nowFn:       time.Now,
		subs:        make(map[chan Snapshot]struct{}),
	}
	s.ensureConfiguredTrackersLocked()
	return s
}

// Store returns the asset storage helper.
func (s *Service) Store() *Store { return s.store }

// MemoryStore returns the compact per-instance memory storage helper.
func (s *Service) MemoryStore() *MemoryStore { return s.memory }

func (s *Service) primaryInstanceIDLocked() string {
	for _, inst := range s.cfg.Instances {
		if inst.IsPrimary && strings.TrimSpace(inst.ID) != "" {
			return strings.TrimSpace(inst.ID)
		}
	}
	if len(s.cfg.Instances) > 0 && strings.TrimSpace(s.cfg.Instances[0].ID) != "" {
		return strings.TrimSpace(s.cfg.Instances[0].ID)
	}
	return config.DefaultPetInstanceID
}

func (s *Service) resolveInstanceIDLocked(instanceID string) string {
	trimmed := strings.TrimSpace(instanceID)
	if trimmed == "" {
		return s.primaryInstanceIDLocked()
	}
	return trimmed
}

func (s *Service) findInstanceByRunLocked(runID string) string {
	if runID == "" {
		return ""
	}
	for id, tr := range s.instances {
		if _, ok := tr.activeRuns[runID]; ok {
			return id
		}
		prefix := runID + ":"
		for k := range tr.pendingApprovals {
			if strings.HasPrefix(k, prefix) {
				return id
			}
		}
	}
	return ""
}

func (s *Service) getOrCreateTrackerLocked(instanceID string) *instanceTracker {
	id := s.resolveInstanceIDLocked(instanceID)
	tr, ok := s.instances[id]
	if !ok {
		tr = newInstanceTracker()
		s.instances[id] = tr
	}
	return tr
}

func (s *Service) ensureConfiguredTrackersLocked() {
	for _, inst := range s.cfg.Instances {
		id := strings.TrimSpace(inst.ID)
		if id == "" {
			continue
		}
		if _, ok := s.instances[id]; !ok {
			s.instances[id] = newInstanceTracker()
		}
	}
	pid := s.primaryInstanceIDLocked()
	if _, ok := s.instances[pid]; !ok {
		s.instances[pid] = newInstanceTracker()
	}
}

// UpdateConfig updates the live PetConfig cache and broadcasts to SSE clients.
func (s *Service) UpdateConfig(cfg config.PetConfig) {
	config.FinalizePetConfig(&cfg)
	s.mu.Lock()
	s.cfg = clonePetConfig(cfg)
	valid := make(map[string]bool, len(s.cfg.Instances)+1)
	for _, inst := range s.cfg.Instances {
		if id := strings.TrimSpace(inst.ID); id != "" {
			valid[id] = true
		}
	}
	valid[s.primaryInstanceIDLocked()] = true
	for id, tr := range s.instances {
		if !valid[id] && len(tr.activeRuns) == 0 && len(tr.pendingApprovals) == 0 {
			tr.stopTimers()
			delete(s.instances, id)
		}
	}
	s.ensureConfiguredTrackersLocked()
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()

	s.broadcast(snap)
}

// Config returns a deep copy of the active PetConfig.
func (s *Service) Config() config.PetConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePetConfig(s.cfg)
}

// FindCustomPet returns the CustomPet matching id, if present.
func (s *Service) FindCustomPet(id string) (config.CustomPet, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.cfg.CustomPets {
		if p.ID == id {
			return p, true
		}
	}
	return config.CustomPet{}, false
}

// OnRunStart records that an Assistant run has started on the primary instance.
func (s *Service) OnRunStart(runID string) {
	s.OnRunStartInstance("", runID)
}

// OnRunStartInstance records that an Assistant run has started on instanceID.
func (s *Service) OnRunStartInstance(instanceID, runID string) {
	if runID == "" {
		return
	}
	s.mu.Lock()
	tr := s.getOrCreateTrackerLocked(instanceID)
	tr.activeRuns[runID] = struct{}{}
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
}

// OnRunEnd records that an Assistant run finished on the primary (or matching) instance.
func (s *Service) OnRunEnd(runID, status, errMsg string) {
	s.OnRunEndInstance("", runID, status, errMsg)
}

// OnRunEndInstance records that an Assistant run finished on instanceID with
// status ("completed" | "error" | "canceled" | "max_steps").
func (s *Service) OnRunEndInstance(instanceID, runID, status, errMsg string) {
	s.mu.Lock()
	targetID := strings.TrimSpace(instanceID)
	if targetID == "" {
		if found := s.findInstanceByRunLocked(runID); found != "" {
			targetID = found
		} else {
			targetID = s.primaryInstanceIDLocked()
		}
	}
	tr := s.getOrCreateTrackerLocked(targetID)
	if runID != "" {
		delete(tr.activeRuns, runID)
		prefix := runID + ":"
		for k := range tr.pendingApprovals {
			if strings.HasPrefix(k, prefix) {
				delete(tr.pendingApprovals, k)
			}
		}
	}
	now := s.nowFn().UnixMilli()
	switch status {
	case "error":
		tr.lastError = errMsg
		tr.lastErrorAt = now
		s.armErrorTimerLocked(tr)
	case "completed", "max_steps":
		tr.lastCompletedAt = now
	}
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
}

// OnApprovalPending records a pending tool approval on the primary (or matching) instance.
func (s *Service) OnApprovalPending(runID, approvalID string) {
	s.OnApprovalPendingInstance("", runID, approvalID)
}

// OnApprovalPendingInstance records a pending tool approval for runID on instanceID.
func (s *Service) OnApprovalPendingInstance(instanceID, runID, approvalID string) {
	if runID == "" || approvalID == "" {
		return
	}
	s.mu.Lock()
	targetID := strings.TrimSpace(instanceID)
	if targetID == "" {
		if found := s.findInstanceByRunLocked(runID); found != "" {
			targetID = found
		} else {
			targetID = s.primaryInstanceIDLocked()
		}
	}
	tr := s.getOrCreateTrackerLocked(targetID)
	tr.pendingApprovals[runID+":"+approvalID] = struct{}{}
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
}

// OnApprovalResolved removes a resolved/canceled/timed-out approval from the pending set.
func (s *Service) OnApprovalResolved(runID, approvalID string) {
	s.OnApprovalResolvedInstance("", runID, approvalID)
}

// OnApprovalResolvedInstance removes a resolved/canceled/timed-out approval for instanceID.
func (s *Service) OnApprovalResolvedInstance(instanceID, runID, approvalID string) {
	s.mu.Lock()
	targetID := strings.TrimSpace(instanceID)
	if targetID == "" {
		if found := s.findInstanceByRunLocked(runID); found != "" {
			targetID = found
		} else {
			targetID = s.primaryInstanceIDLocked()
		}
	}
	tr := s.getOrCreateTrackerLocked(targetID)
	if approvalID != "" && runID != "" {
		delete(tr.pendingApprovals, runID+":"+approvalID)
	} else if runID != "" {
		prefix := runID + ":"
		for k := range tr.pendingApprovals {
			if strings.HasPrefix(k, prefix) {
				delete(tr.pendingApprovals, k)
			}
		}
	}
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
}

// Wake triggers the waving/greeting animation on the primary instance.
func (s *Service) Wake(duration time.Duration) Snapshot {
	return s.WakeInstance("", duration)
}

// WakeInstance triggers the waving/greeting animation on instanceID (defaults to 3s).
func (s *Service) WakeInstance(instanceID string, duration time.Duration) Snapshot {
	if duration <= 0 {
		duration = time.Duration(DefaultWaveDurationMs) * time.Millisecond
	}
	if duration > 15*time.Second {
		duration = 15 * time.Second
	}
	s.mu.Lock()
	tr := s.getOrCreateTrackerLocked(instanceID)
	now := s.nowFn().UnixMilli()
	until := now + duration.Milliseconds()
	if until > tr.wavingUntil {
		tr.wavingUntil = until
	}
	if tr.waveTimer != nil {
		tr.waveTimer.Stop()
	}
	tr.waveTimer = time.AfterFunc(duration+25*time.Millisecond, s.emitTimerTick)
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
	return snap
}

// TriggerAction plays a dynamic animation/scenario name on the primary instance.
func (s *Service) TriggerAction(action string, duration time.Duration) Snapshot {
	return s.TriggerInstanceAction("", action, duration)
}

// TriggerInstanceAction plays a dynamic animation/scenario name on instanceID.
func (s *Service) TriggerInstanceAction(instanceID, action string, duration time.Duration) Snapshot {
	action = strings.TrimSpace(action)
	if len(action) > 64 {
		action = action[:64]
	}
	if action == "" {
		return s.ClearInstanceAction(instanceID)
	}
	if duration <= 0 {
		duration = time.Duration(DefaultWaveDurationMs) * time.Millisecond
	}
	if duration > 60*time.Second {
		duration = 60 * time.Second
	}
	s.mu.Lock()
	tr := s.getOrCreateTrackerLocked(instanceID)
	now := s.nowFn().UnixMilli()
	tr.activeAction = action
	tr.actionUntil = now + duration.Milliseconds()
	if tr.actionTimer != nil {
		tr.actionTimer.Stop()
	}
	tr.actionTimer = time.AfterFunc(duration+25*time.Millisecond, s.emitTimerTick)
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
	return snap
}

// ClearAction cancels any active transient dynamic action on the primary instance.
func (s *Service) ClearAction() Snapshot {
	return s.ClearInstanceAction("")
}

// ClearInstanceAction cancels any active transient dynamic action on instanceID.
func (s *Service) ClearInstanceAction(instanceID string) Snapshot {
	s.mu.Lock()
	tr := s.getOrCreateTrackerLocked(instanceID)
	tr.activeAction = ""
	tr.actionUntil = 0
	if tr.actionTimer != nil {
		tr.actionTimer.Stop()
		tr.actionTimer = nil
	}
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
	return snap
}

// Acknowledge marks unviewed completions and recent errors on the primary instance as seen.
func (s *Service) Acknowledge() Snapshot {
	return s.AcknowledgeInstance("")
}

// AcknowledgeInstance marks unviewed completions and recent errors on instanceID as seen.
func (s *Service) AcknowledgeInstance(instanceID string) Snapshot {
	s.mu.Lock()
	tr := s.getOrCreateTrackerLocked(instanceID)
	now := s.nowFn().UnixMilli()
	if now < tr.lastCompletedAt {
		now = tr.lastCompletedAt
	}
	if now < tr.lastErrorAt {
		now = tr.lastErrorAt
	}
	tr.lastReviewedAt = now
	tr.lastErrorAckAt = now
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
	return snap
}

// Snapshot returns the current reduced state snapshot.
func (s *Service) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

func (s *Service) snapshotLocked() Snapshot {
	now := s.nowFn().UnixMilli()
	states := make(map[string]InstanceRuntimeState, len(s.cfg.Instances)+len(s.instances))
	for _, inst := range s.cfg.Instances {
		id := strings.TrimSpace(inst.ID)
		if id == "" {
			continue
		}
		if tr, ok := s.instances[id]; ok {
			states[id] = tr.toState(now, s.errorHoldMs)
		} else {
			states[id] = InstanceRuntimeState{BaseAnimation: AnimIdle}
		}
	}
	for id, tr := range s.instances {
		if _, exists := states[id]; !exists {
			states[id] = tr.toState(now, s.errorHoldMs)
		}
	}
	primaryID := s.primaryInstanceIDLocked()
	primary, ok := states[primaryID]
	if !ok {
		primary = InstanceRuntimeState{BaseAnimation: AnimIdle}
		states[primaryID] = primary
	}
	return Snapshot{
		Version:          s.version,
		BaseAnimation:    primary.BaseAnimation,
		ActiveAction:     primary.ActiveAction,
		ActionUntil:      primary.ActionUntil,
		ActiveRuns:       primary.ActiveRuns,
		PendingApprovals: primary.PendingApprovals,
		Unreviewed:       primary.Unreviewed,
		LastError:        primary.LastError,
		LastErrorAt:      primary.LastErrorAt,
		LastCompletedAt:  primary.LastCompletedAt,
		WavingUntil:      primary.WavingUntil,
		InstanceStates:   states,
		Config:           clonePetConfig(s.cfg),
		BuiltinPets:      BuiltinPets(),
	}
}

func (s *Service) armErrorTimerLocked(tr *instanceTracker) {
	if s.errorHoldMs <= 0 {
		return
	}
	if tr.errorTimer != nil {
		tr.errorTimer.Stop()
	}
	d := time.Duration(s.errorHoldMs+50) * time.Millisecond
	tr.errorTimer = time.AfterFunc(d, s.emitTimerTick)
}

func (s *Service) emitTimerTick() {
	s.mu.Lock()
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
}

// Subscribe registers a live SSE subscriber channel and returns an unsubscribe
// function. Slow subscribers drop intermediate frames (latest-snapshot wins).
func (s *Service) Subscribe() (<-chan Snapshot, func()) {
	ch := make(chan Snapshot, 8)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		if _, ok := s.subs[ch]; ok {
			delete(s.subs, ch)
			close(ch)
		}
		s.mu.Unlock()
	}
}

func (s *Service) broadcast(snap Snapshot) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for ch := range s.subs {
		select {
		case ch <- snap:
		default:
			// Drop oldest frame if full so the newest state always lands.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
}

// Close stops background timers cleanly across all tracked instances.
func (s *Service) Close() {
	s.mu.Lock()
	for _, tr := range s.instances {
		tr.stopTimers()
	}
	s.mu.Unlock()
}

func clonePetConfig(in config.PetConfig) config.PetConfig {
	out := in
	if in.Visible != nil {
		v := *in.Visible
		out.Visible = &v
	}
	if in.Instances != nil {
		out.Instances = config.ClonePetInstances(in.Instances)
	} else {
		out.Instances = []config.PetInstanceConfig{}
	}
	if len(in.CustomPets) > 0 {
		out.CustomPets = make([]config.CustomPet, len(in.CustomPets))
		for i, cp := range in.CustomPets {
			cpCopy := cp
			if cp.Sprite != nil {
				sp := *cp.Sprite
				if len(cp.Sprite.Sheets) > 0 {
					sp.Sheets = make(map[string]config.CustomPetSheet, len(cp.Sprite.Sheets))
					for k, sh := range cp.Sprite.Sheets {
						sp.Sheets[k] = sh
					}
				}
				if len(cp.Sprite.Animations) > 0 {
					sp.Animations = make(map[string]config.SpriteAnimation, len(cp.Sprite.Animations))
					for k, anim := range cp.Sprite.Animations {
						ac := anim
						if len(anim.FrameDurationsMs) > 0 {
							ac.FrameDurationsMs = append([]float64(nil), anim.FrameDurationsMs...)
						}
						if anim.Loop != nil {
							lv := *anim.Loop
							ac.Loop = &lv
						}
						if len(anim.Tags) > 0 {
							ac.Tags = append([]string(nil), anim.Tags...)
						}
						sp.Animations[k] = ac
					}
				}
				if len(cp.Sprite.Triggers) > 0 {
					sp.Triggers = make(map[string][]string, len(cp.Sprite.Triggers))
					for k, targets := range cp.Sprite.Triggers {
						sp.Triggers[k] = append([]string(nil), targets...)
					}
				}
				cpCopy.Sprite = &sp
			}
			out.CustomPets[i] = cpCopy
		}
	} else {
		out.CustomPets = []config.CustomPet{}
	}
	return out
}
