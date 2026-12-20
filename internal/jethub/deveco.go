package jethub

// DevEco Code（华为 DevEco Studio 内置模型通道）——R13 上游同步新增渠道
// （ref 59f980e1 族：deveco-product.ts / deveco-oauth.ts / deveco.ts）。
//
// ## 这条通道是什么
//
// 华为 DevEco Studio 的 AI 编程助手自带一条**内置免费模型通道**：用户用华为
// 账号（中国站 siteId=1）走网页登录拿到 accessToken，之后模型目录与推理请求
// 都打 `https://cn.devecostudio.huawei.com`。与既有的 codearts（华为云
// CodeArts）虽然同为华为系，但协议完全不同源（浏览器 OAuth 换证 + 自研 SSE，
// 而非 SDK-HMAC-SHA256 签名 + STS），独立实现。
//
// ## 登录（纯 HTTP 本地回环 OAuth，无 CDP/浏览器捕获依赖）
//
//	① 监听 127.0.0.1:10101（被占回退随机端口；只绑回环——绑 0.0.0.0 等于让
//	   同局域网机器向这个端口投递伪造 code+tempToken）
//	② 打开 {apiBase}/console/DevEcoIDE/apply?port=&appid=1008&code=<32hex nonce>
//	③ 授权页回调 http://127.0.0.1:<port>/callback?code&tempToken&siteId&quit
//	④ code 与 nonce 逐字比对（不等只能继续等——授权页可能先发别的帧）
//	⑤ 两步换证：tempToken → 裸 JWT 文本（浏览器 UA）→ jwToken/check →
//	   {status:true, userInfo:{accessToken,...}}（30m access + ~30天 jwt）
//
// ⚠️ 换证链必须用**浏览器 UA**，推理面用 `deveco/0.2.0` CLI UA——混用会让
// 换证在某个环节被拒，且报错形态很含糊（ref deveco-product.ts）。
//
// ## 续期
//
// access 约 30 分钟且**无法解析 exp**（136 字符不透明串），只能本地按
// now+30m 记账；长期 JWT 约 30 天且是**唯一续期材料**（上游 refreshToken
// 实测恒为空串 ⇒ refreshable = jwt 非空）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	crand "crypto/rand"
)

// 端点与协议常量（ref DEVECO 产品表，唯一真相源）。
const (
	devecoLoginApplyPath   = "/console/DevEcoIDE/apply"
	devecoCallbackPath     = "/callback"
	devecoLoginSuccessPath = "/console/DevEcoCode/loginSuccess"
	devecoLoginFailedPath  = "/console/DevEcoCode/loginFailed"
	devecoAppID            = "1008"

	// 推理 UA（CLI 形态）；换证链另用浏览器 UA（devecoBrowserUserAgent）。
	devecoUserAgent = "deveco/0.2.0"
	// ⚠️ 换证端点按浏览器特征校验：必须用浏览器 UA，不能用推理 UA。
	devecoBrowserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	devecoXClient  = "cli"
	devecoXProject = "global"
	// 实测 CLI.0.2.0；上游对该值不敏感，但目录 query 的 localVersion 必须恒 0
	// （真实版本号会让服务端返回「空增量目录」）。
	devecoPluginVersion = "CLI.0.2.0"

	devecoTempTokenCheckPath = "/authrouter/auth/api/temptoken/check"
	devecoJwtCheckPath       = "/authrouter/auth/api/jwToken/check"
	devecoModelConfigPath    = "/codeGenie/modelConfig"
	// 对话路径在 /sse/ 网关下：**必带 Chat-Id**（缺它回 400
	// "SSE request missing header:Chat-Id"）。
	devecoChatPath         = "/sse/codeGenie/maas/v2/chat/completions"
	devecoNoStreamChatPath = "/sse/codeGenie/maas/v2/no-stream/chat/completions"
	devecoCreditQueryPath  = "/codeGenie/credit/query"
	// 未启用积分时的旧 token 配额窗口端点（积分查询的回退目标）。
	devecoUsageQuotaPath = "/sse/codeGenie/queryUsageQuota"

	// access 有效期：本地记账（上游不下发 exp）。
	devecoAccessTokenTTLMS = 30 * 60 * 1000
	// 首选回调端口（与官方 CLI 一致）；被占回退随机端口。
	devecoPreferredCallbackPort = 10101
	// 登录等待预算（官方 CLI 的 timeout=600000）。
	devecoLoginBudget = 10 * time.Minute
	// 换证链单请求超时。
	devecoExchangeTimeout = 10 * time.Second

	// 结构化思考（thinking:{type:"enabled"}）所需的最小输出预算：思考内容同样
	// 计入 completion_tokens，预算极小时「想了很久、一个字没回」。512 是保守
	// 门限，可上调**不要**下调。
	devecoMinThinkingMaxTokens = 512
	// 输出预算的地板（ref DEVECO_MIN_MAX_TOKENS）。
	devecoMinMaxTokens = 128
	// 客户端未给 max_tokens 时的默认输出预算（ref DEVECO_DEFAULT_MAX_OUTPUT_TOKENS）。
	devecoDefaultMaxOutputTokens = 8192
)

