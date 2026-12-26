// mcp_handler.go — MCP Streamable HTTP 传输（规范 2025-03-26）。
//
// 纯 Go 标准库实现的 JSON-RPC 2.0，零第三方 MCP SDK：
//   - POST /mcp：JSON-RPC 请求/通知/批处理。支持 initialize、
//     notifications/initialized、ping、tools/list、tools/call、
//     resources/list、resources/read。
//   - GET /mcp：服务端→客户端 SSE 流（keep-alive 注释帧；本服务端
//     不主动推送请求，流保持打开直到客户端断开）。
//   - DELETE /mcp：会话终止（无状态服务端，幂等 200）。
//
// 会话：initialize 时签发 Mcp-Session-Id 响应头；后续请求无状态处理
// （不强制校验，本地单用户场景下保持客户端实现兼容性）。
//
// 业务错误（工具执行失败）按 MCP 规范返回 result.isError=true +
// structuredContent，而非 JSON-RPC 协议错误；协议层错误才用 error 对象。
package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/approval"
)

// mcpProtocolVersion 是本实现遵循的 MCP 规范版本。
const mcpProtocolVersion = "2025-03-26"

// JSON-RPC 2.0 标准错误码。
const (
	jsonrpcParseError     = -32700
	jsonrpcInvalidRequest = -32600
	jsonrpcMethodNotFound = -32601
	jsonrpcInvalidParams  = -32602
	jsonrpcInternalError  = -32603
	// jsonrpcResourceNotFound 是服务端自定义码（-32000~-32099）：
	// resources/read 的目标资源不存在或读取失败（MCP 规范：资源读取
	// 错误走 JSON-RPC error，而非 result）。
	jsonrpcResourceNotFound = -32002
)

// mcpRequest 是一条 JSON-RPC 2.0 请求或通知。ID 用 RawMessage 保留
// 原始形态（字符串/数字/null/缺失），响应原样回显。
type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// isNotification 报告是否为通知（无 id 字段）。
func (m *mcpRequest) isNotification() bool {
	return len(m.ID) == 0
}

// mcpResponse 是一条 JSON-RPC 2.0 响应。
type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

// mcpError 是 JSON-RPC 协议层错误对象。
type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// newMcpSessionID 生成随机会话 ID（16 字节十六进制）。
func newMcpSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("tinylab-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// handleMCP 处理 POST /mcp（单条或批处理）。
func (s *Service) handleMCP(w http.ResponseWriter, r *http.Request) {
	// MCP body 上限 1 MiB（资源限流契约）。
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONRPCError(w, nil, jsonrpcParseError, "failed to read body")
		return
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		writeJSONRPCError(w, nil, jsonrpcInvalidRequest, "empty request body")
		return
	}

	if trimmed[0] == '[' {
		// 批处理。
		var reqs []mcpRequest
		if err := json.Unmarshal(raw, &reqs); err != nil {
			writeJSONRPCError(w, nil, jsonrpcParseError, "invalid JSON batch: "+err.Error())
			return
		}
		if len(reqs) == 0 {
			// 空批处理是无效请求（JSON-RPC 2.0：批处理至少含一个成员）。
			writeJSONRPCError(w, nil, jsonrpcInvalidRequest, "empty batch")
			return
		}
		// 批内含 initialize：签发会话 ID（按解析后的 method 判定，
		// 不做原始字符串匹配——避免误伤参数里含 "initialize" 的请求）。
		isInit := false
		for i := range reqs {
			if reqs[i].Method == "initialize" {
				isInit = true
				break
			}
		}
		if isInit {
			w.Header().Set("Mcp-Session-Id", newMcpSessionID())
		}
		var responses []mcpResponse
		for i := range reqs {
			if reqs[i].JSONRPC != "2.0" {
				responses = append(responses, mcpResponse{JSONRPC: "2.0", ID: reqs[i].ID,
					Error: &mcpError{Code: jsonrpcInvalidRequest, Message: "jsonrpc must be \"2.0\""}})
				continue
			}
			if resp := s.dispatchMCP(r.Context(), &reqs[i]); resp != nil {
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			// 全部是通知：202 Accepted，无响应体。
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(responses)
		return
	}

	// 单条。
	var req mcpRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSONRPCError(w, nil, jsonrpcParseError, "invalid JSON: "+err.Error())
		return
	}
	// JSON-RPC 2.0 严格校验：jsonrpc 字段必须存在且为 "2.0"。
	if req.JSONRPC != "2.0" {
		writeJSONRPCError(w, req.ID, jsonrpcInvalidRequest, "jsonrpc must be \"2.0\"")
		return
	}
	// initialize：签发会话 ID（按解析后的 method 判定）。
	if req.Method == "initialize" {
		w.Header().Set("Mcp-Session-Id", newMcpSessionID())
	}
	resp := s.dispatchMCP(r.Context(), &req)
	if resp == nil {
		// 通知：202 Accepted。
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// dispatchMCP 分发单条请求；通知返回 nil（无响应）。
func (s *Service) dispatchMCP(ctx context.Context, req *mcpRequest) *mcpResponse {
	switch req.Method {
	case "initialize":
		return s.mcpInitialize(req)
	case "notifications/initialized":
		return nil // 客户端就绪通知：无需响应。
	case "ping":
		return mcpResult(req, map[string]any{})
	case "tools/list":
		return s.mcpToolsList(req)
	case "tools/call":
		return s.mcpToolsCall(ctx, req)
	case "resources/list":
		return s.mcpResourcesList(req)
	case "resources/read":
		return s.mcpResourcesRead(req)
	case "notifications/cancelled":
		return nil
	default:
		if req.isNotification() {
			// 未知方法的通知：JSON-RPC 2.0 规范不返回任何响应。
			return nil
		}
		return &mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpError{Code: jsonrpcMethodNotFound, Message: "method not found: " + req.Method},
		}
	}
}

// mcpInitialize 返回服务端能力声明。
func (s *Service) mcpInitialize(req *mcpRequest) *mcpResponse {
	return mcpResult(req, map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": false},
			"resources": map[string]any{"subscribeListChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    "tinylab-harness",
			"version": Version,
		},
		"instructions": fmt.Sprintf("TinyLab AI-friendly availability & management port. %d tools map 1:1 to /api/harness/* REST endpoints; see GET /api/harness/schema for self-discovery. Free Hub providers are read-only (403 FREEHUB_READ_ONLY); API key material is never returned.", len(HarnessTools)),
	})
}

// mcpToolsList 返回工具元数据（MCP 线格式：name/description/inputSchema + riskLevel/dynamicRisk + annotations）。
func (s *Service) mcpToolsList(req *mcpRequest) *mcpResponse {
	tools := make([]map[string]any, 0, len(HarnessTools))
	for _, t := range HarnessTools {
		tools = append(tools, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
			"riskLevel":   t.RiskLevel,
			"dynamicRisk": t.DynamicRisk,
			"annotations": map[string]any{
				"readOnlyHint":    t.RiskLevel == string(approval.RiskReadOnly),
				"destructiveHint": t.RiskLevel == string(approval.RiskHigh) || t.RiskLevel == string(approval.RiskCritical),
				"riskLevel":       t.RiskLevel,
				"dynamicRisk":     t.DynamicRisk,
			},
		})
	}
	return mcpResult(req, map[string]any{"tools": tools})
}

