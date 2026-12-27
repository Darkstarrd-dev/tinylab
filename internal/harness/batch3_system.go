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
//  3. trace.redactSensitive 对 Harness API 严格不可见且不可修改（仅限本地 Web UI）。
//  4. 严格精确 JSON 键名匹配并拒绝重复/大小写变体键；风险分级仅以已解码结构体
//     SettingsPatch 非 nil 字段为唯一真相源，彻底消除大小写解析器差异降级漏洞。
//  5. 双入口无旁路：REST 与 MCP 统一经由 *Approved 包装函数执行。
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/settings"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/procutil"
)

const defaultShutdownDelay = 200 * time.Millisecond

const failClosedEmptyTokenWarning = "harness.token is empty; subsequent Harness requests will fail-closed until a token is configured"

// AuthPasswordConfigureRequest 定义 auth_password_configure 工具入参。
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
// 严格 JSON 解码（1 MiB 上限 + 精确键名匹配 + 拒绝重复/大小写变体键 + 拒绝尾部垃圾）
// ---------------------------------------------------------------------------

func decodeStrictJSONBytes(raw []byte, target any) *APIError {
	if len(raw) > (1 << 20) {
		return NewAPIError(ErrCodeValidation, "request body exceeds 1 MiB limit")
	}
	if apiErr := validateStrictJSONKeys(raw, reflect.TypeOf(target)); apiErr != nil {
		return apiErr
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

// validateStrictJSONKeys 逐 token 遍历 JSON 并对每个对象执行：
//  1. 拒绝精确重复键与大小写折叠重复键（如同时传 "harness" 与 "Harness"）；
//  2. 若目标类型为 struct，强制要求键名与结构体 JSON tag 精确区分大小写匹配；
//  3. 拦截本地专属 trace.redactSensitive 键（无论值为 bool 还是 null）。
func validateStrictJSONKeys(raw []byte, targetType reflect.Type) *APIError {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkStrictJSONValue(dec, targetType, ""); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return NewAPIError(ErrCodeValidation, "invalid JSON body: unexpected trailing data")
	}
	return nil
}

func unwrapJSONTargetType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return t
}

func structJSONFields(t reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" && !f.Anonymous {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name := f.Name
		if tag != "" {
			parts := strings.Split(tag, ",")
			if parts[0] != "" {
				name = parts[0]
			}
		} else if f.Anonymous {
			et := unwrapJSONTargetType(f.Type)
			if et != nil && et.Kind() == reflect.Struct {
				for k, v := range structJSONFields(et) {
					fields[k] = v
				}
				continue
			}
		}
		fields[name] = f.Type
	}
	return fields
}

func walkStrictJSONValue(dec *json.Decoder, targetType reflect.Type, path string) *APIError {
	tok, err := dec.Token()
	if err != nil {
		return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	tt := unwrapJSONTargetType(targetType)
	switch delim {
	case '{':
		var allowed map[string]reflect.Type
		var mapValType reflect.Type
		if tt != nil && tt.Kind() == reflect.Struct {
			allowed = structJSONFields(tt)
		} else if tt != nil && tt.Kind() == reflect.Map {
			mapValType = tt.Elem()
		}
		seenExact := make(map[string]struct{})
		seenFold := make(map[string]string)
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
			}
			key, ok := keyTok.(string)
			if !ok {
				return NewAPIError(ErrCodeValidation, "invalid JSON object key")
			}
			if _, dup := seenExact[key]; dup {
				return NewAPIError(ErrCodeValidation, fmt.Sprintf("duplicate JSON field %q", joinJSONPath(path, key)))
			}
			lowerKey := strings.ToLower(key)
			if prev, dup := seenFold[lowerKey]; dup {
				return NewAPIError(ErrCodeValidation, fmt.Sprintf("duplicate case-variant JSON fields %q and %q", joinJSONPath(path, prev), joinJSONPath(path, key)))
			}
			seenExact[key] = struct{}{}
			seenFold[lowerKey] = key

			fullPath := joinJSONPath(path, key)
			if fullPath == "trace.redactSensitive" || strings.EqualFold(fullPath, "trace.redactSensitive") {
				return NewAPIError(ErrCodeValidation, "trace.redactSensitive is local-only and cannot be modified via Harness API")
			}
			if strings.EqualFold(fullPath, "assistant.advancedMode") || strings.HasPrefix(strings.ToLower(fullPath), "assistant.advancedmode.") {
				return NewAPIError(ErrCodeValidation, "assistant.advancedMode is local-only and cannot be modified via Harness API")
			}

			var childType reflect.Type
			if allowed != nil {
				ft, exists := allowed[key]
				if !exists {
					return NewAPIError(ErrCodeValidation, fmt.Sprintf("unknown or mismatched-case field %q", fullPath))
				}
				childType = ft
			} else if mapValType != nil {
				childType = mapValType
			}
			if apiErr := walkStrictJSONValue(dec, childType, fullPath); apiErr != nil {
				return apiErr
			}
		}
		if _, err := dec.Token(); err != nil {
			return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
		}
		return nil

	case '[':
		var elemType reflect.Type
		if tt != nil && (tt.Kind() == reflect.Slice || tt.Kind() == reflect.Array) {
			elemType = tt.Elem()
		}
		idx := 0
		for dec.More() {
			if apiErr := walkStrictJSONValue(dec, elemType, fmt.Sprintf("%s[%d]", path, idx)); apiErr != nil {
				return apiErr
			}
			idx++
		}
		if _, err := dec.Token(); err != nil {
			return NewAPIError(ErrCodeValidation, "invalid JSON body: "+err.Error())
		}
		return nil

	default:
		return NewAPIError(ErrCodeValidation, "invalid JSON delimiter")
	}
}

func joinJSONPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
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

// schemePrefixRe 匹配任意 URL scheme:// 起始位置。
var schemePrefixRe = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://`)

// bareProxyCredRe 仅匹配带 IPv4 / [IPv6] / 明确 :port 主机的裸 user:pass@host 凭据，
// 支持含未编码 '@' 的密码（贪婪匹配至最后一个 '@'），同时避免误伤普通邮箱（如 contact:alice@example.com）。
var bareProxyCredRe = regexp.MustCompile(`(^|[\s,="'])([^/\s:@="']+:[^/\s="']+)(@(?:\[[0-9a-fA-F:]+\](?::\d+)?|\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?|[^\s:/?#="']+:\d+))`)

// redactURLPassword 对任意字符串中的 URL/代理认证密码段进行脱敏：
//   - 含 scheme:// 的 URL：按 authority 段（scheme:// 后、首个 /?# 或空白前）中
//     最后一个 '@' 切分 userinfo 与 host，确保含未编码 '@' 的密码完整脱敏；
//   - 裸 user:pass@host：支持 IPv4 / [IPv6] / host:port，不误伤普通邮箱。
func redactURLPassword(s string) string {
	if s == "" || !strings.Contains(s, "@") {
		return s
	}
	out := s
	if strings.Contains(out, "://") {
		locs := schemePrefixRe.FindAllStringIndex(out, -1)
		if len(locs) > 0 {
			var b strings.Builder
			cursor := 0
			for _, loc := range locs {
				if loc[0] < cursor {
					continue
				}
				b.WriteString(out[cursor:loc[1]])
				authStart := loc[1]
				authEnd := len(out)
				for i := authStart; i < len(out); i++ {
					switch out[i] {
					case '/', '?', '#', ' ', '\t', '\r', '\n', '"', '\'':
						authEnd = i
						i = len(out)
					}
				}
				authority := out[authStart:authEnd]
				if atIdx := strings.LastIndexByte(authority, '@'); atIdx > 0 {
					userInfo := authority[:atIdx]
					hostPart := authority[atIdx:]
					if colonIdx := strings.IndexByte(userInfo, ':'); colonIdx >= 0 {
						b.WriteString(userInfo[:colonIdx+1])
						b.WriteString("***")
						b.WriteString(hostPart)
					} else {
						b.WriteString(authority)
					}
				} else {
					b.WriteString(authority)
				}
				cursor = authEnd
			}
			b.WriteString(out[cursor:])
			out = b.String()
		}
	}
	out = bareProxyCredRe.ReplaceAllStringFunc(out, func(match string) string {
		subs := bareProxyCredRe.FindStringSubmatch(match)
		if len(subs) != 4 {
			return match
		}
		prefix, userInfo, hostPart := subs[1], subs[2], subs[3]
		colonIdx := strings.IndexByte(userInfo, ':')
		if colonIdx < 0 {
			return match
		}
		return prefix + userInfo[:colonIdx+1] + "***" + hostPart
	})
	return out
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

	// trace 段落保持既有红线：绝不暴露本地 redactSensitive 开关。
	if tm, ok := sanitized["trace"].(map[string]any); ok {
		delete(tm, "redactSensitive")
		sanitized["trace"] = tm
	}
	// assistant.advancedMode 红线：仅暴露非敏感布尔摘要，绝不向 MCP/Harness 泄露宿主机 workspaceRoot 路径。
	if am, ok := sanitized["assistant"].(map[string]any); ok {
		am["advancedMode"] = map[string]any{
			"enabled":             cfg.Assistant.AdvancedMode.Enabled,
			"workspaceConfigured": strings.TrimSpace(cfg.Assistant.AdvancedMode.WorkspaceRoot) != "",
		}
		sanitized["assistant"] = am
	}
	return sanitized, nil
}

