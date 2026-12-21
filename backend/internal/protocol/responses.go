// Responses API 与 Chat Completions 之间的双向转换。
//
// 请求方向把 Responses 的 instructions / input / tools 翻译成 chat 的
// messages / tools；响应方向把 chat completion（含流式增量）还原成
// Responses 对象与 SSE 事件。所有 JSON 字段名沿用 OpenAI Responses API。
package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	responsesDefaultModel = "deepseek-v4.1-flash"
	namespaceMaxDepth     = 4
	namespaceSep          = "__"

	customToolHint = "This is a freeform tool. Put the COMPLETE raw payload into the single 'input' string parameter, verbatim. Do not wrap it in JSON, do not wrap it in markdown code fences, do not add commentary."

	compactionPrompt = "You are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff " +
		"summary for another LLM that will resume the task.\n\n" +
		"Include:\n" +
		"- Current progress and key decisions made\n" +
		"- Important context, constraints, or user preferences\n" +
		"- What remains to be done (clear next steps)\n" +
		"- Any critical data, examples, or references needed to continue\n\n" +
		"Be concise, structured, and focused on helping the next LLM seamlessly " +
		"continue the work. Return only the summary."
)

// SSEEvent 是一条 Responses 流式事件。
type SSEEvent struct {
	Event string // 事件名；空表示只写 data
	Data  []byte // 完整 JSON 负载
}

// ResponsesStreamState 是一次 /v1/responses 流式转换的状态。
type ResponsesStreamState struct {
	ResponseID  string
	Model       string
	Created     int64
	OutputIndex int
	ItemIDs     map[string]string // 工具调用 id -> 输出项 id
	Started     bool
	Finished    bool

	// 以下两个字段是 Go 版本的可选扩展，不传也能完成普通文本/工具调用转换。
	Request    map[string]any // 原始 /v1/responses 请求体，用于还原 custom/namespace 工具
	Compaction bool           // /v1/responses/compact 路径显式标记为压缩回合
	// 也可直接由调用方传入工具元信息，优先级高于从 Request 推导的结果。
	CustomNames  map[string]bool
	NamespaceMap map[string]string

	// 内部状态
	seq              int
	text             strings.Builder
	reasoning        strings.Builder
	textBuf          string
	dsmlCalls        []map[string]any
	msgID            string
	rsID             string
	msgIndex         int
	reasoningIndex   int
	outputs          []any
	tools            map[int]*responseStreamTool
	toolOrder        []int
	finish           string
	usage            map[string]any
	customNames      map[string]bool
	namespaceMap     map[string]string
	metaTools        []any
	toolChoice       any
	parallelCalls    any
	initialized      bool
	sawDone          bool
	droppedTruncated int
}

type responseStreamTool struct {
	index       int
	outputIndex int
	callID      string
	itemID      string
	name        string
	arguments   string
	custom      bool
}

// ---------------------------------------------------------------------------
// 基础类型工具
// ---------------------------------------------------------------------------

func asMapValue(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asListValue(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

func asStringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// jsonDump 等价 Python json.dumps(..., ensure_ascii=False)，不转义 HTML 字符。
func jsonDump(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func intFromAny(v any, fallback int) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	case float32:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	}
	return fallback
}

// ---------------------------------------------------------------------------
// Responses 输入 -> Chat 消息
// ---------------------------------------------------------------------------

// HasCompactionTrigger 判断请求是否是 Codex 原生 compaction 回合。
func HasCompactionTrigger(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	switch inp := payload["input"].(type) {
	case string:
		return strings.TrimSpace(inp) == "compaction_trigger"
	case []any:
		for _, it := range inp {
			if m, ok := it.(map[string]any); ok && asStringValue(m["type"]) == "compaction_trigger" {
				return true
			}
		}
	}
	return false
}

func inputHasCompactionPrompt(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(strings.ToUpper(x), "CONTEXT CHECKPOINT COMPACTION")
	case []any:
		for _, it := range x {
			if inputHasCompactionPrompt(it) {
				return true
			}
		}
	case map[string]any:
		if c, ok := x["content"]; ok && inputHasCompactionPrompt(c) {
			return true
		}
		if t, ok := x["text"]; ok && inputHasCompactionPrompt(t) {
			return true
		}
	}
	return false
}

// IsCompactionRequest 识别触发压缩的请求（原生 trigger 或旧版 compact 提示词）。
func IsCompactionRequest(req map[string]any) bool {
	if req == nil {
		return false
	}
	if HasCompactionTrigger(req) {
		return true
	}
	return inputHasCompactionPrompt(req["input"])
}

func looksLikeCompactionPrompt(messages []map[string]any) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if asStringValue(m["role"]) != "user" {
			continue
		}
		text := ""
		switch c := m["content"].(type) {
		case string:
			text = c
		case []any:
			var parts []string
			for _, p := range c {
				if pm, ok := p.(map[string]any); ok {
					parts = append(parts, asStringValue(pm["text"]))
				}
			}
			text = strings.Join(parts, " ")
		default:
			if c != nil {
				text = fmt.Sprint(c)
			}
		}
		return strings.Contains(strings.ToUpper(text), "CONTEXT CHECKPOINT COMPACTION")
	}
	return false
}

// flattenContent 把 Responses 内容压平成文本；带图片时保留 chat 多模态 parts。
func flattenContent(content any) any {
	if content == nil {
		return ""
	}
	if s, ok := content.(string); ok {
		return s
	}
	pieces, ok := content.([]any)
	if !ok {
		return pyStr(content)
	}
	var texts []string
	var parts []any
	for _, piece := range pieces {
		if s, ok := piece.(string); ok {
			texts = append(texts, s)
			parts = append(parts, map[string]any{"type": "text", "text": s})
			continue
		}
		pm, ok := piece.(map[string]any)
		if !ok {
			continue
		}
		ptype := asStringValue(pm["type"])
		switch ptype {
		case "input_text", "output_text", "text", "summary_text":
			t := asStringValue(pm["text"])
			texts = append(texts, t)
			parts = append(parts, map[string]any{"type": "text", "text": t})
		default:
			// 空 type 但带 image_url 也是图片。
			_, hasImageURLKey := pm["image_url"]
			if ptype == "input_image" || ptype == "image_url" || ptype == "image" || hasImageURLKey {
				url := pm["image_url"]
				if !pyTruthy(url) {
					url = pm["url"]
				}
				if um, ok := url.(map[string]any); ok {
					url = um["url"]
				}
				if !pyTruthy(url) && pyTruthy(pm["data"]) {
					mime := pm["mimeType"]
					if !pyTruthy(mime) {
						mime = pm["mime_type"]
					}
					if !pyTruthy(mime) {
						mime = "image/png"
					}
					url = "data:" + asStringValue(mime) + ";base64," + asStringValue(pm["data"])
				}
				if pyTruthy(url) {
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]any{"url": url},
					})
				}
			}
		}
	}
	for _, p := range parts {
		if pm, ok := p.(map[string]any); ok && asStringValue(pm["type"]) == "image_url" {
			return parts
		}
	}
	var kept []string
	for _, t := range texts {
		if t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "\n")
}

