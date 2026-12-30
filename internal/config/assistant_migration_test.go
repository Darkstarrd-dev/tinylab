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
  exposureStrategy: full
  approvalPolicy: read-only
  maxSteps: 24
  advancedMode:
    enabled: true
    shell: bash
  model: openai/gpt-4o
  enabled: true
  debug: true
  spritesheetPath: C:\sprites\old.png
  spritesheetFps: 10
  actions:
    - name: idle
      spritesheetPath: C:\sprites\idle.png
      cols: 4
      rows: 2
      frameStart: 0
      frameEnd: 7
      fps: 8
  presets:
    - name: default
      actions:
        - name: idle
          spritesheetPath: C:\sprites\idle.png
`
	if err := os.WriteFile(path, []byte(legacyYAML), 0644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load legacy config failed: %v", err)
	}
	if cfg.Assistant.ExposureStrategy != "full" || cfg.Assistant.ApprovalPolicy != "read-only" || cfg.Assistant.MaxSteps != 24 {
		t.Fatalf("expected active assistant fields preserved, got %+v", cfg.Assistant)
	}
	if !cfg.Assistant.AdvancedMode.Enabled || cfg.Assistant.AdvancedMode.Shell != "bash" {
		t.Fatalf("expected advancedMode preserved, got %+v", cfg.Assistant.AdvancedMode)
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
	for _, legacyKey := range []string{"model", "enabled", "debug", "spritesheetPath", "spritesheetFps", "actions", "presets"} {
		if _, exists := am[legacyKey]; exists {
			t.Errorf("legacy key assistant.%s was not stripped after migration", legacyKey)
		}
	}
}

func TestLoad_LegacyAssistantMigrationStillRejectsUnknownFields(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "top-level typo alongside legacy actions",
			yaml: "portt: 20128\nassistant:\n  actions:\n    - name: idle\n",
		},
		{
			name: "unknown assistant key alongside legacy actions",
			yaml: "port: 20128\nassistant:\n  unknownKey: 123\n  actions:\n    - name: idle\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0644); err != nil {
				t.Fatalf("write config: %v", err)
			}
			if _, err := Load(path); err == nil {
				t.Fatalf("expected strict decode error for %s, got nil", tc.name)
			}
		})
	}
}
