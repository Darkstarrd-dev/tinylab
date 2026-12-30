package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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

func TestSessionLogEndpointsAndIDOR(t *testing.T) {
	exportDir := filepath.Join(t.TempDir(), assistant.SessionLogsDirName)
	llm := &apiScriptedLLM{
		steps: []*assistant.LLMChatResponse{
			{Content: "hello from model", Reasoning: "thinking", FinishReason: "stop"},
		},
	}
	reg := assistant.NewRegistry()
	hp := assistant.NewHarnessToolProvider(apiFakeHarness{})
	reg.RegisterToolProvider(hp)
	reg.RegisterResourceProvider(hp)
	eng := assistant.NewEngine(assistant.EngineOptions{
		Registry:  reg,
		LLM:       llm,
		Approvals: assistant.NewApprovalBroker(5 * time.Second),
		ExportDir: exportDir,
	})
	h := NewHandler(nil, eng)
	r := chi.NewRouter()
	r.Route("/api/assistant", h.Register)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	jarA, _ := cookiejar.New(nil)
	clientA := &http.Client{Jar: jarA}
	jarB, _ := cookiejar.New(nil)
	clientB := &http.Client{Jar: jarB}

	// Owner A runs a chat turn to generate an in-memory SessionLog
	runBody, _ := json.Marshal(map[string]any{"model": "test/m1", "message": "hi there"})
	runResp, err := clientA.Post(srv.URL+"/api/assistant/runs", "application/json", bytes.NewReader(runBody))
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs failed: err=%v resp=%v", err, runResp)
	}
	var sessionID string
	sc := bufio.NewScanner(runResp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev assistant.Event
		if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &ev) == nil && ev.SessionID != "" {
			sessionID = ev.SessionID
		}
	}
	runResp.Body.Close()
	if sessionID == "" {
		t.Fatal("failed to capture sessionId from SSE")
	}

	// 1. GET /sessions/{id}/log (JSON & Markdown)
	logJSONResp, err := clientA.Get(srv.URL + "/api/assistant/sessions/" + sessionID + "/log")
	if err != nil || logJSONResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /log json failed: err=%v resp=%v", err, logJSONResp)
	}
	var gotEnv struct {
		SessionLog assistant.SessionLog `json:"sessionLog"`
		Partial    bool                 `json:"partial"`
	}
	if err := json.NewDecoder(logJSONResp.Body).Decode(&gotEnv); err != nil {
		t.Fatalf("decode log json: %v", err)
	}
	logJSONResp.Body.Close()
	if gotEnv.SessionLog.SessionID != sessionID || len(gotEnv.SessionLog.Runs) != 1 || gotEnv.Partial {
		t.Errorf("unexpected json log: %+v", gotEnv)
	}

	logMDResp, err := clientA.Get(srv.URL + "/api/assistant/sessions/" + sessionID + "/log?format=markdown")
	if err != nil || logMDResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /log markdown failed: err=%v resp=%v", err, logMDResp)
	}
	var gotMD struct {
		Markdown string `json:"markdown"`
		Partial  bool   `json:"partial"`
	}
	if err := json.NewDecoder(logMDResp.Body).Decode(&gotMD); err != nil {
		t.Fatalf("decode log markdown json: %v", err)
	}
	logMDResp.Body.Close()
	if !strings.HasPrefix(gotMD.Markdown, "---\n") {
		t.Errorf("expected markdown frontmatter, got %q", gotMD.Markdown[:min(40, len(gotMD.Markdown))])
	}

	// 2. POST /sessions/{id}/log/save (atomic write, zero host absolute path leak)
	saveResp, err := clientA.Post(srv.URL+"/api/assistant/sessions/"+sessionID+"/log/save", "application/json", nil)
	if err != nil || saveResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /log/save failed: err=%v resp=%v", err, saveResp)
	}
	var saved assistant.SavedSessionLogInfo
	if err := json.NewDecoder(saveResp.Body).Decode(&saved); err != nil {
		t.Fatalf("decode save info: %v", err)
	}
	saveResp.Body.Close()
	if !strings.HasPrefix(saved.RelativePath, assistant.SessionLogsDirName+"/") || strings.Contains(saved.RelativePath, exportDir) {
		t.Errorf("invalid saved relativePath: %+v", saved)
	}
	if _, err := os.Stat(filepath.Join(exportDir, saved.FileName)); err != nil {
		t.Errorf("expected exported file on disk: %v", err)
	}

	// 3. POST /sessions/{id}/analyze (uses requested model, zero LLM calls, SummaryOnly without content)
	callsBefore := llm.calls
	anResp, err := clientA.Post(srv.URL+"/api/assistant/sessions/"+sessionID+"/analyze", "application/json", strings.NewReader(`{"model":"custom/diag-model"}`))
	if err != nil || anResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /analyze failed: err=%v resp=%v", err, anResp)
	}
	var diagDetail assistant.SessionDetail
	if err := json.NewDecoder(anResp.Body).Decode(&diagDetail); err != nil {
		t.Fatalf("decode analyze detail: %v", err)
	}
	anResp.Body.Close()
	if diagDetail.Model != "custom/diag-model" {
		t.Errorf("diag model = %q, want custom/diag-model", diagDetail.Model)
	}
	if diagDetail.AttachedContext == nil || diagDetail.AttachedContext.SourceSessionID != sessionID {
		t.Fatalf("missing attachedContext: %+v", diagDetail.AttachedContext)
	}
	if diagDetail.AttachedContext.Content != "" {
		t.Error("SessionDetail API must return SummaryOnly without raw content")
	}
	if llm.calls != callsBefore {
		t.Errorf("POST /analyze must not call LLM: before=%d after=%d", callsBefore, llm.calls)
	}

	// 4. Cross-owner IDOR checks: Owner B must receive 404 on all 3 endpoints
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/assistant/sessions/" + sessionID + "/log"},
		{http.MethodPost, "/api/assistant/sessions/" + sessionID + "/log/save"},
		{http.MethodPost, "/api/assistant/sessions/" + sessionID + "/analyze"},
	} {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, nil)
		resp, err := clientB.Do(req)
		if err != nil {
			t.Fatalf("owner B %s %s error: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("owner B %s %s status = %d, want 404", tc.method, tc.path, resp.StatusCode)
		}
	}

	// 5. DELETE /sessions/{id} clears in-memory SessionLog
	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/assistant/sessions/"+sessionID, nil)
	delResp, err := clientA.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /sessions/{id} failed: err=%v resp=%v", err, delResp)
	}
	delResp.Body.Close()
	if eng.Logs().HasFullLog("", sessionID) {
		t.Error("expected in-memory SessionLog to be deleted on DELETE /sessions/{id}")
	}
}

