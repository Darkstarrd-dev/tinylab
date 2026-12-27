package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/logredact"
)

const (
	// DefaultMaxSessionLogs 与会话池容量对齐（64）。
	DefaultMaxSessionLogs = DefaultMaxSessions
	// DefaultMaxSessionLogBytes 限制单个会话内存日志的近似字节上限（4 MiB）。
	DefaultMaxSessionLogBytes = 4 << 20
	// DefaultMaxSessionLogSteps 限制单个会话最多保留的步骤条数（256 步）。
	DefaultMaxSessionLogSteps = 256
	// DefaultMaxToolResultPreviewBytes 限制单次工具调用在日志中保存的脱敏结果预览字节数（8 KiB）。
	DefaultMaxToolResultPreviewBytes = 8 * 1024
	// DefaultMaxAttachedLogBytes 限制挂载到新分析会话 System Prompt 中的 Markdown 字节上限（64 KiB，约 16K-20K tokens）。
	DefaultMaxAttachedLogBytes = 64 * 1024
	// DefaultMaxPersistedAttachedContents 限制 assistant-sessions.json 中最多为最近多少个分析会话持久化内联 Content 快照（8 个，总增量 <= 512 KiB）。
	DefaultMaxPersistedAttachedContents = 8
	// SessionLogsDirName 是 {configDir} 下导出会话日志文档的固定子目录名。
	SessionLogsDirName = "session-logs"

	compactToolResultPreviewBytes = 512
)

// SessionLog 保存单个会话在当前进程生命周期内的完整步级执行日志（或重启后的降级重建快照）。
type SessionLog struct {
	SessionID      string        `json:"sessionId"`
	OwnerID        string        `json:"-"`
	Partial        bool          `json:"partial,omitempty"` // true 表示进程重启后仅由持久化 StoredMessage 重建
	CreatedAt      time.Time     `json:"createdAt"`
	UpdatedAt      time.Time     `json:"updatedAt"`
	Runs           []RunLogEntry `json:"runs"`
	ApproxBytes    int           `json:"approxBytes"`
	TruncatedRuns  int           `json:"truncatedRuns,omitempty"`
	TruncatedSteps int           `json:"truncatedSteps,omitempty"`
}

// RunLogEntry 记录一次用户提问触发的多步 Agent 循环执行轨迹。
type RunLogEntry struct {
	RunID           string         `json:"runId"`
	Model           string         `json:"model"`
	Strategy        string         `json:"strategy"`
	Policy          string         `json:"policy"`
	AdvancedMode    bool           `json:"advancedMode,omitempty"`   // Wave 2 预留：标记本轮是否启用了本地工具高级模式
	WorkspaceLabel  string         `json:"workspaceLabel,omitempty"` // Wave 2 预留：脱敏后的工作区标识（不含宿主机隐私绝对路径）
	UserMessage     string         `json:"userMessage"`
	AttachmentCount int            `json:"attachmentCount,omitempty"`
	StartedAt       time.Time      `json:"startedAt"`
	EndedAt         time.Time      `json:"endedAt,omitempty"`
	DurationMs      int64          `json:"durationMs"`
	Status          string         `json:"status"` // running | completed | canceled | error | max_steps
	Error           string         `json:"error,omitempty"`
	Steps           []StepLogEntry `json:"steps"`
}

// StepLogEntry 记录单步 LLM 流式推理与该步触发的全部工具调用。
type StepLogEntry struct {
	Step             int                `json:"step"`
	StartedAt        time.Time          `json:"startedAt"`
	DurationMs       int64              `json:"durationMs"`
	TTFTMs           int64              `json:"ttftMs,omitempty"` // 首字/首包耗时（毫秒）
	ActiveDomains    []string           `json:"activeDomains,omitempty"`
	ExposedTools     []string           `json:"exposedTools,omitempty"`
	SystemPromptHash string             `json:"systemPromptHash,omitempty"` // SHA-256 前 16 hex
	SystemPrompt     string             `json:"systemPrompt,omitempty"`     // 同 Run 内仅首步或 Hash 变化时存全文，其余为空
	PromptUnchanged  bool               `json:"promptUnchanged,omitempty"`  // true 表示与本 Run 上一步 SystemPrompt 相同
	PromptTrimmed    bool               `json:"promptTrimmed,omitempty"`    // true 表示因 4 MiB 内存水位裁剪了早期全文
	RequestID        string             `json:"requestId,omitempty"`
	Provider         string             `json:"provider,omitempty"`
	KeyName          string             `json:"keyName,omitempty"`
	FinishReason     string             `json:"finishReason,omitempty"`
	Reasoning        string             `json:"reasoning,omitempty"`
	AssistantText    string             `json:"assistantText,omitempty"`
	Error            string             `json:"error,omitempty"`
	ToolCalls        []ToolCallLogEntry `json:"toolCalls,omitempty"`
}