// devecoAPIBase 是站点 origin（不带尾斜杠）。var：测试可指向 mock。
var devecoAPIBase = "https://cn.devecostudio.huawei.com"

// DevecoCredential 是落盘凭据（snake_case 与上游 userInfo 字段同名；
// 全部进 jethub 加密凭据容器，任何 API 响应/日志零输出明文）。
type DevecoCredential struct {
	// AccessToken 推理/目录请求的 Bearer（136 字符不透明串，不是 JWT）。
	AccessToken string `json:"access_token"`
	// JWT 长期 JWT（续期的唯一材料；换证链第 ② 步的裸文本响应体）。
	JWT string `json:"jwt,omitempty"`
	// RefreshToken 上游实测恒为空串，保留仅为兼容（续期不靠它）。
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAtMs access 过期时刻（毫秒；本地按 now+30m 记账）。
	ExpiresAtMs int64 `json:"expires_at,omitempty"`
	// UserID 账号 id（稳定身份，判重与池内对账用；换发的令牌不能当身份）。
	UserID string `json:"user_id,omitempty"`
	// UserName 展示名（实测形如 demo****）。
	UserName string `json:"user_name,omitempty"`
	// RealName 是否实名（实测 false 仍可推理 ⇒ 仅提示性状态，不阻断）。
	// 三态：nil=读不到，false=明确未实名（两者语义不同，但都不阻断）。
	RealName *bool `json:"real_name,omitempty"`
	// SiteID 地区站点（实测 "1" = 中国站；本渠道只接受它）。
	SiteID string `json:"site_id,omitempty"`
}

// devecoCredentialExpiresAtMs 归一过期时刻：上游可能给秒级，统一按毫秒读；
// 非正值视为「没有」。
func devecoCredentialExpiresAtMs(cred *DevecoCredential) int64 {
	if cred == nil || cred.ExpiresAtMs <= 0 {
		return 0
	}
	return cred.ExpiresAtMs
}

// devecoRefreshable 续期材料判据：长期 JWT 非空即可续期（refreshToken 恒空）。
func devecoRefreshable(cred *DevecoCredential) bool {
	return cred != nil && strings.TrimSpace(cred.JWT) != ""
}

// devecoParseCredential 解析凭据 JSON；形状不合法（缺 access_token）返回
// false——**不伪造空凭据**（空白 token 等于「已登录但永远 401」）。
func devecoParseCredential(raw []byte) (*DevecoCredential, bool) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, false
	}
	var cred DevecoCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil, false
	}
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, false
	}
	return &cred, true
}

