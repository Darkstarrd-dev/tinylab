package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// #1 Lightweight repair: parseToolArgs & exact tool name normalization
// ---------------------------------------------------------------------------

func TestParseToolArgsRepairAndReject(t *testing.T) {
	// 1. Valid JSON, empty, and null.
	for _, tc := range []struct {
		name string
		raw  string
		want int
	}{
		{"empty", "", 0},
		{"whitespace", "   \n\t ", 0},
		{"null", "null", 0},
		{"normal", `{"path":"README.md","limit":10}`, 2},
		{"markdown_json_fence", "```json\n{\"path\":\"main.go\"}\n```", 1},
		{"markdown_plain_fence", "```\n{\"a\": 1, \"b\": [1, 2,]}\n```", 2},
		{"trailing_comma_nested", `{"msg": "keep, }, ], intact", "arr": [1, 2, ], "obj": {"x": "a,\"b\",", },}`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseToolArgs(tc.raw)
			if err != nil {
				t.Fatalf("parseToolArgs(%q) unexpected error: %v", tc.raw, err)
			}
			if len(got) != tc.want {
				t.Fatalf("len(got) = %d, want %d (got=%v)", len(got), tc.want, got)
			}
			if tc.name == "trailing_comma_nested" {
				if got["msg"] != "keep, }, ], intact" {
					t.Errorf("string literal was corrupted: %q", got["msg"])
				}
				obj, _ := got["obj"].(map[string]any)
				if obj["x"] != `a,"b",` {
					t.Errorf("escaped string literal was corrupted: %q", obj["x"])
				}
			}
		})
	}

	// 2. Unrepairable or non-object payloads must return an error (never silent {}).
	for _, bad := range []string{
		`{broken json`,
		`[1, 2, 3]`,
		`"just a string"`,
		`12345`,
		"```json\nnot valid\n```",
	} {
		if got, err := parseToolArgs(bad); err == nil {
			t.Errorf("parseToolArgs(%q) = %v, want error", bad, got)
		}
	}

	// 3. Exact case/'-'/'_' normalization: unique match succeeds, fuzzy/ambiguous rejected.
	cands := []string{"local_read", "combo_create", "provider_delete"}
	if got, ok := resolveNormalizedToolName("Local-Read", cands); !ok || got != "local_read" {
		t.Errorf("resolveNormalizedToolName(Local-Read) = (%q, %v), want (local_read, true)", got, ok)
	}
	if got, ok := resolveNormalizedToolName("COMBO_CREATE", cands); !ok || got != "combo_create" {
		t.Errorf("resolveNormalizedToolName(COMBO_CREATE) = (%q, %v), want (combo_create, true)", got, ok)
	}
	// Fuzzy match must NEVER succeed.
	if got, ok := resolveNormalizedToolName("local_rea", cands); ok {
		t.Errorf("fuzzy match must fail, got (%q, true)", got)
	}
	// Ambiguous candidates must fail closed.
	if got, ok := resolveNormalizedToolName("Foo_Bar", []string{"foo_bar", "foo-bar"}); ok {
		t.Errorf("ambiguous normalization must fail, got (%q, true)", got)
	}

	// 4. Engine.Run: invalid JSON args returns INVALID_TOOL_ARGS without executing tool or approval.
	fb := &fakeHarnessBackend{}
	reg := NewRegistry()
	reg.RegisterToolProvider(NewHarnessToolProvider(fb))
	llm := &scriptedLLM{
		steps: []*LLMChatResponse{
			{
				ToolCalls: []LLMToolCall{{
					ID:   "bad1",
					Type: "function",
					Function: LLMFunctionCall{
						Name:      "provider_delete",
						Arguments: `{"id": broken`,
					},
				}},
			},
			{Content: "I will fix the arguments."},
		},
	}
	eng := NewEngine(EngineOptions{Registry: reg, LLM: llm})
	sawApproval := false
	summary, err := eng.Run(context.Background(), RunRequest{
		Model:   "test/model",
		Message: "delete",
	}, func(ev Event) {
		if ev.Type == EventApprovalRequired {
			sawApproval = true
		}
	})
	if err != nil {
		t.Fatalf("Engine.Run error: %v", err)
	}
	if sawApproval {
		t.Fatal("invalid JSON arguments must not trigger approval")
	}
	if fb.lastTool != "" {
		t.Fatalf("invalid JSON arguments must not execute tool; lastTool=%q", fb.lastTool)
	}
	sess, ok := eng.Sessions().Get(summary.SessionID)
	if !ok {
		t.Fatal("session missing")
	}
	foundInvalidErr := false
	for _, m := range sess.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, `"INVALID_TOOL_ARGS"`) && strings.Contains(m.Content, `"retryable":true`) {
			foundInvalidErr = true
		}
	}
	if !foundInvalidErr {
		t.Fatalf("expected INVALID_TOOL_ARGS (retryable:true) in tool history, messages=%+v", sess.Messages)
	}

	// 5. Normalized write/destructive tool name MUST still go through PolicyEngine -> ApprovalBroker -> BeforeToolCall.
	fb2 := &fakeHarnessBackend{}
	reg2 := NewRegistry()
	reg2.RegisterToolProvider(NewHarnessToolProvider(fb2))
	hook := &recordingHook{}
	llm2 := &scriptedLLM{
		steps: []*LLMChatResponse{
			{
				ToolCalls: []LLMToolCall{{
					ID:   "norm1",
					Type: "function",
					Function: LLMFunctionCall{
						Name:      "Provider-Delete",
						Arguments: "```json\n{\"id\":\"p1\",}\n```",
					},
				}},
			},
			{Content: "Canceled after rejection."},
		},
	}
	eng2 := NewEngine(EngineOptions{Registry: reg2, LLM: llm2, Hooks: []Hook{hook}})
	sawNormApproval := false
	_, err = eng2.Run(context.Background(), RunRequest{
		Model:   "test/model",
		Message: "delete p1",
	}, func(ev Event) {
		if ev.Type == EventApprovalRequired {
			sawNormApproval = true
			if ev.Data["name"] != "provider_delete" || ev.Data["risk"] != string(RiskDestructive) {
				t.Errorf("unexpected approval payload: %+v", ev.Data)
			}
			aprID, _ := ev.Data["approvalId"].(string)
			go func() {
				_ = eng2.ResolveApproval(ev.RunID, aprID, false, "denied")
			}()
		}
	})
	if err != nil {
		t.Fatalf("Engine.Run normalized error: %v", err)
	}
	if !sawNormApproval {
		t.Fatal("normalized destructive tool bypassed approval gate!")
	}
	if fb2.lastTool != "" {
		t.Fatalf("rejected normalized tool must not execute, got %q", fb2.lastTool)
	}
}

