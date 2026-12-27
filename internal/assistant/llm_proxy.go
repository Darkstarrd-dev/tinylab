package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/console"
)

// ChatProxyHandler is the narrow in-process proxy surface required to invoke
// any TinyLab-configured model (Provider / Combo / QuickSlot / FreeHub /
// LocalEngine). *proxy.Handler satisfies this structurally.
type ChatProxyHandler interface {
	ChatCompletions(w http.ResponseWriter, r *http.Request)
}

// ProxyLLMClient executes OpenAI-compatible streaming chat completions with
// tool-calling directly against TinyLab's in-process proxy.Handler.
type ProxyLLMClient struct {
	proxy              ChatProxyHandler
	source             string
	media              *MediaStore
	logger             *console.Logger
	watchdogMu         sync.RWMutex
	watchdog           StreamWatchdogConfig
	localModelResolver func(string) bool
}

// NewProxyLLMClient creates an in-process ProxyLLMClient. source defaults to
// "playground" so assistant model calls appear in Playground usage metrics.
func NewProxyLLMClient(proxy ChatProxyHandler, source string) *ProxyLLMClient {
	if strings.TrimSpace(source) == "" {
		source = "playground"
	}
	return &ProxyLLMClient{proxy: proxy, source: source}
}

// SetMediaStore 绑定用于多模态消息水合的 MediaStore 与可选告警日志器。
func (c *ProxyLLMClient) SetMediaStore(media *MediaStore, logger *console.Logger) {
	c.media = media
	c.logger = logger
}

// SetWatchdogConfig configures custom TTFT and inter-chunk idle timeouts for
// StreamChat (primarily useful in tests or tuned deployments).
func (c *ProxyLLMClient) SetWatchdogConfig(cfg StreamWatchdogConfig) {
	c.watchdogMu.Lock()
	c.watchdog = cfg
	c.watchdogMu.Unlock()
}

// SetLocalModelResolver registers an optional routing-aware callback that
// reports whether a requested model resolves to a local engine (used to relax
// the TTFT watchdog timeout). When nil, resolveTTFT falls back to prefix rules.
func (c *ProxyLLMClient) SetLocalModelResolver(fn func(model string) bool) {
	c.watchdogMu.Lock()
	c.localModelResolver = fn
	c.watchdogMu.Unlock()
}

func (c *ProxyLLMClient) watchdogSnapshot() (StreamWatchdogConfig, func(string) bool) {
	c.watchdogMu.RLock()
	cfg := c.watchdog
	resolver := c.localModelResolver
	c.watchdogMu.RUnlock()
	return cfg, resolver
}

// DefaultMaxHydratedImageBytes 限制单次发往代理的多轮历史图片原始字节总预算（16 MiB，
// base64 编码后约 21.3 MiB，低于 proxy 请求体 32 MiB 上限）。
const DefaultMaxHydratedImageBytes = 16 << 20

// buildWireMessages 使用默认 16 MiB 预算将内部 LLMMessage 序列化为 OpenAI 兼容消息数组。
func buildWireMessages(msgs []LLMMessage, media *MediaStore, warnFn func(string, ...any)) []any {
	return buildWireMessagesWithBudget(msgs, media, DefaultMaxHydratedImageBytes, warnFn)
}