// devecoCredentialFor 读取并解析指定账号的凭据。
func (m *Manager) devecoCredentialFor(accountID string) (*DevecoCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "deveco" {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential("deveco", acc.CredentialRef)
	if !ok {
		return nil, fmt.Errorf("jethub: deveco credential missing for account %s", accountID)
	}
	cred, ok := devecoParseCredential(raw)
	if !ok {
		return nil, fmt.Errorf("jethub: deveco credential invalid for account %s (re-login required)", accountID)
	}
	return cred, nil
}

// ── 上游 ID 生成（形状复刻官方 CLI）───────────────────────────────────────

const devecoBase62Chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var devecoTSOnce sync.Once

// devecoNewSessionID 生成上游会话 ID：`ses_` + 12 位 48bit 时间戳 hex（降序）
// + 14 位 base62 = 30 字符。上游只校验存在性，但形状不对会被日志/风控当成
// 非官方客户端 ⇒ 按官方形状生成。
func devecoNewSessionID() string {
	return "ses_" + devecoTimestampHex(true) + devecoRandomBase62(14)
}

// devecoNewMessageID 生成单条消息 ID（`msg_` + 升序时间戳 + base62，30 字符）。
// 每请求新生成，不参与限流。
func devecoNewMessageID() string {
	return "msg_" + devecoTimestampHex(false) + devecoRandomBase62(14)
}

// devecoNewChatID 生成会话内通道 ID：32 位小写 hex，与 Session-Id 稳定绑定
// （1:1，只有会话轮换时才换新的）。
func devecoNewChatID() string { return randomHex(16) }

// devecoTimestampHex 生成 12 位 48bit 时间戳 hex；descending 取反（session 用
// 降序，message 用升序——与官方 CLI 一致）。
func devecoTimestampHex(descending bool) string {
	ms := time.Now().UnixMilli()
	value := uint64(ms)*0x1000 + uint64(time.Now().Nanosecond()/100000)
	if descending {
		value = ^value
	}
	value &= (1 << 48) - 1
	return fmt.Sprintf("%012x", value)
}

// devecoRandomBase62 生成 length 位 base62 随机串（每字节取模 62，与官方同形）。
func devecoRandomBase62(length int) string {
	b := make([]byte, length)
	if _, err := crand.Read(b); err != nil {
		// crypto/rand 失败是 init 期契约之外的运行时异常：退化为时间派生（不崩）。
		ms := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(ms >> (uint(i%8) * 8))
		}
	}
	var out strings.Builder
	for _, x := range b {
		out.WriteByte(devecoBase62Chars[int(x)%62])
	}
	return out.String()
}

// ── 请求头 ────────────────────────────────────────────────────────────────

// devecoChatHeaders 对话请求头全集。三个 ID 头的关系：1 Session-Id :
// 1 Chat-Id : N x-deveco-request。**Chat-Id 是必需头**。
//
// ⚠️ Content-Type 恒为 application/json（请求体是 JSON）；Accept 才是「接受
// 什么响应」的声明位置（实测全通配 */*）。不要为收 SSE 把 Content-Type 改成
// text/event-stream——上游读不到 JSON body，model 被读成空串，全链路 400。
func devecoChatHeaders(cred *DevecoCredential, sessionID, chatID, messageID string) map[string]string {
	return map[string]string{
		"Authorization":    "Bearer " + cred.AccessToken,
		"Content-Type":     "application/json",
		"Chat-Id":          chatID,
		"Session-Id":       sessionID,
		"x-deveco-client":  devecoXClient,
		"x-deveco-project": devecoXProject,
		"x-deveco-request": messageID,
		"x-deveco-session": sessionID,
		"User-Agent":       devecoUserAgent,
		"lang":             "en",
		"Accept":           "*/*",
	}
}

// devecoAuthHeaders 目录/积分请求头（普通 GET/POST，不需要 Chat-Id/Session-Id）。
func devecoAuthHeaders(cred *DevecoCredential) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + cred.AccessToken,
		"Content-Type":  "application/json",
		"User-Agent":    devecoUserAgent,
		"Accept":        "*/*",
	}
}

// devecoJwtCheckHeaders 换证/续期请求头。两个非常规点：JWT 放**自定义头
// `jwtToken`**（不是 Authorization），且用 `refresh` 头切换「换 access」与
// 「续 access」两种语义；UA 必须用浏览器 UA。
func devecoJwtCheckHeaders(jwtToken string, refresh bool) map[string]string {
	refreshStr := "false"
	if refresh {
		refreshStr = "true"
	}
	return map[string]string{
		"refresh":         refreshStr,
		"jwtToken":        jwtToken,
		"User-Agent":      devecoBrowserUserAgent,
		"Accept-Language": "zh-CN",
	}
}

// ── URL 构造 ─────────────────────────────────────────────────────────────

// devecoLoginURL 拉起授权页（port 是必填参数，必须是**实际**监听端口）。
func devecoLoginURL(port int, nonce string) string {
	query := url.Values{
		"port":  {fmt.Sprintf("%d", port)},
		"appid": {devecoAppID},
		"code":  {nonce},
	}
	return devecoAPIBase + devecoLoginApplyPath + "?" + query.Encode()
}