// ---------------------------------------------------------------------------
// #2 repeatcall: consecutive identical tool call circuit breaker
// ---------------------------------------------------------------------------

type volatileToolProvider struct {
	id      string
	counter atomic.Int64
	varyOut atomic.Bool
}

func (p *volatileToolProvider) ID() string { return p.id }
func (p *volatileToolProvider) Tools(context.Context) []ToolSpec {
	return []ToolSpec{{
		Name:       "check_status",
		Domain:     "diag",
		Risk:       RiskRead,
		ReadOnly:   true,
		CoreDirect: true,
	}}
}
func (p *volatileToolProvider) Execute(_ context.Context, _ string, args map[string]any) ToolResult {
	n := p.counter.Add(1)
	status := "unchanged"
	if p.varyOut.Load() {
		status = fmt.Sprintf("state-%d", n)
	}
	return ToolResult{
		OK: true,
		Data: map[string]any{
			"status":     status,
			"target":     args["target"],
			"durationMs": n * 17,
			"wallTimeMs": n * 23,
			"timestamp":  time.Now().UnixNano(),
			"finishedAt": time.Now().Format(time.RFC3339Nano),
			"requestId":  fmt.Sprintf("req-%d", n),
		},
	}
}

func TestRepeatCallGuardBreaksLoop(t *testing.T) {
	// Unit check: different args or different results reset counter.
	g := newRepeatCallGuard(5)
	for i := 0; i < 4; i++ {
		tripped, cnt := g.Record("t", map[string]any{"a": 1}, ToolResult{
			OK:   true,
			Data: map[string]any{"v": "same", "durationMs": i * 10, "wallTimeMs": i * 20},
		})
		if tripped || cnt != i+1 {
			t.Fatalf("iter %d: tripped=%v cnt=%d", i, tripped, cnt)
		}
	}
	// Break streak with different result.
	if tripped, cnt := g.Record("t", map[string]any{"a": 1}, ToolResult{
		OK:   true,
		Data: map[string]any{"v": "different"},
	}); tripped || cnt != 1 {
		t.Fatalf("expected streak reset on different result, got tripped=%v cnt=%d", tripped, cnt)
	}

	// Engine.Run integration: 5 identical calls with varying volatile timing fields trip circuit breaker.
	prov := &volatileToolProvider{id: "diag"}
	reg := NewRegistry()
	reg.RegisterToolProvider(prov)

	steps := make([]*LLMChatResponse, 0, 8)
	for i := 0; i < 8; i++ {
		steps = append(steps, &LLMChatResponse{
			ToolCalls: []LLMToolCall{{
				ID:   fmt.Sprintf("c%d", i+1),
				Type: "function",
				Function: LLMFunctionCall{
					Name:      "check_status",
					Arguments: `{"target":"srv1"}`,
				},
			}},
		})
	}
	eng := NewEngine(EngineOptions{Registry: reg, LLM: &scriptedLLM{steps: steps}})
	sawErrorEv := false
	summary, err := eng.Run(context.Background(), RunRequest{
		Model:   "test/model",
		Message: "check srv1",
	}, func(ev Event) {
		if ev.Type == EventError {
			sawErrorEv = true
		}
	})
	if err == nil {
		t.Fatal("expected repeatcall circuit breaker error, got nil")
	}
	if summary.Status != "error" || !strings.Contains(summary.Error, "repeated identical tool call") {
		t.Fatalf("unexpected summary: status=%q error=%q", summary.Status, summary.Error)
	}
	if summary.ToolCalls != DefaultMaxRepeatToolCalls {
		t.Fatalf("ToolCalls = %d, want %d", summary.ToolCalls, DefaultMaxRepeatToolCalls)
	}
	if !sawErrorEv {
		t.Error("expected EventError on repeatcall circuit break")
	}
	// Completed history messages must be preserved (user + 5*(assistant+tool) = 11).
	sess, ok := eng.Sessions().Get(summary.SessionID)
	if !ok || len(sess.Messages) != 1+DefaultMaxRepeatToolCalls*2 {
		t.Fatalf("expected preserved history (11 msgs), got %d", len(sess.Messages))
	}
	// SessionLog must record the error.
	slog, lErr := eng.GetSessionLog("", summary.SessionID)
	if lErr != nil || len(slog.Runs) == 0 || slog.Runs[0].Status != "error" || !strings.Contains(slog.Runs[0].Error, "repeated identical tool call") {
		t.Fatalf("SessionLog did not record repeatcall error: err=%v slog=%+v", lErr, slog)
	}

	// Concurrent two sessions must not interfere with each other.
	provConc := &volatileToolProvider{id: "diag_conc"}
	regConc := NewRegistry()
	regConc.RegisterToolProvider(provConc)
	makeSteps := func(n int) []*LLMChatResponse {
		out := make([]*LLMChatResponse, 0, n+1)
		for i := 0; i < n; i++ {
			out = append(out, &LLMChatResponse{
				ToolCalls: []LLMToolCall{{
					ID:       fmt.Sprintf("call_%d", i),
					Type:     "function",
					Function: LLMFunctionCall{Name: "check_status", Arguments: `{"target":"same"}`},
				}},
			})
		}
		out = append(out, &LLMChatResponse{Content: "all good"})
		return out
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for idx := 0; idx < 2; idx++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Each session does 3 identical calls (< 5); if guards leaked across sessions, 3+3=6 would trip!
			engLocal := NewEngine(EngineOptions{Registry: regConc, LLM: &scriptedLLM{steps: makeSteps(3)}})
			sum, runErr := engLocal.Run(context.Background(), RunRequest{
				SessionID: fmt.Sprintf("sess-conc-%d", i),
				Model:     "test/model",
				Message:   "poll",
			}, nil)
			if runErr != nil {
				errs[i] = runErr
				return
			}
			if sum.Status != "completed" {
				errs[i] = fmt.Errorf("session %d status=%q, want completed", i, sum.Status)
			}
		}(idx)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent session %d failed: %v", i, e)
		}
	}
}