// ---------------------------------------------------------------------------
// 3.2 settings_update（动态 L1_LOW / L2_HIGH / L3_CRITICAL）
// ---------------------------------------------------------------------------

// classifySettingsUpdateRisk 严格基于已解码的 settings.SettingsPatch 非 nil 字段
// 判定风险等级与规范 updatedFields，杜绝任何 JSON 键名大小写解析器差异降级漏洞。
func classifySettingsUpdateRisk(patch settings.SettingsPatch) (approval.RiskLevel, []string, string) {
	risk := approval.RiskLow
	var updatedFields []string
	var reasons []string

	bump := func(r approval.RiskLevel, label string) {
		reasons = append(reasons, label)
		if r == approval.RiskCritical {
			risk = approval.RiskCritical
		} else if r == approval.RiskHigh && risk == approval.RiskLow {
			risk = approval.RiskHigh
		}
	}

	// L3_CRITICAL 顶层字段
	if patch.Port != nil {
		updatedFields = append(updatedFields, "port")
		bump(approval.RiskCritical, "port")
	}
	if patch.Server != nil {
		updatedFields = append(updatedFields, "server")
		bump(approval.RiskCritical, "server")
	}
	if patch.Proxy != nil {
		updatedFields = append(updatedFields, "proxy")
		bump(approval.RiskCritical, "proxy")
	}
	if patch.Security != nil {
		updatedFields = append(updatedFields, "security")
		bump(approval.RiskCritical, "security")
	}
	if patch.Harness != nil {
		updatedFields = append(updatedFields, "harness")
		var sub []string
		if patch.Harness.Port != nil {
			sub = append(sub, "harness.port")
		}
		if patch.Harness.Token != nil {
			sub = append(sub, "harness.token")
		}
		if patch.Harness.ReadOnly != nil {
			sub = append(sub, "harness.readOnly")
		}
		if patch.Harness.MaxInvokeBodyMB != nil {
			sub = append(sub, "harness.maxInvokeBodyMB")
		}
		if patch.Harness.MaxConcurrency != nil {
			sub = append(sub, "harness.maxConcurrency")
		}
		if patch.Harness.StreamTimeoutSec != nil {
			sub = append(sub, "harness.streamTimeoutSec")
		}
		if len(sub) > 0 {
			bump(approval.RiskCritical, strings.Join(sub, ", "))
		} else {
			bump(approval.RiskCritical, "harness")
		}
	}
	if patch.LocalEngines != nil {
		updatedFields = append(updatedFields, "localEngines")
		bump(approval.RiskCritical, "localEngines")
	}

	// 条件 L3_CRITICAL / L2_HIGH 模块
	if patch.Download != nil {
		updatedFields = append(updatedFields, "download")
		var l3Sub []string
		if patch.Download.YtDlpPath != nil {
			l3Sub = append(l3Sub, "download.ytDlpPath")
		}
		if patch.Download.FfmpegPath != nil {
			l3Sub = append(l3Sub, "download.ffmpegPath")
		}
		if patch.Download.BrowserCookies != nil {
			l3Sub = append(l3Sub, "download.browserCookies")
		}
		if patch.Download.CookiesPath != nil {
			l3Sub = append(l3Sub, "download.cookiesPath")
		}
		if len(l3Sub) > 0 {
			bump(approval.RiskCritical, strings.Join(l3Sub, ", "))
		} else {
			bump(approval.RiskHigh, "download")
		}
	}
	if patch.Archive != nil {
		updatedFields = append(updatedFields, "archive")
		var l3Sub []string
		if patch.Archive.SevenZipPath != nil {
			l3Sub = append(l3Sub, "archive.sevenZipPath")
		}
		if patch.Archive.RarPath != nil {
			l3Sub = append(l3Sub, "archive.rarPath")
		}
		if len(l3Sub) > 0 {
			bump(approval.RiskCritical, strings.Join(l3Sub, ", "))
		} else {
			bump(approval.RiskHigh, "archive")
		}
	}
	if patch.Assistant != nil {
		updatedFields = append(updatedFields, "assistant")
		if patch.Assistant.ApprovalPolicy != nil && strings.EqualFold(strings.TrimSpace(*patch.Assistant.ApprovalPolicy), "auto") {
			bump(approval.RiskCritical, "assistant.approvalPolicy=auto")
		} else {
			bump(approval.RiskHigh, "assistant")
		}
	}

	// L2_HIGH 模块与目录字段
	if patch.Trace != nil {
		updatedFields = append(updatedFields, "trace")
		bump(approval.RiskHigh, "trace")
	}
	if patch.Rotation != nil {
		updatedFields = append(updatedFields, "rotation")
		bump(approval.RiskHigh, "rotation")
	}
	if patch.Pet != nil {
		// 仅更新默认对话模型 pet.model 时归入 L1_LOW；涉及启停/外窗/尺寸/外观等仍按 L2_HIGH。
		onlyModel := patch.Pet.Model != nil &&
			patch.Pet.Enabled == nil &&
			patch.Pet.Visible == nil &&
			patch.Pet.OutsideWindow == nil &&
			patch.Pet.PetID == nil &&
			patch.Pet.Size == nil &&
			patch.Pet.Anchor == nil &&
			patch.Pet.ClearAnchor == nil
		if onlyModel {
			updatedFields = append(updatedFields, "pet.model")
		} else {
			updatedFields = append(updatedFields, "pet")
			bump(approval.RiskHigh, "pet")
		}
	}
	if patch.AnySearch != nil {
		updatedFields = append(updatedFields, "anySearch")
		bump(approval.RiskHigh, "anySearch")
	}
	if patch.GalleryExclude != nil {
		updatedFields = append(updatedFields, "galleryExclude")
		bump(approval.RiskHigh, "galleryExclude")
	}
	if patch.ImageSaveDir != nil {
		updatedFields = append(updatedFields, "imageSaveDir")
		bump(approval.RiskHigh, "imageSaveDir")
	}
	if patch.DocDir != nil {
		updatedFields = append(updatedFields, "docDir")
		bump(approval.RiskHigh, "docDir")
	}
	if patch.GamesDir != nil {
		updatedFields = append(updatedFields, "gamesDir")
		bump(approval.RiskHigh, "gamesDir")
	}
	if patch.MusicDir != nil {
		updatedFields = append(updatedFields, "musicDir")
		bump(approval.RiskHigh, "musicDir")
	}
	if patch.StoryDir != nil {
		updatedFields = append(updatedFields, "storyDir")
		bump(approval.RiskHigh, "storyDir")
	}

	// L1_LOW 纯偏好/轻量参数
	if patch.Theme != nil {
		updatedFields = append(updatedFields, "theme")
	}
	if patch.ConsoleLogMaxLines != nil {
		updatedFields = append(updatedFields, "consoleLogMaxLines")
	}
	if patch.UsageRingSize != nil {
		updatedFields = append(updatedFields, "usageRingSize")
	}
	if patch.QuickSlotOnly != nil {
		updatedFields = append(updatedFields, "quickSlotOnly")
	}
	if patch.DebugMode != nil {
		updatedFields = append(updatedFields, "debugMode")
	}
	if patch.Shortcuts != nil {
		updatedFields = append(updatedFields, "shortcuts")
	}
	if patch.EnablePlayground != nil {
		updatedFields = append(updatedFields, "enablePlayground")
	}

	sort.Strings(updatedFields)

	var summary string
	switch risk {
	case approval.RiskCritical:
		summary = fmt.Sprintf("更新系统高危配置（%s）", strings.Join(reasons, ", "))
	case approval.RiskHigh:
		summary = fmt.Sprintf("更新系统配置（%s）", strings.Join(reasons, ", "))
	default:
		summary = fmt.Sprintf("更新系统偏好配置（%s）", strings.Join(updatedFields, ", "))
	}
	return risk, updatedFields, summary
}

