package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/logredact"
)

const (
	// DefaultMaxSteps limits tool-calling iterations per user turn.
	DefaultMaxSteps = 16
	// MaxAllowedSteps is the hard upper bound for per-request maxSteps.
	MaxAllowedSteps = 32
)

// ErrSessionBusy is returned if a second run tries to start concurrently on
// the same session ID.
var ErrSessionBusy = errors.New("assistant session already has an active run")

// ErrRunNotFound is returned when canceling an unknown or finished run ID.
var ErrRunNotFound = errors.New("assistant run not found")

// EngineOptions configures the assistant foundation Engine.
type EngineOptions struct {
	Registry        *Registry
	LLM             LLMClient
	Sessions        SessionStore
	Logs            *SessionLogStore
	ExportDir       string
	Media           *MediaStore
	Logger          *console.Logger
	DefaultStrategy ExposureStrategy
	DefaultPolicy   PolicyEngine
	Approvals       *ApprovalBroker
	AdvancedRuntime    AdvancedRuntime
	Hooks              []Hook
	MaxSteps           int
	MaxRepeatToolCalls int
	StreamWatchdog     *StreamWatchdogConfig
}

type activeRun struct {
	cancel    context.CancelFunc
	ownerID   string
	sessionID string
}

// Engine orchestrates multi-step intelligent assistant runs: context assembly,
// capability exposure, streaming LLM tool calling, risk-tiered approval gating,
// lifecycle hooks, and session management.
type Engine struct {
	reg       *Registry
	llm       LLMClient
	sessions  SessionStore
	logs      *SessionLogStore
	exportDir string
	media     *MediaStore
	logger    *console.Logger
	strategy  ExposureStrategy
	policy    PolicyEngine
	approvals          *ApprovalBroker
	advanced           AdvancedRuntime
	maxSteps           int
	maxRepeatToolCalls int

	hooksMu sync.RWMutex
	hooks   []Hook

	observersMu sync.RWMutex
	observers   []func(Event)

	runsMu      sync.Mutex
	activeRuns  map[string]activeRun // runID -> activeRun
	sessionBusy map[string]string    // sessionID -> runID
}

// NewEngine constructs an Engine with sensible production defaults for omitted
// optional dependencies.
func NewEngine(opts EngineOptions) *Engine {
	reg := opts.Registry
	if reg == nil {
		reg = NewRegistry()
	}
	// Ensure core context providers are always present unless already registered.
	if len(reg.ContextProviders()) == 0 {
		reg.RegisterContextProvider(CoreInstructionContextProvider{})
		reg.RegisterContextProvider(CatalogContextProvider{})
	}
	sessions := opts.Sessions
	if sessions == nil {
		sessions = NewMemorySessionStore(DefaultMaxSessions)
	}
	logs := opts.Logs
	if logs == nil {
		logs = NewSessionLogStore(DefaultMaxSessionLogs)
	}
	if evictor, ok := sessions.(interface{ SetEvictHook(func([]string)) }); ok {
		evictor.SetEvictHook(logs.DeleteMany)
	}
	strategy := opts.DefaultStrategy
	if strategy == nil {
		strategy = HybridExposureStrategy{}
	}
	policy := opts.DefaultPolicy
	if policy == nil {
		policy = TieredPolicy{}
	}
	approvals := opts.Approvals
	if approvals == nil {
		approvals = NewApprovalBroker(DefaultApprovalTimeout)
	}
	maxSteps := opts.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	if maxSteps > MaxAllowedSteps {
		maxSteps = MaxAllowedSteps
	}
	maxRepeat := opts.MaxRepeatToolCalls
	if maxRepeat <= 0 {
		maxRepeat = DefaultMaxRepeatToolCalls
	}
	if opts.StreamWatchdog != nil && opts.LLM != nil {
		if wdSetter, ok := opts.LLM.(interface{ SetWatchdogConfig(StreamWatchdogConfig) }); ok {
			wdSetter.SetWatchdogConfig(*opts.StreamWatchdog)
		}
	}
	eng := &Engine{
		reg:                reg,
		llm:                opts.LLM,
		sessions:           sessions,
		logs:               logs,
		exportDir:          strings.TrimSpace(opts.ExportDir),
		media:              opts.Media,
		logger:             opts.Logger,
		strategy:           strategy,
		policy:             policy,
		approvals:          approvals,
		advanced:           opts.AdvancedRuntime,
		maxSteps:           maxSteps,
		maxRepeatToolCalls: maxRepeat,
		hooks:              append([]Hook(nil), opts.Hooks...),
		activeRuns:         make(map[string]activeRun),
		sessionBusy:        make(map[string]string),
	}
	// 幂等注册分析会话上下文注入器（Priority=45，位于 CoreInstruction 与 Catalog 之后）。
	reg.RegisterContextProvider(AttachedSessionLogContextProvider{
		FallbackResolver: func(ownerID, sourceID string) string {
			srcLog, err := eng.GetSessionLog(ownerID, sourceID)
			if err != nil || srcLog == nil {
				return ""
			}
			md, _ := RenderSessionLogMarkdown(srcLog, DefaultMaxAttachedLogBytes)
			return md
		},
	})
	return eng
}

// Registry returns the capability/resource/context registry for dynamic
// extension registration.
func (e *Engine) Registry() *Registry { return e.reg }

// Sessions returns the session store.
func (e *Engine) Sessions() SessionStore { return e.sessions }

// Logs returns the in-memory bounded SessionLogStore.
func (e *Engine) Logs() *SessionLogStore { return e.logs }

// Media returns the optional MediaStore backing multimodal attachments.
func (e *Engine) Media() *MediaStore { return e.media }

// GetSessionLog 返回指定会话的完整内存日志；若进程重启内存未命中则由持久化消息重建降级日志。
func (e *Engine) GetSessionLog(ownerID, sessionID string) (*SessionLog, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrSessionNotFound
	}
	sess, sessFound := e.sessions.Get(sessionID)
	if sessFound && ownerID != "" && sess.OwnerID != "" && sess.OwnerID != ownerID {
		return nil, ErrSessionForbidden
	}
	if e.logs != nil {
		logEntry, ok, err := e.logs.GetForOwner(ownerID, sessionID)
		if err != nil {
			return nil, err
		}
		if ok && logEntry != nil {
			return logEntry, nil
		}
	}
	if sessFound && sess != nil {
		return BuildFallbackSessionLog(sess), nil
	}
	return nil, ErrSessionNotFound
}

// SaveSessionLog 将指定会话日志渲染为 Markdown 并原子写入服务端固定目录 {configDir}/session-logs/。
func (e *Engine) SaveSessionLog(ownerID, sessionID string) (*SavedSessionLogInfo, error) {
	if strings.TrimSpace(e.exportDir) == "" {
		return nil, ErrLogExportUnavailable
	}
	slog, err := e.GetSessionLog(ownerID, sessionID)
	if err != nil {
		return nil, err
	}
	md, _ := RenderSessionLogMarkdown(slog, DefaultMaxSessionLogBytes)
	if err := os.MkdirAll(e.exportDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to prepare session-logs directory")
	}

	base := fmt.Sprintf("session-%s-%s", time.Now().Format("20060102-150405"), shortAlphaNumID(sessionID, 8))
	fileName := base + ".md"
	fullPath := filepath.Join(e.exportDir, fileName)
	for idx := 2; idx <= 99; idx++ {
		if _, statErr := os.Stat(fullPath); os.IsNotExist(statErr) {
			break
		}
		fileName = fmt.Sprintf("%s-%d.md", base, idx)
		fullPath = filepath.Join(e.exportDir, fileName)
	}
	if err := writeExportFileAtomic(fullPath, []byte(md), 0o600); err != nil {
		return nil, fmt.Errorf("failed to write session log file")
	}
	return &SavedSessionLogInfo{
		FileName:     fileName,
		RelativePath: SessionLogsDirName + "/" + fileName,
		Bytes:        len(md),
		Partial:      slog.Partial,
	}, nil
}