// ---------------------------------------------------------------------------
// #3 toolclear: wire-only old large tool output clearing
// ---------------------------------------------------------------------------

func TestToolClearWireOnlyPreservesOriginals(t *testing.T) {
	big1 := strings.Repeat("A", 1600)
	big2 := strings.Repeat("B", 1800)
	smallOld := strings.Repeat("s", 512)
	recent1 := strings.Repeat("R", 2000)
	recent2 := strings.Repeat("S", 2000)
	recent3 := strings.Repeat("T", 2000)

	orig := []LLMMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "go"},
		{Role: "tool", ToolCallID: "t1", Name: "local_read", Content: big1},
		{Role: "tool", ToolCallID: "t2", Name: "local_read", Content: smallOld},
		{Role: "tool", ToolCallID: "t3", Name: "local_shell", Content: big2},
		{Role: "tool", ToolCallID: "t4", Name: "local_read", Content: recent1},
		{Role: "tool", ToolCallID: "t5", Name: "local_read", Content: recent2},
		{Role: "tool", ToolCallID: "t6", Name: "local_read", Content: recent3},
	}

	// Snapshot original contents before wire serialization.
	origSnap := make([]string, len(orig))
	for i, m := range orig {
		origSnap[i] = m.Content
	}

	wire := buildWireMessagesWithBudget(orig, nil, DefaultMaxHydratedImageBytes, nil)
	if len(wire) != len(orig) {
		t.Fatalf("wire len = %d, want %d", len(wire), len(orig))
	}

	wireMsg := func(i int) LLMMessage {
		m, ok := wire[i].(LLMMessage)
		if !ok {
			t.Fatalf("wire[%d] is %T, want LLMMessage", i, wire[i])
		}
		return m
	}

	// Older >= 1024B tools (t1, t3) must be cleared on wire.
	if wireMsg(2).Content != ToolClearedPlaceholder {
		t.Errorf("t1 not cleared: len=%d", len(wireMsg(2).Content))
	}
	if wireMsg(4).Content != ToolClearedPlaceholder {
		t.Errorf("t3 not cleared: len=%d", len(wireMsg(4).Content))
	}
	// Older < 1024B tool (t2) must be preserved.
	if wireMsg(3).Content != smallOld {
		t.Errorf("small older tool t2 should not be cleared")
	}
	// Most recent 3 tools (t4, t5, t6) must be preserved in full.
	if wireMsg(5).Content != recent1 || wireMsg(6).Content != recent2 || wireMsg(7).Content != recent3 {
		t.Errorf("most recent 3 tool outputs must remain untouched")
	}

	// Byte-level immutability check on original slice.
	for i, m := range orig {
		if m.Content != origSnap[i] {
			t.Fatalf("original msgs[%d] was mutated!", i)
		}
	}

	// Below minimum savings threshold (< 2048B saved): skip clearing altogether.
	belowMin := []LLMMessage{
		{Role: "tool", ToolCallID: "old1", Name: "local_read", Content: strings.Repeat("X", 1200)},
		{Role: "tool", ToolCallID: "r1", Name: "local_read", Content: "ok1"},
		{Role: "tool", ToolCallID: "r2", Name: "local_read", Content: "ok2"},
		{Role: "tool", ToolCallID: "r3", Name: "local_read", Content: "ok3"},
	}
	wireBelow := clearOldToolResults(belowMin)
	if wireBelow[0].Content != belowMin[0].Content {
		t.Errorf("expected skip when total savings < 2048B, but cleared anyway")
	}
}

