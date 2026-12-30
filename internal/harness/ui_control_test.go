package harness

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/api/settings"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/uibridge"
)

func newUITestService(t *testing.T, readOnly bool) (*Service, *uibridge.Bridge) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.EnablePlayground = false
	cfg.Providers = []config.Provider{
		{ID: "prov-1", Name: "Alpha", Prefix: "alpha", BaseURL: "https://api.example.com/v1", APIType: "openai", IsActive: true},
		{ID: config.LocalEngineProviderID, Name: "Local", Prefix: "local", APIType: config.APITypeLocalEngine, IsActive: true},
	}
	reg := registry.New(cfg)
	bridge := uibridge.NewBridge(uibridge.WithWakeGracePeriod(50*time.Millisecond), uibridge.WithAckTimeout(80*time.Millisecond))
	svc := NewService(Deps{
		Reg:      reg,
		UIBridge: bridge,
	})
	svc.SetRuntimeConfig(RuntimeConfig{ReadOnly: readOnly})
	return svc, bridge
}

func TestUIControl_ReadOnlyPolicyAndBlacklist(t *testing.T) {
	svc, bridge := newUITestService(t, true)
	cid, ch, unsub := bridge.Subscribe(uibridge.ClientInfo{Kind: uibridge.ClientKindWebView})
	defer unsub()

	go func() {
		for cmd := range ch {
			_ = bridge.AckCommand(cid, uibridge.Ack{
				CommandID: cmd.ID,
				OK:        true,
				State:     &uibridge.UIState{Page: cmd.Target, OpenModals: []string{}},
			})
		}
	}()

	// 1. readOnly=true 时放行 ui_navigate
	res, apiErr := svc.UINavigate(context.Background(), UINavigateRequest{Page: "monitor"})
	if apiErr != nil || res["ok"] != true {
		t.Fatalf("expected ui_navigate allowed in readOnly mode, got res=%v err=%v", res, apiErr)
	}

	// 2. readOnly=true 时放行纯查看类弹窗 monitor.requestInfo
	res, apiErr = svc.UIModal(context.Background(), UIModalRequest{
		Action:  "open",
		ModalID: "monitor.requestInfo",
		Params:  map[string]any{"requestId": "req-123"},
	})
	if apiErr != nil || res["ok"] != true {
		t.Fatalf("expected monitor.requestInfo allowed in readOnly mode, got res=%v err=%v", res, apiErr)
	}

	// 3. readOnly=true 时拦截编辑/配置弹窗 open，但放行纯视图收起 close
	_, apiErr = svc.UIModal(context.Background(), UIModalRequest{
		Action:  "open",
		ModalID: "settings.pet",
	})
	if apiErr == nil || apiErr.Code != ErrCodeReadOnlyMode || apiErr.Status() != http.StatusForbidden {
		t.Fatalf("expected 403 READ_ONLY_MODE for settings.pet open in readOnly mode, got %v", apiErr)
	}
	resClose, apiErr := svc.UIModal(context.Background(), UIModalRequest{
		Action:  "close",
		ModalID: "settings.pet",
	})
	if apiErr != nil || resClose["ok"] != true {
		t.Fatalf("expected settings.pet close allowed in readOnly mode, got res=%v err=%v", resClose, apiErr)
	}

	// 4. 绝对禁止的安全黑名单目标返回 403 UI_FORBIDDEN_TARGET
	for _, bad := range []string{"settings.password", "approval.confirm", "harness-approval-layer", "login-overlay", "native-picker", "confirm.delete"} {
		_, apiErr = svc.UIModal(context.Background(), UIModalRequest{Action: "open", ModalID: bad})
		if apiErr == nil || apiErr.Code != ErrCodeUIForbiddenTarget || apiErr.Status() != http.StatusForbidden {
			t.Errorf("modal %q: expected 403 UI_FORBIDDEN_TARGET, got %v", bad, apiErr)
		}
	}
}

