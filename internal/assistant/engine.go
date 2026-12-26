package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	Media           *MediaStore
	Logger          *console.Logger
	DefaultStrategy ExposureStrategy
	DefaultPolicy   PolicyEngine
	Approvals       *ApprovalBroker
	Hooks           []Hook
	MaxSteps        int
}

// Engine orchestrates multi-step intelligent assistant runs: context assembly,
// capability exposure, streaming LLM tool calling, risk-tiered approval gating,
// lifecycle hooks, and session management.
type Engine struct {
	reg       *Registry
	llm       LLMClient
	sessions  SessionStore
	media     *MediaStore
	logger    *console.Logger
	strategy  ExposureStrategy
	policy    PolicyEngine
	approvals *ApprovalBroker
	maxSteps  int

	hooksMu sync.RWMutex
	hooks   []Hook

	observersMu sync.RWMutex
	observers   []func(Event)

	runsMu      sync.Mutex
	activeRuns  map[string]context.CancelFunc // runID -> cancel
	sessionBusy map[string]string             // sessionID -> runID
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
	return &Engine{
		reg:         reg,
		llm:         opts.LLM,
		sessions:    sessions,
		media:       opts.Media,
		logger:      opts.Logger,
		strategy:    strategy,
		policy:      policy,
		approvals:   approvals,
		maxSteps:    maxSteps,
		hooks:       append([]Hook(nil), opts.Hooks...),
		activeRuns:  make(map[string]context.CancelFunc),
		sessionBusy: make(map[string]string),
	}
}

// Registry returns the capability/resource/context registry for dynamic
// extension registration.
func (e *Engine) Registry() *Registry { return e.reg }

// Sessions returns the session store.
func (e *Engine) Sessions() SessionStore { return e.sessions }

// Media returns the optional MediaStore backing multimodal attachments.
func (e *Engine) Media() *MediaStore { return e.media }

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
	return e.reg.CatalogSnapshot(ctx, e.strategy.Name(), e.policy.Name())
}

// CancelRun cancels a currently running assistant turn (including any blocked
// approval wait or in-flight LLM stream).
func (e *Engine) CancelRun(runID string) error {
	e.runsMu.Lock()
	cancel, ok := e.activeRuns[runID]
	e.runsMu.Unlock()
	if !ok {
		return ErrRunNotFound
	}
	cancel()
	return nil
}