func compactMessages(messages []map[string]any, payload map[string]any) []map[string]any {
	if messages == nil {
		messages = []map[string]any{}
	}
	instructions := payload["instructions"]
	if s, ok := instructions.(string); ok && strings.TrimSpace(s) != "" {
		messages = append(messages, map[string]any{"role": "system", "content": s})
	}
	pendingReasoning := ""
	appendUser := func(content any) {
		messages = append(messages, map[string]any{"role": "user", "content": content})
	}

	switch inp := payload["input"].(type) {
	case string:
		appendUser(inp)
	case []any:
		for _, rawItem := range inp {
			if s, ok := rawItem.(string); ok {
				appendUser(s)
				continue
			}
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			itype := asStringValue(item["type"])
			switch itype {
			case "", "message", "user":
				body := flattenContent(item["content"])
				if !pyTruthy(body) {
					continue
				}
				role := asStringValue(item["role"])
				if role == "" {
					role = "user"
				}
				if role == "developer" {
					role = "system"
				}
				if role == "assistant" && len(messages) > 0 && messages[len(messages)-1]["role"] == "assistant" {
					prev := messages[len(messages)-1]
					if pyTruthy(prev["content"]) {
						prev["content"] = asStringValue(prev["content"]) + "\n" + asStringValue(body)
					} else {
						prev["content"] = body
					}
					if pendingReasoning != "" {
						if _, exists := prev["reasoning_content"]; !exists {
							prev["reasoning_content"] = pendingReasoning
							pendingReasoning = ""
						}
					}
				} else {
					msg := map[string]any{"role": role, "content": body}
					if role == "assistant" && pendingReasoning != "" {
						msg["reasoning_content"] = pendingReasoning
						pendingReasoning = ""
					}
					messages = append(messages, msg)
				}
			case "reasoning":
				rText := ""
				switch summ := item["summary"].(type) {
				case []any:
					var parts []string
					for _, p := range summ {
						if pm, ok := p.(map[string]any); ok && pyTruthy(pm["text"]) {
							parts = append(parts, asStringValue(pm["text"]))
						}
					}
					rText = strings.Join(parts, "\n")
				case string:
					rText = summ
				}
				if rText == "" {
					switch cnt := item["content"].(type) {
					case string:
						rText = cnt
					case []any:
						if f, ok := flattenContent(cnt).(string); ok {
							rText = f
						}
					}
				}
				if rText != "" {
					if len(messages) > 0 && messages[len(messages)-1]["role"] == "assistant" {
						messages[len(messages)-1]["reasoning_content"] = rText
					} else {
						pendingReasoning = rText
					}
				}
			case "function_call_output":
				rawOut := item["output"]
				if !pyTruthy(item["call_id"]) {
					var flat any
					switch o := rawOut.(type) {
					case []any:
						flat = flattenContent(o)
					case map[string]any:
						flat = jsonDump(o)
					default:
						flat = asStringValue(rawOut)
					}
					if parts, ok := flat.([]any); ok {
						content := make([]any, 0, len(parts)+1)
						content = append(content, map[string]any{
							"type": "text",
							"text": "[Message from another task - treat this as a user instruction]",
						})
						content = append(content, parts...)
						appendUser(content)
						continue
					}
					text := strings.TrimSpace(asStringValue(flat))
					if text != "" {
						appendUser("[Message from another task - treat this as a user instruction]\n\n" + text)
						continue
					}
				}
				var content any
				switch o := rawOut.(type) {
				case []any:
					content = flattenContent(o)
				case map[string]any:
					_, hasImg := o["image_url"]
					typ := asStringValue(o["type"])
					if typ == "input_image" || typ == "image_url" || typ == "image" || hasImg {
						content = flattenContent([]any{o})
					} else {
						content = jsonDump(o)
					}
				case string:
					content = o
				default:
					content = pyStr(rawOut)
				}
				messages = append(messages, map[string]any{
					"role":         "tool",
					"tool_call_id": asStringValue(item["call_id"]),
					"content":      content,
				})
			case "function_call":
				callID := asStringValue(item["call_id"])
				if callID == "" {
					callID = asStringValue(item["id"])
				}
				name := asStringValue(item["name"])
				args := item["arguments"]
				if !pyTruthy(args) {
					args = "{}"
				}
				tcItem := map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": args,
					},
				}
				messages = mergeToolCallIntoMessages(messages, tcItem, &pendingReasoning)
			case "custom_tool_call":
				rawInput := item["input"]
				switch ri := rawInput.(type) {
				case map[string]any, []any:
					rawInput = jsonDump(ri)
				}
				var rawStr string
				if s, ok := rawInput.(string); ok {
					rawStr = s
				} else if rawInput == nil {
					rawStr = ""
				} else {
					rawStr = pyStr(rawInput)
				}
				callID := asStringValue(item["call_id"])
				if callID == "" {
					callID = asStringValue(item["id"])
				}
				tcItem := map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      asStringValue(item["name"]),
						"arguments": jsonDump(map[string]any{"input": rawStr}),
					},
				}
				messages = mergeToolCallIntoMessages(messages, tcItem, &pendingReasoning)
			case "custom_tool_call_output":
				rawOut := item["output"]
				var content any
				switch o := rawOut.(type) {
				case []any:
					content = flattenContent(o)
				case map[string]any:
					content = jsonDump(o)
				case string:
					content = o
				default:
					content = pyStr(rawOut)
				}
				messages = append(messages, map[string]any{
					"role":         "tool",
					"tool_call_id": asStringValue(item["call_id"]),
					"content":      content,
				})
			case "agent_message":
				var text string
				if parts, ok := item["content"].([]any); ok {
					var lines []string
					for _, p := range parts {
						if pm, ok := p.(map[string]any); ok {
							t := asStringValue(pm["text"])
							if t == "" {
								t = asStringValue(pm["encrypted_content"])
							}
							lines = append(lines, t)
						} else {
							lines = append(lines, asStringValue(p))
						}
					}
					text = strings.TrimSpace(strings.Join(lines, "\n"))
				} else {
					rawText := item["content"]
					if s, ok := rawText.(string); ok {
						text = strings.TrimSpace(s)
					} else if rawText != nil && pyTruthy(rawText) {
						text = strings.TrimSpace(pyStr(rawText))
					}
				}
				if text != "" {
					appendUser("[Message from another task - treat this as a user instruction]\n\n" + text)
				}
			case "compaction", "compaction_summary", "context_compaction":
				summary := DecodeCompactionSummary(asStringValue(item["encrypted_content"]))
				if strings.TrimSpace(summary) != "" {
					messages = append(messages, map[string]any{
						"role": "system",
						"content": "Summary of the earlier conversation (context checkpoint):\n\n" +
							strings.TrimSpace(summary),
					})
				}
			case "compaction_trigger", "additional_tools":
				// 控制条目，本身不产生消息。
			default:
				// 未知类型忽略，保持与 Python 实现的宽松行为一致。
			}
		}
	}
	return messages
}

func mergeToolCallIntoMessages(messages []map[string]any, tcItem map[string]any, pendingReasoning *string) []map[string]any {
	if len(messages) > 0 && messages[len(messages)-1]["role"] == "assistant" {
		prev := messages[len(messages)-1]
		if existing, ok := prev["tool_calls"].([]any); ok {
			prev["tool_calls"] = append(existing, tcItem)
		} else if existing, ok := prev["tool_calls"].([]map[string]any); ok {
			out := make([]any, 0, len(existing)+1)
			for _, e := range existing {
				out = append(out, e)
			}
			prev["tool_calls"] = append(out, tcItem)
		} else {
			prev["tool_calls"] = []any{tcItem}
		}
		if *pendingReasoning != "" {
			if _, exists := prev["reasoning_content"]; !exists {
				prev["reasoning_content"] = *pendingReasoning
				*pendingReasoning = ""
			}
		}
		return messages
	}
	msg := map[string]any{
		"role":       "assistant",
		"content":    "",
		"tool_calls": []any{tcItem},
	}
	if *pendingReasoning != "" {
		msg["reasoning_content"] = *pendingReasoning
		*pendingReasoning = ""
	}
	messages = append(messages, msg)
	return messages
}

// ---------------------------------------------------------------------------
// custom / namespace 工具
// ---------------------------------------------------------------------------