// devecoTempTokenCheckURL tempToken → 裸 JWT。tempToken 可能带 `&` 尾巴
// （调用方先截断），这里仍做 URL 编码双重保险。响应体是**裸 JWT 文本**。
func devecoTempTokenCheckURL(tempToken string) string {
	query := url.Values{
		"tempToken": {tempToken},
		"site":      {"CN"},
		"version":   {"1.0.0"},
		"appid":     {devecoAppID},
	}
	return devecoAPIBase + devecoTempTokenCheckPath + "?" + query.Encode()
}

// devecoJwtCheckURL JWT → accessToken / 续期（JWT 走请求头）。
func devecoJwtCheckURL() string { return devecoAPIBase + devecoJwtCheckPath }

// devecoModelConfigURL 模型目录。localVersion 必须恒 0（空增量目录陷阱）。
func devecoModelConfigURL() string {
	query := url.Values{
		"localVersion":  {"0"},
		"pluginVersion": {devecoPluginVersion},
	}
	return devecoAPIBase + devecoModelConfigPath + "?" + query.Encode()
}

// ── 登录（两步式：先返回 URL，后台等回调 + 换证）─────────────────────────

// StartDevecoLogin 启动华为账号浏览器登录：立即返回登录 URL 与结果通道。
// openURL 非 nil 时异步打开（调用方经 browserlaunch 选择器传入）。
//
// ⚠️ 只允许在用户显式点击「+新建账号」的登录启动 API 中触发（WebHub 未就绪
// 绝不自动弹窗红线的延伸）：status/probe/balance/后台轮询/Harness 一律不得
// 走到这里。
func StartDevecoLogin(openURL func(string)) (*StartedLogin, error) {
	nonce := randomHex(16) // 32 位 hex：登录 URL 的 code，回调必须逐字带回

	ctx, cancel := context.WithCancel(context.Background())
	ln, port, err := listenCallbackPortPreferred(devecoPreferredCallbackPort)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("deveco: 登录回调端口监听失败: %w", err)
	}

	result := make(chan LoginOutcome, 1)
	var settleMu sync.Mutex
	settled := false
	exchanging := false
	settle := func(outcome LoginOutcome) {
		settleMu.Lock()
		defer settleMu.Unlock()
		if settled {
			return
		}
		settled = true
		deliver(result, outcome)
	}
	fail := func(err error) { settle(LoginOutcome{Err: err}) }

	mux := http.NewServeMux()
	mux.HandleFunc(devecoCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		settleMu.Lock()
		isSettled, isExchanging := settled, exchanging
		settleMu.Unlock()
		// 已结束的流程：再来的回调（刷新/重放）只回提示，不重复换证。
		if isSettled {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, "登录流程已结束，可以关闭此页面了")
			return
		}
		// 并发回调（授权页重放）：只让第一个进入换证链，避免重复消费 tempToken。
		if isExchanging {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, "正在换取凭据，请稍候…")
			return
		}
		query := r.URL.Query()
		truthy := func(v string) bool {
			v = strings.ToLower(strings.TrimSpace(v))
			return v != "" && v != "false" && v != "0"
		}
		if truthy(query.Get("quit")) || truthy(query.Get("access_denied")) {
			// 用户主动取消：终态（不是「还没轮到」）。
			http.Redirect(w, r, devecoAPIBase+devecoLoginFailedPath, http.StatusFound)
			fail(fmt.Errorf("deveco: 你在浏览器里取消了登录（回调带 quit/access_denied）。请在 Free Hub 的 DevEco 面板重试，并在华为授权页点「允许」"))
			return
		}
		// ⚠️ 决定性的一行：code 是本地 nonce，**不等只能继续等**（授权页可能
		// 先发别的帧或上一页面残留的回调；把「还没轮到」判成失败是最容易写错处）。
		if strings.TrimSpace(query.Get("code")) != nonce {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "登录回调参数不匹配，继续等待官方页面的回调")
			return
		}
		// 只支持中国站（实测只有 siteId=1 可用）。
		siteID := strings.TrimSpace(query.Get("siteId"))
		if siteID != "1" {
			http.Redirect(w, r, devecoAPIBase+devecoLoginFailedPath, http.StatusFound)
			site := siteID
			if site == "" {
				site = "缺失"
			}
			fail(fmt.Errorf("deveco: 登录回调的站点不受支持（siteId=%s）：本渠道只支持中国站（siteId=1）的华为账号", site))
			return
		}
		// ⚠️ 上游的 tempToken 可能带 `&` 尾巴 ⇒ 先截断到第一个 `&`。
		tempToken := strings.TrimSpace(query.Get("tempToken"))
		if idx := strings.Index(tempToken, "&"); idx >= 0 {
			tempToken = strings.TrimSpace(tempToken[:idx])
		}
		if tempToken == "" {
			http.Redirect(w, r, devecoAPIBase+devecoLoginFailedPath, http.StatusFound)
			fail(fmt.Errorf("deveco: 登录回调缺少 tempToken：授权页可能没有把结果完整回传。请重新登录；若反复出现，请确认浏览器没有拦截本地回调（127.0.0.1）"))
			return
		}
		settleMu.Lock()
		exchanging = true
		settleMu.Unlock()
		cred, err := devecoExchangeTempToken(ctx, tempToken)
		settleMu.Lock()
		exchanging = false
		settleMu.Unlock()
		if err != nil {
			http.Redirect(w, r, devecoAPIBase+devecoLoginFailedPath, http.StatusFound)
			fail(err)
			return
		}
		// 先给浏览器成功收尾页（别让用户对着白屏），再落定结果。
		http.Redirect(w, r, devecoAPIBase+devecoLoginSuccessPath, http.StatusFound)
		data, _ := json.Marshal(cred)
		settle(LoginOutcome{
			CredentialJSON: data,
			ExpiresAt:      cred.ExpiresAtMs,
			Refreshable:    devecoRefreshable(cred),
		})
	})

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
	}
	go func() { _ = server.Serve(ln) }()
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	go func() {
		select {
		case <-time.After(devecoLoginBudget):
			fail(fmt.Errorf("deveco: 登录超时（%d 秒内未完成）：没等到浏览器把授权结果送回本地回调。请重试；若浏览器没自动打开，请手动打开面板上显示的登录地址", int(devecoLoginBudget.Seconds())))
			cancel()
		case <-ctx.Done():
		}
	}()

	loginURL := devecoLoginURL(port, nonce)
	if openURL != nil {
		go openURL(loginURL)
	}
	return &StartedLogin{LoginURL: loginURL, Result: result, cancel: cancel}, nil
}

