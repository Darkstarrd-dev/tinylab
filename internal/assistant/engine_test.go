package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type scriptedLLM struct {
	mu       sync.Mutex
	steps    []*LLMChatResponse
	requests []LLMChatRequest
}

func (s *scriptedLLM) StreamChat(ctx context.Context, req LLMChatRequest, onDelta func(LLMStreamDelta)) (*LLMChatResponse, error) {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	idx := len(s.requests) - 1
	if idx >= len(s.steps) {
		s.mu.Unlock()
		return &LLMChatResponse{Content: "done"}, nil
	}
	resp := s.steps[idx]
	s.mu.Unlock()

	if onDelta != nil {
		if resp.Reasoning != "" {
			onDelta(LLMStreamDelta{ThinkingDelta: resp.Reasoning})
		}
		if resp.Content != "" {
			onDelta(LLMStreamDelta{TextDelta: resp.Content})
		}
	}
	return resp, ctx.Err()
}

type recordingHook struct {
	BaseHook
	mu     sync.Mutex
	events []string
}

func (h *recordingHook) ID() string { return "rec" }
func (h *recordingHook) BeforeTurn(_ context.Context, _ *TurnContext) error {
	h.mu.Lock()
	h.events = append(h.events, "before_turn")
	h.mu.Unlock()
	return nil
}
func (h *recordingHook) BeforeToolCall(_ context.Context, c *ToolCallContext) error {
	h.mu.Lock()
	h.events = append(h.events, "before_tool:"+c.ToolName)
	h.mu.Unlock()
	return nil
}
func (h *recordingHook) AfterToolCall(_ context.Context, c *ToolCallContext, _ *ToolResult) {
	h.mu.Lock()
	h.events = append(h.events, "after_tool:"+c.ToolName)
	h.mu.Unlock()
}
func (h *recordingHook) AfterTurn(_ context.Context, _ *RunSummary) {
	h.mu.Lock()
	h.events = append(h.events, "after_turn")
	h.mu.Unlock()
}

func TestEngineHybridDiscoverAndApprovalFlow(t *testing.T) {
	fb := &fakeHarnessBackend{}
	reg := NewRegistry()
	hp := NewHarnessToolProvider(fb)
	reg.RegisterToolProvider(hp)
	reg.RegisterResourceProvider(hp)

	llm := &scriptedLLM{
		steps: []*LLMChatResponse{
			// Step 1: discover combos domain
			{
				Reasoning: "Need to inspect combo creation schema.",
				ToolCalls: []LLMToolCall{{
					ID:   "c1",
					Type: "function",
					Function: LLMFunctionCall{
						Name:      MetaToolDiscover,
						Arguments: `{"domain":"combos"}`,
					},
				}},
			},
			// Step 2: invoke combo_create directly (now activated!) -> triggers approval
			{
				ToolCalls: []LLMToolCall{{
					ID:   "c2",
					Type: "function",
					Function: LLMFunctionCall{
						Name:      "combo_create",
						Arguments: `{"name":"my-combo","strategy":"fallback","models":["p/m1"]}`,
					},
				}},
			},
			// Step 3: final answer
			{
				Content: "Combo my-combo created.",
			},
		},
	}

	hook := &recordingHook{}
	eng := NewEngine(EngineOptions{
		Registry: reg,
		LLM:      llm,
		Hooks:    []Hook{hook, ResultBudgetHook{MaxBytes: 4096}},
	})

	var events []Event
	var evMu sync.Mutex
	summary, err := eng.Run(context.Background(), RunRequest{
		Model:   "test/model",
		Message: "Create combo my-combo",
	}, func(ev Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
		if ev.Type == EventApprovalRequired {
			aprID, _ := ev.Data["approvalId"].(string)
			go func() {
				_ = eng.ResolveApproval(ev.RunID, aprID, true, "looks good")
			}()
		}
	})
	if err != nil {
		t.Fatalf("Engine.Run failed: %v", err)
	}
	if summary.Status != "completed" || summary.Steps != 3 || summary.ToolCalls != 2 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if summary.FinalContent != "Combo my-combo created." {
		t.Errorf("FinalContent = %q", summary.FinalContent)
	}
	if fb.lastTool != "combo_create" {
		t.Errorf("expected combo_create to execute after approval, got lastTool=%q", fb.lastTool)
	}

	// Verify step 2 received combo_create directly in tools[] because step 1 activated "combos".
	foundComboCreateInStep2 := false
	for _, td := range llm.requests[1].Tools {
		if td.Function.Name == "combo_create" {
			foundComboCreateInStep2 = true
			break
		}
	}
	if !foundComboCreateInStep2 {
		t.Error("expected combo_create to be directly exposed in step 2 after discovering combos domain")
	}

	// Verify hooks fired in order.
	wantHooks := []string{"before_turn", "before_tool:combo_create", "after_tool:combo_create", "after_turn"}
	if strings.Join(hook.events, ",") != strings.Join(wantHooks, ",") {
		t.Errorf("hooks = %v, want %v", hook.events, wantHooks)
	}
}

