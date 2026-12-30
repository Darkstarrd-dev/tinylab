package assistant

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/fsutil"
	"github.com/tinylab/tinylab/internal/logredact"
)

// DefaultMaxSessions caps the in-memory session cache (LRU eviction).
const DefaultMaxSessions = 64

// DefaultMaxSessionMessages caps history length per session to prevent
// unbounded growth in long test sessions.
const DefaultMaxSessionMessages = 120

// Session holds the conversation state and activated capability domains for
// one intelligent assistant conversation.
type Session struct {
	ID              string              `json:"id"`
	OwnerID         string              `json:"ownerId,omitempty"`
	PetInstanceID   string              `json:"petInstanceId,omitempty"`
	Title           string              `json:"title,omitempty"`
	Model           string              `json:"model,omitempty"`
	Strategy        string              `json:"strategy,omitempty"`
	Policy          string              `json:"policy,omitempty"`
	AdvancedMode    bool                `json:"advancedMode,omitempty"`
	ActiveDomains   map[string]bool     `json:"-"`
	Messages        []LLMMessage        `json:"messages"`
	AttachedContext *AttachedSessionLog `json:"attachedContext,omitempty"`
	CreatedAt       time.Time           `json:"createdAt"`
	UpdatedAt       time.Time           `json:"updatedAt"`
}

