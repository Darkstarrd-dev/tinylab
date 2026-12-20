// harness_persistence_test.go — Harness 配置层安全红线回归：
//  1. harness.token 纳入 encryptKeysCopy 静态加密（enc: 前缀落盘），
//     Load 时解密回明文；
//  2. Save 写 config.yaml 时跳过动态桥接 Provider（jethub/webhub），
//     内存配置不受影响；
//  3. finalizeConfig 对 harness 限额字段的默认填充与夹紧。
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHarnessTokenEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	encKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Security.PasswordEnabled = true
	cfg.Security.EncryptionKey = encKey
	cfg.Security.PasswordEncrypted = "irrelevant-for-this-test"
	cfg.Harness.Token = "harness-secret-token"
	cfg.Providers = []Provider{{
		ID: "p1", Prefix: "p1", BaseURL: "https://x", APIType: "openai", IsActive: true,
		Keys: []Key{{ID: "k1", Key: "sk-plaintext", Name: "K1", IsActive: true}},
	}}

	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	// 落盘内容：token 与 key 都必须是 enc: 密文，绝无明文。
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := string(data)
	if strings.Contains(onDisk, "harness-secret-token") {
		t.Fatal("harness token leaked in plaintext to config.yaml")
	}
	if strings.Contains(onDisk, "sk-plaintext") {
		t.Fatal("api key leaked in plaintext to config.yaml")
	}
	if !strings.Contains(onDisk, "enc:") {
		t.Fatal("expected enc: ciphertext markers on disk")
	}
	// 内存配置未被 Save 修改（仍明文）。
	if cfg.Harness.Token != "harness-secret-token" {
		t.Fatal("Save mutated the in-memory token")
	}

	// Load 回读：token 解密回明文。
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Harness.Token != "harness-secret-token" {
		t.Fatalf("token roundtrip = %q", loaded.Harness.Token)
	}
	if loaded.Providers[0].Keys[0].Key != "sk-plaintext" {
		t.Fatalf("key roundtrip = %q", loaded.Providers[0].Keys[0].Key)
	}
}

func TestSaveSkipsBridgedProviders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	cfg := DefaultConfig()
	cfg.Providers = []Provider{
		{ID: "normal", Prefix: "n", BaseURL: "https://x", APIType: "openai", IsActive: true},
		{ID: "jethub-cline", Prefix: "jh", BaseURL: "", APIType: "jethub", IsActive: true,
			Keys: []Key{{ID: "a1", Key: "cred", Name: "acct", IsActive: true}}},
		{ID: "webhub-example", Prefix: "wh", BaseURL: "", APIType: "webhub", IsActive: true},
	}

	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := string(data)
	if strings.Contains(onDisk, "jethub-cline") || strings.Contains(onDisk, "webhub-example") {
		t.Fatal("bridged providers leaked into config.yaml")
	}
	if !strings.Contains(onDisk, "normal") {
		t.Fatal("normal provider missing from config.yaml")
	}
	// 内存配置不受影响（桥接 Provider 仍在注册表视角存在）。
	if len(cfg.Providers) != 3 {
		t.Fatalf("Save mutated in-memory providers: %d", len(cfg.Providers))
	}
	// Load 回读：桥接 Provider 缺失（由 Bridge.RestoreBridges 重建），
	// 普通 Provider 完好。
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range loaded.Providers {
		if IsBridgedAPIType(p.APIType) {
			t.Fatalf("bridged provider %q survived the roundtrip", p.ID)
		}
	}
	if len(loaded.Providers) != 1 || loaded.Providers[0].ID != "normal" {
		t.Fatalf("loaded providers = %+v", loaded.Providers)
	}
}

func TestHarnessDefaultsAndClamps(t *testing.T) {
	cfg := &Config{}
	finalized := finalizeConfig(cfg, []byte("{}"))
	if finalized.Harness.MaxInvokeBodyMB != 8 || finalized.Harness.MaxConcurrency != 8 || finalized.Harness.StreamTimeoutSec != 120 {
		t.Fatalf("harness defaults wrong: %+v", finalized.Harness)
	}
	if finalized.Harness.Port != 0 {
		t.Fatalf("harness port default = %d, want 0 (reuse main)", finalized.Harness.Port)
	}
	// 越界夹紧。
	cfg2 := &Config{}
	cfg2.Harness.MaxInvokeBodyMB = 999
	cfg2.Harness.MaxConcurrency = -3
	cfg2.Harness.StreamTimeoutSec = 10000
	f2 := finalizeConfig(cfg2, []byte("{}"))
	if f2.Harness.MaxInvokeBodyMB != 64 || f2.Harness.MaxConcurrency != 8 || f2.Harness.StreamTimeoutSec != 300 {
		t.Fatalf("harness clamps wrong: %+v", f2.Harness)
	}
}