func (s *Service) precheckSettingsPatch(patch settings.SettingsPatch, cb SystemCallbacks) *APIError {
	// P1-1 红线：trace.redactSensitive 严格限本地 Web UI，Harness 不可见且不可修改。
	if patch.Trace != nil && patch.Trace.RedactSensitive != nil {
		return NewAPIError(ErrCodeValidation, "trace.redactSensitive is local-only and cannot be modified via Harness API")
	}
	// Advanced Mode 红线：assistant.advancedMode 严格限本地 Web UI，禁止 Harness/AI 自开启或改沙箱边界。
	if patch.Assistant != nil && patch.Assistant.AdvancedMode != nil {
		return NewAPIError(ErrCodeValidation, "assistant.advancedMode is local-only and cannot be modified via Harness API")
	}
	if cb.SettingsPrecheck != nil {
		if status, err := cb.SettingsPrecheck(patch); err != nil {
			return mapHTTPStatusToAPIError(status, redactSettingsSecrets(err.Error(), patch))
		}
		return nil
	}
	if patch.Port != nil {
		newPort := *patch.Port
		if newPort < 1 || newPort > 65535 {
			return NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid port number: %d", newPort))
		}
		if s.deps.Reg != nil && newPort != s.deps.Reg.Config().Port {
			if err := apibase.CheckPortAvailable(newPort); err != nil {
				return NewAPIError(ErrCodeValidation, fmt.Sprintf("port %d is not available: %v", newPort, err))
			}
		}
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
	if patch.Download != nil {
		if patch.Download.YtDlpPath != nil && *patch.Download.YtDlpPath != "" {
			if _, err := procutil.ValidateExecutable(*patch.Download.YtDlpPath); err != nil {
				return NewAPIError(ErrCodeValidation, "invalid ytDlpPath: "+err.Error())
			}
		}
		if patch.Download.FfmpegPath != nil && *patch.Download.FfmpegPath != "" {
			if _, err := procutil.ValidateExecutable(*patch.Download.FfmpegPath); err != nil {
				return NewAPIError(ErrCodeValidation, "invalid ffmpegPath: "+err.Error())
			}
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

// SettingsUpdateApproved 带严格精确键名解码、防只读自解锁、动态 L1/L2/L3 分级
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
	cb := s.systemCallbacks()
	if apiErr := s.precheckSettingsPatch(patch, cb); apiErr != nil {
		return nil, apiErr
	}
	if cb.SettingsUpdate == nil {
		return nil, NewAPIError(ErrCodeInternal, "settings update callback is not wired")
	}

	risk, updatedFields, summary := classifySettingsUpdateRisk(patch)

	// 检查本次变更是否启用密码保护而最终 harness.token 为空，提前附带 fail-closed 警告。
	emptyTokenWarning := ""
	enablingPassword := patch.Security != nil &&
		((patch.Security.PasswordEnabled != nil && *patch.Security.PasswordEnabled) || patch.Security.Password != "")
	if enablingPassword {
		finalToken := s.Runtime().Token
		if patch.Harness != nil && patch.Harness.Token != nil {
			finalToken = *patch.Harness.Token
		}
		if finalToken == "" {
			emptyTokenWarning = failClosedEmptyTokenWarning
			summary += "（警告：harness.token 为空，开启后后续 Harness 请求将 fail-closed 直至配置 token）"
		}
	}

	preview := deepRedactSettings(touched)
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
		if emptyTokenWarning != "" {
			pm["warning"] = emptyTokenWarning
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
		if emptyTokenWarning != "" {
			out["warning"] = emptyTokenWarning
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
			emptyTokenWarning = failClosedEmptyTokenWarning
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
// 审批通过后先返回成功响应，再通过受控延迟 goroutine 与 sync.Once 异步触发 Shutdown 回调。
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
			s.shutdownOnce.Do(shutdownFn)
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
	case http.StatusUnauthorized, http.StatusForbidden:
		return NewAPIError(ErrCodeUnauthorized, msg)
	case http.StatusNotFound:
		return NewAPIError(ErrCodeNotFound, msg)
	case http.StatusConflict:
		return NewAPIError(ErrCodeConflict, msg)
	case http.StatusServiceUnavailable:
		return NewAPIError(ErrCodeInternal, msg).WithDetails(map[string]any{"status": http.StatusServiceUnavailable})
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
