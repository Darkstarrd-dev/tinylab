package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/assistant"
	"github.com/tinylab/tinylab/internal/harness"
)

type apiFakeHarness struct{}

func (apiFakeHarness) Schema() *harness.HarnessSchema {
	return &harness.HarnessSchema{
		Name:      "tinylab-harness",
		Version:   "1",
		Tools:     harness.HarnessTools,
		Resources: harness.MCPResources,
	}
}
func (apiFakeHarness) CallToolContext(_ context.Context, name string, args map[string]any) (any, *harness.APIError) {
	return map[string]any{"executed": name, "args": args}, nil
}
func (apiFakeHarness) ReadResource(uri string) (string, *harness.APIError) {
	return `{"uri":"` + uri + `"}`, nil
}
func (apiFakeHarness) Runtime() harness.RuntimeConfig { return harness.RuntimeConfig{} }

type apiScriptedLLM struct {
	mu    sync.Mutex
	calls int
	steps []*assistant.LLMChatResponse
}

func (l *apiScriptedLLM) StreamChat(_ context.Context, _ assistant.LLMChatRequest, onDelta func(assistant.LLMStreamDelta)) (*assistant.LLMChatResponse, error) {
	l.mu.Lock()
	idx := l.calls
	l.calls++
	l.mu.Unlock()
	if idx >= len(l.steps) {
		return &assistant.LLMChatResponse{Content: "done"}, nil
	}
	r := l.steps[idx]
	if onDelta != nil && r.Content != "" {
		onDelta(assistant.LLMStreamDelta{TextDelta: r.Content})
	}
	return r, nil
}

func buildTestAssistantServer(t *testing.T, llm assistant.LLMClient) (*httptest.Server, *assistant.Engine) {
	t.Helper()
	reg := assistant.NewRegistry()
	hp := assistant.NewHarnessToolProvider(apiFakeHarness{})
	reg.RegisterToolProvider(hp)
	reg.RegisterResourceProvider(hp)
	eng := assistant.NewEngine(assistant.EngineOptions{
		Registry:  reg,
		LLM:       llm,
		Approvals: assistant.NewApprovalBroker(5 * time.Second),
	})
	h := NewHandler(nil, eng)
	r := chi.NewRouter()
	r.Route("/api/assistant", h.Register)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, eng
}

func TestCapabilitiesAndSessionsAPI(t *testing.T) {
	srv, _ := buildTestAssistantServer(t, &apiScriptedLLM{})

	resp, err := http.Get(srv.URL + "/api/assistant/capabilities")
	if err != nil {
		t.Fatalf("GET /capabilities: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var snap assistant.CatalogSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if snap.TotalTools != len(harness.HarnessTools) {
		t.Errorf("totalTools = %d, want %d", snap.TotalTools, len(harness.HarnessTools))
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// Create -> Get -> Delete session (same browser owner session)
	cResp, err := client.Post(srv.URL+"/api/assistant/sessions", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /sessions: %v", err)
	}
	var detail assistant.SessionDetail
	_ = json.NewDecoder(cResp.Body).Decode(&detail)
	cResp.Body.Close()
	if detail.ID == "" {
		t.Fatal("expected non-empty session id")
	}

	gResp, err := client.Get(srv.URL + "/api/assistant/sessions/" + detail.ID)
	if err != nil || gResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /sessions/{id}: status=%v err=%v", gResp, err)
	}
	gResp.Body.Close()

	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/assistant/sessions/"+detail.ID, nil)
	dResp, err := client.Do(delReq)
	if err != nil || dResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /sessions/{id}: err=%v", err)
	}
	dResp.Body.Close()
}

func TestRunsSSEAndInteractiveApproval(t *testing.T) {
	llm := &apiScriptedLLM{
		steps: []*assistant.LLMChatResponse{
			{
				ToolCalls: []assistant.LLMToolCall{{
					ID:   "tc-1",
					Type: "function",
					Function: assistant.LLMFunctionCall{
						Name:      assistant.MetaToolInvoke,
						Arguments: `{"name":"combo_create","arguments":{"name":"demo"}}`,
					},
				}},
			},
			{
				Content: "Created combo demo.",
			},
		},
	}
	srv, _ := buildTestAssistantServer(t, llm)

	body, _ := json.Marshal(map[string]any{
		"model":   "test/m1",
		"message": "create combo demo",
	})
	resp, err := http.Post(srv.URL+"/api/assistant/runs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /runs: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var sawApproval, sawDone bool
	var finalText strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev assistant.Event
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case assistant.EventApprovalRequired:
			sawApproval = true
			aprID, _ := ev.Data["approvalId"].(string)
			go func(runID, approvalID string) {
				reqBody := strings.NewReader(`{"approved":true}`)
				r, err := http.Post(srv.URL+"/api/assistant/runs/"+runID+"/approvals/"+approvalID, "application/json", reqBody)
				if err == nil {
					r.Body.Close()
				}
			}(ev.RunID, aprID)
		case assistant.EventTextDelta:
			if d, ok := ev.Data["delta"].(string); ok {
				finalText.WriteString(d)
			}
		case assistant.EventRunDone:
			sawDone = true
		}
	}
	if !sawApproval {
		t.Error("expected approval_required SSE event")
	}
	if !sawDone {
		t.Error("expected run_done SSE event")
	}
	if finalText.String() != "Created combo demo." {
		t.Errorf("finalText = %q, want 'Created combo demo.'", finalText.String())
	}
}
