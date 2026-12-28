package jethub

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// MiniMax 每日签到（signin/status 与 signin/claim）的官方客户端签名请求构造
// （ref minimax-signin.ts，c2a5422 + 9c266b8 + bece605）。
//
// ## 背景（2026-12-16 上游真机取证）
//
// 裸 `Authorization: Bearer` 的签到请求被上游「假成功」：HTTP 200 +
// `claim_result: 1` + `points: 400`，但积分不落账、`signin/status` 仍可领。
// 必须用官方 CLI @minimax-ai/code@0.8.8 的请求形态（完整设备参数 +
// `yy` / `x-timestamp` / `x-signature` + `User-Agent: MiniMaxCode`）。
// credit/details 等其余端点保持原 Bearer 请求逐字节不变。
//
// ## 算法（逐字对应官方 CLI 0.8.8 bundle 的 bQe()）
//
//   - query：device_platform=web&biz_id=3&app_id=3001&version_code=22201&
//     is_desktop=1&desktop_version=0.8.8&unix=<nowMs>&timezone_offset=<秒>&
//     sys_language=zh|en&lang=zh|en&device_id=0&os_name=<platform>&
//     browser_name=mcode&user_id=<real_user_id 优先，缺失回退 user_id>&
//     client=mcode&timezone_id=<IANA>
//   - yy：md5(encodeURIComponent(pathname + search) + '_' + '{}' + md5(String(nowMs)) + 'ooui')
//   - x-timestamp：String(Math.floor(nowMs / 1000))
//   - x-signature：md5(String(Math.floor(nowMs / 1000)) + 'I*7Cf%WZ#S&%1RlZJ&C2' + rawBody)
//
// ⚠️ nowMs 同时用于 unix、x-timestamp 与 yy，必须来自同一次取值。
// ⚠️ yy 里固定使用 "{}"；x-signature 使用请求体原文（POST 为 "{}"，GET 为 ""）。
// ⚠️ 官方 CLI 不发送 timezone_id；这里保留它（放在 query 末尾）——上游真机
//    验证：官方 query + timezone_id 的签名请求被服务端接受（claim_result: 2）。
//
// ⚠️ **user_id 语义（9c266b8）**：官方 bQe() 取 realUserID 而非 userID。
//    存量凭据只有 user_id（userID）时回退它（真机已证明服务端接受）；
//    两者都缺失时**拒绝构造请求**（fail-closed），绝不回退到裸 Bearer。

const (
	// minimaxSigninDesktopVersion 与官方 CLI 0.8.8 对齐；服务端用它参与 yy 签名校验。
	minimaxSigninDesktopVersion = "0.8.8"
	// minimaxSigninSalt 是官方 x-signature 计算式里固定拼接的盐。
	minimaxSigninSalt = "I*7Cf%WZ#S&%1RlZJ&C2"
	// minimaxCheckinUnavailableCode：上游对「该账号当前不可领取每日签到积分」
	// 的业务码（HTTP 200 + base_resp.status_code）。仍按失败返回，只把原因讲清楚。
	minimaxCheckinUnavailableCode = 1406010471
	// minimaxSigninUserIDMissingMessage：凭据缺少 user_id / real_user_id 时的
	// 可操作错误文案（签到签名必需）。
	minimaxSigninUserIDMissingMessage = "凭据缺少 user_id / real_user_id（官方签到签名必需）：请重新登录该账号，或等待续期自愈补写身份"
	// minimaxUserInfoQuery 是身份端点的两个必需 query 参数（真机逐项消融实测：
	// 缺 device_platform=web ⇒ 400/code=2；缺 biz_id=3 ⇒ 200 但数据是错的）。
	minimaxUserInfoQuery = "device_platform=web&biz_id=3"
	// minimaxUserInfoTimeout 是身份读取的超时预算（上游 8s 同款）。
	minimaxUserInfoTimeout = 8 * time.Second
)

// minimaxSignedSigninRequest 是官方形态的签到请求（URL + 完整头族）。
type minimaxSignedSigninRequest struct {
	URL     string
	Headers map[string]string
}

// minimaxOSName 把 Go 的 GOOS 映射为官方签名的 os_name（process.platform 口径：
// windows → win32；darwin/linux 同名）。
func minimaxOSName() string {
	if runtime.GOOS == "windows" {
		return "win32"
	}
	return runtime.GOOS
}

// minimaxTimezoneOffsetSec 返回该时刻本机时区相对 UTC 的**东偏秒数**
// （东八区 = 28800；对应 JS `-new Date(nowMs).getTimezoneOffset() * 60`）。
func minimaxTimezoneOffsetSec(nowMs int64) int {
	_, offset := time.UnixMilli(nowMs).Zone()
	return offset
}