// writeExportFileAtomic 专用于一次性导出文件（如 session-logs/*.md）：
// 任意步骤失败或 Windows 重命名回退时均彻底清理临时文件，不在导出目录遗留无主 .tmp。
func writeExportFileAtomic(destPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(destPath)
	f, err := os.CreateTemp(dir, ".session-log-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleaned := false
	cleanup := func() {
		if !cleaned {
			cleaned = true
			_ = os.Remove(tmpPath)
		}
	}
	defer cleanup()

	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		// Windows 目标文件短暂被占用等场景下，回退直接写盘并确保删除临时文件。
		cleanup()
		return os.WriteFile(destPath, data, perm)
	}
	cleaned = true
	return nil
}

// CreateAnalysisSession 基于源会话的完整日志创建一个新的诊断分析会话（不触发任何 LLM 调用）。
func (e *Engine) CreateAnalysisSession(ownerID, sourceSessionID, targetModel string) (*Session, error) {
	srcLog, err := e.GetSessionLog(ownerID, sourceSessionID)
	if err != nil {
		return nil, err
	}
	fullMD, _ := RenderSessionLogMarkdown(srcLog, DefaultMaxSessionLogBytes)
	attachedMD, truncated := RenderSessionLogMarkdown(srcLog, DefaultMaxAttachedLogBytes)

	sourceTitle := ""
	sourceModel := ""
	sourcePolicy := ""
	if srcSess, ok := e.sessions.Get(sourceSessionID); ok && srcSess != nil {
		sourceTitle = SessionDisplayFirstMessage(srcSess)
		sourceModel = srcSess.Model
		sourcePolicy = srcSess.Policy
	}
	if sourceModel == "" && len(srcLog.Runs) > 0 {
		sourceModel = srcLog.Runs[len(srcLog.Runs)-1].Model
	}
	if sourceTitle == "" && len(srcLog.Runs) > 0 {
		clean := strings.Join(strings.Fields(srcLog.Runs[0].UserMessage), " ")
		runes := []rune(clean)
		if len(runes) > maxFirstMessageRunes {
			sourceTitle = string(runes[:maxFirstMessageRunes]) + "…"
		} else {
			sourceTitle = clean
		}
	}
	if sourceTitle == "" {
		sourceTitle = sourceSessionID
	}

	totalSteps := 0
	totalToolCalls := 0
	for _, r := range srcLog.Runs {
		totalSteps += len(r.Steps)
		for _, st := range r.Steps {
			totalToolCalls += len(st.ToolCalls)
		}
	}

	newSess := e.sessions.GetOrCreate("")
	newSess.OwnerID = ownerID
	newSess.Model = strings.TrimSpace(targetModel)
	newSess.Strategy = e.strategy.Name()
	// 安全护栏 1：挂载不可信历史日志的分析会话强制使用 tiered（若 Harness 只读或源会话为 read-only 则保持 read-only），绝不默认 auto。
	if (e.reg != nil && e.reg.HarnessReadOnly()) || sourcePolicy == PolicyReadOnly {
		newSess.Policy = PolicyReadOnly
	} else {
		newSess.Policy = PolicyTiered
	}
	// 安全护栏 2：强制关闭 AdvancedMode。
	newSess.AdvancedMode = false
	newSess.Title = fmt.Sprintf("[Analyze #%s] %s", shortAlphaNumID(sourceSessionID, 6), sourceTitle)
	newSess.AttachedContext = &AttachedSessionLog{
		SourceSessionID: sourceSessionID,
		SourceModel:     sourceModel,
		SourceTitle:     sourceTitle,
		AttachedAt:      time.Now(),
		Partial:         srcLog.Partial,
		TotalRuns:       len(srcLog.Runs),
		TotalSteps:      totalSteps,
		TotalToolCalls:  totalToolCalls,
		OriginalBytes:   len(fullMD),
		Truncated:       truncated,
		Content:         attachedMD,
	}
	e.sessions.Save(newSess)
	return newSess, nil
}

// OwnsMedia 严格核实 mediaID 是否被属于 ownerID 的某条活跃会话消息引用。
func (e *Engine) OwnsMedia(ownerID, mediaID string) bool {
	if ownerID == "" || !IsValidMediaUUID(mediaID) {
		return false
	}
	insp, ok := e.sessions.(MediaSessionInspector)
	if !ok {
		return false
	}
	return insp.OwnsMedia(ownerID, mediaID)
}

// RegisterHook appends (or replaces by ID) a lifecycle Hook.
func (e *Engine) RegisterHook(h Hook) {
	if h == nil || strings.TrimSpace(h.ID()) == "" {
		return
	}
	e.hooksMu.Lock()
	defer e.hooksMu.Unlock()
	for i, existing := range e.hooks {
		if existing.ID() == h.ID() {
			e.hooks[i] = h
			return
		}
	}
	e.hooks = append(e.hooks, h)
}

// AddEventObserver registers a passive lifecycle observer invoked for every
// Event emitted during a Run (e.g. desktop pet visual companion state sync).
func (e *Engine) AddEventObserver(fn func(Event)) {
	if fn == nil {
		return
	}
	e.observersMu.Lock()
	e.observers = append(e.observers, fn)
	e.observersMu.Unlock()
}

func (e *Engine) notifyObservers(ev Event) {
	e.observersMu.RLock()
	obs := append(([]func(Event))(nil), e.observers...)
	e.observersMu.RUnlock()
	for _, fn := range obs {
		fn(ev)
	}
}

func (e *Engine) hooksSnapshot() []Hook {
	e.hooksMu.RLock()
	defer e.hooksMu.RUnlock()
	return append([]Hook(nil), e.hooks...)
}

// Capabilities returns a live CatalogSnapshot for API/UI self-discovery.
func (e *Engine) Capabilities(ctx context.Context) CatalogSnapshot {
	snap := e.reg.CatalogSnapshot(ctx, e.strategy.Name(), e.policy.Name())
	if e.advanced != nil && e.advanced.Enabled() {
		snap.AdvancedModeAvailable = true
		snap.AdvancedModeShell = e.advanced.EffectiveShell()
		snap.AdvancedWorkspaceLabel = e.advanced.WorkspaceLabel()
	}
	return snap
}

// ValidateAdvancedRun pre-validates an Advanced Mode run request before HTTP
// SSE 200 headers are committed, returning ErrAdvancedModeDisabled (403) or
// ErrInvalidWorkspaceDir (400) on failure.
func (e *Engine) ValidateAdvancedRun(req RunRequest) error {
	if !req.AdvancedMode {
		return nil
	}
	if req.SessionID != "" {
		if sess, ok := e.sessions.Get(req.SessionID); ok && sess != nil && sess.AttachedContext != nil {
			return nil
		}
	}
	if e.advanced == nil || !e.advanced.Enabled() {
		return ErrAdvancedModeDisabled
	}
	_, err := e.advanced.PrepareRun(req.OwnerID, req.SessionID, req.WorkspaceDir, e.policy, e.reg.HarnessReadOnly())
	return err
}

