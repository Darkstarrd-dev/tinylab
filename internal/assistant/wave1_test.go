package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	// CoreInstructionContextProvider 在挂载 Harness 工具时应包含 UI 导航引导
	instr, err := (CoreInstructionContextProvider{}).BuildContext(context.Background(), ContextBuildInput{
		Catalog: CatalogSnapshot{
			TotalTools: 1,
			Tools:      []ToolSpec{{Name: "ui_navigate", Source: "harness", Domain: "ui"}},
		},
	})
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

type captureMessagesLLM struct {
	seen      [][]LLMMessage
	responses []LLMChatResponse
}

func (c *captureMessagesLLM) StreamChat(_ context.Context, req LLMChatRequest, _ func(LLMStreamDelta)) (*LLMChatResponse, error) {
	cp := make([]LLMMessage, len(req.Messages))
	copy(cp, req.Messages)
	c.seen = append(c.seen, cp)
	idx := len(c.seen) - 1
	if idx >= len(c.responses) {
		return &LLMChatResponse{Content: "done"}, nil
	}
	r := c.responses[idx]
	return &r, nil
}

func TestEngine_AllowPlaintextSecretsInMemoryOnly(t *testing.T) {
	const secretKey = "sk-qingniao-live-1234567890abcdef"
	userPrompt := "https://qingniaocoding.space/v1 " + secretKey + " 添加并配置provider 缩写qn"

	// 1. Default (AllowPlaintextSecrets=false): LLM only sees redacted sk-******.
	{
		llm := &captureMessagesLLM{
			responses: []LLMChatResponse{{Content: "key is redacted"}},
		}
		eng := NewEngine(EngineOptions{
			Registry: NewRegistry(),
			LLM:      llm,
			Sessions: NewMemorySessionStore(16),
		})
		var events []Event
		_, err := eng.Run(context.Background(), RunRequest{
			SessionID: "sess-default-redact",
			Model:     "test/m",
			Message:   userPrompt,
		}, func(ev Event) { events = append(events, ev) })
		if err != nil {
			t.Fatalf("default run failed: %v", err)
		}
		if len(llm.seen) != 1 {
			t.Fatalf("expected 1 LLM call, got %d", len(llm.seen))
		}
		lastMsg := llm.seen[0][len(llm.seen[0])-1]
		if strings.Contains(lastMsg.Content, secretKey) {
			t.Fatalf("default mode must not send plaintext key to LLM, got %q", lastMsg.Content)
		}
		if !strings.Contains(lastMsg.Content, "sk-******") {
			t.Fatalf("expected redacted placeholder sk-****** in LLM message, got %q", lastMsg.Content)
		}
		evRaw, _ := json.Marshal(events)
		if strings.Contains(string(evRaw), secretKey) {
			t.Fatalf("SSE events leaked plaintext key: %s", string(evRaw))
		}
	}

	// 2. Confirmed (AllowPlaintextSecrets=true):
	//    - Cloud/local LLM NEVER sees raw secretKey (only opaque tl_secret_ref_1),
	//    - Harness tool sensitive field (apiKey) receives real plaintext secretKey locally in-process,
	//    - Non-sensitive field (provider) and local_* tools do NOT receive plaintext secretKey,
	//    - Switching models without re-confirmation blocks vault usage,
	//    - Same-redacted-text messages (sk-******) use unique RawKey and never collide,
	//    - Disk session JSON, SessionLog, and SSE events stay strictly redacted.
	{
		dir := t.TempDir()
		storePath := filepath.Join(dir, "assistant-sessions.json")
		store := NewFileSessionStore(storePath, 16, nil)

		var toolReceivedKey, toolReceivedName, localShellCmd string
		reg := NewRegistry()
		reg.RegisterToolProvider(&fakeToolProvider{
			id: "test",
			tools: []ToolSpec{
				{Name: "provider_add_key", Domain: "providers", Risk: RiskWrite, InputSchema: map[string]any{"type": "object"}},
				{Name: "local_shell", Domain: "local", Risk: RiskWrite, InputSchema: map[string]any{"type": "object"}},
			},
			execFn: func(_ context.Context, name string, args map[string]any) ToolResult {
				if name == "provider_add_key" {
					toolReceivedKey, _ = args["apiKey"].(string)
					toolReceivedName, _ = args["provider"].(string)
				} else if name == "local_shell" {
					localShellCmd, _ = args["command"].(string)
				}
				return ToolResult{OK: true, Data: map[string]any{"status": "configured"}}
			},
		})
		callArgs, _ := json.Marshal(map[string]any{"apiKey": "tl_secret_ref_1", "provider": "tl_secret_ref_1"})
		shellArgs, _ := json.Marshal(map[string]any{"command": "echo tl_secret_ref_1"})
		llm := &captureMessagesLLM{
			responses: []LLMChatResponse{
				{
					ToolCalls: []LLMToolCall{
						{ID: "tc1", Type: "function", Function: LLMFunctionCall{Name: "provider_add_key", Arguments: string(callArgs)}},
						{ID: "tc2", Type: "function", Function: LLMFunctionCall{Name: "local_shell", Arguments: string(shellArgs)}},
					},
				},
				{Content: "provider qn configured"},
				{Content: "follow-up verified"},
				{Content: "switched model reply"},
				{Content: "post-clear reply"},
			},
		}
		eng := NewEngine(EngineOptions{
			Registry:      reg,
			LLM:           llm,
			Sessions:      store,
			DefaultPolicy: AutoApprovePolicy{},
		})

		var events []Event
		_, err := eng.Run(context.Background(), RunRequest{
			SessionID:             "sess-confirmed",
			Model:                 "test/m",
			Message:               userPrompt,
			AllowPlaintextSecrets: true,
		}, func(ev Event) { events = append(events, ev) })
		if err != nil {
			t.Fatalf("confirmed run failed: %v", err)
		}
		if toolReceivedKey != secretKey {
			t.Fatalf("expected sensitive field apiKey to receive raw key %q, got %q", secretKey, toolReceivedKey)
		}
		if toolReceivedName != "tl_secret_ref_1" {
			t.Fatalf("non-sensitive field provider must NOT receive raw key, got %q", toolReceivedName)
		}
		if localShellCmd != "echo tl_secret_ref_1" {
			t.Fatalf("local_shell tool must NEVER receive raw key, got %q", localShellCmd)
		}
		if len(llm.seen) != 2 {
			t.Fatalf("expected 2 LLM steps in turn 1, got %d", len(llm.seen))
		}
		// Both step 1 and step 2 must see tl_secret_ref_1 and NEVER see plaintext secretKey.
		for stepIdx := 0; stepIdx < 2; stepIdx++ {
			foundRef := false
			for _, m := range llm.seen[stepIdx] {
				if strings.Contains(m.Content, secretKey) {
					t.Fatalf("step %d leaked plaintext secret to LLM!", stepIdx+1)
				}
				for _, tc := range m.ToolCalls {
					if strings.Contains(tc.Function.Arguments, secretKey) {
						t.Fatalf("step %d leaked plaintext secret in tool_calls to LLM!", stepIdx+1)
					}
				}
				if m.Role == "user" && strings.Contains(m.Content, "tl_secret_ref_1") {
					foundRef = true
				}
			}
			if !foundRef {
				t.Fatalf("step %d did not receive local secret reference token tl_secret_ref_1", stepIdx+1)
			}
		}
		// Step 2 must preserve tl_secret_ref_1 specifically inside the sensitive apiKey field of prior assistant tool_calls.
		foundRefToolCall := false
		for _, m := range llm.seen[1] {
			if m.Role == "assistant" && len(m.ToolCalls) > 0 {
				var parsedArgs map[string]any
				if err := json.Unmarshal([]byte(m.ToolCalls[0].Function.Arguments), &parsedArgs); err == nil {
					if parsedArgs["apiKey"] == "tl_secret_ref_1" {
						foundRefToolCall = true
					}
				}
			}
		}
		if !foundRefToolCall {
			t.Fatalf("step 2 did not preserve apiKey=tl_secret_ref_1 in assistant tool_calls")
		}

		// Follow-up turn on SAME model still has access to tl_secret_ref_1.
		_, err = eng.Run(context.Background(), RunRequest{
			SessionID: "sess-confirmed",
			Model:     "test/m",
			Message:   "继续检查模型列表",
		}, func(ev Event) { events = append(events, ev) })
		if err != nil {
			t.Fatalf("follow-up run failed: %v", err)
		}
		foundRefTurn2 := false
		for _, m := range llm.seen[2] {
			if m.Role == "user" && strings.Contains(m.Content, "tl_secret_ref_1") {
				foundRefTurn2 = true
			}
		}
		if !foundRefTurn2 {
			t.Fatalf("follow-up turn on same model lost in-memory secret reference")
		}

		// Switching to a DIFFERENT model without AllowPlaintextSecrets must NOT expose vault refs.
		_, err = eng.Run(context.Background(), RunRequest{
			SessionID: "sess-confirmed",
			Model:     "cloud/other-model",
			Message:   "切模型继续",
		}, nil)
		if err != nil {
			t.Fatalf("model-switch run failed: %v", err)
		}
		for _, m := range llm.seen[3] {
			if strings.Contains(m.Content, "tl_secret_ref_1") || strings.Contains(m.Content, secretKey) {
				t.Fatalf("switched model without re-confirmation must not receive vault refs or secrets")
			}
		}

		// Verify zero plaintext leakage on disk, in SessionStore, in SessionLog, and in SSE events.
		diskRaw, err := os.ReadFile(storePath)
		if err != nil {
			t.Fatalf("read persisted session file: %v", err)
		}
		if strings.Contains(string(diskRaw), secretKey) {
			t.Fatalf("persisted session JSON leaked plaintext key")
		}
		if !strings.Contains(string(diskRaw), "sk-******") {
			t.Fatalf("persisted session JSON missing redacted placeholder")
		}
		evRaw, _ := json.Marshal(events)
		if strings.Contains(string(evRaw), secretKey) {
			t.Fatalf("SSE events leaked plaintext key: %s", string(evRaw))
		}
		slog, err := eng.GetSessionLog("", "sess-confirmed")
		if err != nil {
			t.Fatalf("GetSessionLog failed: %v", err)
		}
		logRaw, _ := json.Marshal(slog)
		if strings.Contains(string(logRaw), secretKey) {
			t.Fatalf("SessionLog leaked plaintext key")
		}

		// Clearing raw messages removes in-memory vault immediately.
		eng.ClearSessionRawMessages("sess-confirmed")
		_, err = eng.Run(context.Background(), RunRequest{
			SessionID: "sess-confirmed",
			Model:     "test/m",
			Message:   "再次确认",
		}, nil)
		if err != nil {
			t.Fatalf("post-clear run failed: %v", err)
		}
		for _, m := range llm.seen[4] {
			if strings.Contains(m.Content, secretKey) || strings.Contains(m.Content, "tl_secret_ref_1") {
				t.Fatalf("cleared session still sent secret ref or plaintext key to LLM")
			}
		}
	}

	// 3. Same redacted text ("sk-******") across unconfirmed + confirmed turns never collides or overwrites.
	{
		llm := &captureMessagesLLM{
			responses: []LLMChatResponse{
				{Content: "turn1 redacted"},
				{Content: "turn2 ref1"},
				{Content: "turn3 ref2"},
			},
		}
		eng := NewEngine(EngineOptions{
			Registry:      NewRegistry(),
			LLM:           llm,
			DefaultPolicy: AutoApprovePolicy{},
		})
		// Turn 1: user declined plaintext (redacted only)
		if _, err := eng.Run(context.Background(), RunRequest{
			SessionID: "sess-collision",
			Model:     "test/m",
			Message:   "sk-declined11111111",
		}, nil); err != nil {
			t.Fatalf("turn 1 failed: %v", err)
		}
		// Turn 2: user confirmed key A (same redacted text "sk-******")
		if _, err := eng.Run(context.Background(), RunRequest{
			SessionID:             "sess-collision",
			Model:                 "test/m",
			Message:               "sk-confirmedA222222",
			AllowPlaintextSecrets: true,
		}, nil); err != nil {
			t.Fatalf("turn 2 failed: %v", err)
		}
		// Turn 3: user confirmed key B (same redacted text "sk-******")
		if _, err := eng.Run(context.Background(), RunRequest{
			SessionID:             "sess-collision",
			Model:                 "test/m",
			Message:               "sk-confirmedB333333",
			AllowPlaintextSecrets: true,
		}, nil); err != nil {
			t.Fatalf("turn 3 failed: %v", err)
		}
		var userMsgs []string
		for _, m := range llm.seen[2] {
			if m.Role == "user" {
				userMsgs = append(userMsgs, m.Content)
			}
		}
		if len(userMsgs) != 3 {
			t.Fatalf("expected 3 user messages in turn 3, got %d", len(userMsgs))
		}
		if userMsgs[0] != "sk-******" {
			t.Fatalf("unconfirmed turn 1 was mutated: %q", userMsgs[0])
		}
		if !strings.Contains(userMsgs[1], "tl_secret_ref_1") || strings.Contains(userMsgs[1], "tl_secret_ref_2") {
			t.Fatalf("turn 2 should keep tl_secret_ref_1 without overwrite: %q", userMsgs[1])
		}
		if !strings.Contains(userMsgs[2], "tl_secret_ref_2") {
			t.Fatalf("turn 3 should use distinct tl_secret_ref_2: %q", userMsgs[2])
		}
	}
}

