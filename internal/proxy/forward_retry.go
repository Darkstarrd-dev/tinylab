package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/logredact"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/sse"
	"github.com/tinylab/tinylab/internal/urlutil"
	"github.com/tinylab/tinylab/internal/usage"
	"github.com/tinylab/tinylab/internal/util"
)

// errNoKeysAvailable is the terminal outcome when SelectKey has exhausted
// every candidate key for this request: forwardWithRetry already recorded the
// visible failure (recordNoKeyFailure) and the caller writes the final 502.
var errNoKeysAvailable = errors.New("no available keys")

// attemptOutcome tells the retry loop how to proceed after one attempt.
type attemptOutcome int

const (
	// outcomeRetry: the attempt was fully cleaned up; select the next key
	// (the attempt may already have waited / cooled / excluded before
	// returning this).
	outcomeRetry attemptOutcome = iota
	// outcomeStop: stop retrying — the caller decides the final response
	// based on result.written / result.terminal.
	outcomeStop
	// outcomeAbort: the client is gone (context canceled) — exit silently;
	// the caller must not write anything.
	outcomeAbort
	// outcomeReroute: watched QuickSlot/Combo changed mid-flight — stop
	// retrying this target immediately and let handleProxy re-resolve.
	outcomeReroute
)

// attemptResult is the three-state contract of one retry-loop attempt (F-04).
type attemptResult struct {
	next attemptOutcome
	// written marks a response (2xx success, upstream pass-through 4xx, or a
	// terminal 500/503 written by the loop itself) as already committed to
	// the client; the caller must not write anything on top of it.
	written bool
	// terminal carries the terminal error for the caller when the loop stops
	// without having written a response (currently errNoKeysAvailable only).
	terminal error
}

// attemptContext bundles everything one retry-loop attempt needs: the
// per-forwardWithRetry inputs (F-04: the former 14-parameter thread-through),
// the shared per-call state, and the per-attempt inject/strip dance flags.
type attemptContext struct {
	h *Handler

	// immutable per forwardWithRetry call
	providerID    string
	upstreamModel string
	path          string
	bodyBytes     []byte
	parsed        map[string]any
	isStream      bool
	msgCount      int
	logLabel      string
	providerName  string
	entryFormat   combo.EntryFormat
	originalModel string
	sessionKey    string
	reqID         string
	logTag        string
	callerTag     string
	dispName      string
	cfgProvider   *config.Provider

	// mutable across attempts
	state *retryState
	// injectedStreamOpts/streamOptsStripped implement the include_usage
	// inject-once / strip-once dance (see forwardWithRetry preamble).
	injectedStreamOpts bool
	streamOptsStripped bool
	// pinnedKeyID 非空 = 进程内钉选模式（Harness 按 keyId 探活/测速）：
	// 绕过轮转/冷却/排除，单次尝试不 failover，绝不写冷却/配额锁状态。
	pinnedKeyID string
	// localEngineBaseURL carries the per-engine loopback BaseURL resolved by
	// LocalEngineTargetResolver for unified "localengine/<engineId>" routing.
	localEngineBaseURL string
	// routeWatch signals mid-flight QuickSlot/Combo edits (nil for direct model calls).
	routeWatch *routeWatch

	// 请求体预处理缓存（重试期间复用，避免重复深遍历 ensureToolCallIDs/backfill 与序列化）。
	preparedBody        []byte
	preparedPath        string
	preparedFormat      combo.EntryFormat
	preparedModel       string
	preparedGoogleClean bool
	bodyPrepared        bool
	bodyDirty           bool

	// HardLimiter 按 attempt 隔离的预约序列号。
	hlAttemptSeq int
}

