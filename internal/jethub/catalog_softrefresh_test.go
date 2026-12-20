package jethub

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 目录软刷新（ref badd46fa / 78e4d587：刷新失败不清空既有缓存）
// ---------------------------------------------------------------------------

// TestCatalogSoftRefreshCoversAllDynamicProviders 结构性守卫：每个登记了
// 硬失效（远端目录缓存）的 provider 必须同样登记软刷新——否则手动强刷/
// 周期刷新会走硬失效老路，刷新失败即清空目录（本要修的缺陷回归）。
func TestCatalogSoftRefreshCoversAllDynamicProviders(t *testing.T) {
	refreshers := map[string]bool{}
	for _, p := range DynamicCatalogRefreshers() {
		refreshers[p] = true
	}
	for _, p := range DynamicCatalogProviders() {
		if !refreshers[p] {
			t.Fatalf("provider %q has a hard invalidator but no soft refresher registered", p)
		}
	}
}

// TestSoftRefreshKeepsCatalogOnFailure 行为锚定（改回去必变红）：
// 1. 先让缓存里有一份「既有目录」；
// 2. 软刷新（RefreshCatalogCache）后回源**失败**；
// 3. 读取必须返回**保留的旧目录**——若软刷新被改回硬失效（models=nil），
//    回源失败只会得到 nil（回落静态兜底表），本测试变红。
func TestSoftRefreshKeepsCatalogOnFailure(t *testing.T) {
	resetLoomyCatalogCache()
	t.Cleanup(resetLoomyCatalogCache)

	// 1. 回源指向必失败的端点。
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	restoreLoomyAPIBase(t, srv.URL)
	// ⚠️ AddAccount 会硬失效该渠道目录（账号路径硬失效接线锚定，见
	// TestAccountChangesHardInvalidateCatalog）⇒ 先建账号，再预置既有目录。
	m := newSeedLoomyManager(t)

	// 2. 预置既有目录（模拟此前一次成功拉取）。
	kept := []loomyRemoteModel{{ID: "MiniMax-M3", Name: "MiniMax M3"}}
	loomyCatalogCache.mu.Lock()
	loomyCatalogCache.models = kept
	loomyCatalogCache.fetched = time.Now()
	loomyCatalogCache.failed = false
	loomyCatalogCache.mu.Unlock()

	// 软刷新：标记重取、保留目录。
	RefreshCatalogCache("loomy")

	// 3. 读取触发回源 → 失败 → 必须返回保留的旧目录（旧比没有强）。
	got := m.loomyRemoteModels(context.Background())
	if len(got) != 1 || got[0].ID != "MiniMax-M3" {
		t.Fatalf("soft refresh failure must keep the existing catalog, got %+v", got)
	}
	// 缓存本体同样保留（下一次读取仍走旧目录）。
	loomyCatalogCache.mu.Lock()
	cached := len(loomyCatalogCache.models)
	failed := loomyCatalogCache.failed
	loomyCatalogCache.mu.Unlock()
	if cached != 1 {
		t.Fatalf("existing catalog must survive a failed soft refresh, cache len = %d", cached)
	}
	if !failed {
		t.Fatal("failed soft refresh must still record the failure for the cooldown window")
	}
}