// ToolCallLogEntry 记录单次工具（含元工具与注册工具）的完整生命周期。
type ToolCallLogEntry struct {
	CallID           string         `json:"callId"`
	Name             string         `json:"name"`
	ViaMetaInvoke    bool           `json:"viaMetaInvoke,omitempty"` // true 表示模型通过 assistant_invoke_capability 间接调用
	Domain           string         `json:"domain"`
	Risk             RiskLevel      `json:"risk"`
	EffectiveRisk    RiskLevel      `json:"effectiveRisk,omitempty"` // Wave 2 动态命令分级后的实际风险级别
	PolicyAction     PolicyAction   `json:"policyAction,omitempty"`
	PolicyReason     string         `json:"policyReason,omitempty"`
	ApprovalID       string         `json:"approvalId,omitempty"`
	ApprovalApproved *bool          `json:"approvalApproved,omitempty"`
	ApprovalTimedOut bool           `json:"approvalTimedOut,omitempty"`
	ApprovalWaitMs   int64          `json:"approvalWaitMs,omitempty"`
	ApprovalReason   string         `json:"approvalReason,omitempty"`
	Arguments        map[string]any `json:"arguments,omitempty"` // 写入前已过 sanitizeLogArgs
	OK               bool           `json:"ok"`
	Rejected         bool           `json:"rejected,omitempty"`
	Truncated        bool           `json:"truncated,omitempty"`
	RawResultBytes   int            `json:"rawResultBytes,omitempty"`
	DurationMs       int64          `json:"durationMs"`
	ResultPreview    string         `json:"resultPreview,omitempty"` // 经 sanitizeToolResultForStorage 后 JSON 序列化并按 8 KiB UTF-8 截断
	Error            *ToolError     `json:"error,omitempty"`         // 已脱敏副本
}

// SavedSessionLogInfo 是 POST /api/assistant/sessions/{id}/log/save 的返回信息（严禁包含宿主机绝对路径）。
type SavedSessionLogInfo struct {
	FileName     string `json:"fileName"`
	RelativePath string `json:"relativePath"` // 固定格式 "session-logs/<fileName>"
	Bytes        int    `json:"bytes"`
	Partial      bool   `json:"partial"`
}

var (
	reInlineImageDataURI = regexp.MustCompile(`(?i)data:image/[a-z0-9.+-]+;base64,[a-z0-9+/=]+`)
	reNonceOrCookieKV    = regexp.MustCompile(`(?i)((?:uiConfirmNonce|tinylab_ui_session|X-UI-Approval-Token)["']?\s*[:=]\s*["']?)([^\s"',;}\]]+)`)
)

// redactLogText 在 logredact.RedactText 基础上补充清理 UI 审批 nonce、会话 cookie 与内联 base64 图片数据。
func redactLogText(s string) string {
	if s == "" {
		return ""
	}
	out := logredact.RedactText(s)
	out = reInlineImageDataURI.ReplaceAllString(out, "[IMAGE_DATA_REDACTED]")
	out = reNonceOrCookieKV.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}

// sanitizeLogArgs 对工具参数做深度脱敏，并额外剥离 uiConfirmNonce / cookie / approval token 键。
func sanitizeLogArgs(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	sanitized := sanitizeArgsMap(args)
	return scrubSensitiveLogMap(sanitized)
}

func scrubSensitiveLogMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		lk := strings.ToLower(strings.TrimSpace(k))
		if strings.Contains(lk, "nonce") ||
			strings.Contains(lk, "cookie") ||
			strings.Contains(lk, "approval-token") ||
			strings.Contains(lk, "approval_token") ||
			lk == "tinylab_ui_session" {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = scrubSensitiveLogValue(v)
	}
	return out
}

func scrubSensitiveLogValue(v any) any {
	switch tv := v.(type) {
	case string:
		return redactLogText(tv)
	case map[string]any:
		return scrubSensitiveLogMap(tv)
	case []any:
		cp := make([]any, len(tv))
		for i, elem := range tv {
			cp[i] = scrubSensitiveLogValue(elem)
		}
		return cp
	default:
		return v
	}
}

func sanitizeToolErrorForLog(e *ToolError) *ToolError {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Message = redactLogText(cp.Message)
	if cp.Details != nil {
		cp.Details = scrubSensitiveLogValue(harness.SanitizeArgsPreview(cp.Details))
	}
	return &cp
}

func truncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	suffix := "...[truncated]"
	if maxBytes <= len(suffix) {
		n := maxBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n], true
	}
	limit := maxBytes - len(suffix)
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit] + suffix, true
}

func hashSystemPrompt(prompt string) string {
	if prompt == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:8]) // 前 16 hex
}

func shortAlphaNumID(id string, maxLen int) string {
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteByte(c)
		}
	}
	clean := b.String()
	if clean == "" {
		return "session"
	}
	if maxLen > 0 && len(clean) > maxLen {
		return clean[len(clean)-maxLen:]
	}
	return clean
}

// buildToolResultPreview 对工具结果执行脱敏 JSON 序列化并按 UTF-8 边界截断至 8 KiB。
func buildToolResultPreview(res ToolResult) string {
	safeRes := sanitizeToolResultForStorage(res)
	raw, err := json.Marshal(safeRes)
	if err != nil {
		return ""
	}
	redacted := redactLogText(string(raw))
	trimmed, _ := truncateUTF8Bytes(redacted, DefaultMaxToolResultPreviewBytes)
	return trimmed
}

// SessionLogStore 是纯内存有界 LRU 的步级执行日志存储（叶锁：持锁期间严禁调用任何其他 Store 或回调）。
type SessionLogStore struct {
	mu          sync.RWMutex
	maxSessions int
	maxBytes    int
	maxSteps    int
	logs        map[string]*SessionLog
}

// NewSessionLogStore 创建纯内存有界 SessionLogStore。
func NewSessionLogStore(maxSessions int) *SessionLogStore {
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessionLogs
	}
	return &SessionLogStore{
		maxSessions: maxSessions,
		maxBytes:    DefaultMaxSessionLogBytes,
		maxSteps:    DefaultMaxSessionLogSteps,
		logs:        make(map[string]*SessionLog),
	}
}