func (at *attemptContext) upstreamContext(parent context.Context) (context.Context, func(), context.CancelFunc) {
	if !at.routeWatch.active() {
		return parent, func() {}, func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	stop := make(chan struct{})
	var once sync.Once
	stopWatch := func() { once.Do(func() { close(stop) }) }
	go func() {
		select {
		case <-stop:
		case <-ctx.Done():
		case <-at.routeWatch.qsCh:
			cancel()
		case <-at.routeWatch.comboCh:
			cancel()
		}
	}()
	return ctx, stopWatch, func() {
		stopWatch()
		cancel()
	}
}

// errPinnedKeyNotFound 是钉选 Key ID 在 Provider 配置中不存在时的终态错误。
var errPinnedKeyNotFound = errors.New("pinned key not found")

// forwardWithRetry resolves one provider/model target to a client response,
// retrying across keys until success, terminal failure, or client cancel.
//
// Return contract (three states, F-04):
//   - (true, reqID): a response was written to w (2xx pass/stream, upstream
//     pass-through 4xx, or an internal terminal 500/503 written by the loop
//     itself) — the caller must not write anything else.
//   - (false, ""): the client is gone; stay silent (no 502, no further work).
//   - (false, reqID): all keys were exhausted (the loop already recorded the
//     visible no-key failure); the caller writes the final 502.
func (h *Handler) forwardWithRetry(w http.ResponseWriter, r *http.Request, providerID, upstreamModel, path string, bodyBytes []byte, parsed map[string]any, isStream bool, msgCount int, logLabel, providerName string, entryFormat combo.EntryFormat, originalModel string, sessionKey string) (bool, string) {
	outcome, reqID := h.forwardWithRetryWatch(w, r, providerID, upstreamModel, path, bodyBytes, parsed, isStream, msgCount, logLabel, providerName, entryFormat, originalModel, sessionKey, nil)
	return outcome == forwardWritten, reqID
}

func (h *Handler) forwardWithRetryWatch(w http.ResponseWriter, r *http.Request, providerID, upstreamModel, path string, bodyBytes []byte, parsed map[string]any, isStream bool, msgCount int, logLabel, providerName string, entryFormat combo.EntryFormat, originalModel string, sessionKey string, rw *routeWatch) (forwardOutcome, string) {
	return h.forwardWithRetryOpt(w, r, providerID, upstreamModel, path, bodyBytes, parsed, isStream, msgCount, logLabel, providerName, entryFormat, originalModel, sessionKey, rw, true)
}

func (h *Handler) forwardWithRetryOpt(w http.ResponseWriter, r *http.Request, providerID, upstreamModel, path string, bodyBytes []byte, parsed map[string]any, isStream bool, msgCount int, logLabel, providerName string, entryFormat combo.EntryFormat, originalModel string, sessionKey string, rw *routeWatch, cloneParsed bool) (forwardOutcome, string) {
	state := &retryState{maxRetries: h.maxRetries(), routeWatch: rw}

	// Combo 多目标调用会共享同一个 parsed map，必须深拷贝以防改写泄漏到下一个目标；
	// 非 Combo 直连单目标调用跳过深拷贝以节省热路径 CPU 与内存分配。
	if cloneParsed && parsed != nil {
		parsed = cloneJSONValue(parsed).(map[string]any)
	}

	// reqID is per-forwardWithRetry (shared across retries) so the console can
	// correlate the REQUEST/SEND/PROXY/error lines of one client request, and the
	// EntryTracker entry reuses the same id across retries.
	reqID := generateRequestID()
	defer h.clearAttemptCount(reqID)
	callerTag := requestCallerTag(r)
	// logTag is reqID augmented with the inferred session key (|sess:xxxxxxxx)
	// for console log lines, so concurrent sessions can be told apart. reqID
	// itself stays bare for entry tracking / recordUsage IDs.
	logTag := reqLogTag(reqID, sessionKey)

	cfgProvider, _ := h.providers.GetProvider(providerID)
	dispName := providerID
	if cfgProvider != nil && cfgProvider.Name != "" {
		dispName = cfgProvider.Name
	}

	at := &attemptContext{
		h:             h,
		providerID:    providerID,
		upstreamModel: upstreamModel,
		path:          path,
		bodyBytes:     bodyBytes,
		parsed:        parsed,
		isStream:      isStream,
		msgCount:      msgCount,
		logLabel:      logLabel,
		providerName:  providerName,
		entryFormat:   entryFormat,
		originalModel: originalModel,
		sessionKey:    sessionKey,
		reqID:         reqID,
		logTag:        logTag,
		callerTag:     callerTag,
		dispName:      dispName,
		cfgProvider:   cfgProvider,
		state:         state,
		routeWatch:    rw,
	}

	// 进程内钉选（Harness pinnedKeyID）：从请求 context 读取目标 Key ID。
	// 钉选模式下重试循环单次尝试、终态由 pinnedFinalize 接管，且不写任何
	// 冷却/配额锁状态（不污染生产冷却态）。
	at.pinnedKeyID = PinnedKeyFromContext(r.Context())
	if at.pinnedKeyID != "" {
		state.pinned = true
	}

	// Resolve the binding once per forwardWithRetry. Direct, alias, QuickSlot
	// and Combo requests all converge here, before selectKey and before any
	// retry can touch key health state.
	state.localEngineManaged = h.localEngineManaged(providerID)
	if state.localEngineManaged && at.pinnedKeyID == "" {
		budget := h.localEngineColdStartBudget(providerID, upstreamModel)
		ensureCtx := r.Context()
		cancel := context.CancelFunc(func() {})
		if budget > 0 {
			// Bound the readiness operation for both streaming and non-streaming
			// callers. The original request context remains untouched so a budget
			// expiry is reported as 503 rather than mistaken for client cancellation.
			ensureCtx, cancel = context.WithTimeout(r.Context(), budget)
		}
		defer cancel()
		// EnsureReady is bounded only by its context. Non-streaming requests
		// must not call SetWriteDeadline: the http.Server deadline remains the
		// original response-write contract, including when EnsureReady fails.
		if ensurer := h.getLocalEngineEnsurer(); ensurer != nil {
			if err := ensurer.EnsureReady(ensureCtx, providerID, upstreamModel); err != nil {
				if r.Context().Err() != nil {
					return forwardAborted, ""
				}
				if rw != nil && rw.stale() {
					return forwardRerouted, ""
				}
				msg := "local engine not ready: " + err.Error()
				h.recordNoKeyFailure(reqID, providerID, dispName, upstreamModel, originalModel, msg, r.Header, bodyBytes, sessionKey)
				writeProxyError(w, reqID, nil, http.StatusServiceUnavailable, msg)
				return forwardWritten, reqID
			}
			if resolver, ok := ensurer.(LocalEngineTargetResolver); ok {
				if baseURL, resolvedModel, ok := resolver.ResolveLocalEngineTarget(providerID, upstreamModel); ok {
					if baseURL != "" {
						at.localEngineBaseURL = baseURL
					}
					if resolvedModel != "" {
						at.upstreamModel = resolvedModel
					}
				}
			}
		}
	}

	// Inject stream_options.include_usage so upstreams that support it report
	// real token usage at stream end — without it the Recent output column
	// stays 0 for gateways that only emit usage in the terminal chunk.
	// OpenAI-format streams get it by default (most gateways accept it); the
	// provider-level InjectStreamOpts flag forces it for any format. If the
	// upstream rejects the injected field with 400/422, it is stripped and the
	// request retried once without it (see the 400 branch in forwardAttempt).
	if isStream && cfgProvider != nil && (cfgProvider.InjectStreamOpts || entryFormat == combo.EntryFormatOpenAI) {
		if _, ok := parsed["stream_options"]; !ok {
			parsed["stream_options"] = map[string]any{"include_usage": true}
			at.injectedStreamOpts = true
		}
	}

	for {
		// Client cancellation is not a key failure (F-01): exit silently —
		// no cooldown, no exclusion, no spurious error record. Nothing is
		// held between attempts: forwardAttempt releases the key in-flight
		// counter and the entry tracker slot via defer on every exit path.
		if r.Context().Err() != nil {
			h.logger.Debug("[%s] client canceled, stop retry loop", logTag)
			return forwardAborted, ""
		}
		if rw != nil && rw.stale() {
			h.logger.Info("[%s] route config changed, rerouting immediately", logTag)
			return forwardRerouted, ""
		}
		res := h.forwardAttempt(at, w, r)
		switch res.next {
		case outcomeRetry:
			if at.pinnedKeyID != "" {
				// 钉选模式单次尝试：任何"再试一次"语义都终止（正常路径由
				// pinnedFinalize 接管，此分支为兜底防御）。
				if !res.written {
					writeProxyError(w, reqID, nil, http.StatusBadGateway, "pinned probe attempt ended without a response")
				}
				return forwardWritten, reqID
			}
			continue
		case outcomeReroute:
			h.logger.Info("[%s] route config changed, rerouting immediately", logTag)
			return forwardRerouted, ""
		case outcomeAbort:
			return forwardAborted, ""
		case outcomeStop:
			if res.written {
				// Response already on the wire (2xx, pass-through 4xx, or the
				// loop's own terminal 500/503) — report success so callers
				// (combo fallback, handleProxy) neither retry the next target
				// nor stack a 502 on the committed response.
				return forwardWritten, reqID
			}
			if errors.Is(res.terminal, errNoKeysAvailable) {
				return forwardExhausted, reqID
			}
			if errors.Is(res.terminal, errPinnedKeyNotFound) {
				writeProxyError(w, reqID, nil, http.StatusBadRequest, "pinned key not found")
				// 响应已写出（400）：按"已提交"契约返回，调用方不得再写。
				return forwardWritten, reqID
			}
			// Unreachable by construction; fail loudly rather than hang.
			h.logger.Error("[%s] attempt stopped without a response: %v", logTag, res.terminal)
			writeProxyError(w, reqID, nil, http.StatusBadGateway, "internal retry state error")
			// 响应已写出（502）：按“已提交”契约返回，避免调用方叠加再写 502。
			return forwardWritten, reqID
		}
	}
}

// selectKey picks a key for this attempt, waiting out the soonest cooldown
// (capped) once when every candidate is only cooling down. Returns nil sel
// with a terminal result when the request must end: silent abort on client
// cancel during the wait, or the recorded no-key failure on exhaustion.
func (at *attemptContext) selectKey(r *http.Request) (*rotation.SelectedKey, attemptResult) {
	if at.pinnedKeyID != "" {
		// 钉选模式：直接从 Provider 配置按 ID 取 Key，绕过轮转/冷却/排除
		// 状态机。找不到（或 Provider 不存在）→ 终态 400，不记录无 key 失败。
		provider, ok := at.h.providers.GetProvider(at.providerID)
		if !ok {
			return nil, attemptResult{next: outcomeStop, terminal: errPinnedKeyNotFound}
		}
		for i := range provider.Keys {
			if provider.Keys[i].ID == at.pinnedKeyID {
				return &rotation.SelectedKey{
					Provider: *provider,
					Key:      provider.Keys[i],
					KeyName:  provider.Keys[i].Name,
				}, attemptResult{next: outcomeRetry}
			}
		}
		return nil, attemptResult{next: outcomeStop, terminal: errPinnedKeyNotFound}
	}
	if at.state.localEngineManaged {
		if provider, ok := at.h.providers.GetProvider(at.providerID); ok && localEngineNeedsPlaceholder(*provider) {
			// A local engine is not an account pool. Use one synthetic identity
			// for observability and finalize without key cooldown/failover.
			at.state.localEngineNoKey = true
			p := *provider
			if at.localEngineBaseURL != "" {
				p.BaseURL = at.localEngineBaseURL
			}
			return localEnginePlaceholder(p), attemptResult{next: outcomeRetry}
		}
	}
	sel, err := at.h.keySel.SelectKey(at.providerID, at.upstreamModel, at.state.excludeKeyIDs)
	if err == nil {
		// 受管 LocalEngine 即使配置了 Active Key，也须保持运行时解析出的 BaseURL 覆盖。
		if at.state.localEngineManaged && at.localEngineBaseURL != "" {
			sel.Provider.BaseURL = at.localEngineBaseURL
		}
		return sel, attemptResult{next: outcomeRetry}
	}
	if at.routeWatch != nil && at.routeWatch.stale() {
		return nil, attemptResult{next: outcomeReroute}
	}
	// All available keys are momentarily unavailable. Before returning an
	// instant 502 (which bursts for every concurrent request during the
	// cooldown window), check whether the unavailable keys are only
	// cooling down — if so, wait for the soonest cooldown to expire (capped)
	// and retry SelectKey once more. Excluded keys are skipped: they
	// already failed this request, waiting for their lock won't help.
	if info, ok := at.h.cooldown.SonestCooldown(at.providerID, at.upstreamModel, at.state.excludeKeyIDs); ok {
		wait := time.Until(info.Deadline)
		if wait > 30*time.Second {
			wait = 30 * time.Second
		}
		reason := info.Reason
		if reason == "" {
			reason = "上游错误冷却"
		}
		if wait > 0 {
			at.h.logger.Warn("[%s] %s/%s: 所有可用 key 冷却中（Key %s 原因: %s，%s 后到期）→ 等待恢复后重试", at.logTag, at.dispName, at.upstreamModel, info.KeyName, reason, wait.Round(time.Second))
			if aborted, rerouted := waitRetryDelay(r.Context(), at.routeWatch, wait); aborted {
				at.h.logger.Debug("[%s] client canceled during cooldown wait", at.logTag)
				return nil, attemptResult{next: outcomeAbort}
			} else if rerouted {
				return nil, attemptResult{next: outcomeReroute}
			}
		}
		sel, err = at.h.keySel.SelectKey(at.providerID, at.upstreamModel, at.state.excludeKeyIDs)
	}
	if err != nil {
		if at.routeWatch != nil && at.routeWatch.stale() {
			return nil, attemptResult{next: outcomeReroute}
		}
		if at.callerTag != "" {
			at.h.logger.Error("[%s] no available keys for %s/%s（所有 key 已耗尽，返回 502）| %s", at.logTag, at.dispName, at.upstreamModel, at.callerTag)
		} else {
			at.h.logger.Error("[%s] no available keys for %s/%s（所有 key 已耗尽，返回 502）", at.logTag, at.dispName, at.upstreamModel)
		}
		// Record the terminal failure so the request stays visible in
		// Monitor/Playground (with its error) instead of leaving only a
		// bare 502 body. No key was selected, so the entry carries no
		// key identity; the response still advertises the request ID.
		at.h.recordNoKeyFailure(at.reqID, at.providerID, at.dispName, at.upstreamModel, at.originalModel, "no available keys (all keys exhausted)", r.Header, at.bodyBytes, at.sessionKey)
		return nil, attemptResult{next: outcomeStop, terminal: errNoKeysAvailable}
	}
	// 冷却等待后重新选 key 成功，同样保持受管 LocalEngine BaseURL 覆盖。
	if at.state.localEngineManaged && at.localEngineBaseURL != "" {
		sel.Provider.BaseURL = at.localEngineBaseURL
	}
	return sel, attemptResult{next: outcomeRetry}
}

// forwardAttempt performs exactly one retry-loop attempt: key selection,
// request shaping, the upstream call, and full response/error handling.
// The per-attempt resources (key in-flight counter, EntryTracker entry) are
// released by a single defer — every return path below is leak-free by
// construction (F-04: the former ten hand-written Remove+DecInFlight+Signal
// triples, one of which — the marshal-failure branch — was missing its
// DecInFlight entirely).
func (h *Handler) forwardAttempt(at *attemptContext, w http.ResponseWriter, r *http.Request) attemptResult {
	sel, res := at.selectKey(r)
	if sel == nil {
		return res
	}
	keyState := at.h.keyState.GetKeyState(at.providerID, sel.Key.ID)
	if keyState != nil {
		keyState.IncInFlight()
	}
	entryRegistered := false
	hlReserved := false
	hlResID := ""
	// F-04: unified per-attempt finalization. Runs after the synchronous
	// stream/pass-through handling on success, and on every early return.
	defer func() {
		if !entryRegistered {
			if keyState != nil {
				keyState.DecInFlight()
			}
		} else if at.h.EntryTracker.Remove(at.reqID) {
			// 仅当本 goroutine 实际摘除了 EntryTracker 条目时才扣减 InFlight；
			// 返回 false 说明 SweepStaleEntries 已先摘除并代扣，防止双扣。
			if keyState != nil {
				keyState.DecInFlight()
			}
		}
		if hlReserved {
			at.h.releaseActiveHLReservation(at.reqID, at.providerID, hlResID)
		}
		at.h.InflightUpdates.Signal()
	}()

	if !at.state.requestLogged {
		at.h.logRequest(sel, at.logLabel, at.providerName, at.upstreamModel, at.originalModel, at.msgCount, at.state, at.reqID, at.callerTag, at.sessionKey)
	}

	// Provider hard limit: sliding-window RPM/TPM throttling before send.
	if at.h.hardLimit != nil && at.cfgProvider != nil && at.cfgProvider.HardLimit != nil {
		hl := at.cfgProvider.HardLimit
		var rpm, tpm int
		if hl.RPMEnabled && hl.RPM > 0 {
			rpm = hl.RPM
		}
		if hl.TPMEnabled && hl.TPM > 0 {
			tpm = hl.TPM
		}
		if rpm > 0 || tpm > 0 {
			est := len(at.bodyBytes) / 4 // same rough estimate as processingEntry.InputTokens
			at.hlAttemptSeq++
			resID := fmt.Sprintf("%s#%d", at.reqID, at.hlAttemptSeq)
			waitCtx, stopHLWatch, cancelHL := at.upstreamContext(r.Context())
			ok := at.h.hardLimit.WaitAndReserve(waitCtx, at.providerID, resID, rpm, tpm, est)
			stopHLWatch()
			cancelHL()
			if !ok {
				if r.Context().Err() != nil {
					at.h.logger.Debug("[%s] client canceled during hard-limit wait", at.logTag)
					// Entry not yet registered at this point (registered after
					// hardLimit/NIM) — the defer only releases the key counter.
					return attemptResult{next: outcomeAbort}
				}
				if at.routeWatch != nil && at.routeWatch.stale() {
					return attemptResult{next: outcomeReroute}
				}
				return attemptResult{next: outcomeAbort}
			}
			hlReserved = true
			hlResID = resID
			at.h.setActiveHLReservation(at.reqID, resID)
		}
	}

	// NIM min_interval: reserve the next allowed send slot so concurrent
	// requests stagger cleanly instead of bursting together.
	// 钉选探测不排队（测速语义），也不计数（避免污染生产轮转计数）。
	if at.cfgProvider != nil && at.pinnedKeyID == "" && at.h.nim.IsNIMEnabled(at.providerID, at.upstreamModel) {
		if wait := at.h.nim.ReserveNIMInterval(at.providerID, sel.Key.ID, at.upstreamModel); wait > 0 {
			at.h.logger.Debug("NIM min_interval wait %v for key %s", wait, sel.Key.Name)
			if aborted, rerouted := waitRetryDelay(r.Context(), at.routeWatch, wait); aborted {
				at.h.logger.Debug("client canceled during NIM wait")
				return attemptResult{next: outcomeAbort}
			} else if rerouted {
				return attemptResult{next: outcomeReroute}
			}
		}
	}

	// multipart 路径 parsed==nil：请求体原样转发（model 字段已在
	// handleProxy 内重写），跳过全部 JSON 改写。
	// 将不变的预处理与序列化结果缓存在 attemptContext 上，重试时直接复用；
	// 仅在 stream_options strip 或 upstreamModel 变更时重新构建。
	if !at.bodyPrepared || at.bodyDirty || at.preparedModel != at.upstreamModel {
		builtBody := at.bodyBytes
		builtPath := at.path
		builtFormat := at.entryFormat
		googleClean := false
		if at.parsed != nil {
			at.parsed["model"] = at.upstreamModel
			if !at.bodyPrepared {
				ensureToolCallIDs(at.parsed)
				if at.cfgProvider != nil && at.cfgProvider.IsGeminiOpenAICompat() {
					backfillThoughtSignatures(at.parsed, at.h.sigCache)
				}
			}
		}
		compat := false
		if at.cfgProvider != nil {
			for _, mm := range at.cfgProvider.Models {
				if mm.ID == at.upstreamModel && mm.ChatResponsesCompat {
					compat = true
					break
				}
			}
		}
		if rewritten, rp, ok := maybeRewriteChatVisionToResponses(nil, at.path, at.parsed, at.upstreamModel, compat); ok {
			builtBody = rewritten
			builtPath = rp
			if rp == "/v1/responses" {
				builtFormat = combo.EntryFormatOpenAIResponses
			}
		} else if at.parsed != nil {
			// Not rewritten — marshal the (possibly tool-call-patched) parsed body.
			// This must happen even when bodyBytes is nil (programmatic callers
			// in tests pass parsed only), otherwise an empty upstream body is sent.
			marshalTarget := at.parsed
			if at.entryFormat == combo.EntryFormatGoogle && !(at.cfgProvider != nil && isBridgedAugmenterType(at.cfgProvider.APIType) && at.h.augmenter != nil) {
				// Google 入口将 model 放进 URL 路径，首次序列化时浅拷贝剔除 model/stream，
				// 保留 at.parsed 原字段以防 reroute 到其他协议入口时丢失 stream；
				// bridged augmenter 路径保留原始 body 契约，交由 upstream.go 先执行 augmenter。
				gmap := make(map[string]any, len(at.parsed))
				for k, v := range at.parsed {
					if k == "model" || k == "stream" {
						continue
					}
					gmap[k] = v
				}
				marshalTarget = gmap
				googleClean = true
			}
			nb, err := json.Marshal(marshalTarget)
			if err != nil {
				at.h.logger.Error("failed to marshal upstream body: %v", err)
				// Internal defect, not a key failure: write the terminal 500
				// here (written=true) so the caller neither retries the next
				// combo target nor stacks a 502 on the committed response.
				writeProxyError(w, at.reqID, sel, http.StatusInternalServerError, "internal marshalling error")
				return attemptResult{next: outcomeStop, written: true}
			}
			builtBody = nb
		}
		at.preparedBody = builtBody
		at.preparedPath = builtPath
		at.preparedFormat = builtFormat
		at.preparedModel = at.upstreamModel
		at.preparedGoogleClean = googleClean
		at.bodyPrepared = true
		at.bodyDirty = false
	}
	upstreamBody := at.preparedBody
	effectivePath := at.preparedPath
	effectiveFormat := at.preparedFormat
	at.h.logger.Debug("[%s] SEND %s | %s | body=%dB", at.logTag, sel.Provider.Name, resolveDisplayModel(sel.Provider.Name, at.upstreamModel, at.originalModel, at.h.aliases), len(upstreamBody))

	// Create a processing usage entry now that we are about to forward the
	// request. This gives the UI an immediate "request-start" signal so
	// the recent-requests list shows the entry the moment it arrives.
	processingEntry := usage.Entry{
		ID:            at.reqID,
		Timestamp:     time.Now(),
		Provider:      sel.Provider.Name,
		ProviderID:    sel.Provider.ID,
		Model:         at.upstreamModel,
		OriginalModel: at.originalModel,
		KeyID:         sel.Key.ID,
		KeyName:       sel.KeyName,
		Status:        "processing",
		Source:        r.Header.Get("X-TinyLab-Source"),
		Provenance:    r.Header.Get("X-TinyLab-Provenance"),
		SessionKey:    at.sessionKey,
	}
	upstreamURL := urlutil.BuildUpstreamURL(sel.Provider.BaseURL, effectivePath)
	credential := sel.Key.Key
	redact := at.h.redactSensitive()
	reqForCapture := upstreamBody
	if len(reqForCapture) == 0 {
		reqForCapture = at.bodyBytes
	}
	if len(reqForCapture) > 0 {
		rb := reqForCapture
		if redact {
			rb = []byte(logredact.MaskString(string(rb), credential))
		}
		// 红线 4 对齐：在途 processing 条目同样过媒体净化——它实时暴露给
		// UI（EntryTracker/广播），不能携带多模态原文；终态 recordUsage 的
		// 净化发生在响应结束之后。
		rb = RedactBodyForTrace(rb, r.Header.Get("Content-Type"))
		processingEntry.InputTokens = len(rb) / 4 // rough estimate after media redaction
		processingEntry.ReqPayload = captureBodyPrepared(rb, true)
	}
	if redact {
		processingEntry.ReqHeaders = http.Header(at.h.maskHeaderMap(r.Header, credential))
		processingEntry.UpstreamURL = redactURL(upstreamURL, credential)
	} else {
		processingEntry.ReqHeaders = cloneHeaderMap(r.Header)
		processingEntry.UpstreamURL = upstreamURL
	}
	entryRegistered = at.h.EntryTracker.Register(processingEntry)
	at.h.broadcastRequestStart(at.reqID, processingEntry)

	// NOTE: a non-streaming keep-alive byte-flush goroutine used to live here.
	// It wrote "\n" + Flush after a 20s grace period, which implicitly committed
	// HTTP 200 and silently broke the 502 status when all keys exhausted (H-8).
	// It was removed: no bytes are written to w until the final response, so
	// writeError's WriteHeader(502) always takes effect. The server's WriteTimeout
	// (config.ServerConfig.WriteTimeoutSec, default 300s) still caps non-streaming
	// responses; clients with short read timeouts must set an adequate timeout.

	startTime := time.Now()
	// Carry the original client request through the context so the bridged
	// provider augmenter (APIType=="jethub") can read client headers inside
	// forwardUpstream without changing its signature.
	fwdBaseCtx, stopWatch, cancelFwd := at.upstreamContext(r.Context())
	defer cancelFwd()
	fwdCtx := WithClientRequest(fwdBaseCtx, r)
	if at.preparedGoogleClean {
		fwdCtx = withGoogleBodyPrepared(fwdCtx)
	}
	resp, err := at.h.forwardUpstream(fwdCtx, sel, upstreamBody, r.Header, at.isStream, effectivePath, effectiveFormat, at.upstreamModel)
	// Stop watching once upstream headers arrive: a 2xx response stream must
	// not be aborted mid-output, and error branches check stale() explicitly.
	stopWatch()
	// Bridged providers may override the outbound URL (Manager.Customize —
	// WASM-computed encrypted endpoints, provider-private inference paths).
	// net/http records the request that produced the response, so use it
	// for the trace/monitor URL: otherwise the recorded URL is the
	// pre-Customize guess that was never actually requested (the raccoon
	// 405 / minimax 404 traces showed a fabricated URL, which cost a
	// diagnosis round).
	if resp != nil && resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.Host != "" {
		upstreamURL = resp.Request.URL.String()
	}
	// The model demonstrably works (2xx): clear any runtime "model gone" record
	// so a previously-delisted model that came back is offered again instead of
	// waiting out the whole TTL (R5, ref f8748fa).
	if err == nil && resp != nil && resp.StatusCode < 400 {
		if mf, ok := at.h.augmenter.(interface {
			ForgetModelGoneByProviderID(providerID, model string)
		}); ok {
			mf.ForgetModelGoneByProviderID(at.providerID, at.upstreamModel)
		}
		if at.state.localEngineManaged && at.h.localEngineModelRecorder != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			at.h.localEngineModelRecorder.RecordLocalEngineModel(at.providerID, at.upstreamModel)
		}
	}
	// ⛓ 钉选模式终态接管：单次尝试、不进入重试/冷却/配额锁状态机，
	// 上游响应（或网络错误）原样交给调用方并记录 usage/trace。
	if at.pinnedKeyID != "" || at.state.localEngineNoKey {
		return at.h.pinnedFinalize(w, r, sel, at, resp, err, upstreamBody, upstreamURL, startTime)
	}
	if err != nil {
		// Client cancellation surfaces here as a Do error (context
		// canceled). It says nothing about key health (F-01): silent exit —
		// no cooldown, no exclusion, no error record; the defer releases
		// the key and the entry.
		if r.Context().Err() != nil {
			at.h.logger.Debug("[%s] client canceled, upstream request aborted", at.logTag)
			return attemptResult{next: outcomeAbort}
		}
		if at.routeWatch != nil && at.routeWatch.stale() {
			return attemptResult{next: outcomeReroute}
		}
		// Server-specified queue delay (e.g. Qoder 10605): wait and resend
		// with the SAME key. Not a key failure — no cooldown, no
		// exclusion. Bounded by the TOTAL time budget (maxQueueWaitBudgetMS,
		// default 300s) — the per-wait 10s cap was removed upstream (ref
		// dd297ab: capping a 60s queue into 6 resends makes every resend
		// re-queue). Attempts remain a defensive cap only.
		var qre *QueueRetryError
		if errors.As(err, &qre) {
			wait := qre.RetryAfter
			if wait <= 0 {
				wait = time.Second
			}
			// ⚠️ 预算判定必须先于次数判定（ref dd297ab）：预算耗尽是终态语义，
			// 次数上限只是防御性兜底——反过来写会让「180 次空转」在绝大多数
			// 情况下先生效，使总预算形同虚设。
			remaining := maxQueueWaitBudgetMS - at.state.queueWaitedMS
			if remaining <= 0 {
				if at.state.queueFinalAttempt {
					// 消费「最后一发」资格：不再等待、立即重发一次（否则最后
					// 那段等待就白等了——队列可能恰好在其中放行）。这一发之后
					// 若仍排队，下面 else 分支落终态。
					at.state.queueFinalAttempt = false
					wait = 0
				} else {
					// 「最后一发」已经发过仍排队 ⇒ 排队真正终态（预算用尽后
					// 还重发了一次，上游依旧排队，这就是终态证据）。
					errMsg := fmt.Sprintf("upstream queue timeout (waited %dms over %d attempts)", at.state.queueWaitedMS, at.state.queueAttempts)
					at.h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, "error", time.Since(startTime).Milliseconds(), 0, 0, 0, errMsg, upstreamBody, nil, nil, http.StatusServiceUnavailable, r.Header, upstreamURL, at.originalModel, at.sessionKey, "queue timeout exhausted", "")
					writeProxyError(w, at.reqID, sel, http.StatusServiceUnavailable, errMsg)
					// Our retry budget is exhausted: this 503 is the final
					// response (written=true) — the caller must not add a 502.
					return attemptResult{next: outcomeStop, written: true}
				}
			} else {
				if int64(wait.Milliseconds()) > remaining {
					// 单次等待受**剩余预算**约束（不是固定常量）——这就是
					// 「60s 队列不再被切成 6 段」的实现要点。
					wait = time.Duration(remaining) * time.Millisecond
				}
				at.state.queueWaitedMS += wait.Milliseconds()
				at.state.queueAttempts++
				if at.state.queueAttempts > maxQueueAttempts {
					errMsg := fmt.Sprintf("upstream queue timeout (%d attempts)", maxQueueAttempts)
					at.h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, "error", time.Since(startTime).Milliseconds(), 0, 0, 0, errMsg, upstreamBody, nil, nil, http.StatusServiceUnavailable, r.Header, upstreamURL, at.originalModel, at.sessionKey, "queue attempts exhausted", "")
					writeProxyError(w, at.reqID, sel, http.StatusServiceUnavailable, errMsg)
					return attemptResult{next: outcomeStop, written: true}
				}
				if at.state.queueWaitedMS >= maxQueueWaitBudgetMS {
					// 这一段等待刚好用尽预算 ⇒ 给下一轮发一次「最后一发」资格
					// （不再等待、立即重发；见上）。
					at.state.queueFinalAttempt = true
				}
			}
			at.h.logger.Warn("[%s] %s/%s: 排队中（服务端要求等 %s，第 %d 次）→ 等待后重试同一 Key", at.logTag, at.dispName, at.upstreamModel, wait, at.state.queueAttempts)
			if aborted, rerouted := waitRetryDelay(r.Context(), at.routeWatch, wait); aborted {
				at.h.logger.Debug("[%s] client canceled during queue wait", at.logTag)
				return attemptResult{next: outcomeAbort}
			} else if rerouted {
				return attemptResult{next: outcomeReroute}
			}
			return attemptResult{next: outcomeRetry}
		}
		// Bridge-applied same-key retry (e.g. CodeArts 4004.200: drop the
		// rejected `maas_type` header once and resend). The error carries
		// the header name; write it into the loopback marker on the shared
		// client request so the bridge's augmenter omits it on the next
		// attempt (and its interceptor can tell "already retried").
		// Immediate, same key, no exclusion.
		var skre *SameKeyRetryError
		if errors.As(err, &skre) {
			at.state.sameKeyRetries++
			if at.state.sameKeyRetries > maxSameKeyRetries {
				at.h.logger.Error("[%s] %s/%s: same-key retry limit exceeded (%d)", at.logTag, at.dispName, at.upstreamModel, maxSameKeyRetries)
				errMsg := fmt.Sprintf("upstream retry limit exceeded (%d attempts)", maxSameKeyRetries)
				at.h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, "error", time.Since(startTime).Milliseconds(), 0, 0, 0, errMsg, upstreamBody, nil, nil, http.StatusServiceUnavailable, r.Header, upstreamURL, at.originalModel, at.sessionKey, "same-key retry exhausted", "")
				writeProxyError(w, at.reqID, sel, http.StatusServiceUnavailable, errMsg)
				return attemptResult{next: outcomeStop, written: true}
			}
			if skre.Header != "" {
				r.Header.Set(RetryDropHeaderMarker, skre.Header)
			}
			at.h.logger.Warn("[%s] %s/%s: 上游拒绝后同 Key 重发（丢弃 %s，第 %d 次）: %s", at.logTag, at.dispName, at.upstreamModel, skre.Header, at.state.sameKeyRetries, skre.Reason)
			return attemptResult{next: outcomeRetry}
		}
		// Model-level saturation (e.g. buddy 14003): every account hits the
		// same wall, so switching keys is useless AND writing a per-key lock
		// is actively harmful — the fallback cooldown would lock the whole
		// pool (ref 29a42ea: 4 healthy accounts all locked for 1h by one
		// model-saturation 429). Wait and retry the SAME key a bounded
		// number of times; on exhaustion report "switch model".
		// ⚠️ 该分支必须在 BillingLockError 之前判（饱和错误不写锁、不换号）。
		var mse *ModelSaturationError
		if errors.As(err, &mse) {
			at.state.saturationRetries++
			if at.state.saturationRetries > maxSaturationRetries {
				at.h.logger.Warn("[%s] %s/%s: 模型饱和重试耗尽（%d 次）→ 报错指向换模型", at.logTag, at.dispName, at.upstreamModel, maxSaturationRetries)
				msg := mse.Reason
				if msg == "" {
					msg = fmt.Sprintf("模型 %s 当前请求量饱和，请换模型或稍后重试", at.upstreamModel)
				}
				at.h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, "error", time.Since(startTime).Milliseconds(), 0, 0, 0, msg, upstreamBody, nil, nil, http.StatusTooManyRequests, r.Header, upstreamURL, at.originalModel, at.sessionKey, "model saturation exhausted", "")
				writeProxyError(w, at.reqID, sel, http.StatusTooManyRequests, msg)
				return attemptResult{next: outcomeStop, written: true}
			}
			wait := mse.RetryAfter
			if wait <= 0 {
				wait = 2 * time.Second
			}
			at.h.logger.Warn("[%s] %s/%s: 模型饱和（等待 %s 后重试同一 Key，第 %d/%d 次）",
				at.logTag, at.dispName, at.upstreamModel, wait, at.state.saturationRetries, maxSaturationRetries)
			if aborted, rerouted := waitRetryDelay(r.Context(), at.routeWatch, wait); aborted {
				at.h.logger.Debug("[%s] client canceled during model-saturation wait", at.logTag)
				return attemptResult{next: outcomeAbort}
			} else if rerouted {
				return attemptResult{next: outcomeReroute}
			}
			return attemptResult{next: outcomeRetry}
		}
		// Per-model quota exhaustion on this key (e.g. Qoder billing 110):
		// lock key+model until the business-defined instant (UTC+8 day end
		// for Qoder) and switch to the next key.
		var ble *BillingLockError
		if errors.As(err, &ble) {
			until := ble.Until
			if until.IsZero() {
				until = time.Now().Add(time.Hour)
			}
			at.h.logger.Warn("[%s] %s/%s: Key %s 额度受限（%s）→ 标记至 %s 后切换", at.logTag, at.dispName, at.upstreamModel, sel.KeyName, ble.Error(), until.Format("15:04:05"))
			at.h.cooldown.MarkRateLimited(at.providerID, sel.Key.ID, at.upstreamModel, time.Until(until))
			at.state.excludeKeyIDs = append(at.state.excludeKeyIDs, sel.Key.ID)
			return attemptResult{next: outcomeRetry}
		}
		at.h.handleNetworkError(sel, at.providerID, at.upstreamModel, err, at.state, at.reqID, upstreamBody, r.Header, upstreamURL, at.originalModel, at.sessionKey, startTime)
		return attemptResult{next: outcomeRetry}
	}

	if resp.StatusCode == 429 {
		if at.routeWatch != nil && at.routeWatch.stale() {
			resp.Body.Close()
			return attemptResult{next: outcomeReroute}
		}
		rerouted, written := at.h.handle429(w, resp, sel, at.providerID, at.upstreamModel, startTime, at.state, r, at.reqID, upstreamBody, upstreamURL, at.originalModel, at.sessionKey)
		if written {
			return attemptResult{next: outcomeStop, written: true}
		}
		if rerouted {
			return attemptResult{next: outcomeReroute}
		}
		if at.routeWatch != nil && at.routeWatch.stale() {
			return attemptResult{next: outcomeReroute}
		}
		return attemptResult{next: outcomeRetry}
	}

	if resp.StatusCode >= 400 {
		if at.routeWatch != nil && at.routeWatch.stale() {
			resp.Body.Close()
			return attemptResult{next: outcomeReroute}
		}
		// Fallback: some upstreams (older OpenAI-compat gateways) reject an
		// injected stream_options.include_usage with 400/422. When we injected
		// it and the upstream rejects the request format, strip the field and
		// retry once before classifying the error — the injected option is a
		// measurement aid, not worth failing the request over.
		if at.injectedStreamOpts && !at.streamOptsStripped && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) {
			// 重试前排空小体积响应体并关闭，防止响应体与 TCP 连接泄漏。
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			delete(at.parsed, "stream_options")
			at.streamOptsStripped = true
			at.bodyDirty = true
			at.h.logger.Debug("[%s] upstream rejected injected stream_options (%d) → stripped and retrying once", at.logTag, resp.StatusCode)
			return attemptResult{next: outcomeRetry}
		}
		written := at.h.handleUpstreamError(w, resp, sel, at.providerID, at.upstreamModel, at.state, r, at.reqID, upstreamBody, upstreamURL, startTime, at.originalModel, at.sessionKey)
		if written {
			// Pass-through: the upstream 4xx error was already written to the
			// client as-is. Stop retrying; the key is healthy — do not lock
			// or exclude it.
			return attemptResult{next: outcomeStop, written: true}
		}
		if at.routeWatch != nil && at.routeWatch.stale() {
			return attemptResult{next: outcomeReroute}
		}
		return attemptResult{next: outcomeRetry}
	}

	// 2xx success
	at.h.cooldown.ClearError(at.providerID, sel.Key.ID, at.upstreamModel)

	// Parse rate-limit headers and update key quota state
	at.h.parseAndUpdateQuota(sel, at.providerID, at.upstreamModel, resp.Header)

	// NIM: track request count and rotate if limit reached.
	if at.cfgProvider != nil && at.h.nim.IsNIMEnabled(at.providerID, at.upstreamModel) {
		at.h.nim.OnNIMRequestSuccess(at.providerID, sel.Key.ID, at.upstreamModel)
	}

	maskedURL := logredact.MaskURL(sel.Provider.BaseURL, sel.Key.Key)
	dspModel := resolveDisplayModel(sel.Provider.Name, at.upstreamModel, at.originalModel, at.h.aliases)
	at.h.logger.Info("[%s] PROXY %s | %s | conn=%s | url=%s", at.logTag, sel.Provider.Name, dspModel, sel.KeyName, maskedURL)

	latencyMs := time.Since(startTime).Milliseconds()

	if at.isStream {
		at.h.EntryTracker.SetTTFT(at.reqID, latencyMs)
		at.h.broadcastTTFT(at.reqID, latencyMs)
		if isChatToResponsesRewrite(at.entryFormat, effectivePath) {
			at.h.streamResponsesAsChat(w, resp, at.upstreamModel, sel, latencyMs, upstreamBody, at.reqID, r.Header, upstreamURL, at.originalModel, at.sessionKey)
		} else {
			normalize := at.cfgProvider != nil && at.cfgProvider.NormalizeStreamChunks
			at.h.streamResponse(w, resp, at.upstreamModel, sel, latencyMs, upstreamBody, normalize, at.reqID, r.Header, upstreamURL, at.entryFormat, at.originalModel, at.sessionKey)
		}
	} else {
		if isChatToResponsesRewrite(at.entryFormat, effectivePath) {
			at.h.passThroughResponsesAsChat(w, resp, at.upstreamModel, sel, latencyMs, upstreamBody, at.reqID, r.Header, upstreamURL, at.originalModel, at.sessionKey)
		} else {
			at.h.passThroughResponse(w, resp, at.upstreamModel, sel, latencyMs, upstreamBody, at.reqID, r.Header, upstreamURL, at.originalModel, at.sessionKey)
		}
	}
	// The client response completed synchronously above; the defer releases
	// the key counter and the entry on the way out.
	return attemptResult{next: outcomeStop, written: true}
}

