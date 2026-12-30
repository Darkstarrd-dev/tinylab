package pet

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryStoreLifecycleAndBounds(t *testing.T) {
	dir := t.TempDir()
	ms := NewMemoryStore(dir)

	// 1. 不存在时返回合法空结构
	empty, err := ms.Load("default")
	if err != nil {
		t.Fatalf("Load missing failed: %v", err)
	}
	if empty.Version != 1 || empty.InstanceID != "default" || len(empty.Relations) != 0 || len(empty.RecentMemories) != 0 {
		t.Fatalf("unexpected empty memory: %+v", empty)
	}

	// 2. 拒绝非法 ID / 路径遍历
	for _, badID := range []string{"", "../evil", "a/b", "a\\b", "bad space", strings.Repeat("x", 65)} {
		if _, err := ms.Load(badID); !errors.Is(err, ErrBadInstanceID) {
			t.Fatalf("Load(%q) expected ErrBadInstanceID, got %v", badID, err)
		}
		if _, err := ms.Save(badID, empty); !errors.Is(err, ErrBadInstanceID) {
			t.Fatalf("Save(%q) expected ErrBadInstanceID, got %v", badID, err)
		}
		if _, err := ms.Reset(badID); !errors.Is(err, ErrBadInstanceID) {
			t.Fatalf("Reset(%q) expected ErrBadInstanceID, got %v", badID, err)
		}
	}

	// 3. 原子写入与上限保护（>16 KiB 自动裁旧条目）
	mem := EmptyMemory("pet_alpha-1")
	mem.Relations["peer-1"] = PetRelation{
		TargetID:     "peer-1",
		TargetName:   "薄荷喵",
		Affinity:     250, // 应夹紧到 100
		Label:        "挚友",
		Interactions: 4,
		UpdatedAt:    1000,
	}
	for i := 0; i < 40; i++ {
		mem.LongTermNotes = append(mem.LongTermNotes, fmt.Sprintf("长期要点-%02d: %s", i, strings.Repeat("记", 120)))
		mem.RecentMemories = append(mem.RecentMemories, PetMemoryEntry{
			ID:        fmt.Sprintf("m-%02d", i),
			PeerID:    "peer-1",
			PeerName:  "薄荷喵",
			Summary:   fmt.Sprintf("第%02d次聊天：%s", i, strings.Repeat("忆", 220)),
			CreatedAt: int64(1000 + i),
		})
	}
	saved, err := ms.Save("pet_alpha-1", mem)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if saved.Relations["peer-1"].Affinity != 100 {
		t.Fatalf("expected affinity clamped to 100, got %d", saved.Relations["peer-1"].Affinity)
	}
	if len(saved.LongTermNotes) > MaxPetSummaryBullets {
		t.Fatalf("longTermNotes exceeded cap: %d", len(saved.LongTermNotes))
	}
	if len(saved.RecentMemories) > MaxPetMemoryEntries {
		t.Fatalf("recentMemories exceeded cap: %d", len(saved.RecentMemories))
	}

	filePath := filepath.Join(ms.Root(), "pet_alpha-1.json")
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > MaxPetMemoryBytes {
		t.Fatalf("persisted memory file exceeded 16 KiB: %d bytes", info.Size())
	}

	// 4. 读取校验 + Reset 清空
	loaded, err := ms.Load("pet_alpha-1")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Relations["peer-1"].TargetName != "薄荷喵" {
		t.Fatalf("unexpected reloaded relation: %+v", loaded.Relations)
	}
	resetMem, err := ms.Reset("pet_alpha-1")
	if err != nil {
		t.Fatalf("Reset failed: %v", err)
	}
	if len(resetMem.Relations) != 0 || len(resetMem.LongTermNotes) != 0 || len(resetMem.RecentMemories) != 0 {
		t.Fatalf("expected empty memory after Reset, got %+v", resetMem)
	}
	afterReset, err := ms.Load("pet_alpha-1")
	if err != nil || len(afterReset.Relations) != 0 {
		t.Fatalf("expected persisted empty memory after Reset: mem=%+v err=%v", afterReset, err)
	}

	// 5. Delete 幂等
	if err := ms.Delete("pet_alpha-1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if err := ms.Delete("pet_alpha-1"); err != nil {
		t.Fatalf("second Delete should be idempotent, got %v", err)
	}
}
