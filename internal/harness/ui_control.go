// ui_control.go — Harness UI 控制能力（77 -> 81 工具，16 -> 17 资源）：
//   - ui_catalog（L0_READ，GET /api/harness/ui/catalog）+ Resource tinylab://ui/catalog
//   - ui_state（L0_READ，GET /api/harness/ui/state）
//   - ui_navigate（L1_LOW，POST /api/harness/ui/navigate，harness.readOnly=true 时放行）
//   - ui_modal（L1_LOW，POST /api/harness/ui/modal，harness.readOnly=true 时仅放行 readOnlyAllowed 弹窗）
//
// 安全防线：
//   - 严格硬编码页面与弹窗白名单，绝不透传任意 CSS 选择器或 JS 代码；
//   - 安全层/登录/审批/密码/二次确认目标一律命中黑名单返回 403 UI_FORBIDDEN_TARGET；
//   - readOnly 模式下放行纯切换页面与纯查看类弹窗（如 monitor.requestInfo），拦截其余编辑/新建弹窗。
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/feature"
	"github.com/tinylab/tinylab/internal/uibridge"
)

// UIPageSpec 描述一个受控白名单页面及其允许的子页面。
type UIPageSpec struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	SubPages      []string `json:"subPages,omitempty"`
	StoryTabs     []string `json:"storyTabs,omitempty"`
	RequiresParam string   `json:"requiresParam,omitempty"`
	Notes         string   `json:"notes,omitempty"`
}

// UIModalSpec 描述一个受控白名单弹窗。
type UIModalSpec struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	ReadOnlyAllowed bool     `json:"readOnlyAllowed"`
	RequiredParams  []string `json:"requiredParams,omitempty"`
	OptionalParams  []string `json:"optionalParams,omitempty"`
	Notes           string   `json:"notes,omitempty"`
}

// UINavigateRequest 定义 ui_navigate 工具入参。
type UINavigateRequest struct {
	Page         string `json:"page"`
	SubPage      string `json:"subPage,omitempty"`
	TargetID     string `json:"targetId,omitempty"`
	ProviderID   string `json:"providerId,omitempty"`
	StoryTab     string `json:"storyTab,omitempty"`
	WakeIfClosed *bool  `json:"wakeIfClosed,omitempty"`
}

// UIModalRequest 定义 ui_modal 工具入参。
type UIModalRequest struct {
	Action       string         `json:"action"` // "open" | "close"
	ModalID      string         `json:"modalId"`
	Params       map[string]any `json:"params,omitempty"`
	WakeIfClosed *bool          `json:"wakeIfClosed,omitempty"`
}

var uiPageSpecs = []UIPageSpec{
	{ID: "monitor", Label: "Monitor"},
	{ID: "endpoint", Label: "Settings / Endpoint", SubPages: []string{"overview", "freehub"}},
	{ID: "providers", Label: "Providers", SubPages: []string{"list", "detail"}, Notes: "detail requires targetId or providerId (non local-engine)"},
	{ID: "combos", Label: "Combos"},
	{ID: "playground", Label: "Playground", SubPages: []string{"normal", "search", "image", "autochat"}},
	{
		ID:        "utility",
		Label:     "Utility",
		SubPages:  []string{"editor", "editorV2", "logReader", "review", "gif", "download", "fileTransfer", "storyMaker"},
		StoryTabs: []string{"home", "m0", "m2", "m3", "m4", "m5", "batch", "rolechat"},
	},
	{ID: "gallery", Label: "Gallery", SubPages: []string{"gallery", "music"}},
	{ID: "demo", Label: "Demo", SubPages: []string{"ademo", "tilemap", "design", "games"}},
}