// RecordRunStart 记录一轮 Agent 执行的开始。
func (s *SessionLogStore) RecordRunStart(sessionID, ownerID string, entry RunLogEntry) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	now := entry.StartedAt
	if now.IsZero() {
		now = time.Now()
		entry.StartedAt = now
	}
	entry.UserMessage = redactLogText(entry.UserMessage)
	entry.Error = redactLogText(entry.Error)
	entry.WorkspaceLabel = redactLogText(entry.WorkspaceLabel)
	if entry.Status == "" {
		entry.Status = "running"
	}
	if entry.Steps == nil {
		entry.Steps = []StepLogEntry{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	sl, ok := s.logs[sessionID]
	if !ok {
		s.evictIfFullLocked()
		sl = &SessionLog{
			SessionID: sessionID,
			OwnerID:   ownerID,
			CreatedAt: now,
			UpdatedAt: now,
			Runs:      make([]RunLogEntry, 0, 4),
		}
		s.logs[sessionID] = sl
	} else {
		if sl.OwnerID == "" && ownerID != "" {
			sl.OwnerID = ownerID
		}
		sl.Partial = false
		sl.UpdatedAt = now
	}
	sl.Runs = append(sl.Runs, cloneRunLogEntry(entry))
	s.enforceBoundsLocked(sl, entry.RunID)
}

// RecordStep 向指定会话的指定 Run 追加单步推理与工具调用轨迹，并强制执行 256 步 / 4 MiB 双水位裁剪。
func (s *SessionLogStore) RecordStep(sessionID, runID string, step StepLogEntry) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	now := time.Now()
	if step.StartedAt.IsZero() {
		step.StartedAt = now
	}
	step.SystemPrompt = redactLogText(step.SystemPrompt)
	step.Reasoning = redactLogText(step.Reasoning)
	step.AssistantText = redactLogText(step.AssistantText)
	step.Error = redactLogText(step.Error)
	step.KeyName = redactLogText(step.KeyName)

	if len(step.ToolCalls) > 0 {
		cleanCalls := make([]ToolCallLogEntry, len(step.ToolCalls))
		for i, tc := range step.ToolCalls {
			tc.Arguments = sanitizeLogArgs(tc.Arguments)
			tc.PolicyReason = redactLogText(tc.PolicyReason)
			tc.ApprovalReason = redactLogText(tc.ApprovalReason)
			if tc.ResultPreview != "" {
				redacted := redactLogText(tc.ResultPreview)
				tc.ResultPreview, _ = truncateUTF8Bytes(redacted, DefaultMaxToolResultPreviewBytes)
			}
			tc.Error = sanitizeToolErrorForLog(tc.Error)
			cleanCalls[i] = cloneToolCallLogEntry(tc)
		}
		step.ToolCalls = cleanCalls
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	sl, ok := s.logs[sessionID]
	if !ok {
		return
	}
	targetIdx := -1
	for i := len(sl.Runs) - 1; i >= 0; i-- {
		if sl.Runs[i].RunID == runID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return
	}
	sl.Runs[targetIdx].Steps = append(sl.Runs[targetIdx].Steps, cloneStepLogEntry(step))
	sl.UpdatedAt = now
	s.enforceBoundsLocked(sl, runID)
}

// RecordRunEnd 更新对应 Run 的终止状态、脱敏错误与总耗时。
func (s *SessionLogStore) RecordRunEnd(sessionID, runID string, status, errMsg string, endedAt time.Time) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	if endedAt.IsZero() {
		endedAt = time.Now()
	}
	redactedErr := redactLogText(errMsg)

	s.mu.Lock()
	defer s.mu.Unlock()

	sl, ok := s.logs[sessionID]
	if !ok {
		return
	}
	for i := len(sl.Runs) - 1; i >= 0; i-- {
		if sl.Runs[i].RunID == runID {
			sl.Runs[i].Status = status
			sl.Runs[i].Error = redactedErr
			sl.Runs[i].EndedAt = endedAt
			dur := endedAt.Sub(sl.Runs[i].StartedAt).Milliseconds()
			if dur < 0 {
				dur = 0
			}
			sl.Runs[i].DurationMs = dur
			sl.UpdatedAt = endedAt
			sl.ApproxBytes = estimateSessionLogBytes(sl)
			return
		}
	}
}

// GetForOwner 按 owner 校验并返回指定会话的深拷贝日志。
func (s *SessionLogStore) GetForOwner(ownerID, sessionID string) (*SessionLog, bool, error) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return nil, false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	sl, ok := s.logs[sessionID]
	if !ok {
		return nil, false, nil
	}
	if ownerID != "" && sl.OwnerID != "" && sl.OwnerID != ownerID {
		return nil, false, ErrSessionForbidden
	}
	return cloneSessionLog(sl), true, nil
}

// HasFullLog 检查内存日志中是否存在属于该 owner 的非降级完整日志。
func (s *SessionLogStore) HasFullLog(ownerID, sessionID string) bool {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	sl, ok := s.logs[sessionID]
	if !ok {
		return false
	}
	if ownerID != "" && sl.OwnerID != "" && sl.OwnerID != ownerID {
		return false
	}
	return !sl.Partial && len(sl.Runs) > 0
}

// Delete 移除单个会话的内存日志。
func (s *SessionLogStore) Delete(sessionID string) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	s.mu.Lock()
	delete(s.logs, sessionID)
	s.mu.Unlock()
}

