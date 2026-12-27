package localtools

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	reOverflowFileName = regexp.MustCompile(`^shell-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.log$`)

	ErrOverflowAccessDenied = errors.New("overflow shell log not found or access denied")
)

// TruncateUTF8Bytes truncates s to at most maxBytes on a valid UTF-8 rune
// boundary without splitting multi-byte characters.
func TruncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut], true
}

// TruncateTail keeps at most maxLines trailing lines and at most maxBytes
// UTF-8 safe trailing bytes of s.
func TruncateTail(s string, maxLines, maxBytes int) (out string, truncated bool) {
	if s == "" {
		return "", false
	}
	if maxLines <= 0 {
		maxLines = MaxShellReturnLines
	}
	if maxBytes <= 0 {
		maxBytes = MaxShellReturnBytes
	}

	// Fast path when both line and byte budgets are satisfied.
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines && len(s) <= maxBytes {
		return s, false
	}

	truncated = true
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	joined := strings.Join(lines, "\n")
	if len(joined) <= maxBytes {
		return joined, true
	}

	// Trim from the front to fit maxBytes on a valid UTF-8 rune boundary.
	start := len(joined) - maxBytes
	for start < len(joined) && !utf8.ValidString(joined[start:]) {
		start++
	}
	// Prefer starting on a clean line boundary if available without losing >25% budget.
	if nl := strings.IndexByte(joined[start:], '\n'); nl >= 0 && nl < maxBytes/4 {
		start += nl + 1
	}
	return joined[start:], truncated
}

type overflowEntry struct {
	fileName  string
	fullPath  string
	ownerID   string
	sessionID string
	sizeBytes int64
	createdAt time.Time
}

// OverflowStore manages private, owner+session-scoped shell overflow logs under
// {configDir}/assistant-shell-out/ with strict disk-quota and TTL GC.
type OverflowStore struct {
	mu           sync.Mutex
	dir          string
	maxDiskBytes int64
	ttl          time.Duration
	entries      map[string]overflowEntry // fileName -> entry
}

// NewOverflowStore creates an OverflowStore. If dir is empty, overflow saving
// is disabled (Save returns "", nil).
func NewOverflowStore(dir string, maxDiskBytes int64, ttl time.Duration) *OverflowStore {
	if maxDiskBytes <= 0 {
		maxDiskBytes = DefaultOverflowMaxDiskBytes
	}
	if ttl <= 0 {
		ttl = DefaultOverflowTTL
	}
	return &OverflowStore{
		dir:          strings.TrimSpace(dir),
		maxDiskBytes: maxDiskBytes,
		ttl:          ttl,
		entries:      make(map[string]overflowEntry),
	}
}

// Dir returns the configured overflow directory (may be empty in memory-only mode).
func (s *OverflowStore) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// Save atomically writes redactedContent into a private 0600 file owned by
// (ownerID, sessionID) and returns the virtual handle "@shell-out/<fileName>".
func (s *OverflowStore) Save(ownerID, sessionID, redactedContent string) (string, error) {
	if s == nil || s.dir == "" {
		return "", nil
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	fileName := fmt.Sprintf("shell-%s.log", newUUIDv4())
	fullPath := filepath.Join(s.dir, fileName)
	data := []byte(redactedContent)
	if err := atomicWriteWorkspaceFile(fullPath, data, 0o600); err != nil {
		return "", err
	}

	s.mu.Lock()
	s.entries[fileName] = overflowEntry{
		fileName:  fileName,
		fullPath:  fullPath,
		ownerID:   ownerID,
		sessionID: sessionID,
		sizeBytes: int64(len(data)),
		createdAt: time.Now(),
	}
	s.enforceLocked()
	s.mu.Unlock()

	return VirtualShellOutPrefix + fileName, nil
}

// VerifyAccess checks that fileName is a valid overflow log belonging to the
// exact (ownerID, sessionID) pair and returns its physical path.
func (s *OverflowStore) VerifyAccess(ownerID, sessionID, fileName string) (string, error) {
	if s == nil || s.dir == "" {
		return "", ErrOverflowAccessDenied
	}
	fileName = strings.TrimSpace(fileName)
	if !reOverflowFileName.MatchString(fileName) {
		return "", ErrOverflowAccessDenied
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.entries[fileName]
	if !ok {
		return "", ErrOverflowAccessDenied
	}
	if time.Since(ent.createdAt) > s.ttl {
		_ = os.Remove(ent.fullPath)
		delete(s.entries, fileName)
		return "", ErrOverflowAccessDenied
	}
	if ent.ownerID != "" && ownerID != ent.ownerID {
		return "", ErrOverflowAccessDenied
	}
	if ent.sessionID != "" && sessionID != ent.sessionID {
		return "", ErrOverflowAccessDenied
	}
	return ent.fullPath, nil
}

// Sweep removes expired files in memory and any stale files on disk.
func (s *OverflowStore) Sweep() {
	if s == nil || s.dir == "" {
		return
	}
	s.mu.Lock()
	s.enforceLocked()
	s.mu.Unlock()

	// Also clean up orphaned files on disk older than TTL (e.g., from previous runs).
	dirEntries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > s.ttl {
			_ = os.Remove(filepath.Join(s.dir, de.Name()))
		}
	}
}

func (s *OverflowStore) enforceLocked() {
	now := time.Now()
	var active []overflowEntry
	var totalBytes int64
	for name, ent := range s.entries {
		if now.Sub(ent.createdAt) > s.ttl {
			_ = os.Remove(ent.fullPath)
			delete(s.entries, name)
			continue
		}
		active = append(active, ent)
		totalBytes += ent.sizeBytes
	}
	if totalBytes <= s.maxDiskBytes {
		return
	}
	sort.Slice(active, func(i, j int) bool {
		return active[i].createdAt.Before(active[j].createdAt)
	})
	for _, ent := range active {
		if totalBytes <= s.maxDiskBytes {
			break
		}
		_ = os.Remove(ent.fullPath)
		delete(s.entries, ent.fileName)
		totalBytes -= ent.sizeBytes
	}
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}
