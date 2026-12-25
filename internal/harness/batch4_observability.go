// batch4_observability.go — Harness Batch 4：可观测性与运维清理能力补齐。
//
// 覆盖 5 个工具 + 1 个只读 MCP Resource（REST + MCP 双协议共享）：
//   - monitor_clear_usage（L2_HIGH，DELETE /api/harness/monitor/usage）
//   - monitor_reset_quota（L2_HIGH，POST /api/harness/monitor/reset-quota）
//   - trace_clear（L2_HIGH，POST /api/harness/traces/clear）
//   - console_logs_list（L0_READ，GET /api/harness/console-logs）+ Resource tinylab://console/logs
//   - console_logs_clear（L2_HIGH，DELETE /api/harness/console-logs）
//
// 安全红线：
//  1. 所有 console_logs_list 与 tinylab://console/logs 返回的日志行必须先经过强制脱敏
//     （已配置凭据 + URL 密码/敏感 query + Bearer/Basic/API Key/Cookie/Password 模式），
//     并在脱敏之后再执行关键字过滤，严禁向外部 AI 泄露任何明文凭据。
//  2. trace_clear 绝不返回宿主机磁盘 logDir 绝对路径。
//  3. 4 个 L2 运维清理工具在 REST 与 MCP 双入口 100% 经由 *Approved 包装函数执行，
//     审批前完成 checkWrite()（readOnly=true 返回 403）、1 MiB 严格 JSON 解码与参数预检。
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	apimonitor "github.com/tinylab/tinylab/internal/api/monitor"
	apitrace "github.com/tinylab/tinylab/internal/api/trace"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/logredact"
)

// ObservabilityCallbacks 封装 Batch 4 运维清理与控制台日志读取回调（线程安全注入）。
type ObservabilityCallbacks struct {
	ClearUsage       func() int
	ResetQuota       func(provider, model string) (apimonitor.ResetQuotaResult, int, error)
	ClearTraces      func() (apitrace.ClearTracesResult, bool)
	ConsoleLogsList  func() []string
	ConsoleLogsClear func() int
}

// SetObservabilityCallbacks 线程安全地注入/替换 Batch 4 可观测性与运维清理回调。
func (s *Service) SetObservabilityCallbacks(cb ObservabilityCallbacks) {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if cb.ClearUsage != nil {
		s.deps.ClearUsage = cb.ClearUsage
	}
	if cb.ResetQuota != nil {
		s.deps.ResetQuota = cb.ResetQuota
	}
	if cb.ClearTraces != nil {
		s.deps.ClearTraces = cb.ClearTraces
	}
	if cb.ConsoleLogsList != nil {
		s.deps.ConsoleLogsList = cb.ConsoleLogsList
	}
	if cb.ConsoleLogsClear != nil {
		s.deps.ConsoleLogsClear = cb.ConsoleLogsClear
	}
}

func (s *Service) observabilityCallbacks() ObservabilityCallbacks {
	s.lifecycleMu.RLock()
	defer s.lifecycleMu.RUnlock()
	return ObservabilityCallbacks{
		ClearUsage:       s.deps.ClearUsage,
		ResetQuota:       s.deps.ResetQuota,
		ClearTraces:      s.deps.ClearTraces,
		ConsoleLogsList:  s.deps.ConsoleLogsList,
		ConsoleLogsClear: s.deps.ConsoleLogsClear,
	}
}

// ---------------------------------------------------------------------------
// Console Logs 强制敏感脱敏管线
// ---------------------------------------------------------------------------