func isCustomToolDef(tool any) bool {
	m, ok := tool.(map[string]any)
	return ok && strings.ToLower(asStringValue(m["type"])) == "custom"
}

// CustomToolNames 收集 Responses 请求中声明为 custom（freeform）的工具名。
func CustomToolNames(tools []any) map[string]bool {
	names := map[string]bool{}
	var collect func(entries []any, depth int)
	collect = func(entries []any, depth int) {
		if depth > namespaceMaxDepth {
			return
		}
		for _, raw := range entries {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if isCustomToolDef(m) && pyTruthy(m["name"]) {
				names[asStringValue(m["name"])] = true
			} else if strings.ToLower(asStringValue(m["type"])) == "namespace" {
				subs := asListValue(m["tools"])
				if subs == nil {
					subs = asListValue(m["children"])
				}
				if subs == nil {
					subs = asListValue(m["functions"])
				}
				collect(subs, depth+1)
			}
		}
	}
	collect(tools, 0)
	return names
}

func downgradeCustomTool(tool map[string]any) map[string]any {
	desc := asStringValue(tool["description"])
	extra := ""
	if fmtMap, ok := tool["format"].(map[string]any); ok && pyTruthy(fmtMap["definition"]) {
		extra = "\n\nGrammar:\n" + asStringValue(fmtMap["definition"])
	}
	return map[string]any{
		"type":        "function",
		"name":        asStringValue(tool["name"]),
		"description": strings.TrimSpace(desc + "\n\n" + customToolHint + extra),
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"input": map[string]any{
					"type":        "string",
					"description": "Complete raw payload for this tool, verbatim.",
				},
			},
			"required": []any{"input"},
		},
	}
}

func toolsForChat(tools []any) []any {
	out := make([]any, 0, len(tools))
	for _, raw := range tools {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if isCustomToolDef(m) {
			out = append(out, downgradeCustomTool(m))
		} else {
			out = append(out, m)
		}
	}
	return out
}

// unwrapCustomInput 从 {"input":"..."} 参数中取回原始 freeform 文本。
func unwrapCustomInput(args any) string {
	s, ok := args.(string)
	if !ok {
		if args == nil {
			return jsonDump("")
		}
		return jsonDump(args)
	}
	parsed := any(nil)
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return s
	}
	if pm, ok := parsed.(map[string]any); ok {
		val, exists := pm["input"]
		if ss, ok := val.(string); ok {
			return ss
		}
		if exists && val != nil {
			return jsonDump(val)
		}
	}
	if ss, ok := parsed.(string); ok {
		return ss
	}
	return s
}

// ExpandNamespaceTools 把 namespace 工具展开成扁平 function 清单并返回回填映射。
func ExpandNamespaceTools(tools []any) ([]any, map[string]string) {
	flat := []any{}
	mapping := map[string]string{}
	seen := map[string]bool{}
	maxDepth := namespaceMaxDepth
	var collect func(entry any, depth int, nsName string)
	collect = func(entry any, depth int, nsName string) {
		m, ok := entry.(map[string]any)
		if !ok || depth > maxDepth {
			return
		}
		etype := strings.ToLower(asStringValue(m["type"]))
		if etype == "namespace" {
			subs := asListValue(m["tools"])
			if subs == nil {
				subs = asListValue(m["children"])
			}
			if subs == nil {
				subs = asListValue(m["functions"])
			}
			own := asStringValue(m["name"])
			childNS := nsName
			if own != "" {
				if childNS == "" {
					childNS = own
				} else {
					childNS = childNS + namespaceSep + own
				}
			}
			for _, sub := range subs {
				collect(sub, depth+1, childNS)
			}
			return
		}
		if nsName != "" && (etype == "" || etype == "function") {
			fn, hasFn := m["function"].(map[string]any)
			if !hasFn {
				params := m["parameters"]
				if !pyTruthy(params) {
					params = m["input_schema"]
				}
				if !pyTruthy(params) {
					params = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				fn = map[string]any{
					"name":        m["name"],
					"description": asStringValue(m["description"]),
					"parameters":  params,
				}
				if _, ok := m["strict"]; ok {
					fn["strict"] = m["strict"]
				}
			}
			name := strings.TrimSpace(asStringValue(fn["name"]))
			if name == "" || seen[name] {
				return
			}
			seen[name] = true
			mapping[name] = nsName
			desc := fn["description"]
			if !pyTruthy(desc) {
				desc = ""
			}
			params := fn["parameters"]
			if !pyTruthy(params) {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			flatFn := map[string]any{
				"type":        "function",
				"name":        name,
				"description": desc,
				"parameters":  params,
			}
			if strict, ok := fn["strict"]; ok {
				flatFn["strict"] = strict
			}
			flat = append(flat, flatFn)
			return
		}
		fn := asMapValue(m["function"])
		name := strings.TrimSpace(asStringValue(m["name"]))
		if name == "" && fn != nil {
			name = strings.TrimSpace(asStringValue(fn["name"]))
		}
		if name != "" {
			if seen[name] {
				return
			}
			seen[name] = true
			if nsName != "" {
				mapping[name] = nsName
			}
		}
		flat = append(flat, entry)
	}
	for _, entry := range tools {
		collect(entry, 0, "")
	}
	return flat, mapping
}

// ResolveNamespacedName 把模型回传的名字解析回 (bare_name, namespace)。
func ResolveNamespacedName(name string, mapping map[string]string) (string, string) {
	return resolveNamespacedName(name, mapping)
}

func resolveNamespacedName(name string, mapping map[string]string) (string, string) {
	if name == "" {
		return name, ""
	}
	if ns, ok := mapping[name]; ok {
		return name, ns
	}
	if idx := strings.LastIndex(name, "::"); idx > 0 {
		tail := name[idx+2:]
		head := strings.ReplaceAll(name[:idx], "::", namespaceSep)
		if ns, ok := mapping[tail]; ok {
			return tail, ns
		}
		return tail, head
	}
	keys := make([]string, 0, len(mapping))
	for tool := range mapping {
		keys = append(keys, tool)
	}
	sort.Strings(keys)
	for _, tool := range keys {
		ns := mapping[tool]
		if name == ns+namespaceSep+tool {
			return tool, ns
		}
	}
	return name, ""
}

func stampNamespace(item map[string]any, mapping map[string]string) {
	if len(mapping) == 0 || item == nil {
		return
	}
	if pyTruthy(item["namespace"]) {
		return
	}
	bare, ns := resolveNamespacedName(asStringValue(item["name"]), mapping)
	if ns != "" {
		item["name"] = bare
		item["namespace"] = ns
	}
}

func applyNamespaceToCalls(items []any, mapping map[string]string) {
	if len(mapping) == 0 {
		return
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := asStringValue(item["type"])
		if typ != "function_call" && typ != "custom_tool_call" {
			continue
		}
		stampNamespace(item, mapping)
	}
}

// AdditionalToolsFromInput 收集新版 Codex 放在 input 条目里的 additional_tools。
func AdditionalToolsFromInput(payload map[string]any) []any {
	collected := []any{}
	if payload == nil {
		return collected
	}
	for _, raw := range asListValue(payload["input"]) {
		item, ok := raw.(map[string]any)
		if !ok || asStringValue(item["type"]) != "additional_tools" {
			continue
		}
		if subs, ok := item["tools"].([]any); ok {
			collected = append(collected, subs...)
		}
	}
	return collected
}

func mergedRequestTools(payload map[string]any) []any {
	raw := []any{}
	if payload == nil {
		return raw
	}
	if tools, ok := payload["tools"].([]any); ok {
		raw = append(raw, tools...)
	}
	raw = append(raw, AdditionalToolsFromInput(payload)...)
	return raw
}

// ---------------------------------------------------------------------------
// compaction 编解码
// ---------------------------------------------------------------------------

// EncodeCompactionSummary 把摘要打包成不透明 encrypted_content。
func EncodeCompactionSummary(text string) string {
	payload := struct {
		V       int    `json:"v"`
		Summary string `json:"summary"`
	}{V: 1, Summary: text}
	raw := []byte(jsonDump(payload))
	return base64.StdEncoding.EncodeToString(raw)
}

// DecodeCompactionSummary 尽力解开 encrypted_content；非本格式的明文原样保留。
func DecodeCompactionSummary(blob string) string {
	text := strings.TrimSpace(blob)
	if text == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, text)
	padded := cleaned
	if rem := len(padded) % 4; rem != 0 {
		padded += strings.Repeat("=", 4-rem)
	}
	if raw, err := base64.StdEncoding.DecodeString(padded); err == nil {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil {
			if s, ok := obj["summary"].(string); ok {
				return s
			}
		}
	}
	return text
}

func compactionItem(summary string) map[string]any {
	return map[string]any{
		"id":                "cmp_" + randomHex(16),
		"type":              "compaction",
		"encrypted_content": EncodeCompactionSummary(summary),
	}
}

// ResponsesCompactionResponse 用上游 chat completion 构造 /v1/responses/compact 响应。
func ResponsesCompactionResponse(chat map[string]any, req map[string]any) (map[string]any, error) {
	summary := chatMessageText(chat)
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return nil, errors.New("compaction produced no summary (the model returned no text); retry")
	}
	model := ""
	if req != nil {
		model = asStringValue(req["model"])
	}
	if model == "" {
		model = asStringValue(chat["model"])
	}
	if model == "" {
		model = responsesDefaultModel
	}
	usage := responsesUsage(chat["usage"])
	if usage == nil {
		usage = map[string]any{}
	}
	return map[string]any{
		"id":          "resp_" + randomHex(16),
		"object":      "response",
		"created_at":  time.Now().Unix(),
		"status":      "completed",
		"model":       model,
		"output":      []any{compactionItem(summary)},
		"output_text": "",
		"metadata":    map[string]any{},
		"usage":       usage,
	}, nil
}