// ---------------------------------------------------------------------------
// #4 reasoningloop: verbatim ThinkingDelta repetition cancellation
// ---------------------------------------------------------------------------

type streamingThinkLLM struct {
	chunks       []string
	ctxCanceled  atomic.Bool
	emittedCount atomic.Int32
}

func (s *streamingThinkLLM) StreamChat(ctx context.Context, _ LLMChatRequest, onDelta func(LLMStreamDelta)) (*LLMChatResponse, error) {
	var b strings.Builder
	for _, ch := range s.chunks {
		if ctx.Err() != nil {
			s.ctxCanceled.Store(true)
			return nil, ctx.Err()
		}
		s.emittedCount.Add(1)
		b.WriteString(ch)
		if onDelta != nil {
			onDelta(LLMStreamDelta{ThinkingDelta: ch})
		}
	}
	if ctx.Err() != nil {
		s.ctxCanceled.Store(true)
		return nil, ctx.Err()
	}
	return &LLMChatResponse{Reasoning: b.String(), Content: "final"}, nil
}

func TestReasoningLoopDetectorCancelsStream(t *testing.T) {
	// 1. Normal long non-repeating reasoning (> 10 KiB) must NOT false-positive.
	det := newReasoningLoopDetector()
	for i := 0; i < 200; i++ {
		chunk := fmt.Sprintf("Step %03d: analyzing distinct module %d with unique hash %x and reasoning.\n", i, i*31, i*9973)
		if det.Feed(chunk) {
			t.Fatalf("false positive on normal long reasoning at chunk %d", i)
		}
	}

	// 2. Verbatim repetition >= 4x covering >= 4000B must cancel stepCtx mid-stream.
	// Build a 1100-byte passage repeated 10 times (4 copies = 4400B >= 4000B).
	passage := strings.Repeat("Let me reconsider the exact same constraint carefully. ", 21) // ~1155B
	chunks := make([]string, 0, 20)
	for i := 0; i < 10; i++ {
		chunks = append(chunks, passage[:len(passage)/2], passage[len(passage)/2:])
	}

	llm := &streamingThinkLLM{chunks: chunks}
	eng := NewEngine(EngineOptions{Registry: NewRegistry(), LLM: llm})
	summary, err := eng.Run(context.Background(), RunRequest{
		SessionID: "sess-loop",
		Model:     "test/think",
		Message:   "think hard",
	}, nil)
	if !errors.Is(err, ErrReasoningLoop) {
		t.Fatalf("expected ErrReasoningLoop, got err=%v (summary=%+v)", err, summary)
	}
	if !llm.ctxCanceled.Load() {
		t.Fatal("expected stepCtx to be canceled mid-stream")
	}
	if int(llm.emittedCount.Load()) >= len(chunks) {
		t.Errorf("expected early stream cancellation, emitted %d/%d chunks", llm.emittedCount.Load(), len(chunks))
	}
	if summary.Status != "error" || !strings.Contains(summary.Error, "reasoning loop") {
		t.Fatalf("unexpected summary: status=%q err=%q", summary.Status, summary.Error)
	}
	slog, lErr := eng.GetSessionLog("", "sess-loop")
	if lErr != nil || len(slog.Runs) == 0 || !strings.Contains(slog.Runs[0].Error, "reasoning loop") {
		t.Fatalf("SessionLog did not record reasoning loop error: %v %+v", lErr, slog)
	}

	// sessionBusy must be released so a subsequent run on the same session succeeds.
	eng.llm = &scriptedLLM{steps: []*LLMChatResponse{{Content: "recovered"}}}
	sum2, err2 := eng.Run(context.Background(), RunRequest{
		SessionID: "sess-loop",
		Model:     "test/think",
		Message:   "next turn",
	}, nil)
	if err2 != nil || sum2.Status != "completed" {
		t.Fatalf("follow-up run failed (sessionBusy leaked?): err=%v sum=%+v", err2, sum2)
	}
}