// CancelRun cancels a currently running assistant turn (in-process helper).
func (e *Engine) CancelRun(runID string) error {
	return e.CancelRunForOwner("", runID)
}

// CancelRunForOwner cancels a currently running turn after verifying ownerID.
func (e *Engine) CancelRunForOwner(ownerID, runID string) error {
	e.runsMu.Lock()
	ar, ok := e.activeRuns[runID]
	e.runsMu.Unlock()
	if !ok {
		return ErrRunNotFound
	}
	if ar.ownerID != "" && ownerID != "" && ar.ownerID != ownerID {
		return ErrRunNotFound
	}
	ar.cancel()
	return nil
}

// ResolveApproval delivers a user approval/rejection decision for a paused run
// (in-process helper without nonce verification).
func (e *Engine) ResolveApproval(runID, approvalID string, approved bool, reason string) error {
	return e.approvals.Resolve(runID, approvalID, ApprovalDecision{
		Approved: approved,
		Reason:   strings.TrimSpace(reason),
	})
}

// ResolveApprovalForOwner verifies run ownerID and 128-bit uiConfirmNonce
// before delivering the approval decision.
func (e *Engine) ResolveApprovalForOwner(ownerID, runID, approvalID, nonce string, approved bool, reason string) error {
	e.runsMu.Lock()
	ar, ok := e.activeRuns[runID]
	e.runsMu.Unlock()
	if !ok {
		return ErrApprovalNotFound
	}
	if ar.ownerID != "" && ownerID != "" && ar.ownerID != ownerID {
		return ErrApprovalNotFound
	}
	return e.approvals.ResolveWithNonce(runID, approvalID, nonce, ApprovalDecision{
		Approved: approved,
		Reason:   strings.TrimSpace(reason),
	})
}

