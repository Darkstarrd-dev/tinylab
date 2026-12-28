package jethub

import (
	"net/http"
	"testing"
)

// 推理端点契约：每个 bridged provider 的**真实出站 URL**。
//
// ⚠️ 这里锁死的是「整族真实缺陷」的修复（用户实测 raccoon 405 / minimax 404）：
// 出站 URL 原由 `urlutil.BuildUpstreamURL(BaseURL, 进站路径)` 构造，而多数产品的
// BaseURL 只能填 host 根（目录/积分端点共用），真实推理路径又是 provider 私有的
// —— buddy/workbuddy、lobsterai、trae、cline、raccoon、minimax 六个 provider 因此
// **全部**打到错误路径。现在改由 `Product.InferURL` 显式声明、`Customize` 原样返回。
//
// 每个期望值都有参考实现（ref/deepseek-harness-codearts/src）的端点依据，注释里
// 标出文件；qoder 族不在表内 —— 它们的 URL 由内嵌 WASM 算出。
var expectedInferenceEndpoints = map[string]string{
	"codearts":  codeartsBaseURL + "/chat/completions",         // ref llm-adapter.ts:954
	"buddy":     "https://copilot.tencent.com" + buddyChatPath, // ref buddy-adapter.ts:1621
	"workbuddy": "https://www.workbuddy.ai" + buddyChatPath,    // ref product.ts:384 + buddy-adapter.ts
	"lobsterai": lobsteraiProduct.Endpoint + lobsteraiChatPath, // ref lobsterai-adapter.ts:11
	"trae":      traeAgentHost + traeChatPath,                  // ref trae.ts:44
	"cline":     clineProduct.APIBase + clineChatPath,          // ref cline-product.ts:301
	"raccoon":   raccoonAPIBase + raccoonChatPath,              // ref raccoon-adapter.ts:431
	"loomy":     loomyProduct.APIBase + "/chat/completions",    // ref loomy-adapter.ts:487
	"minimax":   minimaxProduct.APIHost + minimaxInferPath,     // ref minimax-product.ts:192
	// ref opencode-product.ts（分支 feat/opencode-provider @ 7dd3422）：
	// baseUrl + chatPath = `https://opencode.ai/zen/v1/chat/completions`。
	"opencode": opencodeBaseURL + opencodeChatPath,
	// R6: officeace 的真实出站 URL 按**账号**算（凭据 maasBaseUrl 优先，
	// officeaceCustomize）；这里锁的是声明值/兜底值 —— 凭据读不到时
	// officeaceInferURL 回落此端点（ref officeace-product.ts）。
	"officeace": officeaceDefaultBaseURL + officeaceChatPath,
	// R6: accio 的真实出站 URL 带 per-request `?sg_k=md5(requestId)` 查询串
	// （与 body 里的 requestId 共享同一次随机）；这里锁的是声明值/兜底值，
	// Customize 部分（sg_k 形状）由 accio_test.go 的 TestAccioInferenceURL 锁。
	"accio":        accioGatewayBase + accioLLMPath,
	"autoclaw":     autoclawAPIBase + autoclawChatPath,
	"autoclawintl": autoclawIntlAPIBase + autoclawChatPath,
	"qiniu":          qiniuBaseURL + qiniuChatPath,
	"baizhi":         baizhiBaseURL + baizhiMessagesPath,
	"monkeycode":     monkeycodeProducts["monkeycode"].GatewayBaseURL + monkeycodeGatewayMessagesPath,
	"monkeycodeintl": monkeycodeProducts["monkeycodeintl"].GatewayBaseURL + monkeycodeGatewayMessagesPath,
	"magicrew":       magicrewProducts["magicrew"].Host + magicrewChatPath,
	"magicrewintl":   magicrewProducts["magicrewintl"].Host + magicrewChatPath,
	// R13: deveco 的真实推理路径在 /sse/ 网关下（私有路径，必须显式声明；
	// ref deveco.ts CHAT_PATH）。
	"deveco": devecoAPIBase + devecoChatPath, // ref deveco.ts:222
	// R13: qurwork 的标准 OpenAI 网关（apiBase 自带 /v1 段）。
	"qurwork": qurworkAPIBase + "/chat/completions", // ref qurwork.ts qurworkChatUrl
	// R14: qwenwork / qwenworkintl（真实出站 URL 由 MaaS T2 会话动态下发，这里锁兜底声明）。
	"qwenwork":     qwenworkProducts["qwenwork"].GatewayBaseURL + "/v1/chat/completions",
	"qwenworkintl": qwenworkProducts["qwenworkintl"].GatewayBaseURL + "/v1/chat/completions",
	// R14: marvis 推理端点（ref marvis-product.ts）。
	"marvis": marvisBaseURL + marvisChatPath,
}