// DeleteForOwner 仅在归属匹配（或日志无 OwnerID）时删除单个会话的内存日志，防止跨 owner 纵深删除。
func (s *SessionLogStore) DeleteForOwner(ownerID, sessionID string) bool {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl, ok := s.logs[sessionID]
	if !ok {
		return false
	}
	if ownerID != "" && sl.OwnerID != "" && sl.OwnerID != ownerID {
		return false
	}
	delete(s.logs, sessionID)
	return true
}

// DeleteMany 批量移除被淘汰会话的内存日志（供 SessionStore EvictHook 锁外调用）。
func (s *SessionLogStore) DeleteMany(sessionIDs []string) {
	if s == nil || len(sessionIDs) == 0 {
		return
	}
	s.mu.Lock()
	for _, id := range sessionIDs {
		delete(s.logs, id)
	}
	s.mu.Unlock()
}

func (s *SessionLogStore) evictIfFullLocked() {
	for len(s.logs) >= s.maxSessions {
		var oldestID string
		var oldest time.Time
		for id, entry := range s.logs {
			if oldestID == "" || entry.UpdatedAt.Before(oldest) {
				oldestID = id
				oldest = entry.UpdatedAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(s.logs, oldestID)
	}
}

func (s *SessionLogStore) enforceBoundsLocked(sl *SessionLog, activeRunID string) {
	maxSteps := s.maxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSessionLogSteps
	}
	maxBytes := s.maxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxSessionLogBytes
	}

	// 1. 步数硬上限（256 步）：以实际步数为循环条件，避免移除 0 步历史 Run 时导致计数漂移。
	for countSessionLogSteps(sl) > maxSteps {
		if _, removed := dropOldestStepLocked(sl, activeRunID); !removed {
			break
		}
	}

	// 2. 近似字节硬上限（4 MiB）
	sl.ApproxBytes = estimateSessionLogBytes(sl)
	if sl.ApproxBytes <= maxBytes {
		return
	}

	// 第一遍：从旧到新清空早期步骤的 SystemPrompt 全文并标记 PromptTrimmed
	for ri := 0; ri < len(sl.Runs) && sl.ApproxBytes > maxBytes; ri++ {
		for si := 0; si < len(sl.Runs[ri].Steps) && sl.ApproxBytes > maxBytes; si++ {
			st := &sl.Runs[ri].Steps[si]
			if st.SystemPrompt != "" {
				sl.ApproxBytes -= len(st.SystemPrompt)
				st.SystemPrompt = ""
				st.PromptTrimmed = true
			}
		}
	}
	if sl.ApproxBytes <= maxBytes {
		sl.ApproxBytes = estimateSessionLogBytes(sl)
		return
	}

	// 第二遍：从旧到新将早期 ToolCalls ResultPreview 截短至 512 B
	for ri := 0; ri < len(sl.Runs) && sl.ApproxBytes > maxBytes; ri++ {
		for si := 0; si < len(sl.Runs[ri].Steps) && sl.ApproxBytes > maxBytes; si++ {
			st := &sl.Runs[ri].Steps[si]
			for ti := 0; ti < len(st.ToolCalls) && sl.ApproxBytes > maxBytes; ti++ {
				tc := &st.ToolCalls[ti]
				if len(tc.ResultPreview) > compactToolResultPreviewBytes {
					before := len(tc.ResultPreview)
					tc.ResultPreview, _ = truncateUTF8Bytes(tc.ResultPreview, compactToolResultPreviewBytes)
					sl.ApproxBytes -= (before - len(tc.ResultPreview))
				}
			}
		}
	}
	sl.ApproxBytes = estimateSessionLogBytes(sl)
	if sl.ApproxBytes <= maxBytes {
		return
	}

	// 第三遍：移除最早的步骤直至 <= 4 MiB
	for sl.ApproxBytes > maxBytes {
		if _, removed := dropOldestStepLocked(sl, activeRunID); !removed {
			break
		}
		sl.ApproxBytes = estimateSessionLogBytes(sl)
	}
}

func countSessionLogSteps(sl *SessionLog) int {
	total := 0
	for i := range sl.Runs {
		total += len(sl.Runs[i].Steps)
	}
	return total
}

func dropOldestStepLocked(sl *SessionLog, activeRunID string) (droppedSteps int, removed bool) {
	for ri := 0; ri < len(sl.Runs); ri++ {
		if len(sl.Runs[ri].Steps) > 0 {
			sl.Runs[ri].Steps = sl.Runs[ri].Steps[1:]
			sl.TruncatedSteps++
			if len(sl.Runs[ri].Steps) == 0 && sl.Runs[ri].RunID != activeRunID {
				sl.Runs = append(sl.Runs[:ri], sl.Runs[ri+1:]...)
				sl.TruncatedRuns++
			}
			return 1, true
		}
		if sl.Runs[ri].RunID != activeRunID {
			sl.Runs = append(sl.Runs[:ri], sl.Runs[ri+1:]...)
			sl.TruncatedRuns++
			return 0, true
		}
	}
	return 0, false
}

