package pet

import (
	"encoding/json"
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

	"github.com/tinylab/tinylab/internal/fsutil"
)

const (
	// MaxPetMemoryBytes caps a single pet instance's memory JSON at 16 KiB.
	MaxPetMemoryBytes = 16 * 1024
	// MaxPetMemoryEntries caps recent raw memory entries per instance.
	MaxPetMemoryEntries = 32
	// MaxPetSummaryBullets caps compacted long-term notes per instance.
	MaxPetSummaryBullets = 8
	// MaxPetRelations caps tracked peer relations per instance.
	MaxPetRelations = 32

	maxMemorySummaryRunes = 180
	maxMemoryNoteRunes    = 240
	maxMemoryNameRunes    = 24
	maxMemoryLabelRunes   = 16
	maxMemoryEntryIDLen   = 64
)

var (
	instanceIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// ErrBadInstanceID signals an invalid or unsafe pet instance ID.
	ErrBadInstanceID = errors.New("invalid pet instance id")
)

// PetRelation stores one pet's directional impression of another peer instance.
type PetRelation struct {
	TargetID     string `json:"targetId"`
	TargetName   string `json:"targetName,omitempty"`
	Affinity     int    `json:"affinity"` // -100 .. +100
	Label        string `json:"label,omitempty"`
	Interactions int    `json:"interactions"`
	UpdatedAt    int64  `json:"updatedAt"`
}