func TestUIControl_NoClientUnavailableAndTimeout(t *testing.T) {
	svc, bridge := newUITestService(t, false)

	// 1. 无客户端返回 409 UI_NO_CLIENT (retryable=true)
	_, apiErr := svc.UINavigate(context.Background(), UINavigateRequest{Page: "monitor"})
	if apiErr == nil || apiErr.Code != ErrCodeUINoClient || apiErr.Status() != http.StatusConflict || !apiErr.Retryable {
		t.Fatalf("expected retryable 409 UI_NO_CLIENT, got %v", apiErr)
	}

	// 2. Playground 禁用时返回 422 UI_TARGET_UNAVAILABLE
	_, apiErr = svc.UINavigate(context.Background(), UINavigateRequest{Page: "playground"})
	if apiErr == nil || apiErr.Code != ErrCodeUITargetUnavailable || apiErr.Status() != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 UI_TARGET_UNAVAILABLE for disabled playground, got %v", apiErr)
	}

	// 3. local-engine provider detail 返回 422 UI_TARGET_UNAVAILABLE
	_, apiErr = svc.UINavigate(context.Background(), UINavigateRequest{
		Page:       "providers",
		SubPage:    "detail",
		ProviderID: config.LocalEngineProviderID,
	})
	if apiErr == nil || apiErr.Code != ErrCodeUITargetUnavailable {
		t.Fatalf("expected UI_TARGET_UNAVAILABLE for local-engine detail, got %v", apiErr)
	}

	// 4. Ack 超时返回 504 UI_COMMAND_TIMEOUT (retryable=true)
	_, ch, unsub := bridge.Subscribe(uibridge.ClientInfo{Kind: uibridge.ClientKindBrowser})
	defer unsub()
	_, apiErr = svc.UINavigate(context.Background(), UINavigateRequest{Page: "combos"})
	if apiErr == nil || apiErr.Code != ErrCodeUICommandTimeout || apiErr.Status() != http.StatusGatewayTimeout || !apiErr.Retryable {
		t.Fatalf("expected retryable 504 UI_COMMAND_TIMEOUT, got %v", apiErr)
	}
	select {
	case <-ch:
	default:
	}

	// 5. MCP resource tinylab://ui/catalog 可读且包含 pages/modals
	raw, apiErr := svc.ReadResource("tinylab://ui/catalog")
	if apiErr != nil {
		t.Fatalf("ReadResource tinylab://ui/catalog failed: %v", apiErr)
	}
	var cat map[string]any
	if err := json.Unmarshal([]byte(raw), &cat); err != nil {
		t.Fatalf("invalid catalog json: %v", err)
	}
	if len(cat["pages"].([]any)) == 0 || len(cat["modals"].([]any)) == 0 {
		t.Fatalf("empty ui catalog: %s", raw)
	}

	// 6. REST /api/harness/ui/catalog 与 /api/harness/ui/state 正常响应
	h := svc.Handler()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7700/api/harness/ui/catalog", nil)
	req.Host = "127.0.0.1:7700"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/harness/ui/catalog status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestSettingsUpdateRisk_PetModelIsLowRisk(t *testing.T) {
	model := "alpha/gpt-4o"
	risk, fields, _ := classifySettingsUpdateRisk(settings.SettingsPatch{
		Pet: &settings.PetPatch{Model: &model},
	})
	if risk != approval.RiskLow {
		t.Fatalf("pet.model only: expected L1_LOW, got %s", risk)
	}
	if len(fields) != 1 || fields[0] != "pet.model" {
		t.Fatalf("expected updatedFields=[pet.model], got %v", fields)
	}

	enabled := true
	risk2, _, _ := classifySettingsUpdateRisk(settings.SettingsPatch{
		Pet: &settings.PetPatch{Model: &model, Enabled: &enabled},
	})
	if risk2 != approval.RiskHigh {
		t.Fatalf("pet.model + pet.enabled: expected L2_HIGH, got %s", risk2)
	}

	stageMode := "free2d"
	if risk, _, _ := classifySettingsUpdateRisk(settings.SettingsPatch{
		Pet: &settings.PetPatch{StageMode: &stageMode},
	}); risk != approval.RiskHigh {
		t.Fatalf("pet.stageMode: expected L2_HIGH, got %s", risk)
	}

	autoSocial := true
	if risk, _, _ := classifySettingsUpdateRisk(settings.SettingsPatch{
		Pet: &settings.PetPatch{Social: &settings.PetSocialPatch{AutonomousEnabled: &autoSocial}},
	}); risk != approval.RiskHigh {
		t.Fatalf("pet.social: expected L2_HIGH, got %s", risk)
	}

	instances := []config.PetInstanceConfig{{ID: "default", PetID: config.DefaultBuiltinID}}
	if risk, _, _ := classifySettingsUpdateRisk(settings.SettingsPatch{
		Pet: &settings.PetPatch{Instances: &instances},
	}); risk != approval.RiskHigh {
		t.Fatalf("pet.instances: expected L2_HIGH, got %s", risk)
	}
}