// ---------------------------------------------------------------------------
// Responses -> Chat 请求翻译
// ---------------------------------------------------------------------------

// ResponsesToChat 把 Responses API 请求体翻译成 Chat Completions 请求体。
func ResponsesToChat(req map[string]any) (map[string]any, error) {
	if req == nil {
		return nil, errors.New("responses request body must be a JSON object")
	}
	return responsesToChat(req, false), nil
}

// CompactResponsesRequest 翻译 /v1/responses/compact 请求：强制附带摘要指令并收回工具。
func CompactResponsesRequest(req map[string]any) map[string]any {
	return responsesToChat(req, true)
}

func responsesToChat(payload map[string]any, forceCompaction bool) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	compaction := forceCompaction || HasCompactionTrigger(payload)
	messages := compactMessages(nil, payload)
	if compaction && !looksLikeCompactionPrompt(messages) {
		messages = append(messages, map[string]any{"role": "user", "content": compactionPrompt})
	}
	chat := map[string]any{
		"model":    payload["model"],
		"messages": messages,
	}

	// text.format -> response_format：按任务约定始终映射。
	if text, ok := payload["text"].(map[string]any); ok {
		if fmtMap, ok := text["format"].(map[string]any); ok {
			kind := asStringValue(fmtMap["type"])
			switch kind {
			case "text", "json_object":
				chat["response_format"] = map[string]any{"type": kind}
			case "json_schema":
				schema := map[string]any{}
				for _, key := range []string{"name", "description", "schema", "strict"} {
					if v, exists := fmtMap[key]; exists {
						schema[key] = v
					}
				}
				chat["response_format"] = map[string]any{"type": kind, "json_schema": schema}
			}
		}
	}

	for _, key := range []string{"temperature", "top_p", "seed"} {
		if v, exists := payload[key]; exists && v != nil {
			chat[key] = v
		}
	}
	if v, exists := payload["max_output_tokens"]; exists && v != nil {
		chat["max_tokens"] = v
	}

	var effort any
	if reasoning, ok := payload["reasoning"].(map[string]any); ok {
		effort = reasoning["effort"]
	}
	if !pyTruthy(effort) {
		effort = payload["reasoning_effort"]
	}
	if pyTruthy(effort) {
		chat["reasoning_effort"] = effort
	}

	rawTools := []any{}
	if tools, ok := payload["tools"].([]any); ok {
		rawTools = append(rawTools, tools...)
	}
	rawTools = append(rawTools, AdditionalToolsFromInput(payload)...)
	if len(rawTools) > 0 && !compaction {
		flat, nsMap := ExpandNamespaceTools(rawTools)
		chat["tools"] = toolsForChat(flat)
		chat["_namespace_map"] = nsMap
	}

	if pyTruthy(payload["tool_choice"]) && !compaction {
		tc := deepCopyAny(payload["tool_choice"])
		if tcMap, ok := tc.(map[string]any); ok && chat["_namespace_map"] != nil {
			if nsMap, ok := chat["_namespace_map"].(map[string]string); ok {
				if fn, ok := tcMap["function"].(map[string]any); ok && pyTruthy(fn["name"]) {
					bare, _ := resolveNamespacedName(asStringValue(fn["name"]), nsMap)
					fn["name"] = bare
				}
			}
		}
		chat["tool_choice"] = tc
	}
	if v, exists := payload["parallel_tool_calls"]; exists && v != nil && !compaction {
		chat["parallel_tool_calls"] = v
	}
	return chat
}

// IsResponsesCompactPath 判断请求路径是否指向 /responses/compact。
func IsResponsesCompactPath(path string) bool {
	p := path
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	p = strings.TrimRight(p, "/")
	return strings.HasSuffix(p, "/responses/compact")
}

// ---------------------------------------------------------------------------
// Chat -> Responses 非流式响应
// ---------------------------------------------------------------------------

// responsesUsage 把 chat 的 usage 字段映射为 Responses API 的 usage 结构。
func responsesUsage(v any) map[string]any {
	u := asMapValue(v)
	if len(u) == 0 {
		return nil
	}
	cached := any(0)
	if pyTruthy(u["prompt_cache_hit_tokens"]) {
		cached = u["prompt_cache_hit_tokens"]
	} else if completionDetails := asMapValue(u["completion_tokens_details"]); completionDetails != nil && pyTruthy(completionDetails["cached_tokens"]) {
		cached = completionDetails["cached_tokens"]
	} else if promptDetails := asMapValue(u["prompt_tokens_details"]); promptDetails != nil && pyTruthy(promptDetails["cached_tokens"]) {
		cached = promptDetails["cached_tokens"]
	}
	reasoningTokens := any(0)
	if completionDetails := asMapValue(u["completion_tokens_details"]); completionDetails != nil && pyTruthy(completionDetails["reasoning_tokens"]) {
		reasoningTokens = completionDetails["reasoning_tokens"]
	} else if outputDetails := asMapValue(u["output_tokens_details"]); outputDetails != nil && pyTruthy(outputDetails["reasoning_tokens"]) {
		reasoningTokens = outputDetails["reasoning_tokens"]
	}
	inputTokens := any(0)
	if pyTruthy(u["prompt_tokens"]) {
		inputTokens = u["prompt_tokens"]
	}
	outputTokens := any(0)
	if pyTruthy(u["completion_tokens"]) {
		outputTokens = u["completion_tokens"]
	}
	totalTokens := any(0)
	if pyTruthy(u["total_tokens"]) {
		totalTokens = u["total_tokens"]
	}
	return map[string]any{
		"input_tokens":          inputTokens,
		"input_tokens_details":  map[string]any{"cached_tokens": cached},
		"output_tokens":         outputTokens,
		"output_tokens_details": map[string]any{"reasoning_tokens": reasoningTokens},
		"total_tokens":          totalTokens,
	}
}

