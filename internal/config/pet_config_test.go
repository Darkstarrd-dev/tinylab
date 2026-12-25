package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPetConfigBackwardCompatAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	// Legacy config without `pet:` section must load cleanly with defaults
	if err := os.WriteFile(cfgPath, []byte("port: 20128\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load legacy config failed: %v", err)
	}
	if cfg.Pet.Enabled {
		t.Fatalf("expected pet.enabled default false")
	}
	if !cfg.Pet.IsVisible() {
		t.Fatalf("expected pet.visible default true")
	}
	if cfg.Pet.OutsideWindow {
		t.Fatalf("expected pet.outsideWindow default false")
	}
	if cfg.Pet.Size != PetSizeDefault {
		t.Fatalf("expected pet.size=%d, got %d", PetSizeDefault, cfg.Pet.Size)
	}
	if cfg.Pet.PetID != DefaultBuiltinID {
		t.Fatalf("expected default petId %q, got %q", DefaultBuiltinID, cfg.Pet.PetID)
	}

	// Mutate explicit values including visible=false and anchor, save & reload
	vis := false
	cfg.Pet.Enabled = true
	cfg.Pet.Visible = &vis
	cfg.Pet.OutsideWindow = true
	cfg.Pet.Size = 240
	cfg.Pet.Anchor = &PetAnchor{X: 1200, Y: 900}
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if !reloaded.Pet.Enabled || reloaded.Pet.IsVisible() || !reloaded.Pet.OutsideWindow || reloaded.Pet.Size != 240 {
		t.Fatalf("unexpected reloaded pet config: %+v", reloaded.Pet)
	}
	if reloaded.Pet.Anchor == nil || reloaded.Pet.Anchor.X != 1200 || reloaded.Pet.Anchor.Y != 900 {
		t.Fatalf("unexpected reloaded anchor: %+v", reloaded.Pet.Anchor)
	}
}