// SessionSummary is a lightweight listing view of a Session.
type SessionSummary struct {
	ID               string    `json:"id"`
	PetInstanceID    string    `json:"petInstanceId,omitempty"`
	Title            string    `json:"title,omitempty"`
	Model            string    `json:"model,omitempty"`
	Strategy         string    `json:"strategy,omitempty"`
	Policy           string    `json:"policy,omitempty"`
	AdvancedMode     bool      `json:"advancedMode,omitempty"`
	HasFullLog       bool      `json:"hasFullLog,omitempty"`
	AttachedSourceID string    `json:"attachedSourceId,omitempty"`
	FirstMessage     string    `json:"firstMessage,omitempty"`
	MessageCount     int       `json:"messageCount"`
	ActiveDomains    []string  `json:"activeDomains,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

const maxFirstMessageRunes = 60

// extractFirstMessage 返回首条用户消息的脱敏单行截断摘要，供历史列表展示。
// 若首条用户消息仅包含图片而无文字，则返回 "[Image]"。
func extractFirstMessage(msgs []LLMMessage) string {
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		clean := strings.TrimSpace(logredact.RedactText(m.Content))
		if clean == "" {
			if len(m.Attachments) > 0 {
				return "[Image]"
			}
			continue
		}
		clean = strings.Join(strings.Fields(clean), " ")
		runes := []rune(clean)
		if len(runes) > maxFirstMessageRunes {
			return string(runes[:maxFirstMessageRunes]) + "…"
		}
		return clean
	}
	return ""
}

// StoredMessage 是会话落盘与 SessionDetail API 输出用的完整消息视图，
// 与 LLMMessage.MarshalJSON（OpenAI wire 专精）解耦，完整保留 attachments 与 reasoning。
type StoredMessage struct {
	Role        string            `json:"role"`
	Content     string            `json:"content"`
	Reasoning   string            `json:"reasoning,omitempty"`
	Attachments []MediaAttachment `json:"attachments,omitempty"`
	ToolCalls   []LLMToolCall     `json:"tool_calls,omitempty"`
	ToolCallID  string            `json:"tool_call_id,omitempty"`
	Name        string            `json:"name,omitempty"`
}

// ToStoredMessages 将 LLMMessage 切片转换为完整保留 attachments 的 StoredMessage 切片。
func ToStoredMessages(msgs []LLMMessage) []StoredMessage {
	if len(msgs) == 0 {
		return []StoredMessage{}
	}
	out := make([]StoredMessage, len(msgs))
	for i, m := range msgs {
		sm := StoredMessage{
			Role:       m.Role,
			Content:    m.Content,
			Reasoning:  m.Reasoning,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		if len(m.Attachments) > 0 {
			sm.Attachments = append([]MediaAttachment(nil), m.Attachments...)
		}
		if len(m.ToolCalls) > 0 {
			sm.ToolCalls = append([]LLMToolCall(nil), m.ToolCalls...)
		}
		out[i] = sm
	}
	return out
}

func fromStoredMessages(msgs []StoredMessage) []LLMMessage {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]LLMMessage, len(msgs))
	for i, m := range msgs {
		lm := LLMMessage{
			Role:       m.Role,
			Content:    m.Content,
			Reasoning:  m.Reasoning,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		if len(m.Attachments) > 0 {
			lm.Attachments = append([]MediaAttachment(nil), m.Attachments...)
		}
		if len(m.ToolCalls) > 0 {
			lm.ToolCalls = append([]LLMToolCall(nil), m.ToolCalls...)
		}
		out[i] = lm
	}
	return out
}

// SessionDetail is a full read-only snapshot of a Session.
type SessionDetail struct {
	SessionSummary
	AttachedContext *AttachedSessionLog `json:"attachedContext,omitempty"`
	Messages        []StoredMessage     `json:"messages"`
}

// SessionDisplayFirstMessage 返回会话列表/详情展示用的首条摘要，空消息的分析会话回退为 Title。
func SessionDisplayFirstMessage(sess *Session) string {
	if sess == nil {
		return ""
	}
	if first := extractFirstMessage(sess.Messages); first != "" {
		return first
	}
	return strings.TrimSpace(sess.Title)
}

// MediaSessionInspector 提供活跃会话媒体引用查询与防跨 owner IDOR 校验接口。
type MediaSessionInspector interface {
	ReferencedMediaIDs() map[string]bool
	OwnsMedia(ownerID, mediaID string) bool
}

// SessionOwnerLister 提供按 owner 过滤的会话列表查询，防止跨 owner 泄露会话元数据。
type SessionOwnerLister interface {
	ListByOwner(ownerID string) []SessionSummary
}

// SessionPetLister 提供按 owner + petInstanceId 过滤的会话列表查询。
// 当 petInstanceID 为空时返回全部；指定 "default" 时兼容历史 "" 与显式 "default"。
type SessionPetLister interface {
	ListByOwnerAndPet(ownerID, petInstanceID string) []SessionSummary
}

// SessionStore is the pluggable storage seam for assistant sessions.
// MemorySessionStore is the default zero-DB implementation; future stores can
// persist or compact sessions without changing Engine.
type SessionStore interface {
	GetOrCreate(id string) *Session
	Get(id string) (*Session, bool)
	Save(sess *Session)
	Delete(id string) bool
	List() []SessionSummary
}

// MemorySessionStore stores sessions in memory with bounded LRU capacity.
type MemorySessionStore struct {
	mu        sync.RWMutex
	maxSize   int
	sessions  map[string]*Session
	media     *MediaStore
	evictHook func(evictedIDs []string)
}

// NewMemorySessionStore creates an in-memory SessionStore.
func NewMemorySessionStore(maxSize int) *MemorySessionStore {
	if maxSize <= 0 {
		maxSize = DefaultMaxSessions
	}
	return &MemorySessionStore{
		maxSize:  maxSize,
		sessions: make(map[string]*Session),
	}
}

// SetMediaStore 绑定 MediaStore 以在会话裁剪/删除/LRU 淘汰时触发孤儿 GC。
func (s *MemorySessionStore) SetMediaStore(ms *MediaStore) {
	s.mu.Lock()
	s.media = ms
	s.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(s.ReferencedMediaIDs)
	}
}

// SetEvictHook 注册 LRU 淘汰回调；回调严格在释放互斥锁之后执行。
func (s *MemorySessionStore) SetEvictHook(fn func(evictedIDs []string)) {
	s.mu.Lock()
	s.evictHook = fn
	s.mu.Unlock()
}

func cloneSession(s *Session) *Session {
	if s == nil {
		return nil
	}
	cp := &Session{
		ID:              s.ID,
		OwnerID:         s.OwnerID,
		PetInstanceID:   s.PetInstanceID,
		Title:           s.Title,
		Model:           s.Model,
		Strategy:        s.Strategy,
		Policy:          s.Policy,
		AdvancedMode:    s.AdvancedMode,
		ActiveDomains:   make(map[string]bool, len(s.ActiveDomains)),
		Messages:        make([]LLMMessage, len(s.Messages)),
		AttachedContext: cloneAttachedSessionLog(s.AttachedContext),
		CreatedAt:       s.CreatedAt,
		UpdatedAt:       s.UpdatedAt,
	}
	for k, v := range s.ActiveDomains {
		cp.ActiveDomains[k] = v
	}
	for i, m := range s.Messages {
		mCopy := m
		if len(m.ToolCalls) > 0 {
			mCopy.ToolCalls = append([]LLMToolCall(nil), m.ToolCalls...)
		}
		if len(m.Attachments) > 0 {
			mCopy.Attachments = append([]MediaAttachment(nil), m.Attachments...)
		}
		cp.Messages[i] = mCopy
	}
	return cp
}

func (s *MemorySessionStore) referencedMediaLocked() map[string]bool {
	refs := make(map[string]bool)
	for _, sess := range s.sessions {
		for _, m := range sess.Messages {
			for _, att := range m.Attachments {
				if att.MediaID != "" {
					refs[att.MediaID] = true
				}
			}
		}
	}
	return refs
}

// ReferencedMediaIDs 返回所有活跃会话引用的 mediaId 集合。
func (s *MemorySessionStore) ReferencedMediaIDs() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.referencedMediaLocked()
}

// OwnsMedia 严格核实 mediaID 是否被属于 ownerID 的某条活跃会话消息引用（防跨 owner IDOR）。
func (s *MemorySessionStore) OwnsMedia(ownerID, mediaID string) bool {
	if ownerID == "" || !IsValidMediaUUID(mediaID) {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sess := range s.sessions {
		if sess.OwnerID == "" || sess.OwnerID != ownerID {
			continue
		}
		for _, m := range sess.Messages {
			for _, att := range m.Attachments {
				if att.MediaID == mediaID {
					return true
				}
			}
		}
	}
	return false
}

func sortedDomains(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// GetOrCreate fetches an existing session by ID or initializes a new one.
func (s *MemorySessionStore) GetOrCreate(id string) *Session {
	sess, _ := s.getOrCreateWithEvicted(id, true)
	return sess
}

func (s *MemorySessionStore) getOrCreateWithEvicted(id string, runHook bool) (*Session, []string) {
	s.mu.Lock()
	if id == "" {
		id = newRandomID("sess")
	}
	if existing, ok := s.sessions[id]; ok {
		cp := cloneSession(existing)
		s.mu.Unlock()
		return cp, nil
	}
	now := time.Now()
	sess := &Session{
		ID:            id,
		ActiveDomains: map[string]bool{},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	evictedIDs := s.evictIfFullLocked()
	s.sessions[id] = cloneSession(sess)
	var ms *MediaStore
	if len(evictedIDs) > 0 && s.media != nil {
		ms = s.media
	}
	var hook func([]string)
	if runHook && len(evictedIDs) > 0 {
		hook = s.evictHook
	}
	s.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(s.ReferencedMediaIDs)
	}
	if hook != nil {
		hook(evictedIDs)
	}
	return sess, evictedIDs
}

// Get returns a defensive copy of the session with the given ID.
func (s *MemorySessionStore) Get(id string) (*Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[id]
	if !ok {
		return nil, false
	}
	return cloneSession(sess), true
}

// Save stores an updated session snapshot, enforcing message history bounds.
func (s *MemorySessionStore) Save(sess *Session) {
	_ = s.saveWithEvicted(sess, true)
}

func (s *MemorySessionStore) saveWithEvicted(sess *Session, runHook bool) []string {
	if sess == nil || sess.ID == "" {
		return nil
	}
	s.mu.Lock()
	cp := cloneSession(sess)
	cp.UpdatedAt = time.Now()
	trimmed := false
	if len(cp.Messages) > DefaultMaxSessionMessages {
		// Trim from the front while preserving tool_call/tool pairs by cutting
		// at a user message boundary whenever possible.
		trim := len(cp.Messages) - DefaultMaxSessionMessages
		for trim < len(cp.Messages) && cp.Messages[trim].Role != "user" {
			trim++
		}
		if trim < len(cp.Messages) {
			cp.Messages = cp.Messages[trim:]
		} else {
			cp.Messages = cp.Messages[len(cp.Messages)-DefaultMaxSessionMessages:]
		}
		trimmed = true
	}
	var evictedIDs []string
	if _, exists := s.sessions[cp.ID]; !exists {
		evictedIDs = s.evictIfFullLocked()
	}
	s.sessions[cp.ID] = cp
	var ms *MediaStore
	if (trimmed || len(evictedIDs) > 0) && s.media != nil {
		ms = s.media
	}
	var hook func([]string)
	if runHook && len(evictedIDs) > 0 {
		hook = s.evictHook
	}
	s.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(s.ReferencedMediaIDs)
	}
	if hook != nil {
		hook(evictedIDs)
	}
	return evictedIDs
}

// Delete removes a session by ID.
func (s *MemorySessionStore) Delete(id string) bool {
	s.mu.Lock()
	if _, ok := s.sessions[id]; !ok {
		s.mu.Unlock()
		return false
	}
	delete(s.sessions, id)
	ms := s.media
	s.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(s.ReferencedMediaIDs)
	}
	return true
}

// List returns session summaries sorted by UpdatedAt descending.
func (s *MemorySessionStore) List() []SessionSummary {
	return s.ListByOwner("")
}

// ListByOwner 返回指定 owner 可见的会话摘要（当 ownerID 为空时返回全部，否则仅返回 OwnerID 为空或匹配的会话）。
func (s *MemorySessionStore) ListByOwner(ownerID string) []SessionSummary {
	return s.ListByOwnerAndPet(ownerID, "")
}

// ListByOwnerAndPet 返回指定 owner 与可选 petInstanceID 可见的会话摘要。
func (s *MemorySessionStore) ListByOwnerAndPet(ownerID, petInstanceID string) []SessionSummary {
	filterPet := strings.TrimSpace(petInstanceID) != ""
	wantPet := NormalizePetInstanceID(petInstanceID)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SessionSummary, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if ownerID != "" && sess.OwnerID != "" && sess.OwnerID != ownerID {
			continue
		}
		if filterPet && NormalizePetInstanceID(sess.PetInstanceID) != wantPet {
			continue
		}
		attachedSourceID := ""
		if sess.AttachedContext != nil {
			attachedSourceID = sess.AttachedContext.SourceSessionID
		}
		out = append(out, SessionSummary{
			ID:               sess.ID,
			PetInstanceID:    sess.PetInstanceID,
			Title:            sess.Title,
			Model:            sess.Model,
			Strategy:         sess.Strategy,
			Policy:           sess.Policy,
			AdvancedMode:     sess.AdvancedMode,
			AttachedSourceID: attachedSourceID,
			FirstMessage:     SessionDisplayFirstMessage(sess),
			MessageCount:     len(sess.Messages),
			ActiveDomains:    sortedDomains(sess.ActiveDomains),
			CreatedAt:        sess.CreatedAt,
			UpdatedAt:        sess.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func (s *MemorySessionStore) evictIfFullLocked() []string {
	var evictedIDs []string
	for len(s.sessions) >= s.maxSize {
		var oldestID string
		var oldest time.Time
		for id, sess := range s.sessions {
			if oldestID == "" || sess.UpdatedAt.Before(oldest) {
				oldestID = id
				oldest = sess.UpdatedAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(s.sessions, oldestID)
		evictedIDs = append(evictedIDs, oldestID)
	}
	return evictedIDs
}

// persistedSessionRecord 是落盘 JSON 的单条会话结构（含 ActiveDomains、AttachedContext 与完整 StoredMessage）。
type persistedSessionRecord struct {
	ID              string              `json:"id"`
	OwnerID         string              `json:"ownerId,omitempty"`
	PetInstanceID   string              `json:"petInstanceId,omitempty"`
	Title           string              `json:"title,omitempty"`
	Model           string              `json:"model,omitempty"`
	Strategy        string              `json:"strategy,omitempty"`
	Policy          string              `json:"policy,omitempty"`
	AdvancedMode    bool                `json:"advancedMode,omitempty"`
	ActiveDomains   []string            `json:"activeDomains,omitempty"`
	Messages        []StoredMessage     `json:"messages"`
	AttachedContext *AttachedSessionLog `json:"attachedContext,omitempty"`
	CreatedAt       time.Time           `json:"createdAt"`
	UpdatedAt       time.Time           `json:"updatedAt"`
}

type persistedSessionsFile struct {
	Version  int                      `json:"version"`
	Sessions []persistedSessionRecord `json:"sessions"`
}

// FileSessionStore 基于原子写 JSON 文件持久化 Assistant 会话历史，
// 保留最近 maxSize（默认 64）个会话、每会话最多 120 条消息。
type FileSessionStore struct {
	mu        sync.RWMutex
	path      string
	logger    *console.Logger
	mem       *MemorySessionStore
	maxSize   int
	media     *MediaStore
	evictHook func(evictedIDs []string)
}

// NewFileSessionStore 打开或初始化指定路径的持久化会话存储。
// 若文件不存在则初始化为空存储；若 JSON 损坏则记录告警日志并备份为 .corrupt 后安全降级为空存储。
func NewFileSessionStore(path string, maxSize int, logger *console.Logger) *FileSessionStore {
	if maxSize <= 0 {
		maxSize = DefaultMaxSessions
	}
	fs := &FileSessionStore{
		path:    path,
		logger:  logger,
		mem:     NewMemorySessionStore(maxSize),
		maxSize: maxSize,
	}
	fs.load()
	return fs
}

// SetMediaStore 绑定 MediaStore，并立即执行一次孤儿媒体 GC 清理重启前遗留的无引用文件。
func (f *FileSessionStore) SetMediaStore(ms *MediaStore) {
	f.mu.Lock()
	f.media = ms
	f.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(f.ReferencedMediaIDs)
	}
}

// SetEvictHook 注册 LRU 淘汰回调；回调严格在释放 FileSessionStore.mu 与 MemorySessionStore.mu 之后执行。
func (f *FileSessionStore) SetEvictHook(fn func(evictedIDs []string)) {
	f.mu.Lock()
	f.evictHook = fn
	f.mu.Unlock()
}

// ReferencedMediaIDs 返回所有活跃会话引用的 mediaId 集合。
func (f *FileSessionStore) ReferencedMediaIDs() map[string]bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.ReferencedMediaIDs()
}

// OwnsMedia 严格核实 mediaID 是否被属于 ownerID 的某条活跃会话消息引用（防跨 owner IDOR）。
func (f *FileSessionStore) OwnsMedia(ownerID, mediaID string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.OwnsMedia(ownerID, mediaID)
}

func (f *FileSessionStore) findPendingTmp() string {
	if f.path == "" {
		return ""
	}
	det := f.path + ".tmp"
	if fi, err := os.Stat(det); err == nil && !fi.IsDir() {
		return det
	}
	matches, err := filepath.Glob(f.path + ".tmp.*")
	if err != nil || len(matches) == 0 {
		return ""
	}
	// 选择修改时间最新的临时恢复文件
	var best string
	var bestMod time.Time
	for _, m := range matches {
		fi, sErr := os.Stat(m)
		if sErr != nil || fi.IsDir() {
			continue
		}
		if best == "" || fi.ModTime().After(bestMod) {
			best = m
			bestMod = fi.ModTime()
		}
	}
	return best
}

func (f *FileSessionStore) cleanupPendingTmps() {
	_ = os.Remove(f.path + ".tmp")
	if matches, err := filepath.Glob(f.path + ".tmp.*"); err == nil {
		for _, m := range matches {
			_ = os.Remove(m)
		}
	}
}

func (f *FileSessionStore) load() {
	if f.path == "" {
		return
	}
	data, err := os.ReadFile(f.path)
	recoveredFromTmp := false
	if err != nil || len(data) == 0 {
		if err != nil && !os.IsNotExist(err) && f.logger != nil {
			f.logger.Warn("assistant sessions: failed to read %s: %v", f.path, err)
		}
		if tmpPath := f.findPendingTmp(); tmpPath != "" {
			if tmpData, tErr := os.ReadFile(tmpPath); tErr == nil && len(tmpData) > 0 {
				data = tmpData
				recoveredFromTmp = true
				if f.logger != nil {
					f.logger.Warn("assistant sessions: recovering from pending temp file %s", tmpPath)
				}
			}
		}
		if len(data) == 0 {
			return
		}
	}
	var pf persistedSessionsFile
	if err := json.Unmarshal(data, &pf); err != nil {
		if !recoveredFromTmp {
			backupPath := fmt.Sprintf("%s.corrupt.%d", f.path, time.Now().Unix())
			if renErr := os.Rename(f.path, backupPath); renErr != nil {
				if f.logger != nil {
					f.logger.Warn("assistant sessions: corrupt file %s (parse error: %v); backup failed: %v", f.path, err, renErr)
				}
			} else if f.logger != nil {
				f.logger.Warn("assistant sessions: corrupt file %s backed up to %s (%v); starting empty", f.path, backupPath, err)
			}
		} else if f.logger != nil {
			f.logger.Warn("assistant sessions: pending temp file unparseable (%v); starting empty", err)
		}
		return
	}
	for _, rec := range pf.Sessions {
		if rec.ID == "" {
			continue
		}
		doms := make(map[string]bool, len(rec.ActiveDomains))
		for _, d := range rec.ActiveDomains {
			if d != "" {
				doms[d] = true
			}
		}
		sess := &Session{
			ID:              rec.ID,
			OwnerID:         rec.OwnerID,
			PetInstanceID:   rec.PetInstanceID,
			Title:           rec.Title,
			Model:           rec.Model,
			Strategy:        rec.Strategy,
			Policy:          rec.Policy,
			AdvancedMode:    rec.AdvancedMode,
			ActiveDomains:   doms,
			Messages:        fromStoredMessages(rec.Messages),
			AttachedContext: cloneAttachedSessionLog(rec.AttachedContext),
			CreatedAt:       rec.CreatedAt,
			UpdatedAt:       rec.UpdatedAt,
		}
		f.mem.mu.Lock()
		if _, exists := f.mem.sessions[sess.ID]; !exists {
			_ = f.mem.evictIfFullLocked()
		}
		f.mem.sessions[sess.ID] = cloneSession(sess)
		f.mem.mu.Unlock()
	}
	if recoveredFromTmp {
		_ = fsutil.AtomicWrite(f.path, data, 0o600)
	}
	f.cleanupPendingTmps()
	if f.media != nil {
		f.media.GCOrphans(f.mem.ReferencedMediaIDs)
	}
}

func (f *FileSessionStore) persistLocked() {
	if f.path == "" {
		return
	}
	f.mem.mu.RLock()
	records := make([]persistedSessionRecord, 0, len(f.mem.sessions))
	for _, sess := range f.mem.sessions {
		records = append(records, persistedSessionRecord{
			ID:              sess.ID,
			OwnerID:         sess.OwnerID,
			PetInstanceID:   sess.PetInstanceID,
			Title:           sess.Title,
			Model:           sess.Model,
			Strategy:        sess.Strategy,
			Policy:          sess.Policy,
			AdvancedMode:    sess.AdvancedMode,
			ActiveDomains:   sortedDomains(sess.ActiveDomains),
			Messages:        ToStoredMessages(sess.Messages),
			AttachedContext: cloneAttachedSessionLog(sess.AttachedContext),
			CreatedAt:       sess.CreatedAt,
			UpdatedAt:       sess.UpdatedAt,
		})
	}
	f.mem.mu.RUnlock()

	sort.Slice(records, func(i, j int) bool {
		return records[i].UpdatedAt.After(records[j].UpdatedAt)
	})
	if len(records) > f.maxSize {
		records = records[:f.maxSize]
	}

	// 最多为最近 DefaultMaxPersistedAttachedContents（8）个分析会话持久化内联 Content，
	// 超过水位的旧分析会话在落盘副本中裁剪 Content 并置 ContentEvicted = true。
	persistedAttached := 0
	for i := range records {
		if records[i].AttachedContext == nil || records[i].AttachedContext.Content == "" {
			continue
		}
		persistedAttached++
		if persistedAttached > DefaultMaxPersistedAttachedContents {
			records[i].AttachedContext.Content = ""
			records[i].AttachedContext.ContentEvicted = true
		}
	}

	payload, err := json.MarshalIndent(persistedSessionsFile{
		Version:  1,
		Sessions: records,
	}, "", "  ")
	if err != nil {
		if f.logger != nil {
			f.logger.Warn("assistant sessions: marshal failed: %v", err)
		}
		return
	}

	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		if f.logger != nil {
			f.logger.Warn("assistant sessions: mkdir %s failed: %v", dir, err)
		}
		return
	}
	if err := fsutil.AtomicWrite(f.path, payload, 0o600); err != nil {
		if f.logger != nil {
			f.logger.Warn("assistant sessions: atomic write failed: %v", err)
		}
	}
}

// GetOrCreate fetches an existing session or creates and persists a new one.
// 当创建新会话触发满额 LRU 淘汰时，先在持锁下原子落盘最新会话表，再释放锁执行 GC，
// 避免重启后 assistant-sessions.json 与 assistant-media/ 不一致。
func (f *FileSessionStore) GetOrCreate(id string) *Session {
	f.mu.Lock()
	sess, evictedIDs := f.mem.getOrCreateWithEvicted(id, false)
	if len(evictedIDs) > 0 {
		f.persistLocked()
	}
	var ms *MediaStore
	if len(evictedIDs) > 0 && f.media != nil {
		ms = f.media
	}
	var hook func([]string)
	if len(evictedIDs) > 0 {
		hook = f.evictHook
	}
	f.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(f.ReferencedMediaIDs)
	}
	if hook != nil {
		hook(evictedIDs)
	}
	return sess
}

// Get returns a defensive copy of the session by ID.
func (f *FileSessionStore) Get(id string) (*Session, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.Get(id)
}

// Save stores the updated session in memory and atomically persists to disk.
func (f *FileSessionStore) Save(sess *Session) {
	f.mu.Lock()
	evictedIDs := f.mem.saveWithEvicted(sess, false)
	f.persistLocked()
	ms := f.media
	var hook func([]string)
	if len(evictedIDs) > 0 {
		hook = f.evictHook
	}
	f.mu.Unlock()
	if ms != nil {
		ms.GCOrphans(f.ReferencedMediaIDs)
	}
	if hook != nil {
		hook(evictedIDs)
	}
}

// Delete removes the session and atomically persists the updated file.
func (f *FileSessionStore) Delete(id string) bool {
	f.mu.Lock()
	deleted := f.mem.Delete(id)
	if deleted {
		f.persistLocked()
	}
	ms := f.media
	f.mu.Unlock()
	if deleted && ms != nil {
		ms.GCOrphans(f.ReferencedMediaIDs)
	}
	return deleted
}

// List returns session summaries sorted by UpdatedAt descending.
func (f *FileSessionStore) List() []SessionSummary {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.List()
}

// ListByOwner 返回指定 owner 可见的持久化会话摘要。
func (f *FileSessionStore) ListByOwner(ownerID string) []SessionSummary {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.ListByOwner(ownerID)
}

// ListByOwnerAndPet 返回指定 owner 与可选 petInstanceID 可见的持久化会话摘要。
func (f *FileSessionStore) ListByOwnerAndPet(ownerID, petInstanceID string) []SessionSummary {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.ListByOwnerAndPet(ownerID, petInstanceID)
}