// newInferenceURLManager wires the real product table onto a throwaway bridge.
func newInferenceURLManager(t *testing.T) *Manager {
	t.Helper()
	m := newTestManager(t).m
	b := NewBridge(m, newFakeRegistry())
	RegisterDefaultProducts(b)
	for provider := range expectedInferenceEndpoints {
		// 记一个空操作 augmenter：Customize 对已声明 InferURL 的 provider 会调用
		// Augment（真实实现需要凭据，这里只需要它被调用一次不报错）。
		m.SetAugmenter(provider, func(_ *http.Request, body []byte, _, _, _ string) ([]byte, error) {
			return body, nil
		})
	}
	return m
}

func TestInferenceEndpoints(t *testing.T) {
	m := newInferenceURLManager(t)
	req, _ := http.NewRequest(http.MethodPost, "https://tinylab.local/v1/chat/completions", nil)
	for provider, want := range expectedInferenceEndpoints {
		got, declared := m.inferURLFor(provider)
		if !declared {
			t.Errorf("%s: no InferURL declared (would fall back to BaseURL+进站路径)", provider)
			continue
		}
		if got != want {
			t.Errorf("%s: InferURL = %q, want %q", provider, got, want)
		}
		// ⚠️ accio / trae / qwenwork* 例外：accio 产出带 sg_k 查询串的 per-request URL，
		// trae 走 create_agent_task 加密通道，qwenwork* 走 T1→T2 动态 MaaS 会话——由各自专用测试覆盖。
		if provider == "accio" || provider == "trae" || provider == "qwenwork" || provider == "qwenworkintl" {
			continue
		}
		outURL, _, err := m.Customize(req, []byte(`{"model":"x","messages":[]}`), ProviderID(provider), "acct", "x")
		if err != nil {
			t.Errorf("%s: customize: %v", provider, err)
			continue
		}
		if outURL != want {
			t.Errorf("%s: customize URL = %q, want %q", provider, outURL, want)
		}
	}
}

// TestQoderFamilyHasNoDeclaredInferURL: qoder 的完整 URL（含查询串）由 WASM 算出，
// 声明 InferURL 反而会与它冲突。
func TestQoderFamilyHasNoDeclaredInferURL(t *testing.T) {
	m := newInferenceURLManager(t)
	for _, provider := range []string{"qoder", "qodercn"} {
		if url, ok := m.inferURLFor(provider); ok {
			t.Fatalf("%s must not declare InferURL (WASM computes it), got %q", provider, url)
		}
	}
}

// TestCodeartsSignatureSeesUpstreamPath: codearts 的 SDK-HMAC 签的是
// `r.URL.String()`，而代理交给 augmenter 的是**客户端**请求（进站
// `/v1/chat/completions`）⇒ canonical URI 与参考实现（签完整上游 URL）不一致，
// 真机会验签失败。Customize 必须把 URL 临时改写成上游地址再调 augmenter，且
// **用完复原**（clientReq 是活的请求对象，代理后续还要用它）。
func TestCodeartsSignatureSeesUpstreamPath(t *testing.T) {
	m := newTestManager(t).m
	b := NewBridge(m, newFakeRegistry())
	RegisterDefaultProducts(b)

	var seen string
	m.SetAugmenter("codearts", func(r *http.Request, body []byte, _, _, _ string) ([]byte, error) {
		seen = r.URL.String()
		return body, nil
	})
	req, _ := http.NewRequest(http.MethodPost, "https://tinylab.local/v1/chat/completions", nil)
	outURL, _, err := m.Customize(req, []byte(`{"model":"GLM-5.2","messages":[]}`), ProviderID("codearts"), "acct", "GLM-5.2")
	if err != nil {
		t.Fatal(err)
	}
	if want := codeartsBaseURL + "/chat/completions"; seen != want {
		t.Fatalf("signature path = %q, want %q", seen, want)
	}
	if outURL != codeartsBaseURL+"/chat/completions" {
		t.Fatalf("customize URL = %q", outURL)
	}
	// 复原：代理后续仍按客户端路径使用该请求对象。
	if req.URL.String() != "https://tinylab.local/v1/chat/completions" {
		t.Fatalf("client request URL must be restored after Customize, got %q", req.URL.String())
	}
}

// TestProductInferURLSurvivesBridgeRegistration: 产品表登记即声明（唯一真相源）。
func TestProductInferURLSurvivesBridgeRegistration(t *testing.T) {
	m := newTestManager(t).m
	b := NewBridge(m, newFakeRegistry())
	b.RegisterProduct(Product{Provider: "cline", DisplayName: "t", BaseURL: "https://api.cline.bot", InferURL: "https://api.cline.bot/custom/endpoint"})
	got, ok := m.inferURLFor("cline")
	if !ok || got != "https://api.cline.bot/custom/endpoint" {
		t.Fatalf("RegisterProduct must publish InferURL, got %q ok=%v", got, ok)
	}
	// 空 InferURL = 撤销声明。
	b.RegisterProduct(Product{Provider: "cline", DisplayName: "t", BaseURL: "https://api.cline.bot"})
	if _, ok := m.inferURLFor("cline"); ok {
		t.Fatal("empty InferURL must clear the declaration")
	}
}