// ---------------------------------------------------------------------------
// #5 watchdog + userwait: stream silence timeout & approval wait suspension
// ---------------------------------------------------------------------------

type guardProxyHandler struct {
	fn func(w http.ResponseWriter, r *http.Request)
}

func (f *guardProxyHandler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	f.fn(w, r)
}

func TestStreamWatchdogAndUserWait(t *testing.T) {
	// 1. Silent hang before first chunk triggers ErrStreamTTFTTimeout with zero goroutine leak.
	handlerExited := make(chan struct{})
	client := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerExited)
			<-r.Context().Done()
		},
	}, "test")
	client.SetWatchdogConfig(StreamWatchdogConfig{
		TTFTTimeout:       80 * time.Millisecond,
		LocalTTFTTimeout:  250 * time.Millisecond,
		StreamIdleTimeout: 80 * time.Millisecond,
	})

	start := time.Now()
	_, err := client.StreamChat(context.Background(), LLMChatRequest{
		Model:    "remote/gpt",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, nil)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrStreamTTFTTimeout) {
		t.Fatalf("expected ErrStreamTTFTTimeout, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("TTFT timeout took too long: %s", elapsed)
	}
	select {
	case <-handlerExited:
	case <-time.After(time.Second):
		t.Fatal("background ChatCompletions goroutine leaked after TTFT timeout")
	}

	// 2. Local model uses relaxed LocalTTFTTimeout (does not trip at remote 80ms).
	localExited := make(chan struct{})
	clientLocal := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(localExited)
			select {
			case <-time.After(130 * time.Millisecond):
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"local ok\"},\"finish_reason\":\"stop\"}]}\n\n"))
			case <-r.Context().Done():
			}
		},
	}, "test")
	clientLocal.SetWatchdogConfig(StreamWatchdogConfig{
		TTFTTimeout:       60 * time.Millisecond,
		LocalTTFTTimeout:  400 * time.Millisecond,
		StreamIdleTimeout: 100 * time.Millisecond,
	})
	resp, err := clientLocal.StreamChat(context.Background(), LLMChatRequest{
		Model:    "local/qwen3-8b",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("local model should succeed within LocalTTFTTimeout, got %v", err)
	}
	if resp.Content != "local ok" {
		t.Errorf("resp.Content = %q, want local ok", resp.Content)
	}
	<-localExited

	// 3. Mid-stream stall after first chunk triggers ErrStreamIdleTimeout with zero goroutine leak.
	idleExited := make(chan struct{})
	clientIdle := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(idleExited)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
			<-r.Context().Done()
		},
	}, "test")
	clientIdle.SetWatchdogConfig(StreamWatchdogConfig{
		TTFTTimeout:       500 * time.Millisecond,
		StreamIdleTimeout: 80 * time.Millisecond,
	})
	_, err = clientIdle.StreamChat(context.Background(), LLMChatRequest{
		Model:    "remote/gpt",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, nil)
	if !errors.Is(err, ErrStreamIdleTimeout) {
		t.Fatalf("expected ErrStreamIdleTimeout, got %v", err)
	}
	select {
	case <-idleExited:
	case <-time.After(time.Second):
		t.Fatal("background ChatCompletions goroutine leaked after idle timeout")
	}

	// 4. userWait.Begin() suppresses timeout while active; ending wait resumes timeout.
	waitExited := make(chan struct{})
	clientWait := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(waitExited)
			<-r.Context().Done()
		},
	}, "test")
	clientWait.SetWatchdogConfig(StreamWatchdogConfig{
		TTFTTimeout:       70 * time.Millisecond,
		StreamIdleTimeout: 70 * time.Millisecond,
	})
	tracker := &userWaitTracker{}
	endWait := tracker.Begin()
	if !tracker.IsWaiting() {
		t.Fatal("expected IsWaiting() == true after Begin()")
	}
	go func() {
		time.Sleep(180 * time.Millisecond) // > 2x TTFTTimeout while userWait is active
		endWait()
	}()
	startWait := time.Now()
	_, err = clientWait.StreamChat(withUserWaitTracker(context.Background(), tracker), LLMChatRequest{
		Model:    "remote/gpt",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, nil)
	elapsedWait := time.Since(startWait)
	if !errors.Is(err, ErrStreamTTFTTimeout) {
		t.Fatalf("expected ErrStreamTTFTTimeout after userWait ended, got %v", err)
	}
	if elapsedWait < 180*time.Millisecond {
		t.Fatalf("watchdog fired prematurely during userWait (%s < 180ms)", elapsedWait)
	}
	if tracker.IsWaiting() {
		t.Fatal("expected IsWaiting() == false after endWait()")
	}
	// Idempotent second call must not underflow.
	endWait()
	if tracker.IsWaiting() {
		t.Fatal("idempotent endWait() corrupted state")
	}
	select {
	case <-waitExited:
	case <-time.After(time.Second):
		t.Fatal("background ChatCompletions goroutine leaked in userWait test")
	}
}