// md5HexStr 是 md5 hex（小写）helper。
func md5HexStr(s string) string {
	sum := md5.Sum([]byte(s))
	return hexEncodeLower(sum[:])
}

// buildMinimaxSignedSigninRequest 构造官方形态的签到请求（signin/status 或
// signin/claim）。nowMs / tzOffsetSec 可注入以便测试锁定（bece605 的时区
// 守卫口径：期望值不得依赖运行机器的 TZ）。
//
// ⚠️ fail-closed：real_user_id 与 user_id 均缺失时返回错误，调用方**绝不**
// 退回裸 Bearer（那是上游「假成功」形态）。
func buildMinimaxSignedSigninRequest(cfg *minimaxConfig, cred *MinimaxCredential, pathName, method, body string, nowMs int64, timezoneID string, tzOffsetSec int) (*minimaxSignedSigninRequest, error) {
	return buildMinimaxSignedSigninRequestWithOS(cfg, cred, pathName, method, body, nowMs, timezoneID, tzOffsetSec, minimaxOSName())
}

// buildMinimaxSignedSigninRequestWithOS 同上，但 os_name 可注入（测试锁死
// 金标准向量时用；生产路径一律走 buildMinimaxSignedSigninRequest 的本机映射）。
func buildMinimaxSignedSigninRequestWithOS(cfg *minimaxConfig, cred *MinimaxCredential, pathName, method, body string, nowMs int64, timezoneID string, tzOffsetSec int, osName string) (*minimaxSignedSigninRequest, error) {
	if cfg == nil {
		cfg = minimaxProduct
	}
	// ⚠️ 官方 bQe() 取 realUserID；存量凭据只有 userID（user_id）时回退它。
	realUserID := strings.TrimSpace(cred.RealUserID)
	fallbackUserID := strings.TrimSpace(cred.UserID)
	userID := realUserID
	if userID == "" {
		userID = fallbackUserID
	}
	if userID == "" {
		return nil, errors.New(minimaxSigninUserIDMissingMessage)
	}
	lang := "zh"
	if cfg.Region == "en" {
		lang = "en"
	}
	params := [][2]string{
		{"device_platform", "web"},
		{"biz_id", "3"},
		{"app_id", "3001"},
		{"version_code", "22201"},
		{"is_desktop", "1"},
		{"desktop_version", minimaxSigninDesktopVersion},
		{"unix", strconv.FormatInt(nowMs, 10)},
		{"timezone_offset", strconv.Itoa(tzOffsetSec)},
		{"sys_language", lang},
		{"lang", lang},
		{"device_id", "0"},
		{"os_name", osName},
		{"browser_name", "mcode"},
		{"user_id", userID},
		{"client", "mcode"},
		{"timezone_id", timezoneID},
	}
	parts := make([]string, 0, len(params))
	for _, p := range params {
		parts = append(parts, p[0]+"="+urlQueryEscape(p[1]))
	}
	search := strings.Join(parts, "&")
	signedPath := pathName + "?" + search
	// rawBody 参与 x-signature（GET 为空串）；yyBody 恒为 body 或 "{}"。
	rawBody := body
	yyBody := body
	if yyBody == "" {
		yyBody = "{}"
	}
	ts := nowMs / 1000
	yy := md5HexStr(urlQueryEscape(signedPath) + "_" + yyBody + md5HexStr(strconv.FormatInt(nowMs, 10)) + "ooui")
	sig := md5HexStr(strconv.FormatInt(ts, 10) + minimaxSigninSalt + rawBody)
	headers := map[string]string{
		"Accept":        "application/json",
		"Content-Type":  "application/json", // ⚠️ GET 也带（bece605 守卫）
		"User-Agent":    "MiniMaxCode",
		"Authorization": "Bearer " + cred.AccessToken,
		"yy":            yy,
		"x-timestamp":   strconv.FormatInt(ts, 10),
		"x-signature":   sig,
	}
	return &minimaxSignedSigninRequest{
		URL:     cfg.APIHost + signedPath,
		Headers: headers,
	}, nil
}

// minimaxSigninErrMsg 把签到端点的业务失败翻成可行动文案。
// 1406010471 = 上游未对该账号开放每日签到积分（账号资格限制，不是凭据
// 失效/代理/插件故障；仍按失败返回，只把原因讲清楚）。
func minimaxSigninErrMsg(code int64, msg string) string {
	if code == minimaxCheckinUnavailableCode {
		return fmt.Sprintf("上游未对该账号开放每日签到积分（%d）：%s", code,
			firstNonEmpty(msg, "Daily check-in Credits are currently unavailable for this account."))
	}
	return fmt.Sprintf("%s（%d）", msg, code)
}

