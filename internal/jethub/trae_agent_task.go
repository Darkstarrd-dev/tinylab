package jethub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// TRAE 官方桌面客户端 agent 任务协议（POST /api/agent/v3/create_agent_task）。
// 对齐上游 R14：trae-agent-task-wire.ts / trae-agent-task.ts / trae-errors.ts / trae-adapter.ts。
//
// 核心特性：
//   - AES-256-GCM 加密请求体（nonce 12B || ciphertext || tag 16B，AAD = 秒级时间戳 at）；
//   - 根密钥采用与上游一致的逐字节 XOR 掩码存储（非明文），运行时还原；
//   - 3.4.38 桌面客户端头 + X-Helios / X-Medusa SDK 准入头（防 403 access_rejected [U002]）；
//   - 每 3 轮自动轮换 session_id（防第 4 轮流内 4000105 missing history count exceeded）；
//   - HTTP 403 JSON access_rejected 快速失败（不换号、不刷新、不写冷却），
//     并结合 CJK 加权 messages-only token 估算识别 [U001] 上下文超限。

const (
	traeAgentTaskPath      = "/api/agent/v3/create_agent_task"
	traeV3ClientVersion    = "3.4.38"
	traeV3ClientCode       = "20261124"
	traeBaseKeyMaskedB64   = "aqWnNjsQ2faX20BFHGG9AYrIBU4IUnNrnFKlqksq2NM="
	traeOldImageMarker     = "[历史图片]"
	traeSessionMaxUses     = 3
	traeSessionTrackLimit  = 256
	traeLikelyContextLimit = 110_000

	traeToolResultFollowupNote = "[System] The tool result(s) above are the completed results of the tool calls made for this turn. " +
		"Do NOT call the same tool with the same arguments again. " +
		"If you now have enough information to answer the user, reply directly in plain text. " +
		"Only call a tool if a DIFFERENT tool or new information is still required to complete the user's request."
)

var (
	traeBaseKeyOnce sync.Once
	traeBaseKeyVal  []byte
)

func traeRevealBaseKey() []byte {
	traeBaseKeyOnce.Do(func() {
		raw, err := base64.StdEncoding.DecodeString(traeBaseKeyMaskedB64)
		if err != nil {
			return
		}
		for i := range raw {
			raw[i] ^= byte((i*37 + 11) & 0xff)
		}
		traeBaseKeyVal = raw
	})
	out := make([]byte, len(traeBaseKeyVal))
	copy(out, traeBaseKeyVal)
	return out
}

// traeIsAgentTaskEnabled 决定是否走 create_agent_task 主通道（默认开启）。
// 设 DSH_TRAE_CHAT_TRANSPORT=legacy / llm_utils_chat / off / 0 可回退旧 SOLO 通道。
func traeIsAgentTaskEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("DSH_TRAE_CHAT_TRANSPORT")))
	return raw != "legacy" && raw != "llm_utils_chat" && raw != "off" && raw != "0"
}

// traeSealPayload 使用 AES-256-GCM 加密 create_agent_task 请求体。
// 前 8 字节基础密钥与 8 字节随机 salt 异或得到本次会话密钥，AAD 为 ASCII 秒级时间戳。
func traeSealPayload(plain []byte, salt, nonce []byte, at int64) (bodyB64, pinHex, atStr string, err error) {
	if len(salt) == 0 {
		salt = make([]byte, 8)
		if _, err = rand.Read(salt); err != nil {
			return "", "", "", err
		}
	}
	if len(salt) != 8 {
		return "", "", "", errors.New("trae agent task salt must be 8 bytes")
	}
	if len(nonce) == 0 {
		nonce = make([]byte, 12)
		if _, err = rand.Read(nonce); err != nil {
			return "", "", "", err
		}
	}
	if len(nonce) != 12 {
		return "", "", "", errors.New("trae agent task nonce must be 12 bytes")
	}
	if at <= 0 {
		at = time.Now().Unix()
	}
	key := traeRevealBaseKey()
	if len(key) != 32 {
		return "", "", "", errors.New("trae agent task base key invalid")
	}
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", "", err
	}
	atStr = strconv.FormatInt(at, 10)
	sealed := gcm.Seal(nil, nonce, plain, []byte(atStr))
	combined := make([]byte, 0, len(nonce)+len(sealed))
	combined = append(combined, nonce...)
	combined = append(combined, sealed...)
	return base64.StdEncoding.EncodeToString(combined), hex.EncodeToString(salt), atStr, nil
}

