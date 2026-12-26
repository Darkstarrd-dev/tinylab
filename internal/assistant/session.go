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
	ID            string          `json:"id"`
	Model         string          `json:"model,omitempty"`
	Strategy      string          `json:"strategy,omitempty"`
	Policy        string          `json:"policy,omitempty"`
	ActiveDomains map[string]bool `json:"-"`
	Messages      []LLMMessage    `json:"messages"`
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

// SessionSummary is a lightweight listing view of a Session.
type SessionSummary struct {
	ID            string    `json:"id"`
	Model         string    `json:"model,omitempty"`
	Strategy      string    `json:"strategy,omitempty"`
	Policy        string    `json:"policy,omitempty"`
	FirstMessage  string    `json:"firstMessage,omitempty"`
	MessageCount  int       `json:"messageCount"`
	ActiveDomains []string  `json:"activeDomains,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

const maxFirstMessageRunes = 60

// extractFirstMessage 返回首条用户消息的脱敏单行截断摘要，供历史列表展示。
func extractFirstMessage(msgs []LLMMessage) string {
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		clean := strings.TrimSpace(logredact.RedactText(m.Content))
		if clean == "" {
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

// SessionDetail is a full read-only snapshot of a Session.
type SessionDetail struct {
	SessionSummary
	Messages []LLMMessage `json:"messages"`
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
	mu       sync.RWMutex
	maxSize  int
	sessions map[string]*Session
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

func cloneSession(s *Session) *Session {
	if s == nil {
		return nil
	}
	cp := &Session{
		ID:            s.ID,
		Model:         s.Model,
		Strategy:      s.Strategy,
		Policy:        s.Policy,
		ActiveDomains: make(map[string]bool, len(s.ActiveDomains)),
		Messages:      make([]LLMMessage, len(s.Messages)),
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
	}
	for k, v := range s.ActiveDomains {
		cp.ActiveDomains[k] = v
	}
	for i, m := range s.Messages {
		mCopy := m
		if len(m.ToolCalls) > 0 {
			mCopy.ToolCalls = append([]LLMToolCall(nil), m.ToolCalls...)
		}
		cp.Messages[i] = mCopy
	}
	return cp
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		id = newRandomID("sess")
	}
	if existing, ok := s.sessions[id]; ok {
		return cloneSession(existing)
	}
	now := time.Now()
	sess := &Session{
		ID:            id,
		ActiveDomains: map[string]bool{},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	s.evictIfFullLocked()
	s.sessions[id] = cloneSession(sess)
	return sess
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
	if sess == nil || sess.ID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := cloneSession(sess)
	cp.UpdatedAt = time.Now()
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
	}
	if _, exists := s.sessions[cp.ID]; !exists {
		s.evictIfFullLocked()
	}
	s.sessions[cp.ID] = cp
}

// Delete removes a session by ID.
func (s *MemorySessionStore) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[id]; !ok {
		return false
	}
	delete(s.sessions, id)
	return true
}

// List returns session summaries sorted by UpdatedAt descending.
func (s *MemorySessionStore) List() []SessionSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SessionSummary, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, SessionSummary{
			ID:            sess.ID,
			Model:         sess.Model,
			Strategy:      sess.Strategy,
			Policy:        sess.Policy,
			FirstMessage:  extractFirstMessage(sess.Messages),
			MessageCount:  len(sess.Messages),
			ActiveDomains: sortedDomains(sess.ActiveDomains),
			CreatedAt:     sess.CreatedAt,
			UpdatedAt:     sess.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func (s *MemorySessionStore) evictIfFullLocked() {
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
	}
}

// persistedSessionRecord 是落盘 JSON 的单条会话结构（含 ActiveDomains 数组以支持跨重启恢复）。
type persistedSessionRecord struct {
	ID            string       `json:"id"`
	Model         string       `json:"model,omitempty"`
	Strategy      string       `json:"strategy,omitempty"`
	Policy        string       `json:"policy,omitempty"`
	ActiveDomains []string     `json:"activeDomains,omitempty"`
	Messages      []LLMMessage `json:"messages"`
	CreatedAt     time.Time    `json:"createdAt"`
	UpdatedAt     time.Time    `json:"updatedAt"`
}

type persistedSessionsFile struct {
	Version  int                      `json:"version"`
	Sessions []persistedSessionRecord `json:"sessions"`
}

// FileSessionStore 基于原子写 JSON 文件持久化 Assistant 会话历史，
// 保留最近 maxSize（默认 64）个会话、每会话最多 120 条消息。
type FileSessionStore struct {
	mu      sync.RWMutex
	path    string
	logger  *console.Logger
	mem     *MemorySessionStore
	maxSize int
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
			ID:            rec.ID,
			Model:         rec.Model,
			Strategy:      rec.Strategy,
			Policy:        rec.Policy,
			ActiveDomains: doms,
			Messages:      rec.Messages,
			CreatedAt:     rec.CreatedAt,
			UpdatedAt:     rec.UpdatedAt,
		}
		f.mem.mu.Lock()
		if _, exists := f.mem.sessions[sess.ID]; !exists {
			f.mem.evictIfFullLocked()
		}
		f.mem.sessions[sess.ID] = cloneSession(sess)
		f.mem.mu.Unlock()
	}
	if recoveredFromTmp {
		_ = fsutil.AtomicWrite(f.path, data, 0o600)
	}
	f.cleanupPendingTmps()
}

func (f *FileSessionStore) persistLocked() {
	if f.path == "" {
		return
	}
	f.mem.mu.RLock()
	records := make([]persistedSessionRecord, 0, len(f.mem.sessions))
	for _, sess := range f.mem.sessions {
		records = append(records, persistedSessionRecord{
			ID:            sess.ID,
			Model:         sess.Model,
			Strategy:      sess.Strategy,
			Policy:        sess.Policy,
			ActiveDomains: sortedDomains(sess.ActiveDomains),
			Messages:      sess.Messages,
			CreatedAt:     sess.CreatedAt,
			UpdatedAt:     sess.UpdatedAt,
		})
	}
	f.mem.mu.RUnlock()

	sort.Slice(records, func(i, j int) bool {
		return records[i].UpdatedAt.After(records[j].UpdatedAt)
	})
	if len(records) > f.maxSize {
		records = records[:f.maxSize]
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
func (f *FileSessionStore) GetOrCreate(id string) *Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	sess := f.mem.GetOrCreate(id)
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
	defer f.mu.Unlock()
	f.mem.Save(sess)
	f.persistLocked()
}

// Delete removes the session and atomically persists the updated file.
func (f *FileSessionStore) Delete(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	deleted := f.mem.Delete(id)
	if deleted {
		f.persistLocked()
	}
	return deleted
}

// List returns session summaries sorted by UpdatedAt descending.
func (f *FileSessionStore) List() []SessionSummary {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.mem.List()
}