func estimateSessionLogBytes(sl *SessionLog) int {
	if sl == nil {
		return 0
	}
	n := len(sl.SessionID) + len(sl.OwnerID) + 128
	for i := range sl.Runs {
		r := &sl.Runs[i]
		n += len(r.RunID) + len(r.Model) + len(r.Strategy) + len(r.Policy) + len(r.WorkspaceLabel) + len(r.UserMessage) + len(r.Status) + len(r.Error) + 128
		for j := range r.Steps {
			st := &r.Steps[j]
			n += len(st.SystemPromptHash) + len(st.SystemPrompt) + len(st.RequestID) + len(st.Provider) + len(st.KeyName) + len(st.FinishReason) + len(st.Reasoning) + len(st.AssistantText) + len(st.Error) + 128
			for _, d := range st.ActiveDomains {
				n += len(d) + 4
			}
			for _, t := range st.ExposedTools {
				n += len(t) + 4
			}
			for k := range st.ToolCalls {
				tc := &st.ToolCalls[k]
				n += len(tc.CallID) + len(tc.Name) + len(tc.Domain) + len(tc.Risk) + len(tc.EffectiveRisk) + len(tc.PolicyAction) + len(tc.PolicyReason) + len(tc.ApprovalID) + len(tc.ApprovalReason) + len(tc.ResultPreview) + 128
				if len(tc.Arguments) > 0 {
					if b, err := json.Marshal(tc.Arguments); err == nil {
						n += len(b)
					}
				}
				if tc.Error != nil {
					n += len(tc.Error.Code) + len(tc.Error.Message) + 32
				}
			}
		}
	}
	return n
}

func cloneSessionLog(sl *SessionLog) *SessionLog {
	if sl == nil {
		return nil
	}
	cp := &SessionLog{
		SessionID:      sl.SessionID,
		OwnerID:        sl.OwnerID,
		Partial:        sl.Partial,
		CreatedAt:      sl.CreatedAt,
		UpdatedAt:      sl.UpdatedAt,
		ApproxBytes:    sl.ApproxBytes,
		TruncatedRuns:  sl.TruncatedRuns,
		TruncatedSteps: sl.TruncatedSteps,
		Runs:           make([]RunLogEntry, len(sl.Runs)),
	}
	for i, r := range sl.Runs {
		cp.Runs[i] = cloneRunLogEntry(r)
	}
	return cp
}

func cloneRunLogEntry(r RunLogEntry) RunLogEntry {
	cp := r
	cp.Steps = make([]StepLogEntry, len(r.Steps))
	for i, st := range r.Steps {
		cp.Steps[i] = cloneStepLogEntry(st)
	}
	return cp
}

func cloneStepLogEntry(st StepLogEntry) StepLogEntry {
	cp := st
	if len(st.ActiveDomains) > 0 {
		cp.ActiveDomains = append([]string(nil), st.ActiveDomains...)
	}
	if len(st.ExposedTools) > 0 {
		cp.ExposedTools = append([]string(nil), st.ExposedTools...)
	}
	if len(st.ToolCalls) > 0 {
		cp.ToolCalls = make([]ToolCallLogEntry, len(st.ToolCalls))
		for i, tc := range st.ToolCalls {
			cp.ToolCalls[i] = cloneToolCallLogEntry(tc)
		}
	}
	return cp
}

func cloneToolCallLogEntry(tc ToolCallLogEntry) ToolCallLogEntry {
	cp := tc
	if tc.ApprovalApproved != nil {
		v := *tc.ApprovalApproved
		cp.ApprovalApproved = &v
	}
	if len(tc.Arguments) > 0 {
		if b, err := json.Marshal(tc.Arguments); err == nil {
			var m map[string]any
			if json.Unmarshal(b, &m) == nil {
				cp.Arguments = m
			}
		}
	}
	if tc.Error != nil {
		errCp := *tc.Error
		if errCp.Details != nil {
			if b, err := json.Marshal(errCp.Details); err == nil {
				var detailsCp any
				if json.Unmarshal(b, &detailsCp) == nil {
					errCp.Details = detailsCp
				}
			}
		}
		cp.Error = &errCp
	}
	return cp
}

