// batch3_system.go — Harness Batch 3：系统配置、鉴权管理与进程生命周期控制。
//
// 覆盖 6 个工具 + 1 个只读 MCP Resource（REST + MCP 双协议共享）：
//   - settings_get（L0_READ，GET /api/harness/settings）+ Resource tinylab://settings
//   - settings_update（L1_LOW, dynamicRisk=true，PATCH /api/harness/settings）
//   - auth_status（L0_READ，GET /api/harness/auth/status）
//   - auth_password_configure（L3_CRITICAL，POST /api/harness/auth/password）
//   - system_reload（L2_HIGH，POST /api/harness/system/reload）
//   - system_shutdown（L3_CRITICAL，POST /api/harness/system/shutdown）
//
// 安全红线：
//  1. 明文只写不读：绝不回显 security.password / 密码密文/哈希、harness.token、
//     proxy URL 认证密码、auth_password_configure 密码入参或嵌套敏感键。
//  2. 防只读自解锁：harness.readOnly == true 时，所有 4 个写/控制操作
//     （settings_update / auth_password_configure / system_reload / system_shutdown）
//     在进入审批弹窗前即被 checkWrite() 拦截返回 403 READ_ONLY_MODE。
//  3. 双入口无旁路：REST 与 MCP 统一经由 *Approved 包装函数执行。
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/api/settings"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
)

const defaultShutdownDelay = 200 * time.Millisecond

// SettingsUpdateRequest / AuthPasswordConfigureRequest 定义 Batch 3 工具入参。
type AuthPasswordConfigureRequest struct {
	Action          string `json:"action"`
	Password        string `json:"password,omitempty"`
	CurrentPassword string `json:"currentPassword,omitempty"`
}

// SetShutdownDelay 覆盖 system_shutdown 的异步延迟窗口（默认 200ms；
// 单测可设为 0 以验证先返回成功再异步触发关闭回调）。
func (s *Service) SetShutdownDelay(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.lifecycleMu.Lock()
	s.shutdownDelay = d
	s.shutdownDelaySet = true
	s.lifecycleMu.Unlock()
}

func (s *Service) shutdownDelayDuration() time.Duration {
	s.lifecycleMu.RLock()
	defer s.lifecycleMu.RUnlock()
	if s.shutdownDelaySet {
		return s.shutdownDelay
	}
	return defaultShutdownDelay
}

// ---------------------------------------------------------------------------
// 严格 JSON 解码（1 MiB 上限 + 拒绝未知字段 + 拒绝尾部垃圾）
// ---------------------------------------------------------------------------

func decodeStrictJSONBytes(raw []byte, target any) *APIError {
	if len(raw) > (1 << 20) {
		return NewAPIError(ErrCodeValidation, "request body exceeds 1 MiB limit")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return NewAPIError(ErrCodeValidation, "invalid JSON body: unexpected trailing data")
	}
	return nil
}

func decodeHarnessJSONStrictRaw(w http.ResponseWriter, r *http.Request, allowEmpty bool) ([]byte, *APIError) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowEmpty {
			return []byte("{}"), nil
		}
		return nil, NewAPIError(ErrCodeValidation, "request body is required")
	}
	return trimmed, nil
}

// ---------------------------------------------------------------------------
// 深度脱敏与 URL 凭据脱敏
// ---------------------------------------------------------------------------

var urlUserInfoPassRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^/\s@]+)(@)`)
var bareUserInfoPassRe = regexp.MustCompile(`(^|[\s,])([^/\s:@]+:)([^/\s@]+)(@[^\s:/]+(?::\d+)?)`)

// redactURLPassword 对任意字符串中的 URL/代理认证密码段进行脱敏。
// 例如：http://user:pass@127.0.0.1:2080 -> http://user:***@127.0.0.1:2080
func redactURLPassword(s string) string {
	if s == "" || !strings.Contains(s, "@") {
		return s
	}
	// 先尝试标准 URL 解析（兼容含特殊字符的密码）
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.User != nil {
			if _, hasPass := u.User.Password(); hasPass {
				u.User = url.UserPassword(u.User.Username(), "***")
				// url.URL.String 会把 *** 编码，手动恢复可读掩码
				return strings.ReplaceAll(u.String(), "%2A%2A%2A", "***")
			}
		}
	}
	out := urlUserInfoPassRe.ReplaceAllString(s, "${1}***${3}")
	out = bareUserInfoPassRe.ReplaceAllString(out, "${1}${2}***${4}")
	return out
}

// isSafeMetadataField 识别明确不含明文凭据的布尔/掩码元数据字段名，
// 避免深度脱敏误伤 hasToken / passwordEnabled / tokenMasked / tokenFingerprint。
func isSafeMetadataField(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "hastoken", "haspassword", "hasapikey", "passwordenabled",
		"tokenmasked", "tokenfingerprint", "harnesstokenconfigured",
		"harnessauthmode", "harnessreadonly":
		return true
	default:
		return false
	}
}

func isStrictSensitiveKey(key string) bool {
	if isSafeMetadataField(key) {
		return false
	}
	k := strings.ToLower(strings.TrimSpace(key))
	compact := strings.NewReplacer("_", "", "-", "", ".", "").Replace(k)
	if compact == "encryptionkey" || compact == "passwordencrypted" || compact == "hash" || compact == "passwordhash" {
		return true
	}
	return isSensitiveFieldName(key)
}

func deepRedactSettings(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isStrictSensitiveKey(k) {
				out[k] = "***"
				continue
			}
			out[k] = deepRedactSettings(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = deepRedactSettings(item)
		}
		return out
	case string:
		return redactURLPassword(val)
	default:
		return v
	}
}

func maskSecretValue(secret string) string {
	if secret == "" {
		return ""
	}
	return maskKey(secret)
}

func fingerprintSecret(secret string) string {
	if secret == "" {
		return ""
	}
	return keyFingerprint(secret)
}

func (s *Service) buildFallbackSettingsMap(cfg config.Config) map[string]any {
	return map[string]any{
		"port":               cfg.Port,
		"consoleLogMaxLines": cfg.ConsoleLogMaxLines,
		"usageRingSize":      cfg.UsageRingSize,
		"rotation":           cfg.Rotation,
		"enablePlayground":   cfg.EnablePlayground,
		"quickSlotOnly":      cfg.QuickSlotOnly,
		"trace": map[string]any{
			"enabled":    cfg.Trace.Enabled,
			"retainDays": cfg.Trace.RetainDays,
			"maxDiskMB":  cfg.Trace.MaxDiskMB,
			"logDir":     cfg.Trace.LogDir,
		},
		"proxy":          cfg.Proxy,
		"server":         cfg.Server,
		"imageSaveDir":   cfg.ImageSaveDir,
		"docDir":         cfg.DocDir,
		"gamesDir":       cfg.GamesDir,
		"musicDir":       cfg.MusicDir,
		"storyDir":       cfg.StoryDir,
		"download":       cfg.Download,
		"shortcuts":      cfg.Shortcuts,
		"theme":          cfg.Theme,
		"archive":        cfg.Archive,
		"assistant":      cfg.Assistant,
		"pet":            cfg.Pet,
		"galleryExclude": cfg.GalleryExclude,
		"localEngines": map[string]any{
			"enabled": cfg.LocalEngines.Enabled,
		},
	}
}

// ---------------------------------------------------------------------------
// 3.1 settings_get（L0_READ）+ MCP Resource tinylab://settings
// ---------------------------------------------------------------------------

// SettingsGet 返回严格脱敏的系统配置视图（供 REST / MCP tool / MCP Resource 共用）。
func (s *Service) SettingsGet() (map[string]any, *APIError) {
	cfg := s.deps.Reg.Config()
	rc := s.Runtime()

	cb := s.systemCallbacks()
	var raw map[string]any
	if cb.SettingsGet != nil {
		raw = cb.SettingsGet()
	}
	if raw == nil {
		raw = s.buildFallbackSettingsMap(cfg)
	}

	// JSON round-trip 归一化所有嵌套结构体，确保深度脱敏遍历无遗漏。
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, NewAPIError(ErrCodeInternal, "failed to serialize settings view")
	}
	var normalized map[string]any
	if err := json.Unmarshal(b, &normalized); err != nil {
		return nil, NewAPIError(ErrCodeInternal, "failed to normalize settings view")
	}

	sanitized, _ := deepRedactSettings(normalized).(map[string]any)
	if sanitized == nil {
		sanitized = map[string]any{}
	}

	// 强制覆盖安全敏感段落，绝不暴露 password/passwordEncrypted/encryptionKey/hasPassword/token/apiKey/redactSensitive。
	sanitized["security"] = map[string]any{
		"passwordEnabled": cfg.Security.PasswordEnabled,
	}
	sanitized["harness"] = map[string]any{
		"enabled":          true,
		"readOnly":         rc.ReadOnly,
		"port":             rc.Port,
		"hasToken":         rc.Token != "",
		"tokenMasked":      maskSecretValue(rc.Token),
		"tokenFingerprint": fingerprintSecret(rc.Token),
		"maxInvokeBodyMB":  rc.MaxInvokeBodyMB,
		"maxConcurrency":   rc.MaxConcurrency,
		"streamTimeoutSec": rc.StreamTimeoutSec,
	}
	sanitized["anySearch"] = map[string]any{
		"hasApiKey":  cfg.AnySearch.APIKey != "",
		"maxResults": cfg.AnySearch.MaxResults,
	}

	// trace 段落保持与 monitor_snapshot 一致的脱敏红线，不返回 redactSensitive 开关。
	if tm, ok := sanitized["trace"].(map[string]any); ok {
		delete(tm, "redactSensitive")
		sanitized["trace"] = tm
	}
	return sanitized, nil
}

// ---------------------------------------------------------------------------
// 3.2 settings_update（动态 L1_LOW / L2_HIGH / L3_CRITICAL）
// ---------------------------------------------------------------------------

// classifySettingsUpdateRisk 计算本次 patch 触及字段的最高风险等级与摘要原因。
func classifySettingsUpdateRisk(touched map[string]any, patch settings.SettingsPatch) (approval.RiskLevel, []string, string) {
	keys := make([]string, 0, len(touched))
	for k := range touched {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	risk := approval.RiskLow
	var reasons []string
	bump := func(r approval.RiskLevel, label string) {
		reasons = append(reasons, label)
		if r == approval.RiskCritical {
			risk = approval.RiskCritical
		} else if r == approval.RiskHigh && risk == approval.RiskLow {
			risk = approval.RiskHigh
		}
	}

	for _, k := range keys {
		switch k {
		case "port", "server", "proxy", "security", "harness", "localEngines":
			if k == "harness" {
				if hm, ok := touched["harness"].(map[string]any); ok {
					var subKeys []string
					for sk := range hm {
						subKeys = append(subKeys, "harness."+sk)
					}
					sort.Strings(subKeys)
					if len(subKeys) > 0 {
						bump(approval.RiskCritical, strings.Join(subKeys, ", "))
						continue
					}
				}
			}
			bump(approval.RiskCritical, k)

		case "trace":
			if patch.Trace != nil && patch.Trace.RedactSensitive != nil && !*patch.Trace.RedactSensitive {
				bump(approval.RiskCritical, "trace.redactSensitive=false")
			} else {
				bump(approval.RiskHigh, "trace")
			}

		case "rotation", "download", "archive", "assistant", "pet", "anySearch", "galleryExclude",
			"imageSaveDir", "docDir", "gamesDir", "musicDir", "storyDir":
			bump(approval.RiskHigh, k)

		case "theme", "consoleLogMaxLines", "usageRingSize", "quickSlotOnly", "debugMode", "shortcuts", "enablePlayground":
			// 纯偏好/轻量参数保持 L1_LOW

		default:
			// Fail-closed：未知或新增未分级字段至少按 L2_HIGH 确认。
			bump(approval.RiskHigh, k)
		}
	}

	var summary string
	switch risk {
	case approval.RiskCritical:
		summary = fmt.Sprintf("更新系统高危配置（%s）", strings.Join(reasons, ", "))
	case approval.RiskHigh:
		summary = fmt.Sprintf("更新系统配置（%s）", strings.Join(reasons, ", "))
	default:
		summary = fmt.Sprintf("更新系统偏好配置（%s）", strings.Join(keys, ", "))
	}
	return risk, keys, summary
}

func (s *Service) precheckSettingsPatch(patch settings.SettingsPatch) *APIError {
	if patch.Port != nil && (*patch.Port < 1 || *patch.Port > 65535) {
		return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid port number: %d", *patch.Port))
	}
	if patch.ConsoleLogMaxLines != nil && *patch.ConsoleLogMaxLines < 1 {
		return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid consoleLogMaxLines: %d", *patch.ConsoleLogMaxLines))
	}
	if patch.UsageRingSize != nil && *patch.UsageRingSize < 1 {
		return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid usageRingSize: %d", *patch.UsageRingSize))
	}
	if patch.Proxy != nil && patch.Proxy.Enabled {
		if strings.TrimSpace(patch.Proxy.Host) == "" {
			return NewAPIError(ErrCodeValidation, "proxy host is required")
		}
		portStr := strings.TrimSpace(patch.Proxy.Port)
		if p, err := strconv.Atoi(portStr); err != nil || p < 1 || p > 65535 {
			return NewAPIError(ErrCodeValidation, "proxy port must be a number between 1 and 65535")
		}
	}
	if patch.Security != nil && patch.Security.PasswordEnabled != nil && *patch.Security.PasswordEnabled {
		cfg := s.deps.Reg.Config()
		if patch.Security.Password == "" && cfg.Security.PasswordEncrypted == "" {
			return NewAPIError(ErrCodeValidation, "cannot enable password protection without setting a password")
		}
	}
	if patch.Harness != nil {
		if patch.Harness.Port != nil && (*patch.Harness.Port < 0 || *patch.Harness.Port > 65535) {
			return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid harness.port: %d", *patch.Harness.Port))
		}
		if patch.Harness.MaxInvokeBodyMB != nil && (*patch.Harness.MaxInvokeBodyMB < 1 || *patch.Harness.MaxInvokeBodyMB > 64) {
			return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid harness.maxInvokeBodyMB: %d (1-64)", *patch.Harness.MaxInvokeBodyMB))
		}
		if patch.Harness.MaxConcurrency != nil && (*patch.Harness.MaxConcurrency < 1 || *patch.Harness.MaxConcurrency > 64) {
			return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid harness.maxConcurrency: %d (1-64)", *patch.Harness.MaxConcurrency))
		}
		if patch.Harness.StreamTimeoutSec != nil && (*patch.Harness.StreamTimeoutSec < 1 || *patch.Harness.StreamTimeoutSec > 300) {
			return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid harness.streamTimeoutSec: %d (1-300)", *patch.Harness.StreamTimeoutSec))
		}
	}
	if patch.GalleryExclude != nil {
		if patch.GalleryExclude.Scope != nil {
			sc := strings.ToLower(strings.TrimSpace(*patch.GalleryExclude.Scope))
			if sc != config.GalleryExcludeScopeAll && sc != config.GalleryExcludeScopeHead && sc != config.GalleryExcludeScopeTail {
				return NewAPIError(ErrCodeValidation, "invalid galleryExclude.scope (must be all, head, or tail)")
			}
		}
		if patch.GalleryExclude.Count != nil && (*patch.GalleryExclude.Count < 1 || *patch.GalleryExclude.Count > 100000) {
			return NewAPIError(ErrCodeValidation, "invalid galleryExclude.count (must be between 1 and 100000)")
		}
	}
	return nil
}

func redactSettingsSecrets(msg string, patch settings.SettingsPatch) string {
	out := redactURLPassword(msg)
	if patch.Security != nil && patch.Security.Password != "" {
		out = redactSecret(out, patch.Security.Password)
	}
	if patch.Harness != nil && patch.Harness.Token != nil && *patch.Harness.Token != "" {
		out = redactSecret(out, *patch.Harness.Token)
	}
	if patch.AnySearch != nil && patch.AnySearch.APIKey != nil && *patch.AnySearch.APIKey != "" {
		out = redactSecret(out, *patch.AnySearch.APIKey)
	}
	return out
}

// SettingsUpdateApproved 带严格未知字段解码、防只读自解锁、动态 L1/L2/L3 分级
// 与脱敏审批预览的系统配置更新入口（REST 与 MCP 共用）。
func (s *Service) SettingsUpdateApproved(ctx context.Context, rawJSON []byte, opts ApprovalWaitOptions) (any, *APIError) {
	// 防只读自解锁红线：必须最先检查 readOnly，绝不允许进入审批弹窗或修改 harness.readOnly=false。
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	var patch settings.SettingsPatch
	if apiErr := decodeStrictJSONBytes(rawJSON, &patch); apiErr != nil {
		return nil, apiErr
	}
	var touched map[string]any
	if err := json.Unmarshal(rawJSON, &touched); err != nil || touched == nil {
		return nil, NewAPIError(ErrCodeValidation, "invalid JSON object")
	}
	if len(touched) == 0 {
		return nil, NewAPIError(ErrCodeValidation, "at least one setting field is required")
	}
	if apiErr := s.precheckSettingsPatch(patch); apiErr != nil {
		return nil, apiErr
	}
	cb := s.systemCallbacks()
	if cb.SettingsUpdate == nil {
		return nil, NewAPIError(ErrCodeInternal, "settings update callback is not wired")
	}

	risk, updatedFields, summary := classifySettingsUpdateRisk(touched, patch)
	preview := deepRedactSettings(touched)
	// 显式确保关键敏感字段在 preview 中为 "***"
	if pm, ok := preview.(map[string]any); ok {
		if sec, ok := pm["security"].(map[string]any); ok {
			if _, has := sec["password"]; has {
				sec["password"] = "***"
			}
		}
		if hm, ok := pm["harness"].(map[string]any); ok {
			if _, has := hm["token"]; has {
				hm["token"] = "***"
			}
		}
		if px, ok := pm["proxy"].(map[string]any); ok {
			for k, v := range px {
				if sv, isStr := v.(string); isStr {
					px[k] = redactURLPassword(sv)
				}
			}
		}
	}

	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "settings_update",
		Domain:      "settings",
		Risk:        risk,
		Summary:     summary,
		Target:      strings.Join(updatedFields, ","),
		ArgsPreview: preview,
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		res, status, err := cb.SettingsUpdate(patch)
		if err != nil {
			safeMsg := redactSettingsSecrets(err.Error(), patch)
			return nil, mapHTTPStatusToAPIError(status, safeMsg)
		}
		view, apiErr := s.SettingsGet()
		if apiErr != nil {
			return nil, apiErr
		}
		out := map[string]any{
			"ok":            true,
			"updatedFields": updatedFields,
			"riskLevel":     string(risk),
			"settings":      view,
		}
		if res != nil && res.Restart {
			out["restart"] = true
			out["port"] = res.Port
		}
		return out, nil
	})
}

// ---------------------------------------------------------------------------
// 3.3 auth_status（L0_READ）与 auth_password_configure（L3_CRITICAL）
// ---------------------------------------------------------------------------

// AuthStatus 返回管理密码与 Harness 鉴权模式状态（绝不返回任何密钥或密码哈希）。
func (s *Service) AuthStatus() (map[string]any, *APIError) {
	token, passwordEnabled := s.AuthConfig()
	rc := s.Runtime()
	tokenConfigured := token != ""
	mode := "passwordless-loopback"
	if passwordEnabled && !tokenConfigured {
		mode = "fail-closed-token-required"
	} else if tokenConfigured {
		mode = "token-protected"
	}
	return map[string]any{
		"passwordEnabled":        passwordEnabled,
		"harnessTokenConfigured": tokenConfigured,
		"harnessReadOnly":        rc.ReadOnly,
		"harnessAuthMode":        mode,
	}, nil
}

// AuthPasswordConfigureApproved 带 L3_CRITICAL 强确认与全链路密码脱敏的密码配置入口。
func (s *Service) AuthPasswordConfigureApproved(ctx context.Context, rawJSON []byte, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	var req AuthPasswordConfigureRequest
	if apiErr := decodeStrictJSONBytes(rawJSON, &req); apiErr != nil {
		return nil, apiErr
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "setup", "change", "disable":
	default:
		return nil, NewAPIError(ErrCodeValidation, "invalid action (must be setup, change, or disable)")
	}
	if (action == "setup" || action == "change") && strings.TrimSpace(req.Password) == "" {
		return nil, NewAPIError(ErrCodeValidation, "password is required for action "+action)
	}
	_, passwordEnabled := s.AuthConfig()
	if action == "setup" && passwordEnabled {
		return nil, NewAPIError(ErrCodeConflict, "password protection is already configured; use change")
	}
	if action == "change" && !passwordEnabled {
		return nil, NewAPIError(ErrCodeConflict, "password protection is disabled; use setup")
	}
	cb := s.systemCallbacks()
	if cb.AuthPasswordConfigure == nil {
		return nil, NewAPIError(ErrCodeInternal, "auth password configure callback is not wired")
	}

	token, _ := s.AuthConfig()
	emptyTokenWarning := ""
	summary := "关闭管理密码保护"
	switch action {
	case "setup":
		summary = "首次开启管理密码保护"
		if token == "" {
			emptyTokenWarning = "harness.token is empty; subsequent Harness requests will fail-closed until a token is configured"
			summary += "（警告：harness.token 为空，开启后后续 Harness 请求将 fail-closed 直至配置 token）"
		}
	case "change":
		summary = "修改管理密码"
	}

	// 显式清空/掩码密码参数，绝不进入弹窗、日志、Trace 或审批历史。
	preview := map[string]any{
		"action": action,
	}
	if action == "setup" || action == "change" || req.Password != "" {
		preview["password"] = "***"
	}
	if req.CurrentPassword != "" {
		preview["currentPassword"] = "***"
	}
	if emptyTokenWarning != "" {
		preview["warning"] = emptyTokenWarning
	}

	pw := req.Password
	curPw := req.CurrentPassword
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "auth_password_configure",
		Domain:      "auth",
		Risk:        approval.RiskCritical,
		Summary:     summary,
		Target:      "auth.password",
		ArgsPreview: preview,
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		warning, status, err := cb.AuthPasswordConfigure(action, pw, curPw)
		if err != nil {
			safeMsg := redactSecret(redactSecret(err.Error(), pw), curPw)
			return nil, mapHTTPStatusToAPIError(status, safeMsg)
		}
		_, nowEnabled := s.AuthConfig()
		out := map[string]any{
			"ok":              true,
			"action":          action,
			"passwordEnabled": nowEnabled,
		}
		if warning == "" && emptyTokenWarning != "" {
			warning = emptyTokenWarning
		}
		if warning != "" {
			out["warning"] = warning
		}
		return out, nil
	})
}

// ---------------------------------------------------------------------------
// 3.4 system_reload（L2_HIGH）与 system_shutdown（L3_CRITICAL）
// ---------------------------------------------------------------------------

// SystemReloadApproved 带 L2_HIGH 审批门控的配置热重载入口。
func (s *Service) SystemReloadApproved(ctx context.Context, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	cb := s.systemCallbacks()
	if cb.Reload == nil {
		return nil, NewAPIError(ErrCodeInternal, "reload callback is not wired")
	}
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "system_reload",
		Domain:      "system",
		Risk:        approval.RiskHigh,
		Summary:     "从磁盘 config.yaml 热重载系统配置并刷新运行时组件",
		Target:      "system.config",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		status, err := cb.Reload()
		if err != nil {
			return nil, mapHTTPStatusToAPIError(status, err.Error())
		}
		return map[string]any{
			"ok":       true,
			"reloaded": true,
			"message":  "configuration reloaded from disk",
		}, nil
	})
}

// SystemShutdownApproved 带 L3_CRITICAL 强确认的优雅关闭入口。
// 审批通过后先返回成功响应，再通过受控延迟 goroutine 异步触发 Shutdown 回调。
func (s *Service) SystemShutdownApproved(ctx context.Context, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	cb := s.systemCallbacks()
	if cb.Shutdown == nil {
		return nil, NewAPIError(ErrCodeInternal, "shutdown callback is not wired")
	}
	shutdownFn := cb.Shutdown
	delay := s.shutdownDelayDuration()
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "system_shutdown",
		Domain:      "system",
		Risk:        approval.RiskCritical,
		Summary:     "优雅关闭 TinyLab 进程（将中断所有活跃连接与在途请求）",
		Target:      "system.process",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		go func() {
			if delay > 0 {
				time.Sleep(delay)
			}
			shutdownFn()
		}()
		return map[string]any{
			"ok":           true,
			"shuttingDown": true,
			"message":      "TinyLab graceful shutdown initiated",
		}, nil
	})
}

func mapHTTPStatusToAPIError(status int, msg string) *APIError {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return NewAPIError(ErrCodeValidation, msg)
	case http.StatusUnauthorized:
		return NewAPIError(ErrCodeUnauthorized, msg)
	case http.StatusForbidden:
		return NewAPIError(ErrCodeApprovalDenied, msg)
	case http.StatusNotFound:
		return NewAPIError(ErrCodeNotFound, msg)
	case http.StatusConflict:
		return NewAPIError(ErrCodeConflict, msg)
	case http.StatusServiceUnavailable:
		return NewAPIError(ErrCodeFreeHubNotReady, msg)
	default:
		return NewAPIError(ErrCodeInternal, msg)
	}
}

// ---------------------------------------------------------------------------
// REST handlers（挂载在 r.Route("/api/harness", ...) 内部）
// ---------------------------------------------------------------------------

func (s *Service) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.SettingsGet()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, false)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.SettingsUpdateApproved(r.Context(), raw, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	data, apiErr := s.AuthStatus()
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleAuthPasswordConfigure(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, false)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.AuthPasswordConfigureApproved(r.Context(), raw, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleSystemReload(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, true)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	var empty struct{}
	if apiErr := decodeStrictJSONBytes(raw, &empty); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.SystemReloadApproved(r.Context(), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleSystemShutdown(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, true)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	var empty struct{}
	if apiErr := decodeStrictJSONBytes(raw, &empty); apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.SystemShutdownApproved(r.Context(), approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}
