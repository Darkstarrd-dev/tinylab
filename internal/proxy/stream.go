package proxy

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/sse"
	"github.com/tinylab/tinylab/internal/util"
)

// streamDoneGrace is how long streamResponse keeps reading an OpenAI-format
// stream after relaying data: [DONE] before force-closing the upstream body.
// [DONE] is the protocol's terminal marker, but some gateways keep the socket
// open afterwards; waiting for that EOF used to stall recordUsage (and the
// request-done broadcast that freezes the UI's GT/SPD columns) for minutes
// after the client had already seen the reply finish. The grace still lets a
// nonstandard trailing usage chunk land; an upstream that closes promptly
// hits EOF first and never waits.
const streamDoneGrace = 500 * time.Millisecond

// setUpstreamIdentityHeaders advertises which provider/key served the request
// plus the internal request ID, so clients can correlate a response with its
// usage/monitor entry. The Playground reads all three: provider/key for the
// pane header and the request ID to bind a response bubble to its entry.
// X-TinyLab-Trace-Id 是同一 reqID 的 Harness 别名（TraceCache/Trace 记录
// 以 reqID 为主键），供 MCP/REST 客户端免轮询直接关联 trace。
func setUpstreamIdentityHeaders(w http.ResponseWriter, sel *rotation.SelectedKey, reqID string) {
	if sel != nil {
		w.Header().Set("X-TinyLab-Provider", sel.Provider.Name)
		w.Header().Set("X-TinyLab-Key", sel.KeyName)
	}
	if reqID != "" {
		w.Header().Set("X-TinyLab-Request-Id", reqID)
		w.Header().Set("X-TinyLab-Trace-Id", reqID)
	}
}

