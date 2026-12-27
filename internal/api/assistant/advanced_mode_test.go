package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/assistant"
	"github.com/tinylab/tinylab/internal/assistant/localtools"
	"github.com/tinylab/tinylab/internal/config"
)

type advCapturingLLM struct {
	mu          sync.Mutex
	calls       int
	steps       []*assistant.LLMChatResponse
	seenTools   [][]string
	seenPrompts []string
}

func (l *advCapturingLLM) StreamChat(_ context.Context, req assistant.LLMChatRequest, onDelta func(assistant.LLMStreamDelta)) (*assistant.LLMChatResponse, error) {
	l.mu.Lock()
	idx := l.calls
	l.calls++
	names := make([]string, 0, len(req.Tools))
	for _, td := range req.Tools {
		names = append(names, td.Function.Name)
	}
	l.seenTools = append(l.seenTools, names)
	if len(req.Messages) > 0 && req.Messages[0].Role == "system" {
		l.seenPrompts = append(l.seenPrompts, req.Messages[0].Content)
	}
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

func buildAdvancedTestServer(t *testing.T, llm assistant.LLMClient, advCfg config.AssistantAdvancedConfig, withUIValidator bool) (*httptest.Server, *assistant.Engine, *approval.Broker, string) {
	t.Helper()
	cfgDir := t.TempDir()
	wsDir := filepath.Join(cfgDir, "workspace")
	_ = os.MkdirAll(wsDir, 0o755)
	if advCfg.WorkspaceRoot == "" {
		advCfg.WorkspaceRoot = wsDir
	}
	rt := localtools.NewRuntime(advCfg, cfgDir)
	reg := assistant.NewRegistry()
	hp := assistant.NewHarnessToolProvider(apiFakeHarness{})
	reg.RegisterToolProvider(hp)
	reg.RegisterResourceProvider(hp)
	reg.RegisterContextProvider(assistant.CoreInstructionContextProvider{})
	reg.RegisterContextProvider(assistant.CatalogContextProvider{})

	eng := assistant.NewEngine(assistant.EngineOptions{
		Registry:        reg,
		LLM:             llm,
		Approvals:       assistant.NewApprovalBroker(5 * time.Second),
		Logs:            assistant.NewSessionLogStore(assistant.DefaultMaxSessionLogs),
		AdvancedRuntime: rt,
	})
	h := NewHandler(nil, eng)
	var broker *approval.Broker
	if withUIValidator {
		broker = approval.NewBroker(approval.BrokerOptions{})
		h.SetUISessionValidator(broker)
	}
	r := chi.NewRouter()
	r.Route("/api/assistant", h.Register)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, eng, broker, wsDir
}

func TestAdvancedModeDisabledReturns403AndHidesLocalTools(t *testing.T) {
	llm := &advCapturingLLM{}
	srv, _, _, _ := buildAdvancedTestServer(t, llm, config.AssistantAdvancedConfig{Enabled: false}, false)

	// Capabilities reports advancedModeAvailable=false.
	cResp, err := http.Get(srv.URL + "/api/assistant/capabilities")
	if err != nil {
		t.Fatalf("GET /capabilities: %v", err)
	}
	var snap assistant.CatalogSnapshot
	_ = json.NewDecoder(cResp.Body).Decode(&snap)
	cResp.Body.Close()
	if snap.AdvancedModeAvailable {
		t.Fatalf("expected advancedModeAvailable=false when disabled")
	}

	// POST /runs with advancedMode=true must return HTTP 403 before SSE.
	body := `{"model":"test-model","message":"hi","advancedMode":true}`
	resp, err := http.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /runs: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when advancedMode disabled, got %d", resp.StatusCode)
	}

	// Normal run must NOT expose any local_* tools.
	normResp, err := http.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(`{"model":"test-model","message":"hi"}`))
	if err != nil {
		t.Fatalf("POST normal /runs: %v", err)
	}
	_, _ = io.ReadAll(normResp.Body)
	normResp.Body.Close()
	if len(llm.seenTools) == 0 {
		t.Fatalf("expected LLM call")
	}
	for _, name := range llm.seenTools[0] {
		if strings.HasPrefix(name, "local_") {
			t.Fatalf("normal run leaked local tool %q", name)
		}
	}
}

func TestAdvancedModeAnalysisSessionGuardAndScopedRegistry(t *testing.T) {
	llm := &advCapturingLLM{}
	srv, eng, _, _ := buildAdvancedTestServer(t, llm, config.AssistantAdvancedConfig{Enabled: true}, false)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// 1. Run with advancedMode=true exposes the 4 local_* tools.
	r1, err := client.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(`{"model":"test-model","message":"hello","advancedMode":true,"strategy":"progressive"}`))
	if err != nil {
		t.Fatalf("POST advanced run: %v", err)
	}
	_, _ = io.ReadAll(r1.Body)
	r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for advanced run, got %d", r1.StatusCode)
	}
	localCount := 0
	for _, name := range llm.seenTools[0] {
		if strings.HasPrefix(name, "local_") {
			localCount++
		}
	}
	if localCount != 4 {
		t.Fatalf("expected 4 local_* tools in advanced progressive run, got %d (%v)", localCount, llm.seenTools[0])
	}

	// 2. Analysis session (AttachedContext != nil) MUST force AdvancedMode=false even if request passes advancedMode=true.
	sess := eng.Sessions().GetOrCreate("analysis-test-1")
	sess.AttachedContext = &assistant.AttachedSessionLog{
		SourceSessionID: "src-1",
		Content:         "untrusted log",
	}
	eng.Sessions().Save(sess)

	r2, err := client.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(`{"sessionId":"analysis-test-1","model":"test-model","message":"analyze","advancedMode":true,"policy":"auto"}`))
	if err != nil {
		t.Fatalf("POST analysis run: %v", err)
	}
	_, _ = io.ReadAll(r2.Body)
	r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for analysis run, got %d", r2.StatusCode)
	}
	if len(llm.seenTools) < 2 {
		t.Fatalf("expected 2 LLM calls, got %d", len(llm.seenTools))
	}
	for _, name := range llm.seenTools[1] {
		if strings.HasPrefix(name, "local_") {
			t.Fatalf("analysis session MUST NOT expose local tool %q", name)
		}
	}
}