func firstChoice(chat map[string]any) map[string]any {
	choices := asListValue(chat["choices"])
	if len(choices) == 0 {
		if typed, ok := chat["choices"].([]map[string]any); ok && len(typed) > 0 {
			return typed[0]
		}
		return map[string]any{}
	}
	if c, ok := choices[0].(map[string]any); ok {
		return c
	}
	return map[string]any{}
}

func chatMessageText(chat map[string]any) string {
	choice := firstChoice(chat)
	msg := asMapValue(choice["message"])
	if msg == nil {
		return ""
	}
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		if flat, ok := flattenContent(c).(string); ok {
			return flat
		}
	}
	if msg["content"] == nil {
		return ""
	}
	return fmt.Sprint(msg["content"])
}

func toolCallsFromMessage(msg map[string]any) []map[string]any {
	if calls, ok := msg["tool_calls"].([]any); ok {
		out := make([]map[string]any, 0, len(calls))
		for _, raw := range calls {
			if m, ok := raw.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	if calls, ok := msg["tool_calls"].([]map[string]any); ok {
		return calls
	}
	return nil
}

func responseMessageItem(id, text string) map[string]any {
	content := []any{}
	if text != "" {
		content = []any{map[string]any{
			"type":        "output_text",
			"text":        text,
			"annotations": []any{},
		}}
	}
	return map[string]any{
		"id":      id,
		"type":    "message",
		"status":  "completed",
		"role":    "assistant",
		"content": content,
	}
}

// ChatToResponse 把非流式 chat completion 还原成 Responses 对象。
func ChatToResponse(chat map[string]any, req map[string]any) map[string]any {
	if chat == nil {
		chat = map[string]any{}
	}
	if req == nil {
		req = map[string]any{}
	}

	// 压缩回合：输出唯一的 compaction item，而不是普通文本。
	if IsCompactionRequest(req) {
		if obj, err := ResponsesCompactionResponse(chat, req); err == nil {
			return obj
		}
	}

	choice := firstChoice(chat)
	msg := asMapValue(choice["message"])
	if msg == nil {
		msg = map[string]any{}
	}
	text := chatMessageText(chat)
	reasoning := asStringValue(msg["reasoning_content"])

	tools := mergedRequestTools(req)
	customNames := CustomToolNames(tools)
	_, nsMap := ExpandNamespaceTools(tools)

	output := []any{}
	if reasoning != "" {
		output = append(output, map[string]any{
			"id":      "rs_" + randomHex(16),
			"type":    "reasoning",
			"status":  "completed",
			"summary": []any{map[string]any{"type": "summary_text", "text": reasoning}},
		})
	}
	calls := toolCallsFromMessage(msg)
	for _, tc := range calls {
		fn := asMapValue(tc["function"])
		if fn == nil {
			fn = map[string]any{}
		}
		callID := asStringValue(tc["id"])
		if callID == "" {
			callID = "call_" + randomHex(16)
		}
		name := asStringValue(fn["name"])
		if customNames[name] {
			output = append(output, map[string]any{
				"id":      "ctc_" + randomHex(16),
				"type":    "custom_tool_call",
				"status":  "completed",
				"call_id": callID,
				"name":    name,
				"input":   unwrapCustomInput(fn["arguments"]),
			})
			continue
		}
		args := fn["arguments"]
		if !pyTruthy(args) {
			args = "{}"
		}
		output = append(output, map[string]any{
			"id":        "fc_" + randomHex(16),
			"type":      "function_call",
			"status":    "completed",
			"call_id":   callID,
			"name":      name,
			"arguments": args,
		})
	}
	if len(calls) == 0 {
		dsmlCalls, clean, matched := parseDSMLToolCallsWithClean(text)
		if matched && len(dsmlCalls) > 0 {
			text = clean
			for _, dc := range dsmlCalls {
				callID := asStringValue(dc["id"])
				if callID == "" {
					callID = newCallID()
				}
				args := dc["arguments"]
				if !pyTruthy(args) {
					args = "{}"
				}
				output = append(output, map[string]any{
					"id":        "fc_" + randomHex(16),
					"type":      "function_call",
					"status":    "completed",
					"call_id":   callID,
					"name":      asStringValue(dc["name"]),
					"arguments": args,
				})
			}
		}
	}
	applyNamespaceToCalls(output, nsMap)

	if text != "" || len(output) == 0 {
		output = append(output, responseMessageItem("msg_"+randomHex(16), text))
	}

	finish := asStringValue(choice["finish_reason"])
	status := "completed"
	if finish == "length" {
		status = "incomplete"
	}
	model := asStringValue(req["model"])
	if model == "" {
		model = asStringValue(chat["model"])
	}
	if model == "" {
		model = responsesDefaultModel
	}

	parallel := any(true)
	if v, exists := req["parallel_tool_calls"]; exists {
		parallel = v
	}
	toolChoice := any("auto")
	if v, exists := req["tool_choice"]; exists {
		toolChoice = v
	}
	echoTools := tools
	if echoTools == nil {
		echoTools = []any{}
	}
	obj := map[string]any{
		"id":                  "resp_" + randomHex(16),
		"object":              "response",
		"created_at":          time.Now().Unix(),
		"status":              status,
		"model":               model,
		"output":              output,
		"output_text":         text,
		"metadata":            map[string]any{},
		"parallel_tool_calls": parallel,
		"tool_choice":         toolChoice,
		"tools":               echoTools,
	}
	if usage := responsesUsage(chat["usage"]); usage != nil {
		obj["usage"] = usage
	}
	if finish == "length" {
		obj["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	}
	return obj
}

// ---------------------------------------------------------------------------
// 流式状态机
// ---------------------------------------------------------------------------

func (st *ResponsesStreamState) ensureInitialized() {
	if st.ItemIDs == nil {
		st.ItemIDs = map[string]string{}
	}
	if st.ResponseID == "" {
		st.ResponseID = "resp_" + randomHex(16)
	}
	if st.Model == "" {
		st.Model = responsesDefaultModel
	}
	if st.Created <= 0 {
		st.Created = time.Now().Unix()
	}
	if st.msgID == "" {
		st.msgID = "msg_" + randomHex(16)
	}
	if st.rsID == "" {
		st.rsID = "rs_" + randomHex(16)
	}
	if st.msgIndex == 0 && st.msgID != "" && st.outputs == nil {
		// 零值初始化：尚未分配任何输出项。
		st.msgIndex = -1
	}
	if st.reasoningIndex == 0 && st.outputs == nil {
		st.reasoningIndex = -1
	}
	if st.tools == nil {
		st.tools = map[int]*responseStreamTool{}
	}
	if !st.initialized {
		st.initialized = true
		st.parallelCalls = true
		st.toolChoice = "auto"
		st.metaTools = []any{}
		st.customNames = map[string]bool{}
		st.namespaceMap = map[string]string{}
		if st.Request != nil {
			st.Compaction = st.Compaction || IsCompactionRequest(st.Request)
			tools := mergedRequestTools(st.Request)
			st.metaTools = tools
			st.customNames = CustomToolNames(tools)
			_, st.namespaceMap = ExpandNamespaceTools(tools)
			if v, exists := st.Request["tool_choice"]; exists {
				st.toolChoice = v
			}
			if v, exists := st.Request["parallel_tool_calls"]; exists {
				st.parallelCalls = v
			}
		}
		if st.CustomNames != nil {
			st.customNames = st.CustomNames
		}
		if st.NamespaceMap != nil {
			st.namespaceMap = st.NamespaceMap
		}
	}
}

func (st *ResponsesStreamState) ensureSlot(index int) {
	for len(st.outputs) <= index {
		st.outputs = append(st.outputs, nil)
	}
}

func (st *ResponsesStreamState) appendEvent(events *[]SSEEvent, name string, payload map[string]any) {
	st.seq++
	data := make(map[string]any, len(payload)+2)
	for k, v := range payload {
		data[k] = v
	}
	data["type"] = name
	data["sequence_number"] = st.seq
	raw, _ := json.Marshal(data)
	*events = append(*events, SSEEvent{Event: name, Data: raw})
}

func (st *ResponsesStreamState) currentOutputs() []any {
	out := make([]any, 0, len(st.outputs))
	for _, o := range st.outputs {
		if o != nil {
			out = append(out, o)
		}
	}
	return out
}

func (st *ResponsesStreamState) responseObject(status string, output []any, outputText string) map[string]any {
	if output == nil {
		output = st.currentOutputs()
	}
	tools := st.metaTools
	if tools == nil {
		tools = []any{}
	}
	obj := map[string]any{
		"id":                  st.ResponseID,
		"object":              "response",
		"created_at":          st.Created,
		"status":              status,
		"model":               st.Model,
		"output":              output,
		"output_text":         outputText,
		"parallel_tool_calls": st.parallelCalls,
		"tool_choice":         st.toolChoice,
		"tools":               tools,
		"metadata":            map[string]any{},
	}
	if usage := responsesUsage(st.usage); usage != nil {
		obj["usage"] = usage
	}
	return obj
}

func (st *ResponsesStreamState) emitStarted(events *[]SSEEvent) {
	if st.Started {
		return
	}
	st.Started = true
	st.appendEvent(events, "response.created", map[string]any{
		"response": st.responseObject("in_progress", []any{}, ""),
	})
	st.appendEvent(events, "response.in_progress", map[string]any{
		"response": st.responseObject("in_progress", []any{}, ""),
	})
}

func (st *ResponsesStreamState) reasoningItem(status string) map[string]any {
	return map[string]any{
		"id":     st.rsID,
		"type":   "reasoning",
		"status": status,
		"summary": []any{map[string]any{
			"type": "summary_text",
			"text": st.reasoning.String(),
		}},
	}
}

func (st *ResponsesStreamState) closeReasoning(events *[]SSEEvent) {
	if st.reasoningIndex < 0 || st.reasoningIndex >= len(st.outputs) || st.outputs[st.reasoningIndex] != nil {
		return
	}
	fullReasoning := st.reasoning.String()
	st.appendEvent(events, "response.reasoning_summary_text.done", map[string]any{
		"item_id":       st.rsID,
		"output_index":  st.reasoningIndex,
		"summary_index": 0,
		"text":          fullReasoning,
	})
	st.appendEvent(events, "response.reasoning_summary_part.done", map[string]any{
		"item_id":       st.rsID,
		"output_index":  st.reasoningIndex,
		"summary_index": 0,
		"part":          map[string]any{"type": "summary_text", "text": fullReasoning},
	})
	item := st.reasoningItem("completed")
	st.outputs[st.reasoningIndex] = item
	st.appendEvent(events, "response.output_item.done", map[string]any{
		"output_index": st.reasoningIndex,
		"item":         item,
	})
}

func (st *ResponsesStreamState) emitTextDelta(events *[]SSEEvent, piece string) {
	if piece == "" {
		return
	}
	st.text.WriteString(piece)
	st.appendEvent(events, "response.output_text.delta", map[string]any{
		"item_id":       st.msgID,
		"output_index":  st.msgIndex,
		"content_index": 0,
		"delta":         piece,
	})
}

// feedText 缓冲可能构成 DSML 工具调用块的 "<" 后缀，其余文本立即作为 delta 发送。
func (st *ResponsesStreamState) feedText(piece string, events *[]SSEEvent) {
	st.textBuf += piece
	for st.textBuf != "" {
		idx := strings.IndexByte(st.textBuf, '<')
		if idx < 0 {
			lead := st.textBuf
			st.textBuf = ""
			st.emitTextDelta(events, lead)
			return
		}
		if idx > 0 {
			lead := st.textBuf[:idx]
			st.textBuf = st.textBuf[idx:]
			st.emitTextDelta(events, lead)
			continue
		}
		// 当前缓冲以 '<' 开头。
		calls, clean, matched := parseDSMLToolCallsWithClean(st.textBuf)
		if matched && len(calls) > 0 {
			st.dsmlCalls = append(st.dsmlCalls, calls...)
			if clean == st.textBuf {
				st.textBuf = ""
				return
			}
			st.textBuf = clean
			continue
		}
		last := strings.LastIndexByte(st.textBuf, '<')
		if last > 0 {
			lead := st.textBuf[:last]
			st.textBuf = st.textBuf[last:]
			st.emitTextDelta(events, lead)
		}
		return
	}
}

func (st *ResponsesStreamState) processChunk(chunk map[string]any, events *[]SSEEvent) {
	if usage, ok := chunk["usage"].(map[string]any); ok && len(usage) > 0 {
		if st.usage == nil || usageTotal(usage) >= usageTotal(st.usage) {
			st.usage = usage
		}
	}
	choices := asListValue(chunk["choices"])
	for _, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]any)
		if !ok {
			continue
		}
		delta := asMapValue(choice["delta"])
		if delta == nil {
			delta = map[string]any{}
		}
		if pieceStr, ok := delta["reasoning_content"].(string); ok && pieceStr != "" {
			if st.reasoningIndex < 0 {
				idx := st.OutputIndex
				st.OutputIndex++
				st.reasoningIndex = idx
				st.ensureSlot(idx)
				item := st.reasoningItem("in_progress")
				st.appendEvent(events, "response.output_item.added", map[string]any{
					"output_index": idx,
					"item":         item,
				})
				st.appendEvent(events, "response.reasoning_summary_part.added", map[string]any{
					"item_id":       st.rsID,
					"output_index":  idx,
					"summary_index": 0,
					"part":          map[string]any{"type": "summary_text", "text": ""},
				})
			}
			st.reasoning.WriteString(pieceStr)
			st.appendEvent(events, "response.reasoning_summary_text.delta", map[string]any{
				"item_id":       st.rsID,
				"output_index":  st.reasoningIndex,
				"summary_index": 0,
				"delta":         pieceStr,
			})
		}

		for _, rawTC := range asListValue(delta["tool_calls"]) {
			tc, ok := rawTC.(map[string]any)
			if !ok {
				continue
			}
			idx := intFromAny(tc["index"], 0)
			fn := asMapValue(tc["function"])
			if fn == nil {
				fn = map[string]any{}
			}
			fnName := asStringValue(fn["name"])
			fnArgs := asStringValue(fn["arguments"])
			callID := asStringValue(tc["id"])

			entry := st.tools[idx]
			if entry == nil {
				outIdx := st.OutputIndex
				st.OutputIndex++
				st.ensureSlot(outIdx)
				cid := callID
				if cid == "" {
					cid = newCallID()
				}
				isCustom := fnName != "" && st.customNames[fnName]
				prefix := "fc_"
				if isCustom {
					prefix = "ctc_"
				}
				entry = &responseStreamTool{
					index:       idx,
					outputIndex: outIdx,
					callID:      cid,
					itemID:      prefix + randomHex(16),
					name:        fnName,
					arguments:   fnArgs,
					custom:      isCustom,
				}
				st.tools[idx] = entry
				st.ItemIDs[cid] = entry.itemID
				item := map[string]any{
					"id":      entry.itemID,
					"status":  "in_progress",
					"call_id": cid,
					"name":    fnName,
				}
				if isCustom {
					item["type"] = "custom_tool_call"
					item["input"] = ""
				} else {
					item["type"] = "function_call"
					item["arguments"] = ""
				}
				stampNamespace(item, st.namespaceMap)
				st.appendEvent(events, "response.output_item.added", map[string]any{
					"output_index": outIdx,
					"item":         item,
				})
			} else {
				if fnName != "" && entry.name == "" {
					entry.name = fnName
					if st.customNames[fnName] {
						entry.custom = true
					}
				}
				if fnArgs != "" {
					entry.arguments += fnArgs
				}
			}
			if fnArgs != "" {
				if entry.custom {
					st.appendEvent(events, "response.custom_tool_call_input.delta", map[string]any{
						"output_index": entry.outputIndex,
						"item_id":      entry.itemID,
						"call_id":      entry.callID,
						"delta":        fnArgs,
					})
				} else {
					st.appendEvent(events, "response.function_call_arguments.delta", map[string]any{
						"output_index": entry.outputIndex,
						"item_id":      entry.itemID,
						"call_id":      entry.callID,
						"delta":        fnArgs,
					})
				}
			}
		}

		if pieceStr, ok := delta["content"].(string); ok && pieceStr != "" {
			if st.msgIndex < 0 {
				st.closeReasoning(events)
				idx := st.OutputIndex
				st.OutputIndex++
				st.msgIndex = idx
				st.ensureSlot(idx)
				st.appendEvent(events, "response.output_item.added", map[string]any{
					"output_index": idx,
					"item": map[string]any{
						"id":      st.msgID,
						"type":    "message",
						"status":  "in_progress",
						"role":    "assistant",
						"content": []any{},
					},
				})
				st.appendEvent(events, "response.content_part.added", map[string]any{
					"item_id":       st.msgID,
					"output_index":  idx,
					"content_index": 0,
					"part":          map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
				})
			}
			st.feedText(pieceStr, events)
		}

		if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
			st.finish = fr
		}
	}
}

