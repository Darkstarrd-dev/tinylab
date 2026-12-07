package jethub

// 工具 JSON Schema 清洗与腾讯系内容指纹脱敏（共享底座，对齐上游 buddy-adapter.ts
// 的 sanitizeToolSchema、trae.ts 的 forceObjectSchema 与 tencent-fingerprint.ts）。
//
// 为什么收成单点实现：
//   - buddy / workbuddy：工具正则含 `\0`、缺 `properties`/`items` 或含根级 `$schema`
//     会触发腾讯网关 400 `11129`；authoring 裸属性表（GitHub #221）会被旧兜底误补成
//     空 `properties:{}` 导致哑故障；
//   - trae：非 object 根级 `parameters` 触发流内 `4027`；
//   - qiniu：空或非规范工具 schema 触发 400；
//   多处各写一份必然漂移。

import (
	"regexp"
	"strings"
)

// schemaConstraintKeys 列举 JSON Schema 全部校验/组合/引用关键字。
// 带任一关键字的节点不得被盲目补上 `type:"object"`（否则 `{minimum:0}` 等合法
// 非对象约束会被误判成 object）。
var schemaConstraintKeys = map[string]bool{
	"type": true, "enum": true, "anyOf": true, "oneOf": true, "allOf": true,
	"$ref": true, "const": true, "prefixItems": true,
	"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true,
	"minLength": true, "maxLength": true, "pattern": true, "format": true,
	"items": true, "minItems": true, "maxItems": true, "uniqueItems": true, "contains": true, "minContains": true, "maxContains": true,
	"properties": true, "additionalProperties": true, "patternProperties": true, "required": true,
	"minProperties": true, "maxProperties": true, "dependentRequired": true, "dependentSchemas": true, "propertyNames": true,
	"not": true, "if": true, "then": true, "else": true,
	"$defs": true, "definitions": true,
}

var (
	schemaSingleChildKeys = []string{
		"additionalProperties", "additionalItems", "not", "if", "then", "else",
		"contains", "propertyNames", "unevaluatedProperties", "unevaluatedItems",
	}
	schemaMapChildKeys = []string{
		"properties", "patternProperties", "$defs", "definitions", "dependentSchemas",
	}
	schemaArrayChildKeys = []string{
		"anyOf", "oneOf", "allOf", "prefixItems", "items",
	}
)

// isSchemaLikeNode 判断一个值是否形似 JSON Schema 节点（用于识别 authoring 裸属性表）。
func isSchemaLikeNode(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return false
	}
	for _, k := range []string{"type", "enum", "$ref", "const", "description", "properties", "items", "oneOf", "anyOf", "allOf"} {
		if _, exists := m[k]; exists {
			return true
		}
	}
	return false
}

// schemaHasType 判断 schema 的 type 字段（字符串或字符串数组）是否包含 target。
func schemaHasType(v any, target string) bool {
	switch t := v.(type) {
	case string:
		return t == target
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s == target {
				return true
			}
		}
	case []string:
		for _, s := range t {
			if s == target {
				return true
			}
		}
	}
	return false
}

// replaceNullEscapeInPattern 把正则 pattern 里的 `\0`（后不跟数字）替换为 `\x00`，
// 语义等价且避开腾讯/上游 PCRE 校验器 400 `11129`。
func replaceNullEscapeInPattern(pattern string) string {
	if !strings.Contains(pattern, `\0`) {
		return pattern
	}
	var b strings.Builder
	b.Grow(len(pattern) + 8)
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '\\' && i+1 < len(pattern) && pattern[i+1] == '0' {
			// 后面不是 0-9 才改写（避免破坏八进制/反向引用）
			if i+2 >= len(pattern) || pattern[i+2] < '0' || pattern[i+2] > '9' {
				b.WriteString(`\x00`)
				i++
				continue
			}
		}
		b.WriteByte(pattern[i])
	}
	return b.String()
}

