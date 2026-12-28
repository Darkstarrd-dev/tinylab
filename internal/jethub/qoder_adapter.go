package jethub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// Qoder 适配层：把代理转发的 OpenAI 请求体改造成加密端点请求（WASM 签名），
// 并在响应侧分类排队/计费/认证信号。
//
// ⚠️ 与 ref qoder-adapter.ts 的语义差异（架构性，勿「对齐」回去）：
//   - ref 的适配器自己发请求；TinyRouter 里请求由代理发出，适配层只在
//     Customize（改 URL/体/头）与 InterceptResponse（改读/分类）两个钩子里
//     介入 —— 代理对 jethub 保持零 import（窄接口注入）。
//   - 排队等待的重发走代理重试循环（同一 Key，不排除不冷却）；
//     计费锁定走 rotation 的 per-model 锁（until = UTC+8 当日 24:00）。

// errQoderAuth marks an authentication failure after a refresh attempt (the
// ONLY case that may refresh credentials — never on queue/billing).
var errQoderAuth = errors.New("qoder: authentication failed (credential refreshed)")

// qoderSessionKey / session cache: one WASM context per account, reused
// across requests (ref: 实例不线程安全，一个账号一个实例即可). The entry is
// rebuilt whenever the bearer token changes (refresh → new auth fields).
type qoderSessionKey struct {
	provider string
	account  string
}

type qoderSessionEntry struct {
	tokenFP string
	infer   *qoderEncryptedInfer
}

var qoderInferSessions = struct {
	mu sync.Mutex
	m  map[qoderSessionKey]*qoderSessionEntry
}{m: map[qoderSessionKey]*qoderSessionEntry{}}

func qoderTokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

// qoderInferSessionFor returns the cached context for an account, rebuilding
// it when the credential changed.
func qoderInferSessionFor(provider, accountID string, cred *QoderCredential, host string) (*qoderEncryptedInfer, error) {
	token := QoderBearerToken(cred)
	fp := qoderTokenFingerprint(token)
	key := qoderSessionKey{provider, accountID}
	qoderInferSessions.mu.Lock()
	defer qoderInferSessions.mu.Unlock()
	if e, ok := qoderInferSessions.m[key]; ok && e.tokenFP == fp {
		return e.infer, nil
	}
	inf, err := newQoderEncryptedInfer(QoderWasmUserInfo{
		UID:                cred.UID,
		SecurityOauthToken: token,
	}, cred.MachineID, host)
	if err != nil {
		return nil, err
	}
	qoderInferSessions.m[key] = &qoderSessionEntry{tokenFP: fp, infer: inf}
	return inf, nil
}

