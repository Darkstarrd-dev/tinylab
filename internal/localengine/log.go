package localengine

import (
	"sync"
	"time"
)

// BoundedLog is a concurrency-safe ring. Entries returns oldest first and
// never exposes the ring's backing array to callers.
type BoundedLog struct {
	mu       sync.Mutex
	capacity int
	entries  []LogEntry
	next     int
}

func NewBoundedLog(capacity int) *BoundedLog {
	if capacity <= 0 {
		capacity = 1
	}
	return &BoundedLog{capacity: capacity}
}

func (l *BoundedLog) Append(entry LogEntry) {
	if l == nil {
		return
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) < l.capacity {
		l.entries = append(l.entries, entry)
		return
	}
	l.entries[l.next] = entry
	l.next = (l.next + 1) % l.capacity
}

func (l *BoundedLog) Entries() []LogEntry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) < l.capacity {
		out := make([]LogEntry, len(l.entries))
		copy(out, l.entries)
		return out
	}
	out := make([]LogEntry, 0, len(l.entries))
	for i := range len(l.entries) {
		out = append(out, l.entries[(l.next+i)%len(l.entries)])
	}
	return out
}
