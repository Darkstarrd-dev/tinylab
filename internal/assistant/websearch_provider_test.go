package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

type fakeWebSearchClient struct {
	apiKey     string
	searchFn   func(ctx context.Context, query, domain string, maxResults int) (string, error)
	extractFn  func(ctx context.Context, rawURL string) (string, error)
	lastQuery  string
	lastDomain string
	lastMax    int
	lastURL    string
}

func (f *fakeWebSearchClient) SearchContext(ctx context.Context, query, domain, _ string, _ map[string]interface{}, maxResults int) (string, error) {
	f.lastQuery = query
	f.lastDomain = domain
	f.lastMax = maxResults
	if f.searchFn != nil {
		return f.searchFn(ctx, query, domain, maxResults)
	}
	return "search-ok", nil
}

func (f *fakeWebSearchClient) ExtractContext(ctx context.Context, rawURL string) (string, error) {
	f.lastURL = rawURL
	if f.extractFn != nil {
		return f.extractFn(ctx, rawURL)
	}
	return "extract-ok", nil
}

func TestWebSearchToolProviderHotConfigAndExecution(t *testing.T) {
	curCfg := config.AnySearchConfig{APIKey: "as-key-1", MaxResults: 4}
	var lastClient *fakeWebSearchClient
	prov := NewWebSearchToolProvider(func() config.AnySearchConfig { return curCfg })
	prov.SetClientFactory(func(apiKey string) WebSearchClient {
		c := &fakeWebSearchClient{apiKey: apiKey}
		lastClient = c
		return c
	})

	tools := prov.Tools(context.Background())
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	for _, spec := range tools {
		if spec.Risk != RiskRead || !spec.ReadOnly || !spec.CoreDirect || spec.Domain != "web" {
			t.Fatalf("unexpected tool metadata: %+v", spec)
		}
	}

	res := prov.Execute(context.Background(), WebSearchToolName, map[string]any{
		"query":  "Go 1.26",
		"domain": "go.dev",
	})
	if !res.OK {
		t.Fatalf("expected ok result, got %+v", res)
	}
	if lastClient.apiKey != "as-key-1" || lastClient.lastMax != 4 || lastClient.lastDomain != "go.dev" {
		t.Fatalf("unexpected client call: %+v", lastClient)
	}

	// 热读取新配置
	curCfg = config.AnySearchConfig{APIKey: "as-key-2", MaxResults: 7}
	res = prov.Execute(context.Background(), WebExtractToolName, map[string]any{
		"url": "https://example.com/article",
	})
	if !res.OK || lastClient.apiKey != "as-key-2" || lastClient.lastURL != "https://example.com/article" {
		t.Fatalf("hot config extract failed: res=%+v client=%+v", res, lastClient)
	}
}

func TestWebSearchToolProviderValidationTruncationAndRedaction(t *testing.T) {
	secretKey := "as-super-secret-value-999"
	prov := NewWebSearchToolProvider(func() config.AnySearchConfig {
		return config.AnySearchConfig{APIKey: secretKey, MaxResults: 5}
	})
	prov.SetClientFactory(func(apiKey string) WebSearchClient {
		return &fakeWebSearchClient{
			apiKey: apiKey,
			searchFn: func(context.Context, string, string, int) (string, error) {
				return strings.Repeat("中", 12000), nil // 36000 bytes > 24 KiB
			},
			extractFn: func(context.Context, string) (string, error) {
				return "", errors.New("upstream failed using key " + secretKey)
			},
		}
	})

	// 1. 拒绝非 http/https scheme
	for _, badURL := range []string{"file:///etc/passwd", "javascript:alert(1)", "ftp://example.com/a", "http://", ""} {
		res := prov.Execute(context.Background(), WebExtractToolName, map[string]any{"url": badURL})
		if res.OK {
			t.Fatalf("expected invalid url %q to be rejected", badURL)
		}
	}

	// 2. 超长结果安全 UTF-8 截断
	res := prov.Execute(context.Background(), WebSearchToolName, map[string]any{"query": "long"})
	if !res.OK || !res.Truncated {
		t.Fatalf("expected truncated ok result, got %+v", res)
	}
	data := res.Data.(map[string]any)
	content := data["content"].(string)
	if len(content) > DefaultMaxWebSearchResultBytes+64 {
		t.Fatalf("content not bounded: %d bytes", len(content))
	}

	// 3. 错误脱敏绝不泄露 APIKey
	errRes := prov.Execute(context.Background(), WebExtractToolName, map[string]any{"url": "https://example.com"})
	if errRes.OK || errRes.Error == nil {
		t.Fatalf("expected error result")
	}
	if strings.Contains(errRes.Error.Message, secretKey) {
		t.Fatalf("API key leaked in error message: %s", errRes.Error.Message)
	}

	// 4. context 取消直接拦截
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	cRes := prov.Execute(cctx, WebSearchToolName, map[string]any{"query": "canceled"})
	if cRes.OK || cRes.Error == nil || cRes.Error.Code != "CANCELED" {
		t.Fatalf("expected CANCELED error, got %+v", cRes)
	}
}