// Customize implements proxy.RequestCustomizer. Only qoder/qodercn customize
// (outURL != ""); every other bridged provider falls through to its Augment
// hook with outURL == "" (the proxy then builds the default URL).
//
// ⚠️ 出站 URL 的真相有**三个来源**，优先级如下：
//  1. qoder 族 —— WASM 算出的加密推理端点（下面第一支）；
//  2. `Manager.inferURLFor(provider)` —— 产品表 `Product.InferURL` 显式声明的
//     完整端点（buddy/workbuddy、lobsterai、trae、cline、raccoon、minimax 都
//     属于这一类：BaseURL 是 host 根，真实路径是 provider 私有的，靠
//     `urlutil.BuildUpstreamURL` 拼必错）；
//  3. 默认 —— `BaseURL + 进站路径`（codearts / loomy：它们的 BaseURL 自带
//     版本路径段，拼出来正好对）。
func (m *Manager) Customize(r *http.Request, body []byte, providerID, keyID, upstreamModel string) (string, []byte, error) {
	provider, ok := ProviderNameFromID(providerID)
	if !ok {
		out, err := m.Augment(r, body, providerID, keyID, upstreamModel)
		return "", out, err
	}
	if provider == "qoder" || provider == "qodercn" {
		return m.qoderCustomize(r, body, provider, keyID, upstreamModel)
	}
	// R6: officeace 的出站 URL **按账号**算（凭据里的 maasBaseUrl 是华为
	// 下发的专属网关，打默认域是 401 APIG.1009，ref §5.7）—— 不能走下面
	// 的静态 InferURL 分支，同 qoder 族由 Customize 算 URL。
	if provider == "officeace" {
		return m.officeaceCustomize(r, body, provider, keyID, upstreamModel)
	}
	// R6: accio 的出站 URL 带 per-request `sg_k=md5(requestId)` 查询串，而
	// requestId 同时写进 body —— URL 与 body 共享同一次随机，静态 InferURL
	// 表达不了这个耦合（qoder 族同理由）。
	if provider == "accio" {
		return m.accioCustomize(r, body, provider, keyID, upstreamModel)
	}
	// R12: modelscope 支持单 provider 账号级站点（cn → .cn / intl → .ai），按账号解析 URL。
	if provider == "modelscope" {
		return m.modelscopeCustomize(r, body, provider, keyID, upstreamModel)
	}
	// R14: trae 默认走 create_agent_task（AES-256-GCM 加密体 + X-Helios/X-Medusa），
	// 可通过 DSH_TRAE_CHAT_TRANSPORT=legacy 回退旧 llm_utils_chat。
	if provider == "trae" {
		return m.traeCustomize(r, body, provider, keyID, upstreamModel)
	}
	// R14: qwenwork / qwenworkintl 经 T1→T2 会话桥获取动态 MaaS base_url 并分派 OpenAI / Anthropic 协议。
	if provider == "qwenwork" || provider == "qwenworkintl" {
		return m.qwenworkCustomize(r, body, provider, keyID, upstreamModel)
	}
	// 显式声明的完整推理端点（见 Product.InferURL 的注释：整族 404/405 缺陷）。
	if full, declared := m.inferURLFor(provider); declared {
		// ⚠️ 让**签名类** augmenter 看到上游 URL：代理交给 augmenter 的是客户端
		// 请求对象，其 URL 是进站路径（`/v1/chat/completions`），而 codearts 的
		// SDK-HMAC 签的是 `r.URL.String()`，参考实现签的是完整上游 URL
		// （canonical URI 不一致 ⇒ 真机验签会失败，而探针因为自建上游 URL 反而
		// 签对 —— 「重测通过但正常调用 401」就是它）。
		//
		// 用**浅拷贝**（r.WithContext：Header map 共享 → augmenter 的头改写仍然
		// 落到代理读的 clientReq.Header 上）+ 只改拷贝的 URL：原请求对象不被
		// 污染，而原始进站路径随 context 一起传下去（minimax 靠它判进站协议）。
		augReq := r
		if r.URL != nil {
			if parsed, perr := url.Parse(full); perr == nil {
				augReq = r.WithContext(withClientEntryPath(r.Context(), r.URL.Path))
				augReq.URL = parsed
			}
		}
		out, err := m.Augment(augReq, body, providerID, keyID, upstreamModel)
		if err != nil {
			return "", nil, err
		}
		return full, out, nil
	}
	out, err := m.Augment(r, body, providerID, keyID, upstreamModel)
	return "", out, err
}

// qoderCustomize builds the encrypted request: client OpenAI body → payload
// (pure builder) → WASM prepareInfer → url/headers/body. ⚠️ The WASM-signed
// headers REPLACE all client headers (Authorization is `Bearer COSY.<载荷>.<签名>`
// — letting a plain Bearer win means 403 Signature invalid).
func (m *Manager) qoderCustomize(r *http.Request, body []byte, provider, accountID, upstreamModel string) (string, []byte, error) {
	cred, err := m.qoderCredentialFor(provider, accountID)
	if err != nil {
		return "", nil, err
	}
	if cred.UID == "" {
		return "", nil, fmt.Errorf("jethub: qoder account %s 缺少 uid（无法生成加密推理请求，请重新登录）", accountID)
	}
	p := qoderProduct(provider)
	if p == nil {
		return "", nil, fmt.Errorf("jethub: unknown qoder product %q", provider)
	}
	inf, err := qoderInferSessionFor(provider, accountID, cred, p.EncryptedInferBase)
	if err != nil {
		return "", nil, err
	}
	inputs := qoderExtractInferInputs(body)
	meta := qoderModelMetaFor(provider, upstreamModel)
	// ⚠️ business 必填（缺了路由到故障节点）；model key 是目录 key。
	ask := &qoderInferAsk{
		ModelKey:        upstreamModel,
		UserText:        inputs.UserText,
		SystemText:      inputs.SystemText,
		IsReasoning:     meta.Reasoning,
		History:         inputs.History,
		MaxTokens:       inputs.MaxTokens,
		ReasoningEffort: inputs.ReasoningEffort,
		IsVl:            meta.Vl,
		SessionType:     qoderSessionTypeFor(meta),
		ContextWindow:   meta.Ctx,
		MaxInputTokens:  meta.Ctx,
		DisplayName:     qoderModelDisplayName(provider, upstreamModel),
		Business:        map[string]any{"type": "agent"},
		Tools:           inputs.Tools,
		RequestID:       qoderRandomID(),
		SessionID:       qoderRandomID(),
	}
	payload, err := json.Marshal(buildQoderInferPayload(ask))
	if err != nil {
		return "", nil, fmt.Errorf("jethub: qoder payload marshal: %w", err)
	}
	prepared, err := inf.prepareInfer(string(payload), upstreamModel, "system")
	if err != nil {
		return "", nil, err
	}
	for k, v := range prepared.Headers {
		r.Header.Set(k, v)
	}
	// 补官方请求层的形态头 Cosy-MachineOS（只补缺失，不碰签名头；ref qoder-align.ts）。
	qoderAlignHeaders(r)
	if r.Header.Get("Content-Type") == "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return prepared.URL, []byte(prepared.Body), nil
}