var uiModalSpecs = []UIModalSpec{
	// 纯查看类（harness.readOnly=true 仍放行）
	{ID: "monitor.requestInfo", Label: "Request Info", ReadOnlyAllowed: true, RequiredParams: []string{"requestId"}},
	// 配置/业务操作类（harness.readOnly=true 拦截返回 403 READ_ONLY_MODE）
	{ID: "settings.shortcuts", Label: "Shortcuts Settings", ReadOnlyAllowed: false},
	{ID: "settings.port", Label: "Listen Port Settings", ReadOnlyAllowed: false},
	{ID: "settings.rotation", Label: "Rotation Settings", ReadOnlyAllowed: false},
	{ID: "settings.timeout", Label: "Server Timeout Settings", ReadOnlyAllowed: false},
	{ID: "settings.theme", Label: "Appearance / Theme Settings", ReadOnlyAllowed: false},
	{ID: "settings.path", Label: "Path Settings", ReadOnlyAllowed: false, OptionalParams: []string{"sections"}},
	{ID: "settings.assistant", Label: "Assistant Settings", ReadOnlyAllowed: false},
	{ID: "settings.pet", Label: "Desktop Pet Settings", ReadOnlyAllowed: false},
	{ID: "settings.proxy", Label: "Proxy Settings", ReadOnlyAllowed: false},
	{ID: "settings.trace", Label: "Request Tracing Settings", ReadOnlyAllowed: false},
	{ID: "settings.localEngine", Label: "Local Engine Settings", ReadOnlyAllowed: false, OptionalParams: []string{"engineId"}},
	{ID: "provider.add", Label: "Add Provider", ReadOnlyAllowed: false},
	{ID: "provider.edit", Label: "Edit Provider", ReadOnlyAllowed: false, RequiredParams: []string{"providerId"}},
	{ID: "provider.modelMeta", Label: "Edit Provider Model Meta", ReadOnlyAllowed: false, RequiredParams: []string{"providerId", "modelId", "kind"}},
	{ID: "combo.add", Label: "Add Combo", ReadOnlyAllowed: false},
	{ID: "combo.edit", Label: "Edit Combo", ReadOnlyAllowed: false, RequiredParams: []string{"comboId"}},
	{ID: "quickslot.edit", Label: "Edit QuickSlot", ReadOnlyAllowed: false, OptionalParams: []string{"quickslotId", "order"}},
	{ID: "quickslot.presets", Label: "QuickSlot Presets", ReadOnlyAllowed: false},
	{ID: "playground.groupChat", Label: "Playground Group Chat", ReadOnlyAllowed: false},
	{ID: "playground.setup", Label: "Playground Setup", ReadOnlyAllowed: false},
	{ID: "playground.presets", Label: "Playground Presets", ReadOnlyAllowed: false},
	{ID: "freehub.login", Label: "Free Hub Login Guide", ReadOnlyAllowed: false, Notes: "仅打开登录引导视图供用户手操，绝不自动提交任何凭据"},
}

var uiPathSectionWhitelist = map[string]bool{
	"image": true, "doc": true, "games": true, "music": true,
	"story": true, "download": true, "archive": true, "trace": true,
}

var uiModelMetaKindWhitelist = map[string]bool{
	"alias": true, "note": true, "nim": true,
}

