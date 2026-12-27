package localtools

import (
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type refLock struct {
	mu   sync.Mutex
	refs int
}

// FileMutationQueue serializes concurrent mutations (local_edit, local_write)
// targeting the same canonical physical file path while allowing parallel
// writes to different files. Idle locks are automatically garbage-collected
// when their reference count drops to zero.
type FileMutationQueue struct {
	mu    sync.Mutex
	locks map[string]*refLock
}

// NewFileMutationQueue constructs an empty FileMutationQueue.
func NewFileMutationQueue() *FileMutationQueue {
	return &FileMutationQueue{
		locks: make(map[string]*refLock),
	}
}

func normalizeLockKey(canonicalPath string) string {
	clean := filepath.Clean(canonicalPath)
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

// WithLock acquires the exclusive lock for canonicalPath, runs fn, and releases
// the lock (evicting the entry when no waiters remain).
func (q *FileMutationQueue) WithLock(canonicalPath string, fn func() error) error {
	if q == nil {
		return fn()
	}
	key := normalizeLockKey(canonicalPath)

	q.mu.Lock()
	rl, ok := q.locks[key]
	if !ok {
		rl = &refLock{}
		q.locks[key] = rl
	}
	rl.refs++
	q.mu.Unlock()

	rl.mu.Lock()
	defer func() {
		rl.mu.Unlock()
		q.mu.Lock()
		rl.refs--
		if rl.refs <= 0 {
			delete(q.locks, key)
		}
		q.mu.Unlock()
	}()

	return fn()
}

// ActiveLockCount returns the number of currently tracked path locks (for tests).
func (q *FileMutationQueue) ActiveLockCount() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.locks)
}
