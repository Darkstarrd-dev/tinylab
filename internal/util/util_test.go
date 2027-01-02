package util

import "testing"

func TestSplitModel(t *testing.T) {
	tests := []struct {
		input        string
		wantProvider string
		wantModel    string
	}{
		{"provider/model", "provider", "model"},
		{"provider/model/extra", "provider", "model/extra"},
		{"nomodel", "", "nomodel"},
		{"", "", ""},
	}
	for _, tc := range tests {
		gotProvider, gotModel := SplitModel(tc.input)
		if gotProvider != tc.wantProvider || gotModel != tc.wantModel {
			t.Errorf("SplitModel(%q) = (%q, %q), want (%q, %q)",
				tc.input, gotProvider, gotModel, tc.wantProvider, tc.wantModel)
		}
	}
}

func TestStripProviderPrefix(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		id     string
		model  string
		want   string
	}{
		{"no match", "or", "prov-1", "openai/gpt-4", "openai/gpt-4"},
		{"single prefix", "or", "prov-1", "or/model-a", "model-a"},
		{"single id", "or", "prov-1", "prov-1/model-a", "model-a"},
		{"repeated mixed", "or", "prov-1", "or/prov-1/or/model-a", "model-a"},
		{"empty prefix and id", "", "", "or/model-a", "or/model-a"},
		{"preserve inner slash", "or", "prov-1", "or/openai/gpt-4", "openai/gpt-4"},
		{"empty model", "or", "prov-1", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripProviderPrefix(tc.prefix, tc.id, tc.model); got != tc.want {
				t.Errorf("StripProviderPrefix(%q, %q, %q) = %q, want %q",
					tc.prefix, tc.id, tc.model, got, tc.want)
			}
		})
	}
}

func TestTruncStr(t *testing.T) {
	tests := []struct {
		input string
		n     int
		want  string
	}{
		{"hello", 10, "hello"},
		{"hello world", 5, "hello..."},
		{"", 5, ""},
		{"abc", 3, "abc"},
	}
	for _, tc := range tests {
		got := TruncStr(tc.input, tc.n)
		if got != tc.want {
			t.Errorf("TruncStr(%q, %d) = %q, want %q", tc.input, tc.n, got, tc.want)
		}
	}
}

func TestExtractTokens(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantIn  int
		wantOut int
	}{
		{
			name:   "standard OpenAI",
			input:  `{"usage":{"prompt_tokens":10,"completion_tokens":20}}`,
			wantIn: 10, wantOut: 20,
		},
		{
			name:   "Anthropic",
			input:  `{"usage":{"input_tokens":5,"output_tokens":15}}`,
			wantIn: 5, wantOut: 15,
		},
		{
			name:   "no usage field",
			input:  `{"choices":[]}`,
			wantIn: 0, wantOut: 0,
		},
		{
			name:   "only total_tokens",
			input:  `{"usage":{"total_tokens":42}}`,
			wantIn: 42, wantOut: 0,
		},
		{
			name:   "invalid JSON",
			input:  `{"bad"`,
			wantIn: 0, wantOut: 0,
		},
		{
			name:   "OpenAI Responses nested response.usage",
			input:  `{"response":{"usage":{"input_tokens":12,"output_tokens":34}}}`,
			wantIn: 12, wantOut: 34,
		},
		{
			name:   "Google usageMetadata camelCase",
			input:  `{"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":9}}`,
			wantIn: 7, wantOut: 9,
		},
		{
			name:   "Google usageMetadata snake_case total only",
			input:  `{"usageMetadata":{"total_token_count":55}}`,
			wantIn: 55, wantOut: 0,
		},
		{
			name:   "fast-path skips payload without usage substring",
			input:  `{"id":"x","choices":[{"delta":{"content":"hello world"}}]}`,
			wantIn: 0, wantOut: 0,
		},
		{
			name:   "partial type mismatch on response keeps valid usage",
			input:  `{"response":"done","usage":{"prompt_tokens":10,"completion_tokens":20}}`,
			wantIn: 10, wantOut: 20,
		},
		{
			name:   "partial type mismatch on usage keeps valid usageMetadata",
			input:  `{"usage":"invalid","usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":9}}`,
			wantIn: 7, wantOut: 9,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotIn, gotOut := ExtractTokens([]byte(tc.input))
			if gotIn != tc.wantIn || gotOut != tc.wantOut {
				t.Errorf("ExtractTokens(%q) = (%d, %d), want (%d, %d)",
					tc.input, gotIn, gotOut, tc.wantIn, tc.wantOut)
			}
		})
	}
}

func TestExtractReasoningTokens_FastPathAndShapes(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int
	}{
		{
			name:  "fast-path without reasoning key",
			input: `{"usage":{"prompt_tokens":10,"completion_tokens":20}}`,
			want:  0,
		},
		{
			name:  "OpenAI chat completion_tokens_details",
			input: `{"usage":{"completion_tokens_details":{"reasoning_tokens":18}}}`,
			want:  18,
		},
		{
			name:  "OpenAI responses nested output_tokens_details",
			input: `{"response":{"usage":{"output_tokens_details":{"reasoning_tokens":25}}}}`,
			want:  25,
		},
		{
			name:  "direct thinking_tokens",
			input: `{"usage":{"thinking_tokens":11}}`,
			want:  11,
		},
		{
			name:  "Google thoughtsTokenCount",
			input: `{"usageMetadata":{"thoughtsTokenCount":33}}`,
			want:  33,
		},
		{
			name:  "Google thoughts_token_count",
			input: `{"usageMetadata":{"thoughts_token_count":44}}`,
			want:  44,
		},
		{
			name:  "malformed json with key substring",
			input: `{"reasoning_tokens":`,
			want:  0,
		},
		{
			name:  "partial type mismatch on completion_tokens_details keeps reasoning_tokens",
			input: `{"usage":{"completion_tokens_details":"none","reasoning_tokens":42}}`,
			want:  42,
		},
		{
			name:  "partial type mismatch on response keeps valid output_tokens_details",
			input: `{"response":[],"usage":{"output_tokens_details":{"reasoning_tokens":15}}}`,
			want:  15,
		},
		{
			name:  "syntax broken json returns zero",
			input: `{invalid`,
			want:  0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractReasoningTokens([]byte(tc.input)); got != tc.want {
				t.Errorf("ExtractReasoningTokens(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}