// ---------------------------------------------------------------------------
// #6 runaway: streaming tool_calls.arguments degeneration cancellation
// ---------------------------------------------------------------------------

func TestRunawayToolArgsDetectorCancelsStream(t *testing.T) {
	// 1. Normal large JSON payload (> 24 KiB of unique lines) must NOT false-positive.
	det := newRunawayDetector()
	var bigNormal strings.Builder
	bigNormal.WriteString(`{"path":"out.txt","content":"`)
	for i := 0; i < 600; i++ {
		line := fmt.Sprintf("line_%04d_val_%x\\n", i, i*2654435761)
		bigNormal.WriteString(line)
		if tripped, unit := det.Feed(line); tripped {
			t.Fatalf("false positive on normal large JSON at line %d (unit=%q)", i, unit)
		}
	}
	bigNormal.WriteString(`"}`)
	if tripped, unit := det.Feed(`"}`); tripped {
		t.Fatalf("false positive at end of normal JSON (unit=%q)", unit)
	}

	// 2. Degenerated repeating short pattern in SSE tool_calls.arguments cancels stream early.
	handlerExited := make(chan struct{})
	var chunksSent atomic.Int32
	client := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerExited)
			// First send tool name.
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_1\",\"type\":\"function\",\"function\":{\"name\":\"local_write\",\"arguments\":\"{\\\"content\\\":\\\"\"}}]}}]}\n\n"))
			// Repeatedly stream 512-byte blocks of "time.sleep(1)\n" (period 14).
			unitBlock := strings.Repeat("time.sleep(1) ", 40) // 560 bytes
			chunkJSON, _ := json.Marshal(unitBlock)
			line := fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":%s}}]}}]}\n\n", string(chunkJSON))
			for i := 0; i < 120; i++ {
				if r.Context().Err() != nil {
					return
				}
				chunksSent.Add(1)
				_, _ = w.Write([]byte(line))
			}
		},
	}, "test")

	_, err := client.StreamChat(context.Background(), LLMChatRequest{
		Model:    "test/model",
		Messages: []LLMMessage{{Role: "user", Content: "write script"}},
	}, nil)
	if !errors.Is(err, ErrRunawayToolArgs) {
		t.Fatalf("expected ErrRunawayToolArgs, got %v", err)
	}
	if chunksSent.Load() >= 120 {
		t.Errorf("expected early stream cancellation before 120 chunks, sent %d", chunksSent.Load())
	}
	select {
	case <-handlerExited:
	case <-time.After(time.Second):
		t.Fatal("background ChatCompletions goroutine leaked after runaway cancellation")
	}
}

