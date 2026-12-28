package pet

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
)

// ConfigSaver persists a mutated PetConfig back into config.yaml + registry.
type ConfigSaver func(mutate func(*config.PetConfig)) error

// Service tracks live Assistant activity, computes the canonical desktop pet
// animation state, manages custom pet asset storage, fans out SSE updates, and
// coordinates the optional native standalone WebView2 pet window.
type Service struct {
	mu               sync.RWMutex
	store            *Store
	logger           *console.Logger
	saveConfig       ConfigSaver
	cfg              config.PetConfig
	version          int64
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
	errorHoldMs      int64
	nowFn            func() time.Time

	errorTimer  *time.Timer
	waveTimer   *time.Timer
	actionTimer *time.Timer

	subs        map[chan Snapshot]struct{}
	winCtrl     WindowController
	windowToken string
	onTraySync  func()
}

// NewService constructs a Service backed by petsDir and initial cfg.
func NewService(petsDir string, cfg config.PetConfig, logger *console.Logger, saver ConfigSaver) *Service {
	config.FinalizePetConfig(&cfg)
	tok := generateWindowToken()
	return &Service{
		store:            NewStore(petsDir),
		logger:           logger,
		saveConfig:       saver,
		cfg:              clonePetConfig(cfg),
		version:          1,
		activeRuns:       make(map[string]struct{}),
		pendingApprovals: make(map[string]struct{}),
		errorHoldMs:      DefaultErrorHoldMs,
		nowFn:            time.Now,
		subs:             make(map[chan Snapshot]struct{}),
		windowToken:      tok,
	}
}

func generateWindowToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("pet: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// Store returns the asset storage helper.
func (s *Service) Store() *Store { return s.store }

// WindowToken returns the process-local token injected into the standalone
// WebView2 pet window for read-only state/event/asset access when password
// protection is enabled.
func (s *Service) WindowToken() string { return s.windowToken }

// ValidateWindowToken checks tok against the process-local window token in
// constant time.
func (s *Service) ValidateWindowToken(tok string) bool {
	if tok == "" || s.windowToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.windowToken)) == 1
}

// SetWindowController attaches the platform-specific standalone window host
// and immediately synchronizes the current snapshot.
func (s *Service) SetWindowController(wc WindowController) {
	s.mu.Lock()
	s.winCtrl = wc
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
}

// SetTraySyncCallback registers a callback invoked whenever pet config changes
// so native tray menu labels stay in sync.
func (s *Service) SetTraySyncCallback(fn func()) {
	s.mu.Lock()
	s.onTraySync = fn
	s.mu.Unlock()
}

// NotifyWindowStateChanged bumps the snapshot version and notifies subscribers
// after the standalone window opens or closes.
func (s *Service) NotifyWindowStateChanged() {
	s.mu.Lock()
	s.version++
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(snap)
}

