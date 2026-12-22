package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalEnginesLegacyConfigIsInert(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	legacy := []byte("port: 20128\nproviders: []\ncombos: []\n")
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("legacy config must still load: %v", err)
	}
	if len(cfg.LocalEngines.Engines) != 0 {
		t.Fatalf("legacy config gained engines: %+v", cfg.LocalEngines.Engines)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "localEngines:") {
		t.Fatalf("empty localEngines section was persisted:\n%s", data)
	}
}

func TestLocalEnginesCanonicalRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	input := []byte(`localEngines:
  enabled: true
  engines:
    infernix:
      executable: C:/fake/infernix.exe
      workingDir: C:/fake
      providerId: infernix
      exclusiveGroup: gpu0
      host: 127.0.0.1
      port: 19091
      env:
        MODE: test
      healthCheck:
        type: http
        path: /health
        timeoutSec: 2
        intervalMs: 50
        expectedStatus: 204
      allowedOverrides: ["--model"]
      profiles:
        default:
          args: ["--host", "127.0.0.1"]
      requiredPaths: ["C:/fake/model"]
      startTimeoutSec: 9
`)
	if err := os.WriteFile(path, input, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.LocalEngines.Enabled {
		t.Fatal("localEngines.enabled did not round-trip")
	}
	spec := cfg.LocalEngines.Engines["infernix"]
	if spec.Executable != "C:/fake/infernix.exe" || spec.Port != 19091 || spec.ProviderID != "infernix" {
		t.Fatalf("engine did not round-trip: %+v", spec)
	}
	if spec.HealthCheck.Type != "http" || spec.HealthCheck.Path != "/health" || spec.HealthCheck.ExpectedStatus != 204 {
		t.Fatalf("health check did not round-trip: %+v", spec.HealthCheck)
	}
	if len(spec.Profiles) != 1 || len(spec.Profiles["default"].Args) != 2 {
		t.Fatalf("profiles did not round-trip: %+v", spec.Profiles)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.LocalEngines.Engines) != 1 {
		t.Fatalf("round-trip lost engines: %+v", reloaded.LocalEngines.Engines)
	}
}

func TestLocalEnginesAcceptsSequenceAndDirectMapForms(t *testing.T) {
	tests := map[string]string{
		"direct map": `localEngines:
  fake:
    executable: C:/fake/fake.exe
    port: 19092
`,
		"sequence": `localEngines:
  - id: fake
    executable: C:/fake/fake.exe
    port: 19092
    profiles:
      - name: default
        args: ["--fake"]
`,
		"direct map with enabled as an engine id": `localEngines:
  enabled:
    executable: C:/fake/fake.exe
    port: 19092
`,
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			engineID := "fake"
			if name == "direct map with enabled as an engine id" {
				engineID = "enabled"
			}
			spec, ok := cfg.LocalEngines.Engines[engineID]
			if !ok || spec.Port != 19092 {
				t.Fatalf("engine not normalized: %+v", cfg.LocalEngines.Engines)
			}
			if spec.Host != "127.0.0.1" || spec.StartTimeoutSec != DefaultLocalEngineStartTimeoutSec {
				t.Fatalf("defaults not applied: %+v", spec)
			}
		})
	}
}

func TestLocalEnginesStrictValidation(t *testing.T) {
	tests := map[string]string{
		"unknown field": `localEngines:
  engines:
    fake:
      executable: C:/fake/fake.exe
      port: 19092
      typo: true
`,
		"non loopback": `localEngines:
  engines:
    fake:
      executable: C:/fake/fake.exe
      host: 0.0.0.0
      port: 19092
`,
		"missing port": `localEngines:
  engines:
    fake:
      executable: C:/fake/fake.exe
`,
		"bad override": `localEngines:
  engines:
    fake:
      executable: C:/fake/fake.exe
      port: 19092
      allowedOverrides: ["--model=value"]
`,
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("expected strict localEngines validation error")
			}
		})
	}
}
