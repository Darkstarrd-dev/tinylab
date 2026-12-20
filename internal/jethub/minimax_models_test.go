package jethub

// 远端目录解析器单测（ref badd46fa src/minimax-auth.ts parseMinimaxModelsPayload）。
//
// 真实响应形状：providers[] → providerId=="minimax" 条目 → config.models 是
// **以模型长名 id 为 key 的对象**（条目 name 是短展示名）+ model_order 排序
// 数组。旧解析器按顶层 models/data JSON 数组解析 ⇒ 恒 0 条 ⇒ 静默回落兜底表。
//
// 反向验证纪律：TestParseMinimaxRemoteModelsRealShape 等真实形状用例在解析器
// 被改回旧形状时必变红；TestParseMinimaxRemoteModelsOldShapeIsZero 保证新解析
// 器不消费旧形状——两个方向都锚定。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// minimaxCatalogFixture 是真实响应形状 fixture：含 base_resp、非 minimax 条目
// （providerId 精确匹配守卫）、model_order 排序与三种窗口来源
// （档位表最大档 / limit.context 回退）。
const minimaxCatalogFixture = `{
  "base_resp": {"status_code": 0, "status_msg": "success"},
  "providers": [
    {"providerId": "minimax-ide", "config": {"models": {"Should-Not-Be-Used": {"name": "Nope"}}}},
    {"providerId": "minimax", "config": {
      "models": {
        "MiniMax-M3.1-Flash-Preview": {"name": "M3.1-Flash-Preview", "context_window_options": [200000, 1000000], "limit": {"context": 512000, "output": 128000}},
        "MiniMax-M4": {"name": "M4", "context_window_options": [1000000], "limit": {"context": 1000000, "output": 128000}},
        "MiniMax-M2.7": {"name": "M2.7", "limit": {"context": 200000}}
      },
      "model_order": ["MiniMax-M4", "MiniMax-M3.1-Flash-Preview"]
    }}
  ]
}`

func TestParseMinimaxRemoteModelsRealShape(t *testing.T) {
	got := parseMinimaxRemoteModels([]byte(minimaxCatalogFixture))
	if len(got) != 3 {
		t.Fatalf("parsed %d models, want 3: %+v", len(got), got)
	}
	// model_order：M4、M3.1-Flash-Preview 在前；M2.7 未收录 ⇒ 排末尾。
	wantOrder := []string{"MiniMax-M4", "MiniMax-M3.1-Flash-Preview", "MiniMax-M2.7"}
	for i, id := range wantOrder {
		if got[i].ID != id {
			t.Fatalf("order[%d] = %s, want %s (full: %+v)", i, got[i].ID, id, got)
		}
	}
	// id = 对象 key（长名），Alias = 条目 name（短名）——两者必须分别取。
	if got[0].Alias != "M4" {
		t.Fatalf("M4 alias = %q, want short name %q", got[0].Alias, "M4")
	}
	if got[1].Alias != "M3.1-Flash-Preview" {
		t.Fatalf("M3.1 alias = %q, want %q", got[1].Alias, "M3.1-Flash-Preview")
	}
	// Note = ctx：context_window_options 最大档优先，缺省回退 limit.context。
	if got[0].Note != "ctx 1000000" {
		t.Fatalf("M4 note = %q, want ctx 1000000", got[0].Note)
	}
	if got[1].Note != "ctx 1000000" {
		t.Fatalf("M3.1 note = %q, want max(options)=1000000 not limit.context=512000", got[1].Note)
	}
	if got[2].Note != "ctx 200000" {
		t.Fatalf("M2.7 note = %q, want limit.context fallback 200000", got[2].Note)
	}
	// providerId 精确匹配："minimax-ide" 条目不得被消费。
	for _, md := range got {
		if md.ID == "Should-Not-Be-Used" {
			t.Fatal("consumed a non-minimax provider entry")
		}
	}
}

