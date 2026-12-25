package assistant

import (
	"sort"
	"sync"
	"time"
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
	MessageCount  int       `json:"messageCount"`
	ActiveDomains []string  `json:"activeDomains,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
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
