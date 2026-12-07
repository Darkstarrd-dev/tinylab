package jethub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
	"github.com/tinylab/tinylab/internal/urlutil"
)

// 限流标记重测：对 (账号, 模型) 真实发送一条最小消息，正常返回即认为该标记
// 过期（解除）。与原版插件 account.retest 语义一致（ref jet-hub.js RETEST_HELP：
// 「对本账号每个『限额重置』标记的模型真实发送一条最小消息：正常返回则清除
// 该标记，仍被限流则保留。会消耗少量模型额度」）。
//
// 实现路径：复用代理的 augmenter/customizer 管线（Manager.Customize）——
// 与真实推理流量走同一套 URL/签名/请求体改写（codearts SDK-HMAC、qoder WASM
// 加密、trae SOLO 转换都由各自的 augmenter 完成），探针本身不实现任何协议。

// probeMaxRead caps how much of a non-200 response body is captured for the
// error message (rate-limit bodies are small JSON blobs).
const probeMaxRead = 4096

// probeTimeout bounds one minimal-message probe (the shared client is 30s;
// qoder WASM signing adds latency, so the probe budget matches).
const probeTimeout = 60 * time.Second

// probeEntryPath returns the proxy entry path and the minimal request body for
// a provider: minimax/minimaxintl/baizhi/monkeycode* are Anthropic Messages
// native passthrough, everything else is OpenAI chat-completions compatible.
//
// ⚠️ 对齐上游 src/account-probe.ts：OpenAI 探针无条件带 system 消息
// （"You are a helpful assistant."），否则 WorkBuddy（www.workbuddy.ai）恒返回
// HTTP 400 11128 导致重测永久失败。
func probeEntryPath(provider, model string) (string, []byte) {
	if provider == "minimax" || provider == "minimaxintl" || provider == "baizhi" || provider == "monkeycode" || provider == "monkeycodeintl" {
		body, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 16,
			"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		})
		return "/v1/messages", body
	}
	probeMsgs := []map[string]string{
		{"role": "system", "content": "You are a helpful assistant."},
		{"role": "user", "content": "ping"},
	}
	if provider == "officeace" {
		// ref 只发流式请求（officeace-adapter.ts 恒 stream:true）；探针看
		// InterceptResponse + HTTP 状态码。max_tokens 低于 4096 下限会被丢弃。
		body, _ := json.Marshal(map[string]any{
			"model":    model,
			"stream":   true,
			"messages": probeMsgs,
		})
		return "/v1/chat/completions", body
	}
	if provider == "accio" {
		// ref 只发流式请求（accio-adapter.ts 恒 stream:true），不带 max_tokens。
		body, _ := json.Marshal(map[string]any{
			"model":    model,
			"stream":   true,
			"messages": probeMsgs,
		})
		return "/v1/chat/completions", body
	}
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 16,
		"stream":     false,
		"messages":   probeMsgs,
	})
	return "/v1/chat/completions", body
}

// ProbeAccountModel sends one minimal non-streaming message to (account,
// model) through the same augmenter path the proxy uses. nil return = the
// model answered (the rate-limit marker is stale and may be cleared); a
// non-nil error carries the upstream status/snippet (still limited or broken).
func (b *Bridge) ProbeAccountModel(ctx context.Context, provider, accountID, model string) error {
	prod, ok := b.product(provider)
	if !ok {
		return fmt.Errorf("jethub: no product registered for %q", provider)
	}
	entryPath, body := probeEntryPath(provider, model)
	upstreamURL := urlutil.BuildUpstreamURL(prod.BaseURL, entryPath)

	// The augmenter mutates this request's headers in place (codearts signs
	// r.URL — so the default URL must already be final when Customize runs).
	req, err := http.NewRequestWithContext(ctx, "POST", upstreamURL, nil)
	if err != nil {
		return fmt.Errorf("jethub: probe request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	outURL, outBody, err := b.m.Customize(req, body, ProviderID(provider), accountID, model)
	if err != nil {
		return fmt.Errorf("jethub: probe augment: %w", err)
	}
	finalURL := upstreamURL
	if outURL != "" {
		finalURL = outURL // qoder family: encrypted-inference endpoint
	}
	if outBody != nil {
		body = outBody
	}
	// Mirrors the proxy default: when the augmenter did not set an
	// Authorization, fall back to the account's bearer token. ⚠️ accio 例外：
	// 它的 augmenter 用 NoDefaultAuthHeader 明确否决 Bearer（token 走 body，
	// 头上放恒 200+流内 402）—— 探针必须尊重同一否决，否则探出的结论与真实
	// 流量不是同一件事。
	if req.Header.Get("Authorization") == "" && req.Header.Get(upstreamerr.NoDefaultAuthHeader) == "" {
		if acc, ok := b.m.FindAccount(accountID); ok {
			if cred, ok := b.m.Credential(provider, acc.CredentialRef); ok {
				if token, tokErr := accessTokenOf(provider, cred); tokErr == nil && token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
			}
		}
	}

	send, err := http.NewRequestWithContext(ctx, "POST", finalURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("jethub: probe request: %w", err)
	}
	send.Header = req.Header
	// ⚠️ 探针必须走**该账号自己**的出口（`httpClientForAccount`），不是 provider 级
	// 的：per-account 代理的存在意义就是「让这个账号看起来来自另一个 IP」，探针从
	// 别的出口发出去，探测结论与真实流量就不是同一件事（例如匿名通道的额度按出口
	// IP 计，用错出口会得到错误的「仍受限 / 已恢复」判定）。
	client := b.m.httpClientForAccount(provider, accountID)
	if client.Timeout < probeTimeout {
		// The shared 30s client is fine for most probes; qoder WASM signing
		// plus queue delays can exceed it, so give the probe its own budget —
		// keeping the provider's proxy choice via the same transport.
		tr := client.Transport
		if tr == nil {
			tr = http.DefaultTransport
		}
		client = &http.Client{Timeout: probeTimeout, Transport: tr}
	}
	resp, err := client.Do(send)
	if err != nil {
		return fmt.Errorf("jethub: probe send: %w", err)
	}
	defer resp.Body.Close()

	// 接入统一 ResponseInterceptor：codearts/accio/qoder/trae/zcode/minimax/lobsterai
	// 等渠道常以 HTTP 200 + 流内错误帧返回限流/欠费；直接看 StatusCode==200 会把
	// 仍在限流的账号误判成「已恢复」并清空限流标记。
	isStream := provider == "officeace" || provider == "accio" || provider == "minimax" || provider == "minimaxintl" ||
		strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	replaced, retryMs, interceptErr := b.m.InterceptResponse(req, resp, ProviderID(provider), accountID, model, isStream)
	if interceptErr != nil {
		b.m.MarkModelGone(provider, model, interceptErr.Error())
		return interceptErr
	}
	if retryMs > 0 {
		return fmt.Errorf("上游排队限流（建议 %dms 后重试）", retryMs)
	}
	if resp.StatusCode == http.StatusOK {
		reader := io.Reader(resp.Body)
		if replaced != nil {
			reader = replaced
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(reader, 1<<16))
		return nil
	}
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, probeMaxRead))
	msg := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	b.m.MarkModelGone(provider, model, msg)
	return fmt.Errorf("%s", msg)
}

// isBookkeepingRateLimitKey reports whether a modelRateLimits key is internal
// bookkeeping rather than a real model id (trae stores its checkin generation
// counter under "__trae_checkin_gen__"). Those keys are never probed, never
// counted as cleared and never rendered as chips.
func isBookkeepingRateLimitKey(modelID string) bool {
	return strings.HasPrefix(modelID, "__")
}