// model_order 缺省 ⇒ 保持对象 wire 插入序；name 缺省 ⇒ alias 回退 key。
func TestParseMinimaxRemoteModelsModelOrderAbsent(t *testing.T) {
	payload := `{
      "providers": [
        {"providerId": "minimax", "config": {
          "models": {
            "MiniMax-M3.1-Flash-Preview": {"name": "M3.1-Flash-Preview"},
            "MiniMax-M4": {"name": "M4"},
            "MiniMax-M2.7": {}
          }
        }}
      ]
    }`
	got := parseMinimaxRemoteModels([]byte(payload))
	if len(got) != 3 {
		t.Fatalf("parsed %d, want 3: %+v", len(got), got)
	}
	want := []string{"MiniMax-M3.1-Flash-Preview", "MiniMax-M4", "MiniMax-M2.7"}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("wire order broken: [%d] = %s, want %s", i, got[i].ID, id)
		}
	}
	if got[2].Alias != "MiniMax-M2.7" {
		t.Fatalf("missing name: alias = %q, want key fallback", got[2].Alias)
	}
	if got[2].Note != "" {
		t.Fatalf("no window info: note = %q, want empty", got[2].Note)
	}
}

// 无 providerId=="minimax" 条目 ⇒ 取首个含 config.models 的条目
// （minimaxintl 与 minimax 站共享模型命名空间，ref minimax-model-access.ts:16）。
func TestParseMinimaxRemoteModelsProviderFallback(t *testing.T) {
	payload := `{
      "providers": [
        {"providerId": "minimax-ide", "config": {"note": "no models here"}},
        {"providerId": "minimaxintl", "config": {"models": {"MiniMax-M4": {"name": "M4"}}}}
      ]
    }`
	got := parseMinimaxRemoteModels([]byte(payload))
	if len(got) != 1 || got[0].ID != "MiniMax-M4" {
		t.Fatalf("fallback pick wrong: %+v", got)
	}
}

// providerId=="minimax" 条目不在首位时仍优先于其它含 models 的条目。
func TestParseMinimaxRemoteModelsPrefersMinimaxEntry(t *testing.T) {
	payload := `{
      "providers": [
        {"providerId": "minimaxintl", "config": {"models": {"Intl-Only": {"name": "I"}}}},
        {"providerId": "minimax", "config": {"models": {"MiniMax-M4": {"name": "M4"}}}}
      ]
    }`
	got := parseMinimaxRemoteModels([]byte(payload))
	if len(got) != 1 || got[0].ID != "MiniMax-M4" {
		t.Fatalf("must prefer providerId==minimax: %+v", got)
	}
}

// 反向锚定：旧解析器的投机形状（顶层 models/data 数组）必须解析 0 条。
func TestParseMinimaxRemoteModelsOldShapeIsZero(t *testing.T) {
	oldShapes := []string{
		`{"models": [{"id": "old-model", "name": "Old"}]}`,
		`{"data": {"models": [{"id": "old-model", "name": "Old"}]}}`,
		`{"data": [{"id": "old-model"}]}`,
		`{"models": [{"model_id": "old-model"}]}`,
	}
	for _, payload := range oldShapes {
		if got := parseMinimaxRemoteModels([]byte(payload)); len(got) != 0 {
			t.Fatalf("old shape %s must parse to 0 entries, got %+v", payload, got)
		}
	}
}

func TestParseMinimaxRemoteModelsShapeEdges(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    int
	}{
		{"providers missing", `{"foo": 1}`, 0},
		{"providers not array", `{"providers": {}}`, 0},
		{"config missing", `{"providers": [{"providerId": "minimax"}]}`, 0},
		{"config null", `{"providers": [{"providerId": "minimax", "config": null}]}`, 0},
		{"models not object", `{"providers": [{"providerId": "minimax", "config": {"models": [{"id": "x"}]}}]}`, 0},
		{"models empty object", `{"providers": [{"providerId": "minimax", "config": {"models": {}}}]}`, 0},
		{"no provider has models", `{"providers": [{"providerId": "minimax", "config": {"model_order": ["a"]}}]}`, 0},
		{"malformed JSON", `{"providers": [`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseMinimaxRemoteModels([]byte(tc.payload)); len(got) != tc.want {
				t.Fatalf("want %d entries, got %+v", tc.want, got)
			}
		})
	}
	// 非对象 providers 条目被跳过（上游 find 同口径），解析继续。
	skipPayload := `{"providers": ["junk", {"providerId": "minimax", "config": {"models": {"MiniMax-M4": {"name": "M4"}}}}]}`
	if got := parseMinimaxRemoteModels([]byte(skipPayload)); len(got) != 1 || got[0].ID != "MiniMax-M4" {
		t.Fatalf("non-object entry must be skipped, parse continues: %+v", got)
	}
	// 非对象条目值与空 key 跳过（上游 normalizeMinimaxModel 对非对象返回 undefined）。
	payload := `{"providers": [{"providerId": "minimax", "config": {"models": {
		"": {"name": "empty key"},
		"MiniMax-M4": "not-an-object",
		"MiniMax-M2.7": {"name": "M2.7"}
	}}}]}`
	got := parseMinimaxRemoteModels([]byte(payload))
	if len(got) != 1 || got[0].ID != "MiniMax-M2.7" {
		t.Fatalf("edge entries wrong: %+v", got)
	}
	// 重复 key（非法 JSON 的容错）：去重保留首条（TS Object.entries 天然去重）。
	dupPayload := `{"providers": [{"providerId": "minimax", "config": {"models": {
		"MiniMax-M4": {"name": "First"},
		"MiniMax-M4": {"name": "Second"}
	}}}]}`
	if got := parseMinimaxRemoteModels([]byte(dupPayload)); len(got) != 1 || got[0].Alias != "First" {
		t.Fatalf("duplicate keys must dedupe to first entry: %+v", got)
	}
}