// StartDevecoLoginWithBrowser 经 manager 注册的浏览器打开器启动登录
// （opt = 「+新建账号」对话框里选的浏览器/会话；零值 = 记住的偏好）。
func (m *Manager) StartDevecoLoginWithBrowser(opt OpenOptions) (*StartedLogin, error) {
	return StartDevecoLogin(func(u string) { m.openURLWithBrowser(u, opt) })
}

// ── 两步换证 ─────────────────────────────────────────────────────────────

// devecoExchangeTempToken 两步换证：tempToken → 裸 JWT → userInfo/accessToken。
// 只做归一，不落盘（落盘由 CompleteDevecoLogin 负责）。
func devecoExchangeTempToken(ctx context.Context, tempToken string) (*DevecoCredential, error) {
	jwtToken, err := devecoFetchJwtToken(ctx, tempToken)
	if err != nil {
		return nil, err
	}
	return devecoJwtCheck(ctx, jwtToken, false)
}

// devecoFetchJwtToken 第 ① 步：tempToken → 裸 JWT 文本（校验三段式形状）。
func devecoFetchJwtToken(ctx context.Context, tempToken string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, devecoExchangeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, devecoTempTokenCheckURL(tempToken), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", devecoBrowserUserAgent)
	req.Header.Set("Accept-Language", "zh-CN")
	req.Header.Set("Accept", "*/*")
	resp, err := callbackClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("deveco: tempToken 换 JWT 网络失败：%v。请检查网络/代理后重试", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	text := strings.TrimSpace(string(body))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("deveco: tempToken 换 JWT 失败：HTTP %d%s", resp.StatusCode, devecoDescribeBody(text))
	}
	// 响应体是**裸文本**；上游异常时回 JSON/HTML ⇒ 用三段式 JWT 形状判据挡住。
	if !devecoLooksLikeJwt(text) {
		// ⚠️ 错误信息**不贴原文**：畸形体可能是「真 JWT + 尾巴」（续期全靠它），
		// 贴出来等于把长期凭据写进日志。只报长度。
		if devecoJwtLikePrefix.MatchString(text) {
			return "", fmt.Errorf("deveco: tempToken 换 JWT 的响应以令牌开头、共 %d 字符，疑似「JWT + 尾巴」的畸形响应（原文不贴出）", len(text))
		}
		return "", fmt.Errorf("deveco: tempToken 换 JWT 的响应不是 JWT（上游可能返回了错误报文）：%s", devecoSnippet(text, 200))
	}
	return text, nil
}

