package jethub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

// enable_switch_test.go — feat/freehub-adjust B+D：provider/模型启用开关、
// 一次性迁移（grandfather）与 SyncKeys 门控/白名单。

// seedLegacyState 在 dir 下写入「升级前」形态的 accounts.json + credentials.json：
// 有前缀、有可用账号、无启用开关表（可附加旧黑名单）。返回加密凭据所需的 key。
func seedLegacyState(t *testing.T, dir string, af accountsFile) string {
	t.Helper()
	key, err := config.GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	if af.Accounts == nil {
		af.Accounts = []accountEntry{{
			ID: "trae-a1", Provider: "trae", Nickname: "acc", Enabled: true,
			CredentialRef: "cred-1", CreatedAt: 1,
		}}
	}
	if af.Prefixes == nil {
		af.Prefixes = map[string]string{"trae": "tr"}
	}
	data, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy accounts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), data, 0600); err != nil {
		t.Fatalf("write legacy accounts: %v", err)
	}
	plain, err := json.Marshal(map[string]map[string]json.RawMessage{
		"trae": {"cred-1": json.RawMessage(`{"access_token":"tok"}`)},
	})
	if err != nil {
		t.Fatalf("marshal credentials: %v", err)
	}
	enc, err := config.Encrypt(key, string(plain))
	if err != nil {
		t.Fatalf("encrypt credentials: %v", err)
	}
	envData, err := json.Marshal(map[string]string{"enc": enc})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), envData, 0600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}
	return key
}

func testTraeProduct() Product {
	return Product{
		Provider: "trae", DisplayName: "Trae (test)", BaseURL: "https://example.com",
		Models: ModelTable{{ID: "m1"}, {ID: "m2"}, {ID: "m3"}},
	}
}

// TestEnableMigrationGrandfatherAndSeed 覆盖迁移单测 (a)(c)(d)：
// (a) 存量前缀+有账号 → 自动开启；(c) 存量注册表模型（目录 − 旧黑名单）→
// 初始化开启；(d) 旧 DisabledModels 隐藏模型 → 保持关闭。迁移结果必须落盘。
func TestEnableMigrationGrandfatherAndSeed(t *testing.T) {
	dir := t.TempDir()
	key := seedLegacyState(t, dir, accountsFile{
		// 旧黑名单：m2 升级前就被隐藏。
		DisabledModels: map[string]map[string]bool{"trae": {"m2": true}},
	})
	m, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	b := NewBridge(m, newFakeRegistry())
	b.RegisterProduct(testTraeProduct())

	b.MigrateEnableState()

	if !m.IsProviderEnabled("trae") {
		t.Fatal("(a) grandfather failed: prefix + routable account must be enabled")
	}
	em := m.EnabledModelsFor("trae")
	if !em["m1"] || em["m2"] || !em["m3"] {
		t.Fatalf("(c)(d) seed = %v, want {m1,m3} (catalog minus legacy blacklist)", em)
	}
	if _, ok := m.accounts.EnabledModels["trae"]; !ok {
		t.Fatal("EnabledModels[trae] key must exist after seeding (migration marker)")
	}

	// 迁移结果必须落盘（重启后仍在）。
	m2, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("reload manager: %v", err)
	}
	if !m2.IsProviderEnabled("trae") {
		t.Fatal("grandfather state not persisted")
	}
	if !m2.EnabledModelsFor("trae")["m1"] {
		t.Fatal("model seed not persisted")
	}
}

// TestEnableMigrationIdempotentExplicitOff 覆盖迁移单测 (b)：用户手动关闭后
// 重载 → 保持关闭（迁移绝不顶开显式 false）。两层防护都要成立：
// EnabledMigrated 标记短路 + key 缺失检查（标记被重装/重置时）。
func TestEnableMigrationIdempotentExplicitOff(t *testing.T) {
	dir := t.TempDir()
	key := seedLegacyState(t, dir, accountsFile{})
	m, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	b := NewBridge(m, newFakeRegistry())
	b.RegisterProduct(testTraeProduct())
	b.MigrateEnableState()
	if !m.IsProviderEnabled("trae") {
		t.Fatal("precondition: grandfather should have enabled trae")
	}
	// 用户手动关闭 → 落盘。
	if err := m.SetProviderEnabled("trae", false); err != nil {
		t.Fatalf("SetProviderEnabled: %v", err)
	}
	// 重载 + 再迁移（标记已置位 → 短路）。
	m2, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	b2 := NewBridge(m2, newFakeRegistry())
	b2.RegisterProduct(testTraeProduct())
	b2.MigrateEnableState()
	if m2.IsProviderEnabled("trae") {
		t.Fatal("(b) explicit off must survive migration (flag short-circuit)")
	}
	if !m2.EnabledModelsFor("trae")["m1"] {
		t.Fatal("(b) model seed must not be disturbed by a later run")
	}

	// 第二层防护：标记被重置（手工改盘/备份重装）+ 显式 false → 仍不顶开。
	m2.accounts.EnabledMigrated = false
	if err := m2.saveAccountsLocked(); err != nil {
		t.Fatalf("re-arm migration flag: %v", err)
	}
	b2.MigrateEnableState()
	if m2.IsProviderEnabled("trae") {
		t.Fatal("(b) explicit false must survive even with the migration flag re-armed")
	}
}