var (
	consoleURLRe         = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)
	consoleCookieJSONRe  = regexp.MustCompile(`(?i)("(?:set-cookie|cookie)"\s*:\s*)(?:"[^"]*"|\[[^\]]*\])`)
	consoleCookieLineRe  = regexp.MustCompile(`(?i)(^|[^"'])\b(set-cookie|cookie)\s*([:=])\s*([^\r\n]+)`)
	consoleAuthJSONRe    = regexp.MustCompile(`(?i)("(?:proxy-authorization|authorization)"\s*:\s*)"[^"]*"`)
	consoleDigestAuthRe  = regexp.MustCompile(`(?i)\b(digest)\s+[^\r\n{}]+`)
	consoleAuthHeaderRe  = regexp.MustCompile(`(?i)(^|[^"'])\b(proxy-authorization|authorization)\s*([:=])\s*(?:(bearer|basic|token|apikey)\s+)?([^\s,;}"'\r\n\]]+)`)
	consoleAuthSchemeRe  = regexp.MustCompile(`(?i)\b(bearer|basic|token|apikey)\s+([^\s,;}"'\r\n\]]+)`)
	consoleKnownAPIKeyRe = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{8,}|sk-proj-[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{8,}|AIza[0-9A-Za-z_-]{20,}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|nvapi-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{10,})`)
	consoleSecretKVRe    = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|secret[_-]?key|client[_-]?secret|x-api-key|x-csrf-token|x-xsrf-token|x-auth-token|x-goog-api-key|x-claude-api-key|anthropic-api-key|x-ui-approval-token|ui[_-]?confirm[_-]?nonce|uiconfirmnonce|window[_-]?token|windowtoken|tinylab_ui_session|tinylab_session|pet[_-]?token|pettoken|authorization|proxy-authorization|password|passwd|pwd|token|secret)(["']?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;}"'\]]+)`)
	consoleTimestampRe   = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})\]\s*(.*)$`)
)

func (s *Service) consoleRedactionCredentials() []string {
	creds := s.allProviderCredentials()
	if token := s.Runtime().Token; len(token) >= minCredentialLen {
		creds = append(creds, token)
	}
	if broker := s.ApprovalBroker(); broker != nil {
		if wt := broker.WindowToken(); len(wt) >= minCredentialLen {
			creds = append(creds, wt)
		}
	}
	if s.deps.Reg != nil {
		if ek := s.deps.Reg.Config().Security.EncryptionKey; len(ek) >= minCredentialLen {
			creds = append(creds, ek)
		}
	}
	return creds
}

// trimURLTrailingPunct 剥离嵌入式 URL 尾部的自然语言标点，同时保留配对的 IPv6 方括号（如 [::1]）。
func trimURLTrailingPunct(rawURL string) (string, string) {
	end := len(rawURL)
	for end > 0 {
		ch := rawURL[end-1]
		switch ch {
		case '.', ',', ';', ')', '}':
			end--
		case ']':
			// 仅当 '[' 与 ']' 不配对时才剥离尾部的 ']'，防止破坏无端口 IPv6 URL。
			if strings.Count(rawURL[:end], "[") < strings.Count(rawURL[:end], "]") {
				end--
			} else {
				return rawURL[:end], rawURL[end:]
			}
		default:
			return rawURL[:end], rawURL[end:]
		}
	}
	return rawURL[:end], rawURL[end:]
}

// redactConsoleLogLine 对单条控制台日志执行多层强制脱敏，确保无任何明文凭据泄露。
func redactConsoleLogLine(line string, creds []string) string {
	if line == "" {
		return ""
	}
	out := line
	// 1. 替换已配置的 Provider API Key、Harness Token、审批窗口隔离令牌与加密密钥。
	for _, cred := range creds {
		out = logredact.MaskString(out, cred)
	}
	// 2. 先执行 URL/裸代理密码脱敏（将含未编码 '@' 的密码替换为 '***'），
	//    确保后续 logredact.MaskURL 能正常解析并遮蔽 ?key=/?sig=/?auth= 等全部敏感 query 参数。
	out = redactURLPassword(out)
	// 3. 嵌入式 URL 脱敏（userinfo 密码 + 敏感 query 参数），不破坏 IPv6 尾括号。
	out = consoleURLRe.ReplaceAllStringFunc(out, func(rawURL string) string {
		trimmed, suffix := trimURLTrailingPunct(rawURL)
		return logredact.MaskURL(trimmed, "") + suffix
	})
	// 4. JSON 形态与普通头部形态 Cookie / Set-Cookie 掩码（JSON 形态不误吞同行后续无害字段）。
	out = consoleCookieJSONRe.ReplaceAllString(out, `$1"`+logredact.MaskedValue+`"`)
	out = consoleCookieLineRe.ReplaceAllString(out, `$1$2$3 `+logredact.MaskedValue)
	// 5. JSON 形态与普通头部形态 Authorization / Proxy-Authorization 及全认证方案掩码。
	out = consoleAuthJSONRe.ReplaceAllString(out, `$1"`+logredact.MaskedValue+`"`)
	out = consoleDigestAuthRe.ReplaceAllString(out, `$1 `+logredact.MaskedValue)
	out = consoleAuthHeaderRe.ReplaceAllStringFunc(out, func(match string) string {
		subs := consoleAuthHeaderRe.FindStringSubmatch(match)
		if len(subs) != 6 {
			return match
		}
		prefix, hdr, sep, scheme := subs[1], subs[2], subs[3], subs[4]
		if scheme != "" {
			return prefix + hdr + sep + " " + scheme + " " + logredact.MaskedValue
		}
		return prefix + hdr + sep + " " + logredact.MaskedValue
	})
	out = consoleAuthSchemeRe.ReplaceAllString(out, `$1 `+logredact.MaskedValue)
	// 6. 常见明文 API Key 前缀模式掩码。
	out = consoleKnownAPIKeyRe.ReplaceAllString(out, logredact.MaskedValue)
	// 7. 敏感键值对（同时支持 JSON 带引号键与普通 key=val，含审批令牌/Session/Cookie/Password 等）。
	out = consoleSecretKVRe.ReplaceAllStringFunc(out, func(match string) string {
		subs := consoleSecretKVRe.FindStringSubmatch(match)
		if len(subs) != 4 {
			return match
		}
		key, sep, val := subs[1], subs[2], subs[3]
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			return key + sep + `"` + logredact.MaskedValue + `"`
		}
		if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
			return key + sep + `'` + logredact.MaskedValue + `'`
		}
		return key + sep + logredact.MaskedValue
	})
	return out
}

// ConsoleLogItem 是单条脱敏后的控制台日志结构。
type ConsoleLogItem struct {
	Timestamp string `json:"timestamp,omitempty"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Line      string `json:"line"`
}