// devecoJwtCheck 第 ② 步：JWT → {status:true, userInfo}。refresh=false 首次
// 换证，true 续期（access 快到期）。
func devecoJwtCheck(ctx context.Context, jwtToken string, refresh bool) (*DevecoCredential, error) {
	tctx, cancel := context.WithTimeout(ctx, devecoExchangeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, devecoJwtCheckURL(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range devecoJwtCheckHeaders(jwtToken, refresh) {
		req.Header.Set(k, v)
	}
	resp, err := callbackClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deveco: JWT 换 accessToken 网络失败：%v。请检查网络/代理后重试", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	text := strings.TrimSpace(string(body))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("deveco: JWT 换 accessToken 失败：HTTP %d%s", resp.StatusCode, devecoDescribeBody(text))
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return nil, fmt.Errorf("deveco: JWT 换 accessToken 的响应不是 JSON（HTTP %d）：%s", resp.StatusCode, devecoSnippet(text, 200))
	}
	if status, _ := payload["status"].(bool); !status {
		// 实测：status=false（或缺失）就是「这把 JWT 不被接受」的唯一形态。
		return nil, fmt.Errorf("deveco: 换证被上游拒绝（响应 status 不为 true）%s。请重新登录", devecoDescribeBody(text))
	}
	userInfo, _ := payload["userInfo"].(map[string]any)
	if userInfo == nil {
		return nil, fmt.Errorf("deveco: 换证响应缺少 userInfo，请重试登录")
	}
	accessToken := devecoTrimmedString(userInfo["accessToken"])
	if accessToken == "" {
		// 没有 access 就**不产出半成品**。
		return nil, fmt.Errorf("deveco: 换证响应缺少 accessToken（userInfo.accessToken 为空），请重试登录")
	}
	cred := &DevecoCredential{
		AccessToken: accessToken,
		JWT:         jwtToken,
		ExpiresAtMs: nowMillis() + devecoAccessTokenTTLMS,
		UserID:      devecoTrimmedString(userInfo["userId"]),
		UserName:    devecoTrimmedString(userInfo["name"]),
		RealName:    devecoParseBool(userInfo["realName"]),
		SiteID:      "1",
	}
	return cred, nil
}

// RefreshDevecoCredential 用长期 JWT 续期 access（约 30 天材料；refresh=true）。
// 续期失败不吞掉：返回错误由调用方（轮转/手动）决定去留。
func (m *Manager) RefreshDevecoCredential(ctx context.Context, accountID string) error {
	cred, err := m.devecoCredentialFor(accountID)
	if err != nil {
		return err
	}
	if !devecoRefreshable(cred) {
		return fmt.Errorf("deveco: 账号 %s 缺少长期 JWT（refreshToken 恒为空），无法续期，请重新登录", accountID)
	}
	fresh, err := devecoJwtCheck(ctx, cred.JWT, true)
	if err != nil {
		return err
	}
	// 身份字段以旧凭据为准兜底（上游 userInfo 缺字段时不丢身份）。
	if fresh.UserID == "" {
		fresh.UserID = cred.UserID
	}
	if fresh.UserName == "" {
		fresh.UserName = cred.UserName
	}
	if fresh.RealName == nil {
		fresh.RealName = cred.RealName
	}
	if fresh.JWT == "" {
		fresh.JWT = cred.JWT
	}
	data, err := json.Marshal(fresh)
	if err != nil {
		return err
	}
	return m.SetCredential("deveco", m.credentialRefOfAccount(accountID), data, fresh.ExpiresAtMs, devecoRefreshable(fresh))
}

// credentialRefOfAccount 取账号的凭据 ref（不存在返回空串）。
func (m *Manager) credentialRefOfAccount(accountID string) string {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ""
	}
	return acc.CredentialRef
}