// TestEnableMigrationEmptySeedStillMarks 覆盖「空种子也写 key」的防顶开语义：
// 用户把全部模型关掉（显式 false）后，迁移重跑不得把目录模型重新种子回来。
func TestEnableMigrationEmptySeedStillMarks(t *testing.T) {
	dir := t.TempDir()
	key := seedLegacyState(t, dir, accountsFile{})
	m, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	b := NewBridge(m, newFakeRegistry())
	b.RegisterProduct(testTraeProduct())
	b.MigrateEnableState()
	// 用户关闭全部模型（显式 false，不删条目）。
	for _, id := range []string{"m1", "m2", "m3"} {
		if err := m.SetModelEnabled("trae", id, false); err != nil {
			t.Fatalf("SetModelEnabled(%s): %v", id, err)
		}
	}
	// 标记重装 → 重跑迁移。
	m.accounts.EnabledMigrated = false
	if err := m.saveAccountsLocked(); err != nil {
		t.Fatalf("re-arm: %v", err)
	}
	b.MigrateEnableState()
	em := m.EnabledModelsFor("trae")
	if em["m1"] || em["m2"] || em["m3"] {
		t.Fatalf("all-off state must not be re-seeded, got %v", em)
	}
}

// TestSyncKeysProviderGate 门控端到端（jethub 层）：禁用 → SyncKeys 后注册表
// 无该 provider（前缀保留）；启用 → 自动恢复。
func TestSyncKeysProviderGate(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	reg := newFakeRegistry()
	b := NewBridge(m, reg)
	b.RegisterProduct(testTraeProduct())
	if err := m.AddAccount(Account{ID: "trae-a1", Provider: "trae", Nickname: "acc", Enabled: true, CredentialRef: "cred-1"}); err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	if err := m.SetCredential("trae", "cred-1", []byte(`{"access_token":"tok"}`), 0, false); err != nil {
		t.Fatalf("SetCredential: %v", err)
	}

	// 默认关闭：SetPrefix 成功（前缀落盘）但桥接被门控移除。
	if err := b.SetPrefix("trae", "tr"); err != nil {
		t.Fatalf("SetPrefix: %v", err)
	}
	if reg.HasProvider("jethub-trae") {
		t.Fatal("disabled provider must not be bridged")
	}
	if m.Prefix("trae") != "tr" {
		t.Fatal("prefix must be stored even while disabled")
	}

	// 启用 → 重建。
	if err := m.SetProviderEnabled("trae", true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := b.SyncKeys("trae"); err != nil {
		t.Fatalf("SyncKeys: %v", err)
	}
	p, ok := reg.GetProvider("jethub-trae")
	if !ok {
		t.Fatal("enabled provider must be bridged")
	}
	if len(p.Keys) != 1 {
		t.Fatalf("keys = %d, want 1", len(p.Keys))
	}

	// 禁用 → 离开注册表，前缀保留。
	if err := m.SetProviderEnabled("trae", false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := b.SyncKeys("trae"); err != nil {
		t.Fatalf("SyncKeys: %v", err)
	}
	if reg.HasProvider("jethub-trae") {
		t.Fatal("disabled provider must leave the registry")
	}
	if m.Prefix("trae") != "tr" {
		t.Fatal("prefix must survive the gate")
	}

	// 再启用 → 自动恢复。
	if err := m.SetProviderEnabled("trae", true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if err := b.SyncKeys("trae"); err != nil {
		t.Fatalf("SyncKeys: %v", err)
	}
	if !reg.HasProvider("jethub-trae") {
		t.Fatal("re-enabled provider must come back")
	}
}

// TestSyncKeysModelWhitelist 模型白名单（决策 4+8）：注册表模型表 = 目录 ∩
// EnabledModels；默认全关；开关只影响列出/显示，不影响 keys（路由）。
func TestSyncKeysModelWhitelist(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	reg := newFakeRegistry()
	b := NewBridge(m, reg)
	b.RegisterProduct(testTraeProduct())
	if err := m.AddAccount(Account{ID: "trae-a1", Provider: "trae", Nickname: "acc", Enabled: true, CredentialRef: "cred-1"}); err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	if err := m.SetCredential("trae", "cred-1", []byte(`{"access_token":"tok"}`), 0, false); err != nil {
		t.Fatalf("SetCredential: %v", err)
	}
	if err := m.SetProviderEnabled("trae", true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := b.SetPrefix("trae", "tr"); err != nil {
		t.Fatalf("SetPrefix: %v", err)
	}

	// 默认全关：桥接 provider 在（有 key），但模型表为空。
	p, ok := reg.GetProvider("jethub-trae")
	if !ok {
		t.Fatal("provider must be bridged")
	}
	if len(p.Models) != 0 {
		t.Fatalf("default models = %d, want 0 (default-off)", len(p.Models))
	}
	if len(p.Keys) != 1 {
		t.Fatalf("keys = %d, want 1", len(p.Keys))
	}

	// 只开 m2。
	if err := m.SetModelEnabled("trae", "m2", true); err != nil {
		t.Fatalf("SetModelEnabled: %v", err)
	}
	if err := b.SyncKeys("trae"); err != nil {
		t.Fatalf("SyncKeys: %v", err)
	}
	p, _ = reg.GetProvider("jethub-trae")
	if len(p.Models) != 1 || p.Models[0].ID != "m2" {
		t.Fatalf("models = %v, want [m2]", p.Models)
	}

	// m2 关、m1 开 → [m1]；keys 不受影响（决策 8：路由不拦截）。
	if err := m.SetModelEnabled("trae", "m2", false); err != nil {
		t.Fatalf("disable m2: %v", err)
	}
	if err := m.SetModelEnabled("trae", "m1", true); err != nil {
		t.Fatalf("enable m1: %v", err)
	}
	if err := b.SyncKeys("trae"); err != nil {
		t.Fatalf("SyncKeys: %v", err)
	}
	p, _ = reg.GetProvider("jethub-trae")
	if len(p.Models) != 1 || p.Models[0].ID != "m1" {
		t.Fatalf("models = %v, want [m1]", p.Models)
	}
	if len(p.Keys) != 1 {
		t.Fatal("routing must not depend on the model switch (decision 8)")
	}
}

// TestMigrateEnableStatePhase3Recheck 覆盖 R2 竞态收口：阶段 2 含网络回源
//（秒级窗口），期间并发 toggle 可能已写入显式值——阶段 3 的锁内复查必须
// 跳过 key 已不再缺失的条目，绝不覆盖用户的显式状态（决策：显式 false 是
// 用户的决定）。
func TestMigrateEnableStatePhase3Recheck(t *testing.T) {
	dir := t.TempDir()
	key := seedLegacyState(t, dir, accountsFile{})
	m, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	b := NewBridge(m, newFakeRegistry())
	raced := false
	b.RegisterProduct(Product{
		Provider: "trae", DisplayName: "Trae (race)", BaseURL: "https://example.com",
		Models: ModelTable{{ID: "m1"}, {ID: "m2"}},
		ModelsFor: func(mgr *Manager) ModelTable {
			if !raced {
				raced = true
				// 模拟阶段 2 窗口内落地的并发 toggle：用户显式关闭 provider、
				// 显式关闭 m1（均写显式值，不删 key）。
				_ = mgr.SetProviderEnabled("trae", false)
				_ = mgr.SetModelEnabled("trae", "m1", false)
			}
			return ModelTable{{ID: "m1"}, {ID: "m2"}}
		},
	})
	b.MigrateEnableState()

	if !raced {
		t.Fatal("ModelsFor not reached — D seed path broken")
	}
	if m.IsProviderEnabled("trae") {
		t.Fatal("explicit false written during the window must survive the phase-3 recheck")
	}
	if em := m.EnabledModelsFor("trae"); len(em) != 0 {
		t.Fatalf("window-written EnabledModels entry must not be overwritten by the seed, got %v", em)
	}
	if !m.accounts.EnabledMigrated {
		t.Fatal("migration flag must still be set after the recheck")
	}
}

// TestMigrateEnableStatePhase3FlagRecheck 覆盖复查的标记路径：并行迁移已在
// 窗口内完成（标记置位）→ 阶段 3 整体短路，不写 grandfather/种子。标记与
// 写入同在一次原子落盘，故短路是安全的。
func TestMigrateEnableStatePhase3FlagRecheck(t *testing.T) {
	dir := t.TempDir()
	key := seedLegacyState(t, dir, accountsFile{})
	m, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	b := NewBridge(m, newFakeRegistry())
	raced := false
	b.RegisterProduct(Product{
		Provider: "trae", DisplayName: "Trae (race)", BaseURL: "https://example.com",
		Models: ModelTable{{ID: "m1"}},
		ModelsFor: func(mgr *Manager) ModelTable {
			if !raced {
				raced = true
				// 模拟并行迁移在窗口内完成（标记与写入同一原子落盘）。
				mgr.mu.Lock()
				mgr.accounts.EnabledMigrated = true
				mgr.mu.Unlock()
			}
			return ModelTable{{ID: "m1"}}
		},
	})
	b.MigrateEnableState()

	if !raced {
		t.Fatal("ModelsFor not reached — D seed path broken")
	}
	if m.IsProviderEnabled("trae") {
		t.Fatal("flag recheck must skip the grandfather write when a concurrent migration finished")
	}
	if _, ok := m.accounts.EnabledModels["trae"]; ok {
		t.Fatal("flag recheck must skip the model seed when a concurrent migration finished")
	}
}

// TestBackupEnableSwitchesRoundtrip 覆盖备份单测 (e)：新字段进备份；旧格式
// （无字段）导入不炸且保持当前态；新格式导入整体替换。
func TestBackupEnableSwitchesRoundtrip(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	if err := m.SetProviderEnabled("trae", true); err != nil {
		t.Fatalf("SetProviderEnabled: %v", err)
	}
	if err := m.SetModelEnabled("trae", "m1", true); err != nil {
		t.Fatalf("SetModelEnabled: %v", err)
	}
	payload, _ := m.ExportBackup()
	if payload.EnabledProviders["trae"] != true {
		t.Fatal("export missing enabledProviders")
	}
	if payload.EnabledModels["trae"]["m1"] != true {
		t.Fatal("export missing enabledModels")
	}

	// 旧格式导入（两字段缺失）：不炸、当前态保持、迁移标记重装。
	oldFormat := &BackupPayload{
		Format: BackupFormat, Version: BackupVersion,
		Credentials: map[string]string{}, Accounts: payload.Accounts,
		DisabledModels: map[string]map[string]bool{},
	}
	env2 := newTestManager(t)
	if _, _, _, err := env2.m.ImportBackup(oldFormat); err != nil {
		t.Fatalf("old-format import: %v", err)
	}
	if env2.m.accounts.EnabledMigrated {
		t.Fatal("import must re-arm the one-shot migration")
	}

	// 新格式导入：整体替换。
	env3 := newTestManager(t)
	if _, _, _, err := env3.m.ImportBackup(payload); err != nil {
		t.Fatalf("new-format import: %v", err)
	}
	if !env3.m.IsProviderEnabled("trae") {
		t.Fatal("new-format import lost enabledProviders")
	}
	if !env3.m.IsModelEnabled("trae", "m1") {
		t.Fatal("new-format import lost enabledModels")
	}
}

// TestHasRoutableAccount 选号池口径：Enabled + 非 policy-block + 有凭据 +
// 能取 token 才算可路由。
func TestHasRoutableAccount(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	mk := func(id string, patch func(*Account)) {
		a := Account{ID: id, Provider: "trae", Enabled: true, CredentialRef: "cred-" + id}
		if patch != nil {
			patch(&a)
		}
		if err := m.AddAccount(a); err != nil {
			t.Fatalf("AddAccount(%s): %v", id, err)
		}
		if err := m.SetCredential("trae", a.CredentialRef, []byte(`{"access_token":"tok"}`), 0, false); err != nil {
			t.Fatalf("SetCredential(%s): %v", id, err)
		}
	}
	if m.HasRoutableAccount("trae") {
		t.Fatal("no accounts → not routable")
	}
	mk("a1", func(a *Account) { a.Enabled = false })
	if m.HasRoutableAccount("trae") {
		t.Fatal("disabled account → not routable")
	}
	mk("a2", func(a *Account) { a.PolicyBlockedAtMs = 1 })
	if m.HasRoutableAccount("trae") {
		t.Fatal("policy-blocked account → not routable")
	}
	mk("a3", nil)
	if !m.HasRoutableAccount("trae") {
		t.Fatal("enabled account with credential → routable")
	}
}
