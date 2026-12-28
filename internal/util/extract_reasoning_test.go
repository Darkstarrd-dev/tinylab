package util

import "testing"

func TestExtractReasoningTokens(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{
			name: "openai chat completion_tokens_details",
			body: `{"usage":{"prompt_tokens":10,"completion_tokens":50,"completion_tokens_details":{"reasoning_tokens":32}}}`,
			want: 32,
		},
		{
			name: "openai responses output_tokens_details",
			body: `{"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":40,"output_tokens_details":{"reasoning_tokens":18}}}}`,
			want: 18,
		},
		{
			name: "flat reasoning_tokens",
			body: `{"usage": {"prompt_tokens": 10, "completion_tokens": 25, "reasoning_tokens": 15}}`,
			want: 15,
		},
		{
			name: "flat thinking_tokens",
			body: `{"usage":{"thinking_tokens":21}}`,
			want: 21,
		},
		{
			name: "gemini thoughtsTokenCount",
			body: `{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":30,"thoughtsTokenCount":12}}`,
			want: 12,
		},
		{
			name: "no reasoning tokens",
			body: `{"usage":{"prompt_tokens":10,"completion_tokens":20}}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractReasoningTokens([]byte(tc.body)); got != tc.want {
				t.Errorf("ExtractReasoningTokens() = %d, want %d", got, tc.want)
			}
		})
	}
}