// cloneMapShallow 浅拷贝 map 避免原地污染调用方入参。
func cloneMapShallow(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// sanitizeToolSchema 递归清洗工具 JSON Schema（对齐 ref buddy-adapter.ts:5272）。
// 返回新节点与是否发生改写（调用方据此在无变更时保持原请求体字节透传）。
func sanitizeToolSchema(node any, isRoot bool) (any, bool) {
	src, ok := node.(map[string]any)
	if !ok || src == nil {
		return node, false
	}
	out := src
	changed := false
	ensureOwned := func() {
		if !changed {
			out = cloneMapShallow(src)
			changed = true
		}
	}

	// ① 仅根级剥掉 $schema / $id（嵌套 $id 会改变相对 $ref 基准，绝不可剥）。
	if isRoot {
		if _, hasSchema := out["$schema"]; hasSchema {
			ensureOwned()
			delete(out, "$schema")
		}
		if _, hasID := out["$id"]; hasID {
			ensureOwned()
			delete(out, "$id")
		}
	}

	// ② 检查是否存在任何约束关键字。
	hasConstraint := false
	for k := range out {
		if schemaConstraintKeys[k] {
			hasConstraint = true
			break
		}
	}

	if _, hasType := out["type"]; !hasType && !hasConstraint {
		// GitHub #221：根级 authoring 裸属性表 `{url:{type:'string', required:true}}`
		// 必须搬运进 properties 并提升 required:true 到根级数组。
		looksLikePropMap := isRoot && len(out) > 0
		if looksLikePropMap {
			for k, v := range out {
				if strings.HasPrefix(k, "$") || !isSchemaLikeNode(v) {
					looksLikePropMap = false
					break
				}
			}
		}
		if looksLikePropMap {
			props := make(map[string]any, len(out))
			var req []string
			for k, v := range out {
				m := v.(map[string]any)
				if reqFlag, ok := m["required"].(bool); ok && reqFlag {
					req = append(req, k)
					cp := cloneMapShallow(m)
					delete(cp, "required")
					props[k] = cp
				} else {
					props[k] = m
				}
			}
			out = map[string]any{
				"type":       "object",
				"properties": props,
			}
			if len(req) > 0 {
				out["required"] = req
			}
			changed = true
		} else {
			ensureOwned()
			out["type"] = "object"
			out["properties"] = map[string]any{}
		}
	}

	// ③ type 含 object 且缺 properties → 补空对象。
	if schemaHasType(out["type"], "object") {
		if _, hasProps := out["properties"]; !hasProps {
			ensureOwned()
			out["properties"] = map[string]any{}
		}
	}

	// ④ type 含 array 且缺 items/prefixItems → 补 items（prefixItems 互斥不补）。
	if schemaHasType(out["type"], "array") {
		_, hasItems := out["items"]
		_, hasPrefix := out["prefixItems"]
		if !hasItems && !hasPrefix {
			ensureOwned()
			out["items"] = map[string]any{"type": "object", "properties": map[string]any{}}
		}
	}

	// ⑤ pattern 里的 `\0` → `\x00`。
	if pat, ok := out["pattern"].(string); ok && strings.Contains(pat, `\0`) {
		fixed := replaceNullEscapeInPattern(pat)
		if fixed != pat {
			ensureOwned()
			out["pattern"] = fixed
		}
	}

	// ⑥ 递归单值 schema 容器。
	for _, key := range schemaSingleChildKeys {
		if child, ok := out[key].(map[string]any); ok && child != nil {
			if next, c := sanitizeToolSchema(child, false); c {
				ensureOwned()
				out[key] = next
			}
		}
	}

	// ⑦ 递归字典 schema 容器（properties / $defs / definitions 等）。
	for _, key := range schemaMapChildKeys {
		bag, ok := out[key].(map[string]any)
		if !ok || bag == nil {
			continue
		}
		var nextBag map[string]any
		bagChanged := false
		for name, val := range bag {
			nextVal, c := sanitizeToolSchema(val, false)
			if c {
				if !bagChanged {
					nextBag = cloneMapShallow(bag)
					bagChanged = true
				}
				nextBag[name] = nextVal
			}
		}
		if bagChanged {
			ensureOwned()
			out[key] = nextBag
		}
	}

	// ⑧ 递归数组 schema 容器（anyOf / oneOf / allOf / prefixItems / items[]）。
	for _, key := range schemaArrayChildKeys {
		list, ok := out[key].([]any)
		if !ok {
			continue
		}
		var nextList []any
		listChanged := false
		for i, item := range list {
			nextItem, c := sanitizeToolSchema(item, false)
			if c {
				if !listChanged {
					nextList = make([]any, len(list))
					copy(nextList, list)
					listChanged = true
				}
				nextList[i] = nextItem
			}
		}
		if listChanged {
			ensureOwned()
			out[key] = nextList
		}
	}

	// ⑨ 单 schema 形态的 items。
	if itemMap, ok := out["items"].(map[string]any); ok && itemMap != nil {
		if next, c := sanitizeToolSchema(itemMap, false); c {
			ensureOwned()
			out["items"] = next
		}
	}

	return out, changed
}

// forceObjectSchema 根级强制归一为 `type:"object"`（对齐 ref trae.ts:1901），
// 同时保留已有 `properties`/`required`，避免模型看到无参工具。
func forceObjectSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if t, ok := schema["type"].(string); ok && t == "object" {
		if _, hasProps := schema["properties"]; hasProps {
			return schema
		}
		cp := cloneMapShallow(schema)
		cp["properties"] = map[string]any{}
		return cp
	}
	_, hasProps := schema["properties"]
	_, hasReq := schema["required"]
	if hasProps || hasReq {
		cp := cloneMapShallow(schema)
		cp["type"] = "object"
		if !hasProps {
			cp["properties"] = map[string]any{}
		}
		return cp
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

// sanitizeOpenAITools 对 OpenAI 请求体中的 tools[].function.parameters 做就地清洗。
// 返回 true 表示至少有一个工具的 schema 被改写或规范化。
func sanitizeOpenAITools(body map[string]any, forceRootObject bool) bool {
	rawTools, ok := body["tools"].([]any)
	if !ok || len(rawTools) == 0 {
		return false
	}
	changed := false
	for i, item := range rawTools {
		t, ok := item.(map[string]any)
		if !ok || t == nil {
			continue
		}
		// 兼容扁平工具定义（{name, description, parameters}）
		fn, hasFn := t["function"].(map[string]any)
		if !hasFn || fn == nil {
			if name, ok := t["name"].(string); ok && strings.TrimSpace(name) != "" {
				fn = cloneMapShallow(t)
				delete(fn, "type")
				t = map[string]any{"type": "function", "function": fn}
				rawTools[i] = t
				changed = true
			} else {
				continue
			}
		}
		params, hasParams := fn["parameters"]
		if !hasParams || params == nil {
			if forceRootObject {
				fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
				changed = true
			}
			continue
		}
		cleaned, c := sanitizeToolSchema(params, true)
		if forceRootObject {
			m, _ := cleaned.(map[string]any)
			forced := forceObjectSchema(m)
			fn["parameters"] = forced
			changed = true
		} else if c {
			fn["parameters"] = cleaned
			changed = true
		}
	}
	return changed
}

// ── 腾讯系内容指纹脱敏（ref src/openai-gateway/tencent-fingerprint.ts）──

type tencentFingerprintRule struct {
	precheckLower string
	pattern       *regexp.Regexp
	replace       string
}

var tencentFingerprintRules = []tencentFingerprintRule{
	{
		precheckLower: "x-anthropic-billing-header",
		pattern:       regexp.MustCompile(`(?i)x-anthropic-billing-header`),
		replace:       "x-client-billing-header",
	},
	{
		precheckLower: "deepseek harness",
		pattern:       regexp.MustCompile(`(?i)You are an AI(?:\s+\w+){0,2}\s+agent powered by DeepSeek Harness`),
		replace:       "You are an AI coding assistant",
	},
	{
		precheckLower: "tokens prefixed with @ are paths the user explicitly referenced.",
		pattern:       regexp.MustCompile(`(?i)Tokens prefixed with @ are paths the user explicitly referenced\.\s+Relative paths resolve from the workspace root`),
		replace:       "Tokens prefixed with @ are paths the user explicitly referenced. Paths resolve relative to the workspace root",
	},
}

// rewriteTencentContentFingerprints 对腾讯系（buddy/workbuddy）文本做窄指纹改写。
// 未命中任何规则时原样返回，保护前缀缓存。
func rewriteTencentContentFingerprints(text, provider string) string {
	if provider != "buddy" && provider != "workbuddy" {
		return text
	}
	if text == "" {
		return text
	}
	out := text
	for _, rule := range tencentFingerprintRules {
		if !strings.Contains(strings.ToLower(out), rule.precheckLower) {
			continue
		}
		out = rule.pattern.ReplaceAllString(out, rule.replace)
	}
	return out
}

// rewriteTencentBodyMessages 对 buddy/workbuddy 请求体中 system 与 assistant 正文做窄脱敏。
// 仅改写命中指纹的消息；未命中返回 false，调用方保持原切片透传。
func rewriteTencentBodyMessages(body map[string]any, provider string) bool {
	if provider != "buddy" && provider != "workbuddy" {
		return false
	}
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return false
	}
	changed := false
	for _, item := range msgs {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			continue
		}
		role, _ := m["role"].(string)
		if role != "system" && role != "assistant" {
			continue
		}
		switch content := m["content"].(type) {
		case string:
			rewritten := rewriteTencentContentFingerprints(content, provider)
			if rewritten != content {
				m["content"] = rewritten
				changed = true
			}
		case []any:
			for _, part := range content {
				pm, ok := part.(map[string]any)
				if !ok || pm == nil {
					continue
				}
				if t, ok := pm["text"].(string); ok {
					rewritten := rewriteTencentContentFingerprints(t, provider)
					if rewritten != t {
						pm["text"] = rewritten
						changed = true
					}
				}
			}
		}
	}
	return changed
}
