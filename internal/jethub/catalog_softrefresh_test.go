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

	// 1. 预置既有目录（模拟此前一次成功拉取）。
	kept := []loomyRemoteModel{{ID: "MiniMax-M3", Name: "MiniMax M3"}}
	loomyCatalogCache.mu.Lock()
	loomyCatalogCache.models = kept
	loomyCatalogCache.fetched = time.Now()
	loomyCatalogCache.failed = false
	loomyCatalogCache.mu.Unlock()

	// 2. 回源指向必失败的端点。
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	restoreLoomyAPIBase(t, srv.URL)
	m := newSeedLoomyManager(t)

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

	loomyCatalogCache.mu.Lock()
	loomyCatalogCache.models = []loomyRemoteModel{{ID: "OLD-MODEL", Name: "Old"}}
	loomyCatalogCache.fetched = time.Now()
	loomyCatalogCache.mu.Unlock()

	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"object":"list","data":[{"id":"NEW-MODEL","name":"New","type":"chat","context_length":1048576}]}`))
	})
	restoreLoomyAPIBase(t, srv.URL)
	m := newSeedLoomyManager(t)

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