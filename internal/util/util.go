package util

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// SplitModel parses "provider/model" into (providerID, model).
func SplitModel(s string) (string, string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return s[:i], s[i+1:]
		}
	}
	return "", s
}

// StripProviderPrefix 循环剥离模型名开头重复的 provider prefix/ID 段
// （例如 "or/or/m" 或 "lm/id/m"），保证路由解析、别名校验与引用清理口径一致。
func StripProviderPrefix(prefix, id, model string) string {
	for {
		trimmed := false
		if prefix != "" && strings.HasPrefix(model, prefix+"/") {
			model = strings.TrimPrefix(model, prefix+"/")
			trimmed = true
		}
		if id != "" && strings.HasPrefix(model, id+"/") {
			model = strings.TrimPrefix(model, id+"/")
			trimmed = true
		}
		if !trimmed {
			return model
		}
	}
}

// TruncStr truncates a string to n characters, appending "..." if truncated.
func TruncStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

var (
	usageBytes              = []byte("usage")
	reasoningTokensBytes    = []byte("reasoning_tokens")
	thinkingTokensBytes     = []byte("thinking_tokens")
	thoughtsTokenCountBytes = []byte("thoughtsTokenCount")
	thoughtsTokenSnakeBytes = []byte("thoughts_token_count")
)

type usageTokenFields struct {
	PromptTokens     float64 `json:"prompt_tokens"`
	InputTokens      float64 `json:"input_tokens"`
	CompletionTokens float64 `json:"completion_tokens"`
	OutputTokens     float64 `json:"output_tokens"`
	TotalTokens      float64 `json:"total_tokens"`
}

type usageMetadataTokenFields struct {
	PromptTokenCount      float64 `json:"promptTokenCount"`
	PromptTokenCountSnake float64 `json:"prompt_token_count"`
	CandidatesTokenCount  float64 `json:"candidatesTokenCount"`
	CandidatesTokenSnake  float64 `json:"candidates_token_count"`
	TotalTokenCount       float64 `json:"totalTokenCount"`
	TotalTokenCountSnake  float64 `json:"total_token_count"`
}

type tokenContainer struct {
	Usage         *usageTokenFields         `json:"usage"`
	UsageMetadata *usageMetadataTokenFields `json:"usageMetadata"`
}

type tokenPayload struct {
	tokenContainer
	Response *tokenContainer `json:"response"`
}

type reasoningDetailFields struct {
	ReasoningTokens float64 `json:"reasoning_tokens"`
}

type reasoningUsageFields struct {
	CompletionTokensDetails *reasoningDetailFields `json:"completion_tokens_details"`
	OutputTokensDetails     *reasoningDetailFields `json:"output_tokens_details"`
	ReasoningTokens         float64                `json:"reasoning_tokens"`
	ThinkingTokens          float64                `json:"thinking_tokens"`
}

type reasoningMetadataFields struct {
	ThoughtsTokenCount      float64 `json:"thoughtsTokenCount"`
	ThoughtsTokenCountSnake float64 `json:"thoughts_token_count"`
}

type reasoningContainer struct {
	Usage         *reasoningUsageFields    `json:"usage"`
	UsageMetadata *reasoningMetadataFields `json:"usageMetadata"`
}

type reasoningPayload struct {
	reasoningContainer
	Response *reasoningContainer `json:"response"`
}

func firstPositive(vals ...float64) float64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func extractTokensFromContainer(c *tokenContainer) (int, int, bool) {
	if c == nil {
		return 0, 0, false
	}
	if u := c.Usage; u != nil {
		in := firstPositive(u.PromptTokens, u.InputTokens)
		out := firstPositive(u.CompletionTokens, u.OutputTokens)
		if in > 0 || out > 0 {
			return int(in), int(out), true
		}
		if u.TotalTokens > 0 {
			return int(u.TotalTokens), 0, true
		}
	}
	if um := c.UsageMetadata; um != nil {
		in := firstPositive(um.PromptTokenCount, um.PromptTokenCountSnake)
		out := firstPositive(um.CandidatesTokenCount, um.CandidatesTokenSnake)
		if in > 0 || out > 0 {
			return int(in), int(out), true
		}
		if total := firstPositive(um.TotalTokenCount, um.TotalTokenCountSnake); total > 0 {
			return int(total), 0, true
		}
	}
	return 0, 0, false
}

// ExtractTokens parses token usage from a JSON response body across OpenAI,
// Anthropic, OpenAI Responses (nested response.usage), and Google
// (usageMetadata) shapes.
func ExtractTokens(body []byte) (int, int) {
	// Fast-path：同时覆盖 "usage" 与 "usageMetadata"，跳过无用量信息的普通流式 chunk。
	if !bytes.Contains(body, usageBytes) {
		return 0, 0
	}
	var resp tokenPayload
	if err := json.Unmarshal(body, &resp); err != nil {
		// 仅忽略局部字段类型不匹配，保留其余已成功解码的有效用量字段；语法错误等仍直接返回零值。
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			return 0, 0
		}
	}
	if in, out, ok := extractTokensFromContainer(&resp.tokenContainer); ok {
		return in, out
	}
	if in, out, ok := extractTokensFromContainer(resp.Response); ok {
		return in, out
	}
	return 0, 0
}

func extractReasoningFromContainer(c *reasoningContainer) int {
	if c == nil {
		return 0
	}
	if u := c.Usage; u != nil {
		if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0 {
			return int(u.CompletionTokensDetails.ReasoningTokens)
		}
		if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens > 0 {
			return int(u.OutputTokensDetails.ReasoningTokens)
		}
		if v := firstPositive(u.ReasoningTokens, u.ThinkingTokens); v > 0 {
			return int(v)
		}
	}
	if um := c.UsageMetadata; um != nil {
		if v := firstPositive(um.ThoughtsTokenCount, um.ThoughtsTokenCountSnake); v > 0 {
			return int(v)
		}
	}
	return 0
}

// ExtractReasoningTokens extracts upstream-reported reasoning/thinking token
// counts from a JSON response or SSE usage payload across OpenAI Chat
// (completion_tokens_details.reasoning_tokens), OpenAI Responses
// (output_tokens_details.reasoning_tokens), direct usage.reasoning_tokens, and
// Google Gemini (usageMetadata.thoughtsTokenCount / thoughts_token_count).
func ExtractReasoningTokens(body []byte) int {
	// Fast-path：若不含任一推理 token 键名，直接跳过 JSON 反序列化。
	if !bytes.Contains(body, reasoningTokensBytes) &&
		!bytes.Contains(body, thinkingTokensBytes) &&
		!bytes.Contains(body, thoughtsTokenCountBytes) &&
		!bytes.Contains(body, thoughtsTokenSnakeBytes) {
		return 0
	}
	var resp reasoningPayload
	if err := json.Unmarshal(body, &resp); err != nil {
		// 仅忽略局部字段类型不匹配，保留其余已成功解码的有效推理 token 字段；语法错误等仍直接返回零值。
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			return 0
		}
	}
	if v := extractReasoningFromContainer(&resp.reasoningContainer); v > 0 {
		return v
	}
	return extractReasoningFromContainer(resp.Response)
}
