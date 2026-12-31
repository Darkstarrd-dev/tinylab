package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPetConfigLegacyWindowFieldsStrippedAndMigrated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// 旧配置包含已退役的 outsideWindow / anchor 以及旧单 Pet 字段
	legacyYAML := []byte(`port: 20128
pet:
  enabled: true
  visible: true
  outsideWindow: true
  anchor:
    x: 100
    y: 200
  petId: builtin-neko
  model: alpha/gpt-4o-mini
  size: 240
`)
	if err := os.WriteFile(path, legacyYAML, 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("expected legacy pet config to migrate cleanly, got error: %v", err)
	}

	// 验证旧字段被剥离并回写
	rewritten, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rewritten)
	if strings.Contains(text, "outsideWindow") || strings.Contains(text, "anchor:") {
		t.Fatalf("expected deprecated pet fields stripped from disk, got:\n%s", text)
	}

	// 验证平滑无损迁移至 Instances[0]，且废弃内置 ID builtin-neko 自动迁移为 DefaultBuiltinID
	if DefaultBuiltinID != "builtin-neko-ojousama" {
		t.Fatalf("expected DefaultBuiltinID=builtin-neko-ojousama, got %q", DefaultBuiltinID)
	}
	if cfg.Pet.StageMode != PetStageModeGround {
		t.Fatalf("expected default stageMode=ground, got %q", cfg.Pet.StageMode)
	}
	if cfg.Pet.Social.AutonomousEnabled {
		t.Fatal("expected autonomousEnabled to default to false")
	}
	if cfg.Pet.Social.CooldownSec != DefaultSocialCooldownSec || cfg.Pet.Social.MaxTurns != DefaultSocialMaxTurns || cfg.Pet.Social.MemoryCompactAt != DefaultMemoryCompactAt {
		t.Fatalf("unexpected social defaults: %+v", cfg.Pet.Social)
	}
	if len(cfg.Pet.Instances) != 1 {
		t.Fatalf("expected 1 migrated instance, got %d", len(cfg.Pet.Instances))
	}
	primary := cfg.Pet.Instances[0]
	if primary.ID != DefaultPetInstanceID || !primary.IsPrimary || !primary.IsHarnessEnabled() {
		t.Fatalf("unexpected migrated primary flags: %+v", primary)
	}
	if primary.PetID != DefaultBuiltinID || primary.Model != "alpha/gpt-4o-mini" || primary.Size != 240 {
		t.Fatalf("legacy single-pet fields lost/unmigrated during migration: %+v", primary)
	}
	if cfg.Pet.PetID != DefaultBuiltinID || cfg.Pet.Model != "alpha/gpt-4o-mini" || cfg.Pet.Size != 240 {
		t.Fatalf("top-level mirror fields mismatch: %+v", cfg.Pet)
	}
}

func TestPetConfigLegacyBuiltinIDMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	legacyYAML := []byte(`port: 20128
pet:
  enabled: true
  petId: builtin-tinylab
  instances:
    - id: default
      petId: builtin-tinylab
      isPrimary: true
    - id: second
      petId: builtin-neko
    - id: custom-keep
      petId: 11111111-2222-3333-4444-555555555555
`)
	if err := os.WriteFile(path, legacyYAML, 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if cfg.Pet.PetID != DefaultBuiltinID {
		t.Fatalf("expected top-level petId migrated to %q, got %q", DefaultBuiltinID, cfg.Pet.PetID)
	}
	if cfg.Pet.Instances[0].PetID != DefaultBuiltinID {
		t.Fatalf("expected builtin-tinylab migrated to %q, got %q", DefaultBuiltinID, cfg.Pet.Instances[0].PetID)
	}
	if cfg.Pet.Instances[1].PetID != DefaultBuiltinID {
		t.Fatalf("expected builtin-neko migrated to %q, got %q", DefaultBuiltinID, cfg.Pet.Instances[1].PetID)
	}
	if cfg.Pet.Instances[2].PetID != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("custom UUID petId must not be altered, got %q", cfg.Pet.Instances[2].PetID)
	}
}

func TestPetConfigUnknownFieldStillErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	badYAML := []byte(`port: 20128
pet:
  enabled: true
  unknownTypo: 1
`)
	if err := os.WriteFile(path, badYAML, 0644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected strict YAML error for pet.unknownTypo")
	}
	if !strings.Contains(err.Error(), "unknownTypo") {
		t.Fatalf("expected error mentioning unknownTypo, got: %v", err)
	}
}

func TestFinalizePetConfigClampingAndPrimaryMirror(t *testing.T) {
	f := false
	tr := PetTraits{Liveliness: 2.5, Aggression: -0.4, Sociability: 0, Caution: 0.8}
	p := PetConfig{
		StageMode: "INVALID",
		Social: PetSocialConfig{
			CooldownSec:     5,
			MaxTurns:        99,
			MemoryCompactAt: 1,
		},
		Instances: []PetInstanceConfig{
			{ID: "bad id/1!", PetID: "", Name: strings.Repeat("猫", 30), Size: 999, Traits: &tr, CombatArchetype: "UNKNOWN"},
			{ID: "second", PetID: "builtin-neko", IsPrimary: true, Size: 20, Model: "beta/model", Enabled: &f},
			{ID: "second", PetID: "builtin-tinylab", IsPrimary: true, Size: 150},
		},
	}
	FinalizePetConfig(&p)

	if p.StageMode != PetStageModeGround {
		t.Fatalf("stageMode clamp failed: %q", p.StageMode)
	}
	if p.Social.CooldownSec != 30 || p.Social.MaxTurns != 6 || p.Social.MemoryCompactAt != 6 {
		t.Fatalf("social clamps failed: %+v", p.Social)
	}
	// ID 去重合法化
	if p.Instances[0].ID != "badid1" || p.Instances[1].ID != "second" || p.Instances[2].ID != "second-2" {
		t.Fatalf("unexpected sanitized IDs: %q, %q, %q", p.Instances[0].ID, p.Instances[1].ID, p.Instances[2].ID)
	}
	// 昵称截断 <= 24 rune
	if len([]rune(p.Instances[0].Name)) != MaxPetInstanceNameRunes {
		t.Fatalf("expected truncated name len 24, got %d", len([]rune(p.Instances[0].Name)))
	}
	// Traits 夹紧且保留显式 0
	if p.Instances[0].Traits.Liveliness != 1 || p.Instances[0].Traits.Aggression != 0 ||
		p.Instances[0].Traits.Sociability != 0 || p.Instances[0].Traits.Caution != 0.8 {
		t.Fatalf("unexpected clamped traits: %+v", p.Instances[0].Traits)
	}
	// 唯一主实例 & harness 默认权限
	primaryCount := 0
	for _, inst := range p.Instances {
		if inst.IsPrimary {
			primaryCount++
		}
	}
	if primaryCount != 1 || !p.Instances[1].IsPrimary {
		t.Fatalf("expected exactly one primary at index 1, got %+v", p.Instances)
	}
	if p.Instances[0].IsHarnessEnabled() || !p.Instances[1].IsHarnessEnabled() || p.Instances[2].IsHarnessEnabled() {
		t.Fatalf("unexpected default harnessEnabled flags: %v, %v, %v",
			p.Instances[0].IsHarnessEnabled(), p.Instances[1].IsHarnessEnabled(), p.Instances[2].IsHarnessEnabled())
	}
	// 顶层兼容字段镜像主实例（废弃内置 ID 已迁移至 DefaultBuiltinID）
	if p.PetID != DefaultBuiltinID || p.Model != "beta/model" || p.Size != PetSizeMin {
		t.Fatalf("top-level mirror mismatch: %+v", p)
	}

	// 保存回读一致性
	dir := t.TempDir()
	savePath := filepath.Join(dir, "config.yaml")
	cfg := DefaultConfig()
	cfg.Pet = p
	if err := Save(savePath, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(savePath)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if len(reloaded.Pet.Instances) != 3 || reloaded.Pet.Instances[1].ID != "second" || reloaded.Pet.PetID != DefaultBuiltinID {
		t.Fatalf("round-trip mismatch: %+v", reloaded.Pet)
	}
}