// isForbiddenUITarget 检查绝对禁止的安全层、登录、审批、密码与二次确认目标。
// 注意：白名单中的 freehub.login 是明确允许打开的登录引导视图，需先行排除。
func isForbiddenUITarget(target string) bool {
	low := strings.ToLower(strings.TrimSpace(target))
	if low == "" {
		return false
	}
	if low == "freehub.login" {
		return false
	}
	for _, needle := range []string{
		"approval",
		"harness-approval-layer",
		"login",
		"login-overlay",
		"settings.password",
		"password",
		"native-picker",
		"confirm",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func lookupUIPageSpec(id string) (UIPageSpec, bool) {
	for _, p := range uiPageSpecs {
		if p.ID == id {
			return p, true
		}
	}
	return UIPageSpec{}, false
}

func lookupUIModalSpec(id string) (UIModalSpec, bool) {
	for _, m := range uiModalSpecs {
		if m.ID == id {
			return m, true
		}
	}
	return UIModalSpec{}, false
}

// SetUIBridge 线程安全地注入/替换共享 uibridge.Bridge。
func (s *Service) SetUIBridge(b *uibridge.Bridge) {
	s.uiBridgeMu.Lock()
	s.uiBridge = b
	s.uiBridgeMu.Unlock()
}

// UIBridge 返回当前注入的 uibridge.Bridge。
func (s *Service) UIBridge() *uibridge.Bridge {
	s.uiBridgeMu.RLock()
	b := s.uiBridge
	s.uiBridgeMu.RUnlock()
	return b
}

func (s *Service) playgroundRuntimeEnabled() bool {
	if !feature.Enabled(feature.Playground) {
		return false
	}
	if s.deps.Reg != nil {
		return s.deps.Reg.Config().EnablePlayground
	}
	return true
}

func (s *Service) downloadRuntimeEnabled() bool {
	return feature.Enabled(feature.Download)
}

// UICatalog 返回完整受控页面/弹窗白名单与运行时特性开关。
func (s *Service) UICatalog() map[string]any {
	rc := s.rt.Load()
	readOnly := rc != nil && rc.ReadOnly
	return map[string]any{
		"pages":    uiPageSpecs,
		"modals":   uiModalSpecs,
		"readOnly": readOnly,
		"features": map[string]any{
			"playgroundCompiled": feature.Enabled(feature.Playground),
			"playgroundEnabled":  s.playgroundRuntimeEnabled(),
			"downloadEnabled":    s.downloadRuntimeEnabled(),
		},
	}
}

// UIState 返回活跃客户端数量及主控端状态快照（不含任何表单内容、审批状态或凭据）。
func (s *Service) UIState() map[string]any {
	b := s.UIBridge()
	if b == nil {
		return map[string]any{
			"activeClients": 0,
			"primary":       nil,
		}
	}
	snap := b.Snapshot()
	if snap.Primary == nil {
		return map[string]any{
			"activeClients": snap.ActiveClients,
			"primary":       nil,
		}
	}
	return map[string]any{
		"activeClients": snap.ActiveClients,
		"primary": map[string]any{
			"kind":          snap.Primary.Kind,
			"connectedAt":   snap.Primary.ConnectedAt,
			"lastActiveAt":  snap.Primary.LastActiveAt,
			"page":          snap.Primary.State.Page,
			"subPage":       snap.Primary.State.SubPage,
			"openModals":    snap.Primary.State.OpenModals,
			"hasPlayground": snap.Primary.State.HasPlayground,
		},
	}
}

func (s *Service) mapUIBridgeError(err error) *APIError {
	switch {
	case errors.Is(err, uibridge.ErrNoClient):
		return NewAPIError(ErrCodeUINoClient, err.Error()).WithRetryable(true)
	case errors.Is(err, uibridge.ErrCommandTimeout):
		return NewAPIError(ErrCodeUICommandTimeout, err.Error()).WithRetryable(true)
	case errors.Is(err, uibridge.ErrForbiddenTarget):
		return NewAPIError(ErrCodeUIForbiddenTarget, err.Error()).WithRetryable(false)
	case errors.Is(err, uibridge.ErrTargetUnavailable):
		return NewAPIError(ErrCodeUITargetUnavailable, err.Error()).WithRetryable(false)
	case errors.Is(err, context.DeadlineExceeded):
		return NewAPIError(ErrCodeUICommandTimeout, "UI command timed out").WithRetryable(true)
	case errors.Is(err, context.Canceled):
		return NewAPIError(ErrCodeUICommandTimeout, "UI command canceled").WithRetryable(true)
	default:
		return NewAPIError(ErrCodeInternal, err.Error())
	}
}

func (s *Service) mapUIAckError(ack uibridge.Ack) *APIError {
	code := strings.TrimSpace(ack.ErrorCode)
	msg := strings.TrimSpace(ack.Error)
	if msg == "" {
		msg = "UI command failed"
	}
	switch code {
	case ErrCodeUIForbiddenTarget:
		return NewAPIError(ErrCodeUIForbiddenTarget, msg).WithRetryable(false)
	case ErrCodeUITargetUnavailable:
		return NewAPIError(ErrCodeUITargetUnavailable, msg).WithRetryable(false)
	case ErrCodeUINoClient:
		return NewAPIError(ErrCodeUINoClient, msg).WithRetryable(true)
	case ErrCodeUICommandTimeout:
		return NewAPIError(ErrCodeUICommandTimeout, msg).WithRetryable(true)
	default:
		return NewAPIError(ErrCodeUITargetUnavailable, msg).WithRetryable(false)
	}
}

func (s *Service) verifyNonLocalProviderExists(id string) *APIError {
	id = strings.TrimSpace(id)
	if id == "" {
		return NewAPIError(ErrCodeValidation, "providerId is required")
	}
	if id == config.LocalEngineProviderID {
		return NewAPIError(ErrCodeUITargetUnavailable, "local-engine provider is managed via settings.localEngine modal")
	}
	if s.deps.Reg == nil {
		return NewAPIError(ErrCodeUITargetUnavailable, "registry unavailable")
	}
	p, ok := s.deps.Reg.GetProvider(id)
	if !ok {
		return NewAPIError(ErrCodeNotFound, fmt.Sprintf("provider %q not found", id))
	}
	if p.IsLocalEngine() {
		return NewAPIError(ErrCodeUITargetUnavailable, "local-engine provider is managed via settings.localEngine modal")
	}
	return nil
}

// UINavigate 校验目标页与参数，通过 Bridge 派发导航指令并等待 Ack。
// harness.readOnly=true 时明确放行纯页面切换。
func (s *Service) UINavigate(ctx context.Context, req UINavigateRequest) (map[string]any, *APIError) {
	page := strings.TrimSpace(req.Page)
	subPage := strings.TrimSpace(req.SubPage)
	storyTab := strings.TrimSpace(req.StoryTab)
	targetID := strings.TrimSpace(req.TargetID)
	if targetID == "" {
		targetID = strings.TrimSpace(req.ProviderID)
	}

	if page == "" {
		return nil, NewAPIError(ErrCodeValidation, "page is required")
	}
	if isForbiddenUITarget(page) || isForbiddenUITarget(subPage) {
		return nil, NewAPIError(ErrCodeUIForbiddenTarget, "target page is forbidden")
	}
	spec, ok := lookupUIPageSpec(page)
	if !ok {
		return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("unsupported page %q; inspect ui_catalog", page))
	}
	if subPage != "" && !containsString(spec.SubPages, subPage) {
		return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("unsupported subPage %q for page %q", subPage, page))
	}
	if storyTab != "" {
		if page != "utility" || (subPage != "" && subPage != "storyMaker") {
			return nil, NewAPIError(ErrCodeValidation, "storyTab is only valid for utility/storyMaker")
		}
		if !containsString(spec.StoryTabs, storyTab) {
			return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("unsupported storyTab %q", storyTab))
		}
	}

	// 运行时特性门控
	if page == "playground" && !s.playgroundRuntimeEnabled() {
		return nil, NewAPIError(ErrCodeUITargetUnavailable, "playground is not compiled or disabled in this instance")
	}
	if page == "utility" && subPage == "download" && !s.downloadRuntimeEnabled() {
		return nil, NewAPIError(ErrCodeUITargetUnavailable, "download feature is disabled in this instance")
	}

	// providers/detail 强制核实 providerId 存在且非 local-engine
	if page == "providers" && subPage == "detail" {
		if apiErr := s.verifyNonLocalProviderExists(targetID); apiErr != nil {
			return nil, apiErr
		}
	}

	wake := true
	if req.WakeIfClosed != nil {
		wake = *req.WakeIfClosed
	}

	b := s.UIBridge()
	if b == nil {
		return nil, NewAPIError(ErrCodeUINoClient, "UI bridge is not wired").WithRetryable(true)
	}

	params := map[string]any{}
	if subPage != "" {
		params["subPage"] = subPage
	}
	if targetID != "" {
		params["targetId"] = targetID
		params["providerId"] = targetID
	}
	if storyTab != "" {
		params["storyTab"] = storyTab
	}

	ack, err := b.Dispatch(ctx, uibridge.Command{
		Type:         "navigate",
		Target:       page,
		Params:       params,
		WakeIfClosed: wake,
	})
	if err != nil {
		return nil, s.mapUIBridgeError(err)
	}
	if !ack.OK {
		return nil, s.mapUIAckError(ack)
	}
	return map[string]any{
		"ok":    true,
		"page":  page,
		"state": ack.State,
		"data":  ack.Data,
	}, nil
}

