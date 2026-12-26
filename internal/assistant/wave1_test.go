package assistant

import (
	"context"
	"encoding/json"
	"errors"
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
	// ui_navigate / ui_modal 应映射为 RiskAction（默认 tiered 下无多余审批打断导航）
	for _, name := range []string{"ui_navigate", "ui_modal"} {
		r := classifyHarnessRisk(harness.ToolMeta{Name: name, RiskLevel: "L1_LOW"})
		if r != RiskAction {
			t.Errorf("classifyHarnessRisk(%q) = %q, want %q", name, r, RiskAction)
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

func TestEngine_RedactsMalformedArgsErrorMsgAndTextHistory(t *testing.T) {
	const (
		secretKey  = "sk-abcdef1234567890"
		secretPass = "pass999secret"
	)

	reg := NewRegistry()
	reg.RegisterToolProvider(&fakeToolProvider{
		id: "test",
		tools: []ToolSpec{
			{Name: "fail_tool", Domain: "keys", Risk: RiskRead, InputSchema: map[string]any{"type": "object"}},
		},
		execFn: func(_ context.Context, _ string, _ map[string]any) ToolResult {
			return ToolResult{
				OK: false,
				Error: &ToolError{
					Code:    "UPSTREAM_ERROR",
					Message: "failed calling http://admin:" + secretPass + "@example.com with " + secretKey,
				},
			}
		},
	})

	llm := &wave1ScriptedLLM{
		responses: []LLMChatResponse{
			{
				// 流式截断/畸形 JSON 参数
				ToolCalls: []LLMToolCall{
					{ID: "c1", Type: "function", Function: LLMFunctionCall{Name: "fail_tool", Arguments: `{"apiKey":"` + secretKey}},
				},
			},
			{
				Content:   "echo Bearer " + secretKey,
				Reasoning: "url http://u:" + secretPass + "@host.local",
			},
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
		SessionID: "sess-redact",
		Model:     "test/m",
		Message:   "use " + secretKey + " and http://u:" + secretPass + "@example.com",
	}, func(ev Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("eng.Run failed: %v", err)
	}

	// 检查 EventToolCallResult SSE 事件不泄露敏感信息
	evBytes, _ := json.Marshal(events)
	for _, s := range []string{secretKey, secretPass} {
		if strings.Contains(string(evBytes), s) {
			t.Fatalf("SSE EventToolCallResult leaked secret %q: %s", s, string(evBytes))
		}
	}

	// 检查落盘历史文件绝不含明文凭据
	diskBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	diskStr := string(diskBytes)
	for _, s := range []string{secretKey, secretPass} {
		if strings.Contains(diskStr, s) {
			t.Fatalf("persisted session leaked secret %q: %s", s, diskStr)
		}
	}
	if !strings.Contains(diskStr, "unparseable-arguments") {
		t.Fatalf("expected unparseable malformed args placeholder, got %s", diskStr)
	}

	// 校验 SessionSummary.FirstMessage 脱敏并截断
	list := store.List()
	if len(list) != 1 || list[0].FirstMessage == "" {
		t.Fatalf("expected non-empty FirstMessage in SessionSummary, got %+v", list)
	}
	if strings.Contains(list[0].FirstMessage, secretKey) || strings.Contains(list[0].FirstMessage, secretPass) {
		t.Fatalf("FirstMessage leaked secret: %q", list[0].FirstMessage)
	}
}

func TestFileSessionStore_CrashRecoveryFromTmpAndOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "assistant-sessions.json")

	// 模拟主文件不存在、仅留有 .tmp 崩溃恢复文件
	rawTmp := `{"version":1,"sessions":[{"id":"sess-recovered","model":"m1","messages":[{"role":"user","content":"hello world"}]}]}`
	if err := os.WriteFile(path+".tmp", []byte(rawTmp), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewFileSessionStore(path, 64, nil)
	got, ok := store.Get("sess-recovered")
	if !ok || got.Model != "m1" {
		t.Fatalf("expected session recovered from .tmp, got %+v ok=%v", got, ok)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("expected .tmp cleaned up after recovery")
	}

	// 重复覆盖写入保持数据一致
	got.Model = "m2"
	store.Save(got)
	reloaded := NewFileSessionStore(path, 64, nil)
	got2, ok := reloaded.Get("sess-recovered")
	if !ok || got2.Model != "m2" {
		t.Fatalf("expected overwritten model=m2, got %+v ok=%v", got2, ok)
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

type failingHook struct {
	BaseHook
	beforeTurnErr     error
	beforeToolCallErr error
}

func (h failingHook) ID() string { return "failing_hook" }
func (h failingHook) BeforeTurn(context.Context, *TurnContext) error {
	return h.beforeTurnErr
}
func (h failingHook) BeforeToolCall(context.Context, *ToolCallContext) error {
	return h.beforeToolCallErr
}

type errLLM struct{ err error }

func (e errLLM) StreamChat(context.Context, LLMChatRequest, func(LLMStreamDelta)) (*LLMChatResponse, error) {
	return nil, e.err
}

func TestEngine_RedactsRejectionAndErrorBranches(t *testing.T) {
	const (
		secretKey  = "sk-branchsecret123456"
		secretPass = "branchPass999"
	)
	rawErrMsg := "auth failed with " + secretKey + " and http://u:" + secretPass + "@host.local"

	assertNoSecret := func(label string, evs []Event, summary *RunSummary) {
		t.Helper()
		raw, _ := json.Marshal(evs)
		for _, s := range []string{secretKey, secretPass} {
			if strings.Contains(string(raw), s) {
				t.Fatalf("%s: SSE leaked secret %q: %s", label, s, string(raw))
			}
			if summary != nil && strings.Contains(summary.Error, s) {
				t.Fatalf("%s: summary.Error leaked secret %q: %q", label, s, summary.Error)
			}
		}
	}

	// 1. BeforeTurn 错误分支
	{
		reg := NewRegistry()
		eng := NewEngine(EngineOptions{
			Registry: reg,
			LLM:      &wave1ScriptedLLM{},
			Sessions: NewMemorySessionStore(16),
			Hooks:    []Hook{failingHook{beforeTurnErr: errors.New(rawErrMsg)}},
		})
		var evs []Event
		summary, _ := eng.Run(context.Background(), RunRequest{SessionID: "s1", Model: "m"}, func(ev Event) { evs = append(evs, ev) })
		assertNoSecret("BeforeTurn", evs, summary)
	}

	// 2. StreamChat 错误分支
	{
		reg := NewRegistry()
		eng := NewEngine(EngineOptions{
			Registry: reg,
			LLM:      errLLM{err: errors.New(rawErrMsg)},
			Sessions: NewMemorySessionStore(16),
		})
		var evs []Event
		summary, _ := eng.Run(context.Background(), RunRequest{SessionID: "s2", Model: "m", Message: "hi"}, func(ev Event) { evs = append(evs, ev) })
		assertNoSecret("StreamChat", evs, summary)
	}

	// 3. BeforeToolCall Hook 拒绝分支
	{
		reg := NewRegistry()
		reg.RegisterToolProvider(&fakeToolProvider{
			id:    "t",
			tools: []ToolSpec{{Name: "read_x", Domain: "keys", Risk: RiskRead, InputSchema: map[string]any{"type": "object"}}},
			execFn: func(context.Context, string, map[string]any) ToolResult {
				return ToolResult{OK: true}
			},
		})
		llm := &wave1ScriptedLLM{responses: []LLMChatResponse{
			{ToolCalls: []LLMToolCall{{ID: "c1", Type: "function", Function: LLMFunctionCall{Name: "read_x", Arguments: `{}`}}}},
			{Content: "done"},
		}}
		eng := NewEngine(EngineOptions{
			Registry:      reg,
			LLM:           llm,
			Sessions:      NewMemorySessionStore(16),
			DefaultPolicy: AutoApprovePolicy{},
			Hooks:         []Hook{failingHook{beforeToolCallErr: errors.New(rawErrMsg)}},
		})
		var evs []Event
		summary, err := eng.Run(context.Background(), RunRequest{SessionID: "s3", Model: "m", Message: "go"}, func(ev Event) { evs = append(evs, ev) })
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		assertNoSecret("BeforeToolCall", evs, summary)
	}

	// 4. 审批拒绝分支（Reason 含敏感凭据）
	{
		reg := NewRegistry()
		reg.RegisterToolProvider(&fakeToolProvider{
			id:    "t",
			tools: []ToolSpec{{Name: "write_x", Domain: "keys", Risk: RiskWrite, InputSchema: map[string]any{"type": "object"}}},
			execFn: func(context.Context, string, map[string]any) ToolResult {
				return ToolResult{OK: true}
			},
		})
		broker := NewApprovalBroker(0)
		llm := &wave1ScriptedLLM{responses: []LLMChatResponse{
			{ToolCalls: []LLMToolCall{{ID: "c1", Type: "function", Function: LLMFunctionCall{Name: "write_x", Arguments: `{}`}}}},
			{Content: "done"},
		}}
		eng := NewEngine(EngineOptions{
			Registry:      reg,
			LLM:           llm,
			Sessions:      NewMemorySessionStore(16),
			DefaultPolicy: TieredPolicy{},
			Approvals:     broker,
		})
		var evs []Event
		summary, err := eng.Run(context.Background(), RunRequest{SessionID: "s4", Model: "m", Message: "go"}, func(ev Event) {
			evs = append(evs, ev)
			if ev.Type == EventApprovalRequired {
				aprID, _ := ev.Data["approvalId"].(string)
				go func() {
					_ = broker.Resolve(ev.RunID, aprID, ApprovalDecision{Approved: false, Reason: rawErrMsg})
				}()
			}
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		assertNoSecret("ApprovalReject", evs, summary)
	}
}