// UpdateConfig updates the live PetConfig cache and broadcasts to SSE clients
// and the standalone window controller.
func (s *Service) UpdateConfig(cfg config.PetConfig) {
	config.FinalizePetConfig(&cfg)
	s.mu.Lock()
	s.cfg = clonePetConfig(cfg)
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	traySync := s.onTraySync
	s.mu.Unlock()

	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
	if traySync != nil {
		traySync()
	}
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

// SaveAnchor persists a new screen foot anchor (bottom-center) from the
// standalone WebView2 window.
func (s *Service) SaveAnchor(anchor config.PetAnchor) error {
	if s.saveConfig == nil {
		s.mu.Lock()
		a := anchor
		s.cfg.Anchor = &a
		s.mu.Unlock()
		return nil
	}
	return s.saveConfig(func(p *config.PetConfig) {
		a := anchor
		p.Anchor = &a
	})
}

// RequestMoveInside switches outsideWindow to false and persists the change.
func (s *Service) RequestMoveInside() error {
	if s.saveConfig == nil {
		cfg := s.Config()
		cfg.OutsideWindow = false
		s.UpdateConfig(cfg)
		return nil
	}
	return s.saveConfig(func(p *config.PetConfig) {
		p.OutsideWindow = false
	})
}

// RequestHide sets visible=false and persists the change.
func (s *Service) RequestHide() error {
	if s.saveConfig == nil {
		cfg := s.Config()
		v := false
		cfg.Visible = &v
		s.UpdateConfig(cfg)
		return nil
	}
	return s.saveConfig(func(p *config.PetConfig) {
		v := false
		p.Visible = &v
	})
}

// ToggleFromTray toggles desktop pet visibility from the system tray menu:
// if disabled, enables and shows; if enabled & hidden, shows; if enabled &
// visible, hides.
func (s *Service) ToggleFromTray() error {
	mutate := func(p *config.PetConfig) {
		if !p.Enabled {
			p.Enabled = true
			v := true
			p.Visible = &v
			return
		}
		next := !p.IsVisible()
		p.Visible = &next
	}
	if s.saveConfig == nil {
		cfg := s.Config()
		mutate(&cfg)
		s.UpdateConfig(cfg)
		return nil
	}
	return s.saveConfig(mutate)
}

// OnRunStart records that an Assistant run has started.
func (s *Service) OnRunStart(runID string) {
	if runID == "" {
		return
	}
	s.mu.Lock()
	s.activeRuns[runID] = struct{}{}
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
}

// OnRunEnd records that an Assistant run finished with status
// ("completed" | "error" | "canceled" | "max_steps").
func (s *Service) OnRunEnd(runID, status, errMsg string) {
	s.mu.Lock()
	if runID != "" {
		delete(s.activeRuns, runID)
		prefix := runID + ":"
		for k := range s.pendingApprovals {
			if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
				delete(s.pendingApprovals, k)
			}
		}
	}
	now := s.nowFn().UnixMilli()
	switch status {
	case "error":
		s.lastError = errMsg
		s.lastErrorAt = now
		s.armErrorTimerLocked()
	case "completed", "max_steps":
		s.lastCompletedAt = now
	}
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
}

// OnApprovalPending records a pending tool approval for runID.
func (s *Service) OnApprovalPending(runID, approvalID string) {
	if runID == "" || approvalID == "" {
		return
	}
	s.mu.Lock()
	s.pendingApprovals[runID+":"+approvalID] = struct{}{}
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
}

// OnApprovalResolved removes a resolved/canceled/timed-out approval from the pending set.
func (s *Service) OnApprovalResolved(runID, approvalID string) {
	s.mu.Lock()
	if approvalID != "" && runID != "" {
		delete(s.pendingApprovals, runID+":"+approvalID)
	} else if runID != "" {
		prefix := runID + ":"
		for k := range s.pendingApprovals {
			if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
				delete(s.pendingApprovals, k)
			}
		}
	}
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
}

// Wake triggers the waving/greeting animation for duration (defaults to 3s).
func (s *Service) Wake(duration time.Duration) Snapshot {
	if duration <= 0 {
		duration = time.Duration(DefaultWaveDurationMs) * time.Millisecond
	}
	if duration > 15*time.Second {
		duration = 15 * time.Second
	}
	s.mu.Lock()
	now := s.nowFn().UnixMilli()
	until := now + duration.Milliseconds()
	if until > s.wavingUntil {
		s.wavingUntil = until
	}
	if s.waveTimer != nil {
		s.waveTimer.Stop()
	}
	s.waveTimer = time.AfterFunc(duration+25*time.Millisecond, s.emitTimerTick)
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
	return snap
}

// TriggerAction plays a dynamic animation/scenario name for duration (defaults to 3s;
// passing an empty action clears any active transient action).
func (s *Service) TriggerAction(action string, duration time.Duration) Snapshot {
	action = strings.TrimSpace(action)
	if len(action) > 64 {
		action = action[:64]
	}
	if action == "" {
		return s.ClearAction()
	}
	if duration <= 0 {
		duration = time.Duration(DefaultWaveDurationMs) * time.Millisecond
	}
	if duration > 60*time.Second {
		duration = 60 * time.Second
	}
	s.mu.Lock()
	now := s.nowFn().UnixMilli()
	s.activeAction = action
	s.actionUntil = now + duration.Milliseconds()
	if s.actionTimer != nil {
		s.actionTimer.Stop()
	}
	s.actionTimer = time.AfterFunc(duration+25*time.Millisecond, s.emitTimerTick)
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
	return snap
}