// Run executes a full multi-step assistant turn, emitting real-time Events.
func (e *Engine) Run(ctx context.Context, req RunRequest, emit func(Event)) (*RunSummary, error) {
	if e.llm == nil {
		return nil, fmt.Errorf("assistant LLM client is not wired")
	}
	req.Model = strings.TrimSpace(req.Model)
	req.Message = strings.TrimSpace(req.Message)
	if req.Model == "" {
		return nil, fmt.Errorf("model is required")
	}
	if req.Message == "" && len(req.Images) == 0 && len(req.DecodedImages) == 0 {
		return nil, fmt.Errorf("message or images is required")
	}

	strategy := e.strategy
	if strings.TrimSpace(req.Strategy) != "" {
		strategy = ResolveExposureStrategy(req.Strategy)
	}
	maxSteps := e.maxSteps
	if req.MaxSteps > 0 {
		maxSteps = req.MaxSteps
		if maxSteps > MaxAllowedSteps {
			maxSteps = MaxAllowedSteps
		}
	}

	sess := e.sessions.GetOrCreate(req.SessionID)
	// 防跨 owner 劫持已有会话：已绑定 OwnerID 的会话只允许同一 owner 续写。
	if sess.OwnerID != "" && req.OwnerID != "" && sess.OwnerID != req.OwnerID {
		return nil, ErrSessionForbidden
	}

	policy := e.policy
	if strings.TrimSpace(req.Policy) != "" {
		policy = ResolvePolicyEngine(req.Policy)
	} else if strings.TrimSpace(sess.Policy) != "" {
		policy = ResolvePolicyEngine(sess.Policy)
	}
	// 分析会话（挂载不可信历史日志）执行期强制安全护栏：
	// 1. 若会话为 read-only 或 Harness 只读，锁死为 PolicyReadOnly，禁止任何显式/隐式提权；
	// 2. 禁止 PolicyAuto（强制回落为 PolicyTiered）；
	// 3. 强制关闭 AdvancedMode。
	if sess.AttachedContext != nil {
		if (e.reg != nil && e.reg.HarnessReadOnly()) || sess.Policy == PolicyReadOnly {
			policy = ResolvePolicyEngine(PolicyReadOnly)
		} else if policy.Name() == PolicyAuto {
			policy = ResolvePolicyEngine(PolicyTiered)
		}
		req.AdvancedMode = false
		sess.AdvancedMode = false
	}

	// Per-Run ScopedRegistry: local_* tools are NEVER registered on the shared e.reg.
	runReg := e.reg
	workspaceLabel := ""
	var extraAdvancedTools []LLMToolDef
	if req.AdvancedMode {
		if e.advanced == nil || !e.advanced.Enabled() {
			return nil, ErrAdvancedModeDisabled
		}
		harnessRO := e.reg != nil && e.reg.HarnessReadOnly()
		basePolicy := policy
		if harnessRO {
			basePolicy = ResolvePolicyEngine(PolicyReadOnly)
		}
		bundle, err := e.advanced.PrepareRun(req.OwnerID, sess.ID, req.WorkspaceDir, basePolicy, harnessRO)
		if err != nil {
			return nil, err
		}
		runReg = e.reg.WithOverlay(bundle.Provider, bundle.ContextProvider)
		if bundle.Policy != nil {
			policy = bundle.Policy
		}
		workspaceLabel = bundle.WorkspaceLabel
		extraAdvancedTools = bundle.ExtraLLMTools
	}
	runID := newRandomID("run")

	effectiveOwner := sess.OwnerID
	if effectiveOwner == "" {
		effectiveOwner = req.OwnerID
	}

	userWait := &userWaitTracker{}
	runCtx, cancel := context.WithCancel(withUserWaitTracker(ctx, userWait))
	repeatGuard := newRepeatCallGuard(e.maxRepeatToolCalls)
	e.runsMu.Lock()
	if _, busy := e.sessionBusy[sess.ID]; busy {
		e.runsMu.Unlock()
		cancel()
		return nil, ErrSessionBusy
	}
	e.sessionBusy[sess.ID] = runID
	e.activeRuns[runID] = activeRun{
		cancel:    cancel,
		ownerID:   effectiveOwner,
		sessionID: sess.ID,
	}
	e.runsMu.Unlock()

	defer func() {
		cancel()
		e.runsMu.Lock()
		delete(e.activeRuns, runID)
		if e.sessionBusy[sess.ID] == runID {
			delete(e.sessionBusy, sess.ID)
		}
		e.runsMu.Unlock()
	}()

	var attachments []MediaAttachment
	attachmentsSaved := false
	if len(req.DecodedImages) > 0 || len(req.Images) > 0 {
		if e.media == nil {
			req.DecodedImages = nil
			req.Images = nil
			return nil, fmt.Errorf("media store is not configured")
		}
		var err error
		if len(req.DecodedImages) > 0 {
			attachments, err = e.media.SaveDecodedBatch(req.DecodedImages)
			// 落盘完成立即释放内存大图缓冲，避免 SSE/审批等待期间滞留。
			req.DecodedImages = nil
			req.Images = nil
		} else {
			attachments, err = e.media.SaveBatch(req.Images)
			req.Images = nil
		}
		if err != nil {
			return nil, err
		}
		defer func() {
			e.media.ReleaseInFlight(attachments)
			if !attachmentsSaved {
				e.media.RemoveAttachments(attachments)
			}
		}()
	}

	safeEmit := func(ev Event) {
		ev.RunID = runID
		ev.SessionID = sess.ID
		ev.Timestamp = time.Now().UnixMilli()
		e.notifyObservers(ev)
		if emit == nil {
			return
		}
		emit(ev)
	}

	startedAt := time.Now()
	summary := &RunSummary{
		RunID:        runID,
		SessionID:    sess.ID,
		Model:        req.Model,
		Strategy:     strategy.Name(),
		Policy:       policy.Name(),
		AdvancedMode: req.AdvancedMode,
		WorkspaceDir: workspaceLabel,
		Status:       "completed",
		StartedAt:    startedAt,
	}

	if e.logs != nil {
		e.logs.RecordRunStart(sess.ID, effectiveOwner, RunLogEntry{
			RunID:           runID,
			Model:           req.Model,
			Strategy:        strategy.Name(),
			Policy:          policy.Name(),
			AdvancedMode:    req.AdvancedMode,
			UserMessage:     req.Message,
			AttachmentCount: len(attachments),
			StartedAt:       startedAt,
			Status:          "running",
		})
	}
	logEndRecorded := false
	recordRunEnd := func() {
		if logEndRecorded || e.logs == nil {
			return
		}
		logEndRecorded = true
		endAt := summary.EndedAt
		if endAt.IsZero() {
			endAt = time.Now()
		}
		e.logs.RecordRunEnd(sess.ID, runID, summary.Status, summary.Error, endAt)
	}

	hooks := e.hooksSnapshot()
	tc := &TurnContext{
		RunID:     runID,
		SessionID: sess.ID,
		Model:     req.Model,
		Message:   req.Message,
		Strategy:  strategy.Name(),
		Policy:    policy.Name(),
	}
	for _, h := range hooks {
		if err := h.BeforeTurn(runCtx, tc); err != nil {
			redactedErr := logredact.RedactText(err.Error())
			summary.Status = "error"
			summary.Error = redactedErr
			summary.EndedAt = time.Now()
			summary.DurationMs = summary.EndedAt.Sub(startedAt).Milliseconds()
			recordRunEnd()
			safeEmit(Event{Type: EventError, Data: map[string]any{"message": redactedErr}})
			return summary, err
		}
	}
	defer func() {
		summary.EndedAt = time.Now()
		summary.DurationMs = summary.EndedAt.Sub(startedAt).Milliseconds()
		summary.ActiveDomains = sortedDomains(sess.ActiveDomains)
		recordRunEnd()
		for _, h := range hooks {
			h.AfterTurn(context.Background(), summary)
		}
	}()

	// Persist the user message into the working session copy (sanitize text credentials only; never scan image bytes).
	redactedMsg := logredact.RedactText(req.Message)
	if sess.OwnerID == "" && req.OwnerID != "" {
		sess.OwnerID = req.OwnerID
	}
	sess.Model = req.Model
	sess.Strategy = strategy.Name()
	sess.Policy = policy.Name()
	sess.AdvancedMode = req.AdvancedMode
	userMsgIdx := len(sess.Messages)
	sess.Messages = append(sess.Messages, LLMMessage{
		Role:        "user",
		Content:     redactedMsg,
		Attachments: attachments,
	})
	e.sessions.Save(sess)
	attachmentsSaved = true

	initialCatalog := runReg.CatalogSnapshot(runCtx, strategy.Name(), policy.Name())
	safeEmit(Event{
		Type: EventRunStart,
		Data: map[string]any{
			"model":         req.Model,
			"strategy":      strategy.Name(),
			"policy":        policy.Name(),
			"advancedMode":  req.AdvancedMode,
			"workspace":     workspaceLabel,
			"totalTools":    initialCatalog.TotalTools,
			"activeDomains": sortedDomains(sess.ActiveDomains),
		},
	})
	if len(attachments) > 0 {
		safeEmit(Event{
			Type: EventUserMessage,
			Data: map[string]any{
				"message":     redactedMsg,
				"attachments": attachments,
			},
		})
	}

	lastSysPromptHash := ""
	for step := 1; step <= maxSteps; step++ {
		if runCtx.Err() != nil {
			summary.Status = "canceled"
			summary.Error = "run canceled"
			safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
			return summary, nil
		}

		summary.Steps = step
		catalog := runReg.CatalogSnapshot(runCtx, strategy.Name(), policy.Name())
		sysPrompt := e.buildSystemPrompt(runCtx, runReg, ContextBuildInput{
			Session:       sess,
			Catalog:       catalog,
			Strategy:      strategy,
			ActiveDomains: sess.ActiveDomains,
			Model:         req.Model,
		})
		tools := strategy.BuildTools(runCtx, runReg, sess.ActiveDomains)
		if req.AdvancedMode && strategy.Name() == StrategyProgressive && len(extraAdvancedTools) > 0 {
			seen := make(map[string]bool, len(tools))
			for _, t := range tools {
				seen[t.Function.Name] = true
			}
			for _, lt := range extraAdvancedTools {
				if !seen[lt.Function.Name] {
					seen[lt.Function.Name] = true
					tools = append(tools, lt)
				}
			}
		}

		activeDomains := sortedDomains(sess.ActiveDomains)
		exposedToolNames := make([]string, len(tools))
		for i, t := range tools {
			exposedToolNames[i] = t.Function.Name
		}
		sysHash := hashSystemPrompt(sysPrompt)
		stepStart := time.Now()
		stepLog := StepLogEntry{
			Step:             step,
			StartedAt:        stepStart,
			ActiveDomains:    activeDomains,
			ExposedTools:     exposedToolNames,
			SystemPromptHash: sysHash,
		}
		if sysHash != "" && sysHash == lastSysPromptHash {
			stepLog.PromptUnchanged = true
		} else {
			stepLog.SystemPrompt = sysPrompt
			lastSysPromptHash = sysHash
		}

		safeEmit(Event{
			Type: EventStepStart,
			Step: step,
			Data: map[string]any{
				"exposedTools":  len(tools),
				"activeDomains": activeDomains,
			},
		})

		msgs := make([]LLMMessage, 0, len(sess.Messages)+1)
		if sysPrompt != "" {
			msgs = append(msgs, LLMMessage{Role: "system", Content: sysPrompt})
		}
		msgs = append(msgs, sess.Messages...)

		stepCtx, stepCancel := context.WithCancel(runCtx)
		loopDetector := newReasoningLoopDetector()
		var guardMu sync.Mutex
		var guardErr error

		var firstDeltaOnce sync.Once
		var ttftMs int64
		sawDelta := false
		resp, err := e.llm.StreamChat(stepCtx, LLMChatRequest{
			Model:    req.Model,
			Messages: msgs,
			Tools:    tools,
			Stream:   true,
		}, func(d LLMStreamDelta) {
			if d.ThinkingDelta != "" || d.TextDelta != "" {
				firstDeltaOnce.Do(func() {
					t := time.Since(stepStart).Milliseconds()
					if t < 0 {
						t = 0
					}
					ttftMs = t
					sawDelta = true
				})
			}
			if d.ThinkingDelta != "" {
				if loopDetector.Feed(d.ThinkingDelta) {
					guardMu.Lock()
					if guardErr == nil {
						guardErr = ErrReasoningLoop
					}
					guardMu.Unlock()
					stepCancel()
					return
				}
				safeEmit(Event{Type: EventThinkingDelta, Step: step, Data: map[string]any{"delta": d.ThinkingDelta}})
			}
			if d.TextDelta != "" {
				safeEmit(Event{Type: EventTextDelta, Step: step, Data: map[string]any{"delta": d.TextDelta}})
			}
		})
		stepCancel()

		guardMu.Lock()
		gErr := guardErr
		guardMu.Unlock()
		if gErr != nil && runCtx.Err() == nil {
			err = gErr
		}

		stepDurMs := time.Since(stepStart).Milliseconds()
		if stepDurMs < 0 {
			stepDurMs = 0
		}
		stepLog.DurationMs = stepDurMs
		if sawDelta {
			stepLog.TTFTMs = ttftMs
		} else {
			stepLog.TTFTMs = stepDurMs
		}
		if err != nil {
			if gErr == nil && (errors.Is(err, context.Canceled) || runCtx.Err() != nil) {
				stepLog.Error = "run canceled"
				if e.logs != nil {
					e.logs.RecordStep(sess.ID, runID, stepLog)
				}
				summary.Status = "canceled"
				summary.Error = "run canceled"
				safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
				return summary, nil
			}
			// 首步 LLM 即失败（如非视觉模型拒收图片）时回滚刚追加的用户消息，避免用户换模型重发导致重复消息。
			if step == 1 && userMsgIdx >= 0 && userMsgIdx < len(sess.Messages) && sess.Messages[userMsgIdx].Role == "user" {
				sess.Messages = sess.Messages[:userMsgIdx]
				e.sessions.Save(sess)
			}
			redactedErr := logredact.RedactText(err.Error())
			stepLog.Error = redactedErr
			if e.logs != nil {
				e.logs.RecordStep(sess.ID, runID, stepLog)
			}
			summary.Status = "error"
			summary.Error = redactedErr
			safeEmit(Event{Type: EventError, Step: step, Data: map[string]any{"message": redactedErr}})
			safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
			return summary, err
		}

		stepLog.RequestID = resp.RequestID
		stepLog.Provider = resp.Provider
		stepLog.KeyName = resp.KeyName
		stepLog.FinishReason = resp.FinishReason
		stepLog.Reasoning = resp.Reasoning
		stepLog.AssistantText = resp.Content

		if resp.RequestID != "" {
			summary.RequestID = resp.RequestID
			summary.RequestIDs = append(summary.RequestIDs, resp.RequestID)
		}
		if resp.Provider != "" {
			summary.Provider = resp.Provider
		}
		if resp.KeyName != "" {
			summary.KeyName = resp.KeyName
		}

		// Record assistant message in session history (sanitize text & tool-call args before persisting).
		sess.Messages = append(sess.Messages, LLMMessage{
			Role:      "assistant",
			Content:   logredact.RedactText(resp.Content),
			Reasoning: logredact.RedactText(resp.Reasoning),
			ToolCalls: sanitizeToolCallsForStorage(resp.ToolCalls),
		})
		e.sessions.Save(sess)

		// If the model produced no tool calls, this turn is complete.
		if len(resp.ToolCalls) == 0 {
			if e.logs != nil {
				e.logs.RecordStep(sess.ID, runID, stepLog)
			}
			summary.FinalContent = resp.Content
			summary.FinalReason = resp.Reasoning
			summary.Status = "completed"
			safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
			return summary, nil
		}

		// Execute requested tool calls sequentially so approvals and state
		// transitions are clear, deterministic, and easy to inspect.
		for idx, call := range resp.ToolCalls {
			if runCtx.Err() != nil {
				if e.logs != nil {
					e.logs.RecordStep(sess.ID, runID, stepLog)
				}
				summary.Status = "canceled"
				summary.Error = "run canceled"
				safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
				return summary, nil
			}
			summary.ToolCalls++
			var res ToolResult
			var tcLog ToolCallLogEntry
			var fpArgs map[string]any
			args, parseErr := parseToolArgs(call.Function.Arguments)
			if parseErr != nil {
				res = ToolResult{
					OK: false,
					Error: &ToolError{
						Code:      "INVALID_TOOL_ARGS",
						Message:   fmt.Sprintf("invalid JSON arguments: %v", parseErr),
						Retryable: true,
					},
				}
				safeEmit(Event{
					Type: EventToolCallStart,
					Step: step,
					Data: map[string]any{
						"callId":    call.ID,
						"name":      call.Function.Name,
						"domain":    "unknown",
						"risk":      string(RiskRead),
						"arguments": map[string]any{},
					},
				})
				safeEmit(Event{
					Type: EventToolCallResult,
					Step: step,
					Data: map[string]any{
						"callId": call.ID,
						"name":   call.Function.Name,
						"ok":     false,
						"result": sanitizeToolResultForStorage(res),
					},
				})
				rawJSON, _ := json.Marshal(res)
				tcLog = ToolCallLogEntry{
					CallID:         call.ID,
					Name:           call.Function.Name,
					Domain:         "unknown",
					Risk:           RiskRead,
					EffectiveRisk:  RiskRead,
					OK:             false,
					RawResultBytes: len(rawJSON),
					ResultPreview:  buildToolResultPreview(res),
					Error:          sanitizeToolErrorForLog(res.Error),
				}
				fpArgs = map[string]any{"_raw": call.Function.Arguments}
			} else {
				res, tcLog = e.dispatchToolCall(runCtx, runReg, userWait, workspaceLabel, sess, runID, step, call.ID, call.Function.Name, args, policy, hooks, safeEmit)
				fpArgs = args
			}
			stepLog.ToolCalls = append(stepLog.ToolCalls, tcLog)

			toolJSON, _ := json.Marshal(sanitizeToolResultForStorage(res))
			sess.Messages = append(sess.Messages, LLMMessage{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    string(toolJSON),
			})
			e.sessions.Save(sess)

			fpName := tcLog.Name
			if fpName == "" {
				fpName = call.Function.Name
			}
			if tripped, repeatCount := repeatGuard.Record(fpName, fpArgs, res); tripped {
				// Pair any remaining unexecuted tool_calls in this step with a skipped
				// tool message so assistant.tool_calls and role:"tool" stay 1:1 on disk.
				if idx+1 < len(resp.ToolCalls) {
					skipRes := ToolResult{
						OK: false,
						Error: &ToolError{
							Code:    "RUN_STOPPED",
							Message: "skipped because run stopped by repeat-call guard",
						},
					}
					skipJSON, _ := json.Marshal(skipRes)
					for _, skipped := range resp.ToolCalls[idx+1:] {
						sess.Messages = append(sess.Messages, LLMMessage{
							Role:       "tool",
							ToolCallID: skipped.ID,
							Name:       skipped.Function.Name,
							Content:    string(skipJSON),
						})
					}
					e.sessions.Save(sess)
				}
				errMsg := fmt.Sprintf("repeated identical tool call %q (%d times) with unchanged result; stopping to prevent loop", fpName, repeatCount)
				stepLog.Error = errMsg
				if e.logs != nil {
					e.logs.RecordStep(sess.ID, runID, stepLog)
				}
				summary.Status = "error"
				summary.Error = errMsg
				safeEmit(Event{Type: EventError, Step: step, Data: map[string]any{"message": errMsg}})
				safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
				return summary, errors.New(errMsg)
			}
		}
		if e.logs != nil {
			e.logs.RecordStep(sess.ID, runID, stepLog)
		}
	}

	summary.Status = "max_steps"
	summary.Error = fmt.Sprintf("reached max step limit (%d)", maxSteps)
	safeEmit(Event{Type: EventRunDone, Step: maxSteps, Data: summaryToMap(summary)})
	return summary, nil
}