type apiStaticPetResolver map[string]assistant.PetRuntimeProfile

func (r apiStaticPetResolver) ResolvePetProfile(id string) assistant.PetRuntimeProfile {
	if p, ok := r[assistant.NormalizePetInstanceID(id)]; ok {
		return p
	}
	return assistant.PetRuntimeProfile{InstanceID: assistant.NormalizePetInstanceID(id)}
}

func TestPetIsolationEndpoints(t *testing.T) {
	reg := assistant.NewRegistry()
	hp := assistant.NewHarnessToolProvider(apiFakeHarness{})
	reg.RegisterToolProvider(hp)
	reg.RegisterResourceProvider(hp)
	eng := assistant.NewEngine(assistant.EngineOptions{
		Registry: reg,
		LLM:      &apiScriptedLLM{steps: []*assistant.LLMChatResponse{{Content: "hi"}}},
		PetProfiles: apiStaticPetResolver{
			"default": {InstanceID: "default", Name: "Main", HarnessEnabled: true},
			"chat-2":  {InstanceID: "chat-2", Name: "Mochi", HarnessEnabled: false, WebSearchEnabled: false},
		},
	})
	h := NewHandler(nil, eng)
	r := chi.NewRouter()
	r.Route("/api/assistant", h.Register)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// 1. POST /sessions 绑定 petInstanceId=chat-2
	sResp, err := client.Post(srv.URL+"/api/assistant/sessions", "application/json", strings.NewReader(`{"id":"s-chat2","petInstanceId":"chat-2"}`))
	if err != nil || sResp.StatusCode != http.StatusOK {
		t.Fatalf("create chat-2 session failed: err=%v resp=%v", err, sResp)
	}
	sResp.Body.Close()

	// 2. GET /sessions?petInstanceId=chat-2 只返回 chat-2 的会话
	lResp, err := client.Get(srv.URL + "/api/assistant/sessions?petInstanceId=chat-2")
	if err != nil || lResp.StatusCode != http.StatusOK {
		t.Fatalf("list chat-2 sessions failed: err=%v resp=%v", err, lResp)
	}
	var listBody struct {
		Sessions []assistant.SessionSummary `json:"sessions"`
	}
	_ = json.NewDecoder(lResp.Body).Decode(&listBody)
	lResp.Body.Close()
	if len(listBody.Sessions) != 1 || listBody.Sessions[0].ID != "s-chat2" {
		t.Fatalf("unexpected filtered sessions: %+v", listBody.Sessions)
	}

	// 3. 跨 Pet 复用 sessionId 拒绝 400
	xResp, err := client.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(`{"sessionId":"s-chat2","petInstanceId":"default","model":"m","message":"hijack"}`))
	if err != nil || xResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on cross-pet session reuse, got err=%v resp=%v", err, xResp)
	}
	xResp.Body.Close()

	// 4. 禁用 Harness 的 Pet 请求 advancedMode=true 返回 403
	aResp, err := client.Post(srv.URL+"/api/assistant/runs", "application/json", strings.NewReader(`{"petInstanceId":"chat-2","model":"m","message":"shell","advancedMode":true}`))
	if err != nil || aResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on disabled harness advancedMode, got err=%v resp=%v", err, aResp)
	}
	aResp.Body.Close()

	// 5. GET /capabilities?petInstanceId=chat-2 返回 0 工具
	cResp, err := client.Get(srv.URL + "/api/assistant/capabilities?petInstanceId=chat-2")
	if err != nil || cResp.StatusCode != http.StatusOK {
		t.Fatalf("get chat-2 capabilities failed: err=%v resp=%v", err, cResp)
	}
	var capSnap assistant.CatalogSnapshot
	_ = json.NewDecoder(cResp.Body).Decode(&capSnap)
	cResp.Body.Close()
	if capSnap.TotalTools != 0 || capSnap.TotalResources != 0 {
		t.Fatalf("expected 0 tools/resources for chat-2, got %+v", capSnap)
	}
}