// CompleteDevecoLogin 登录流收尾：写凭据 + 回填昵称（与 CompleteAccioLogin 同款）。
func (m *Manager) CompleteDevecoLogin(accountID string, credentialJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credentialJSON, expiresAt, refreshable); err != nil {
		return err
	}
	var cred DevecoCredential
	if err := jsonUnmarshal(credentialJSON, &cred); err == nil {
		nickname := ""
		switch {
		case cred.UserName != "":
			nickname = "DevEco " + cred.UserName
		case cred.UserID != "":
			nickname = "DevEco " + cred.UserID
		}
		if len(nickname) > 24 {
			nickname = nickname[:24]
		}
		if nickname != "" {
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = nickname })
		}
	}
	return nil
}

// ── 错误归一（ref normalizeDevecoError / devecoErrorStatus / isDevecoAuthError）──

// DevecoUpstreamError 归一后的上游错误。code 一律字符串（上游可能是数字）；
// 语义映射看 Type/Code，**不要**按 code 直接当 HTTP 状态用（限流报文的 code
// 是 "403"，按它映射会得到 403 而不是 429）。
type DevecoUpstreamError struct {
	Message string // 可读文案（已合并 error.param.originalMessage）
	Type    string // BadRequest / UserSessionLimitExceeded / InvalidModel …
	Code    string // "400" / "403" / "4016" …
}

// devecoNormalizeError 把上游错误报文归一。DevEco **几乎不用 HTTP 状态码表达
// 业务失败**，实测四种形态：
//  1. HTTP 4xx/5xx + {error:{message,type,code,param:{originalMessage}}}；
//  2. HTTP 200 + 裸 {errorCode, errorMsg}（access 失效，errorCode 4016）；
//  3. HTTP 200 + SSE 帧内 {error:{…}}（限流/未知模型/参数校验/多模态不匹配）；
//  4. HTTP 4xx + 顶层 {message}（Java 反序列化报错）。
//
// 文案合并是必须的：200+error 报文的 error.message 往往是通用话术，真正原因
// 在 error.param.originalMessage。
func devecoNormalizeError(input any, httpStatus int) *DevecoUpstreamError {
	var fallbackCode string
	if httpStatus >= 400 && httpStatus <= 599 {
		fallbackCode = fmt.Sprintf("%d", httpStatus)
	}
	switch v := input.(type) {
	case string:
		msg := strings.TrimSpace(v)
		if msg == "" {
			return nil
		}
		return &DevecoUpstreamError{Message: msg, Code: fallbackCode}
	case map[string]any:
		if errBody, ok := v["error"].(map[string]any); ok {
			return devecoErrorFromBody(errBody, fallbackCode)
		}
		// 形态 2：裸 {errorCode, errorMsg}。
		// ⚠️ errorCode 可能是**数字**（实测 4016 是 JSON number）也可能是
		// 字符串：两种都认（ref normalizeDevecoError 同款），不做数字强转。
		if errorCode := devecoAnyCodeString(v["errorCode"]); errorCode != "" {
			msg := devecoTrimmedString(v["errorMsg"])
			if msg == "" {
				msg = "errorCode " + errorCode
			}
			return &DevecoUpstreamError{Message: msg, Type: devecoTrimmedString(v["type"]), Code: errorCode}
		}
		// 形态 4：顶层 {message}。
		if msg := devecoTrimmedString(v["message"]); msg != "" {
			code := devecoTrimmedString(v["code"])
			if code == "" {
				code = fallbackCode
			}
			return &DevecoUpstreamError{Message: msg, Type: devecoTrimmedString(v["type"]), Code: code}
		}
	}
	return nil
}