func (h *Handler) broadcastRequestStart(id string, entry usage.Entry) {
	raw := MarshalEntryJSONLight(entry)
	if raw == nil {
		return
	}
	h.RequestUpdates.Broadcast(RequestEvent{
		Type:  "request-start",
		ID:    id,
		Entry: raw,
	})
}

func (h *Handler) broadcastTTFT(id string, ttftMs int64) {
	raw, err := json.Marshal(struct {
		TTFTMs int64 `json:"ttftMs"`
	}{ttftMs})
	if err != nil {
		return
	}
	h.RequestUpdates.Broadcast(RequestEvent{
		Type:  "request-ttft",
		ID:    id,
		Entry: raw,
	})
}

// broadcastTokens pushes a live token update for a processing request. The
// firstContentMs carries the server-side UnixMilli of the first content
// chunk (0 = unknown / no content yet); the frontend prefers it as the GT
// anchor and falls back to ts+ttft when absent, so GT no longer depends on
// the provider emitting usage/timings chunks.
// broadcastTokensSplit is the RES/CT-segregated variant: res/ct carry the
// live per-split estimates (chars/4 caliber or upstream-exact), output stays
// the aggregate. broadcastTokens wraps it for aggregate-only callers.
func (h *Handler) broadcastTokensSplit(id string, input, output, res, ct int, firstContentMs int64) {
	raw, err := json.Marshal(struct {
		InputTokens     int   `json:"inputTokens"`
		OutputTokens    int   `json:"outputTokens"`
		ReasoningTokens int   `json:"reasoningTokens,omitempty"`
		ContentTokens   int   `json:"contentTokens,omitempty"`
		FirstContentMs  int64 `json:"firstContentMs,omitempty"`
	}{input, output, res, ct, firstContentMs})
	if err != nil {
		return
	}
	h.RequestUpdates.Broadcast(RequestEvent{
		Type:  "request-tokens",
		ID:    id,
		Entry: raw,
	})
}