func (h *Handler) streamResponse(w http.ResponseWriter, resp *http.Response, model string, sel *rotation.SelectedKey, latencyMs int64, reqBody []byte, normalize bool, reqID string, reqHeaders http.Header, upstreamURL string, entryFormat combo.EntryFormat, originalModel, sessionKey string) {
	// 统一收口 resp.Body.Close()，确保主 goroutine defer 与 post-[DONE] 定时器并发安全且至多关闭一次。
	var bodyCloseOnce sync.Once
	closeBody := func() {
		bodyCloseOnce.Do(func() {
			_ = resp.Body.Close()
		})
	}
	var doneClosed atomic.Bool
	var doneCloseMu sync.Mutex
	var doneTimer *time.Timer
	var doneStopped bool
	defer func() {
		doneCloseMu.Lock()
		doneStopped = true
		t := doneTimer
		doneTimer = nil
		doneCloseMu.Unlock()
		if t != nil {
			t.Stop()
		}
		closeBody()
	}()

	streamStart := time.Now()
	isGeminiCompat := sel != nil && sel.Provider.IsGeminiOpenAICompat()
	var inflightID int64
	if sel != nil {
		inflightID = h.Inflight.Register(sel.Provider.ID, sel.Key.ID)
		defer h.Inflight.Unregister(inflightID)
	}
	var lastSSEPush time.Time
	firstChunkDone := false

	flusher, ok := w.(http.Flusher)
	if !ok {
		h.logger.Error("streaming not supported by response writer")
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	setUpstreamIdentityHeaders(w, sel, reqID)
	w.WriteHeader(http.StatusOK)

	// Streaming responses must not be force-terminated by the HTTP server's
	// WriteTimeout. Clear the per-connection write deadline so a long SSE
	// stream (or a long gap between chunks) survives; the downstream request
	// context still cancels the stream if the client disconnects.
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}

	buf := make([]byte, 32*1024)
	totalOutput := 0
	sb := sse.NewSSELineBuffer(0, 0)
	// F-06: bounded diagnostic capture of the SSE body. Token/usage/signature
	// extraction below is incremental per line and unaffected by the cap; only
	// the end-of-stream payload retained in the usage ring is capped.
	sseBuf := newCappedBodyBuffer(maxCapturedBodyBytes)
	var lastEntryRefresh time.Time
	var metrics streamMetrics
	// 启动 250ms 后台进度广播，并在函数退出（含异常早返）时幂等停表等待。
	metrics.startBroadcaster(h, reqID)
	defer metrics.stop()

	var clientDisconnected bool
	// streamAborted records a controlled abort caused by an over-budget SSE
	// line (F-14): the upstream is emitting garbage beyond the line/buffer
	// cap, so the stream is closed and usage is recorded with an error.
	var streamAborted bool
	// streamIdleTimeoutErr records an F-02 idle-timeout abort: the upstream
	// went byte-silent past the configured window, so the watchdog canceled
	// the read. Distinct from a clean EOF — the attempt is recorded as an
	// error instead of a truncated "success".
	var streamIdleTimeoutErr error
	// upstreamReadErr 记录非 EOF、非空闲超时且非主动关闭 [DONE] 后的上游读错误。
	var upstreamReadErr error
	// Terminal-marker tracking: some upstreams (notably opencode.ai's
	// /v1/chat/completions) stream content but never emit the standard
	// finish_reason chunk or data: [DONE] sentinel - the connection just
	// closes after an empty usage chunk. Chat clients block forever on that,
	// so we synthesize the missing terminator at stream end (see below).
	var streamSawDone bool
	var streamSawFinish bool
	// armDoneClose force-closes the upstream body streamDoneGrace after the
	// OpenAI terminal marker was relayed: [DONE] ends the stream by protocol,
	// but some gateways keep the socket open afterwards. Without the close,
	// recordUsage (and the request-done broadcast that freezes the UI's
	// GT/speed columns) waited for upstream EOF — minutes on such gateways.
	// The grace still lets a nonstandard trailing usage chunk land; an
	// upstream that closes promptly hits EOF first and never waits.
	var doneCloseOnce sync.Once
	armDoneClose := func() {
		doneCloseOnce.Do(func() {
			doneCloseMu.Lock()
			if doneStopped {
				doneCloseMu.Unlock()
				return
			}
			doneTimer = time.AfterFunc(streamDoneGrace, func() {
				doneCloseMu.Lock()
				if doneStopped {
					doneCloseMu.Unlock()
					return
				}
				// 主动关流前先在锁内原子置标记，再解锁执行 Close 避免持锁阻塞。
				doneClosed.Store(true)
				doneCloseMu.Unlock()
				closeBody()
			})
			doneCloseMu.Unlock()
		})
	}
	noteChunk := func(payload string) {
		if payload == "[DONE]" {
			streamSawDone = true
			armDoneClose()
		} else if strings.Contains(payload, `"finish_reason":"`) {
			// A quoted string value means a real terminal reason
			// ("stop"|"length"|"content_filter"|"tool_calls"); the common
			// "finish_reason":null in mid-stream chunks must NOT count.
			streamSawFinish = true
		}
	}
	var respID string
	extractStringField := func(s, field string) string {
		i := strings.Index(s, field)
		if i < 0 {
			return ""
		}
		rest := s[i+len(field):]
		j := strings.IndexByte(rest, '"')
		if j <= 0 {
			return ""
		}
		return rest[:j]
	}
	// patchOpenAIChunk backfills "id":"" / "model":"" on opencode.ai chat
	// chunks with the real response id and model, so strict clients that
	// drop empty-id chunks still receive content and the finish signals.
	patchOpenAIChunk := func(line, payload string) string {
		if respID == "" {
			if v := extractStringField(payload, `"id":"`); v != "" && v != "null" {
				respID = v
			}
		}
		changed := false
		if respID != "" && strings.Contains(payload, `"id":""`) {
			payload = strings.Replace(payload, `"id":""`, `"id":"`+respID+`"`, 1)
			changed = true
		}
		if strings.Contains(payload, `"model":""`) {
			payload = strings.Replace(payload, `"model":""`, `"model":"`+model+`"`, 1)
			changed = true
		}
		if !changed {
			return line
		}
		return "data: " + payload
	}
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			_, _ = sseBuf.Write(buf[:n])
			var contentChars int
			var reasoningChars int
			if normalize {
				lines, ferr := sb.Feed(buf[:n])
				if ferr != nil {
					h.logger.Error("SSE stream aborted: %v", ferr)
					streamAborted = true
					break
				}
				nowMs := time.Now().UnixMilli()
				for _, line := range lines {
					out := sse.NormalizeSSEChunk(line)
					if _, werr := w.Write([]byte(out + "\n")); werr != nil {
						h.logger.Debug("client disconnected during SSE stream: %v", werr)
						clientDisconnected = true
						break
					}
					totalOutput += len(out) + 1
					if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "data:") {
						payload := strings.TrimSpace(trimmed[5:])
						noteChunk(payload)
						if payload != "[DONE]" {
							ct, res := metrics.extractSSEPayload([]byte(payload), entryFormat, isGeminiCompat, h.sigCache, nowMs, true)
							contentChars += ct
							reasoningChars += res
						}
					}
					if h.debugMode() && reqID != "" && entryFormat == combo.EntryFormatOpenAI {
						h.parseAndBroadcastChunk(reqID, line)
					}
				}
			} else {
				// OpenAI chat chunks are patched per line so empty "id"/"model"
				// fields (opencode.ai emits them as "") get backfilled with the
				// real response id — strict clients drop empty-id chunks, which
				// would silently erase both content and the terminal signals.
				// All other entry formats keep the raw byte-forward path so
				// their SSE fabric is untouched.
				rawForward := entryFormat != combo.EntryFormatOpenAI
				if rawForward {
					if _, err := w.Write(buf[:n]); err != nil {
						h.logger.Debug("client disconnected during SSE stream: %v", err)
						clientDisconnected = true
						break
					}
				}
				lines, ferr := sb.Feed(buf[:n])
				if ferr != nil {
					h.logger.Error("SSE stream aborted: %v", ferr)
					streamAborted = true
					break
				}
				nowMs := time.Now().UnixMilli()
				for _, line := range lines {
					orig := line
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "data:") {
						payload := strings.TrimSpace(line[5:])
						noteChunk(payload)
						if !rawForward {
							out := line
							if payload != "[DONE]" {
								out = patchOpenAIChunk(line, payload)
							}
							if _, werr := w.Write([]byte(out + "\n")); werr != nil {
								h.logger.Debug("client disconnected during SSE stream: %v", werr)
								clientDisconnected = true
								break
							}
							if payload == "[DONE]" {
								continue
							}
						} else if payload == "[DONE]" {
							continue
						}
						ct, res := metrics.extractSSEPayload([]byte(payload), entryFormat, isGeminiCompat, h.sigCache, nowMs, true)
						contentChars += ct
						// RES 分项独立累加，保持 Recent RES/CT 列分离。
						reasoningChars += res
					} else if !rawForward {
						// Preserve non-data SSE fields (event:..., : comments,
						// blank separators) byte-for-byte.
						if _, werr := w.Write([]byte(orig + "\n")); werr != nil {
							h.logger.Debug("client disconnected during SSE stream: %v", werr)
							clientDisconnected = true
							break
						}
					}
					if h.debugMode() && reqID != "" && entryFormat == combo.EntryFormatOpenAI {
						h.parseAndBroadcastChunk(reqID, line)
					}
				}
			}
			flusher.Flush()
			if inflightID != 0 {
				if !firstChunkDone {
					h.Inflight.SetFirstChunk(inflightID)
					firstChunkDone = true
				}
				if totalChars := contentChars + reasoningChars; totalChars > 0 {
					h.Inflight.AddBytes(inflightID, totalChars)
				}
				if time.Since(lastSSEPush) > 1500*time.Millisecond {
					h.InflightUpdates.Signal()
					lastSSEPush = time.Now()
				}
			}
			if now := time.Now(); now.Sub(lastEntryRefresh) >= time.Second {
				h.EntryTracker.Refresh(reqID)
				lastEntryRefresh = now
			}
		}
		if clientDisconnected {
			break
		}
		if err != nil {
			var ite *StreamIdleTimeoutError
			if errors.As(err, &ite) {
				streamIdleTimeoutErr = ite
				provName := ""
				if sel != nil {
					provName = sel.Provider.Name
				}
				h.logger.Warn("[%s] %s/%s: %v → 中止流并记录错误", reqID, provName, model, ite)
			} else if err != io.EOF && !doneClosed.Load() {
				upstreamReadErr = err
				provName := ""
				if sel != nil {
					provName = sel.Provider.Name
				}
				h.logger.Warn("[%s] %s/%s: 上游流中断: %v → 不合成终态并记录错误", reqID, provName, model, err)
			}
			remaining := sb.Remaining()
			if remaining != "" {
				if normalize {
					// normalize 路径未在循环中原样写出过整块，需要在这里写出规范化后的 remaining
					out := sse.NormalizeSSEChunk(remaining)
					if _, werr := w.Write([]byte(out + "\n")); werr != nil {
						h.logger.Debug("client disconnected during SSE stream: %v", werr)
						clientDisconnected = true
						break
					} else {
						totalOutput += len(out) + 1
						remaining = out
					}
				} else if entryFormat == combo.EntryFormatOpenAI {
					// Patched per-line path: this trailing partial line was NOT
					// written yet — flush it (with id/model backfill).
					out := remaining
					if tr := strings.TrimSpace(remaining); strings.HasPrefix(tr, "data:") {
						pl := strings.TrimSpace(tr[5:])
						out = patchOpenAIChunk(remaining, pl)
					}
					if _, werr := w.Write([]byte(out + "\n")); werr != nil {
						h.logger.Debug("client disconnected during SSE stream: %v", werr)
						clientDisconnected = true
						break
					}
					flusher.Flush()
				} else {
					// 非 normalize / non-OpenAI 路径：remaining 已经在循环中通过
					// w.Write(buf[:n]) 原样发出，不应重复写出。仅提取 token 计入
					// totalOutput/usage。
				}
				// 统一提取 token（两个路径都需要）
				line := strings.TrimSpace(remaining)
				if strings.HasPrefix(line, "data:") {
					payload := strings.TrimSpace(line[5:])
					noteChunk(payload)
					if payload != "[DONE]" {
						metrics.extractSSEPayload([]byte(payload), entryFormat, isGeminiCompat, h.sigCache, time.Now().UnixMilli(), true)
					}
				}
				if h.debugMode() && reqID != "" && entryFormat == combo.EntryFormatOpenAI {
					h.parseAndBroadcastChunk(reqID, line)
				}
			}
			break
		}
	}

	// opencode.ai's /v1/chat/completions (OpenCode Go / Zen) streams real
	// content deltas but never emits the standard terminal markers — no
	// finish_reason chunk, no "data: [DONE]" — the connection just closes
	// after an empty usage / "cost" chunk. OpenAI-spec chat clients (OMP,
	// desktop apps, AI SDK) block forever waiting for that terminator, so a
	// stream that looks "responsive" never finishes. Synthesize the missing
	// terminal here; it is harmless when the upstream did send one (we only
	// fill the gap: no finish chunk if a finish_reason was seen, no [DONE]
	// if one already flowed).
	if !streamAborted && !clientDisconnected && streamIdleTimeoutErr == nil && upstreamReadErr == nil && sel != nil && entryFormat == combo.EntryFormatOpenAI && !streamSawDone {
		var synth strings.Builder
		synth.WriteString(`data: {"id":`)
		synth.WriteString(strconv.Quote(respID))
		synth.WriteString(`,"object":"chat.completion.chunk","created":`)
		synth.WriteString(strconv.FormatInt(time.Now().Unix(), 10))
		synth.WriteString(`,"model":`)
		synth.WriteString(strconv.Quote(model))
		synth.WriteString(`,"choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}]}`)
		if !streamSawFinish {
			// Beware: SSE requires a blank line after each event (the upstream
			// nonstandard stream may otherwise coalesce the synthetic finish
			// chunk and [DONE] into one frame, which strict clients parse as a
			// single malformed event and reject).
			if _, werr := w.Write([]byte(synth.String() + "\n\n")); werr != nil {
				h.logger.Debug("client disconnected during SSE finish synthesis: %v", werr)
			}
		}
		if _, werr := w.Write([]byte("data: [DONE]\n\n")); werr == nil {
			flusher.Flush()
		}
	}

	if sel == nil {
		h.logger.Warn("stream response with nil selector, skipping usage recording")
		return
	}
	metrics.stop()
	inTok, outTok, finalRes, finalCt := metrics.finalize()
	totalLatencyMs := latencyMs + time.Since(streamStart).Milliseconds()
	h.logger.Info("\U0001f4ca [stream] %s | in=%d | out=%d | conn=%s", sel.Provider.Name, inTok, outTok, sel.KeyName)
	dspModel := resolveDisplayModel(sel.Provider.Name, model, originalModel, h.aliases)
	h.logger.Info("\U0001f300 [STREAM] %s | %s | %dms | %d", sel.Provider.Name, dspModel, totalLatencyMs, resp.StatusCode)
	sseBody := sseBuf.Bytes()
	if sseBuf.Truncated() {
		sseBody = marshalTruncatedBody(sseBody, sseBuf.Total())
	}
	status := "success"
	errMsg := ""
	streamDecision := "success"
	if streamAborted {
		status = "error"
		errMsg = "SSE stream exceeded line buffer budget"
		streamDecision = "line buffer exceeded"
	} else if clientDisconnected {
		status = "error"
		errMsg = "client disconnected"
		streamDecision = "client disconnected"
	} else if streamIdleTimeoutErr != nil {
		status = "error"
		errMsg = streamIdleTimeoutErr.Error()
		streamDecision = "stream idle timeout"
	} else if upstreamReadErr != nil {
		status = "error"
		errMsg = upstreamReadErr.Error()
		streamDecision = "upstream stream interrupted"
	}
	h.recordUsage(reqID, model, sel, status, totalLatencyMs, latencyMs, inTok, outTok, errMsg, reqBody, sseBody, resp.Header, resp.StatusCode, reqHeaders, upstreamURL, originalModel, sessionKey, streamDecision, "", finalRes, finalCt)
}

