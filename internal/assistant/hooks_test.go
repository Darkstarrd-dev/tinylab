package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestResultBudgetHookPreservesControlFieldsUnderJSONEscaping(t *testing.T) {
	hook := ResultBudgetHook{MaxBytes: 32 * 1024}

	// ~28 KiB of '<', '>', '&' which expands >3x under encoding/json HTML escaping.
	heavyHTML := strings.Repeat("<a>&</a>", 3500) // 28,000 bytes raw, >90 KB when JSON-escaped

	// 1. local_read: nextOffset, truncated, totalLines must survive intact.
	readRes := &ToolResult{
		OK: true,
		Data: map[string]any{
			"path":       "sample.html",
			"content":    heavyHTML,
			"truncated":  true,
			"nextOffset": 42,
			"totalLines": 1000,
		},
		Metadata: map[string]any{
			"budgetManaged": true,
		},
	}
	hook.AfterToolCall(context.Background(), &ToolCallContext{ToolName: "local_read"}, readRes)
	if !readRes.Truncated {
		t.Fatalf("expected readRes.Truncated=true after in-place trim")
	}
	bRead, err := json.Marshal(readRes.Data)
	if err != nil {
		t.Fatalf("marshal local_read: %v", err)
	}
	if len(bRead) > 36*1024 {
		t.Fatalf("expected trimmed local_read JSON <= 36 KiB, got %d", len(bRead))
	}
	rm, ok := readRes.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map payload, got %T", readRes.Data)
	}
	if rm["nextOffset"] != 42 {
		t.Fatalf("nextOffset lost or corrupted: %v", rm["nextOffset"])
	}
	if rm["truncated"] != true {
		t.Fatalf("truncated flag lost: %v", rm["truncated"])
	}

	// 2. local_shell: overflowLogId, fullOutputPath, exitCode, truncated must survive intact.
	shellRes := &ToolResult{
		OK: true,
		Data: map[string]any{
			"output":         heavyHTML,
			"exitCode":       0,
			"truncated":      true,
			"overflowLogId":  "out-123.log",
			"fullOutputPath": "@shell-out/out-123.log",
		},
		Metadata: map[string]any{
			"budgetManaged": true,
		},
	}
	hook.AfterToolCall(context.Background(), &ToolCallContext{ToolName: "local_shell"}, shellRes)
	if !shellRes.Truncated {
		t.Fatalf("expected shellRes.Truncated=true after in-place trim")
	}
	bShell, err := json.Marshal(shellRes.Data)
	if err != nil {
		t.Fatalf("marshal local_shell: %v", err)
	}
	if len(bShell) > 36*1024 {
		t.Fatalf("expected trimmed local_shell JSON <= 36 KiB, got %d", len(bShell))
	}
	sm, ok := shellRes.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map payload, got %T", shellRes.Data)
	}
	if sm["overflowLogId"] != "out-123.log" || sm["fullOutputPath"] != "@shell-out/out-123.log" {
		t.Fatalf("overflow control fields lost: %+v", sm)
	}
	if sm["exitCode"] != 0 {
		t.Fatalf("exitCode lost: %v", sm["exitCode"])
	}
}