// UIModal 校验弹窗白名单、黑名单、参数要求及只读策略，派发开关指令并等待 Ack。
func (s *Service) UIModal(ctx context.Context, req UIModalRequest) (map[string]any, *APIError) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = "open"
	}
	if action != "open" && action != "close" {
		return nil, NewAPIError(ErrCodeValidation, "action must be open or close")
	}
	modalID := strings.TrimSpace(req.ModalID)
	if modalID == "" {
		return nil, NewAPIError(ErrCodeValidation, "modalId is required")
	}
	if isForbiddenUITarget(modalID) {
		return nil, NewAPIError(ErrCodeUIForbiddenTarget, fmt.Sprintf("modal target %q is forbidden", modalID))
	}
	spec, ok := lookupUIModalSpec(modalID)
	if !ok {
		return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("unsupported modalId %q; inspect ui_catalog", modalID))
	}

	// 只读守卫：harness.readOnly=true 时放行纯视图收起 action="close" 与 readOnlyAllowed 弹窗，其余 open 拦截。
	if rc := s.rt.Load(); rc != nil && rc.ReadOnly && action != "close" && !spec.ReadOnlyAllowed {
		return nil, NewAPIError(ErrCodeReadOnlyMode, fmt.Sprintf("harness is in read-only mode; modal %q is blocked", modalID))
	}

	params := map[string]any{}
	for k, v := range req.Params {
		params[k] = v
	}

	if action == "open" {
		if strings.HasPrefix(modalID, "playground.") && !s.playgroundRuntimeEnabled() {
			return nil, NewAPIError(ErrCodeUITargetUnavailable, "playground is not compiled or disabled in this instance")
		}
		if apiErr := s.validateModalOpenParams(modalID, spec, params); apiErr != nil {
			return nil, apiErr
		}
	}

	wake := true
	if req.WakeIfClosed != nil {
		wake = *req.WakeIfClosed
	}

	b := s.UIBridge()
	if b == nil {
		return nil, NewAPIError(ErrCodeUINoClient, "UI bridge is not wired").WithRetryable(true)
	}

	ack, err := b.Dispatch(ctx, uibridge.Command{
		Type:         "modal",
		Action:       action,
		Target:       modalID,
		Params:       params,
		WakeIfClosed: wake,
	})
	if err != nil {
		return nil, s.mapUIBridgeError(err)
	}
	if !ack.OK {
		return nil, s.mapUIAckError(ack)
	}
	return map[string]any{
		"ok":      true,
		"action":  action,
		"modalId": modalID,
		"state":   ack.State,
		"data":    ack.Data,
	}, nil
}

