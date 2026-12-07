package jethub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestCodeArtsModelsForRemoteFetchAndBenefitCache(t *testing.T) {
	InvalidateCodeArtsCatalogCache()
	t.Cleanup(InvalidateCodeArtsCatalogCache)

	var gwHits, builtinHits, acHits int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&gwHits, 1)
		if r.URL.Path != codeartsGatewayConfigPath {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(`{"result":{"models":[
			{"model_id":"glm-5.3-flash","model_name":"GLM-5.3-Flash"},
			{"model_id":"deepseek-v4-flash-0731","model_name":"DeepSeek-V4-Flash-0731"}
		]}}`))
	}))
	defer gw.Close()

	snap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codeartsBuiltinModelsPath:
			atomic.AddInt32(&builtinHits, 1)
			w.Write([]byte(`{"builtinModels":[
				{"model_id":"openpangu-2.1-pro","model_name":"OpenPangu-2.1-Pro","context_window":524288,"credit":[{"ratio_display":"0.5x"}]},
				{"model_id":"kimi-k3.1-pro","model_name":"Kimi-K3.1-Pro","credit":[{"ratio_display":"0.8x"}]},
				{"model_id":"Qwen3-VL-235B","model_name":"Qwen3-VL"}
			]}`))
		case "/v1/agent-center/agents/useragents":
			atomic.AddInt32(&acHits, 1)
			w.Write([]byte(`{"agents":[{"agent_id":"ag-primary","is_primary_agent":true}]}`))
		case codeartsAgentCenterDetailPath:
			w.Write([]byte(`{"gpts":{"models":[
				{"model_alias":"kimi-k3.1-pro","model_name":"Kimi-K3.1-Pro","model_parameters":{"context_window":1048576}}
			]}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer snap.Close()

	oldGW := codeartsOpengwBase
	oldSnap := codeartsSnapBase
	setOpengwBase(gw.URL)
	setSnapBase(snap.URL)
	t.Cleanup(func() {
		codeartsOpengwBase = oldGW
		codeartsSnapBase = oldSnap
	})

	m := newAugmentTestManager(t)
	models := CodeArtsModelsFor(m)
	byID := map[string]struct{ alias, note, quota string }{}
	for _, md := range models {
		byID[md.ID] = struct{ alias, note, quota string }{md.Alias, md.Note, md.QuotaType}
	}

	if _, ok := byID["Qwen3-VL-235B"]; ok {
		t.Fatal("VL model must be filtered out")
	}
	if row, ok := byID["openpangu-2.1-pro"]; !ok || !strings.Contains(row.alias, "0.5x") || !strings.Contains(row.note, "524288") {
		t.Fatalf("openpangu-2.1-pro parse wrong: %+v (ok=%v)", row, ok)
	}
	if row, ok := byID["kimi-k3.1-pro"]; !ok || !strings.Contains(row.note, "1048576") {
		t.Fatalf("kimi-k3.1-pro AgentCenter context window missing: %+v (ok=%v)", row, ok)
	}
	// benefit 集合：无日期后缀的 glm-5.3-flash 记为 benefit；带 -0731 后缀的不记。
	if !isCodeArtsBenefitModel("glm-5.3-flash") {
		t.Fatal("glm-5.3-flash must be recorded in benefit cache")
	}
	if isCodeArtsBenefitModel("deepseek-v4-flash-0731") {
		t.Fatal("date-suffixed model must NOT be recorded in benefit cache")
	}

	// 二次读取必须命中 10min 缓存，不再打上游。
	_ = CodeArtsModelsFor(m)
	if atomic.LoadInt32(&builtinHits) != 1 || atomic.LoadInt32(&gwHits) != 1 || atomic.LoadInt32(&acHits) != 1 {
		t.Fatalf("catalog cache missed: gw=%d builtin=%d ac=%d", gwHits, builtinHits, acHits)
	}

	// 验证已登记进全局 DynamicCatalogProviders 注册表。
	foundReg := false
	for _, p := range DynamicCatalogProviders() {
		if p == "codearts" {
			foundReg = true
			break
		}
	}
	if !foundReg {
		t.Fatal("codearts must be registered in DynamicCatalogProviders")
	}
}

func TestCodeArtsModelsForOfflineFallbackAndFailureCooldown(t *testing.T) {
	InvalidateCodeArtsCatalogCache()
	t.Cleanup(InvalidateCodeArtsCatalogCache)

	// 1. 无凭据离线：直接回落静态 codeartsModels，且绝不把兜底写进缓存。
	emptyMgr := newTestManager(t).m
	fallback := CodeArtsModelsFor(emptyMgr)
	if len(fallback) != len(codeartsModels) {
		t.Fatalf("offline fallback len = %d, want %d", len(fallback), len(codeartsModels))
	}
	codeartsCatalogCache.mu.Lock()
	cachedLen := len(codeartsCatalogCache.models)
	codeartsCatalogCache.mu.Unlock()
	if cachedLen != 0 {
		t.Fatalf("fallback table must NOT be cached, got %d", cachedLen)
	}

	// 2. 远端失败：回落静态表并进入 30s 失败冷却，二次调用不重复打上游。
	var hits int32
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer badSrv.Close()
	oldGW := codeartsOpengwBase
	oldSnap := codeartsSnapBase
	setOpengwBase(badSrv.URL)
	setSnapBase(badSrv.URL)
	t.Cleanup(func() {
		codeartsOpengwBase = oldGW
		codeartsSnapBase = oldSnap
	})

	m := newAugmentTestManager(t)
	got1 := CodeArtsModelsFor(m)
	if len(got1) != len(codeartsModels) {
		t.Fatalf("failure must fall back to static table, got %d", len(got1))
	}
	firstHits := atomic.LoadInt32(&hits)
	_ = CodeArtsModelsFor(m)
	if atomic.LoadInt32(&hits) != firstHits {
		t.Fatalf("failure cooldown should suppress repeat calls: before=%d after=%d", firstHits, atomic.LoadInt32(&hits))
	}
}

func TestCodeArtsModelsForConcurrentDedup(t *testing.T) {
	InvalidateCodeArtsCatalogCache()
	t.Cleanup(InvalidateCodeArtsCatalogCache)

	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var builtinHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == codeartsBuiltinModelsPath {
			atomic.AddInt32(&builtinHits, 1)
			started <- struct{}{}
			<-release
			w.Write([]byte(`{"builtinModels":[{"model_id":"openpangu-2.1-pro","model_name":"OpenPangu-2.1-Pro"}]}`))
			return
		}
		if r.URL.Path == codeartsGatewayConfigPath {
			w.Write([]byte(`{"result":{"models":[]}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	oldGW := codeartsOpengwBase
	oldSnap := codeartsSnapBase
	setOpengwBase(srv.URL)
	setSnapBase(srv.URL)
	t.Cleanup(func() {
		codeartsOpengwBase = oldGW
		codeartsSnapBase = oldSnap
	})

	m := newAugmentTestManager(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = CodeArtsModelsFor(m)
	}()
	<-started
	// 并发后来者应直接回落兜底表，不得发出第二个请求。
	concurrent := CodeArtsModelsFor(m)
	if len(concurrent) != len(codeartsModels) {
		t.Fatalf("concurrent waiter should fall back without blocking, got %d", len(concurrent))
	}
	close(release)
	wg.Wait()
	if atomic.LoadInt32(&builtinHits) != 1 {
		t.Fatalf("expected 1 in-flight fetch, got %d", builtinHits)
	}
}