func (e *Engine) buildSystemPrompt(ctx context.Context, reg *Registry, in ContextBuildInput) string {
	providers := reg.ContextProviders()
	parts := make([]string, 0, len(providers))
	for _, p := range providers {
		sec, err := p.BuildContext(ctx, in)
		if err != nil || strings.TrimSpace(sec) == "" {
			continue
		}
		parts = append(parts, strings.TrimSpace(sec))
	}
	return strings.Join(parts, "\n\n")
}

// dispatchToolCall handles built-in meta-tools and registered provider tools.
// Crucially, MetaToolInvoke delegates back into executeRegisteredTool so it
// can NEVER bypass PolicyEngine, ApprovalBroker, or Hooks.
func (e *Engine) dispatchToolCall(
	ctx context.Context,
	reg *Registry,
	userWait *userWaitTracker,
	workspaceLabel string,
	sess *Session,
	runID string,
	step int,
	callID string,
	name string,
	args map[string]any,
	policy PolicyEngine,
	hooks []Hook,
	emit func(Event),
) (ToolResult, ToolCallLogEntry) {
	if name != MetaToolDiscover && name != MetaToolResource && name != MetaToolInvoke {
		if _, _, exactFound := reg.LookupTool(ctx, name); !exactFound {
			registered := reg.AllTools(ctx)
			candidates := make([]string, 0, len(registered)+3)
			candidates = append(candidates, MetaToolDiscover, MetaToolResource, MetaToolInvoke)
			for _, t := range registered {
				candidates = append(candidates, t.Name)
			}
			if norm, ok := resolveNormalizedToolName(name, candidates); ok {
				name = norm
			}
		}
	}
	switch name {
	case MetaToolDiscover:
		return e.execMetaDiscover(ctx, reg, sess, step, callID, args, emit)
	case MetaToolResource:
		return e.execMetaReadResource(ctx, reg, step, callID, args, emit)
	case MetaToolInvoke:
		targetName, _ := args["name"].(string)
		targetName = strings.TrimSpace(targetName)
		targetArgs, _ := args["arguments"].(map[string]any)
		if targetArgs == nil {
			targetArgs = map[string]any{}
		}
		if targetName == "" {
			res := ToolResult{
				OK:    false,
				Error: &ToolError{Code: "VALIDATION_ERROR", Message: "name is required for assistant_invoke_capability"},
			}
			emit(Event{
				Type: EventToolCallStart, Step: step,
				Data: map[string]any{"callId": callID, "name": name, "domain": "meta", "risk": string(RiskRead), "arguments": sanitizeArgsMap(args)},
			})
			emit(Event{
				Type: EventToolCallResult, Step: step,
				Data: map[string]any{"callId": callID, "name": name, "ok": false, "result": sanitizeToolResultForStorage(res)},
			})
			rawJSON, _ := json.Marshal(res)
			return res, ToolCallLogEntry{
				CallID:         callID,
				Name:           name,
				Domain:         "meta",
				Risk:           RiskRead,
				EffectiveRisk:  RiskRead,
				Arguments:      sanitizeLogArgs(args),
				OK:             false,
				RawResultBytes: len(rawJSON),
				ResultPreview:  buildToolResultPreview(res),
				Error:          sanitizeToolErrorForLog(res.Error),
			}
		}
		if targetName != MetaToolInvoke && targetName != MetaToolDiscover && targetName != MetaToolResource {
			if _, _, exactFound := reg.LookupTool(ctx, targetName); !exactFound {
				registered := reg.AllTools(ctx)
				candidates := make([]string, 0, len(registered)+3)
				candidates = append(candidates, MetaToolDiscover, MetaToolResource, MetaToolInvoke)
				for _, t := range registered {
					candidates = append(candidates, t.Name)
				}
				if norm, ok := resolveNormalizedToolName(targetName, candidates); ok {
					targetName = norm
				}
			}
		}
		// Prevent recursive meta-invoke loops.
		if targetName == MetaToolInvoke || targetName == MetaToolDiscover || targetName == MetaToolResource {
			res, tcLog := e.dispatchToolCall(ctx, reg, userWait, workspaceLabel, sess, runID, step, callID, targetName, targetArgs, policy, hooks, emit)
			tcLog.ViaMetaInvoke = true
			return res, tcLog
		}
		res, tcLog := e.executeRegisteredTool(ctx, reg, userWait, workspaceLabel, sess, runID, step, callID, targetName, targetArgs, policy, hooks, emit)
		tcLog.ViaMetaInvoke = true
		return res, tcLog
	default:
		return e.executeRegisteredTool(ctx, reg, userWait, workspaceLabel, sess, runID, step, callID, name, args, policy, hooks, emit)
	}
}