// traeUnsealPayload 是 traeSealPayload 的逆运算（用于测试与自检）。
func traeUnsealPayload(bodyB64, pinHex, atStr string) ([]byte, error) {
	salt, err := hex.DecodeString(pinHex)
	if err != nil || len(salt) != 8 {
		return nil, errors.New("invalid pin length")
	}
	raw, err := base64.StdEncoding.DecodeString(bodyB64)
	if err != nil || len(raw) < 12+16 {
		return nil, errors.New("invalid sealed body")
	}
	key := traeRevealBaseKey()
	if len(key) != 32 {
		return nil, errors.New("trae agent task base key invalid")
	}
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, raw[:12], raw[12:], []byte(atStr))
}

// --- 3 轮 session_id 自动轮换（防第 4 轮流内 4000105，GitHub #298） ---

type traeSessionSlot struct {
	sessionID string
	uses      int
}

var traeAgentSessions = struct {
	mu    sync.Mutex
	order []string
	slots map[string]*traeSessionSlot
}{
	slots: map[string]*traeSessionSlot{},
}

func traeNewAgentTaskSessionID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func traeDeriveConversationID(sessionKey string) string {
	if strings.TrimSpace(sessionKey) == "" {
		return lobsteraiRandomID()
	}
	sum := sha256.Sum256([]byte("trae-agent-task-conv\x00" + sessionKey))
	h := hex.EncodeToString(sum[:])
	return fmt.Sprintf("%s-%s-4%s-a%s-%s", h[0:8], h[8:12], h[13:16], h[17:20], h[20:32])
}

func traeAcquireAgentSessionID(trackKey string) string {
	if strings.TrimSpace(trackKey) == "" {
		return traeNewAgentTaskSessionID()
	}
	traeAgentSessions.mu.Lock()
	defer traeAgentSessions.mu.Unlock()
	slot, ok := traeAgentSessions.slots[trackKey]
	if !ok {
		if len(traeAgentSessions.order) >= traeSessionTrackLimit {
			oldest := traeAgentSessions.order[0]
			traeAgentSessions.order = traeAgentSessions.order[1:]
			delete(traeAgentSessions.slots, oldest)
		}
		slot = &traeSessionSlot{sessionID: traeNewAgentTaskSessionID(), uses: 1}
		traeAgentSessions.slots[trackKey] = slot
		traeAgentSessions.order = append(traeAgentSessions.order, trackKey)
		return slot.sessionID
	}
	if slot.uses >= traeSessionMaxUses {
		slot.sessionID = traeNewAgentTaskSessionID()
		slot.uses = 1
		return slot.sessionID
	}
	slot.uses++
	return slot.sessionID
}

// --- OpenAI 请求体 → create_agent_task 明文负载 ---

func traeIsImagePart(p any) bool {
	m, ok := p.(map[string]any)
	if !ok {
		return false
	}
	t, _ := m["type"].(string)
	return t == "image_url" || t == "image" || t == "input_image" || m["image_url"] != nil
}

func traeTextOfPart(p any) string {
	if s, ok := p.(string); ok {
		return s
	}
	m, ok := p.(map[string]any)
	if !ok {
		return ""
	}
	t, _ := m["type"].(string)
	if t == "text" || t == "input_text" || t == "output_text" || (t == "" && m["text"] != nil) {
		if s, ok := m["text"].(string); ok {
			return s
		}
		if s, ok := m["content"].(string); ok {
			return s
		}
	}
	return ""
}

func traeSaidOf(content any) string {
	if content == nil {
		return ""
	}
	if s, ok := content.(string); ok {
		return strings.TrimSpace(s)
	}
	arr, ok := content.([]any)
	if !ok {
		return strings.TrimSpace(traeTextOfPart(content))
	}
	var parts []string
	for _, p := range arr {
		if traeIsImagePart(p) {
			parts = append(parts, traeOldImageMarker)
		} else if t := traeTextOfPart(p); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// traeFlattenMessages 将多轮 OpenAI messages 拍平为单段会话 prompt，system/developer 单独抽出。
func traeFlattenMessages(messages []any) (prompt, system string, hasToolResult bool, ok bool) {
	if len(messages) == 0 {
		return "", "", false, false
	}
	callNames := map[string]string{}
	for _, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		calls, _ := m["tool_calls"].([]any)
		for _, c := range calls {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			id, _ := cm["id"].(string)
			fn, _ := cm["function"].(map[string]any)
			name, _ := fn["name"].(string)
			if id != "" && name != "" {
				callNames[id] = name
			}
		}
	}

	var blocks []string
	var sysParts []string
	for _, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(jsonStringField(m, "role")))
		if role == "" {
			role = "user"
		}
		switch role {
		case "system", "developer":
			if t := traeSaidOf(m["content"]); t != "" {
				sysParts = append(sysParts, t)
			}
		case "user":
			blocks = append(blocks, "User: "+traeSaidOf(m["content"]))
		case "assistant":
			t := traeSaidOf(m["content"])
			out := "Assistant:"
			if t != "" {
				out = "Assistant: " + t
			}
			if calls, ok := m["tool_calls"].([]any); ok {
				for _, c := range calls {
					cm, ok := c.(map[string]any)
					if !ok {
						continue
					}
					fn, _ := cm["function"].(map[string]any)
					name := strings.TrimSpace(jsonStringField(fn, "name"))
					if name == "" {
						name = strings.TrimSpace(jsonStringField(cm, "name"))
					}
					var argsStr string
					if fn != nil {
						switch a := fn["arguments"].(type) {
						case string:
							argsStr = a
						case nil:
						default:
							if b, err := json.Marshal(a); err == nil {
								argsStr = string(b)
							}
						}
					}
					out += fmt.Sprintf("\n[Assistant called tool %s (call_id=%s) with arguments: %s]", name, jsonStringField(cm, "id"), argsStr)
				}
			}
			blocks = append(blocks, out)
		case "tool", "function":
			hasToolResult = true
			id := jsonStringField(m, "tool_call_id")
			name := strings.TrimSpace(jsonStringField(m, "name"))
			if name == "" {
				name = callNames[id]
			}
			header := fmt.Sprintf("Tool result (call_id=%s", id)
			if name != "" {
				header += ", name=" + name
			}
			header += "):\n"
			blocks = append(blocks, header+traeSaidOf(m["content"]))
		default:
			blocks = append(blocks, role+": "+traeSaidOf(m["content"]))
		}
	}
	if len(blocks) == 0 {
		return "", "", false, false
	}
	return strings.Join(blocks, "\n\n"), strings.Join(sysParts, "\n\n"), hasToolResult, true
}