// TestMinimaxModelsForRealShapeAndWarnLog 端到端锚定：
// 1. 真实形状响应 ⇒ 解析出远端目录（非兜底表），端点/参数/认证保持现状，无 warn；
// 2. 解析 0 条 ⇒ 回落兜底表 + warn（杜绝静默回落，C2）；
// 3. 请求失败 ⇒ 回落兜底表 + warn。
func TestMinimaxModelsForRealShapeAndWarnLog(t *testing.T) {
	InvalidateMinimaxCatalogCacheFor("minimax")
	t.Cleanup(func() { InvalidateMinimaxCatalogCacheFor("minimax") })

	m := newSeedMinimaxManager(t)
	log := &captureLogger{}
	m.logger = log

	var body atomic.Value
	body.Store([]byte(minimaxCatalogFixture))
	var lastReq, lastAuth atomic.Value
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		lastReq.Store(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery)
		lastAuth.Store(r.Header.Get("Authorization"))
		w.Write(body.Load().([]byte))
	})
	restoreMinimaxAPIHost(t, srv.URL)

	// 阶段 1：真实形状 ⇒ 远端目录（3 条），不是 4 条兜底表。
	table := MinimaxModelsFor("minimax")(m)
	if len(table) != 3 {
		t.Fatalf("catalog = %+v, want 3 parsed models (not the 4-model fallback)", table)
	}
	if table[0].ID != "MiniMax-M4" {
		t.Fatalf("order = %+v, want model_order first", table)
	}
	// 端点与认证保持现状：GET {apiHost}/mavis/api/v1/models?region=cn&buildEnv=prod + Bearer。
	req, _ := lastReq.Load().(string)
	if !strings.Contains(req, "/mavis/api/v1/models") || !strings.Contains(req, "region=cn") || !strings.Contains(req, "buildEnv=prod") {
		t.Fatalf("catalog request = %q, want /mavis/api/v1/models?region=…&buildEnv=prod", req)
	}
	if auth, _ := lastAuth.Load().(string); !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("catalog auth = %q, want Bearer", auth)
	}
	if len(log.warns) != 0 {
		t.Fatalf("unexpected warns on success: %v", log.warns)
	}

	// 阶段 2：解析 0 条 ⇒ 兜底表 + warn。
	InvalidateMinimaxCatalogCacheFor("minimax")
	body.Store([]byte(`{"base_resp":{"status_code":0},"providers":[{"providerId":"minimax","config":{"models":{}}}]}`))
	table = MinimaxModelsFor("minimax")(m)
	fallback := minimaxFallbackModels()
	if len(table) != len(fallback) {
		t.Fatalf("want fallback (%d), got %+v", len(fallback), table)
	}
	if len(log.warns) != 1 || !strings.Contains(log.warns[0], "解析出 0 条") {
		t.Fatalf("want one 0-entry warn, got %v", log.warns)
	}

	// 阶段 3：请求失败（非 JSON 响应）⇒ 兜底表 + warn。
	InvalidateMinimaxCatalogCacheFor("minimax")
	body.Store([]byte(`not json`))
	table = MinimaxModelsFor("minimax")(m)
	if len(table) != len(fallback) {
		t.Fatalf("want fallback (%d), got %+v", len(fallback), table)
	}
	if len(log.warns) != 2 || !strings.Contains(log.warns[1], "获取失败") {
		t.Fatalf("want fetch-failure warn, got %v", log.warns)
	}
}
