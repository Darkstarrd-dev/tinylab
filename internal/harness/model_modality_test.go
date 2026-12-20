// model_modality_test.go — modalityProfile/capabilities 与协议正交写入/
// 重载、交叉筛选、历史配置推断（验收套件 3）。
package harness

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/tinylab/tinylab/internal/config"
)

// TestModalityProfileMapping 验证 7 个 profile 的能力映射与 kind 建议。
func TestModalityProfileMapping(t *testing.T) {
	cases := []struct {
		profile string
		caps    []string
		kind    string
	}{
		{ProfileTextOnly, []string{"text"}, "text"},
		{ProfileTextImage, []string{"text", "vision"}, "text"},
		{ProfileTextImageVideo, []string{"text", "vision", "video"}, "text"},
		{ProfileImageGenerate, []string{"image-generate"}, "image"},
		{ProfileImageEdit, []string{"image-edit"}, "image"},
		{ProfileImageGenerateEdit, []string{"image-generate", "image-edit"}, "image"},
		{ProfileEmbedding, []string{"embedding"}, "embedding"},
	}
	for _, tc := range cases {
		caps, kind, ok := CapabilitiesForProfile(tc.profile)
		if !ok {
			t.Fatalf("profile %s not recognized", tc.profile)
		}
		if strings.Join(caps, ",") != strings.Join(tc.caps, ",") || kind != tc.kind {
			t.Fatalf("profile %s = %v/%s, want %v/%s", tc.profile, caps, kind, tc.caps, tc.kind)
		}
	}
	if _, _, ok := CapabilitiesForProfile("bogus"); ok {
		t.Fatal("bogus profile accepted")
	}
}

// TestInferCapabilitiesLegacy 验证历史配置（无 Capabilities）的只读推断：
// Kind/ImgProtocol/Protocols/Note 关键词兜底，且不写回原配置。
func TestInferCapabilitiesLegacy(t *testing.T) {
	cases := []struct {
		name string
		m    config.ModelDef
		want []string
	}{
		{"plain text", config.ModelDef{ID: "m"}, []string{"text"}},
		{"image kind", config.ModelDef{ID: "m", Kind: "image"}, []string{"image-generate"}},
		{"image kind + edit note", config.ModelDef{ID: "m", Kind: "image", Note: "supports inpainting 编辑"}, []string{"image-generate", "image-edit"}},
		{"img protocol", config.ModelDef{ID: "m", ImgProtocol: "gpt"}, []string{"image-generate"}},
		{"embedding protocol", config.ModelDef{ID: "m", Protocols: []string{"openai-embedding"}}, []string{"embedding"}},
		{"vision note", config.ModelDef{ID: "m", Note: "multimodal vision model"}, []string{"text", "vision"}},
		{"video note", config.ModelDef{ID: "m", Note: "video understanding 视频"}, []string{"text", "video"}},
		{"audio note", config.ModelDef{ID: "m", Note: "ASR audio"}, []string{"text", "audio"}},
		{"reasoning note", config.ModelDef{ID: "m", Note: "deep thinking reasoning"}, []string{"text", "reasoning"}},
		{"tools note", config.ModelDef{ID: "m", Note: "function calling supported"}, []string{"text", "tools"}},
	}
	for _, tc := range cases {
		caps, source := InferCapabilities(tc.m)
		if source != "inferred" {
			t.Fatalf("%s: source = %q, want inferred", tc.name, source)
		}
		if strings.Join(caps, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s: caps = %v, want %v", tc.name, caps, tc.want)
		}
	}
	// 显式声明优先（source=explicit，原样返回）。
	explicit := config.ModelDef{ID: "m", Capabilities: []string{"text", "vision", "video", "audio"}}
	caps, source := InferCapabilities(explicit)
	if source != "explicit" || len(caps) != 4 {
		t.Fatalf("explicit = %v/%s", caps, source)
	}
	// 推断绝不写回：原 ModelDef 的 Capabilities 仍为空。
	if len(explicit.Capabilities) == 0 {
		t.Fatal("test bug")
	}
	legacy := config.ModelDef{ID: "m2"}
	InferCapabilities(legacy)
	if len(legacy.Capabilities) != 0 {
		t.Fatal("InferCapabilities mutated the input ModelDef")
	}
}

