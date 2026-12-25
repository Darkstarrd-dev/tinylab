package assistant

import (
	"context"
	"net/http"
	"testing"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/harness"
)

type fakeHarnessBackend struct {
	schema     *harness.HarnessSchema
	readOnly   bool
	lastTool   string
	lastArgs   map[string]any
	callResult any
	callErr    *harness.APIError
	resText    string
	resErr     *harness.APIError
}

func (f *fakeHarnessBackend) Schema() *harness.HarnessSchema {
	if f.schema != nil {
		return f.schema
	}
	return &harness.HarnessSchema{
		Name:      "tinylab-harness",
		Version:   "1",
		Tools:     harness.HarnessTools,
		Resources: harness.MCPResources,
	}
}

func (f *fakeHarnessBackend) CallToolContext(_ context.Context, name string, arguments map[string]any) (any, *harness.APIError) {
	f.lastTool = name
	f.lastArgs = arguments
	if f.callErr != nil {
		return nil, f.callErr
	}
	if f.callResult != nil {
		return f.callResult, nil
	}
	return map[string]any{"tool": name, "args": arguments}, nil
}

func (f *fakeHarnessBackend) ReadResource(uri string) (string, *harness.APIError) {
	if f.resErr != nil {
		return "", f.resErr
	}
	if f.resText != "" {
		return f.resText, nil
	}
	return `{"uri":"` + uri + `"}`, nil
}

func (f *fakeHarnessBackend) Runtime() harness.RuntimeConfig {
	return harness.RuntimeConfig{ReadOnly: f.readOnly}
}