func parseConsoleLogLine(redactedLine string) ConsoleLogItem {
	item := ConsoleLogItem{
		Level:   "INFO",
		Message: redactedLine,
		Line:    redactedLine,
	}
	body := redactedLine
	if m := consoleTimestampRe.FindStringSubmatch(redactedLine); len(m) == 3 {
		item.Timestamp = m[1]
		body = m[2]
	}
	switch {
	case strings.HasPrefix(body, "[ERROR]"):
		item.Level = "ERROR"
		item.Message = strings.TrimSpace(strings.TrimPrefix(body, "[ERROR]"))
	case strings.HasPrefix(body, "⚠"):
		item.Level = "WARN"
		item.Message = strings.TrimSpace(strings.TrimPrefix(body, "⚠"))
	case strings.HasPrefix(body, "[WARN]"):
		item.Level = "WARN"
		item.Message = strings.TrimSpace(strings.TrimPrefix(body, "[WARN]"))
	case strings.HasPrefix(body, "[DEBUG]"):
		item.Level = "DEBUG"
		item.Message = strings.TrimSpace(strings.TrimPrefix(body, "[DEBUG]"))
	default:
		item.Level = "INFO"
		item.Message = body
	}
	return item
}

// ---------------------------------------------------------------------------
// 1. console_logs_list（L0_READ）+ MCP Resource tinylab://console/logs
// ---------------------------------------------------------------------------