// TestModelUpsertOrthogonalWrite 验证 capabilities 与协议维度正交写入：
// modalityProfile 展开、显式 capabilities 覆盖、protocols 共存、
// registry 持久化往返（YAML + registry JSON 克隆）不丢字段。
func TestModelUpsertOrthogonalWrite(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})

	// 1. modalityProfile 写入 → 展开为 capabilities + kind。
	dto, apiErr := env.Svc.ModelUpsert("prov-test", "vl-model", ModelUpsertRequest{
		ModalityProfile: ProfileTextImageVideo,
		QuotaType:       new("limited"),
	})
	if apiErr != nil {
		t.Fatalf("upsert: %v", apiErr)
	}
	if dto.CapabilitySource != "explicit" {
		t.Fatalf("capabilitySource = %q", dto.CapabilitySource)
	}
	if strings.Join(dto.Capabilities, ",") != "text,vision,video" || dto.Kind != "text" {
		t.Fatalf("profile expansion wrong: %v kind=%s", dto.Capabilities, dto.Kind)
	}
	if dto.ModalityProfile != ProfileTextImageVideo {
		t.Fatalf("profile roundtrip = %q", dto.ModalityProfile)
	}

	// 2. 协议维度与能力维度共存（正交）：textProtocol + imgProtocol + protocols。
	dto2, apiErr := env.Svc.ModelUpsert("prov-test", "mixed-model", ModelUpsertRequest{
		TextProtocol: new("anthropic"),
		ImgProtocol:  new("modelscope"),
		Protocols:    []string{"openai-compat", "anthropic"},
		Capabilities: []string{"text", "image-generate", "image-edit"},
	})
	if apiErr != nil {
		t.Fatalf("upsert2: %v", apiErr)
	}
	if dto2.TextProtocol != "anthropic" || dto2.ImgProtocol != "modelscope" {
		t.Fatalf("protocol dims lost: %+v", dto2)
	}
	if strings.Join(dto2.Capabilities, ",") != "text,image-generate,image-edit" {
		t.Fatalf("explicit capabilities lost: %v", dto2.Capabilities)
	}

	// 3. 非法能力/非法 profile → VALIDATION_ERROR。
	if _, e := env.Svc.ModelUpsert("prov-test", "bad", ModelUpsertRequest{Capabilities: []string{"telepathy"}}); e == nil || e.Code != ErrCodeValidation {
		t.Fatalf("bad capability = %v", e)
	}
	if _, e := env.Svc.ModelUpsert("prov-test", "bad", ModelUpsertRequest{ModalityProfile: "nope"}); e == nil || e.Code != ErrCodeValidation {
		t.Fatalf("bad profile = %v", e)
	}

	// 4. registry JSON 克隆往返（registry.Config() 的深拷贝路径）不丢字段。
	cfg := env.Reg.Config()
	found := false
	for _, p := range cfg.Providers {
		if p.ID != "prov-test" {
			continue
		}
		for _, m := range p.Models {
			if m.ID == "mixed-model" {
				found = true
				if len(m.Capabilities) != 3 || m.ImgProtocol != "modelscope" {
					t.Fatalf("registry clone lost fields: %+v", m)
				}
			}
		}
	}
	if !found {
		t.Fatal("mixed-model not in registry config")
	}

	// 5. YAML 序列化往返（config.yaml 持久化路径）。
	yamlBytes, err := yaml.Marshal(&cfg)
	if err != nil {
		t.Fatalf("yaml marshal: %v", err)
	}
	if !strings.Contains(string(yamlBytes), "capabilities:") {
		t.Fatal("capabilities missing from YAML output")
	}
	var reloaded config.Config
	if err := yaml.Unmarshal(yamlBytes, &reloaded); err != nil {
		t.Fatalf("yaml unmarshal: %v", err)
	}
	for _, p := range reloaded.Providers {
		for _, m := range p.Models {
			if m.ID == "mixed-model" && len(m.Capabilities) != 3 {
				t.Fatalf("YAML roundtrip lost capabilities: %+v", m)
			}
		}
	}
}