// buildWireMessagesWithBudget 倒序优先水合最新轮次的图片附件为 image_url data URL 数组；
// 超出 maxBytes 预算的早期历史图片降级为纯文本占位 [Earlier image attachment: <name>]。
// 若历史媒体文件缺失/读取失败，跳过该损坏附件并记录轻量告警，确保对话不崩溃。
func buildWireMessagesWithBudget(msgs []LLMMessage, media *MediaStore, maxBytes int, warnFn func(string, ...any)) []any {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxHydratedImageBytes
	}
	// Wire-only read-only clearing of older large tool outputs (never mutates caller msgs).
	msgs = clearOldToolResults(msgs)
	type imgSlot struct {
		msgIdx int
		attIdx int
	}
	// 先倒序收集可水合的图片，确保最新轮次优先占用预算。
	hydrated := make(map[imgSlot]string)
	budgetUsed := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "user" || len(m.Attachments) == 0 {
			continue
		}
		for j := len(m.Attachments) - 1; j >= 0; j-- {
			att := m.Attachments[j]
			if media == nil {
				if warnFn != nil {
					warnFn("assistant llm: media store unavailable, skipping attachment %s", att.MediaID)
				}
				continue
			}
			// 若已知元数据尺寸已超出剩余预算，无需再读盘直接降级。
			if att.SizeBytes > 0 && budgetUsed+att.SizeBytes > maxBytes {
				continue
			}
			raw, err := media.LoadBytes(att.MediaID, att.MimeType)
			if err != nil {
				if warnFn != nil {
					warnFn("assistant llm: failed to load attachment %s (%s): %v", att.MediaID, att.MimeType, err)
				}
				continue
			}
			if budgetUsed+len(raw) > maxBytes {
				continue
			}
			budgetUsed += len(raw)
			hydrated[imgSlot{msgIdx: i, attIdx: j}] = "data:" + att.MimeType + ";base64," + base64.StdEncoding.EncodeToString(raw)
		}
	}

	out := make([]any, 0, len(msgs))
	for i, m := range msgs {
		if m.Role != "user" || len(m.Attachments) == 0 {
			out = append(out, m)
			continue
		}
		parts := make([]map[string]any, 0, len(m.Attachments)+1)
		if m.Content != "" {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": m.Content,
			})
		}
		for j, att := range m.Attachments {
			if dataURL, ok := hydrated[imgSlot{msgIdx: i, attIdx: j}]; ok {
				parts = append(parts, map[string]any{
					"type": "image_url",
					"image_url": map[string]any{
						"url": dataURL,
					},
				})
				continue
			}
			// 仅当媒体存在且因预算被降级时生成占位文本；缺失文件保持静默跳过（若整条消息无有效 part 则回退 [Image unavailable]）。
			if media != nil && media.Exists(att.MediaID, att.MimeType) {
				label := strings.TrimSpace(att.Name)
				if label == "" {
					label = "image"
				}
				parts = append(parts, map[string]any{
					"type": "text",
					"text": "[Earlier image attachment: " + label + "]",
				})
			}
		}
		if len(parts) == 0 {
			out = append(out, map[string]any{
				"role":    "user",
				"content": "[Image unavailable]",
			})
			continue
		}
		out = append(out, map[string]any{
			"role":    "user",
			"content": parts,
		})
	}
	return out
}

type streamRW struct {
	ctx        context.Context
	header     http.Header
	statusCode int
	mu         sync.Mutex
	body       bytes.Buffer
	chunks     chan []byte
	closeOnce  sync.Once
}

func newStreamRW(ctx context.Context) *streamRW {
	return &streamRW{
		ctx:    ctx,
		header: http.Header{},
		chunks: make(chan []byte, 64),
	}
}

func (w *streamRW) Header() http.Header { return w.header }

func (w *streamRW) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.statusCode == 0 {
		w.statusCode = code
	}
}

func (w *streamRW) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	w.body.Write(p)
	w.mu.Unlock()
	cp := append([]byte(nil), p...)
	select {
	case w.chunks <- cp:
	case <-w.ctx.Done():
	}
	return len(p), nil
}

func (w *streamRW) Flush() {}

func (w *streamRW) closeChunks() {
	w.closeOnce.Do(func() { close(w.chunks) })
}

func (w *streamRW) status() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.statusCode == 0 {
		return http.StatusOK
	}
	return w.statusCode
}

func (w *streamRW) rawBody() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.body.Bytes()...)
}

