package harness

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/logredact"
)

// ApprovalWaitOptions 控制同步/异步审批等待行为（REST 与 MCP 共用）。
type ApprovalWaitOptions struct {
	Source  string        // "mcp" | "rest"
	Wait    bool          // false 时立即返回 202 pending
	WaitDur time.Duration // 同步等待窗口
}

// ApprovalSpec 描述一次高危操作的审批元数据。
type ApprovalSpec struct {
	ToolName    string
	Domain      string
	Risk        approval.RiskLevel
	Summary     string
	Target      string
	ArgsPreview any
	WaitOpts    ApprovalWaitOptions
}

// SetApprovalBroker 注入或替换共享审批 Broker（线程安全）。
func (s *Service) SetApprovalBroker(b *approval.Broker) {
	s.approvalMu.Lock()
	s.approvalBroker = b
	s.approvalMu.Unlock()
}

// ApprovalBroker 返回当前注入的共享审批 Broker。
func (s *Service) ApprovalBroker() *approval.Broker {
	s.approvalMu.RLock()
	b := s.approvalBroker
	s.approvalMu.RUnlock()
	return b
}

// ToolRiskInfo 描述工具的静态/动态风险等级。
type ToolRiskInfo struct {
	RiskLevel   string
	DynamicRisk bool
}