// TestModelListCrossFilters 验证多维交叉筛选：capability × protocol ×
// modalityProfile × kind × quotaType × managementMode × onlyAvailable。
func TestModelListCrossFilters(t *testing.T) {
	// 黑盒补强第 5 项后 FreeHub 模型可用性以桥接就绪态判定：
	// 接入就绪的 fakeFreeHub，保持"全部可用"断言语义不变。
	fh := newFakeFreeHub()
	fh.SetJethubReady("jethub-x", true)
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: []config.Provider{
		{
			ID: "p-manual", Name: "Manual", Prefix: "pm", BaseURL: "https://x", APIType: "openai", IsActive: true,
			Keys: []config.Key{{ID: "k1", Key: "sk-1", Name: "K1", IsActive: true}},
			Models: []config.ModelDef{
				{ID: "txt", QuotaType: "limited", Capabilities: []string{"text"}},
				{ID: "vl", QuotaType: "unlimited", Capabilities: []string{"text", "vision"}},
				{ID: "img", QuotaType: "limited", Kind: "image", ImgProtocol: "gpt", Capabilities: []string{"image-generate"}},
				{ID: "emb", QuotaType: "limited", Capabilities: []string{"embedding"}, Protocols: []string{"openai-embedding"}},
			},
		},
		{
			ID: "jethub-x", Name: "JH", Prefix: "jx", APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "a1", Key: "c", Name: "a", IsActive: true}},
			Models: []config.ModelDef{{ID: "jh-model", Capabilities: []string{"text"}}},
		},
	}})

	count := func(f ModelListFilter) int {
		res, apiErr := env.Svc.ModelList(f)
		if apiErr != nil {
			t.Fatalf("model_list %+v: %v", f, apiErr)
		}
		return res.Total
	}
	ids := func(f ModelListFilter) []string {
		res, _ := env.Svc.ModelList(f)
		var out []string
		for _, m := range res.Models {
			out = append(out, m.ID)
		}
		return out
	}

	if n := count(ModelListFilter{}); n != 5 {
		t.Fatalf("unfiltered = %d, want 5", n)
	}
	if n := count(ModelListFilter{Capability: "vision"}); n != 1 {
		t.Fatalf("capability=vision = %d, want 1", n)
	}
	if got := ids(ModelListFilter{Capability: "vision"}); len(got) != 1 || got[0] != "vl" {
		t.Fatalf("capability=vision ids = %v", got)
	}
	if n := count(ModelListFilter{Protocol: ProtoImageGpt}); n != 1 {
		t.Fatalf("protocol=image:gpt = %d, want 1", n)
	}
	if got := ids(ModelListFilter{Protocol: ProtoImageGpt}); got[0] != "img" {
		t.Fatalf("protocol=image:gpt ids = %v", got)
	}
	if n := count(ModelListFilter{Protocol: ProtoOpenAIEmbedding}); n != 1 {
		t.Fatalf("protocol=openai-embedding = %d, want 1", n)
	}
	if n := count(ModelListFilter{ModalityProfile: ProfileTextImage}); n != 1 {
		t.Fatalf("modalityProfile=text+image = %d, want 1", n)
	}
	if n := count(ModelListFilter{Kind: "image"}); n != 1 {
		t.Fatalf("kind=image = %d, want 1", n)
	}
	if n := count(ModelListFilter{QuotaType: "unlimited"}); n != 1 {
		t.Fatalf("quotaType=unlimited = %d, want 1", n)
	}
	if n := count(ModelListFilter{ManagementMode: "manual"}); n != 4 {
		t.Fatalf("managementMode=manual = %d, want 4", n)
	}
	if n := count(ModelListFilter{ManagementMode: "freehub"}); n != 1 {
		t.Fatalf("managementMode=freehub = %d, want 1", n)
	}
	// 交叉：manual + vision。
	if n := count(ModelListFilter{ManagementMode: "manual", Capability: "vision"}); n != 1 {
		t.Fatalf("manual+vision = %d, want 1", n)
	}
	// onlyAvailable：manual 4 模型（活跃 key 无锁）+ FreeHub 就绪 1 模型 = 5。
	if n := count(ModelListFilter{OnlyAvailable: true}); n != 5 {
		t.Fatalf("onlyAvailable = %d, want 5 (all keys active)", n)
	}
	// providerId 过滤（ID 与 prefix 两种写法）。
	if n := count(ModelListFilter{ProviderID: "p-manual"}); n != 4 {
		t.Fatalf("providerId=p-manual = %d, want 4", n)
	}
	if n := count(ModelListFilter{ProviderID: "pm"}); n != 4 {
		t.Fatalf("providerId=pm (prefix) = %d, want 4", n)
	}
	// includeCombos。
	res, apiErr := env.Svc.ModelList(ModelListFilter{IncludeCombos: true})
	if apiErr != nil {
		t.Fatalf("includeCombos: %v", apiErr)
	}
	_ = res

	// 非法筛选值 → VALIDATION_ERROR。
	if _, e := env.Svc.ModelList(ModelListFilter{Capability: "nope"}); e == nil || e.Code != ErrCodeValidation {
		t.Fatalf("bad capability filter = %v", e)
	}
	if _, e := env.Svc.ModelList(ModelListFilter{ModalityProfile: "nope"}); e == nil || e.Code != ErrCodeValidation {
		t.Fatalf("bad profile filter = %v", e)
	}
}