// PetMemoryEntry stores a concise single-line memory from a social interaction.
type PetMemoryEntry struct {
	ID            string `json:"id"`
	PeerID        string `json:"peerId,omitempty"`
	PeerName      string `json:"peerName,omitempty"`
	Summary       string `json:"summary"`
	RelationDelta int    `json:"relationDelta,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
}

// PetMemoryFile is the persisted per-instance memory payload at
// {petsDir}/memory/<instanceId>.json.
type PetMemoryFile struct {
	Version         int                    `json:"version"` // 1
	InstanceID      string                 `json:"instanceId"`
	Relations       map[string]PetRelation `json:"relations"`
	LongTermNotes   []string               `json:"longTermNotes"`
	RecentMemories  []PetMemoryEntry       `json:"recentMemories"`
	LastCompactedAt int64                  `json:"lastCompactedAt,omitempty"`
	UpdatedAt       int64                  `json:"updatedAt"`
}

// MemoryStore manages bounded, atomically written JSON memory files under
// {petsDir}/memory/.
type MemoryStore struct {
	mu   sync.Mutex
	root string // {petsDir}/memory
}

// NewMemoryStore constructs a MemoryStore backed by {petsDir}/memory.
func NewMemoryStore(petsDir string) *MemoryStore {
	return &MemoryStore{root: filepath.Join(petsDir, "memory")}
}

// Root returns the backing memory directory path.
func (m *MemoryStore) Root() string { return m.root }

// IsValidInstanceID checks whether id matches ^[A-Za-z0-9_-]{1,64}$.
func IsValidInstanceID(id string) bool {
	return instanceIDRe.MatchString(id)
}

// EmptyMemory returns a freshly initialized empty PetMemoryFile for instanceID.
func EmptyMemory(instanceID string) PetMemoryFile {
	return PetMemoryFile{
		Version:        1,
		InstanceID:     instanceID,
		Relations:      map[string]PetRelation{},
		LongTermNotes:  []string{},
		RecentMemories: []PetMemoryEntry{},
	}
}

func (m *MemoryStore) resolvePath(instanceID string, mustExist bool) (string, error) {
	if !IsValidInstanceID(instanceID) {
		return "", ErrBadInstanceID
	}
	target := filepath.Join(m.root, instanceID+".json")
	if !isStrictlyInside(filepath.Clean(target), filepath.Clean(m.root)) {
		return "", ErrBadPath
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			if mustExist {
				return "", ErrNotFound
			}
			return target, nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", ErrSymlink
	}
	if !info.Mode().IsRegular() {
		return "", ErrBadPath
	}
	canonRoot, err := filepath.EvalSymlinks(m.root)
	if err != nil {
		return "", err
	}
	canonTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", err
	}
	if !isStrictlyInside(canonTarget, canonRoot) {
		return "", ErrBadPath
	}
	return canonTarget, nil
}

// Load reads instanceID's memory file. Missing files return a valid empty structure.
func (m *MemoryStore) Load(instanceID string) (PetMemoryFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !IsValidInstanceID(instanceID) {
		return PetMemoryFile{}, ErrBadInstanceID
	}
	p, err := m.resolvePath(instanceID, true)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return EmptyMemory(instanceID), nil
		}
		return PetMemoryFile{}, err
	}
	raw, err := readFileLimited(p, MaxPetMemoryBytes)
	if err != nil {
		return PetMemoryFile{}, err
	}
	var mem PetMemoryFile
	if err := json.Unmarshal(raw, &mem); err != nil {
		return PetMemoryFile{}, fmt.Errorf("invalid memory json: %w", err)
	}
	mem = normalizeMemory(instanceID, mem, mem.UpdatedAt)
	return mem, nil
}

// Save normalizes, trims to <= MaxPetMemoryBytes, and atomically writes instanceID's memory.
func (m *MemoryStore) Save(instanceID string, mem PetMemoryFile) (PetMemoryFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !IsValidInstanceID(instanceID) {
		return PetMemoryFile{}, ErrBadInstanceID
	}
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return PetMemoryFile{}, fmt.Errorf("create memory dir: %w", err)
	}
	target, err := m.resolvePath(instanceID, false)
	if err != nil {
		return PetMemoryFile{}, err
	}
	now := time.Now().UnixMilli()
	norm := normalizeMemory(instanceID, mem, now)
	encoded, norm, err := marshalBoundedMemory(norm)
	if err != nil {
		return PetMemoryFile{}, err
	}
	if err := fsutil.AtomicWrite(target, encoded, 0600); err != nil {
		return PetMemoryFile{}, fmt.Errorf("write memory file: %w", err)
	}
	return norm, nil
}

// Reset clears all relations and memories for instanceID and atomically persists the empty file.
func (m *MemoryStore) Reset(instanceID string) (PetMemoryFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !IsValidInstanceID(instanceID) {
		return PetMemoryFile{}, ErrBadInstanceID
	}
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return PetMemoryFile{}, fmt.Errorf("create memory dir: %w", err)
	}
	target, err := m.resolvePath(instanceID, false)
	if err != nil {
		return PetMemoryFile{}, err
	}
	empty := EmptyMemory(instanceID)
	empty.UpdatedAt = time.Now().UnixMilli()
	encoded, err := json.Marshal(empty)
	if err != nil {
		return PetMemoryFile{}, err
	}
	if err := fsutil.AtomicWrite(target, encoded, 0600); err != nil {
		return PetMemoryFile{}, fmt.Errorf("reset memory file: %w", err)
	}
	return empty, nil
}

// Delete removes instanceID's persisted memory file if it exists.
func (m *MemoryStore) Delete(instanceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !IsValidInstanceID(instanceID) {
		return ErrBadInstanceID
	}
	target, err := m.resolvePath(instanceID, true)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func normalizeMemory(instanceID string, mem PetMemoryFile, updatedAt int64) PetMemoryFile {
	out := PetMemoryFile{
		Version:         1,
		InstanceID:      instanceID,
		Relations:       make(map[string]PetRelation),
		LongTermNotes:   make([]string, 0),
		RecentMemories:  make([]PetMemoryEntry, 0),
		LastCompactedAt: mem.LastCompactedAt,
		UpdatedAt:       updatedAt,
	}

	if len(mem.Relations) > 0 {
		rels := make([]PetRelation, 0, len(mem.Relations))
		for key, rel := range mem.Relations {
			tid := strings.TrimSpace(rel.TargetID)
			if tid == "" {
				tid = strings.TrimSpace(key)
			}
			if !IsValidInstanceID(tid) {
				continue
			}
			aff := rel.Affinity
			if aff < -100 {
				aff = -100
			} else if aff > 100 {
				aff = 100
			}
			inter := rel.Interactions
			if inter < 0 {
				inter = 0
			}
			rels = append(rels, PetRelation{
				TargetID:     tid,
				TargetName:   truncateRunes(rel.TargetName, maxMemoryNameRunes),
				Affinity:     aff,
				Label:        truncateRunes(rel.Label, maxMemoryLabelRunes),
				Interactions: inter,
				UpdatedAt:    rel.UpdatedAt,
			})
		}
		sort.Slice(rels, func(i, j int) bool {
			if rels[i].UpdatedAt != rels[j].UpdatedAt {
				return rels[i].UpdatedAt > rels[j].UpdatedAt
			}
			return rels[i].TargetID < rels[j].TargetID
		})
		if len(rels) > MaxPetRelations {
			rels = rels[:MaxPetRelations]
		}
		for _, r := range rels {
			out.Relations[r.TargetID] = r
		}
	}

	for _, note := range mem.LongTermNotes {
		t := truncateRunes(note, maxMemoryNoteRunes)
		if t == "" {
			continue
		}
		out.LongTermNotes = append(out.LongTermNotes, t)
	}
	if len(out.LongTermNotes) > MaxPetSummaryBullets {
		out.LongTermNotes = out.LongTermNotes[len(out.LongTermNotes)-MaxPetSummaryBullets:]
	}

	for i, entry := range mem.RecentMemories {
		summary := truncateRunes(entry.Summary, maxMemorySummaryRunes)
		if summary == "" {
			continue
		}
		id := strings.TrimSpace(entry.ID)
		if len(id) > maxMemoryEntryIDLen {
			id = id[:maxMemoryEntryIDLen]
		}
		if id == "" {
			id = fmt.Sprintf("m-%d-%d", updatedAt, i)
		}
		peerID := strings.TrimSpace(entry.PeerID)
		if peerID != "" && !IsValidInstanceID(peerID) {
			peerID = ""
		}
		out.RecentMemories = append(out.RecentMemories, PetMemoryEntry{
			ID:            id,
			PeerID:        peerID,
			PeerName:      truncateRunes(entry.PeerName, maxMemoryNameRunes),
			Summary:       summary,
			RelationDelta: entry.RelationDelta,
			CreatedAt:     entry.CreatedAt,
		})
	}
	if len(out.RecentMemories) > MaxPetMemoryEntries {
		out.RecentMemories = out.RecentMemories[len(out.RecentMemories)-MaxPetMemoryEntries:]
	}
	return out
}

func marshalBoundedMemory(mem PetMemoryFile) ([]byte, PetMemoryFile, error) {
	for {
		encoded, err := json.Marshal(mem)
		if err != nil {
			return nil, mem, err
		}
		if len(encoded) <= MaxPetMemoryBytes {
			return encoded, mem, nil
		}
		// 优先裁掉最旧的 RecentMemories，再裁旧 LongTermNotes，最后裁最旧的关系记录。
		if len(mem.RecentMemories) > 0 {
			mem.RecentMemories = mem.RecentMemories[1:]
			continue
		}
		if len(mem.LongTermNotes) > 0 {
			mem.LongTermNotes = mem.LongTermNotes[1:]
			continue
		}
		if len(mem.Relations) > 0 {
			oldestKey := ""
			var oldestAt int64
			for k, r := range mem.Relations {
				if oldestKey == "" || r.UpdatedAt < oldestAt || (r.UpdatedAt == oldestAt && k < oldestKey) {
					oldestKey = k
					oldestAt = r.UpdatedAt
				}
			}
			delete(mem.Relations, oldestKey)
			continue
		}
		return nil, mem, ErrTooLarge
	}
}
