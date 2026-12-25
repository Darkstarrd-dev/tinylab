package config

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLoad_MigratesLegacyAssistantPetFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	legacyYAML := `port: 20128
assistant:
  model: openai/gpt-4o
  enabled: true
  debug: true
  actions:
    - name: idle
      spritesheetPath: C:\sprites\idle.png
      cols: 4
      rows: 2
      frameStart: 0
      frameEnd: 7
      fps: 8
`
	if err := os.WriteFile(path, []byte(legacyYAML), 0644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load legacy config failed: %v", err)
	}
	if len(cfg.Assistant.Actions) != 1 || cfg.Assistant.Actions[0].Name != "idle" {
		t.Fatalf("expected assistant.actions preserved, got %+v", cfg.Assistant.Actions)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migrated config: %v", err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		t.Fatalf("unmarshal migrated yaml: %v", err)
	}
	am, _ := root["assistant"].(map[string]any)
	for _, legacyKey := range []string{"model", "enabled", "debug"} {
		if _, exists := am[legacyKey]; exists {
			t.Errorf("legacy key assistant.%s was not stripped after migration", legacyKey)
		}
	}
}