func TestEngineMetaInvokeCannotBypassApproval(t *testing.T) {
	fb := &fakeHarnessBackend{}
	reg := NewRegistry()
	hp := NewHarnessToolProvider(fb)
	reg.RegisterToolProvider(hp)

	llm := &scriptedLLM{
		steps: []*LLMChatResponse{
			{
				ToolCalls: []LLMToolCall{{
					ID:   "c1",
					Type: "function",
					Function: LLMFunctionCall{
						Name:      MetaToolInvoke,
						Arguments: `{"name":"provider_delete","arguments":{"id":"p1"}}`,
					},
				}},
			},
			{
				Content: "Understood, canceled deletion.",
			},
		},
	}

	eng := NewEngine(EngineOptions{Registry: reg, LLM: llm})
	sawApproval := false
	summary, err := eng.Run(context.Background(), RunRequest{
		Model:   "test/model",
		Message: "Delete provider p1",
	}, func(ev Event) {
		if ev.Type == EventApprovalRequired {
			sawApproval = true
			if ev.Data["risk"] != string(RiskDestructive) {
				t.Errorf("expected destructive risk, got %v", ev.Data["risk"])
			}
			aprID, _ := ev.Data["approvalId"].(string)
			go func() {
				_ = eng.ResolveApproval(ev.RunID, aprID, false, "do not delete")
			}()
		}
	})
	if err != nil {
		t.Fatalf("Engine.Run error: %v", err)
	}
	if !sawApproval {
		t.Fatal("assistant_invoke_capability bypassed approval gate!")
	}
	if fb.lastTool != "" {
		t.Errorf("rejected tool must NOT execute; lastTool=%q", fb.lastTool)
	}
	if summary.Status != "completed" {
		t.Errorf("summary.Status = %q, want completed", summary.Status)
	}
}

func TestEngineCancelUnblocksApproval(t *testing.T) {
	fb := &fakeHarnessBackend{}
	reg := NewRegistry()
	reg.RegisterToolProvider(NewHarnessToolProvider(fb))

	llm := &scriptedLLM{
		steps: []*LLMChatResponse{{
			ToolCalls: []LLMToolCall{{
				ID:   "c1",
				Type: "function",
				Function: LLMFunctionCall{
					Name:      MetaToolInvoke,
					Arguments: `{"name":"provider_delete","arguments":{"id":"p1"}}`,
				},
			}},
		}},
	}
	eng := NewEngine(EngineOptions{
		Registry:  reg,
		LLM:       llm,
		Approvals: NewApprovalBroker(10 * time.Second),
	})

	done := make(chan *RunSummary, 1)
	go func() {
		s, _ := eng.Run(context.Background(), RunRequest{
			Model:   "test/model",
			Message: "Delete p1",
		}, func(ev Event) {
			if ev.Type == EventApprovalRequired {
				go func() {
					_ = eng.CancelRun(ev.RunID)
				}()
			}
		})
		done <- s
	}()

	select {
	case s := <-done:
		if s == nil || s.Status != "canceled" {
			t.Fatalf("expected canceled summary, got %+v", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelRun did not unblock pending approval within 2s")
	}
}

type fakeProxyHandler struct {
	sseLines []string
}

func (f *fakeProxyHandler) ChatCompletions(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-TinyLab-Request-Id", "req-test-1")
	w.Header().Set("X-TinyLab-Provider", "mock-prov")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	for _, line := range f.sseLines {
		_, _ = w.Write([]byte(line + "\n\n"))
		if fl != nil {
			fl.Flush()
		}
	}
}

func TestProxyLLMClientStreamsThinkAndToolCalls(t *testing.T) {
	proxy := &fakeProxyHandler{
		sseLines: []string{
			`data: {"choices":[{"delta":{"content":"<thi"}}]}`,
			`data: {"choices":[{"delta":{"content":"nk>plan</think>Hi "}}]}`,
			`data: {"choices":[{"delta":{"content":"there","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"model_","arguments":"{\"only"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"list","arguments":"Available\":true}"}}]}}]}`,
			`data: [DONE]`,
		},
	}
	client := NewProxyLLMClient(proxy, "playground")
	var gotText, gotThink strings.Builder
	resp, err := client.StreamChat(context.Background(), LLMChatRequest{
		Model:    "mock/m1",
		Messages: []LLMMessage{{Role: "user", Content: "hi"}},
	}, func(d LLMStreamDelta) {
		gotText.WriteString(d.TextDelta)
		gotThink.WriteString(d.ThinkingDelta)
	})
	if err != nil {
		t.Fatalf("StreamChat error: %v", err)
	}
	if resp.Reasoning != "plan" || gotThink.String() != "plan" {
		t.Errorf("reasoning=%q streamed=%q, want plan", resp.Reasoning, gotThink.String())
	}
	if resp.Content != "Hi there" || gotText.String() != "Hi there" {
		t.Errorf("content=%q streamed=%q, want 'Hi there'", resp.Content, gotText.String())
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "model_list" {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(resp.ToolCalls[0].Function.Arguments), &args); err != nil || args["onlyAvailable"] != true {
		t.Errorf("bad accumulated tool args: %q", resp.ToolCalls[0].Function.Arguments)
	}
	if resp.RequestID != "req-test-1" || resp.Provider != "mock-prov" {
		t.Errorf("missing proxy identity headers: reqID=%q prov=%q", resp.RequestID, resp.Provider)
	}
}