// BuildFallbackSessionLog 在进程重启内存日志未命中时，从持久化 Session.Messages 重建降级日志并标记 Partial=true。
func BuildFallbackSessionLog(sess *Session) *SessionLog {
	if sess == nil {
		return nil
	}
	sl := &SessionLog{
		SessionID: sess.ID,
		OwnerID:   sess.OwnerID,
		Partial:   true,
		CreatedAt: sess.CreatedAt,
		UpdatedAt: sess.UpdatedAt,
		Runs:      []RunLogEntry{},
	}

	var curRun *RunLogEntry
	runIdx := 0
	for i := 0; i < len(sess.Messages); i++ {
		m := sess.Messages[i]
		switch m.Role {
		case "user":
			if curRun != nil {
				sl.Runs = append(sl.Runs, *curRun)
			}
			runIdx++
			curRun = &RunLogEntry{
				RunID:           fmt.Sprintf("persisted-run-%d", runIdx),
				Model:           sess.Model,
				Strategy:        sess.Strategy,
				Policy:          sess.Policy,
				AdvancedMode:    sess.AdvancedMode,
				UserMessage:     redactLogText(m.Content),
				AttachmentCount: len(m.Attachments),
				StartedAt:       sess.CreatedAt,
				EndedAt:         sess.UpdatedAt,
				Status:          "completed",
				Steps:           []StepLogEntry{},
			}
		case "assistant":
			if curRun == nil {
				runIdx++
				curRun = &RunLogEntry{
					RunID:        fmt.Sprintf("persisted-run-%d", runIdx),
					Model:        sess.Model,
					Strategy:     sess.Strategy,
					Policy:       sess.Policy,
					AdvancedMode: sess.AdvancedMode,
					StartedAt:    sess.CreatedAt,
					EndedAt:      sess.UpdatedAt,
					Status:       "completed",
					Steps:        []StepLogEntry{},
				}
			}
			st := StepLogEntry{
				Step:          len(curRun.Steps) + 1,
				StartedAt:     sess.UpdatedAt,
				Reasoning:     redactLogText(m.Reasoning),
				AssistantText: redactLogText(m.Content),
			}
			if len(m.ToolCalls) > 0 {
				st.ToolCalls = make([]ToolCallLogEntry, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					parsedArgs, _ := parseToolArgs(tc.Function.Arguments)
					st.ToolCalls = append(st.ToolCalls, ToolCallLogEntry{
						CallID:    tc.ID,
						Name:      tc.Function.Name,
						Arguments: sanitizeLogArgs(parsedArgs),
						OK:        true,
					})
				}
			}
			curRun.Steps = append(curRun.Steps, st)
		case "tool":
			if curRun == nil || len(curRun.Steps) == 0 {
				continue
			}
			lastStep := &curRun.Steps[len(curRun.Steps)-1]
			preview, _ := truncateUTF8Bytes(redactLogText(m.Content), DefaultMaxToolResultPreviewBytes)
			var parsed ToolResult
			parsedOK := json.Unmarshal([]byte(m.Content), &parsed) == nil
			matched := false
			for j := range lastStep.ToolCalls {
				if lastStep.ToolCalls[j].CallID == m.ToolCallID || (m.ToolCallID == "" && lastStep.ToolCalls[j].Name == m.Name && lastStep.ToolCalls[j].ResultPreview == "") {
					lastStep.ToolCalls[j].ResultPreview = preview
					if parsedOK {
						lastStep.ToolCalls[j].OK = parsed.OK
						lastStep.ToolCalls[j].Rejected = parsed.Rejected
						lastStep.ToolCalls[j].Truncated = parsed.Truncated
						lastStep.ToolCalls[j].Error = sanitizeToolErrorForLog(parsed.Error)
					}
					matched = true
					break
				}
			}
			if !matched {
				tc := ToolCallLogEntry{
					CallID:        m.ToolCallID,
					Name:          m.Name,
					ResultPreview: preview,
					OK:            true,
				}
				if parsedOK {
					tc.OK = parsed.OK
					tc.Rejected = parsed.Rejected
					tc.Truncated = parsed.Truncated
					tc.Error = sanitizeToolErrorForLog(parsed.Error)
				}
				lastStep.ToolCalls = append(lastStep.ToolCalls, tc)
			}
		}
	}
	if curRun != nil {
		sl.Runs = append(sl.Runs, *curRun)
	}
	sl.ApproxBytes = estimateSessionLogBytes(sl)
	return sl
}

// RenderSessionLogMarkdown 将 SessionLog 渲染为结构化 Markdown 诊断文档；
// 若超出 maxBytes，则保留完整 Frontmatter、执行总览表与最近轮次明细，对更早轮次降为单行摘要。
func RenderSessionLogMarkdown(log *SessionLog, maxBytes int) (string, bool) {
	if log == nil {
		return "", false
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxSessionLogBytes
	}

	header := renderSessionLogHeader(log)
	runBlocks := make([]string, len(log.Runs))
	runSummaries := make([]string, len(log.Runs))
	for i, r := range log.Runs {
		runBlocks[i] = renderRunDetailMarkdown(i+1, r)
		runSummaries[i] = renderRunOneLineSummary(i+1, r)
	}

	var full strings.Builder
	full.WriteString(header)
	for _, blk := range runBlocks {
		full.WriteString(blk)
	}
	fullStr := full.String()
	if len(fullStr) <= maxBytes {
		return fullStr, false
	}

	notice := fmt.Sprintf("> [TRUNCATED] Earlier steps omitted to fit context budget (%d bytes).\n\n", maxBytes)

	// 尝试保留 header + notice + 尽可能多的最近完整 Run，更早的 Run 保留单行摘要。
	for keepFrom := 1; keepFrom <= len(log.Runs); keepFrom++ {
		var b strings.Builder
		b.WriteString(header)
		b.WriteString(notice)
		if keepFrom > 0 {
			b.WriteString("## Earlier Runs (Summary)\n\n")
			for i := 0; i < keepFrom; i++ {
				b.WriteString(runSummaries[i])
			}
			b.WriteString("\n")
		}
		for i := keepFrom; i < len(log.Runs); i++ {
			b.WriteString(runBlocks[i])
		}
		candidate := b.String()
		if len(candidate) <= maxBytes {
			return candidate, true
		}
	}

	// 若即使只保留最后一个 Run 也超预算，则在最后一个 Run 内部仅保留最近若干 Step。
	if len(log.Runs) > 0 {
		lastIdx := len(log.Runs) - 1
		lastRun := log.Runs[lastIdx]
		var prefix strings.Builder
		prefix.WriteString(header)
		prefix.WriteString(notice)
		if lastIdx > 0 {
			prefix.WriteString("## Earlier Runs (Summary)\n\n")
			for i := 0; i < lastIdx; i++ {
				prefix.WriteString(runSummaries[i])
			}
			prefix.WriteString("\n")
		}
		runHead := renderRunHeaderMarkdown(lastIdx+1, lastRun)
		prefix.WriteString(runHead)

		stepBlocks := make([]string, len(lastRun.Steps))
		for si, st := range lastRun.Steps {
			stepBlocks[si] = renderStepDetailMarkdown(st)
		}
		for keepStep := 1; keepStep <= len(stepBlocks); keepStep++ {
			var b strings.Builder
			b.WriteString(prefix.String())
			b.WriteString(fmt.Sprintf("_Earlier %d step(s) in Run #%d omitted._\n\n", keepStep, lastIdx+1))
			for si := keepStep; si < len(stepBlocks); si++ {
				b.WriteString(stepBlocks[si])
			}
			candidate := b.String()
			if len(candidate) <= maxBytes {
				return candidate, true
			}
		}
	}

	// 极端兜底：保留 header + notice 并安全按 UTF-8 截断。
	var fallback strings.Builder
	fallback.WriteString(header)
	fallback.WriteString(notice)
	for _, s := range runSummaries {
		fallback.WriteString(s)
	}
	trimmed, _ := truncateUTF8Bytes(fallback.String(), maxBytes)
	return trimmed, true
}