func traeBuildMCPTools(openaiBody map[string]any) (list []any, names map[string][]string, toolNames []string) {
	choice := openaiBody["tool_choice"]
	if s, ok := choice.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
		return []any{}, map[string][]string{}, nil
	}
	rawTools, ok := openaiBody["tools"].([]any)
	if !ok || len(rawTools) == 0 {
		return []any{}, map[string][]string{}, nil
	}
	onlyName := ""
	switch v := choice.(type) {
	case map[string]any:
		if fn, ok := v["function"].(map[string]any); ok {
			onlyName = strings.TrimSpace(jsonStringField(fn, "name"))
		}
		if onlyName == "" {
			onlyName = strings.TrimSpace(jsonStringField(v, "name"))
		}
	case string:
		lv := strings.ToLower(strings.TrimSpace(v))
		if lv != "" && lv != "auto" && lv != "required" && lv != "any" {
			onlyName = strings.TrimSpace(v)
		}
	}

	seen := map[string]bool{}
	var tools []any
	for _, raw := range rawTools {
		tm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		fn, _ := tm["function"].(map[string]any)
		if fn == nil {
			fn = tm
		}
		name := strings.TrimSpace(jsonStringField(fn, "name"))
		if name == "" || seen[name] || (onlyName != "" && name != onlyName) {
			continue
		}
		seen[name] = true
		var schemaStr string
		switch p := fn["parameters"].(type) {
		case string:
			schemaStr = p
		case map[string]any:
			cleaned, _ := sanitizeToolSchema(p, true)
			cm, _ := cleaned.(map[string]any)
			forced := forceObjectSchema(cm)
			if b, err := json.Marshal(forced); err == nil {
				schemaStr = string(b)
			}
		}
		if schemaStr == "" {
			schemaStr = `{"type":"object","properties":{}}`
		}
		tools = append(tools, map[string]any{
			"name":         name,
			"full_label":   "client_" + name,
			"description":  jsonStringField(fn, "description"),
			"input_schema": schemaStr,
		})
		toolNames = append(toolNames, name)
	}
	if len(tools) == 0 {
		return []any{}, map[string][]string{}, nil
	}
	return []any{
		map[string]any{
			"server_name":               "client",
			"defer_loading_server_name": "client",
			"tools":                     tools,
		},
	}, map[string][]string{"client": toolNames}, toolNames
}