// ResolveApproval delivers a user approval/rejection decision for a paused run.
func (e *Engine) ResolveApproval(runID, approvalID string, approved bool, reason string) error {
	return e.approvals.Resolve(runID, approvalID, ApprovalDecision{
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
	policy := e.policy
	if strings.TrimSpace(req.Policy) != "" {
		policy = ResolvePolicyEngine(req.Policy)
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
	runID := newRandomID("run")

	runCtx, cancel := context.WithCancel(ctx)
	e.runsMu.Lock()
	if _, busy := e.sessionBusy[sess.ID]; busy {
		e.runsMu.Unlock()
		cancel()
		return nil, ErrSessionBusy
	}
	e.sessionBusy[sess.ID] = runID
	e.activeRuns[runID] = cancel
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
		RunID:     runID,
		SessionID: sess.ID,
		Model:     req.Model,
		Strategy:  strategy.Name(),
		Policy:    policy.Name(),
		Status:    "completed",
		StartedAt: startedAt,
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
			safeEmit(Event{Type: EventError, Data: map[string]any{"message": redactedErr}})
			return summary, err
		}
	}
	defer func() {
		summary.EndedAt = time.Now()
		summary.DurationMs = summary.EndedAt.Sub(startedAt).Milliseconds()
		summary.ActiveDomains = sortedDomains(sess.ActiveDomains)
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
	userMsgIdx := len(sess.Messages)
	sess.Messages = append(sess.Messages, LLMMessage{
		Role:        "user",
		Content:     redactedMsg,
		Attachments: attachments,
	})
	e.sessions.Save(sess)
	attachmentsSaved = true

	initialCatalog := e.reg.CatalogSnapshot(runCtx, strategy.Name(), policy.Name())
	safeEmit(Event{
		Type: EventRunStart,
		Data: map[string]any{
			"model":         req.Model,
			"strategy":      strategy.Name(),
			"policy":        policy.Name(),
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

	for step := 1; step <= maxSteps; step++ {
		if runCtx.Err() != nil {
			summary.Status = "canceled"
			summary.Error = "run canceled"
			safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
			return summary, nil
		}

		summary.Steps = step
		catalog := e.reg.CatalogSnapshot(runCtx, strategy.Name(), policy.Name())
		sysPrompt := e.buildSystemPrompt(runCtx, ContextBuildInput{
			Session:       sess,
			Catalog:       catalog,
			Strategy:      strategy,
			ActiveDomains: sess.ActiveDomains,
			Model:         req.Model,
		})
		tools := strategy.BuildTools(runCtx, e.reg, sess.ActiveDomains)

		safeEmit(Event{
			Type: EventStepStart,
			Step: step,
			Data: map[string]any{
				"exposedTools":  len(tools),
				"activeDomains": sortedDomains(sess.ActiveDomains),
			},
		})

		msgs := make([]LLMMessage, 0, len(sess.Messages)+1)
		if sysPrompt != "" {
			msgs = append(msgs, LLMMessage{Role: "system", Content: sysPrompt})
		}
		msgs = append(msgs, sess.Messages...)

		resp, err := e.llm.StreamChat(runCtx, LLMChatRequest{
			Model:    req.Model,
			Messages: msgs,
			Tools:    tools,
			Stream:   true,
		}, func(d LLMStreamDelta) {
			if d.ThinkingDelta != "" {
				safeEmit(Event{Type: EventThinkingDelta, Step: step, Data: map[string]any{"delta": d.ThinkingDelta}})
			}
			if d.TextDelta != "" {
				safeEmit(Event{Type: EventTextDelta, Step: step, Data: map[string]any{"delta": d.TextDelta}})
			}
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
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
			summary.Status = "error"
			summary.Error = redactedErr
			safeEmit(Event{Type: EventError, Step: step, Data: map[string]any{"message": redactedErr}})
			safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
			return summary, err
		}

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
			summary.FinalContent = resp.Content
			summary.FinalReason = resp.Reasoning
			summary.Status = "completed"
			safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
			return summary, nil
		}

		// Execute requested tool calls sequentially so approvals and state
		// transitions are clear, deterministic, and easy to inspect.
		for _, call := range resp.ToolCalls {
			if runCtx.Err() != nil {
				summary.Status = "canceled"
				summary.Error = "run canceled"
				safeEmit(Event{Type: EventRunDone, Step: step, Data: summaryToMap(summary)})
				return summary, nil
			}
			summary.ToolCalls++
			args := parseToolArgs(call.Function.Arguments)
			res := e.dispatchToolCall(runCtx, sess, runID, step, call.ID, call.Function.Name, args, policy, hooks, safeEmit)

			toolJSON, _ := json.Marshal(sanitizeToolResultForStorage(res))
			sess.Messages = append(sess.Messages, LLMMessage{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    string(toolJSON),
			})
			e.sessions.Save(sess)
		}
	}

	summary.Status = "max_steps"
	summary.Error = fmt.Sprintf("reached max step limit (%d)", maxSteps)
	safeEmit(Event{Type: EventRunDone, Step: maxSteps, Data: summaryToMap(summary)})
	return summary, nil
}

func (e *Engine) buildSystemPrompt(ctx context.Context, in ContextBuildInput) string {
	providers := e.reg.ContextProviders()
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
	sess *Session,
	runID string,
	step int,
	callID string,
	name string,
	args map[string]any,
	policy PolicyEngine,
	hooks []Hook,
	emit func(Event),
) ToolResult {
	switch name {
	case MetaToolDiscover:
		return e.execMetaDiscover(ctx, sess, step, callID, args, emit)
	case MetaToolResource:
		return e.execMetaReadResource(ctx, step, callID, args, emit)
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
			return res
		}
		// Prevent recursive meta-invoke loops.
		if targetName == MetaToolInvoke || targetName == MetaToolDiscover || targetName == MetaToolResource {
			return e.dispatchToolCall(ctx, sess, runID, step, callID, targetName, targetArgs, policy, hooks, emit)
		}
		return e.executeRegisteredTool(ctx, sess, runID, step, callID, targetName, targetArgs, policy, hooks, emit)
	default:
		return e.executeRegisteredTool(ctx, sess, runID, step, callID, name, args, policy, hooks, emit)
	}
}

func (e *Engine) execMetaDiscover(ctx context.Context, sess *Session, step int, callID string, args map[string]any, emit func(Event)) ToolResult {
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

	matches := e.reg.SearchTools(ctx, domain, query)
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
	res := ToolResult{
		OK: true,
		Data: map[string]any{
			"count":         len(items),
			"activated":     activated,
			"activeDomains": sortedDomains(sess.ActiveDomains),
			"tools":         items,
		},
		Metadata: map[string]any{"durationMs": time.Since(start).Milliseconds()},
	}
	emit(Event{
		Type: EventToolCallResult,
		Step: step,
		Data: map[string]any{
			"callId":     callID,
			"name":       MetaToolDiscover,
			"ok":         true,
			"durationMs": time.Since(start).Milliseconds(),
			"result":     sanitizeToolResultForStorage(res),
		},
	})
	return res
}

func (e *Engine) execMetaReadResource(ctx context.Context, step int, callID string, args map[string]any, emit func(Event)) ToolResult {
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
		mime, content, err := e.reg.ReadResource(ctx, uri)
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
	return res
}

func (e *Engine) executeRegisteredTool(
	ctx context.Context,
	sess *Session,
	runID string,
	step int,
	callID string,
	name string,
	args map[string]any,
	policy PolicyEngine,
	hooks []Hook,
	emit func(Event),
) ToolResult {
	spec, _, found := e.reg.LookupTool(ctx, name)
	domain := spec.Domain
	risk := spec.Risk
	if !found {
		domain = "unknown"
		risk = RiskRead
	}

	safeArgs := sanitizeArgsMap(args)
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
		return res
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
		return res

	case PolicyRequireApproval:
		registeredApprovalID := ""
		aprDec, waitErr := e.approvals.Wait(ctx, ApprovalRequest{
			RunID:     runID,
			CallID:    callID,
			ToolName:  name,
			Domain:    spec.Domain,
			Risk:      spec.Risk,
			Summary:   decision.Summary,
			Reason:    decision.Reason,
			Arguments: safeArgs,
		}, func(req ApprovalRequest) {
			registeredApprovalID = req.ApprovalID
			emit(Event{
				Type: EventApprovalRequired,
				Step: step,
				Data: map[string]any{
					"approvalId": req.ApprovalID,
					"callId":     req.CallID,
					"name":       req.ToolName,
					"domain":     req.Domain,
					"risk":       string(req.Risk),
					"summary":    req.Summary,
					"reason":     req.Reason,
					"arguments":  sanitizeArgsMap(req.Arguments),
					"expiresAt":  req.ExpiresAt,
				},
			})
		})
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
			return res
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
			return res
		}
	}

	// 3. Execute tool via Registry.
	res := e.reg.Execute(execCtx, name, args)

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
	return res
}

func parseToolArgs(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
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