// mcpToolsCall 执行工具：业务错误 → result.isError（MCP 规范），
// 协议层错误（未知工具按规范也走 isError）→ result。
func (s *Service) mcpToolsCall(ctx context.Context, req *mcpRequest) *mcpResponse {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &mcpResponse{JSONRPC: "2.0", ID: req.ID,
				Error: &mcpError{Code: jsonrpcInvalidParams, Message: "invalid params: " + err.Error()}}
		}
	}
	if params.Name == "" {
		return &mcpResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &mcpError{Code: jsonrpcInvalidParams, Message: "tool name is required"}}
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	data, apiErr := s.CallToolContext(ctx, params.Name, params.Arguments)
	if apiErr != nil {
		// 业务错误：isError=true + structuredContent 承载统一错误信封。
		raw, _ := json.Marshal(apiErr)
		return mcpResult(req, map[string]any{
			"isError":           true,
			"content":           []any{map[string]any{"type": "text", "text": apiErr.Error()}},
			"structuredContent": map[string]any{"ok": false, "error": json.RawMessage(raw)},
		})
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return &mcpResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &mcpError{Code: jsonrpcInternalError, Message: "failed to marshal result"}}
	}
	return mcpResult(req, map[string]any{
		"isError":           false,
		"content":           []any{map[string]any{"type": "text", "text": string(raw)}},
		"structuredContent": data,
	})
}

// mcpResourcesList 返回资源清单。
func (s *Service) mcpResourcesList(req *mcpRequest) *mcpResponse {
	resources := make([]map[string]any, 0, len(MCPResources))
	for _, res := range MCPResources {
		resources = append(resources, map[string]any{
			"uri":         res.URI,
			"name":        res.Name,
			"description": res.Description,
			"mimeType":    res.MimeType,
		})
	}
	return mcpResult(req, map[string]any{"resources": resources})
}