// --- 账号身份读取（user/info；ref minimax-identity.ts） ---

// minimaxUserIdentity 是读到的账号身份。
type minimaxUserIdentity struct {
	// Name 展示用账号名（保证非空——空名一律判为「没读到」）。
	Name string
	// UserID 上游 userID（同账号去重判据；不用于展示）。
	UserID string
	// RealUserID 上游 realUserID（官方签到签名 user_id query 的取值来源）。
	// ⚠️ 与 UserID 形态与值都不同（真机实测）。
	RealUserID string
}

// parseMinimaxUserIdentity 解析身份响应（纯函数，无网测试）。
//
// ⚠️ 两道判据缺一不可（各挡一个站，真机消融矩阵）：
//  1. statusInfo/base_resp/baseResp 有非零 code ⇒ 直接判失败（国内站缺
//     biz_id 的形态：code=1200019 且 userInfo 整块缺失）；
//  2. userInfo.name 非空（国际站缺 biz_id 时 code=0 但 name 为空——
//     只有这一条能拦住它）。
//
// 形状容忍：业务载荷在 data.userInfo，也不排除平铺到顶层 userInfo
// （先 data 后顶层，与 unwrapEnvelopeData 同取向）。
func parseMinimaxUserIdentity(payload map[string]any) *minimaxUserIdentity {
	if payload == nil {
		return nil
	}
	// ① 业务状态码：有非零 code 一律判失败。
	for _, key := range []string{"statusInfo", "base_resp", "baseResp"} {
		st, ok := payload[key].(map[string]any)
		if !ok {
			continue
		}
		codeVal, hasCode := st["code"]
		if !hasCode {
			codeVal, hasCode = st["status_code"]
		}
		if !hasCode {
			continue
		}
		switch v := codeVal.(type) {
		case float64:
			if v != 0 {
				return nil
			}
		case string:
			if s := strings.TrimSpace(v); s != "" && s != "0" {
				return nil
			}
		}
		break // 只认第一层找到的信封
	}
	// ② 身份块：先 data.userInfo，再顶层 userInfo。
	var userInfo map[string]any
	if data, ok := payload["data"].(map[string]any); ok {
		if ui, ok2 := data["userInfo"].(map[string]any); ok2 {
			userInfo = ui
		}
	}
	if userInfo == nil {
		if ui, ok := payload["userInfo"].(map[string]any); ok {
			userInfo = ui
		}
	}
	if userInfo == nil {
		return nil
	}
	// ③ 判据拆成两条（R14, ref 69a9745 / issue #275）：
	//    - name 非空 ⇒ 展示名可用；
	//    - realUserID 非空且非哨兵 "0" ⇒ 身份可采信（合法账号上游偶发返回空昵称）。
	//    国际站缺 biz_id=3 的坏数据为 name="" 且 realUserID="0" ⇒ 仍被拒绝。
	name := strings.TrimSpace(jsonStringField(userInfo, "name"))
	userID := strings.TrimSpace(jsonStringField(userInfo, "userID"))
	realUserID := strings.TrimSpace(jsonStringField(userInfo, "realUserID"))
	trustedRealUserID := realUserID != "" && realUserID != "0"
	if name == "" && !trustedRealUserID {
		return nil
	}
	id := &minimaxUserIdentity{Name: name, UserID: userID}
	if trustedRealUserID {
		id.RealUserID = realUserID
	}
	return id
}

// fetchMinimaxUserIdentity 读一次账号身份。**任何失败都返回 nil**（不抛错）：
// 昵称是展示信息，拿不到就退回内部 id；real_user_id 缺失时签到签名侧
// fail-closed 给出可操作文案，而不是这里伪造。
func (m *Manager) fetchMinimaxUserIdentity(ctx context.Context, provider string, cred *MinimaxCredential) *minimaxUserIdentity {
	cfg := MinimaxConfigFor(provider)
	u := cfg.APIHost + minimaxUserInfoPath + "?" + minimaxUserInfoQuery
	tctx, cancel := context.WithTimeout(ctx, minimaxUserInfoTimeout)
	defer cancel()
	// 只需 Bearer（不需要签到那套签名头）；走 minimaxDoJSON 复用国际站
	// 307 保凭据重定向策略。业务码非零也照常返回 payload，交给纯函数判定。
	payload, _, _, _, _ := m.minimaxDoJSON(tctx, provider, http.MethodGet, u, "", minimaxHeaders(cred, false))
	if payload == nil {
		return nil
	}
	return parseMinimaxUserIdentity(payload)
}
