package jethub

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestBuddyModelsForRemoteFetchAndMerge(t *testing.T) {
	InvalidateBuddyCatalogCache()
	t.Cleanup(InvalidateBuddyCatalogCache)

	var scopedHits, configHits int32
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case buddyScopedModelsPath:
			atomic.AddInt32(&scopedHits, 1)
			w.Write([]byte(`{"code":0,"data":{
				"agents":[{"name":"cli","models":["auto","deepseek-v4.1-flash","deepseek-v4.1-flash-sg","nes-inline"]}],
				"models":[
					{"id":"deepseek-v4.1-flash","name":"Deepseek-V4.1-Flash","maxInputTokens":1000000,"maxOutputTokens":128000,"credits":"x0.03 credits"},
					{"id":"deepseek-v4.1-flash-sg","name":"Deepseek-V4.1-Flash","maxInputTokens":1000000,"maxOutputTokens":128000,"credits":"x0.03"},
					{"id":"nes-inline","name":"NES","maxOutputTokens":128},
					{"id":"glm-5.2","name":"GLM-5.2","maxInputTokens":1000000,"maxOutputTokens":64000,"credits":"x0.29"}
				]
			}}`))
		case buddyConfigPath:
			atomic.AddInt32(&configHits, 1)
			w.Write([]byte(`{"code":0,"data":{
				"agents":[{"name":"craft","models":["hy4-preview-f"]}],
				"models":[
					{"id":"hy4-preview-f","name":"Hy4 preview","maxInputTokens":1000000,"maxOutputTokens":64000,"credits":"x0.29"}
				],
				"modelPromotions":[
					{"enabled":true,"priority":100,"discount":{"discountedCredits":"0.50x","factor":0.5},"modelIds":["glm-5.2"]}
				]
			}}`))
		default:
			w.WriteHeader(404)
		}
	})
	defer srv.Close()

	old := buddyProductsMap
	buddyProductsMap = map[string]*BuddyProduct{
		"buddy":     {ID: "buddy", Endpoint: srv.URL, APIDomain: "copilot.tencent.com", ProductCode: "codebuddy", UserAgent: testUA},
		"workbuddy": {ID: "workbuddy", Endpoint: srv.URL, APIDomain: "www.workbuddy.ai", ProductCode: "workbuddy", UserAgent: testUA},
	}
	defer func() { buddyProductsMap = old }()

	m := newTestManager(t).m
	id, ref := NewAccountID("workbuddy")
	_ = m.AddAccount(Account{ID: id, Provider: "workbuddy", Enabled: true, CredentialRef: ref})
	credBytes, _ := json.Marshal(&BuddyCredential{AccessToken: "wb-token", UserID: "u1"})
	_ = m.SetCredential("workbuddy", ref, credBytes, 1, true)

	models := BuddyModelsFor("workbuddy")(m)
	byID := map[string]struct{ alias, note string }{}
	for _, md := range models {
		byID[md.ID] = struct{ alias, note string }{md.Alias, md.Note}
	}

	if _, ok := byID["auto"]; ok {
		t.Fatal("auto alias must be filtered out")
	}
	if _, ok := byID["nes-inline"]; ok {
		t.Fatal("nes-* completion model must be filtered out")
	}
	// 同名消歧 + 倍率展示
	if row := byID["deepseek-v4.1-flash-sg"]; row.alias != "Deepseek-V4.1-Flash · x0.03 SG" {
		t.Fatalf("sg variant alias = %q, want %q", row.alias, "Deepseek-V4.1-Flash · x0.03 SG")
	}
	// /v3/config 促销价合并到 scoped 条目
	if row := byID["glm-5.2"]; row.alias != "GLM-5.2 · x0.29→x0.50" || row.note != "ctx 1000000" {
		t.Fatalf("glm-5.2 promo/ctx wrong: %+v", row)
	}
	// 仅在 /v3/config 出现的 hy4-preview-f 合并保留
	if _, ok := byID["hy4-preview-f"]; !ok {
		t.Fatal("hy4-preview-f from /v3/config must be merged into remote catalog")
	}

	// 二次调用命中 10min 缓存
	_ = BuddyModelsFor("workbuddy")(m)
	if atomic.LoadInt32(&scopedHits) != 1 || atomic.LoadInt32(&configHits) != 1 {
		t.Fatalf("expected 1 fetch each, got scoped=%d config=%d", scopedHits, configHits)
	}

	// 校验 buddy 与 workbuddy 均注册到 DynamicCatalogProviders
	regSet := map[string]bool{}
	for _, p := range DynamicCatalogProviders() {
		regSet[p] = true
	}
	if !regSet["buddy"] || !regSet["workbuddy"] {
		t.Fatalf("buddy and workbuddy must be registered in DynamicCatalogProviders: %v", regSet)
	}
}