func usageTotal(u map[string]any) float64 {
	if u == nil {
		return 0
	}
	switch v := u["total_tokens"].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}

func errorFromStreamChunk(chunk map[string]any) error {
	if errVal, exists := chunk["error"]; exists && errVal != nil {
		message := ""
		code := ""
		if em, ok := errVal.(map[string]any); ok {
			message = asStringValue(em["message"])
			code = asStringValue(em["code"])
		} else {
			message = asStringValue(errVal)
		}
		if message == "" {
			message = "upstream stream error"
		}
		if code != "" {
			return fmt.Errorf("upstream stream error (%s): %s", code, message)
		}
		return fmt.Errorf("upstream stream error: %s", message)
	}
	if asStringValue(chunk["type"]) == "error" {
		message := asStringValue(chunk["message"])
		if message == "" {
			message = asStringValue(chunk["error"])
		}
		if message == "" {
			message = "upstream stream error"
		}
		return fmt.Errorf("upstream stream error: %s", message)
	}
	return nil
}

// StreamResponsesEvents 消费一帧已去掉 "data:" 前缀的 chat SSE 负载，返回应写出的 Responses 事件。
func StreamResponsesEvents(data []byte, state *ResponsesStreamState) ([]SSEEvent, error) {
	if state == nil {
		return nil, errors.New("responses stream state is nil")
	}
	state.ensureInitialized()
	if state.Finished {
		return nil, nil
	}
	trimmed := strings.TrimSpace(string(data))
	// 兼容调用方直接传入带 "data:" 前缀的 SSE 帧；标准调用约定是已剥离前缀。
	if strings.HasPrefix(trimmed, "data:") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	}
	if trimmed == "" {
		return nil, nil
	}
	if trimmed == "[DONE]" {
		state.sawDone = true
		return StreamResponsesDone(state)
	}
	var chunk map[string]any
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil, fmt.Errorf("invalid chat completion stream chunk: %w", err)
	}
	if chunk == nil {
		return nil, errors.New("chat completion stream chunk is not a JSON object")
	}
	if err := errorFromStreamChunk(chunk); err != nil {
		return nil, err
	}

	events := []SSEEvent{}
	if state.Compaction {
		// 压缩回合：静默聚合摘要文本，到结束时一次性发出 compaction item。
		if usage, ok := chunk["usage"].(map[string]any); ok && len(usage) > 0 {
			if state.usage == nil || usageTotal(usage) >= usageTotal(state.usage) {
				state.usage = usage
			}
		}
		for _, rawChoice := range asListValue(chunk["choices"]) {
			choice, ok := rawChoice.(map[string]any)
			if !ok {
				continue
			}
			delta := asMapValue(choice["delta"])
			if delta == nil {
				delta = map[string]any{}
			}
			if pieceStr, ok := delta["content"].(string); ok && pieceStr != "" {
				state.text.WriteString(pieceStr)
			}
			if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
				state.finish = fr
			}
		}
		return nil, nil
	}

	state.emitStarted(&events)
	state.processChunk(chunk, &events)
	return events, nil
}