func traeBuildAgentTaskBody(openaiBody map[string]any, cred *TraeCredential, model, convID, sessionID string) (map[string]any, error) {
	msgs, _ := openaiBody["messages"].([]any)
	prompt, system, hasToolResult, ok := traeFlattenMessages(msgs)
	if !ok {
		return nil, errors.New("jethub: trae agent task 缺少有效 messages")
	}
	mcpList, mcpNames, toolNames := traeBuildMCPTools(openaiBody)
	var promptParts []string
	promptParts = append(promptParts, prompt)
	if len(toolNames) > 0 {
		promptParts = append(promptParts, fmt.Sprintf(
			"Available tools: %s.\nOnly these can be run in this conversation. Call one through run_mcp, with server_name \"client\" and tool_name exactly as written here. A call to any other name fails, even if an earlier turn made one.",
			strings.Join(toolNames, ", "),
		))
	}
	if hasToolResult {
		promptParts = append(promptParts, traeToolResultFollowupNote)
	}
	finalPrompt := strings.Join(promptParts, "\n\n")
	queryJSON, _ := json.Marshal([]any{
		map[string]any{"type": "text", "data": map[string]any{"content": finalPrompt}},
	})

	cst := time.FixedZone("CST", 8*3600)
	now := time.Now().In(cst)
	dateStr := now.Format("2006-01-02")
	stampStr := fmt.Sprintf("%s 00:00:00, %s", now.Format("20060102"), now.Weekday().String())

	deviceID := resolveSoloDeviceID(cred)
	var customPrompt any
	if system != "" {
		customPrompt = system
	}
	variables := map[string]any{
		"agent_name": "Agent", "agent_type": "solo_agent", "is_solo_mode": true, "is_in_chat_mode": false, "is_in_plan_v2": true,
		"finish_tool_name": "finish", "response_can_be_text": true, "native_function_call": true, "is_auto_mode": false,
		"powered_by": model, "date": dateStr, "current_time": stampStr, "user_timezone": "Asia/Shanghai",
		"workspace_folder": "", "workspace_folders": "", "workspace_rule": "", "global_rule": "", "left_turns": nil,
		"enable_multi_agent_reader": false, "sub_agents": nil, "parent_agent_instruction": nil, "user_auto_run_prompt": nil,
		"custom_agent_prompt": customPrompt, "system_type": "Windows", "locale": "zh-cn", "language_settings": "zh-cn",
		"environment_context": "", "os_version": "Windows 11 Pro", "available_commands": nil, "actived_environments": "",
		"supported_environments": "", "init_env_enabled": "true", "has_terminal_info": true, "max_terminals_count": 5,
		"available_terminals_count": 0,
		"available_terminals":       "<available_terminal>\nNo available terminals. Running command will automatically create a new terminal.\n</available_terminal>",
		"terminal_shell_type":       "powershell7+", "memory_info": nil, "project_chat_memory_folder": "", "chat_memory_folder": "",
		"project_id_for_chat_memory": "", "enable_chat_memory_with_history": false, "enable_todo_list": true, "empty_todo_list": true,
		"current_filename": "", "brand": "Trae", "hash_workspace": false, "hash_code": 0, "hash_file": 0, "hash_folder": 0,
		"is_command": false, "identifier": "", "is_inline_chat": false, "badge_clickable": true, "workspace_path": "", "file_path": nil,
		"is_workspace_folder_changed": false, "is_worktree": false, "home_dir": "", "unique_user_id": firstNonEmpty(deviceID, cred.UID),
		"workspace_id": "", "user_data_dir": "", "skills_dir": nil, "vm_session_base_dir": nil, "work_dir": nil, "upload_dir": nil,
		"design_libraries_dir": nil, "enable_terminal_tool": nil, "enable_plan_mode": nil, "language": "", "raw_input": finalPrompt,
		"input": finalPrompt, "doc_type": "", "sandbox_mode_enabled": "true", "sandbox_filesystem_config": "", "sandbox_network_config": nil,
		"ralph_loop_context": nil, "is_scheduled_task": nil,
	}
	varsJSON, _ := json.Marshal(variables)

	var rawRules []any
	if system != "" {
		rawRules = []any{
			map[string]any{"file_path": "SYSTEM_INSTRUCTIONS.md", "content": system, "rule_type": "always_apply"},
		}
	} else {
		rawRules = []any{}
	}

	if convID == "" {
		convID = lobsteraiRandomID()
	}
	if sessionID == "" {
		sessionID = traeNewAgentTaskSessionID()
	}

	body := map[string]any{
		"agent_id": nil, "tunnel_id": nil, "is_custom_model": false, "provider": "",
		"conversation_id": convID,
		"session_id":      sessionID,
		"user_id":         cred.UID,
		"device_id":       deviceID,
		"ide_version":     traeV3ClientVersion, "plugin_channel": "stable_cn",
		"agent_type": "solo_agent", "function": "solo_agent", "config_name": model, "model_name": model, "config_source": 1,
		"agent_version": "v3", "mode_type": 2, "is_solo_mode": true, "session_type": "side_chat", "permission_profile_id": "auto_approval",
		"extra":           map[string]any{"auth_token": cred.AccessToken, "user_scope": "marscode"},
		"query":           string(queryJSON),
		"user_input":      map[string]any{"id": traeNewAgentTaskSessionID(), "messages": []any{map[string]any{"type": "text", "text_content": finalPrompt}}, "query": string(queryJSON)},
		"history_id_list": []any{}, "missing_history": nil, "available_tool_list": []any{},
		"mcp_tool_list": mcpList, "mcp_tool_name": mcpNames,
		"render_context": map[string]any{"variables": string(varsJSON), "references": map[string]any{}},
		"request_seq":    1, "queue_id": nil, "custom_agent_list": []any{}, "custom_subagent_info": map[string]any{},
		"extra_config": map[string]any{
			"disable_parallel_agent": true, "enable_todo_list": true, "enable_core_memory": false,
			"enable_ask_user_question_tool_user_config": true, "enable_init_command_user_config": false,
			"enable_chat_memory_user_config": false, "enable_cloud_memory_client_config": false,
			"disable_exit_plan_mode_tool": true, "visible_session_ids": nil, "hooks_configured": false,
		},
		"skill_list": []any{}, "skill_list_changed": false, "access_type": 0, "is_remote_req": false, "mcp_folder_base_path": "",
		"enable_decouple_model_extra_config": true, "history_message_limit": 600,
		"raw_rules": rawRules,
	}
	if effort, _ := openaiBody["reasoning_effort"].(string); strings.TrimSpace(effort) != "" {
		body["reasoning_effort_level"] = strings.TrimSpace(effort)
	}
	return body, nil
}

