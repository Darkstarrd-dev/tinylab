package assistant

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"strings"

	"github.com/tinylab/tinylab/internal/anysearch"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/logredact"
)

const (
	// WebSearchProviderID 是 WebSearchToolProvider 的唯一标识。
	WebSearchProviderID = "websearch"
	// WebSearchToolName 为联网搜索工具名。
	WebSearchToolName = "web_search"
	// WebExtractToolName 为网页正文提取工具名。
	WebExtractToolName = "web_extract"
	// DefaultMaxWebSearchResultBytes 限制单次联网返回正文最大字节数（24 KiB）。
	DefaultMaxWebSearchResultBytes = 24 * 1024
	// defaultWebSearchMaxResults 为未配置或非法时的默认返回条数。
	defaultWebSearchMaxResults = 5
)

// WebSearchClient 抽象 AnySearch 客户端，方便单元测试注入替身。
type WebSearchClient interface {
	SearchContext(ctx context.Context, query, domain, subDomain string, subDomainParams map[string]interface{}, maxResults int) (string, error)
	ExtractContext(ctx context.Context, rawURL string) (string, error)
}

// WebSearchToolProvider 按需为启用了 webSearchEnabled 的 Pet 实例提供只读联网搜索与网页提取能力。
type WebSearchToolProvider struct {
	cfgFn         func() config.AnySearchConfig
	clientFactory func(apiKey string) WebSearchClient
	maxBytes      int
}

// NewWebSearchToolProvider 创建热读 AnySearchConfig 的联网工具提供者。
func NewWebSearchToolProvider(cfgFn func() config.AnySearchConfig) *WebSearchToolProvider {
	return &WebSearchToolProvider{
		cfgFn: cfgFn,
		clientFactory: func(apiKey string) WebSearchClient {
			return anysearch.New(apiKey)
		},
		maxBytes: DefaultMaxWebSearchResultBytes,
	}
}

// SetClientFactory 替换底层客户端构造器（仅用于单测或扩展适配器）。
func (p *WebSearchToolProvider) SetClientFactory(fn func(apiKey string) WebSearchClient) {
	if fn != nil {
		p.clientFactory = fn
	}
}

// ID 返回 Provider 唯一标识。
func (p *WebSearchToolProvider) ID() string { return WebSearchProviderID }

// Tools 返回 2 个核心直出只读联网工具。
func (p *WebSearchToolProvider) Tools(_ context.Context) []ToolSpec {
	return []ToolSpec{
		{
			Name:        WebSearchToolName,
			Domain:      "web",
			Source:      WebSearchProviderID,
			Description: "Search the web via AnySearch for up-to-date information. Returns concise search results.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Search query keywords.",
					},
					"domain": map[string]any{
						"type":        "string",
						"description": "Optional domain hint to narrow results.",
					},
					"maxResults": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     10,
						"description": "Maximum number of results to return (1-10).",
					},
				},
				"required": []string{"query"},
			},
			Risk:       RiskRead,
			ReadOnly:   true,
			CoreDirect: true,
			Tags:       []string{"web", "search", "read"},
		},
		{
			Name:        WebExtractToolName,
			Domain:      "web",
			Source:      WebSearchProviderID,
			Description: "Extract readable text content from a public http:// or https:// web page URL via AnySearch.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{
						"type":        "string",
						"description": "Target http:// or https:// URL.",
					},
				},
				"required": []string{"url"},
			},
			Risk:       RiskRead,
			ReadOnly:   true,
			CoreDirect: true,
			Tags:       []string{"web", "extract", "read"},
		},
	}
}

// Execute 执行联网搜索或网页提取，强制受 ctx 取消、URL scheme 白名单、体积截断与错误脱敏约束。
func (p *WebSearchToolProvider) Execute(ctx context.Context, name string, args map[string]any) ToolResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{
			OK: false,
			Error: &ToolError{
				Code:    "CANCELED",
				Message: "web search canceled: " + err.Error(),
			},
		}
	}

	var cfg config.AnySearchConfig
	if p.cfgFn != nil {
		cfg = p.cfgFn()
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	factory := p.clientFactory
	if factory == nil {
		factory = func(key string) WebSearchClient { return anysearch.New(key) }
	}
	client := factory(apiKey)

	switch name {
	case WebSearchToolName:
		query, _ := args["query"].(string)
		query = strings.TrimSpace(query)
		if query == "" {
			return ToolResult{
				OK:    false,
				Error: &ToolError{Code: "VALIDATION_ERROR", Message: "query is required"},
			}
		}
		domain, _ := args["domain"].(string)
		domain = strings.TrimSpace(domain)
		maxResults := parseOptionalMaxResults(args["maxResults"], cfg.MaxResults)
		raw, err := client.SearchContext(ctx, query, domain, "", nil, maxResults)
		if err != nil {
			return ToolResult{
				OK: false,
				Error: &ToolError{
					Code:    "WEB_SEARCH_ERROR",
					Message: sanitizeWebSearchError(err, apiKey),
				},
			}
		}
		return p.buildTextResult(raw, map[string]any{
			"query":      query,
			"domain":     domain,
			"maxResults": maxResults,
		})

	case WebExtractToolName:
		rawURL, _ := args["url"].(string)
		rawURL = strings.TrimSpace(rawURL)
		if err := validateWebExtractURL(rawURL); err != nil {
			return ToolResult{
				OK:    false,
				Error: &ToolError{Code: "VALIDATION_ERROR", Message: err.Error()},
			}
		}
		raw, err := client.ExtractContext(ctx, rawURL)
		if err != nil {
			return ToolResult{
				OK: false,
				Error: &ToolError{
					Code:    "WEB_EXTRACT_ERROR",
					Message: sanitizeWebSearchError(err, apiKey),
				},
			}
		}
		return p.buildTextResult(raw, map[string]any{
			"url": rawURL,
		})

	default:
		return ToolResult{
			OK:    false,
			Error: &ToolError{Code: "TOOL_NOT_FOUND", Message: fmt.Sprintf("unknown websearch tool %q", name)},
		}
	}
}

func (p *WebSearchToolProvider) buildTextResult(raw string, data map[string]any) ToolResult {
	limit := p.maxBytes
	if limit <= 0 {
		limit = DefaultMaxWebSearchResultBytes
	}
	text, truncated := truncateUTF8Bytes(raw, limit)
	data["content"] = text
	meta := map[string]any{
		"bytes":     len(raw),
		"truncated": truncated,
	}
	return ToolResult{
		OK:        true,
		Data:      data,
		Truncated: truncated,
		Metadata:  meta,
	}
}

func parseOptionalMaxResults(raw any, cfgDefault int) int {
	val := 0
	switch v := raw.(type) {
	case int:
		val = v
	case int64:
		val = int(v)
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			val = int(v)
		}
	}
	if val <= 0 {
		val = cfgDefault
	}
	if val <= 0 {
		val = defaultWebSearchMaxResults
	}
	if val > 10 {
		val = 10
	}
	return val
}

func validateWebExtractURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("only http:// and https:// URLs are allowed")
	}
	if strings.TrimSpace(u.Host) == "" {
		return fmt.Errorf("url host is required")
	}
	return nil
}

func sanitizeWebSearchError(err error, apiKey string) string {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if apiKey != "" {
		msg = logredact.MaskString(msg, apiKey)
	}
	return logredact.RedactText(msg)
}