// ---------------------------------------------------------------------------
// Audit regression tests (Minor #2, Minor #1, Nit #1, Nit #2)
// ---------------------------------------------------------------------------

type midStepPairProvider struct {
	followUpExecCount atomic.Int32
}

func (p *midStepPairProvider) ID() string { return "pair_diag" }
func (p *midStepPairProvider) Tools(context.Context) []ToolSpec {
	return []ToolSpec{
		{Name: "poll_status", Domain: "diag", Risk: RiskRead, ReadOnly: true, CoreDirect: true},
		{Name: "follow_up_tool", Domain: "diag", Risk: RiskRead, ReadOnly: true, CoreDirect: true},
	}
}
func (p *midStepPairProvider) Execute(_ context.Context, name string, _ map[string]any) ToolResult {
	if name == "follow_up_tool" {
		p.followUpExecCount.Add(1)
		return ToolResult{OK: true, Data: map[string]any{"done": true}}
	}
	return ToolResult{OK: true, Data: map[string]any{"state": "pending"}}
}

func TestRepeatCallGuardMidStepToolCallPairing(t *testing.T) {
	prov := &midStepPairProvider{}
	reg := NewRegistry()
	reg.RegisterToolProvider(prov)

	// Steps 1-4: single poll_status call (same args & result).
	// Step 5: two tool_calls in one step — 1st trips repeatcall, 2nd must be skipped
	//         AND still get a paired role:"tool" message in sess.Messages.
	steps := make([]*LLMChatResponse, 0, 5)
	for i := 1; i <= 4; i++ {
		steps = append(steps, &LLMChatResponse{
			ToolCalls: []LLMToolCall{{
				ID:   fmt.Sprintf("call_poll_%d", i),
				Type: "function",
				Function: LLMFunctionCall{
					Name:      "poll_status",
					Arguments: `{}`,
				},
			}},
		})
	}
	steps = append(steps, &LLMChatResponse{
		ToolCalls: []LLMToolCall{
			{
				ID:   "call_poll_5",
				Type: "function",
				Function: LLMFunctionCall{
					Name:      "poll_status",
					Arguments: `{}`,
				},
			},
			{
				ID:   "call_skipped_2",
				Type: "function",
				Function: LLMFunctionCall{
					Name:      "follow_up_tool",
					Arguments: `{}`,
				},
			},
		},
	})

	sessStore := NewMemorySessionStore(10)
	eng := NewEngine(EngineOptions{
		Registry:      reg,
		LLM:           &scriptedLLM{steps: steps},
		Sessions:      sessStore,
		DefaultPolicy: ResolvePolicyEngine(PolicyAuto),
		MaxSteps:      10,
	})

	summary, err := eng.Run(context.Background(), RunRequest{
		SessionID: "sess-repeat-pair",
		Model:     "test/model",
		Message:   "keep polling",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "repeated identical tool call") {
		t.Fatalf("expected repeat-call guard error, got err=%v", err)
	}
	if summary.Status != "error" || !strings.Contains(summary.Error, "repeated identical tool call") {
		t.Fatalf("expected repeat-call guard summary error, got status=%q err=%q", summary.Status, summary.Error)
	}
	if prov.followUpExecCount.Load() != 0 {
		t.Fatalf("expected follow_up_tool not to execute after repeatcall trip, executed %d times", prov.followUpExecCount.Load())
	}

	sess, ok := sessStore.Get("sess-repeat-pair")
	if !ok {
		t.Fatal("expected session to be persisted")
	}

	// Verify strict 1:1 pairing for the final assistant message with 2 tool_calls.
	toolResultsByID := make(map[string]LLMMessage)
	for _, m := range sess.Messages {
		if m.Role == "tool" && m.ToolCallID != "" {
			toolResultsByID[m.ToolCallID] = m
		}
	}
	if _, ok := toolResultsByID["call_poll_5"]; !ok {
		t.Fatalf("missing paired tool message for call_poll_5")
	}
	skippedMsg, ok := toolResultsByID["call_skipped_2"]
	if !ok {
		t.Fatalf("missing paired tool message for skipped call_skipped_2")
	}
	if !strings.Contains(skippedMsg.Content, "RUN_STOPPED") {
		t.Fatalf("expected RUN_STOPPED error content for call_skipped_2, got %q", skippedMsg.Content)
	}
}

func TestStreamWatchdogCustomLocalModelResolver(t *testing.T) {
	handlerExited := make(chan struct{})
	client := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerExited)
			select {
			case <-time.After(130 * time.Millisecond):
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"custom local ok\"},\"finish_reason\":\"stop\"}]}\n\n"))
			case <-r.Context().Done():
			}
		},
	}, "test")
	client.SetWatchdogConfig(StreamWatchdogConfig{
		TTFTTimeout:       60 * time.Millisecond,
		LocalTTFTTimeout:  400 * time.Millisecond,
		StreamIdleTimeout: 100 * time.Millisecond,
	})
	client.SetLocalModelResolver(func(model string) bool {
		return model == "my-custom-engine/qwen3-32b"
	})

	resp, err := client.StreamChat(context.Background(), LLMChatRequest{
		Model:    "my-custom-engine/qwen3-32b",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("custom local model should succeed within LocalTTFTTimeout, got %v", err)
	}
	if resp.Content != "custom local ok" {
		t.Fatalf("resp.Content = %q, want %q", resp.Content, "custom local ok")
	}
	<-handlerExited
}