// traeAgentTaskHeaders 构造 create_agent_task 3.4.38 请求头（含 X-Helios / X-Medusa 与加密头）。
func traeAgentTaskHeaders(cred *TraeCredential, pin, at string, machineIDGeneration int) map[string]string {
	h := traeSOLOHeaders(cred, true, machineIDGeneration)
	var tb [16]byte
	var sb [8]byte
	_, _ = rand.Read(tb[:])
	_, _ = rand.Read(sb[:])
	trace := hex.EncodeToString(tb[:])
	span := hex.EncodeToString(sb[:])

	h["Content-Type"] = "application/json"
	h["Accept"] = "*/*"
	h["User-Agent"] = "TraeClient/TTNet"
	h["App-Version"] = traeV3ClientVersion
	h["X-App-Version"] = traeV3ClientVersion
	h["X-Ide-Version"] = traeV3ClientVersion
	h["X-Ide-Version-Code"] = traeV3ClientCode
	h["X-App-Version-Code"] = traeV3ClientCode
	h["X-Ide-Version-Type"] = "stable"
	h["X-Plugin-Channel"] = "stable_cn"
	h["Package-Type"] = "stable_cn"
	h["X-Device-Type"] = "windows"
	h["X-Device-Cpu"] = "Intel"
	h["X-OS-Version"] = "Windows 11 Pro"
	h["X-Device-Brand"] = "All%20Series"
	h["Request-Traffic-Type"] = "prod"
	h["X-User-Region"] = "CN"
	h["X-Harness"] = "1"
	h["X-Bridge-Transport"] = "aha"
	// GitHub #301: 缺任一头即 403 access_rejected [U002]，必须非空。
	h["X-Helios"] = fmt.Sprintf("1:%s:%s", trace, span)
	h["X-Medusa"] = "m" + trace[:16]
	h["X-Agent-Host-Type"] = "0"
	h["X-Lgw-Req-Sdk-Type"] = "3"
	h["X-Custom-Trace-Id"] = trace
	h["Traceparent"] = fmt.Sprintf("00-%s-%s-01", trace, span)
	h["X-Flow-Traceparent"] = fmt.Sprintf("04-%s-%s-01", trace, span)
	h["X-Request-Id"] = "req_" + lobsteraiRandomID()
	h["X-Trae-Request-Id"] = lobsteraiRandomID()
	h["X-Request-Pin"] = pin
	h["X-Requested-At"] = at
	h["X-Requested-At-Ms"] = strconv.FormatInt(time.Now().UnixMilli(), 10)
	return h
}

// --- 403 access_rejected 端点拒绝 & [U001] CJK 上下文超限分类 ---

const traeU001ContextThreshold = 160000

type traeMsgTokensCtxKey struct{}

func withTraeMessageTokens(ctx context.Context, tokens int) context.Context {
	return context.WithValue(ctx, traeMsgTokensCtxKey{}, tokens)
}

func traeMessageTokensFromCtx(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	v, _ := ctx.Value(traeMsgTokensCtxKey{}).(int)
	return v
}

// isTraeEndpointRejection 判定 HTTP 403 + JSON 体 message/msg/error.message 含 access_rejected（GitHub #292）。
func isTraeEndpointRejection(status int, body string) bool {
	if status != http.StatusForbidden {
		return false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil || parsed == nil {
		return false
	}
	candidates := []string{
		jsonStringField(parsed, "message"),
		jsonStringField(parsed, "msg"),
	}
	if errObj, ok := parsed["error"].(map[string]any); ok {
		candidates = append(candidates, jsonStringField(errObj, "message"))
	}
	for _, c := range candidates {
		if strings.Contains(strings.ToLower(c), "access_rejected") {
			return true
		}
	}
	return false
}

// traeEstimateTextTokens 按 CJK 加权估算文本 token 数（CJK 1 token/字，其余 4 字符/token）。
func traeEstimateTextTokens(s string) float64 {
	var cjk, other int
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			cjk++
		} else {
			other++
		}
	}
	return float64(cjk) + float64(other)/4.0
}