// qoderSessionTypeFor 仅对桌面 app 专属模型（HungerG/hmodel）切 session_type=app，
// 普通模型继续走 CLI 身份（空串 → 默认 qodercli）。ref a5db68ea/0aea4305。
func qoderSessionTypeFor(meta qoderModelMeta) string {
	if meta.AppOnly {
		return "app"
	}
	return ""
}

// qoderModelDisplayName resolves the display name for model_config
// (官方 Uyc() 的 10 字段之一 —— 必须含模型名与版本，不能只写厂商).
func qoderModelDisplayName(provider, modelID string) string {
	table := qoderFallbackModels()
	if provider == "qodercn" {
		table = qoderCNFallbackModels()
	}
	for _, md := range table {
		if md.ID == modelID && md.Alias != "" {
			return md.Alias
		}
	}
	return modelID
}

// InterceptResponse implements proxy.ResponseInterceptor for the bridged
// providers that need a response-side hook: the qoder family (HTTP 403
// channel + SSE in-stream channel — ONE implementation, both call sites;
// forking them is how the SSE channel got missed the first time) and minimax
// (Anthropic SSE → OpenAI chunk conversion).
func (m *Manager) InterceptResponse(clientReq *http.Request, resp *http.Response, providerID, keyID, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	provider, ok := ProviderNameFromID(providerID)
	if !ok {
		return nil, 0, nil
	}
	if provider == "minimax" || provider == "minimaxintl" {
		return m.minimaxInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	if provider == "buddy" || provider == "workbuddy" {
		// buddy 族：**模型饱和 14003 也是 HTTP 429**，必须先于通用 429 分支
		// 识别（否则一个模型级信号会把整个账号池逐个锁死 —— ref 29a42ea 的
		// 用户报障「第一次用 space-bunny 就报所有账号均受限」）。
		return m.buddyInterceptResponse(resp, upstreamModel)
	}
	if provider == "codearts" {
		// CodeArts 用 HTTP 200 + 流内 `error_code` 表达限流/排队/权益错误
		// （用户实测：客户端只看到空回复）。见 codearts_response.go。
		return m.codeartsInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	// R12：以下五家此前没有响应侧拦截（HTTP 200 + 流内错误帧会被当成功空流吞掉）。
	switch provider {
	case "trae":
		// SOLO 私有 SSE → OpenAI chunk；流内 4001/4027 确定性失败、4006/1005 额度锁。
		return m.traeInterceptResponse(resp, upstreamModel, isStream)
	case "lobsterai":
		return m.lobsteraiInterceptResponse(resp, keyID, upstreamModel, isStream)
	case "cline":
		// cline 的 429 不发 Retry-After，解禁时长在正文 `Try again in 19h 39m`。
		return m.clineInterceptResponse(resp, upstreamModel)
	case "loomy":
		return m.loomyInterceptResponse(resp, upstreamModel, isStream)
	case "raccoon":
		return m.raccoonInterceptResponse(resp, upstreamModel, isStream)
	case "qiniu":
		return m.qiniuInterceptResponse(resp, upstreamModel, isStream)
	case "baizhi":
		return m.baizhiInterceptResponse(clientReq, resp, upstreamModel, isStream)
	case "monkeycode", "monkeycodeintl":
		return m.monkeycodeInterceptResponse(clientReq, resp, upstreamModel, isStream)
	case "magicrew", "magicrewintl":
		return m.magicrewInterceptResponse(resp, keyID, upstreamModel, isStream)
	case "deveco":
		// deveco：自研 SSE，错误几乎不用 HTTP 状态码表达（200 + 流内 error /
		// 200 + 裸 errorCode / 4xx + {error}）。首帧探视归一分类，正常流字节还原。
		return m.devecoInterceptResponse(resp, upstreamModel, isStream)
	case "qurwork":
		// qurwork：标准 OpenAI 网关，错误全用 HTTP 状态码表达——只有 402
		// （积分预算耗尽）需要拦截锁到 UTC+8 次日零点，其余透传代理原生分类。
		return m.qurworkInterceptResponse(resp, upstreamModel)
	case "modelscope":
		return m.modelscopeInterceptResponse(resp, upstreamModel)
	case "qwenwork", "qwenworkintl":
		return m.qwenworkInterceptResponse(clientReq, resp, provider, keyID, upstreamModel, isStream)
	case "marvis":
		return m.marvisInterceptResponse(resp, upstreamModel)
	}
	if provider == "opencode" {
		// opencode：额度错误带 401/403 也必须按**响应体语义**分类（状态码会
		// 把「额度用尽」误报成「key 失效」）；非流式客户端由本端聚合 SSE。
		return m.opencodeInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	if provider == "zcode" {
		// zcode：Anthropic SSE → OpenAI 转换 + 业务码分类（3009/1005/1113/
		// 3007/3012/1002，判据全在正文——状态码会把并发限流与额度耗尽混为一谈）。
		return m.zcodeInterceptResponse(clientReq, resp, keyID, upstreamModel, isStream)
	}
	if provider == "accio" {
		// accio：Gemini 风格顶层帧 → OpenAI chunk / Anthropic event 转换 +
		// 流内 error_code 分类（"200" 成功哨兵、"402" 计费锁；HTTP 402 同义）。
		return m.accioInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	if provider == "codely" {
		// codely：402 = 积分预算耗尽 ⇒ 锁到 UTC+8 次日 24:00（不是通用 120s），
		// 其余状态交给代理常规分类。
		retryMs, err := m.codelyInterceptResponse(resp, keyID, upstreamModel)
		return nil, retryMs, err
	}
	if provider != "qoder" && provider != "qodercn" {
		return nil, 0, nil
	}
	return m.qoderInterceptResponse(resp, provider, keyID, upstreamModel, isStream)
}

func (m *Manager) qoderInterceptResponse(resp *http.Response, provider, accountID, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	// ① HTTP 状态层：401/403 的语义互不相同（排队/计费/认证/重复），绝不能合并。
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		text := string(raw)
		if info := ParseQueueError(text); info != nil {
			ms, ok := QueueDelayMS(info)
			if !ok {
				// 上游一个延迟字段都没给 ⇒ 兜底 10s（ref dd297ab：兜底语义
				// 从「1s」改为 QueueFallbackDelayMS，避免把机会烧成忙重试）。
				ms = QueueFallbackDelayMS
			}
			return nil, ms, nil // 排队 → 等待后同一 Key 重发
		}
		var probe struct {
			Code json.RawMessage `json:"code"`
		}
		_ = json.Unmarshal(raw, &probe)
		var code any
		hasCode := len(probe.Code) > 0 && json.Unmarshal(probe.Code, &code) == nil
		if (hasCode && IsBillingBusinessCode(code)) || LooksLikeBillingError(text) {
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: fmt.Sprintf("qoder: Billing daily count exceeded (%s)", fmtQueueCode(code)),
			}
		}
		if resp.StatusCode == http.StatusUnauthorized || (hasCode && fmtQueueCode(code) == "105") {
			// 认证失败：续期凭据（唯一该走 refresh 的情形）后报错换路。
			if err := m.RefreshQoderAccount(context.Background(), provider, accountID); err != nil {
				return nil, 0, fmt.Errorf("qoder: 认证失败且续期失败（HTTP %d）：%v", resp.StatusCode, err)
			}
			return nil, 0, errQoderAuth
		}
		if strings.Contains(text, "duplicate_request") {
			return nil, 100, nil // 重复请求 → 直接重发（不续期）
		}
		return nil, 0, fmt.Errorf("qoder: HTTP %d: %.300s", resp.StatusCode, text)
	}
	if resp.StatusCode >= 400 {
		return nil, 0, nil // 其他错误原样透传（代理统一处理）
	}
	// ② 200 + SSE：peek 首帧分类（错误帧恒在第一帧；内容开始后再重试会重复输出）。
	if !isStream {
		return nil, 0, nil // 非流式：原样透传
	}
	peeked, firstLine, perr := qoderPeekFirstDataLine(resp.Body)
	first := strings.TrimSpace(firstLine)
	if first != "" && strings.HasPrefix(first, "data:") {
		payload := strings.TrimSpace(strings.TrimPrefix(first, "data:"))
		if payload != "[DONE]" {
			// ⚠️ 判据与转换路径**同一处**（qoderClassifyInner 的结构分类）：
			// 用字符串嗅探 `"choices"` 会把 `body: null` 的心跳帧误判成业务
			// 错误（ref 1846449 / issue IKJOZ8）。
			if inner, ok := qoderEnvelopeInnerText(payload); ok && qoderClassifyInner(inner) == qoderInnerError {
				ms, perr, handled := qoderClassifyErrorFrame(inner)
				if handled {
					if perr == errQoderAuth {
						if err := m.RefreshQoderAccount(context.Background(), provider, accountID); err != nil {
							return nil, 0, fmt.Errorf("qoder: 认证失败且续期失败：%v", err)
						}
					}
					return nil, ms, perr
				}
				// 未知错误：照样转发（信封已剥、code 保真）。
			}
		}
	}
	_ = perr // peek 中断（EOF/超长）不影响转发 —— 已读字节随 reader 一起走
	return newQoderEnvelopeReader(resp.Body, peeked), 0, nil
}