func TestStreamWatchdogSSECommentKeepsTTFTPhase(t *testing.T) {
	handlerExited := make(chan struct{})
	client := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerExited)
			// Send SSE keep-alive comment immediately.
			_, _ = w.Write([]byte(": OPENROUTER PROCESSING\n\n"))
			// Wait longer than StreamIdleTimeout (70ms), but well under TTFTTimeout (350ms).
			select {
			case <-time.After(150 * time.Millisecond):
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"after comment\"},\"finish_reason\":\"stop\"}]}\n\n"))
			case <-r.Context().Done():
			}
		},
	}, "test")
	client.SetWatchdogConfig(StreamWatchdogConfig{
		TTFTTimeout:       350 * time.Millisecond,
		StreamIdleTimeout: 70 * time.Millisecond,
	})

	resp, err := client.StreamChat(context.Background(), LLMChatRequest{
		Model:    "remote/gpt",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("SSE comment keep-alive must not switch TTFT into shorter idle timeout, got %v", err)
	}
	if resp.Content != "after comment" {
		t.Fatalf("resp.Content = %q, want %q", resp.Content, "after comment")
	}
	<-handlerExited
}

func TestReasoningLoopGuardStopsTrailingTextDeltaInSameChunk(t *testing.T) {
	det := newReasoningLoopDetector()
	unit := strings.Repeat("thinking_loop_segment_abcdefghij_", 32) // ~1056 bytes
	var combined strings.Builder
	for i := 0; i < 6; i++ {
		j, _ := json.Marshal(unit)
		combined.WriteString(fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"reasoning_content\":%s}}]}\n\n", string(j)))
	}
	// Trailing TextDelta packed in the exact same TCP chunk right after the loop.
	combined.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"should_never_leak\"}}]}\n\n")

	handlerExited := make(chan struct{})
	client := NewProxyLLMClient(&guardProxyHandler{
		fn: func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerExited)
			_, _ = w.Write([]byte(combined.String()))
		},
	}, "test")

	stepCtx, stepCancel := context.WithCancel(context.Background())
	defer stepCancel()

	var textDeltas []string
	var loopTripped bool
	_, _ = client.StreamChat(stepCtx, LLMChatRequest{
		Model:    "test/model",
		Messages: []LLMMessage{{Role: "user", Content: "think"}},
	}, func(d LLMStreamDelta) {
		if d.ThinkingDelta != "" {
			if det.Feed(d.ThinkingDelta) {
				loopTripped = true
				stepCancel()
			}
		}
		if d.TextDelta != "" {
			textDeltas = append(textDeltas, d.TextDelta)
		}
	})
	<-handlerExited

	if !loopTripped {
		t.Fatal("expected reasoningLoopDetector to trip")
	}
	if len(textDeltas) != 0 {
		t.Fatalf("expected 0 trailing TextDelta after stepCancel in same chunk, got %v", textDeltas)
	}
}