// TestModelUpsertLegacyInferenceReadOnly 验证对历史模型（无 Capabilities）
// 的 model_list 展示为推断值，但注册表配置保持原样（只读推断不写回）。
func TestModelUpsertLegacyInferenceReadOnly(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, Providers: []config.Provider{
		{
			ID: "legacy", Name: "Legacy", Prefix: "lg", BaseURL: "https://x", APIType: "openai", IsActive: true,
			Keys: []config.Key{{ID: "k", Key: "sk", Name: "K", IsActive: true}},
			Models: []config.ModelDef{
				{ID: "old-vl", QuotaType: "limited", Note: "vision capable"},
			},
		},
	}})
	res, apiErr := env.Svc.ModelList(ModelListFilter{ProviderID: "legacy"})
	if apiErr != nil {
		t.Fatalf("model_list: %v", apiErr)
	}
	if len(res.Models) != 1 {
		t.Fatalf("models = %d", len(res.Models))
	}
	m := res.Models[0]
	if m.CapabilitySource != "inferred" || !containsString(m.Capabilities, "vision") {
		t.Fatalf("legacy inference wrong: %+v", m)
	}
	// 注册表原样：Capabilities 仍为空。
	cfg := env.Reg.Config()
	for _, p := range cfg.Providers {
		for _, mm := range p.Models {
			if mm.ID == "old-vl" && len(mm.Capabilities) != 0 {
				t.Fatal("inference wrote back to registry config")
			}
		}
	}
}

// TestComboAvailableModelCountResolvesPrefix 回归 P1-4：Combo 成员
// "prefix/model" 在 provider ID != prefix 时，availableModelCount 必须先
// 解析真实 provider ID 再查询 Selector（旧实现直接传前缀 → 恒 0）。
func TestComboAvailableModelCountResolvesPrefix(t *testing.T) {
	// defaultTestProvider：ID="prov-test"，Prefix="tp"（id != prefix），
	// 双活跃 key、三模型——全部可用。
	env := newTestEnv(t, testEnvOpts{
		Providers: []config.Provider{defaultTestProvider()},
		Combos: []config.Combo{{
			ID: "c-mix", Name: "c-mix", Strategy: "fallback",
			Models: []string{"tp/gpt-4o", "tp/gpt-4o-vision", "tp/text-embedding-3"},
		}},
	})

	ov, apiErr := env.Svc.AvailabilityOverview()
	if apiErr != nil {
		t.Fatalf("availability_overview: %v", apiErr)
	}
	var ca *ComboAvailability
	for i := range ov.Combos {
		if ov.Combos[i].Name == "c-mix" {
			ca = &ov.Combos[i]
		}
	}
	if ca == nil {
		t.Fatal("combo c-mix missing from availability_overview")
	}
	if ca.AvailableModels != 3 {
		t.Fatalf("availability combo availableModelCount = %d, want 3（前缀必须解析为真实 provider ID）", ca.AvailableModels)
	}

	res, apiErr := env.Svc.ModelList(ModelListFilter{IncludeCombos: true})
	if apiErr != nil {
		t.Fatalf("model_list: %v", apiErr)
	}
	for i := range res.Combos {
		if res.Combos[i].Name == "c-mix" && res.Combos[i].AvailableModels != 3 {
			t.Fatalf("model_list combo availableModelCount = %d, want 3", res.Combos[i].AvailableModels)
		}
	}
}