func traeEstimateValueTokens(v any) float64 {
	switch val := v.(type) {
	case string:
		return traeEstimateTextTokens(val)
	case []any:
		var sum float64
		for _, item := range val {
			sum += traeEstimateValueTokens(item)
		}
		return sum
	case map[string]any:
		var sum float64
		for _, item := range val {
			sum += traeEstimateValueTokens(item)
		}
		return sum
	default:
		return 0
	}
}

// estimateTraeMessageTokens 仅估算 messages 的 CJK 加权 token 数（不含 tools，GitHub #303）。
func estimateTraeMessageTokens(openaiBody map[string]any) int {
	if openaiBody == nil {
		return 0
	}
	return int(traeEstimateValueTokens(openaiBody["messages"]) + 0.999999)
}

// traeCustomize 是 TRAE 的主出站 Customize 入口：
// 默认走 create_agent_task（AES-256-GCM 加密体 + X-Helios/X-Medusa + 3 轮 session_id 轮换）；
// 若 DSH_TRAE_CHAT_TRANSPORT=legacy 则回退旧 llm_utils_chat 明文 SOLO 协议。
func (m *Manager) traeCustomize(r *http.Request, body []byte, provider, keyID, upstreamModel string) (string, []byte, error) {
	if !traeIsAgentTaskEnabled() {
		full := traeAgentHost + traeChatPath
		out, err := m.traeAugment(r, body, ProviderID(provider), keyID, upstreamModel)
		if err != nil {
			return "", nil, err
		}
		return full, out, nil
	}
	cred, err := m.traeCredentialForInternal(keyID)
	if err != nil {
		return "", nil, err
	}
	var openaiBody map[string]any
	if err := json.Unmarshal(body, &openaiBody); err != nil {
		return "", nil, fmt.Errorf("jethub: trae body not JSON: %w", err)
	}
	modelName := upstreamModel
	if modelName == "" {
		modelName, _ = openaiBody["model"].(string)
	}
	if idx := strings.Index(modelName, "__"); idx >= 0 {
		modelName = modelName[:idx]
	}
	modelName = firstNonEmpty(modelName, traeDefaultModel)

	rawSession := ""
	if r != nil {
		rawSession = firstNonEmpty(r.Header.Get("X-Session-Id"), r.Header.Get("Vscode-Sessionid"))
	}
	trackKey := keyID + ":" + rawSession
	convID := traeDeriveConversationID(rawSession)
	sessionID := traeAcquireAgentSessionID(trackKey)

	v3Payload, err := traeBuildAgentTaskBody(openaiBody, cred, modelName, convID, sessionID)
	if err != nil {
		return "", nil, err
	}
	plainBytes, err := json.Marshal(v3Payload)
	if err != nil {
		return "", nil, err
	}
	sealedBody, pin, at, err := traeSealPayload(plainBytes, nil, nil, 0)
	if err != nil {
		return "", nil, err
	}
	for k, v := range traeAgentTaskHeaders(cred, pin, at, 0) {
		r.Header.Set(k, v)
	}
	// 将 messages-only CJK token 估算值挂入请求级 context，供响应拦截器判断 [U001] 是否确实超窗。
	if r != nil {
		*r = *r.WithContext(withTraeMessageTokens(r.Context(), estimateTraeMessageTokens(openaiBody)))
	}

	return traeAgentHost + traeAgentTaskPath, []byte(sealedBody), nil
}

// --- create_agent_task SSE 事件辅助（兼容 run_mcp 解包） ---

func traeUnwrapMCPCall(name string, args map[string]any) (string, map[string]any) {
	if name == "run_mcp" && args != nil {
		inner := strings.TrimSpace(firstNonEmpty(jsonStringField(args, "tool_name"), jsonStringField(args, "name")))
		if inner != "" {
			inner = strings.TrimPrefix(inner, "client_")
			var innerArgs map[string]any
			switch v := args["args"].(type) {
			case map[string]any:
				innerArgs = v
			case string:
				_ = json.Unmarshal([]byte(v), &innerArgs)
			}
			if innerArgs == nil {
				switch v := args["arguments"].(type) {
				case map[string]any:
					innerArgs = v
				case string:
					_ = json.Unmarshal([]byte(v), &innerArgs)
				}
			}
			if innerArgs == nil {
				innerArgs = map[string]any{}
			}
			return inner, innerArgs
		}
	}
	name = strings.TrimPrefix(name, "client_")
	if args == nil {
		args = map[string]any{}
	}
	return name, args
}