func (e *Engine) execMetaDiscover(ctx context.Context, reg *Registry, sess *Session, step int, callID string, args map[string]any, emit func(Event)) (ToolResult, ToolCallLogEntry) {
	start := time.Now()
	domain, _ := args["domain"].(string)
	query, _ := args["query"].(string)
	emit(Event{
		Type: EventToolCallStart,
		Step: step,
		Data: map[string]any{
			"callId":    callID,
			"name":      MetaToolDiscover,
			"domain":    "meta",
			"risk":      string(RiskRead),
			"arguments": sanitizeArgsMap(args),
		},
	})

	matches := reg.SearchTools(ctx, domain, query)
	activated := []string{}
	if sess.ActiveDomains == nil {
		sess.ActiveDomains = map[string]bool{}
	}
	if strings.TrimSpace(domain) != "" {
		domKey := strings.ToLower(strings.TrimSpace(domain))
		if len(matches) > 0 && !sess.ActiveDomains[domKey] {
			sess.ActiveDomains[domKey] = true
			activated = append(activated, domKey)
		}
	} else if len(matches) > 0 && len(matches) <= 12 {
		for _, m := range matches {
			if !sess.ActiveDomains[m.Domain] {
				sess.ActiveDomains[m.Domain] = true
				activated = append(activated, m.Domain)
			}
		}
	}
	if len(activated) > 0 {
		emit(Event{
			Type: EventDomainsUpdated,
			Step: step,
			Data: map[string]any{
				"activated":     activated,
				"activeDomains": sortedDomains(sess.ActiveDomains),
			},
		})
	}

	items := make([]map[string]any, 0, len(matches))
	for _, m := range matches {
		items = append(items, map[string]any{
			"name":        m.Name,
			"domain":      m.Domain,
			"risk":        m.Risk,
			"description": m.Description,
			"inputSchema": m.InputSchema,
		})
	}
	dur := time.Since(start).Milliseconds()
	res := ToolResult{
		OK: true,
		Data: map[string]any{
			"count":         len(items),
			"activated":     activated,
			"activeDomains": sortedDomains(sess.ActiveDomains),
			"tools":         items,
		},
		Metadata: map[string]any{"durationMs": dur},
	}
	emit(Event{
		Type: EventToolCallResult,
		Step: step,
		Data: map[string]any{
			"callId":     callID,
			"name":       MetaToolDiscover,
			"ok":         true,
			"durationMs": dur,
			"result":     sanitizeToolResultForStorage(res),
		},
	})
	rawJSON, _ := json.Marshal(res)
	return res, ToolCallLogEntry{
		CallID:         callID,
		Name:           MetaToolDiscover,
		Domain:         "meta",
		Risk:           RiskRead,
		EffectiveRisk:  RiskRead,
		Arguments:      sanitizeLogArgs(args),
		OK:             true,
		RawResultBytes: len(rawJSON),
		DurationMs:     dur,
		ResultPreview:  buildToolResultPreview(res),
	}
}