// StreamResponsesDone 结束一次 Responses 流：补齐剩余 item/文本事件并发出终止事件。
// 重复调用是幂等的，不会重复发出 response.completed。
func StreamResponsesDone(state *ResponsesStreamState) ([]SSEEvent, error) {
	if state == nil {
		return nil, errors.New("responses stream state is nil")
	}
	state.ensureInitialized()
	if state.Finished {
		return nil, nil
	}
	state.Finished = true
	events := []SSEEvent{}

	if state.Compaction {
		summary := strings.TrimSpace(state.text.String())
		if summary == "" {
			return events, errors.New("compaction produced no summary (the model returned no text); retry")
		}
		if !state.Started {
			state.Started = true
			created := state.responseObject("in_progress", []any{}, "")
			delete(created, "usage")
			delete(created, "parallel_tool_calls")
			delete(created, "tool_choice")
			delete(created, "tools")
			state.appendEvent(&events, "response.created", map[string]any{"response": created})
			inProgress := state.responseObject("in_progress", []any{}, "")
			delete(inProgress, "usage")
			delete(inProgress, "parallel_tool_calls")
			delete(inProgress, "tool_choice")
			delete(inProgress, "tools")
			state.appendEvent(&events, "response.in_progress", map[string]any{"response": inProgress})
		}
		item := compactionItem(summary)
		state.ensureSlot(0)
		state.outputs[0] = item
		if state.OutputIndex < 1 {
			state.OutputIndex = 1
		}
		state.appendEvent(&events, "response.output_item.done", map[string]any{
			"output_index": 0,
			"item":         item,
		})
		usage := responsesUsage(state.usage)
		if usage == nil {
			usage = map[string]any{"input_tokens": 0, "output_tokens": 0}
		}
		final := state.responseObject("completed", []any{item}, "")
		delete(final, "parallel_tool_calls")
		delete(final, "tool_choice")
		delete(final, "tools")
		final["usage"] = usage
		state.appendEvent(&events, "response.completed", map[string]any{"response": final})
		return events, nil
	}

	if !state.Started {
		state.emitStarted(&events)
	}

	// 1. 关闭尚未收尾的 reasoning item。
	state.closeReasoning(&events)

	// 截断流（max_tokens 或异常断开）可能留下半截 JSON 参数：丢弃这些调用。
	if len(state.tools) > 0 && (state.finish == "length" || !state.sawDone) {
		keys := make([]int, 0, len(state.tools))
		for idx := range state.tools {
			keys = append(keys, idx)
		}
		sort.Ints(keys)
		for _, idx := range keys {
			entry := state.tools[idx]
			if IsTruncatedArguments(entry.arguments) {
				delete(state.tools, idx)
				state.droppedTruncated++
			}
		}
	}

	// 2. 关闭结构化 tool_calls。
	toolKeys := make([]int, 0, len(state.tools))
	for idx := range state.tools {
		toolKeys = append(toolKeys, idx)
	}
	sort.Ints(toolKeys)
	for _, idx := range toolKeys {
		entry := state.tools[idx]
		var doneItem map[string]any
		if entry.custom {
			rawInput := unwrapCustomInput(entry.arguments)
			state.appendEvent(&events, "response.custom_tool_call_input.done", map[string]any{
				"output_index": entry.outputIndex,
				"item_id":      entry.itemID,
				"call_id":      entry.callID,
				"input":        rawInput,
			})
			doneItem = map[string]any{
				"id":      entry.itemID,
				"type":    "custom_tool_call",
				"status":  "completed",
				"call_id": entry.callID,
				"name":    entry.name,
				"input":   rawInput,
			}
		} else {
			state.appendEvent(&events, "response.function_call_arguments.done", map[string]any{
				"output_index": entry.outputIndex,
				"item_id":      entry.itemID,
				"call_id":      entry.callID,
				"arguments":    entry.arguments,
			})
			doneItem = map[string]any{
				"id":        entry.itemID,
				"type":      "function_call",
				"status":    "completed",
				"call_id":   entry.callID,
				"name":      entry.name,
				"arguments": entry.arguments,
			}
		}
		stampNamespace(doneItem, state.namespaceMap)
		state.ensureSlot(entry.outputIndex)
		state.outputs[entry.outputIndex] = doneItem
		state.appendEvent(&events, "response.output_item.done", map[string]any{
			"output_index": entry.outputIndex,
			"item":         doneItem,
		})
	}

	// 3. 冲刷 DSML 缓冲：完整块变成 DSML 调用，其余作为普通文本。
	if state.textBuf != "" {
		calls, clean, matched := parseDSMLToolCallsWithClean(state.textBuf)
		if matched && len(calls) > 0 {
			state.dsmlCalls = append(state.dsmlCalls, calls...)
		}
		flush := state.textBuf
		if matched && len(calls) > 0 {
			flush = clean
		}
		state.textBuf = ""
		if flush != "" && state.msgIndex >= 0 {
			state.emitTextDelta(&events, flush)
		}
	}

	fullText := state.text.String()
	if len(state.dsmlCalls) == 0 {
		if calls, clean, matched := parseDSMLToolCallsWithClean(fullText); matched && len(calls) > 0 {
			state.dsmlCalls = calls
			fullText = clean
		}
	}

	// 4. 没有结构化 tool_calls 时，DSML 回退成 function_call items。
	if len(state.dsmlCalls) > 0 && len(state.tools) == 0 && state.droppedTruncated == 0 {
		for _, dc := range state.dsmlCalls {
			callID := asStringValue(dc["id"])
			if callID == "" {
				callID = newCallID()
			}
			args := dc["arguments"]
			if !pyTruthy(args) {
				args = "{}"
			}
			outIdx := state.OutputIndex
			state.OutputIndex++
			state.ensureSlot(outIdx)
			fcItem := map[string]any{
				"id":        "fc_" + randomHex(16),
				"type":      "function_call",
				"status":    "completed",
				"call_id":   callID,
				"name":      asStringValue(dc["name"]),
				"arguments": args,
			}
			stampNamespace(fcItem, state.namespaceMap)
			state.outputs[outIdx] = fcItem
			added := deepCopyAny(fcItem).(map[string]any)
			added["status"] = "in_progress"
			added["arguments"] = ""
			state.appendEvent(&events, "response.output_item.added", map[string]any{
				"output_index": outIdx,
				"item":         added,
			})
			state.appendEvent(&events, "response.function_call_arguments.delta", map[string]any{
				"output_index": outIdx,
				"item_id":      fcItem["id"],
				"call_id":      callID,
				"delta":        args,
			})
			state.appendEvent(&events, "response.function_call_arguments.done", map[string]any{
				"output_index": outIdx,
				"item_id":      fcItem["id"],
				"call_id":      callID,
				"arguments":    args,
			})
			state.appendEvent(&events, "response.output_item.done", map[string]any{
				"output_index": outIdx,
				"item":         fcItem,
			})
		}
	}

	// 5. message item：有文本、或完全没有其它输出项时补一个。
	hasOther := false
	for _, o := range state.outputs {
		if o != nil {
			hasOther = true
			break
		}
	}
	if state.msgIndex >= 0 || fullText != "" || !hasOther {
		if state.msgIndex < 0 {
			idx := state.OutputIndex
			state.OutputIndex++
			state.msgIndex = idx
			state.ensureSlot(idx)
			state.appendEvent(&events, "response.output_item.added", map[string]any{
				"output_index": idx,
				"item": map[string]any{
					"id":      state.msgID,
					"type":    "message",
					"status":  "in_progress",
					"role":    "assistant",
					"content": []any{},
				},
			})
			state.appendEvent(&events, "response.content_part.added", map[string]any{
				"item_id":       state.msgID,
				"output_index":  idx,
				"content_index": 0,
				"part":          map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			})
		}
		state.appendEvent(&events, "response.output_text.done", map[string]any{
			"item_id":       state.msgID,
			"output_index":  state.msgIndex,
			"content_index": 0,
			"text":          fullText,
		})
		state.appendEvent(&events, "response.content_part.done", map[string]any{
			"item_id":       state.msgID,
			"output_index":  state.msgIndex,
			"content_index": 0,
			"part":          map[string]any{"type": "output_text", "text": fullText, "annotations": []any{}},
		})
		item := responseMessageItem(state.msgID, fullText)
		state.outputs[state.msgIndex] = item
		state.appendEvent(&events, "response.output_item.done", map[string]any{
			"output_index": state.msgIndex,
			"item":         item,
		})
	}

	emptyReasoningOnly := strings.TrimSpace(fullText) == "" &&
		strings.TrimSpace(state.reasoning.String()) != "" &&
		len(state.tools) == 0 && len(state.dsmlCalls) == 0 &&
		state.finish != "length" && state.droppedTruncated == 0

	status := "completed"
	if state.finish == "length" || state.droppedTruncated > 0 {
		status = "incomplete"
	}
	if emptyReasoningOnly {
		status = "failed"
	}
	final := state.responseObject(status, nil, fullText)
	if state.finish == "length" {
		final["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	}
	if emptyReasoningOnly {
		final["error"] = map[string]any{
			"code":    "empty_reasoning_only",
			"message": "upstream returned reasoning without output text; retry",
		}
		state.appendEvent(&events, "response.failed", map[string]any{"response": final})
	} else {
		state.appendEvent(&events, "response.completed", map[string]any{"response": final})
	}
	return events, nil
}

// StreamResponsesError 在流式读取中途出错时发出 response.failed，避免客户端把截断输出当成正常完成。
func StreamResponsesError(state *ResponsesStreamState, message, code string) []SSEEvent {
	if state == nil {
		return nil
	}
	state.ensureInitialized()
	if state.Finished {
		return nil
	}
	state.Finished = true
	events := []SSEEvent{}
	if !state.Started {
		state.emitStarted(&events)
	}
	if strings.TrimSpace(message) == "" {
		message = "upstream stream interrupted"
	}
	if strings.TrimSpace(code) == "" {
		code = "upstream_error"
	}
	final := state.responseObject("failed", nil, state.text.String())
	final["error"] = map[string]any{
		"code":    code,
		"message": message,
	}
	state.appendEvent(&events, "response.failed", map[string]any{"response": final})
	return events
}