// budget caps a non-streaming upstream response buffered for
// pass-through. Unlike the old io.LimitReader (which silently truncated), an
// over-budget response is refused with a controlled 502 error before any
// header is committed, so the client never receives a corrupt partial body.
// The usage/trace capture copy contains the complete response; the client
// transport budget remains separate (F-14).
const maxPassThroughBodyBytes = 256 << 20

func (h *Handler) passThroughResponse(w http.ResponseWriter, resp *http.Response, model string, sel *rotation.SelectedKey, latencyMs int64, reqBody []byte, reqID string, reqHeaders http.Header, upstreamURL string, originalModel, sessionKey string) {
	// P0-05 tiered budget: image/* streams via io.Copy (zero buffer), text/* 32MiB,
	// application/json keeps 256MiB (compat with TestPassThrough_LargeBodyStreamsFully 64MiB), other 16MiB.
	ct := resp.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "image/") {
		defer resp.Body.Close()
		w.Header().Set("Content-Type", ct)
		setUpstreamIdentityHeaders(w, sel, reqID)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		if sel != nil {
			h.recordUsage(reqID, model, sel, "success", latencyMs, 0, 0, 0, "", reqBody, nil, resp.Header, resp.StatusCode, reqHeaders, upstreamURL, originalModel, sessionKey, "success", "")
		}
		return
	}
	var budget int64
	if strings.HasPrefix(ct, "text/") {
		budget = 32 << 20
	} else if strings.Contains(ct, "application/json") {
		budget = maxPassThroughBodyBytes
	} else {
		budget = 16 << 20
	}
	// Respect a smaller configured limit if set.
	if h.maxPassThroughBody > 0 && h.maxPassThroughBody < budget {
		budget = h.maxPassThroughBody
	}
	defer resp.Body.Close()

	// Read the FULL upstream body with an explicit budget, and only commit
	// the upstream status AFTER the read succeeds: an over-budget or failed
	// read must surface as a controlled error instead of an empty/truncated
	// response body. The old io.LimitReader silently truncated large bodies;
	// the client-facing budget errors out instead (F-14).
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, budget+1))
	if err != nil {
		h.logger.Error("failed to read upstream response: %v", err)
		if sel != nil {
			h.recordUsage(reqID, model, sel, "error", latencyMs, 0, 0, 0, err.Error(), reqBody, nil, nil, 0, reqHeaders, upstreamURL, originalModel, sessionKey, "network error", "")
		}
		writeError(w, http.StatusBadGateway, "failed to read upstream response")
		return
	}
	if int64(len(bodyBytes)) > budget {
		h.logger.Error("upstream response exceeds %d bytes, refusing pass-through", budget)
		if sel != nil {
			h.recordUsage(reqID, model, sel, "error", latencyMs, 0, 0, 0, "upstream response exceeds maximum size", reqBody, nil, nil, 0, reqHeaders, upstreamURL, originalModel, sessionKey, "response too large", "")
		}
		writeError(w, http.StatusBadGateway, "upstream response exceeds maximum size")
		return
	}

	if ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	setUpstreamIdentityHeaders(w, sel, reqID)
	w.WriteHeader(resp.StatusCode)

	_, werr := w.Write(bodyBytes)

	inputTokens, outputTokens := util.ExtractTokens(bodyBytes)
	if sel == nil {
		h.logger.Warn("pass-through response with nil selector, skipping usage recording")
		return
	}
	status := "success"
	errMsg := ""
	if werr != nil {
		status = "error"
		errMsg = "client disconnected: " + werr.Error()
		h.logger.Warn("client disconnected during pass-through: %v", werr)
	}
	respBodyForEntry := bodyBytes
	h.logger.Info("\U0001f4ca [response] %s | in=%d | out=%d | conn=%s", sel.Provider.Name, inputTokens, outputTokens, sel.KeyName)
	h.logger.Info("\U0001f300 [RESPONSE] %s | %s | %dms | %d", sel.Provider.Name, resolveDisplayModel(sel.Provider.Name, model, originalModel, h.aliases), latencyMs, resp.StatusCode)
	ptDecision := "success"
	if status == "error" {
		ptDecision = "client disconnected"
	}
	h.recordUsage(reqID, model, sel, status, latencyMs, 0, inputTokens, outputTokens, errMsg, reqBody, respBodyForEntry, resp.Header, resp.StatusCode, reqHeaders, upstreamURL, originalModel, sessionKey, ptDecision, "")
}