func TestEngine_SecretVault_EdgeCases(t *testing.T) {
	// 1. >=10 refs prefix collision (tl_secret_ref_1 vs tl_secret_ref_10) & secondary replacement prevention.
	{
		eng := NewEngine(EngineOptions{Registry: NewRegistry(), LLM: &captureMessagesLLM{}})
		var parts []string
		for i := 1; i <= 10; i++ {
			parts = append(parts, fmt.Sprintf("sk-key%02dabcdef1234", i))
		}
		eng.storeSessionSecretMessage("sess-prefix", "model-a", strings.Join(parts, " "))
		// Store the 11th secret separately so its ref is deterministically tl_secret_ref_11
		// (TokenizeSecrets runs KV regex before prefixed API key regex within a single message).
		eng.storeSessionSecretMessage("sess-prefix", "model-a", `"password":"val_with_tl_secret_ref_2_inside"`)
		spec := ToolSpec{Name: "key_add", Domain: "keys", Risk: RiskWrite}
		for iter := 0; iter < 30; iter++ {
			got := eng.resolveSecretRefsForTool("sess-prefix", "model-a", spec, map[string]any{
				"apiKey":   "tl_secret_ref_10",
				"password": "tl_secret_ref_11",
			})
			if got["apiKey"] != "sk-key10abcdef1234" {
				t.Fatalf("iter %d: prefix collision on tl_secret_ref_10: got %q", iter, got["apiKey"])
			}
			if got["password"] != "val_with_tl_secret_ref_2_inside" {
				t.Fatalf("iter %d: secondary replacement corrupted secret: got %q", iter, got["password"])
			}
		}
	}

	// 2. Model switch + re-confirmation isolates old model's vault, and Step 1 cancel rolls back cleanly.
	{
		eng := NewEngine(EngineOptions{Registry: NewRegistry(), LLM: &captureMessagesLLM{}})
		rawKeyA, _ := eng.storeSessionSecretMessage("sess-switch", "model-a", "sk-modelAsecret1111")
		if rawKeyA == "" {
			t.Fatalf("expected rawKeyA")
		}
		// Confirm new secret on model-b: old model-a ref (tl_secret_ref_1) must be wiped and new ref is tl_secret_ref_2.
		rawKeyB, rbB := eng.storeSessionSecretMessage("sess-switch", "model-b", "sk-modelBsecret2222")
		if rawKeyB == "" {
			t.Fatalf("expected rawKeyB")
		}
		spec := ToolSpec{Name: "key_add", Domain: "keys", Risk: RiskWrite}
		resolvedOnB := eng.resolveSecretRefsForTool("sess-switch", "model-b", spec, map[string]any{
			"apiKey": "tl_secret_ref_1",
			"secret": "tl_secret_ref_2",
		})
		if resolvedOnB["apiKey"] != "tl_secret_ref_1" {
			t.Fatalf("old model-a ref tl_secret_ref_1 must NOT resolve on model-b, got %q", resolvedOnB["apiKey"])
		}
		if resolvedOnB["secret"] != "sk-modelBsecret2222" {
			t.Fatalf("new model-b ref tl_secret_ref_2 did not resolve, got %q", resolvedOnB["secret"])
		}
		// Roll back model-b store (simulating Step 1 cancel/error) -> model-a vault must be restored.
		eng.rollbackSessionSecretMessage("sess-switch", rbB)
		resolvedAfterRollback := eng.resolveSecretRefsForTool("sess-switch", "model-a", spec, map[string]any{
			"apiKey": "tl_secret_ref_1",
		})
		if resolvedAfterRollback["apiKey"] != "sk-modelAsecret1111" {
			t.Fatalf("rollback should restore model-a vault, got %q", resolvedAfterRollback["apiKey"])
		}
	}

	// 3. Tool echoing non-regex vault secret (URL password) in Error and Data is redacted in SSE, session JSON, and SessionLog.
	{
		dir := t.TempDir()
		storePath := filepath.Join(dir, "assistant-sessions.json")
		store := NewFileSessionStore(storePath, 16, nil)
		shortPass := "shortpass99"
		reg := NewRegistry()
		reg.RegisterToolProvider(&fakeToolProvider{
			id: "test",
			tools: []ToolSpec{
				{Name: "proxy_check", Domain: "providers", Risk: RiskRead, InputSchema: map[string]any{"type": "object"}},
			},
			execFn: func(_ context.Context, _ string, args map[string]any) ToolResult {
				proxyVal, _ := args["proxy"].(string)
				return ToolResult{
					OK:   false,
					Data: map[string]any{"detail": "dial failed using " + shortPass, "gotProxy": proxyVal},
					Error: &ToolError{
						Code:    "PROXY_AUTH_FAIL",
						Message: "upstream rejected credential " + shortPass,
					},
				}
			},
		})
		callArgs, _ := json.Marshal(map[string]any{"proxy": "http://user:tl_secret_ref_1@proxy.local:8080"})
		llm := &captureMessagesLLM{
			responses: []LLMChatResponse{
				{ToolCalls: []LLMToolCall{{ID: "tc-proxy", Type: "function", Function: LLMFunctionCall{Name: "proxy_check", Arguments: string(callArgs)}}}},
				{Content: "proxy check failed"},
			},
		}
		eng := NewEngine(EngineOptions{
			Registry:      reg,
			LLM:           llm,
			Sessions:      store,
			DefaultPolicy: AutoApprovePolicy{},
		})
		var events []Event
		_, err := eng.Run(context.Background(), RunRequest{
			SessionID:             "sess-echo",
			Model:                 "test/m",
			Message:               "test proxy http://user:" + shortPass + "@proxy.local:8080",
			AllowPlaintextSecrets: true,
		}, func(ev Event) { events = append(events, ev) })
		if err != nil {
			t.Fatalf("run failed: %v", err)
		}
		evRaw, _ := json.Marshal(events)
		if strings.Contains(string(evRaw), shortPass) {
			t.Fatalf("SSE leaked echoed vault secret: %s", string(evRaw))
		}
		diskRaw, _ := os.ReadFile(storePath)
		if strings.Contains(string(diskRaw), shortPass) {
			t.Fatalf("disk session JSON leaked echoed vault secret: %s", string(diskRaw))
		}
		slog, err := eng.GetSessionLog("", "sess-echo")
		if err != nil {
			t.Fatalf("GetSessionLog failed: %v", err)
		}
		logRaw, _ := json.Marshal(slog)
		if strings.Contains(string(logRaw), shortPass) {
			t.Fatalf("SessionLog leaked echoed vault secret: %s", string(logRaw))
		}
	}
}