// broadcastTokens is the aggregate-only wrapper kept for the non-split
// paths (Anthropic usage deltas, error paths). RES/CT arrive as 0.
func (h *Handler) broadcastTokens(id string, input, output int, firstContentMs ...int64) {
	var fcm int64
	if len(firstContentMs) > 0 {
		fcm = firstContentMs[0]
	}
	h.broadcastTokensSplit(id, input, output, 0, 0, fcm)
}

// pinnedFinalize 是钉选模式（pinnedKeyID）的终态接管：单次尝试、不写任何
// 冷却/配额锁/排除状态（不污染生产冷却态），把上游响应（或网络错误）
// 原样交给调用方（Harness 探活/测速据此判定健康度），并记录 usage/trace。
//
//   - 非流式：完整透传上游状态行/头/体，仅保留有界前段用于 usage/trace。
//   - 流式：逐字节透传（SSE 实时性不变），仅捕获前 maxCapturedBodyBytes
//     字节进 trace 记录。
func (h *Handler) pinnedFinalize(w http.ResponseWriter, r *http.Request, sel *rotation.SelectedKey, at *attemptContext, resp *http.Response, netErr error, reqBody []byte, upstreamURL string, startTime time.Time) attemptResult {
	ttftMs := time.Since(startTime).Milliseconds()
	decisionPrefix := "pinned probe"
	if at.state.localEngineNoKey {
		decisionPrefix = "local-engine"
	}
	if at.state.localEngineNoKey && at.isStream {
		// This path bypasses streamResponse, so explicitly retain the long-SSE
		// WriteTimeout exemption. Non-streaming responses never change it.
		clearLocalEngineWriteDeadline(w)
	}
	// 身份头（X-TinyLab-Provider/Key/Request-Id/Trace-Id）：钉选探活同样
	// 对外暴露关联头——Harness 客户端可从响应直接拿到 traceId，无需等
	// SSE 尾事件。WriteHeader 前设置，错误分支（writeProxyError）同样生效。
	setUpstreamIdentityHeaders(w, sel, at.reqID)

	if netErr != nil {
		// Client cancellation surfaces here as a Do error (context canceled).
		// It says nothing about key health (F-01): silent exit.
		if r.Context().Err() != nil {
			return attemptResult{next: outcomeAbort}
		}
		h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, "error", ttftMs, 0, 0, 0, netErr.Error(), reqBody, nil, nil, 0, r.Header, upstreamURL, at.originalModel, at.sessionKey, decisionPrefix+": network error", "")
		writeProxyError(w, at.reqID, sel, http.StatusBadGateway, decisionPrefix+" upstream error: "+netErr.Error())
		return attemptResult{next: outcomeStop, written: true}
	}
	if resp == nil {
		// 防御：forwardUpstream 契约上不返回 (nil, nil)。
		h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, "error", ttftMs, 0, 0, 0, decisionPrefix+": empty upstream response", reqBody, nil, nil, 0, r.Header, upstreamURL, at.originalModel, at.sessionKey, decisionPrefix+": empty response", "")
		writeProxyError(w, at.reqID, sel, http.StatusBadGateway, decisionPrefix+": empty upstream response")
		return attemptResult{next: outcomeStop, written: true}
	}
	defer resp.Body.Close()

	// 上游响应头原样透传（Content-Type 等由调用方解析）。
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}

	if at.isStream {
		// 流式透传：逐块写入并 Flush，捕获前段进 trace 记录，同时增量解析
		// SSE tokens/RES/CT 与 TTFT/总耗时，确保 LocalEngine 与钉选流式请求
		// 在 Monitor/Trace 中具备完整指标。
		if resp.StatusCode < 400 {
			h.EntryTracker.SetTTFT(at.reqID, ttftMs)
			h.broadcastTTFT(at.reqID, ttftMs)
		}
		w.WriteHeader(resp.StatusCode)
		streamStart := time.Now()
		var inflightID int64
		if sel != nil && h.Inflight != nil && resp.StatusCode < 400 {
			inflightID = h.Inflight.Register(sel.Provider.ID, sel.Key.ID)
			defer h.Inflight.Unregister(inflightID)
		}
		var lastSSEPush time.Time
		firstChunkDone := false
		cw := newCappedBodyBuffer(maxCapturedBodyBytes)
		sb := sse.NewSSELineBuffer(0, 0)
		var inputTokens, outputTokens, upstreamReasoningTokens, contentCharsTotal, reasoningCharsTotal atomic.Int64
		var reasoningEncrypted atomic.Bool
		var firstContentMs atomic.Int64
		var lastChatChunkMs int64

		done := make(chan struct{})
		go func() {
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			var lastPush time.Time
			var lastIn, lastOut, lastRes, lastCt int64
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					if at.reqID == "" {
						continue
					}
					it := inputTokens.Load()
					ot := outputTokens.Load()
					ur := upstreamReasoningTokens.Load()
					cc := contentCharsTotal.Load()
					rc := reasoningCharsTotal.Load()
					effRes := int(ur)
					if effRes <= 0 {
						effRes = applyReasoningSentinel(int(rc/4), rc, reasoningEncrypted.Load())
					}
					effCt := int(cc / 4)
					eff := int(ot)
					if eff == 0 && splitOutputTotal(effRes, effCt) > 0 {
						eff = splitOutputTotal(effRes, effCt)
					}
					if it == lastIn && int64(eff) == lastOut && int64(effRes) == lastRes && int64(effCt) == lastCt {
						continue
					}
					if time.Since(lastPush) < 200*time.Millisecond {
						continue
					}
					lastPush = time.Now()
					lastIn, lastOut, lastRes, lastCt = it, int64(eff), int64(effRes), int64(effCt)
					inForTracker := -1
					if it > 0 {
						inForTracker = int(it)
					}
					h.EntryTracker.UpdateTokensSplit(at.reqID, inForTracker, eff, effRes, effCt)
					h.broadcastTokensSplit(at.reqID, int(it), eff, effRes, effCt, firstContentMs.Load())
				}
			}
		}()

		processSSELine := func(line string) (int, int) {
			t := strings.TrimSpace(line)
			if !strings.HasPrefix(t, "data:") {
				return 0, 0
			}
			payload := strings.TrimSpace(t[5:])
			if payload == "" || payload == "[DONE]" {
				return 0, 0
			}
			pb := []byte(payload)
			if at.entryFormat == combo.EntryFormatAnthropic {
				if ain, aout, ok := parseAnthropicSSEUsage(pb); ok {
					if ain > 0 {
						inputTokens.Store(int64(ain))
					}
					if aout > 0 {
						outputTokens.Store(int64(aout))
					}
				}
			} else if in, out := util.ExtractTokens(pb); in > 0 || out > 0 {
				if in > 0 {
					inputTokens.Store(int64(in))
				}
				if out > 0 {
					outputTokens.Store(int64(out))
				}
			}
			if rt := util.ExtractReasoningTokens(pb); rt > 0 {
				upstreamReasoningTokens.Store(int64(rt))
			}
			if !reasoningEncrypted.Load() && sseHasEncryptedReasoning(pb) {
				reasoningEncrypted.Store(true)
			}
			ct, res := countContentSplit(pb, time.Now().UnixMilli(), &lastChatChunkMs)
			if ct > 0 || res > 0 {
				contentCharsTotal.Add(int64(ct))
				reasoningCharsTotal.Add(int64(res))
				if firstContentMs.Load() == 0 {
					firstContentMs.CompareAndSwap(0, time.Now().UnixMilli())
				}
			}
			if h.debugMode() && at.reqID != "" && at.entryFormat == combo.EntryFormatOpenAI {
				h.parseAndBroadcastChunk(at.reqID, line, sb)
			}
			return ct, res
		}

		buf := make([]byte, 32*1024)
		fw := flushWriter{w: w}
		var copyErr error
		var lastRefresh time.Time
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				_, _ = cw.Write(chunk)
				if _, werr := fw.Write(chunk); werr != nil {
					copyErr = werr
					break
				}
				if resp.StatusCode < 400 {
					var batchChars int
					lines, ferr := sb.Feed(chunk)
					if ferr != nil {
						h.logger.Warn("%s SSE line buffer warning: %v", decisionPrefix, ferr)
					}
					for _, line := range lines {
						ct, res := processSSELine(line)
						batchChars += ct + res
					}
					if inflightID != 0 {
						if !firstChunkDone {
							h.Inflight.SetFirstChunk(inflightID)
							firstChunkDone = true
						}
						if batchChars > 0 {
							h.Inflight.AddBytes(inflightID, batchChars)
						}
						if time.Since(lastSSEPush) > 1500*time.Millisecond {
							h.InflightUpdates.Signal()
							lastSSEPush = time.Now()
						}
					}
					if now := time.Now(); now.Sub(lastRefresh) >= time.Second {
						h.EntryTracker.Refresh(at.reqID)
						lastRefresh = now
					}
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					copyErr = rerr
				}
				if resp.StatusCode < 400 {
					if rem := sb.Remaining(); rem != "" {
						processSSELine(rem)
					}
				}
				break
			}
		}
		close(done)

		totalLatencyMs := ttftMs + time.Since(streamStart).Milliseconds()
		status := "success"
		errMsg := ""
		captured := cw.Bytes()
		if copyErr != nil {
			status = "error"
			errMsg = copyErr.Error()
			h.logger.Error("%s stream response copy failed: %v", decisionPrefix, copyErr)
		} else if resp.StatusCode >= 400 {
			status = "error"
			errMsg = clipStr(string(captured), 500)
		}
		if cw.Truncated() {
			captured = marshalTruncatedBody(captured, cw.Total())
		}
		finalRes := int(upstreamReasoningTokens.Load())
		if finalRes <= 0 {
			finalRes = applyReasoningSentinel(int(reasoningCharsTotal.Load()/4), reasoningCharsTotal.Load(), reasoningEncrypted.Load())
		}
		finalCt := int(contentCharsTotal.Load() / 4)
		finalOut := int(outputTokens.Load())
		if finalOut == 0 && splitOutputTotal(finalRes, finalCt) > 0 {
			finalOut = splitOutputTotal(finalRes, finalCt)
		}
		if finalOut > 0 && upstreamReasoningTokens.Load() > 0 && finalOut >= finalRes {
			finalCt = finalOut - finalRes
		}
		recordedTTFT := ttftMs
		if resp.StatusCode >= 400 {
			recordedTTFT = 0
		}
		h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, status, totalLatencyMs, recordedTTFT, int(inputTokens.Load()), finalOut, errMsg, reqBody, captured, resp.Header, resp.StatusCode, r.Header, upstreamURL, at.originalModel, at.sessionKey, decisionPrefix+" (stream)", "", finalRes, finalCt)
		return attemptResult{next: outcomeStop, written: true}
	}

	// 非流式：完整拷贝响应体，同时用有界 buffer 捕获 trace/usage 前段。
	// 不能用 LimitReader：上游 Content-Length 必须与实际写出字节一致。
	status := "success"
	errMsg := ""
	cw := newCappedBodyBuffer(maxCapturedBodyBytes)
	w.WriteHeader(resp.StatusCode)
	_, copyErr := io.Copy(io.MultiWriter(w, cw), resp.Body)
	totalLatencyMs := time.Since(startTime).Milliseconds()
	rawCaptured := cw.Bytes()
	inTok, outTok := 0, 0
	if copyErr != nil {
		status = "error"
		errMsg = copyErr.Error()
		h.logger.Error("%s non-stream response copy failed: %v", decisionPrefix, copyErr)
	} else if resp.StatusCode >= 400 {
		status = "error"
		errMsg = clipStr(string(rawCaptured), 500)
	} else {
		inTok, outTok = util.ExtractTokens(rawCaptured)
	}
	recordedBody := rawCaptured
	if cw.Truncated() {
		recordedBody = marshalTruncatedBody(rawCaptured, cw.Total())
	}
	h.recordUsage(at.reqID, sel.Provider.Name, at.upstreamModel, sel, status, totalLatencyMs, 0, inTok, outTok, errMsg, reqBody, recordedBody, resp.Header, resp.StatusCode, r.Header, upstreamURL, at.originalModel, at.sessionKey, decisionPrefix, "")
	return attemptResult{next: outcomeStop, written: true}
}

// cappedWriter 累积至多 max 字节（超出部分丢弃但保留总体数计数），
// 供钉选流式透传捕获 trace 记录使用。
type cappedWriter struct {
	buf   []byte
	max   int
	total int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	c.total += int64(len(p))
	room := c.max - len(c.buf)
	if room > 0 {
		if len(p) > room {
			c.buf = append(c.buf, p[:room]...)
		} else {
			c.buf = append(c.buf, p...)
		}
	}
	return len(p), nil
}

// flushWriter 每次 Write 后刷新底层 ResponseWriter（SSE 透传实时性）。
type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}