// StreamChat calls TinyLab's /v1/chat/completions in-process and streams text,
// reasoning, and tool_calls incrementally.
func (c *ProxyLLMClient) StreamChat(ctx context.Context, req LLMChatRequest, onDelta func(LLMStreamDelta)) (*LLMChatResponse, error) {
	if c.proxy == nil {
		return nil, fmt.Errorf("proxy handler is not wired")
	}
	if strings.TrimSpace(req.Model) == "" {
		return nil, fmt.Errorf("model is required")
	}

	var warnFn func(string, ...any)
	if c.logger != nil {
		warnFn = c.logger.Warn
	}
	payload := map[string]any{
		"model":    req.Model,
		"messages": buildWireMessages(req.Messages, c.media, warnFn),
		"stream":   true,
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
		payload["tool_choice"] = "auto"
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal chat request: %w", err)
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	httpReq, err := http.NewRequestWithContext(streamCtx, http.MethodPost, "http://tinylab.assistant/v1/chat/completions", bytes.NewReader(rawReq))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("X-TinyLab-Source", c.source)

	rw := newStreamRW(streamCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rw.closeChunks()
		c.proxy.ChatCompletions(rw, httpReq)
	}()

	acc := newStreamAccumulator(onDelta)
	var lineBuf strings.Builder
	sawSSE := false

	wdCfg, localResolver := c.watchdogSnapshot()
	ttftTimeout := wdCfg.resolveTTFT(req.Model, localResolver)
	idleTimeout := wdCfg.resolveStreamIdle()
	userWait := userWaitTrackerFromContext(ctx)
	gotFirstData := false

	idleTimer := time.NewTimer(ttftTimeout)
	defer idleTimer.Stop()

	var streamGuardErr error
streamDone:
	for {
		select {
		case chunk, ok := <-rw.chunks:
			if !ok {
				break streamDone
			}
			if streamCtx.Err() != nil {
				continue
			}

			lineBuf.Write(chunk)
			text := lineBuf.String()
			for {
				idx := strings.IndexByte(text, '\n')
				if idx < 0 {
					break
				}
				line := strings.TrimSpace(text[:idx])
				text = text[idx+1:]
				if strings.HasPrefix(line, "data:") {
					sawSSE = true
					data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
					if data == "" || data == "[DONE]" {
						continue
					}
					gotFirstData = true
					acc.feedSSEJSON([]byte(data))
					if acc.runawayErr != nil {
						streamGuardErr = acc.runawayErr
						streamCancel()
						break streamDone
					}
					if streamCtx.Err() != nil {
						break streamDone
					}
				}
			}
			lineBuf.Reset()
			lineBuf.WriteString(text)

			// SSE comment keep-alives (e.g. ": OPENROUTER PROCESSING") reset the
			// active timer without prematurely leaving the TTFT phase; only real
			// data lines transition to the inter-chunk idle timeout.
			if gotFirstData {
				resetTimer(idleTimer, idleTimeout)
			} else {
				resetTimer(idleTimer, ttftTimeout)
			}

		case <-idleTimer.C:
			if userWait != nil && userWait.IsWaiting() {
				nextWait := idleTimeout
				if !gotFirstData {
					nextWait = ttftTimeout
				}
				idleTimer.Reset(nextWait)
				continue
			}
			if !gotFirstData {
				streamGuardErr = fmt.Errorf("%w (%s)", ErrStreamTTFTTimeout, ttftTimeout)
			} else {
				streamGuardErr = fmt.Errorf("%w (%s)", ErrStreamIdleTimeout, idleTimeout)
			}
			streamCancel()
			break streamDone

		case <-streamCtx.Done():
			break streamDone
		}
	}
	// Ensure background ChatCompletions exits cleanly without leaking goroutines.
	streamCancel()
	<-done

	if streamGuardErr != nil {
		return nil, streamGuardErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Process any trailing line without newline.
	if rem := strings.TrimSpace(lineBuf.String()); strings.HasPrefix(rem, "data:") {
		sawSSE = true
		data := strings.TrimSpace(strings.TrimPrefix(rem, "data:"))
		if data != "" && data != "[DONE]" {
			acc.feedSSEJSON([]byte(data))
		}
	}
	if acc.runawayErr != nil {
		return nil, acc.runawayErr
	}

	status := rw.status()
	rawResp := rw.rawBody()
	if status >= 400 {
		return nil, fmt.Errorf("model %q returned HTTP %d: %s", req.Model, status, extractUpstreamErrorMessage(rawResp))
	}

	// Non-streaming JSON fallback if upstream ignored stream=true.
	if !sawSSE && len(bytes.TrimSpace(rawResp)) > 0 {
		if err := acc.feedNonStreamJSON(rawResp); err != nil {
			return nil, fmt.Errorf("parse model response: %w", err)
		}
		if acc.runawayErr != nil {
			return nil, acc.runawayErr
		}
	}

	out := acc.finalize()
	out.RequestID = rw.Header().Get("X-TinyLab-Request-Id")
	out.Provider = rw.Header().Get("X-TinyLab-Provider")
	out.KeyName = rw.Header().Get("X-TinyLab-Key")
	return out, nil
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// ---------------------------------------------------------------------------
// SSE / JSON Stream Accumulator (text + reasoning + <think> tags + tool_calls)
// ---------------------------------------------------------------------------

type partialToolCall struct {
	id      string
	typ     string
	name    string
	args    strings.Builder
	runaway *runawayDetector
}

type streamAccumulator struct {
	onDelta      func(LLMStreamDelta)
	content      strings.Builder
	reasoning    strings.Builder
	finishReason string
	tools        map[int]*partialToolCall
	nextToolIdx  int
	runawayErr   error

	// Inline <think>...</think> splitter state
	inThinkTag bool
	tagCarry   string
}

func newStreamAccumulator(onDelta func(LLMStreamDelta)) *streamAccumulator {
	return &streamAccumulator{
		onDelta: onDelta,
		tools:   make(map[int]*partialToolCall),
	}
}

func (a *streamAccumulator) emit(textDelta, thinkDelta string) {
	if textDelta != "" {
		a.content.WriteString(textDelta)
	}
	if thinkDelta != "" {
		a.reasoning.WriteString(thinkDelta)
	}
	if a.onDelta != nil && (textDelta != "" || thinkDelta != "") {
		a.onDelta(LLMStreamDelta{
			TextDelta:     textDelta,
			ThinkingDelta: thinkDelta,
		})
	}
}

// feedContent routes text through a streaming <think>...</think> state machine
// so models that emit reasoning inline inside content still surface cleanly.
func (a *streamAccumulator) feedContent(s string) {
	if s == "" {
		return
	}
	buf := a.tagCarry + s
	a.tagCarry = ""

	for len(buf) > 0 {
		if !a.inThinkTag {
			openIdx := strings.Index(buf, "<think>")
			if openIdx >= 0 {
				if openIdx > 0 {
					a.emit(buf[:openIdx], "")
				}
				buf = buf[openIdx+len("<think>"):]
				a.inThinkTag = true
				continue
			}
			// Keep any trailing prefix of "<think>" across chunk boundaries.
			carry := partialTagSuffix(buf, "<think>")
			if carry > 0 {
				emitPart := buf[:len(buf)-carry]
				if emitPart != "" {
					a.emit(emitPart, "")
				}
				a.tagCarry = buf[len(buf)-carry:]
				return
			}
			a.emit(buf, "")
			return
		}
		// Inside <think>
		closeIdx := strings.Index(buf, "</think>")
		if closeIdx >= 0 {
			if closeIdx > 0 {
				a.emit("", buf[:closeIdx])
			}
			buf = buf[closeIdx+len("</think>"):]
			a.inThinkTag = false
			continue
		}
		carry := partialTagSuffix(buf, "</think>")
		if carry > 0 {
			emitPart := buf[:len(buf)-carry]
			if emitPart != "" {
				a.emit("", emitPart)
			}
			a.tagCarry = buf[len(buf)-carry:]
			return
		}
		a.emit("", buf)
		return
	}
}

func partialTagSuffix(s, tag string) int {
	max := len(tag) - 1
	if len(s) < max {
		max = len(s)
	}
	for n := max; n >= 1; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

type sseChunkPayload struct {
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			Thinking         string `json:"thinking"`
			Thought          string `json:"thought"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		Message *nonStreamMessage `json:"message"`
	} `json:"choices"`
}

type nonStreamMessage struct {
	Content          json.RawMessage `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	Reasoning        string          `json:"reasoning"`
	Thinking         string          `json:"thinking"`
	ToolCalls        []LLMToolCall   `json:"tool_calls"`
}

func (a *streamAccumulator) feedSSEJSON(data []byte) {
	var chunk sseChunkPayload
	if err := json.Unmarshal(data, &chunk); err != nil {
		return
	}
	if len(chunk.Choices) == 0 {
		return
	}
	ch := chunk.Choices[0]
	if ch.FinishReason != "" {
		a.finishReason = ch.FinishReason
	}
	d := ch.Delta
	reason := d.ReasoningContent
	if reason == "" {
		reason = d.Reasoning
	}
	if reason == "" {
		reason = d.Thinking
	}
	if reason == "" {
		reason = d.Thought
	}
	if reason != "" {
		a.emit("", reason)
	}
	if d.Content != "" {
		a.feedContent(d.Content)
	}
	for _, tc := range d.ToolCalls {
		idx := a.nextToolIdx
		if tc.Index != nil {
			idx = *tc.Index
			if idx >= a.nextToolIdx {
				a.nextToolIdx = idx + 1
			}
		} else if tc.ID != "" || tc.Function.Name != "" {
			a.nextToolIdx++
		} else if a.nextToolIdx > 0 {
			idx = a.nextToolIdx - 1
		}
		pt, ok := a.tools[idx]
		if !ok {
			pt = &partialToolCall{typ: "function"}
			a.tools[idx] = pt
		}
		if tc.ID != "" {
			pt.id = tc.ID
		}
		if tc.Type != "" {
			pt.typ = tc.Type
		}
		if tc.Function.Name != "" {
			pt.name += tc.Function.Name
		}
		if tc.Function.Arguments != "" {
			a.appendToolArgs(pt, tc.Function.Arguments)
		}
	}
	// Some upstreams put full message on a single SSE chunk.
	if ch.Message != nil && len(ch.Message.ToolCalls) > 0 && len(a.tools) == 0 {
		for i, tc := range ch.Message.ToolCalls {
			pt := &partialToolCall{id: tc.ID, typ: tc.Type, name: tc.Function.Name}
			a.appendToolArgs(pt, tc.Function.Arguments)
			a.tools[i] = pt
		}
	}
}

func (a *streamAccumulator) feedNonStreamJSON(raw []byte) error {
	var resp struct {
		Choices []struct {
			FinishReason string           `json:"finish_reason"`
			Message      nonStreamMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}
	if len(resp.Choices) == 0 {
		return fmt.Errorf("empty choices")
	}
	ch := resp.Choices[0]
	a.finishReason = ch.FinishReason
	reason := ch.Message.ReasoningContent
	if reason == "" {
		reason = ch.Message.Reasoning
	}
	if reason == "" {
		reason = ch.Message.Thinking
	}
	if reason != "" {
		a.emit("", reason)
	}
	if text := decodeMessageContent(ch.Message.Content); text != "" {
		a.feedContent(text)
	}
	for i, tc := range ch.Message.ToolCalls {
		pt := &partialToolCall{id: tc.ID, typ: tc.Type, name: tc.Function.Name}
		a.appendToolArgs(pt, tc.Function.Arguments)
		a.tools[i] = pt
	}
	return nil
}

func (a *streamAccumulator) appendToolArgs(pt *partialToolCall, delta string) {
	if delta == "" {
		return
	}
	pt.args.WriteString(delta)
	if pt.runaway == nil {
		pt.runaway = newRunawayDetector()
	}
	if tripped, unit := pt.runaway.Feed(delta); tripped && a.runawayErr == nil {
		a.runawayErr = fmt.Errorf("%w (tool=%q, pattern=%q)", ErrRunawayToolArgs, strings.TrimSpace(pt.name), truncateRunawayUnit(unit, 40))
	}
}

func (a *streamAccumulator) finalize() *LLMChatResponse {
	if a.tagCarry != "" {
		if a.inThinkTag {
			a.emit("", a.tagCarry)
		} else {
			a.emit(a.tagCarry, "")
		}
		a.tagCarry = ""
	}
	indices := make([]int, 0, len(a.tools))
	for idx := range a.tools {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	calls := make([]LLMToolCall, 0, len(indices))
	for pos, idx := range indices {
		pt := a.tools[idx]
		if strings.TrimSpace(pt.name) == "" {
			continue
		}
		id := pt.id
		if id == "" {
			id = fmt.Sprintf("call_%d_%s", pos+1, newRandomID("tc"))
		}
		typ := pt.typ
		if typ == "" {
			typ = "function"
		}
		args := strings.TrimSpace(pt.args.String())
		if args == "" {
			args = "{}"
		}
		calls = append(calls, LLMToolCall{
			ID:   id,
			Type: typ,
			Function: LLMFunctionCall{
				Name:      strings.TrimSpace(pt.name),
				Arguments: args,
			},
		})
	}
	return &LLMChatResponse{
		Content:      a.content.String(),
		Reasoning:    a.reasoning.String(),
		ToolCalls:    calls,
		FinishReason: a.finishReason,
	}
}

func decodeMessageContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "" || p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

func extractUpstreamErrorMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "empty error response"
	}
	var parsed struct {
		Error any `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Error != nil {
		switch e := parsed.Error.(type) {
		case string:
			if strings.TrimSpace(e) != "" {
				return strings.TrimSpace(e)
			}
		case map[string]any:
			if msg, ok := e["message"].(string); ok && strings.TrimSpace(msg) != "" {
				return strings.TrimSpace(msg)
			}
		}
	}
	if len(trimmed) > 300 {
		return trimmed[:300] + "..."
	}
	return trimmed
}