func (e *Engine) execMetaReadResource(ctx context.Context, reg *Registry, step int, callID string, args map[string]any, emit func(Event)) (ToolResult, ToolCallLogEntry) {
	start := time.Now()
	uri, _ := args["uri"].(string)
	uri = strings.TrimSpace(uri)
	emit(Event{
		Type: EventToolCallStart,
		Step: step,
		Data: map[string]any{
			"callId":    callID,
			"name":      MetaToolResource,
			"domain":    "meta",
			"risk":      string(RiskRead),
			"arguments": sanitizeArgsMap(args),
		},
	})

	var res ToolResult
	if uri == "" {
		res = ToolResult{OK: false, Error: &ToolError{Code: "VALIDATION_ERROR", Message: "uri is required"}}
	} else {
		mime, content, err := reg.ReadResource(ctx, uri)
		if err != nil {
			res = ToolResult{OK: false, Error: &ToolError{Code: "RESOURCE_ERROR", Message: err.Error()}}
		} else {
			var parsed any
			if json.Unmarshal([]byte(content), &parsed) == nil {
				res = ToolResult{OK: true, Data: map[string]any{"uri": uri, "mimeType": mime, "content": parsed}}
			} else {
				res = ToolResult{OK: true, Data: map[string]any{"uri": uri, "mimeType": mime, "content": content}}
			}
		}
	}
	dur := time.Since(start).Milliseconds()
	if res.Metadata == nil {
		res.Metadata = map[string]any{}
	}
	res.Metadata["durationMs"] = dur
	emit(Event{
		Type: EventToolCallResult,
		Step: step,
		Data: map[string]any{
			"callId":     callID,
			"name":       MetaToolResource,
			"ok":         res.OK,
			"durationMs": dur,
			"result":     sanitizeToolResultForStorage(res),
		},
	})
	rawJSON, _ := json.Marshal(res)
	return res, ToolCallLogEntry{
		CallID:         callID,
		Name:           MetaToolResource,
		Domain:         "meta",
		Risk:           RiskRead,
		EffectiveRisk:  RiskRead,
		Arguments:      sanitizeLogArgs(args),
		OK:             res.OK,
		RawResultBytes: len(rawJSON),
		DurationMs:     dur,
		ResultPreview:  buildToolResultPreview(res),
		Error:          sanitizeToolErrorForLog(res.Error),
	}
}