func TestBuddyModelsForOfflineFallbackAndFailureCooldown(t *testing.T) {
	InvalidateBuddyCatalogCache()
	t.Cleanup(InvalidateBuddyCatalogCache)

	// 无凭据离线回落静态表且不缓存
	emptyMgr := newTestManager(t).m
	fb := BuddyModelsFor("buddy")(emptyMgr)
	if len(fb) != len(buddyFallbackModels("buddy")) {
		t.Fatalf("offline fallback len = %d, want %d", len(fb), len(buddyFallbackModels("buddy")))
	}
	st := buddyCatalogCaches["buddy"]
	st.mu.Lock()
	cached := len(st.models)
	st.mu.Unlock()
	if cached != 0 {
		t.Fatalf("fallback must NOT be cached, got %d", cached)
	}

	// 远端 500 失败：回落静态表 + 30s 冷却抑制重复请求
	var hits int32
	badSrv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer badSrv.Close()
	old := buddyProductsMap
	buddyProductsMap = map[string]*BuddyProduct{
		"buddy": {ID: "buddy", Endpoint: badSrv.URL, APIDomain: "copilot.tencent.com", ProductCode: "codebuddy", UserAgent: testUA},
	}
	defer func() { buddyProductsMap = old }()

	m := newTestManager(t).m
	id, ref := NewAccountID("buddy")
	_ = m.AddAccount(Account{ID: id, Provider: "buddy", Enabled: true, CredentialRef: ref})
	credBytes, _ := json.Marshal(&BuddyCredential{AccessToken: "bb-t"})
	_ = m.SetCredential("buddy", ref, credBytes, 1, true)

	got := BuddyModelsFor("buddy")(m)
	if len(got) != len(buddyFallbackModels("buddy")) {
		t.Fatalf("failed remote must fall back to static models, got %d", len(got))
	}
	firstHits := atomic.LoadInt32(&hits)
	_ = BuddyModelsFor("buddy")(m)
	if atomic.LoadInt32(&hits) != firstHits {
		t.Fatalf("failure cooldown did not suppress repeat call: before=%d after=%d", firstHits, atomic.LoadInt32(&hits))
	}
}

func TestBuddyModelsForConcurrentDedup(t *testing.T) {
	InvalidateBuddyCatalogCache()
	t.Cleanup(InvalidateBuddyCatalogCache)

	release := make(chan struct{})
	started := make(chan struct{}, 2)
	var configHits int32
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == buddyScopedModelsPath {
			w.WriteHeader(404)
			return
		}
		if r.URL.Path == buddyConfigPath {
			atomic.AddInt32(&configHits, 1)
			started <- struct{}{}
			<-release
			w.Write([]byte(`{"code":0,"data":{"models":[{"id":"glm-5.3","name":"GLM-5.3","maxInputTokens":1000000}]}}`))
			return
		}
		w.WriteHeader(404)
	})
	defer srv.Close()

	old := buddyProductsMap
	buddyProductsMap = map[string]*BuddyProduct{
		"buddy": {ID: "buddy", Endpoint: srv.URL, APIDomain: "copilot.tencent.com", ProductCode: "codebuddy", UserAgent: testUA},
	}
	defer func() { buddyProductsMap = old }()

	m := newTestManager(t).m
	id, ref := NewAccountID("buddy")
	_ = m.AddAccount(Account{ID: id, Provider: "buddy", Enabled: true, CredentialRef: ref})
	credBytes, _ := json.Marshal(&BuddyCredential{AccessToken: "bb-t"})
	_ = m.SetCredential("buddy", ref, credBytes, 1, true)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		got := BuddyModelsFor("buddy")(m)
		if len(got) != 1 || !strings.Contains(got[0].ID, "glm-5.3") {
			t.Errorf("unexpected remote result: %+v", got)
		}
	}()
	<-started
	waiter := BuddyModelsFor("buddy")(m)
	if len(waiter) != len(buddyFallbackModels("buddy")) {
		t.Fatalf("concurrent waiter should fall back immediately, got %d", len(waiter))
	}
	close(release)
	wg.Wait()
	if atomic.LoadInt32(&configHits) != 1 {
		t.Fatalf("expected single in-flight fetch, got %d", configHits)
	}
}