// ConsoleLogsListRequest 是 console_logs_list 的查询参数。
type ConsoleLogsListRequest struct {
	Level  string `json:"level,omitempty"`
	Q      string `json:"q,omitempty"`
	Limit  *int   `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// ConsoleLogsList 返回脱敏后的服务端控制台日志（按最新优先排序，支持 level/q/limit/offset）。
func (s *Service) ConsoleLogsList(req ConsoleLogsListRequest) (map[string]any, *APIError) {
	levelFilter := strings.ToUpper(strings.TrimSpace(req.Level))
	if levelFilter == "" {
		levelFilter = "ALL"
	}
	switch levelFilter {
	case "ALL", "ERROR", "WARN", "INFO", "DEBUG":
	default:
		return nil, NewAPIError(ErrCodeValidation, fmt.Sprintf("invalid level %q (legal: ALL, ERROR, WARN, INFO, DEBUG)", req.Level))
	}
	limit := 100
	if req.Limit != nil {
		if *req.Limit < 1 {
			return nil, NewAPIError(ErrCodeValidation, "limit must be >= 1")
		}
		limit = *req.Limit
		if limit > 500 {
			limit = 500
		}
	}
	if req.Offset < 0 {
		return nil, NewAPIError(ErrCodeValidation, "offset must be >= 0")
	}
	offset := req.Offset
	qLower := strings.ToLower(strings.TrimSpace(req.Q))

	cb := s.observabilityCallbacks()
	var rawLines []string
	if cb.ConsoleLogsList != nil {
		rawLines = cb.ConsoleLogsList()
	} else if s.deps.Logger != nil {
		rawLines = s.deps.Logger.AllLines()
	}

	creds := s.consoleRedactionCredentials()
	matched := make([]ConsoleLogItem, 0, len(rawLines))
	// 最新日志优先（倒序），确保默认 offset=0, limit=100 返回最近 100 条。
	for i := len(rawLines) - 1; i >= 0; i-- {
		redacted := redactConsoleLogLine(rawLines[i], creds)
		item := parseConsoleLogLine(redacted)
		if levelFilter != "ALL" && item.Level != levelFilter {
			continue
		}
		if qLower != "" && !strings.Contains(strings.ToLower(item.Line), qLower) {
			continue
		}
		matched = append(matched, item)
	}

	total := len(matched)
	var page []ConsoleLogItem
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = matched[offset:end]
	} else {
		page = []ConsoleLogItem{}
	}

	return map[string]any{
		"lines":    page,
		"total":    total,
		"returned": len(page),
		"offset":   offset,
		"limit":    limit,
		"hasMore":  offset+len(page) < total,
		"level":    levelFilter,
	}, nil
}

// ---------------------------------------------------------------------------
// 2. monitor_clear_usage（L2_HIGH）
// ---------------------------------------------------------------------------

// MonitorClearUsageApproved 带 L2_HIGH 审批门控清空 Monitor 用量统计数据。
func (s *Service) MonitorClearUsageApproved(ctx context.Context, rawJSON []byte, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	var empty struct{}
	if apiErr := decodeStrictJSONBytes(rawJSON, &empty); apiErr != nil {
		return nil, apiErr
	}
	cb := s.observabilityCallbacks()
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "monitor_clear_usage",
		Domain:      "monitor",
		Risk:        approval.RiskHigh,
		Summary:     "清空 Monitor 用量统计数据（不可逆）",
		Target:      "monitor.usage",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		var cleared int
		if cb.ClearUsage != nil {
			cleared = cb.ClearUsage()
		} else if s.deps.Usage != nil {
			cleared = s.deps.Usage.ClearAndCount()
		}
		return map[string]any{
			"ok":             true,
			"clearedEntries": cleared,
		}, nil
	})
}

// ---------------------------------------------------------------------------
// 3. monitor_reset_quota（L2_HIGH）
// ---------------------------------------------------------------------------

// MonitorResetQuotaRequest 是 monitor_reset_quota 的入参（均可选，空表示全量重置）。
type MonitorResetQuotaRequest struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// MonitorResetQuotaApproved 带 L2_HIGH 审批门控与参数预检重置冷却与配额锁。
func (s *Service) MonitorResetQuotaApproved(ctx context.Context, rawJSON []byte, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	var req MonitorResetQuotaRequest
	if apiErr := decodeStrictJSONBytes(rawJSON, &req); apiErr != nil {
		return nil, apiErr
	}
	provider := strings.TrimSpace(req.Provider)
	model := strings.TrimSpace(req.Model)

	// 审批前参数合法性预检：若指定 provider 则确认存在。
	var resolvedProviderID, resolvedProviderName string
	if provider != "" {
		if s.deps.Reg == nil {
			return nil, NewAPIError(ErrCodeInternal, "registry is not wired")
		}
		found := false
		for _, p := range s.deps.Reg.ListProviders() {
			if p.ID == provider || p.Name == provider {
				resolvedProviderID = p.ID
				resolvedProviderName = p.Name
				found = true
				break
			}
		}
		if !found {
			return nil, NewAPIError(ErrCodeNotFound, fmt.Sprintf("provider %q not found", provider))
		}
	}

	var summary, target string
	switch {
	case resolvedProviderID != "" && model != "":
		summary = fmt.Sprintf("重置 Provider %s 模型 %s 的冷却与配额锁", resolvedProviderID, model)
		target = resolvedProviderID + "/" + model
	case resolvedProviderID != "":
		summary = fmt.Sprintf("重置 Provider %s 全部模型的冷却与配额锁", resolvedProviderID)
		target = resolvedProviderID
	case model != "":
		summary = fmt.Sprintf("重置全部 Provider 下模型 %s 的冷却与配额锁", model)
		target = model
	default:
		summary = "重置全部 Provider 与模型的冷却与配额锁"
		target = "all"
	}

	preview := map[string]any{}
	if resolvedProviderID != "" {
		preview["provider"] = resolvedProviderID
	}
	if model != "" {
		preview["model"] = model
	}

	cb := s.observabilityCallbacks()
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "monitor_reset_quota",
		Domain:      "monitor",
		Risk:        approval.RiskHigh,
		Summary:     summary,
		Target:      target,
		ArgsPreview: preview,
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		if cb.ResetQuota != nil {
			res, status, err := cb.ResetQuota(resolvedProviderID, model)
			if err != nil {
				return nil, mapHTTPStatusToAPIError(status, err.Error())
			}
			out := map[string]any{
				"ok":        true,
				"scope":     res.Scope,
				"resetKeys": res.ResetKeys,
			}
			if res.ProviderID != "" {
				out["providerId"] = res.ProviderID
				out["provider"] = res.Provider
			}
			if res.Model != "" {
				out["model"] = res.Model
			}
			return out, nil
		}
		// Fallback（未注入回调的最小单测环境）
		if s.deps.Reg == nil {
			return nil, NewAPIError(ErrCodeInternal, "registry is not wired")
		}
		resetKeys := s.deps.Reg.ResetCooldowns(resolvedProviderID, model)
		if s.deps.SaveState != nil {
			s.deps.SaveState()
		}
		scope := "all"
		switch {
		case resolvedProviderID != "" && model != "":
			scope = "provider+model"
		case resolvedProviderID != "":
			scope = "provider"
		case model != "":
			scope = "model"
		}
		out := map[string]any{
			"ok":        true,
			"scope":     scope,
			"resetKeys": resetKeys,
		}
		if resolvedProviderID != "" {
			out["providerId"] = resolvedProviderID
			out["provider"] = resolvedProviderName
		}
		if model != "" {
			out["model"] = model
		}
		return out, nil
	})
}

// ---------------------------------------------------------------------------
// 4. trace_clear（L2_HIGH）
// ---------------------------------------------------------------------------

type attemptCounterClearer interface {
	ClearAttemptCounters()
}

// clearTracesFallback 在未注入 ClearTraces 回调时，直接复用 ProxySurface 清空磁盘文件（绝不返回路径）。
func (s *Service) clearTracesFallback() (apitrace.ClearTracesResult, bool) {
	if s.deps.Proxy == nil {
		return apitrace.ClearTracesResult{}, false
	}
	s.deps.Proxy.FlushTraces()
	if ac, ok := s.deps.Proxy.(attemptCounterClearer); ok {
		ac.ClearAttemptCounters()
	}
	tracesDir := s.deps.Proxy.TracesDir()
	if tracesDir == "" {
		return apitrace.ClearTracesResult{}, false
	}
	var res apitrace.ClearTracesResult
	if entries, err := os.ReadDir(tracesDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasPrefix(name, "index-") || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			var size int64
			if info, err := e.Info(); err == nil {
				size = info.Size()
			}
			if os.Remove(filepath.Join(tracesDir, name)) == nil {
				res.ClearedFiles++
				res.ClearedBytes += size
			}
		}
	}
	reqDir := filepath.Join(tracesDir, "req")
	if reqEntries, err := os.ReadDir(reqDir); err == nil {
		for _, e := range reqEntries {
			if e.IsDir() {
				continue
			}
			var size int64
			if info, err := e.Info(); err == nil {
				size = info.Size()
			}
			if os.Remove(filepath.Join(reqDir, e.Name())) == nil {
				res.ClearedFiles++
				res.ClearedBytes += size
			}
		}
	}
	return res, true
}

// TraceClearApproved 带 L2_HIGH 审批门控清空磁盘 Trace 文件与内存 TraceCache（绝不暴露宿主机路径）。
func (s *Service) TraceClearApproved(ctx context.Context, rawJSON []byte, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	var empty struct{}
	if apiErr := decodeStrictJSONBytes(rawJSON, &empty); apiErr != nil {
		return nil, apiErr
	}
	cb := s.observabilityCallbacks()
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "trace_clear",
		Domain:      "traces",
		Risk:        approval.RiskHigh,
		Summary:     "清空全部请求追踪记录（磁盘 Trace 文件与内存缓存，不可逆）",
		Target:      "traces",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		var diskRes apitrace.ClearTracesResult
		var diskConfigured bool
		if cb.ClearTraces != nil {
			diskRes, diskConfigured = cb.ClearTraces()
		} else {
			diskRes, diskConfigured = s.clearTracesFallback()
		}
		clearedMem := 0
		if s.traces != nil {
			clearedMem = s.traces.Clear()
		}
		return map[string]any{
			"ok":             true,
			"clearedFiles":   diskRes.ClearedFiles,
			"clearedBytes":   diskRes.ClearedBytes,
			"clearedMemory":  clearedMem,
			"diskConfigured": diskConfigured,
		}, nil
	})
}

// ---------------------------------------------------------------------------
// 5. console_logs_clear（L2_HIGH）
// ---------------------------------------------------------------------------

// ConsoleLogsClearApproved 带 L2_HIGH 审批门控清空服务端控制台日志缓冲。
func (s *Service) ConsoleLogsClearApproved(ctx context.Context, rawJSON []byte, opts ApprovalWaitOptions) (any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	var empty struct{}
	if apiErr := decodeStrictJSONBytes(rawJSON, &empty); apiErr != nil {
		return nil, apiErr
	}
	cb := s.observabilityCallbacks()
	return s.runWithApproval(ctx, ApprovalSpec{
		ToolName:    "console_logs_clear",
		Domain:      "console",
		Risk:        approval.RiskHigh,
		Summary:     "清空服务端控制台日志缓冲（不可逆）",
		Target:      "console.logs",
		ArgsPreview: map[string]any{},
		WaitOpts:    opts,
	}, func(context.Context) (any, error) {
		var cleared int
		if cb.ConsoleLogsClear != nil {
			cleared = cb.ConsoleLogsClear()
		} else if s.deps.Logger != nil {
			cleared = s.deps.Logger.ClearAndCount()
		}
		return map[string]any{
			"ok":           true,
			"clearedLines": cleared,
		}, nil
	})
}

// ---------------------------------------------------------------------------
// REST handlers（挂载在 r.Route("/api/harness", ...) 内部）
// ---------------------------------------------------------------------------

func (s *Service) handleMonitorClearUsage(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, true)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.MonitorClearUsageApproved(r.Context(), raw, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleMonitorResetQuota(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, true)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.MonitorResetQuotaApproved(r.Context(), raw, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleTraceClear(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, true)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.TraceClearApproved(r.Context(), raw, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleConsoleLogsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := ConsoleLogsListRequest{
		Level: q.Get("level"),
		Q:     q.Get("q"),
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil {
			writeErr(w, NewAPIError(ErrCodeValidation, "invalid limit parameter: must be an integer"))
			return
		}
		if n < 1 {
			writeErr(w, NewAPIError(ErrCodeValidation, "limit must be >= 1"))
			return
		}
		req.Limit = &n
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil {
			writeErr(w, NewAPIError(ErrCodeValidation, "invalid offset parameter: must be an integer"))
			return
		}
		if n < 0 {
			writeErr(w, NewAPIError(ErrCodeValidation, "offset must be >= 0"))
			return
		}
		req.Offset = n
	}
	data, apiErr := s.ConsoleLogsList(req)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleConsoleLogsClear(w http.ResponseWriter, r *http.Request) {
	raw, apiErr := decodeHarnessJSONStrictRaw(w, r, true)
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	data, apiErr := s.ConsoleLogsClearApproved(r.Context(), raw, approvalWaitOptsFromRequest(r))
	if apiErr != nil {
		writeErr(w, apiErr)
		return
	}
	writeOK(w, data)
}

// marshalMCPArgsStrict 将 MCP arguments 序列化为 JSON 字节以复用严格键名校验逻辑。
func marshalMCPArgsStrict(arguments map[string]any) ([]byte, *APIError) {
	if arguments == nil {
		return []byte("{}"), nil
	}
	raw, err := json.Marshal(arguments)
	if err != nil {
		return nil, NewAPIError(ErrCodeValidation, "invalid arguments")
	}
	return raw, nil
}