func renderSessionLogHeader(log *SessionLog) string {
	modelsSet := make(map[string]bool)
	totalSteps := 0
	totalToolCalls := 0
	for _, r := range log.Runs {
		if r.Model != "" {
			modelsSet[r.Model] = true
		}
		totalSteps += len(r.Steps)
		for _, st := range r.Steps {
			totalToolCalls += len(st.ToolCalls)
		}
	}
	models := make([]string, 0, len(modelsSet))
	for m := range modelsSet {
		models = append(models, m)
	}
	sort.Strings(models)

	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString(fmt.Sprintf("sessionId: %q\n", log.SessionID))
	b.WriteString(fmt.Sprintf("exportedAt: %q\n", time.Now().UTC().Format(time.RFC3339)))
	b.WriteString(fmt.Sprintf("partial: %t\n", log.Partial))
	if len(models) == 0 {
		b.WriteString("modelsUsed: []\n")
	} else {
		b.WriteString("modelsUsed:\n")
		for _, m := range models {
			b.WriteString(fmt.Sprintf("  - %q\n", m))
		}
	}
	b.WriteString(fmt.Sprintf("totalRuns: %d\n", len(log.Runs)))
	b.WriteString(fmt.Sprintf("totalSteps: %d\n", totalSteps))
	b.WriteString(fmt.Sprintf("totalToolCalls: %d\n", totalToolCalls))
	b.WriteString(fmt.Sprintf("truncatedRuns: %d\n", log.TruncatedRuns))
	b.WriteString(fmt.Sprintf("truncatedSteps: %d\n", log.TruncatedSteps))
	b.WriteString("---\n\n")

	b.WriteString(fmt.Sprintf("# TinyLab Assistant Session Log (`%s`)\n\n", log.SessionID))
	if log.Partial {
		b.WriteString("> **Note:** Reconstructed from persisted `assistant-sessions.json` messages after process restart (`partial: true`). Per-step system prompts, TTFT, provider/key telemetry, and policy/approval timings are unavailable.\n\n")
	}

	b.WriteString("## Execution Overview\n\n")
	if len(log.Runs) == 0 {
		b.WriteString("_No runs recorded in this session yet._\n\n")
		return b.String()
	}
	b.WriteString("| Run # | Model | Mode | Strategy / Policy | Steps | ToolCalls | DurationMs | Status |\n")
	b.WriteString("| --- | --- | --- | --- | ---: | ---: | ---: | --- |\n")
	for i, r := range log.Runs {
		mode := "standard"
		if r.AdvancedMode {
			mode = "advanced"
		}
		tcCount := 0
		for _, st := range r.Steps {
			tcCount += len(st.ToolCalls)
		}
		b.WriteString(fmt.Sprintf("| %d | %s | %s | %s / %s | %d | %d | %d | %s |\n",
			i+1,
			escapeMDCell(r.Model),
			mode,
			escapeMDCell(r.Strategy),
			escapeMDCell(r.Policy),
			len(r.Steps),
			tcCount,
			r.DurationMs,
			escapeMDCell(r.Status),
		))
	}
	b.WriteString("\n")
	return b.String()
}

func renderRunOneLineSummary(runNum int, r RunLogEntry) string {
	tcCount := 0
	for _, st := range r.Steps {
		tcCount += len(st.ToolCalls)
	}
	msgPreview, _ := truncateUTF8Bytes(strings.Join(strings.Fields(r.UserMessage), " "), 120)
	return fmt.Sprintf("- **Run #%d** (`%s`, model=`%s`, status=`%s`, steps=%d, tools=%d, duration=%dms): %s\n",
		runNum, r.RunID, r.Model, r.Status, len(r.Steps), tcCount, r.DurationMs, msgPreview)
}

func renderRunHeaderMarkdown(runNum int, r RunLogEntry) string {
	var b strings.Builder
	mode := "standard"
	if r.AdvancedMode {
		mode = "advanced"
	}
	b.WriteString(fmt.Sprintf("## Run #%d (`%s`)\n\n", runNum, r.RunID))
	b.WriteString(fmt.Sprintf("- **Model:** `%s` | **Mode:** `%s` | **Strategy:** `%s` | **Policy:** `%s`\n", r.Model, mode, r.Strategy, r.Policy))
	if r.WorkspaceLabel != "" {
		b.WriteString(fmt.Sprintf("- **Workspace:** `%s`\n", r.WorkspaceLabel))
	}
	b.WriteString(fmt.Sprintf("- **Status:** `%s` | **Duration:** `%dms` | **Attachments:** `%d`\n", r.Status, r.DurationMs, r.AttachmentCount))
	if r.Error != "" {
		b.WriteString(fmt.Sprintf("- **Error:** `%s`\n", r.Error))
	}
	b.WriteString("\n### User Message\n\n")
	if r.UserMessage != "" {
		b.WriteString(fencedBlock("text", r.UserMessage))
	} else {
		b.WriteString("_(empty text)_\n\n")
	}
	return b.String()
}