// ReadResource 按 URI 读取 Harness 只读资源（MCP resources/read 与
// 智能助手基座共享单一真相源）。返回 JSON 文本。
func (s *Service) ReadResource(uri string) (string, *APIError) {
	const prefix = "tinylab://"
	if !strings.HasPrefix(uri, prefix) {
		return "", NewAPIError(ErrCodeValidation, "unsupported resource URI (expected tinylab://...)")
	}
	path := strings.TrimPrefix(uri, prefix)

	var data any
	var apiErr *APIError
	switch {
	case path == "settings":
		data, apiErr = s.SettingsGet()
	case path == "console/logs":
		data, apiErr = s.ConsoleLogsList(ConsoleLogsListRequest{})
	case path == "ui/catalog":
		data = s.UICatalog()
	case path == "availability":
		data, apiErr = s.AvailabilityOverview()
	case path == "freehub":
		data, apiErr = s.FreeHubList()
	case path == "providers":
		data, apiErr = s.ProviderList()
	case path == "models":
		data, apiErr = s.ModelList(ModelListFilter{})
	case path == "combos":
		data, apiErr = s.ComboList()
	case path == "quickslots":
		data, apiErr = s.QuickSlotList()
	case path == "engines":
		data = s.EngineList()
	case path == "engines/guide":
		data, apiErr = s.EngineGuide("")
	case path == "monitor/snapshot":
		data, apiErr = s.MonitorSnapshot(MonitorSnapshotRequest{})
	case path == "monitor/inflight":
		snap, err := s.MonitorSnapshot(MonitorSnapshotRequest{})
		if err != nil {
			apiErr = err
		} else {
			data = map[string]any{"inflight": snap["inflight"], "timestamp": snap["timestamp"]}
		}
	case path == "traces/dates":
		data, apiErr = s.TraceDates()
	case path == "traces/errors":
		data, apiErr = s.TraceList(TraceListFilter{OnlyErrors: true, Limit: 50})
	case path == "traces/recent":
		data, apiErr = s.TraceList(TraceListFilter{Limit: 50, IncludeInflight: true})
	case strings.HasPrefix(path, "traces/"):
		id := strings.TrimPrefix(path, "traces/")
		data, apiErr = s.TraceGetWithOptions(id, TraceGetOptions{Format: "structured", BodyView: "preview"})
	default:
		return "", NewAPIError(ErrCodeNotFound, "unknown resource: "+uri)
	}
	if apiErr != nil {
		return "", apiErr
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return "", NewAPIError(ErrCodeInternal, "failed to marshal resource: "+err.Error())
	}
	return string(raw), nil
}

// mcpResourcesRead 读取资源：tinylab://availability | freehub | providers |
// models | traces/recent | traces/{id}。
func (s *Service) mcpResourcesRead(req *mcpRequest) *mcpResponse {
	var params struct {
		URI string `json:"uri"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &mcpResponse{JSONRPC: "2.0", ID: req.ID,
				Error: &mcpError{Code: jsonrpcInvalidParams, Message: "invalid params: " + err.Error()}}
		}
	}
	if !strings.HasPrefix(params.URI, "tinylab://") {
		return &mcpResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &mcpError{Code: jsonrpcInvalidParams, Message: "unsupported resource URI (expected tinylab://...)"}}
	}
	text, apiErr := s.ReadResource(params.URI)
	if apiErr != nil {
		// 资源读取失败：JSON-RPC error（MCP 规范），非 result。
		return &mcpResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &mcpError{Code: jsonrpcResourceNotFound, Message: apiErr.Error()}}
	}
	return mcpResult(req, map[string]any{
		"contents": []any{map[string]any{
			"uri":      params.URI,
			"mimeType": "application/json",
			"text":     text,
		}},
	})
}

// handleMCPGetStream 处理 GET /mcp（黑盒补强第 1 项优化）：
//   - 请求头未含 Accept: text/event-stream → 直接返回 200 JSON 能力
//     元信息（mcpEndpoint/schemaUrl/protocolVersion + 调用提示），不挂起；
//   - 明确含 Accept: text/event-stream → 建立 SSE，立即写入初始注释帧
//     （: tinylab-mcp-ready）并 Flush，随后每 20s 心跳注释直至 context
//     取消。本服务端不主动推送 JSON-RPC 消息。WriteTimeout 经
//     ResponseController 豁免。
func (s *Service) handleMCPGetStream(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":            "TinyLab Harness MCP",
			"version":         Version,
			"mcpEndpoint":     "/mcp",
			"method":          "POST",
			"protocolVersion": "2025-03-26",
			"schemaUrl":       "/api/harness/schema",
			"hint":            "POST JSON-RPC 2.0 requests to /mcp (initialize, ping, tools/list, tools/call, resources/list, resources/read); send Accept: text/event-stream on GET /mcp to open the SSE channel",
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	// 初始注释帧立即写出并 Flush：客户端建立连接后零等待收到首字节，
	// 不会被误判为死连接。
	if _, err := fmt.Fprint(w, ": tinylab-mcp-ready\n\n"); err != nil {
		// 写失败（客户端已断开等）：立即退出，不再占用 handler。
		return
	}
	flusher.Flush()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// handleMCPDelete 处理 DELETE /mcp：会话终止。无状态服务端幂等返回 200。
func (s *Service) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// mcpResult 构造成功响应。
func mcpResult(req *mcpRequest, result any) *mcpResponse {
	return &mcpResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
}

// writeJSONRPCError 写出协议层错误响应。
func writeJSONRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(mcpResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &mcpError{Code: code, Message: message},
	})
}