func paramString(params map[string]any, key string) string {
	v, ok := params[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func (s *Service) validateModalOpenParams(modalID string, spec UIModalSpec, params map[string]any) *APIError {
	for _, rk := range spec.RequiredParams {
		if paramString(params, rk) == "" {
			return NewAPIError(ErrCodeValidation, fmt.Sprintf("params.%s is required for modal %q", rk, modalID))
		}
	}
	switch modalID {
	case "provider.edit":
		return s.verifyNonLocalProviderExists(paramString(params, "providerId"))
	case "provider.modelMeta":
		if apiErr := s.verifyNonLocalProviderExists(paramString(params, "providerId")); apiErr != nil {
			return apiErr
		}
		kind := strings.ToLower(paramString(params, "kind"))
		if !uiModelMetaKindWhitelist[kind] {
			return NewAPIError(ErrCodeValidation, "params.kind must be one of alias, note, nim")
		}
	case "combo.edit":
		comboID := paramString(params, "comboId")
		if s.deps.Reg != nil {
			if _, found := s.deps.Reg.GetComboByID(comboID); !found {
				return NewAPIError(ErrCodeNotFound, fmt.Sprintf("combo %q not found", comboID))
			}
		}
	case "quickslot.edit":
		qsID := paramString(params, "quickslotId")
		rawOrder, hasOrder := params["order"]
		if qsID == "" && !hasOrder {
			return NewAPIError(ErrCodeValidation, "quickslot.edit requires params.quickslotId or params.order (1..9)")
		}
		if hasOrder {
			var ord int
			switch v := rawOrder.(type) {
			case float64:
				ord = int(v)
				if float64(ord) != v {
					return NewAPIError(ErrCodeValidation, "params.order must be an integer between 1 and 9")
				}
			case int:
				ord = v
			case json.Number:
				n, err := v.Int64()
				if err != nil {
					return NewAPIError(ErrCodeValidation, "params.order must be an integer between 1 and 9")
				}
				ord = int(n)
			default:
				return NewAPIError(ErrCodeValidation, "params.order must be an integer between 1 and 9")
			}
			if ord < 1 || ord > 9 {
				return NewAPIError(ErrCodeValidation, "params.order must be between 1 and 9")
			}
		}
	case "settings.path":
		if rawSecs, hasSecs := params["sections"]; hasSecs && rawSecs != nil {
			arr, ok := rawSecs.([]any)
			if !ok {
				return NewAPIError(ErrCodeValidation, "params.sections must be an array of strings")
			}
			for _, item := range arr {
				sec, ok := item.(string)
				if !ok || !uiPathSectionWhitelist[strings.TrimSpace(sec)] {
					return NewAPIError(ErrCodeValidation, fmt.Sprintf("unsupported settings.path section %v", item))
				}
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// REST handlers
// ---------------------------------------------------------------------------

func (s *Service) handleUICatalog(w http.ResponseWriter, _ *http.Request) {
	writeOK(w, s.UICatalog())
}

func (s *Service) handleUIState(w http.ResponseWriter, _ *http.Request) {
	writeOK(w, s.UIState())
}

func (s *Service) handleUINavigate(w http.ResponseWriter, r *http.Request) {
	var req UINavigateRequest
	if apiErr := decodeHarnessJSON(w, r, &req, 1); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.UINavigate(r.Context(), req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleUIModal(w http.ResponseWriter, r *http.Request) {
	var req UIModalRequest
	if apiErr := decodeHarnessJSON(w, r, &req, 1); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.UIModal(r.Context(), req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}