// ClearAction cancels any active transient dynamic action.
func (s *Service) ClearAction() Snapshot {
	s.mu.Lock()
	s.activeAction = ""
	s.actionUntil = 0
	if s.actionTimer != nil {
		s.actionTimer.Stop()
		s.actionTimer = nil
	}
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
	return snap
}

// Acknowledge marks unviewed completions and recent errors as seen so the pet
// returns from review/failed back to idle (unless waving/running/waiting).
func (s *Service) Acknowledge() Snapshot {
	s.mu.Lock()
	now := s.nowFn().UnixMilli()
	if now < s.lastCompletedAt {
		now = s.lastCompletedAt
	}
	if now < s.lastErrorAt {
		now = s.lastErrorAt
	}
	s.lastReviewedAt = now
	s.lastErrorAckAt = now
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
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
	activeAction := s.activeAction
	actionUntil := s.actionUntil
	if activeAction != "" && actionUntil > 0 && actionUntil <= now {
		activeAction = ""
		actionUntil = 0
	}
	base := ReduceBaseAnimation(StateInput{
		PendingApprovals: len(s.pendingApprovals),
		ActiveRuns:       len(s.activeRuns),
		ActiveAction:     activeAction,
		ActionUntil:      actionUntil,
		LastErrorAt:      s.lastErrorAt,
		LastErrorAckAt:   s.lastErrorAckAt,
		ErrorHoldMs:      s.errorHoldMs,
		LastCompletedAt:  s.lastCompletedAt,
		LastReviewedAt:   s.lastReviewedAt,
		WavingUntil:      s.wavingUntil,
		Now:              now,
	})
	winSupported := false
	winOpen := false
	if s.winCtrl != nil {
		winSupported = s.winCtrl.Supported()
		winOpen = s.winCtrl.IsOpen()
	}
	return Snapshot{
		Version:          s.version,
		BaseAnimation:    base,
		ActiveAction:     activeAction,
		ActionUntil:      actionUntil,
		ActiveRuns:       len(s.activeRuns),
		PendingApprovals: len(s.pendingApprovals),
		Unreviewed:       s.lastCompletedAt > 0 && s.lastCompletedAt > s.lastReviewedAt,
		LastError:        s.lastError,
		LastErrorAt:      s.lastErrorAt,
		LastCompletedAt:  s.lastCompletedAt,
		WavingUntil:      s.wavingUntil,
		Config:           clonePetConfig(s.cfg),
		BuiltinPets:      BuiltinPets(),
		WindowSupported:  winSupported,
		WindowOpen:       winOpen,
	}
}

func (s *Service) armErrorTimerLocked() {
	if s.errorHoldMs <= 0 {
		return
	}
	if s.errorTimer != nil {
		s.errorTimer.Stop()
	}
	d := time.Duration(s.errorHoldMs+50) * time.Millisecond
	s.errorTimer = time.AfterFunc(d, s.emitTimerTick)
}

func (s *Service) emitTimerTick() {
	s.mu.Lock()
	s.version++
	snap := s.snapshotLocked()
	wc := s.winCtrl
	s.mu.Unlock()
	s.broadcast(snap)
	if wc != nil {
		wc.Sync(snap)
	}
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

// Close stops background timers and closes the standalone window if open.
func (s *Service) Close() {
	s.mu.Lock()
	if s.errorTimer != nil {
		s.errorTimer.Stop()
		s.errorTimer = nil
	}
	if s.waveTimer != nil {
		s.waveTimer.Stop()
		s.waveTimer = nil
	}
	if s.actionTimer != nil {
		s.actionTimer.Stop()
		s.actionTimer = nil
	}
	wc := s.winCtrl
	s.mu.Unlock()
	if wc != nil {
		wc.Close()
	}
}

func clonePetConfig(in config.PetConfig) config.PetConfig {
	out := in
	if in.Visible != nil {
		v := *in.Visible
		out.Visible = &v
	}
	if in.Anchor != nil {
		a := *in.Anchor
		out.Anchor = &a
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