func (e *Engine) executeRegisteredTool(
	ctx context.Context,
	reg *Registry,
	userWait *userWaitTracker,
	workspaceLabel string,
	sess *Session,
	runID string,
	step int,
	callID string,
	name string,
	args map[string]any,
	policy PolicyEngine,
	hooks []Hook,
	emit func(Event),
) (ToolResult, ToolCallLogEntry) {
	spec, _, found := reg.LookupTool(ctx, name)
	domain := spec.Domain
	risk := spec.Risk
	if !found {
		domain = "unknown"
		risk = RiskRead
	}

	safeArgs := sanitizeArgsMap(args)
	tcLog := ToolCallLogEntry{
		CallID:        callID,
		Name:          name,
		Domain:        domain,
		Risk:          risk,
		EffectiveRisk: risk,
		Arguments:     sanitizeLogArgs(args),
	}
	emit(Event{
		Type: EventToolCallStart,
		Step: step,
		Data: map[string]any{
			"callId":    callID,
			"name":      name,
			"domain":    domain,
			"risk":      string(risk),
			"arguments": safeArgs,
		},
	})

	if !found {
		res := ToolResult{
			OK: false,
			Error: &ToolError{
				Code:    "TOOL_NOT_FOUND",
				Message: fmt.Sprintf("unknown capability %q; use assistant_discover_capabilities first", name),
			},
		}
		emit(Event{
			Type: EventToolCallResult,
			Step: step,
			Data: map[string]any{"callId": callID, "name": name, "ok": false, "result": sanitizeToolResultForStorage(res)},
		})
		rawJSON, _ := json.Marshal(res)
		tcLog.OK = false
		tcLog.RawResultBytes = len(rawJSON)
		tcLog.ResultPreview = buildToolResultPreview(res)
		tcLog.Error = sanitizeToolErrorForLog(res.Error)
		return res, tcLog
	}

	callCtx := &ToolCallContext{
		RunID:     runID,
		SessionID: sess.ID,
		Step:      step,
		CallID:    callID,
		ToolName:  name,
		Spec:      spec,
		Arguments: args,
	}

	// 1. Policy evaluation & interactive approval gate.
	execCtx := ctx
	decision := policy.Evaluate(ctx, spec, args)
	effectiveRisk := decision.EffectiveRisk
	if effectiveRisk == "" {
		effectiveRisk = spec.Risk
	}
	tcLog.EffectiveRisk = effectiveRisk
	tcLog.PolicyAction = decision.Action
	tcLog.PolicyReason = decision.Reason
	switch decision.Action {
	case PolicyDeny:
		res := ToolResult{
			OK:       false,
			Rejected: true,
			Error:    &ToolError{Code: "POLICY_DENIED", Message: decision.Reason},
		}
		for _, h := range hooks {
			h.AfterToolCall(ctx, callCtx, &res)
		}
		emit(Event{
			Type: EventToolCallResult,
			Step: step,
			Data: map[string]any{"callId": callID, "name": name, "ok": false, "rejected": true, "result": sanitizeToolResultForStorage(res)},
		})
		rawJSON, _ := json.Marshal(res)
		tcLog.OK = false
		tcLog.Rejected = true
		tcLog.Truncated = res.Truncated
		tcLog.RawResultBytes = len(rawJSON)
		tcLog.ResultPreview = buildToolResultPreview(res)
		tcLog.Error = sanitizeToolErrorForLog(res.Error)
		return res, tcLog

	case PolicyRequireApproval:
		registeredApprovalID := ""
		approvalStart := time.Now()
		endWait := userWait.Begin()
		aprDec, waitErr := e.approvals.Wait(ctx, ApprovalRequest{
			RunID:     runID,
			CallID:    callID,
			ToolName:  name,
			Domain:    spec.Domain,
			Risk:      effectiveRisk,
			Summary:   decision.Summary,
			Reason:    decision.Reason,
			Arguments: safeArgs,
		}, func(req ApprovalRequest) {
			registeredApprovalID = req.ApprovalID
			evData := map[string]any{
				"approvalId":     req.ApprovalID,
				"callId":         req.CallID,
				"name":           req.ToolName,
				"domain":         req.Domain,
				"risk":           string(req.Risk),
				"effectiveRisk":  string(effectiveRisk),
				"summary":        req.Summary,
				"reason":         req.Reason,
				"arguments":      sanitizeArgsMap(req.Arguments),
				"expiresAt":      req.ExpiresAt,
				"uiConfirmNonce": req.UIConfirmNonce(),
			}
			if req.Domain == "local" && workspaceLabel != "" {
				evData["workspace"] = workspaceLabel
			}
			emit(Event{
				Type: EventApprovalRequired,
				Step: step,
				Data: evData,
			})
		})
		endWait()
		approvalWaitMs := time.Since(approvalStart).Milliseconds()
		if approvalWaitMs < 0 {
			approvalWaitMs = 0
		}
		approvedVal := aprDec.Approved && waitErr == nil
		tcLog.ApprovalID = registeredApprovalID
		tcLog.ApprovalApproved = &approvedVal
		tcLog.ApprovalTimedOut = aprDec.TimedOut
		tcLog.ApprovalWaitMs = approvalWaitMs
		tcLog.ApprovalReason = aprDec.Reason
		emit(Event{
			Type: EventApprovalResolved,
			Step: step,
			Data: map[string]any{
				"approvalId": registeredApprovalID,
				"callId":     callID,
				"name":       name,
				"approved":   aprDec.Approved,
				"reason":     logredact.RedactText(aprDec.Reason),
				"timedOut":   aprDec.TimedOut,
			},
		})
		if waitErr != nil || !aprDec.Approved {
			reason := aprDec.Reason
			if reason == "" {
				if waitErr != nil {
					reason = waitErr.Error()
				} else {
					reason = "rejected by user"
				}
			}
			tcLog.ApprovalReason = reason
			res := ToolResult{
				OK:       false,
				Rejected: true,
				Error:    &ToolError{Code: "USER_REJECTED", Message: reason},
			}
			for _, h := range hooks {
				h.AfterToolCall(ctx, callCtx, &res)
			}
			safeRes := sanitizeToolResultForStorage(res)
			emit(Event{
				Type: EventToolCallResult,
				Step: step,
				Data: map[string]any{"callId": callID, "name": name, "ok": false, "rejected": true, "result": safeRes},
			})
			rawJSON, _ := json.Marshal(res)
			tcLog.OK = false
			tcLog.Rejected = true
			tcLog.Truncated = res.Truncated
			tcLog.RawResultBytes = len(rawJSON)
			tcLog.ResultPreview = buildToolResultPreview(res)
			tcLog.Error = sanitizeToolErrorForLog(res.Error)
			return res, tcLog
		}
		// Assistant 自身已完成用户审批并决定执行工具：为调入 Harness 后端的上下文
		// 注入进程内绕过标记，避免再次弹出第二道 Harness 审批窗或报 APPROVAL_NO_UI_CLIENT。
		execCtx = approval.WithBypassApproval(ctx)
	}

	// 2. BeforeToolCall hooks.
	for _, h := range hooks {
		if err := h.BeforeToolCall(execCtx, callCtx); err != nil {
			res := ToolResult{
				OK:    false,
				Error: &ToolError{Code: "HOOK_BLOCKED", Message: err.Error()},
			}
			for _, ah := range hooks {
				ah.AfterToolCall(execCtx, callCtx, &res)
			}
			safeRes := sanitizeToolResultForStorage(res)
			emit(Event{
				Type: EventToolCallResult,
				Step: step,
				Data: map[string]any{"callId": callID, "name": name, "ok": false, "result": safeRes},
			})
			rawJSON, _ := json.Marshal(res)
			tcLog.OK = false
			tcLog.RawResultBytes = len(rawJSON)
			tcLog.ResultPreview = buildToolResultPreview(res)
			tcLog.Error = sanitizeToolErrorForLog(res.Error)
			return res, tcLog
		}
	}

	// 3. Execute tool via Registry.
	res := reg.Execute(execCtx, name, args)
	rawJSON, _ := json.Marshal(res)
	rawResultBytes := len(rawJSON)

	// 4. AfterToolCall hooks (e.g. ResultBudgetHook, AuditLogHook).
	for _, h := range hooks {
		h.AfterToolCall(ctx, callCtx, &res)
	}

	var durMs int64
	if res.Metadata != nil {
		if v, ok := res.Metadata["durationMs"].(int64); ok {
			durMs = v
		}
	}
	emit(Event{
		Type: EventToolCallResult,
		Step: step,
		Data: map[string]any{
			"callId":     callID,
			"name":       name,
			"ok":         res.OK,
			"rejected":   res.Rejected,
			"truncated":  res.Truncated,
			"durationMs": durMs,
			"result":     sanitizeToolResultForStorage(res),
		},
	})
	tcLog.OK = res.OK
	tcLog.Rejected = res.Rejected
	tcLog.Truncated = res.Truncated
	tcLog.RawResultBytes = rawResultBytes
	tcLog.DurationMs = durMs
	tcLog.ResultPreview = buildToolResultPreview(res)
	tcLog.Error = sanitizeToolErrorForLog(res.Error)
	return res, tcLog
}


// sanitizeArgsMap 使用 harness.SanitizeArgsPreview 对工具参数做深度脱敏，
// 防止明文 apiKey/key/password/token/secret/cookie 进入 SSE 事件或持久化文件。
func sanitizeArgsMap(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	sanitized := harness.SanitizeArgsPreview(args)
	if m, ok := sanitized.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// sanitizeToolCallsForStorage 返回脱敏后的 ToolCalls 副本供会话历史落盘。
// 若 Arguments 无法解析为合法 JSON（如流式截断残片），绝不原样保留，统一替换为占位符。
func sanitizeToolCallsForStorage(calls []LLMToolCall) []LLMToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]LLMToolCall, len(calls))
	for i, c := range calls {
		cp := c
		raw := strings.TrimSpace(c.Function.Arguments)
		if raw != "" {
			var parsed any
			if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
				sanitized := harness.SanitizeArgsPreview(parsed)
				if b, mErr := json.Marshal(sanitized); mErr == nil {
					cp.Function.Arguments = string(b)
				} else {
					cp.Function.Arguments = `{"_redacted":"<unparseable-arguments>"}`
				}
			} else {
				cp.Function.Arguments = `{"_redacted":"<unparseable-arguments>"}`
			}
		}
		out[i] = cp
	}
	return out
}

// sanitizeToolResultForStorage 对写入会话历史与发出 SSE 的工具执行结果做深度脱敏。
func sanitizeToolResultForStorage(res ToolResult) ToolResult {
	cp := res
	if res.Data != nil {
		cp.Data = harness.SanitizeArgsPreview(res.Data)
	}
	if res.Metadata != nil {
		if m, ok := harness.SanitizeArgsPreview(res.Metadata).(map[string]any); ok {
			cp.Metadata = m
		}
	}
	if res.Error != nil {
		errCp := *res.Error
		errCp.Message = logredact.RedactText(errCp.Message)
		if errCp.Details != nil {
			errCp.Details = harness.SanitizeArgsPreview(errCp.Details)
		}
		cp.Error = &errCp
	}
	return cp
}

func summaryToMap(s *RunSummary) map[string]any {
	return map[string]any{
		"runId":         s.RunID,
		"sessionId":     s.SessionID,
		"model":         s.Model,
		"strategy":      s.Strategy,
		"policy":        s.Policy,
		"status":        s.Status,
		"steps":         s.Steps,
		"toolCalls":     s.ToolCalls,
		"activeDomains": s.ActiveDomains,
		"requestId":     s.RequestID,
		"requestIds":    s.RequestIDs,
		"provider":      s.Provider,
		"keyName":       s.KeyName,
		"durationMs":    s.DurationMs,
		"error":         s.Error,
	}
}