// toolRiskTable 显式声明全部 81 个 Harness 工具的风险分级，
// 由单测 TestToolRiskTableMatchesHarnessToolsExact 强制保证与 HarnessTools 100% 精确相等。
var toolRiskTable = map[string]ToolRiskInfo{
	// L3_CRITICAL（新建或改执行/命令/安全配置为 L3，改 Enabled/Host/Port 为 L2，仅改元信息为 L1）
	"engine_upsert":           {RiskLevel: string(approval.RiskCritical), DynamicRisk: true},
	"auth_password_configure": {RiskLevel: string(approval.RiskCritical)},
	"system_shutdown":         {RiskLevel: string(approval.RiskCritical)},

	// L2_HIGH
	"provider_delete":            {RiskLevel: string(approval.RiskHigh)},
	"provider_bind_local_engine": {RiskLevel: string(approval.RiskHigh)},
	"key_delete":                 {RiskLevel: string(approval.RiskHigh)},
	"model_delete":               {RiskLevel: string(approval.RiskHigh)},
	"combo_delete":               {RiskLevel: string(approval.RiskHigh)},
	"combo_cleanup":              {RiskLevel: string(approval.RiskHigh)},
	"quickslot_delete":           {RiskLevel: string(approval.RiskHigh)},
	"quickslot_cleanup":          {RiskLevel: string(approval.RiskHigh)},
	"quickslot_preset_apply":     {RiskLevel: string(approval.RiskHigh)},
	"quickslot_preset_delete":    {RiskLevel: string(approval.RiskHigh)},
	"engine_set_enabled":         {RiskLevel: string(approval.RiskHigh)},
	"engine_delete":              {RiskLevel: string(approval.RiskHigh)},
	"engine_start":               {RiskLevel: string(approval.RiskHigh)},
	"engine_stop":                {RiskLevel: string(approval.RiskHigh)},
	"engine_stop_all":            {RiskLevel: string(approval.RiskHigh)},
	"system_reload":              {RiskLevel: string(approval.RiskHigh)},
	"monitor_clear_usage":        {RiskLevel: string(approval.RiskHigh)},
	"monitor_reset_quota":        {RiskLevel: string(approval.RiskHigh)},
	"trace_clear":                {RiskLevel: string(approval.RiskHigh)},
	"console_logs_clear":         {RiskLevel: string(approval.RiskHigh)},

	// L1_LOW（动态风险：开启 allowPrivateNetwork 升级为 L2_HIGH）
	"provider_create": {RiskLevel: string(approval.RiskLow), DynamicRisk: true},
	"provider_update": {RiskLevel: string(approval.RiskLow), DynamicRisk: true},
	// L1_LOW（动态风险：allowPrivate 或 useProxy 为 true 时受 readOnly 拦截并升级为 L2_HIGH）
	"provider_validate": {RiskLevel: string(approval.RiskLow), DynamicRisk: true},
	// L1_LOW（动态风险：按字段分为 L1_LOW / L2_HIGH / L3_CRITICAL，恒受 readOnly 拦截）
	"settings_update": {RiskLevel: string(approval.RiskLow), DynamicRisk: true},

	// L1_LOW（普通写/显式动作）
	"freehub_claim":         {RiskLevel: string(approval.RiskLow)},
	"freehub_claim_all":     {RiskLevel: string(approval.RiskLow)},
	"provider_reorder":      {RiskLevel: string(approval.RiskLow)},
	"key_add":               {RiskLevel: string(approval.RiskLow)},
	"key_update":            {RiskLevel: string(approval.RiskLow)},
	"key_activate":          {RiskLevel: string(approval.RiskLow)},
	"model_upsert":          {RiskLevel: string(approval.RiskLow)},
	"model_probe":           {RiskLevel: string(approval.RiskLow)},
	"model_invoke":          {RiskLevel: string(approval.RiskLow)},
	"combo_create":          {RiskLevel: string(approval.RiskLow)},
	"combo_update":          {RiskLevel: string(approval.RiskLow)},
	"combo_reorder":         {RiskLevel: string(approval.RiskLow)},
	"combo_speed_test":      {RiskLevel: string(approval.RiskLow)},
	"quickslot_create":      {RiskLevel: string(approval.RiskLow)},
	"quickslot_update":      {RiskLevel: string(approval.RiskLow)},
	"quickslot_reorder":     {RiskLevel: string(approval.RiskLow)},
	"quickslot_select":      {RiskLevel: string(approval.RiskLow)},
	"quickslot_preset_save": {RiskLevel: string(approval.RiskLow)},
	"approval_cancel":       {RiskLevel: string(approval.RiskLow)},
	"ui_navigate":           {RiskLevel: string(approval.RiskLow)},
	"ui_modal":              {RiskLevel: string(approval.RiskLow)},

	// L0_READ（纯只读查询/等待）
	"availability_overview": {RiskLevel: string(approval.RiskReadOnly)},
	"freehub_list":          {RiskLevel: string(approval.RiskReadOnly)},
	"freehub_balance":       {RiskLevel: string(approval.RiskReadOnly)},
	"provider_list":         {RiskLevel: string(approval.RiskReadOnly)},
	"provider_get":          {RiskLevel: string(approval.RiskReadOnly)},
	"key_list":              {RiskLevel: string(approval.RiskReadOnly)},
	"key_state":             {RiskLevel: string(approval.RiskReadOnly)},
	"model_list":            {RiskLevel: string(approval.RiskReadOnly)},
	"monitor_snapshot":      {RiskLevel: string(approval.RiskReadOnly)},
	"trace_dates":           {RiskLevel: string(approval.RiskReadOnly)},
	"trace_diagnose":        {RiskLevel: string(approval.RiskReadOnly)},
	"trace_session":         {RiskLevel: string(approval.RiskReadOnly)},
	"trace_list":            {RiskLevel: string(approval.RiskReadOnly)},
	"trace_get":             {RiskLevel: string(approval.RiskReadOnly)},
	"combo_list":            {RiskLevel: string(approval.RiskReadOnly)},
	"combo_get":             {RiskLevel: string(approval.RiskReadOnly)},
	"combo_speed_results":   {RiskLevel: string(approval.RiskReadOnly)},
	"quickslot_list":        {RiskLevel: string(approval.RiskReadOnly)},
	"quickslot_get":         {RiskLevel: string(approval.RiskReadOnly)},
	"quickslot_preset_list": {RiskLevel: string(approval.RiskReadOnly)},
	"engine_guide":          {RiskLevel: string(approval.RiskReadOnly)},
	"engine_config":         {RiskLevel: string(approval.RiskReadOnly)},
	"engine_list":           {RiskLevel: string(approval.RiskReadOnly)},
	"engine_status":         {RiskLevel: string(approval.RiskReadOnly)},
	"engine_logs":           {RiskLevel: string(approval.RiskReadOnly)},
	"approval_list":         {RiskLevel: string(approval.RiskReadOnly)},
	"approval_status":       {RiskLevel: string(approval.RiskReadOnly)},
	"approval_wait":         {RiskLevel: string(approval.RiskReadOnly)},
	"settings_get":          {RiskLevel: string(approval.RiskReadOnly)},
	"auth_status":           {RiskLevel: string(approval.RiskReadOnly)},
	"console_logs_list":     {RiskLevel: string(approval.RiskReadOnly)},
	"ui_catalog":            {RiskLevel: string(approval.RiskReadOnly)},
	"ui_state":              {RiskLevel: string(approval.RiskReadOnly)},
}

