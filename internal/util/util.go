package util

import "encoding/json"

// SplitModel parses "provider/model" into (providerID, model).
func SplitModel(s string) (string, string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return s[:i], s[i+1:]
		}
	}
	return "", s
}

// TruncStr truncates a string to n characters, appending "..." if truncated.
func TruncStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ExtractTokens parses token usage from a JSON response body across OpenAI,
// Anthropic, OpenAI Responses (nested response.usage), and Google
// (usageMetadata) shapes.
func ExtractTokens(body []byte) (int, int) {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, 0
	}
	candidates := []map[string]any{resp}
	if sub, ok := resp["response"].(map[string]any); ok {
		candidates = append(candidates, sub)
	}
	for _, c := range candidates {
		if usage, ok := c["usage"].(map[string]any); ok {
			in := tokenVal(usage, "prompt_tokens", "input_tokens")
			out := tokenVal(usage, "completion_tokens", "output_tokens")
			if in > 0 || out > 0 {
				return int(in), int(out)
			}
			total, _ := usage["total_tokens"].(float64)
			if total > 0 {
				return int(total), 0
			}
		}
		if um, ok := c["usageMetadata"].(map[string]any); ok {
			in := tokenVal(um, "promptTokenCount", "prompt_token_count")
			out := tokenVal(um, "candidatesTokenCount", "candidates_token_count")
			if in > 0 || out > 0 {
				return int(in), int(out)
			}
			total := tokenVal(um, "totalTokenCount", "total_token_count")
			if total > 0 {
				return int(total), 0
			}
		}
	}
	return 0, 0
}

// tokenVal extracts the first non-zero float64 value for the given keys.
func tokenVal(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok && v > 0 {
			return v
		}
	}
	return 0
}