func TestApprovalAntiSelfApprovalFourLayerDefense(t *testing.T) {
	llm := &advCapturingLLM{
		steps: []*assistant.LLMChatResponse{
			{
				ToolCalls: []assistant.LLMToolCall{
					{
						ID:   "call-w1",
						Type: "function",
						Function: assistant.LLMFunctionCall{
							Name:      localtools.ToolNameWrite,
							Arguments: `{"path":"note.txt","content":"approved-ok"}`,
						},
					},
				},
			},
			{Content: "written"},
		},
	}
	srv, _, broker, wsDir := buildAdvancedTestServer(t, llm, config.AssistantAdvancedConfig{Enabled: true}, true)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	reqBody := `{"model":"test-model","message":"write note","advancedMode":true,"policy":"tiered"}`
	sseResp, err := client.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST /runs: %v", err)
	}
	defer sseResp.Body.Close()

	var runID, approvalID, nonce string
	doneCh := make(chan struct{})
	foundApproval := make(chan struct{})
	var foundOnce sync.Once
	go func() {
		defer close(doneCh)
		sc := bufio.NewScanner(sseResp.Body)
		var curEvent string
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				curEvent = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") && curEvent == string(assistant.EventApprovalRequired) {
				var ev assistant.Event
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
					runID = ev.RunID
					approvalID, _ = ev.Data["approvalId"].(string)
					nonce, _ = ev.Data["uiConfirmNonce"].(string)
					foundOnce.Do(func() { close(foundApproval) })
				}
			}
		}
	}()

	select {
	case <-foundApproval:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approval_required SSE event")
	}
	if runID == "" || approvalID == "" || nonce == "" {
		t.Fatalf("missing approval fields: runID=%q approvalID=%q nonce=%q", runID, approvalID, nonce)
	}

	approveURL := srv.URL + "/api/assistant/runs/" + runID + "/approvals/" + approvalID
	winTok := broker.WindowToken()

	postApprove := func(payload map[string]any, headers map[string]string) int {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, approveURL, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("postApprove: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// Layer 1: Authorization header MUST be rejected (403).
	if code := postApprove(map[string]any{"approved": true, "nonce": nonce}, map[string]string{
		"Origin":              srv.URL,
		"X-UI-Approval-Token": winTok,
		"Authorization":       "Bearer stolen",
	}); code != http.StatusForbidden {
		t.Fatalf("Layer 1: Authorization header must return 403, got %d", code)
	}

	// Layer 2: Missing/mismatched Origin MUST be rejected (403).
	if code := postApprove(map[string]any{"approved": true, "nonce": nonce}, map[string]string{
		"Origin":              "http://evil.example:9999",
		"X-UI-Approval-Token": winTok,
	}); code != http.StatusForbidden {
		t.Fatalf("Layer 2: bad Origin must return 403, got %d", code)
	}

	// Layer 3: Missing UI session & window token MUST be rejected (403).
	if code := postApprove(map[string]any{"approved": true, "nonce": nonce}, map[string]string{
		"Origin": srv.URL,
	}); code != http.StatusForbidden {
		t.Fatalf("Layer 3: missing token/cookie must return 403, got %d", code)
	}

	// Layer 4: Wrong nonce MUST be rejected (403).
	if code := postApprove(map[string]any{"approved": true, "nonce": "0000000000000000"}, map[string]string{
		"Origin":              srv.URL,
		"X-UI-Approval-Token": winTok,
	}); code != http.StatusForbidden {
		t.Fatalf("Layer 4: wrong nonce must return 403, got %d", code)
	}

	// Valid 4-layer approval succeeds (200) and writes file!
	if code := postApprove(map[string]any{"approved": true, "nonce": nonce}, map[string]string{
		"Origin":              srv.URL,
		"Sec-Fetch-Site":      "same-origin",
		"X-UI-Approval-Token": winTok,
	}); code != http.StatusOK {
		t.Fatalf("valid approval must return 200, got %d", code)
	}

	<-doneCh
	raw, err := os.ReadFile(filepath.Join(wsDir, "note.txt"))
	if err != nil || string(raw) != "approved-ok" {
		t.Fatalf("expected note.txt='approved-ok', got %q (err=%v)", string(raw), err)
	}
}

func TestApprovalOriginGuardFailClosedWithoutUIValidator(t *testing.T) {
	llm := &advCapturingLLM{}
	// Build server with uiValidator == nil (withUIValidator=false).
	srv, _, _, _ := buildAdvancedTestServer(t, llm, config.AssistantAdvancedConfig{Enabled: true}, false)

	approveURL := srv.URL + "/api/assistant/runs/run-1/approvals/ap-1"
	post := func(origin string) int {
		req, _ := http.NewRequest(http.MethodPost, approveURL, strings.NewReader(`{"approved":true,"nonce":"abc"}`))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if code := post(""); code != http.StatusForbidden {
		t.Fatalf("missing Origin must return 403 even when uiValidator is nil, got %d", code)
	}
	if code := post("http://evil.example:9999"); code != http.StatusForbidden {
		t.Fatalf("cross-origin Origin must return 403 even when uiValidator is nil, got %d", code)
	}
}