// ToolRiskProfile 返回工具的风险分级元数据；未显式列出的写操作默认为 L1_LOW。
func ToolRiskProfile(name string) ToolRiskInfo {
	if info, ok := toolRiskTable[name]; ok {
		return info
	}
	return ToolRiskInfo{RiskLevel: string(approval.RiskLow)}
}

// SanitizeArgsPreview 对审批弹窗预览参数做递归脱敏，严禁泄露任何明文 Key/Token/密码。
// 先通过 JSON 往返将任意 struct / map[string]string / []string 等类型归一化为通用树，
// 确保所有嵌套结构体与非 any 映射的敏感字段均无遗漏地被脱敏。
func SanitizeArgsPreview(v any) any {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "<unserializable>"
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return "<unserializable>"
	}
	return sanitizeNormalized(normalized)
}

func sanitizeNormalized(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveFieldName(k) {
				out[k] = "***"
				continue
			}
			out[k] = sanitizeNormalized(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeNormalized(item)
		}
		return out
	case string:
		return logredact.RedactText(redactURLPassword(val))
	default:
		return v
	}
}

// isSafeMetadataField 识别明确不含明文凭据的布尔/掩码元数据或路径配置字段名，
// 避免审批预览与 settings 脱敏误伤 hasToken / passwordEnabled / tokenMasked /
// tokenFingerprint / download.browserCookies / download.cookiesPath。
func isSafeMetadataField(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	compact := strings.NewReplacer("_", "", "-", "", ".", "").Replace(k)
	switch compact {
	case "hastoken", "haspassword", "hasapikey", "passwordenabled",
		"tokenmasked", "tokenfingerprint", "harnesstokenconfigured",
		"harnessauthmode", "harnessreadonly",
		"browsercookies", "cookiespath":
		return true
	default:
		return false
	}
}

// IsSensitiveFieldName 判断参数字段名是否属于敏感凭据字段（如 apiKey、key、password、token、secret 等）。
func IsSensitiveFieldName(key string) bool {
	return isSensitiveFieldName(key)
}

func isSensitiveFieldName(key string) bool {
	if isSafeMetadataField(key) {
		return false
	}
	k := strings.ToLower(strings.TrimSpace(key))
	compact := strings.NewReplacer("_", "", "-", "", ".", "").Replace(k)
	switch compact {
	case "key", "keys", "apikey", "token", "secret", "password", "pass",
		"cookie", "cookies", "credential", "credentials",
		"authorization", "auth", "uiconfirmnonce", "harnesstoken":
		return true
	}
	for _, needle := range []string{
		"secret", "password", "passphrase", "token", "apikey",
		"cookie", "credential", "authorization", "uiconfirmnonce", "privatekey",
	} {
		if strings.Contains(compact, needle) {
			return true
		}
	}
	return false
}

