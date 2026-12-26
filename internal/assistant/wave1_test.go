package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/harness"
)

func TestFileSessionStore_PersistReloadAndCorruptFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "assistant-sessions.json")

	store := NewFileSessionStore(path, 64, nil)
	sess := store.GetOrCreate("sess-test-1")
	sess.Model = "alpha/gpt-4o"
	sess.ActiveDomains["ui"] = true
	sess.Messages = []LLMMessage{
		{Role: "user", Content: "打开监控页面"},
		{Role: "assistant", Content: "已打开监控页面"},
	}
	store.Save(sess)

	// 确认磁盘文件存在并可重新加载
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected persisted session file at %s: %v", path, err)
	}
	reloaded := NewFileSessionStore(path, 64, nil)
	got, ok := reloaded.Get("sess-test-1")
	if !ok {
		t.Fatal("expected session to survive reload")
	}
	if got.Model != "alpha/gpt-4o" || len(got.Messages) != 2 || !got.ActiveDomains["ui"] {
		t.Fatalf("unexpected reloaded session: %+v", got)
	}

	// 损坏 JSON 降级为空存储并生成 .corrupt 备份
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := NewFileSessionStore(corruptPath, 64, nil)
	if len(fallback.List()) != 0 {
		t.Fatalf("expected empty store after corrupt fallback, got %d sessions", len(fallback.List()))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	foundBackup := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "corrupt.json.corrupt.") {
			foundBackup = true
			break
		}
	}
	if !foundBackup {
		t.Fatal("expected corrupt session file to be backed up with .corrupt suffix")
	}
}

func TestEngine_SanitizesSensitiveArgsInEventsAndHistory(t *testing.T) {
	const (
		secretAPIKey   = "sk-super-secret-apikey-999"
		secretPassword = "my-ultra-secret-password-888"
		secretToken    = "tok-ultra-secret-777"
	)

	reg := NewRegistry()
	reg.RegisterToolProvider(&fakeToolProvider{
		id: "test",
		tools: []ToolSpec{
			{Name: "secret_write", Domain: "keys", Risk: RiskWrite, InputSchema: map[string]any{"type": "object"}},
		},
		execFn: func(_ context.Context, _ string, args map[string]any) ToolResult {
			// 工具真实执行时仍应收到原始参数
			if args["apiKey"] != secretAPIKey {
				t.Errorf("tool execution should receive raw apiKey, got %v", args["apiKey"])
			}
			return ToolResult{OK: true, Data: map[string]any{"token": secretToken, "status": "ok"}}
		},
	})

	callArgs, _ := json.Marshal(map[string]any{
		"apiKey":   secretAPIKey,
		"password": secretPassword,
		"nested":   map[string]any{"token": secretToken},
	})

	llm := &wave1ScriptedLLM{
		responses: []LLMChatResponse{
			{
				ToolCalls: []LLMToolCall{
					{ID: "c1", Type: "function", Function: LLMFunctionCall{Name: "secret_write", Arguments: string(callArgs)}},
				},
			},
			{Content: "done"},
		},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "assistant-sessions.json")
	store := NewFileSessionStore(path, 64, nil)
	eng := NewEngine(EngineOptions{
		Registry:      reg,
		LLM:           llm,
		Sessions:      store,
		DefaultPolicy: AutoApprovePolicy{},
	})

	var events []Event
	_, err := eng.Run(context.Background(), RunRequest{
		SessionID: "sess-sec",
		Model:     "test/m",
		Message:   "add key",
	}, func(ev Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("eng.Run failed: %v", err)
	}

	// 检查 SSE 事件无明文泄露
	evRaw, _ := json.Marshal(events)
	evStr := string(evRaw)
	for _, secret := range []string{secretAPIKey, secretPassword} {
		if strings.Contains(evStr, secret) {
			t.Fatalf("SSE events leaked secret %q: %s", secret, evStr)
		}
	}

	// 检查持久化文件无明文泄露
	diskBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	diskStr := string(diskBytes)
	for _, secret := range []string{secretAPIKey, secretPassword, secretToken} {
		if strings.Contains(diskStr, secret) {
			t.Fatalf("persisted session file leaked secret %q: %s", secret, diskStr)
		}
	}
}

func TestHarnessProvider_UIDomainClassification(t *testing.T) {
	for _, name := range []string{"ui_catalog", "ui_state", "ui_navigate", "ui_modal"} {
		if d := classifyHarnessDomain(name); d != "ui" {
			t.Errorf("classifyHarnessDomain(%q) = %q, want ui", name, d)
		}
	}
	// CoreInstructionContextProvider 应包含 UI 导航引导
	instr, err := (CoreInstructionContextProvider{}).BuildContext(context.Background(), ContextBuildInput{})
	if err != nil || !strings.Contains(instr, "ui_navigate") || !strings.Contains(instr, "ui_modal") {
		t.Fatalf("CoreInstructionContextProvider missing UI guidance: %q (err=%v)", instr, err)
	}
	// 确保 SanitizeArgsPreview 正常导出可用
	out := harness.SanitizeArgsPreview(map[string]any{"apiKey": "sk-123"}).(map[string]any)
	if out["apiKey"] != "***" {
		t.Fatalf("expected sanitized apiKey=***, got %v", out["apiKey"])
	}
}

type fakeToolProvider struct {
	id     string
	tools  []ToolSpec
	execFn func(context.Context, string, map[string]any) ToolResult
}

func (p *fakeToolProvider) ID() string                       { return p.id }
func (p *fakeToolProvider) Tools(context.Context) []ToolSpec { return p.tools }
func (p *fakeToolProvider) Execute(ctx context.Context, name string, args map[string]any) ToolResult {
	return p.execFn(ctx, name, args)
}

type wave1ScriptedLLM struct {
	idx       int
	responses []LLMChatResponse
}

func (s *wave1ScriptedLLM) StreamChat(_ context.Context, _ LLMChatRequest, _ func(LLMStreamDelta)) (*LLMChatResponse, error) {
	if s.idx >= len(s.responses) {
		return &LLMChatResponse{Content: "done"}, nil
	}
	r := s.responses[s.idx]
	s.idx++
	return &r, nil
}