// TestHarnessProviderCoversAllHarnessTools is a structural guard ensuring every
// tool in harness.HarnessTools and every resource in harness.MCPResources is
// dynamically exposed with fail-safe risk tiers.
func TestHarnessProviderCoversAllHarnessTools(t *testing.T) {
	fb := &fakeHarnessBackend{}
	p := NewHarnessToolProvider(fb)

	tools := p.Tools(context.Background())
	if len(tools) != len(harness.HarnessTools) {
		t.Fatalf("exposed %d tools, want %d (must match harness.HarnessTools 1:1)", len(tools), len(harness.HarnessTools))
	}

	byName := make(map[string]ToolSpec, len(tools))
	for _, ts := range tools {
		byName[ts.Name] = ts
	}

	for _, ht := range harness.HarnessTools {
		spec, ok := byName[ht.Name]
		if !ok {
			t.Errorf("missing harness tool %q in HarnessToolProvider", ht.Name)
			continue
		}
		if spec.Domain == "" {
			t.Errorf("tool %q has empty domain", ht.Name)
		}
		if ht.RiskLevel == string(approval.RiskReadOnly) && spec.Risk != RiskRead {
			t.Errorf("L0_READ tool %q has risk=%q, want read", ht.Name, spec.Risk)
		}
		if (ht.RiskLevel == string(approval.RiskHigh) || ht.RiskLevel == string(approval.RiskCritical)) && spec.Risk != RiskDestructive {
			t.Errorf("high-risk tool %q (%s) has risk=%q, want destructive", ht.Name, ht.RiskLevel, spec.Risk)
		}
		if ht.RiskLevel == string(approval.RiskLow) && spec.Risk != RiskWrite && spec.Risk != RiskAction {
			t.Errorf("L1_LOW tool %q (%s) has risk=%q, want write or action", ht.Name, ht.REST.Method, spec.Risk)
		}
		if ht.REST.Method == http.MethodDelete && spec.Risk != RiskDestructive {
			t.Errorf("DELETE tool %q has risk=%q, want destructive", ht.Name, spec.Risk)
		}
		if ht.REST.Method == http.MethodGet && spec.Risk != RiskRead {
			t.Errorf("GET tool %q has risk=%q, want read", ht.Name, spec.Risk)
		}
	}

	// 验证 P0-4：approval_* 归入 approvals 域，且 approval_list/status/wait 均为只读
	for _, tn := range []string{"approval_list", "approval_status", "approval_wait"} {
		sp, ok := byName[tn]
		if !ok || sp.Domain != "approvals" || sp.Risk != RiskRead || !sp.ReadOnly {
			t.Fatalf("%s spec unexpected (want domain=approvals, risk=read, readOnly=true): %+v", tn, sp)
		}
	}
	if sp, ok := byName["approval_cancel"]; !ok || sp.Domain != "approvals" || sp.Risk != RiskWrite || sp.ReadOnly {
		t.Fatalf("approval_cancel spec unexpected: %+v", sp)
	}

	if ms, ok := byName["monitor_snapshot"]; !ok || ms.Domain != "monitor" || !ms.CoreDirect || ms.Risk != RiskRead {
		t.Fatalf("monitor_snapshot spec unexpected: %+v", ms)
	}
	for _, tn := range []string{"trace_dates", "trace_diagnose", "trace_session"} {
		if sp, ok := byName[tn]; !ok || sp.Domain != "traces" || sp.Risk != RiskRead {
			t.Fatalf("%s spec unexpected: %+v", tn, sp)
		}
	}

	// 验证 Batch 3：settings / auth / system 域与风险分级
	if sp, ok := byName["settings_get"]; !ok || sp.Domain != "settings" || sp.Risk != RiskRead || !sp.ReadOnly {
		t.Fatalf("settings_get spec unexpected: %+v", sp)
	}
	if sp, ok := byName["settings_update"]; !ok || sp.Domain != "settings" || sp.Risk != RiskWrite || sp.ReadOnly {
		t.Fatalf("settings_update must be domain=settings, risk=write, readOnly=false, got: %+v", sp)
	}
	if sp, ok := byName["auth_status"]; !ok || sp.Domain != "auth" || sp.Risk != RiskRead || !sp.ReadOnly {
		t.Fatalf("auth_status spec unexpected: %+v", sp)
	}
	for _, tn := range []string{"auth_password_configure", "system_reload", "system_shutdown"} {
		wantDomain := "system"
		if tn == "auth_password_configure" {
			wantDomain = "auth"
		}
		if sp, ok := byName[tn]; !ok || sp.Domain != wantDomain || sp.Risk != RiskDestructive || sp.ReadOnly {
			t.Fatalf("%s spec unexpected (want domain=%s, risk=destructive, readOnly=false): %+v", tn, wantDomain, sp)
		}
	}

	// 验证 Batch 4：monitor / traces / console 域与风险分级
	if sp, ok := byName["console_logs_list"]; !ok || sp.Domain != "console" || sp.Risk != RiskRead || !sp.ReadOnly {
		t.Fatalf("console_logs_list spec unexpected (want domain=console, risk=read, readOnly=true): %+v", sp)
	}
	batch4Destructive := map[string]string{
		"monitor_clear_usage": "monitor",
		"monitor_reset_quota": "monitor",
		"trace_clear":         "traces",
		"console_logs_clear":  "console",
	}
	for tn, wantDomain := range batch4Destructive {
		if sp, ok := byName[tn]; !ok || sp.Domain != wantDomain || sp.Risk != RiskDestructive || sp.ReadOnly {
			t.Fatalf("%s spec unexpected (want domain=%s, risk=destructive, readOnly=false): %+v", tn, wantDomain, sp)
		}
	}

	resources := p.Resources(context.Background())
	if len(resources) != len(harness.MCPResources) {
		t.Fatalf("exposed %d resources, want %d", len(resources), len(harness.MCPResources))
	}
}

func TestHarnessProviderExecuteAndReadResource(t *testing.T) {
	fb := &fakeHarnessBackend{
		callResult: map[string]any{"ok": true, "providers": 2},
	}
	p := NewHarnessToolProvider(fb)

	res := p.Execute(context.Background(), "availability_overview", nil)
	if !res.OK {
		t.Fatalf("expected OK result, got error=%+v", res.Error)
	}
	if fb.lastTool != "availability_overview" {
		t.Errorf("lastTool = %q, want availability_overview", fb.lastTool)
	}

	fb.callErr = harness.NewAPIError(harness.ErrCodeFreeHubReadOnly, "freehub read-only")
	errRes := p.Execute(context.Background(), "provider_delete", map[string]any{"id": "jethub-qoder"})
	if errRes.OK || errRes.Error == nil || errRes.Error.Code != harness.ErrCodeFreeHubReadOnly {
		t.Fatalf("expected FREEHUB_READ_ONLY error, got %+v", errRes)
	}

	mime, text, err := p.ReadResource(context.Background(), "tinylab://availability")
	if err != nil || mime != "application/json" || text == "" {
		t.Fatalf("ReadResource failed: mime=%q text=%q err=%v", mime, text, err)
	}
}