// IsRedactedSecretPlaceholder 判断传入的密钥值是否为明显的脱敏占位符（如 ***、******、sk-***、
// sk-******、Basic ******、Token ******、sk-1234****5678、[REDACTED]）或未解析的本地引用令牌，
// 防止模型误将脱敏掩码或过期引用写入配置或用于连通性探测。
func IsRedactedSecretPlaceholder(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if lower == "[redacted]" || lower == "<redacted>" || lower == "redacted" ||
		strings.HasPrefix(lower, "tl_secret_ref_") {
		return true
	}
	for _, scheme := range []string{"bearer ", "basic ", "token "} {
		if strings.HasPrefix(lower, scheme) {
			rest := strings.TrimSpace(trimmed[len(scheme):])
			if utf8.RuneCountInString(rest) >= 2 && isAllMaskChars(rest) {
				return true
			}
		}
	}
	if utf8.RuneCountInString(trimmed) >= 2 && isAllMaskChars(trimmed) {
		return true
	}
	// 包含连续 4 个及以上星号或圆点（例如 sk-1234****5678、sk-****abcd）
	if hasMaskRun(trimmed, 4) {
		return true
	}
	// 带常见前缀但主体全为 3 个及以上掩码字符（例如 sk-***、sk-•••、sk-******）
	if idx := strings.LastIndexAny(trimmed, "-_:"); idx >= 0 && idx+1 < len(trimmed) {
		suffix := trimmed[idx+1:]
		if utf8.RuneCountInString(suffix) >= 3 && isAllMaskChars(suffix) {
			return true
		}
	}
	return false
}

func isAllMaskChars(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r != '*' && r != '•' {
			return false
		}
	}
	return true
}

func hasMaskRun(s string, minRun int) bool {
	run := 0
	for _, r := range s {
		if r == '*' || r == '•' {
			run++
			if run >= minRun {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// runWithApproval 在必要时将 L2/L3 高危操作提交到共享 ApprovalBroker 等待用户 UI 确认。
func (s *Service) runWithApproval(ctx context.Context, spec ApprovalSpec, execFn func(context.Context) (any, error)) (any, *APIError) {
	broker := s.ApprovalBroker()
	if broker == nil || approval.ShouldBypassApproval(ctx) || (spec.Risk != approval.RiskHigh && spec.Risk != approval.RiskCritical) {
		res, err := execFn(ctx)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				return nil, apiErr
			}
			return nil, NewAPIError(ErrCodeInternal, err.Error())
		}
		return res, nil
	}

	source := spec.WaitOpts.Source
	if source == "" {
		source = "rest"
	}
	preview := SanitizeArgsPreview(spec.ArgsPreview)
	req := approval.Request{
		Source:            source,
		ToolName:          spec.ToolName,
		Domain:            spec.Domain,
		Risk:              spec.Risk,
		Summary:           spec.Summary,
		Target:            spec.Target,
		ArgsPreview:       preview,
		CanonicalArgsHash: approval.HashCanonicalArgs(spec.ArgsPreview),
	}

	submitted, err := broker.Submit(ctx, req, execFn)
	if err != nil {
		if errors.Is(err, approval.ErrNoUIClient) {
			return nil, NewAPIError(ErrCodeApprovalNoUIClient, "no active Web UI client available to confirm high-risk operation").
				WithDetails(map[string]any{"tool": spec.ToolName, "risk": spec.Risk})
		}
		return nil, NewAPIError(ErrCodeInternal, err.Error())
	}

	if !spec.WaitOpts.Wait {
		return nil, NewAPIError(ErrCodeApprovalPending, "operation requires user confirmation in Web UI").
			WithDetails(map[string]any{
				"status":     submitted.Status,
				"approvalId": submitted.ApprovalID,
				"expiresAt":  submitted.ExpiresAt,
				"risk":       submitted.Risk,
				"summary":    submitted.Summary,
			})
	}

	waitDur := spec.WaitOpts.WaitDur
	if waitDur <= 0 {
		if source == "mcp" {
			waitDur = 45 * time.Second
		} else {
			waitDur = 60 * time.Second
		}
	}

	resolved, execRes, waitErr := broker.Wait(ctx, submitted.ApprovalID, waitDur)
	if waitErr != nil {
		return nil, NewAPIError(ErrCodeApprovalPending, "approval wait interrupted").
			WithDetails(map[string]any{"approvalId": submitted.ApprovalID})
	}

	switch resolved.Status {
	case approval.StatusApproved:
		if execRes != nil && !execRes.Executed {
			return nil, NewAPIError(ErrCodeApprovalPending, "operation approved and still executing; call approval_wait to retrieve result").
				WithDetails(map[string]any{
					"status":     resolved.Status,
					"approvalId": resolved.ApprovalID,
					"executing":  true,
				})
		}
		if execRes != nil && execRes.Err != nil {
			var apiErr *APIError
			if errors.As(execRes.Err, &apiErr) {
				return nil, apiErr
			}
			return nil, NewAPIError(ErrCodeInternal, execRes.Err.Error())
		}
		if execRes != nil {
			return execRes.Result, nil
		}
		return map[string]any{"approved": true, "approvalId": resolved.ApprovalID}, nil
	case approval.StatusDenied, approval.StatusCanceled:
		return nil, NewAPIError(ErrCodeApprovalDenied, "operation denied by user").
			WithDetails(map[string]any{"approvalId": resolved.ApprovalID, "reason": resolved.DecisionReason})
	case approval.StatusTimeout:
		return nil, NewAPIError(ErrCodeApprovalTimeout, "approval timed out").
			WithDetails(map[string]any{"approvalId": resolved.ApprovalID})
	default:
		return nil, NewAPIError(ErrCodeApprovalPending, "operation is still pending user confirmation; call approval_wait to continue").
			WithDetails(map[string]any{
				"status":     resolved.Status,
				"approvalId": resolved.ApprovalID,
				"expiresAt":  resolved.ExpiresAt,
				"risk":       resolved.Risk,
				"summary":    resolved.Summary,
			})
	}
}

// ApprovalList 返回待批与近期已决审批单列表（绝不含 uiConfirmNonce）。
func (s *Service) ApprovalList(limit int) (map[string]any, *APIError) {
	broker := s.ApprovalBroker()
	if broker == nil {
		return map[string]any{"approvals": []approval.Request{}, "count": 0}, nil
	}
	if limit <= 0 {
		limit = 50
	}
	items := broker.List(limit)
	return map[string]any{"approvals": items, "count": len(items)}, nil
}

// ApprovalStatus 查询单条审批单状态与执行结果（绝不含 uiConfirmNonce）。
func (s *Service) ApprovalStatus(id string) (map[string]any, *APIError) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "approval id is required")
	}
	broker := s.ApprovalBroker()
	if broker == nil {
		return nil, NewAPIError(ErrCodeNotFound, "approval broker not initialized")
	}
	req, execRes, ok := broker.Get(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "approval not found")
	}
	out := map[string]any{"approval": req}
	if execRes != nil {
		out["execution"] = execRes
	}
	return out, nil
}