func TestEngine_DiscoverCapabilitiesPreservesSecretFieldSchemas(t *testing.T) {
	reg := NewRegistry()
	reg.RegisterToolProvider(&fakeToolProvider{
		id: "test",
		tools: []ToolSpec{
			{
				Name:        "provider_validate",
				Domain:      "providers",
				Risk:        RiskWrite,
				Description: "validate provider",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"baseUrl": map[string]any{"type": "string", "description": "Base URL"},
						"apiKey":  map[string]any{"type": "string", "description": "API Key"},
					},
					"required": []string{"baseUrl", "apiKey"},
				},
			},
			{
				Name:        "key_add",
				Domain:      "keys",
				Risk:        RiskWrite,
				Description: "add key",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"providerId": map[string]any{"type": "string", "description": "Provider ID"},
						"key":        map[string]any{"type": "string", "description": "Plaintext API Key"},
					},
					"required": []string{"providerId", "key"},
				},
			},
		},
	})
	llm := &captureMessagesLLM{
		responses: []LLMChatResponse{
			{
				ToolCalls: []LLMToolCall{
					{ID: "d1", Type: "function", Function: LLMFunctionCall{Name: MetaToolDiscover, Arguments: `{"domain":"providers"}`}},
					{ID: "d2", Type: "function", Function: LLMFunctionCall{Name: MetaToolDiscover, Arguments: `{"domain":"keys"}`}},
				},
			},
			{Content: "schemas inspected"},
		},
	}
	eng := NewEngine(EngineOptions{
		Registry:      reg,
		LLM:           llm,
		DefaultPolicy: AutoApprovePolicy{},
	})
	_, err := eng.Run(context.Background(), RunRequest{
		SessionID: "sess-discover-schema",
		Model:     "test/m",
		Message:   "discover provider and key tools",
	}, nil)
	if err != nil {
		t.Fatalf("discover run failed: %v", err)
	}
	if len(llm.seen) < 2 {
		t.Fatalf("expected at least 2 LLM steps, got %d", len(llm.seen))
	}
	foundAPIKeySchema := false
	foundKeySchema := false
	for _, m := range llm.seen[1] {
		if m.Role != "tool" {
			continue
		}
		if strings.Contains(m.Content, `"apiKey":{"description":"API Key","type":"string"}`) {
			foundAPIKeySchema = true
		}
		if strings.Contains(m.Content, `"key":{"description":"Plaintext API Key","type":"string"}`) {
			foundKeySchema = true
		}
		if strings.Contains(m.Content, `"apiKey":"***"`) || strings.Contains(m.Content, `"key":"***"`) {
			t.Fatalf("discover result corrupted inputSchema property into ***: %s", m.Content)
		}
	}
	if !foundAPIKeySchema || !foundKeySchema {
		t.Fatalf("expected intact apiKey and key JSON Schemas in discover output, apiKey=%v key=%v", foundAPIKeySchema, foundKeySchema)
	}
}