// traeNewAgentTaskOpenAISSEReader 将 create_agent_task SSE（thought/output/message/tool_call/token_usage/turn_completion/done/chat_done/error）
// 实时转换为标准 OpenAI SSE chunk 流。
type traeAgentTaskSSEReader struct {
	scanner     *bufio.Scanner
	id          string
	model       string
	created     int64
	buf         bytes.Buffer
	curEvent    string
	curData     string
	sentRole    bool
	sawToolCall bool
	doneEmitted bool
	streamErr   error
	usage       map[string]any
	calls       map[string]*traePendingCall
	callOrder   []string
	eof         bool
}

type traePendingCall struct {
	id     string
	name   string
	pieces []string
}

func newTraeAgentTaskSSEReader(src io.Reader, model string) *traeAgentTaskSSEReader {
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	return &traeAgentTaskSSEReader{
		scanner: sc,
		id:      "chatcmpl-" + lobsteraiRandomID(),
		model:   model,
		created: time.Now().Unix(),
		calls:   map[string]*traePendingCall{},
	}
}

func (r *traeAgentTaskSSEReader) Read(p []byte) (int, error) {
	for r.buf.Len() == 0 {
		if r.streamErr != nil {
			r.eof = true
			return 0, r.streamErr
		}
		if r.eof {
			return 0, io.EOF
		}
		if !r.scanner.Scan() {
			r.flushEvent()
			if r.streamErr != nil {
				r.eof = true
				return 0, r.streamErr
			}
			if !r.doneEmitted {
				r.flushPendingCalls()
				finish := "stop"
				if r.sawToolCall {
					finish = "tool_calls"
				}
				r.emitDone(finish)
			}
			r.eof = true
			if r.buf.Len() == 0 {
				if err := r.scanner.Err(); err != nil {
					return 0, err
				}
				return 0, io.EOF
			}
			break
		}
		line := strings.TrimRight(r.scanner.Text(), "\r\n")
		switch {
		case line == "":
			r.flushEvent()
		case strings.HasPrefix(line, "event:"):
			r.curEvent = trimSpaces(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			r.curData += strings.TrimSpace(line[len("data:"):])
		}
	}
	return r.buf.Read(p)
}

func (r *traeAgentTaskSSEReader) flushEvent() {
	if r.curEvent == "" && r.curData == "" {
		return
	}
	evName := r.curEvent
	dataStr := r.curData
	r.curEvent, r.curData = "", ""

	var raw map[string]any
	if err := json.Unmarshal([]byte(dataStr), &raw); err != nil {
		return
	}
	if evName == "" {
		evName = jsonStringField(raw, "event")
	}
	// 兼容无 event: 前缀但携带错误载荷的帧（上游 trae-agent-task-wire.ts）。
	if evName == "" {
		if raw["error"] != nil {
			evName = "error"
		} else if code, ok := raw["code"]; ok && code != nil {
			cs := strings.TrimSpace(fmt.Sprintf("%v", code))
			if cs != "" && cs != "0" {
				evName = "error"
			}
		}
	}

	switch evName {
	case "thought", "output", "message":
		delta := map[string]any{}
		if !r.sentRole {
			delta["role"] = "assistant"
			r.sentRole = true
		}
		if rc, ok := raw["reasoning_content"].(string); ok && rc != "" {
			delta["reasoning_content"] = rc
		}
		var text string
		if evName == "thought" {
			text, _ = raw["thought"].(string)
		} else {
			if s, ok := raw["response"].(string); ok && s != "" {
				text = s
			} else if s, ok := raw["content"].(string); ok && s != "" {
				text = s
			}
		}
		if text != "" {
			delta["content"] = text
		}
		if calls, ok := raw["tool_calls"].([]any); ok && len(calls) > 0 {
			r.sawToolCall = true
			delta["tool_calls"] = normalizeTraeToolCallsWire(calls)
		}
		if len(delta) > 1 || (len(delta) == 1 && delta["role"] == nil) {
			r.writeChunk(delta, nil, nil)
		}
	case "tool_call":
		id := strings.TrimSpace(firstNonEmpty(
			jsonStringField(raw, "toolcall_id"),
			jsonStringField(raw, "tool_call_id"),
			jsonStringField(raw, "toolCallId"),
			jsonStringField(raw, "id"),
		))
		name := strings.TrimSpace(firstNonEmpty(jsonStringField(raw, "tool_name"), jsonStringField(raw, "name")))
		if id == "" && name == "" {
			return
		}
		key := id
		if key == "" {
			key = "name:" + name
		}
		pc, exists := r.calls[key]
		if !exists {
			if id == "" {
				id = "call_" + lobsteraiRandomID()[:16]
			}
			pc = &traePendingCall{id: id, name: name}
			r.calls[key] = pc
			r.callOrder = append(r.callOrder, key)
		}
		if name != "" {
			pc.name = name
		}
		if args := raw["arguments"]; args != nil {
			switch a := args.(type) {
			case string:
				if a != "" {
					pc.pieces = append(pc.pieces, a)
				}
			default:
				if b, err := json.Marshal(a); err == nil {
					pc.pieces = append(pc.pieces, string(b))
				}
			}
		} else if args := raw["args"]; args != nil {
			switch a := args.(type) {
			case string:
				if a != "" {
					pc.pieces = append(pc.pieces, a)
				}
			default:
				if b, err := json.Marshal(a); err == nil {
					pc.pieces = append(pc.pieces, string(b))
				}
			}
		}
	case "token_usage":
		uObj := raw
		if inner, ok := raw["usage"].(map[string]any); ok {
			uObj = inner
		}
		if u := traeUsageToOpenAI(uObj); u != nil {
			r.usage = u
		}
	case "turn_completion", "done", "chat_done":
		if !r.doneEmitted {
			r.flushPendingCalls()
			fr := strings.ToLower(strings.TrimSpace(firstNonEmpty(jsonStringField(raw, "finish_reason"), jsonStringField(raw, "stop_reason"))))
			switch fr {
			case "end_turn", "stop", "":
				fr = "stop"
			case "tool_use", "tool_calls":
				fr = "tool_calls"
			case "max_tokens", "length":
				fr = "length"
			}
			if r.sawToolCall && fr == "stop" {
				fr = "tool_calls"
			}
			r.emitDone(fr)
		}
	case "error":
		msg := strings.TrimSpace(firstNonEmpty(
			jsonStringField(raw, "message"),
			jsonStringField(raw, "msg"),
		))
		if msg == "" {
			if errObj, ok := raw["error"].(map[string]any); ok {
				msg = strings.TrimSpace(firstNonEmpty(jsonStringField(errObj, "message"), jsonStringField(errObj, "msg")))
			} else if errStr, ok := raw["error"].(string); ok {
				msg = strings.TrimSpace(errStr)
			}
		}
		codeStr := ""
		if code, ok := raw["code"]; ok && code != nil {
			switch c := code.(type) {
			case float64:
				codeStr = strconv.FormatInt(int64(c), 10)
			default:
				codeStr = strings.TrimSpace(fmt.Sprintf("%v", c))
			}
		}
		if msg == "" {
			msg = dataStr
		}
		if codeStr != "" && codeStr != "0" {
			r.streamErr = fmt.Errorf("trae: 流内错误（code=%s）：%s", codeStr, msg)
		} else {
			r.streamErr = fmt.Errorf("trae: 流内错误：%s", msg)
		}
		r.doneEmitted = true
	}
}

func (r *traeAgentTaskSSEReader) flushPendingCalls() {
	if len(r.callOrder) == 0 {
		return
	}
	var outCalls []any
	for idx, key := range r.callOrder {
		pc := r.calls[key]
		if pc == nil || pc.name == "" {
			continue
		}
		joined := strings.TrimSpace(strings.Join(pc.pieces, ""))
		var parsed map[string]any
		if joined != "" {
			_ = json.Unmarshal([]byte(joined), &parsed)
		}
		finalName, finalArgs := traeUnwrapMCPCall(pc.name, parsed)
		argsJSON := "{}"
		if len(finalArgs) > 0 {
			if b, err := json.Marshal(finalArgs); err == nil {
				argsJSON = string(b)
			}
		} else if joined != "" && parsed == nil {
			argsJSON = joined
		}
		outCalls = append(outCalls, map[string]any{
			"index": idx,
			"id":    pc.id,
			"type":  "function",
			"function": map[string]any{
				"name":      finalName,
				"arguments": argsJSON,
			},
		})
	}
	r.callOrder = nil
	r.calls = map[string]*traePendingCall{}
	if len(outCalls) > 0 {
		r.sawToolCall = true
		delta := map[string]any{"tool_calls": outCalls}
		if !r.sentRole {
			delta["role"] = "assistant"
			r.sentRole = true
		}
		r.writeChunk(delta, nil, nil)
	}
}

func (r *traeAgentTaskSSEReader) writeChunk(delta map[string]any, finishReason any, usage map[string]any) {
	chunk := map[string]any{
		"id":      r.id,
		"object":  "chat.completion.chunk",
		"created": r.created,
		"model":   r.model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finishReason,
			},
		},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	if b, err := json.Marshal(chunk); err == nil {
		r.buf.WriteString("data: ")
		r.buf.Write(b)
		r.buf.WriteString("\n\n")
	}
}

func (r *traeAgentTaskSSEReader) emitDone(finishReason string) {
	r.doneEmitted = true
	r.writeChunk(map[string]any{}, finishReason, r.usage)
	r.buf.WriteString("data: [DONE]\n\n")
}
