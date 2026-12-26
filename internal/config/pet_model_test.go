package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPetConfigModelYAMLRoundTrip(t *testing.T) {
	orig := PetConfig{
		Enabled: true,
		PetID:   DefaultBuiltinID,
		Model:   "openai/gpt-4o-mini",
		Size:    180,
	}
	data, err := yaml.Marshal(&orig)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var decoded PetConfig
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if decoded.Model != orig.Model {
		t.Fatalf("decoded.Model=%q, want %q", decoded.Model, orig.Model)
	}

	// 空值 omitempty，兼容旧配置
	emptyCfg := PetConfig{Enabled: false}
	emptyYAML, err := yaml.Marshal(&emptyCfg)
	if err != nil {
		t.Fatalf("marshal empty failed: %v", err)
	}
	var decodedEmpty PetConfig
	if err := yaml.Unmarshal(emptyYAML, &decodedEmpty); err != nil {
		t.Fatalf("unmarshal empty failed: %v", err)
	}
	if decodedEmpty.Model != "" {
		t.Fatalf("expected empty model, got %q", decodedEmpty.Model)
	}
}