// devecoErrorFromBody 从 {error:{…}} 提取归一错误（形态 1/3 共用）。
func devecoErrorFromBody(errBody map[string]any, fallbackCode string) *DevecoUpstreamError {
	message := devecoTrimmedString(errBody["message"])
	typ := devecoTrimmedString(errBody["type"])
	code := devecoTrimmedString(errBody["code"])
	if code == "" {
		code = fallbackCode
	}
	var parts []string
	if message != "" {
		parts = append(parts, message)
	}
	if param, ok := errBody["param"].(map[string]any); ok {
		if original := devecoTrimmedString(param["originalMessage"]); original != "" && !strings.Contains(message, original) {
			parts = append(parts, original)
		}
	}
	msg := strings.Join(parts, " ")
	if msg == "" {
		msg = typ
	}
	if msg == "" {
		msg = "deveco: 上游未给出错误文案"
	}
	return &DevecoUpstreamError{Message: msg, Type: typ, Code: code}
}

// devecoErrorStatus 把归一错误映射成对宿主有意义的 HTTP 状态。顺序即语义：
// UserSessionLimitExceeded → 429（其 code 是 "403"，按 code 映射会错）；
// InvalidModel → 400（其 code 也是 "403"，**不能**当认证失败）；其余 code 可
// parse 且落 400–599 用原码；都不满足 → 502。
func devecoErrorStatus(e *DevecoUpstreamError) int {
	if e == nil {
		return http.StatusBadGateway
	}
	if e.Type == "UserSessionLimitExceeded" {
		return http.StatusTooManyRequests
	}
	if e.Type == "InvalidModel" {
		return http.StatusBadRequest
	}
	var parsed int
	if _, err := fmt.Sscanf(e.Code, "%d", &parsed); err == nil && parsed >= 400 && parsed <= 599 {
		return parsed
	}
	return http.StatusBadGateway
}

// devecoIsAuthError 是否认证类错误（应触发刷新/重登，而不是换号冷却）。
// ⚠️ 403 本身不代表认证失败：本上游用 code "403" 承载限流与未知模型。
func devecoIsAuthError(e *DevecoUpstreamError) bool {
	if e == nil {
		return false
	}
	if e.Code == "4016" || e.Code == "401" {
		return true
	}
	if devecoAuthErrRe.MatchString(e.Message) {
		return true
	}
	return e.Type != "" && devecoAuthTypeRe.MatchString(e.Type)
}

var (
	devecoLooksLikeJwtRe = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+={0,2}$`)
	// 只看开头：识别「JWT + 尾巴」畸形体（错误信息不贴原文用）。
	devecoJwtLikePrefix = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	devecoAuthErrRe     = regexp.MustCompile(`(?i)invalid\s*access\s*token`)
	devecoAuthTypeRe    = regexp.MustCompile(`(?i)auth`)
)

// devecoLooksLikeJwt 三段 base64url、整串再无其它字符（尾部容许 1–2 个 =：
// 一律拒绝 = 会把正常登录判成失败，比放进来一个畸形体严重得多）。
func devecoLooksLikeJwt(value string) bool { return devecoLooksLikeJwtRe.MatchString(value) }

// devecoDescribeBody 从响应体拼一句可读错误详情（归一成功才有括号文案）。
func devecoDescribeBody(text string) string {
	var payload any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		payload = text
	}
	normalized := devecoNormalizeError(payload, 0)
	if normalized == nil || normalized.Message == "" {
		return ""
	}
	return "（" + normalized.Message + "）"
}

// devecoSnippet 截断原文（错误文案用；调用方已保证不是令牌开头）。
func devecoSnippet(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max])
}

// devecoTrimmedString 非空字符串（trim 后）；其它一律 ""。
func devecoTrimmedString(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// devecoAnyCodeString 把错误码字段归一成字符串（string/float64/int/int64 都认；
// 其它一律 ""——绝不编造）。
func devecoAnyCodeString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strings.TrimSuffix(strings.TrimSuffix(jsonNumberStr(x), ".0"), ".")
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return ""
}

// devecoParseBool 宽松布尔归一：true/'true'/'1'/1 为真；false/'false'/'0'/0
// 为假；其它 nil（「读不到」与「明确 false」语义不同，但都不阻断推理）。
func devecoParseBool(v any) *bool {
	t := func(b bool) *bool { return &b }
	switch x := v.(type) {
	case bool:
		return &x
	case float64:
		if x == 1 {
			return t(true)
		}
		if x == 0 {
			return t(false)
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1":
			return t(true)
		case "false", "0", "":
			return t(false)
		}
	}
	return nil
}