// ApprovalWait 阻塞等待审批单进入终态或达到 waitSec（默认 45s，上限 120s）。
func (s *Service) ApprovalWait(ctx context.Context, id string, waitSec int) (map[string]any, *APIError) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "approval id is required")
	}
	broker := s.ApprovalBroker()
	if broker == nil {
		return nil, NewAPIError(ErrCodeNotFound, "approval broker not initialized")
	}
	if waitSec <= 0 {
		waitSec = 45
	}
	if waitSec > 120 {
		waitSec = 120
	}
	req, execRes, err := broker.Wait(ctx, id, time.Duration(waitSec)*time.Second)
	if err != nil {
		if errors.Is(err, approval.ErrNotFound) {
			return nil, NewAPIError(ErrCodeNotFound, "approval not found")
		}
		return nil, NewAPIError(ErrCodeInternal, err.Error())
	}
	out := map[string]any{"approval": req}
	if execRes != nil {
		out["execution"] = execRes
	}
	return out, nil
}

// ApprovalCancel 由调用方撤销尚未决议的待批请求。
func (s *Service) ApprovalCancel(id string, reason string) (map[string]any, *APIError) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, NewAPIError(ErrCodeValidation, "approval id is required")
	}
	broker := s.ApprovalBroker()
	if broker == nil {
		return nil, NewAPIError(ErrCodeNotFound, "approval broker not initialized")
	}
	req, err := broker.Cancel(id, reason)
	if err != nil {
		if errors.Is(err, approval.ErrNotFound) {
			return nil, NewAPIError(ErrCodeNotFound, "approval not found")
		}
		if errors.Is(err, approval.ErrAlreadyResolved) {
			return nil, NewAPIError(ErrCodeConflict, "approval already resolved")
		}
		return nil, NewAPIError(ErrCodeInternal, err.Error())
	}
	return map[string]any{"approval": req}, nil
}