func renderRunDetailMarkdown(runNum int, r RunLogEntry) string {
	var b strings.Builder
	b.WriteString(renderRunHeaderMarkdown(runNum, r))
	for _, st := range r.Steps {
		b.WriteString(renderStepDetailMarkdown(st))
	}
	return b.String()
}

func renderStepDetailMarkdown(st StepLogEntry) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("### Step %d\n\n", st.Step))
	b.WriteString(fmt.Sprintf("- **Timing:** duration=`%dms`, ttft=`%dms`\n", st.DurationMs, st.TTFTMs))
	if st.Provider != "" || st.KeyName != "" || st.RequestID != "" || st.FinishReason != "" {
		b.WriteString(fmt.Sprintf("- **Inference:** provider=`%s`, key=`%s`, requestId=`%s`, finishReason=`%s`\n",
			st.Provider, st.KeyName, st.RequestID, st.FinishReason))
	}
	if len(st.ActiveDomains) > 0 {
		b.WriteString(fmt.Sprintf("- **Active Domains:** `%s`\n", strings.Join(st.ActiveDomains, ", ")))
	}
	if len(st.ExposedTools) > 0 {
		b.WriteString(fmt.Sprintf("- **Exposed Tools (%d):** `%s`\n", len(st.ExposedTools), strings.Join(st.ExposedTools, ", ")))
	}
	if st.Error != "" {
		b.WriteString(fmt.Sprintf("- **Step Error:** `%s`\n", st.Error))
	}
	b.WriteString("\n")

	if st.PromptUnchanged {
		b.WriteString(fmt.Sprintf("_System prompt unchanged (sha256: %s)_\n\n", st.SystemPromptHash))
	} else if st.PromptTrimmed {
		b.WriteString(fmt.Sprintf("_System prompt trimmed due to memory budget (sha256: %s)_\n\n", st.SystemPromptHash))
	} else if st.SystemPrompt != "" {
		b.WriteString(fmt.Sprintf("#### System Prompt (`sha256:%s`)\n\n", st.SystemPromptHash))
		b.WriteString(fencedBlock("text", st.SystemPrompt))
	}

	if st.Reasoning != "" {
		b.WriteString("#### Reasoning\n\n")
		b.WriteString(fencedBlock("text", st.Reasoning))
	}
	if st.AssistantText != "" {
		b.WriteString("#### Assistant Output\n\n")
		b.WriteString(fencedBlock("text", st.AssistantText))
	}

	if len(st.ToolCalls) > 0 {
		b.WriteString("#### Tool Calls\n\n")
		for idx, tc := range st.ToolCalls {
			metaTag := ""
			if tc.ViaMetaInvoke {
				metaTag = " (via `assistant_invoke_capability`)"
			}
			riskStr := string(tc.Risk)
			if tc.EffectiveRisk != "" && tc.EffectiveRisk != tc.Risk {
				riskStr = fmt.Sprintf("%s -> %s", tc.Risk, tc.EffectiveRisk)
			}
			b.WriteString(fmt.Sprintf("##### %d. `%s`%s (`callId: %s`)\n\n", idx+1, tc.Name, metaTag, tc.CallID))
			b.WriteString(fmt.Sprintf("- **Domain:** `%s` | **Risk:** `%s` | **OK:** `%t` | **Rejected:** `%t` | **Duration:** `%dms` | **RawResultBytes:** `%d` | **Truncated:** `%t`\n",
				tc.Domain, riskStr, tc.OK, tc.Rejected, tc.DurationMs, tc.RawResultBytes, tc.Truncated))
			if tc.PolicyAction != "" {
				b.WriteString(fmt.Sprintf("- **Policy:** action=`%s`", tc.PolicyAction))
				if tc.PolicyReason != "" {
					b.WriteString(fmt.Sprintf(", reason=`%s`", tc.PolicyReason))
				}
				b.WriteString("\n")
			}
			if tc.ApprovalID != "" || tc.ApprovalApproved != nil || tc.ApprovalTimedOut {
				approvedStr := "pending"
				if tc.ApprovalApproved != nil {
					approvedStr = fmt.Sprintf("%t", *tc.ApprovalApproved)
				}
				b.WriteString(fmt.Sprintf("- **Approval:** id=`%s`, approved=`%s`, timedOut=`%t`, waitMs=`%d`",
					tc.ApprovalID, approvedStr, tc.ApprovalTimedOut, tc.ApprovalWaitMs))
				if tc.ApprovalReason != "" {
					b.WriteString(fmt.Sprintf(", reason=`%s`", tc.ApprovalReason))
				}
				b.WriteString("\n")
			}
			if len(tc.Arguments) > 0 {
				if argBytes, err := json.MarshalIndent(tc.Arguments, "", "  "); err == nil {
					b.WriteString("\nArguments:\n")
					b.WriteString(fencedBlock("json", string(argBytes)))
				}
			}
			if tc.Error != nil {
				b.WriteString(fmt.Sprintf("- **Error:** `[%s] %s`\n\n", tc.Error.Code, tc.Error.Message))
			}
			if tc.ResultPreview != "" {
				b.WriteString("Result Preview:\n")
				b.WriteString(fencedBlock("json", tc.ResultPreview))
			}
		}
	}
	return b.String()
}

func escapeMDCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func fencedBlock(lang, body string) string {
	fence := "```"
	for strings.Contains(body, fence) {
		fence += "`"
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return fence + lang + "\n" + body + fence + "\n\n"
}