// TestSoftRefreshReplacesCatalogOnSuccess 反向锚定：软刷新后回源**成功**，
// 新目录必须替换旧目录（保留语义不能变成「永不更新」）。
func TestSoftRefreshReplacesCatalogOnSuccess(t *testing.T) {
	resetLoomyCatalogCache()
	t.Cleanup(resetLoomyCatalogCache)

	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"object":"list","data":[{"id":"NEW-MODEL","name":"New","type":"chat","context_length":1048576}]}`))
	})
	restoreLoomyAPIBase(t, srv.URL)
	// ⚠️ AddAccount 会硬失效该渠道目录 ⇒ 先建账号，再预置旧目录
	// （否则「旧目录被替换」的前提不成立，测试会假绿）。
	m := newSeedLoomyManager(t)

	loomyCatalogCache.mu.Lock()
	loomyCatalogCache.models = []loomyRemoteModel{{ID: "OLD-MODEL", Name: "Old"}}
	loomyCatalogCache.fetched = time.Now()
	loomyCatalogCache.mu.Unlock()

	RefreshCatalogCache("loomy")
	got := m.loomyRemoteModels(context.Background())
	if len(got) != 1 || got[0].ID != "NEW-MODEL" {
		t.Fatalf("successful soft refresh must replace the catalog, got %+v", got)
	}
}

// TestHardInvalidationStillClears 分工锚定：账号登录/变动场景的**硬失效**
// 语义不变（彻底清空，回源失败即回落静态表）——软刷新只服务手动强刷与
// 周期刷新。
func TestHardInvalidationStillClears(t *testing.T) {
	resetLoomyCatalogCache()
	t.Cleanup(resetLoomyCatalogCache)

	loomyCatalogCache.mu.Lock()
	loomyCatalogCache.models = []loomyRemoteModel{{ID: "OLD-MODEL", Name: "Old"}}
	loomyCatalogCache.fetched = time.Now()
	loomyCatalogCache.mu.Unlock()

	InvalidateLoomyCatalogCache()
	loomyCatalogCache.mu.Lock()
	n := len(loomyCatalogCache.models)
	loomyCatalogCache.mu.Unlock()
	if n != 0 {
		t.Fatalf("hard invalidation must clear the catalog (account-change semantics), len = %d", n)
	}
}
// TestAccountChangesHardInvalidateCatalog 锚定账号路径的硬失效接线（C5）：
// 账号登录（AddAccount）/ 删除（DeleteAccount）/ 启用停用切换（UpdateAccount
// enabled）都硬失效该渠道远端目录（兑现注册表「账号登录/变动」语义）；
// nickname/refreshable 补丁（周期刷新路径高频调用）**不**触发，避免每 30 分钟
// 一次的重取风暴并保住 keep-on-failure。SetCredential（token 轮换）刻意不接。
// 反向验证：去掉 manager.go 三处 InvalidateCatalogCache 接线，本测试变红。
func TestAccountChangesHardInvalidateCatalog(t *testing.T) {
	resetLoomyCatalogCache()
	t.Cleanup(resetLoomyCatalogCache)

	seed := func() {
		loomyCatalogCache.mu.Lock()
		loomyCatalogCache.models = []loomyRemoteModel{{ID: "SEED-MODEL", Name: "Seed"}}
		loomyCatalogCache.fetched = time.Now()
		loomyCatalogCache.failed = false
		loomyCatalogCache.mu.Unlock()
	}
	cached := func() int {
		loomyCatalogCache.mu.Lock()
		defer loomyCatalogCache.mu.Unlock()
		return len(loomyCatalogCache.models)
	}

	m := newTestManager(t).m
	id, _ := NewAccountID("loomy")

	// AddAccount（登录）⇒ 硬失效。
	seed()
	if err := m.AddAccount(Account{ID: id, Provider: "loomy", Enabled: true, CredentialRef: "ref-" + id}); err != nil {
		t.Fatal(err)
	}
	if n := cached(); n != 0 {
		t.Fatalf("AddAccount must hard-invalidate the catalog, len = %d", n)
	}

	// UpdateAccount nickname 补丁 ⇒ 不失效（刷新路径防风暴）。
	seed()
	if err := m.UpdateAccount(id, func(a *Account) { a.Nickname = "nick" }); err != nil {
		t.Fatal(err)
	}
	if n := cached(); n == 0 {
		t.Fatal("nickname-only UpdateAccount must NOT invalidate the catalog")
	}

	// UpdateAccount 启用/停用切换 ⇒ 硬失效。
	if err := m.UpdateAccount(id, func(a *Account) { a.Enabled = false }); err != nil {
		t.Fatal(err)
	}
	if n := cached(); n != 0 {
		t.Fatalf("enabled-toggle UpdateAccount must hard-invalidate, len = %d", n)
	}

	// DeleteAccount ⇒ 硬失效。
	seed()
	if err := m.DeleteAccount(id); err != nil {
		t.Fatal(err)
	}
	if n := cached(); n != 0 {
		t.Fatalf("DeleteAccount must hard-invalidate the catalog, len = %d", n)
	}
}
