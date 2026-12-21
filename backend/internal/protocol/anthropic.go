// Anthropic Messages API（/v1/messages）与 Chat Completions 之间的双向转换。
//
// 本文件是 现有实现 的 Go 移植，覆盖：
//   - 请求方向 MessagesToChat：system / messages 的 content block / tools /
//     tool_choice / max_tokens / 采样参数 / thinking 与 effort 的映射，以及对
//     上游不认识字段的清理规则；
//   - 非流式 ChatToMessages：chat completion → Anthropic message；
//   - 流式 StreamMessagesEvents / StreamMessagesDone：chat SSE 帧 → Anthropic
//     事件序列（message_start … message_stop）；
//   - CountTokensMessages：CJK 感知的字符/词估算；
//   - AnthropicErrorObj：Anthropic 错误信封与状态码到 error.type 的映射；
//   - IsMessagesPath / IsMessagesCountTokensPath：路由判定。
//
// 所有函数都不修改调用方传入的 map，需要改写时先浅拷贝再返回新值。
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// ---------------------------------------------------------------------------
// 基础取值工具（与 Python 的 _anthropic_text / _anthropic_json_text 对齐）
// ---------------------------------------------------------------------------

// anthropicText 模拟 Python 的 _anthropic_text：字符串原样返回，数字与布尔
// 转成 str() 的写法，其余类型（列表、字典……）一律返回空串。
func anthropicText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return pyStr(x)
	case int64:
		return pyStr(x)
	case float64:
		return pyStr(x)
	case float32:
		return pyStr(x)
	case json.Number:
		return x.String()
	}
	return ""
}

// anthropicCompactJSON 输出紧凑 JSON（对应 json.dumps(separators=(",", ":"))），
// 不转义 <、>、&，保持 ensure_ascii=False 的观感。
func anthropicCompactJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimRight(buf.String(), "\n")
}

// anthropicJSONText 模拟 Python 的 _anthropic_json_text：None 记作 "{}"，
// 字符串原样返回，其余序列化成紧凑 JSON，失败时退回 "{}"。
func anthropicJSONText(v any) string {
	if v == nil {
		return "{}"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return anthropicCompactJSON(v)
}

// anthropicSlice 把 JSON 数组统一成 []any；兼容调用方直接传 []map[string]any。
func anthropicSlice(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []map[string]any:
		out := make([]any, 0, len(x))
		for _, item := range x {
			out = append(out, item)
		}
		return out, true
	}
	return nil, false
}

// anthropicAsInt 模拟 Python 的 int(value or 0)：无法转换时记 0。
func anthropicAsInt(v any) int {
	if n, ok := pyInt(v); ok {
		return n
	}
	return 0
}

// anthropicNewID 等价 Python 的 _new_id(prefix)：前缀 + 32 位十六进制。
func anthropicNewID(prefix string) string {
	return prefix + randomHex(16)
}

// anthropicParseToolInput 把 tool_call 的 arguments 解析成 Anthropic 的 input 对象。
func anthropicParseToolInput(v any) map[string]any {
	switch x := v.(type) {
	case nil:
		return map[string]any{}
	case map[string]any:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return map[string]any{}
		}
		var parsed any
		if err := json.Unmarshal([]byte(x), &parsed); err != nil {
			return map[string]any{"raw": x}
		}
		if m, ok := parsed.(map[string]any); ok {
			return m
		}
		return map[string]any{"value": parsed}
	}
	return map[string]any{"value": v}
}

// ---------------------------------------------------------------------------
// 内容块处理
// ---------------------------------------------------------------------------

// anthropicImagePart 把 Anthropic 的 image block 转成 OpenAI 的 image_url 部分。
// base64 源拼成 data URL，url/file 源直接取地址。
func anthropicImagePart(block map[string]any) map[string]any {
	url := ""
	if block != nil {
		if source, ok := block["source"].(map[string]any); ok {
			switch anthropicText(source["type"]) {
			case "base64":
				media := anthropicText(source["media_type"])
				if media == "" {
					media = "image/png"
				}
				url = "data:" + media + ";base64," + anthropicText(source["data"])
			case "url":
				url = anthropicText(source["url"])
			case "file":
				url = anthropicText(source["file_id"])
				if url == "" {
					url = anthropicText(source["url"])
				}
			}
		}
	}
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
}

// anthropicDocumentText 把 document block 降级为文本提示。
// 上游 chat 接口没有文档类型，text/content 源取正文，base64 源只留占位说明。
func anthropicDocumentText(block map[string]any) string {
	if block == nil {
		return ""
	}
	title := anthropicText(block["title"])
	source, _ := block["source"].(map[string]any)
	body := ""
	switch anthropicText(mapGet(source, "type")) {
	case "text":
		body = anthropicText(source["data"])
	case "content":
		body = anthropicContentToText(source["content"], false)
	case "base64":
		media := anthropicText(source["media_type"])
		if media == "" {
			media = "application/octet-stream"
		}
		body = "[document " + media + " omitted]"
	case "url":
		body = anthropicText(source["url"])
	case "file":
		body = anthropicText(source["file_id"])
		if body == "" {
			body = anthropicText(source["url"])
		}
	}
	if title != "" {
		return title + "\n" + body
	}
	return body
}

// anthropicBlockText 取一个内容块里的文本（text / content 两种形状）。
func anthropicBlockText(block map[string]any) string {
	if block == nil {
		return ""
	}
	if v, ok := block["text"]; ok {
		return anthropicText(v)
	}
	if v, ok := block["content"]; ok {
		return anthropicContentToText(v, false)
	}
	return ""
}

// anthropicContentToText 把任意内容值摊平成文本，isError 为真时加 error 前缀。
func anthropicContentToText(value any, isError bool) string {
	var text string
	switch x := value.(type) {
	case string:
		text = x
	case []any:
		var parts strings.Builder
		for _, raw := range x {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch anthropicText(item["type"]) {
			case "image":
				part := anthropicImagePart(item)
				img, _ := part["image_url"].(map[string]any)
				parts.WriteString(anthropicText(mapGet(img, "url")))
			case "document":
				parts.WriteString(anthropicDocumentText(item))
			default:
				parts.WriteString(anthropicBlockText(item))
			}
		}
		text = parts.String()
	case map[string]any:
		text = anthropicBlockText(x)
	default:
		text = anthropicText(value)
	}
	if isError {
		return "error: " + text
	}
	return text
}

// anthropicToolResultContent 拼出 tool_result 的 chat content。
//
// 纯文本结果折叠成一个字符串（最省 token）；含图片的结果必须保留结构化的
// image_url 部分——上游把 data URL 当文本计价（约一 token 一字符），把截图
// 摊平成 base64 文本会直接把上下文顶爆。
func anthropicToolResultContent(value any, isError bool) any {
	items, isList := anthropicSlice(value)
	if !isList {
		return anthropicContentToText(value, isError)
	}
	parts := make([]any, 0, len(items))
	hasImage := false
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			if s, isStr := raw.(string); isStr {
				parts = append(parts, map[string]any{"type": "text", "text": s})
			}
			continue
		}
		switch anthropicText(item["type"]) {
		case "image":
			part := anthropicImagePart(item)
			img, _ := part["image_url"].(map[string]any)
			if url := anthropicText(mapGet(img, "url")); url != "" {
				hasImage = true
				parts = append(parts, part)
			} else {
				parts = append(parts, map[string]any{"type": "text", "text": "[image omitted: no data]"})
			}
		case "document":
			parts = append(parts, map[string]any{"type": "text", "text": anthropicDocumentText(item)})
		default:
			if text := anthropicBlockText(item); text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": text})
			}
		}
	}
	if !hasImage {
		var joined strings.Builder
		for _, raw := range parts {
			part, ok := raw.(map[string]any)
			if !ok || anthropicText(part["type"]) != "text" {
				continue
			}
			joined.WriteString(anthropicText(part["text"]))
		}
		if isError {
			return "error: " + joined.String()
		}
		return joined.String()
	}
	if isError {
		parts = append([]any{map[string]any{"type": "text", "text": "error:"}}, parts...)
	}
	return parts
}

// anthropicSystemText 把 system（字符串或 block 数组）拼成一段文本。
func anthropicSystemText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	items, ok := anthropicSlice(value)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if text := anthropicText(item["text"]); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

// anthropicToolChoice 把 Anthropic 的 tool_choice 映射成 chat 形态。
func anthropicToolChoice(value any) any {
	switch x := value.(type) {
	case string:
		val := strings.ToLower(strings.TrimSpace(x))
		switch val {
		case "auto":
			return "auto"
		case "any":
			return "required"
		case "none":
			return "none"
		case "required":
			return "required"
		}
		return val
	case map[string]any:
		switch strings.ToLower(strings.TrimSpace(anthropicText(x["type"]))) {
		case "auto":
			return "auto"
		case "any":
			return "required"
		case "none":
			return "none"
		case "tool":
			return map[string]any{
				"type":     "function",
				"function": map[string]any{"name": anthropicText(x["name"])},
			}
		}
	}
	return nil
}

// anthropicToolsToChat 把 Anthropic 的 tools 转成 chat tools。
//
// 带 input_schema 的客户端工具正常转发；没有 schema 的（比如
// web_search_20250305 这类服务端工具）被跳过，并在 system 里追加一句说明，
// 让模型知道这些工具在本网关不可用，而不是凭空调用它们。
func anthropicToolsToChat(tools any) ([]any, []string) {
	out := make([]any, 0)
	skipped := make([]string, 0)
	items, ok := anthropicSlice(tools)
	if !ok {
		return out, skipped
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if _, isFn := item["function"].(map[string]any); isFn {
			out = append(out, item)
			continue
		}
		name := anthropicText(item["name"])
		if name == "" {
			name = anthropicText(item["type"])
		}
		schema, has := item["input_schema"]
		if !has || schema == nil {
			schema, has = item["parameters"]
			if !has {
				schema = nil
			}
		}
		if schema == nil {
			if name != "" {
				skipped = append(skipped, name)
			}
			continue
		}
		fn := map[string]any{"name": name, "parameters": schema}
		if desc, has := item["description"]; has && desc != nil {
			fn["description"] = desc
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	return out, skipped
}

// anthropicEffortFromMessages 从 output_config.effort 或 thinking.budget_tokens
// 推出上游的 reasoning_effort 档位。
func anthropicEffortFromMessages(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if outputConfig, ok := payload["output_config"].(map[string]any); ok {
		if effort := strings.TrimSpace(anthropicText(outputConfig["effort"])); effort != "" {
			return effort
		}
	}
	thinking, ok := payload["thinking"].(map[string]any)
	if !ok {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(anthropicText(thinking["type"]))) {
	case "disabled":
		return "none"
	case "enabled":
	default:
		return ""
	}
	budget := anthropicAsInt(thinking["budget_tokens"])
	if budget <= 0 {
		return ""
	}
	switch {
	case budget >= 32000:
		return "xhigh"
	case budget >= 16000:
		return "high"
	case budget >= 8000:
		return "medium"
	}
	return "low"
}

// anthropicBlocksToMessages 把一条 messages 的 content block 数组拆成 chat 消息：
// tool_result 先出（各自成 role=tool 消息），其余内容合成一条 role 消息。
func anthropicBlocksToMessages(role string, blocks []any) []any {
	toolCalls := make([]any, 0)
	toolMessages := make([]any, 0)
	contentParts := make([]any, 0)
	texts := make([]string, 0)
	hasNonText := false

	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch anthropicText(block["type"]) {
		case "thinking", "redacted_thinking":
			// 未签名的思考块不收：请求侧一律丢弃，避免把半截推理发给上游。
			continue
		case "tool_use", "server_tool_use":
			toolCalls = append(toolCalls, map[string]any{
				"id":   anthropicText(block["id"]),
				"type": "function",
				"function": map[string]any{
					"name":      anthropicText(block["name"]),
					"arguments": anthropicJSONText(block["input"]),
				},
			})
			continue
		case "tool_result":
			isError := false
			if flag, isBool := block["is_error"].(bool); isBool {
				isError = flag
			}
			toolMessages = append(toolMessages, map[string]any{
				"role":         "tool",
				"tool_call_id": anthropicText(block["tool_use_id"]),
				"content":      anthropicToolResultContent(block["content"], isError),
			})
			continue
		case "image":
			part := anthropicImagePart(block)
			img, _ := part["image_url"].(map[string]any)
			if anthropicText(mapGet(img, "url")) == "" {
				continue
			}
			hasNonText = true
			contentParts = append(contentParts, part)
			continue
		case "document":
			hasNonText = true
			contentParts = append(contentParts, map[string]any{
				"type": "text", "text": anthropicDocumentText(block),
			})
			continue
		}
		text := anthropicBlockText(block)
		texts = append(texts, text)
		contentParts = append(contentParts, map[string]any{"type": "text", "text": text})
	}

	out := make([]any, 0, len(toolMessages)+1)
	out = append(out, toolMessages...)
	if len(toolCalls) == 0 && len(texts) == 0 && !hasNonText {
		return out
	}
	msg := map[string]any{"role": role}
	if role == "" {
		msg["role"] = "user"
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	switch {
	case hasNonText:
		msg["content"] = contentParts
	case len(texts) > 0:
		msg["content"] = strings.Join(texts, "")
	default:
		msg["content"] = ""
	}
	out = append(out, msg)
	return out
}

// ---------------------------------------------------------------------------
// 请求方向：Messages -> Chat
// ---------------------------------------------------------------------------

// MessagesToChat 把一次 Anthropic Messages 请求翻译成 Chat Completions 请求。
//
// 返回值是新的 map，调用方传入的 req 不会被修改。请求形状不合法时返回
// error，调用方应把它包成 400 invalid_request_error 响应对应客户端。
func MessagesToChat(req map[string]any) (map[string]any, error) {
	if req == nil {
		return nil, errors.New("request body must be a JSON object")
	}
	model := strings.TrimSpace(anthropicText(req["model"]))
	if model == "" {
		return nil, errors.New("model is required")
	}
	msgsAny, ok := anthropicSlice(req["messages"])
	if !ok {
		return nil, errors.New("messages must be a list")
	}
	if len(msgsAny) == 0 {
		return nil, errors.New("messages must not be empty")
	}

	chat := map[string]any{"model": model, "messages": []any{}}

	for _, key := range []string{"temperature", "top_p"} {
		if v, has := req[key]; has && v != nil {
			chat[key] = v
		}
	}
	if v, has := req["max_tokens"]; has && v != nil {
		chat["max_tokens"] = v
	}
	if v, has := req["stream"]; has && v != nil {
		chat["stream"] = pyTruthy(v)
	}
	if stops, ok := anthropicSlice(req["stop_sequences"]); ok && len(stops) > 0 {
		chat["stop"] = stops
	}
	if metadata, ok := req["metadata"].(map[string]any); ok {
		if userID, has := metadata["user_id"]; has && userID != nil {
			chat["user"] = userID
		}
	}

	tools, skipped := anthropicToolsToChat(req["tools"])
	if len(tools) > 0 {
		chat["tools"] = tools
	}
	if choice := anthropicToolChoice(req["tool_choice"]); choice != nil {
		chat["tool_choice"] = choice
	}
	if rawChoice, ok := req["tool_choice"].(map[string]any); ok {
		if flag, isBool := rawChoice["disable_parallel_tool_use"].(bool); isBool && flag {
			chat["parallel_tool_calls"] = false
		}
	}
	if effort := anthropicEffortFromMessages(req); effort != "" {
		chat["reasoning_effort"] = effort
	}

	messages := make([]any, 0, len(msgsAny)+1)
	system := anthropicSystemText(req["system"])
	if len(skipped) > 0 {
		note := "These Anthropic server tools are not available here: " +
			strings.Join(skipped, ", ") + ". Do not call them."
		if system != "" {
			system = system + "\n" + note
		} else {
			system = note
		}
	}
	if system != "" {
		messages = append(messages, map[string]any{"role": "system", "content": system})
	}

	for index, raw := range msgsAny {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role := strings.TrimSpace(anthropicText(item["role"]))
		if role == "" {
			role = "user"
		}
		content := item["content"]
		if role == "system" || role == "developer" {
			// Claude Code 新版会把 system 消息塞进 messages（mid-conversation
			// system beta）。上游认识 system 角色，就地保留，不整单报错。
			text := anthropicSystemText(content)
			if text == "" {
				text = anthropicContentToText(content, false)
			}
			if text != "" {
				messages = append(messages, map[string]any{"role": "system", "content": text})
			}
			continue
		}
		if role != "user" && role != "assistant" {
			return nil, fmt.Errorf(
				"messages[%d].role %q must be user or assistant; "+
					"pass a system prompt in the top-level system field", index, role)
		}
		if s, isStr := content.(string); isStr {
			messages = append(messages, map[string]any{"role": role, "content": s})
			continue
		}
		if blocks, isList := anthropicSlice(content); isList {
			messages = append(messages, anthropicBlocksToMessages(role, blocks)...)
			continue
		}
		if content != nil {
			if text := anthropicText(content); text != "" {
				messages = append(messages, map[string]any{"role": role, "content": text})
			}
		}
	}
	chat["messages"] = messages
	return chat, nil
}

// ---------------------------------------------------------------------------
// 响应方向：Chat -> Messages（非流式）
// ---------------------------------------------------------------------------

// anthropicUsage 把 chat 的 usage 映射成 Anthropic 的 token 计数。
//
// 上游的 prompt_tokens 已经把缓存命中算进输入（命中部分也计费），而 Anthropic
// 客户端把上下文窗口算成 input + cache_read + cache_creation；直接把总数当
// input_tokens 会重复计一次缓存，窗口看起来比实际更满。这里报告未缓存的真实输入。
func anthropicUsage(usage any) map[string]any {
	out := map[string]any{
		"input_tokens":                0,
		"cache_creation_input_tokens": 0,
		"cache_read_input_tokens":     0,
		"output_tokens":               0,
	}
	u, ok := usage.(map[string]any)
	if !ok {
		return out
	}
	promptTokens := anthropicAsInt(u["prompt_tokens"])
	out["output_tokens"] = anthropicAsInt(u["completion_tokens"])
	cached := u["prompt_cache_hit_tokens"]
	if cached == nil {
		cached = 0
		if best := bestCachedTokens(u); best > 0 {
			cached = best
		}
	}
	cacheRead := anthropicAsInt(cached)
	cacheCreation := anthropicAsInt(u["prompt_cache_write_tokens"])
	out["cache_read_input_tokens"] = cacheRead
	out["cache_creation_input_tokens"] = cacheCreation
	if input := promptTokens - cacheRead - cacheCreation; input > 0 {
		out["input_tokens"] = input
	}
	if tier := u["service_tier"]; pyTruthy(tier) {
		out["service_tier"] = tier
	}
	return out
}

// anthropicMessageID 保证 message id 带 msg_ 前缀；空值现生成一个。
func anthropicMessageID(value any) string {
	text := anthropicText(value)
	if text == "" {
		return anthropicNewID("msg_")
	}
	if strings.HasPrefix(text, "msg_") {
		return text
	}
	return "msg_" + text
}

// anthropicStopReason 把 chat 的 finish_reason 映射成 Anthropic 的 stop_reason。
func anthropicStopReason(finishReason any) string {
	switch strings.ToLower(strings.TrimSpace(anthropicText(finishReason))) {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter", "refusal":
		return "refusal"
	}
	return "end_turn"
}

// ChatToMessages 把一条 chat completion 折叠成 Anthropic Messages 响应。
//
// req 只用于在 chat 响应没带 model 时回填模型名，可以为 nil。
func ChatToMessages(chat map[string]any, req map[string]any) map[string]any {
	if chat == nil {
		chat = map[string]any{}
	}
	message := map[string]any{}
	finish := any(nil)
	if choices, ok := chat["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if msg, ok := choice["message"].(map[string]any); ok {
				message = msg
			}
			finish = choice["finish_reason"]
		}
	}

	content := make([]any, 0, 4)
	// 上游的 thinking 轨迹转成原生 thinking 块，Claude Code 这类客户端才画得出来；
	// 请求侧会丢掉收到的 thinking，所以不会有未签名的推理流回上游。
	if reasoning := anthropicText(message["reasoning_content"]); reasoning != "" {
		content = append(content, map[string]any{"type": "thinking", "thinking": reasoning})
	}
	text := message["content"]
	if parts, isList := anthropicSlice(text); isList {
		var joined strings.Builder
		for _, raw := range parts {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			joined.WriteString(anthropicBlockText(part))
		}
		text = joined.String()
	}
	if s := anthropicText(text); s != "" {
		content = append(content, map[string]any{"type": "text", "text": s})
	}
	if calls, ok := anthropicSlice(message["tool_calls"]); ok {
		for _, raw := range calls {
			call, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := call["function"].(map[string]any)
			id := anthropicText(call["id"])
			if id == "" {
				id = anthropicNewID("toolu_")
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  anthropicText(mapGet(fn, "name")),
				"input": anthropicParseToolInput(mapGet(fn, "arguments")),
			})
		}
	}

	model := anthropicText(chat["model"])
	if model == "" && req != nil {
		model = anthropicText(req["model"])
	}
	return map[string]any{
		"id":            anthropicMessageID(chat["id"]),
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       content,
		"stop_reason":   anthropicStopReason(finish),
		"stop_sequence": nil,
		"usage":         anthropicUsage(chat["usage"]),
	}
}

// ---------------------------------------------------------------------------
// token 估算（count_tokens）
// ---------------------------------------------------------------------------

// estimateTokensAnthropic 是网关自己的 CJK 感知估算：每个 CJK 字符记 1 token，
// 其余字符按 3.6 字符一 token 取整，且非空文本至少记 1。系数按当前规范
// estimate_tokens 完全一致——这是本网关的记账口径，不是官方分词器。
func estimateTokensAnthropic(text string) int {
	if text == "" {
		return 0
	}
	cjk := 0
	for _, r := range text {
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) {
			cjk++
		}
	}
	// 与 Python 一致：按 UTF-8 码点计长度，CJK 用码点数，其余用码点数。
	total := 0
	for range text {
		total++
	}
	other := total - cjk
	if scaled := int(float64(other) / 3.6); scaled > 1 {
		return cjk + scaled
	}
	return cjk + 1
}

// anthropicEstimateChatTokens 按 chat 请求逐条累加估算 token。
func anthropicEstimateChatTokens(chat map[string]any) int {
	total := 0
	count := func(value string) {
		if value != "" {
			total += estimateTokensAnthropic(value)
		}
	}
	if chat == nil {
		return 0
	}
	if messages, ok := anthropicSlice(chat["messages"]); ok {
		for _, raw := range messages {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			count(anthropicJSONText(msg["content"]))
			if calls, ok := anthropicSlice(msg["tool_calls"]); ok {
				for _, call := range calls {
					if _, isMap := call.(map[string]any); isMap {
						count(anthropicJSONText(call))
					}
				}
			}
		}
	}
	if tools, ok := anthropicSlice(chat["tools"]); ok {
		for _, tool := range tools {
			count(anthropicJSONText(tool))
		}
	}
	return total
}

// CountTokensMessages 实现 /v1/messages/count_tokens 的响应体。
//
// 上游没有 Anthropic 分词器，这里返回网关口径的估算值，形状保持原生
// {"input_tokens": N}。请求不合法时返回 400 的 Anthropic 错误信封。
func CountTokensMessages(req map[string]any) map[string]any {
	chat, err := MessagesToChat(req)
	if err != nil {
		return AnthropicErrorObj(400, err.Error())
	}
	return map[string]any{"input_tokens": anthropicEstimateChatTokens(chat)}
}

// ---------------------------------------------------------------------------
// 错误信封与路径判定
// ---------------------------------------------------------------------------

// AnthropicErrorType 把 HTTP 状态码映射成 Anthropic 的 error.type 词表。
func AnthropicErrorType(status int) string {
	switch status {
	case 400, 422:
		return "invalid_request_error"
	case 401:
		return "authentication_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 429:
		return "rate_limit_error"
	case 503, 529:
		return "overloaded_error"
	}
	return "api_error"
}

// AnthropicErrorObj 构造 Anthropic 错误信封。
func AnthropicErrorObj(status int, message string) map[string]any {
	if message == "" {
		message = "upstream error"
	}
	return map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    AnthropicErrorType(status),
			"message": message,
		},
	}
}

// anthropicPath 去掉查询串，路由判定只看 path 本体。
func anthropicPath(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return path[:i]
	}
	return path
}

// IsMessagesPath 判断请求是否走 /v1/messages（含无 /v1 前缀的写法）。
func IsMessagesPath(path string) bool {
	switch anthropicPath(path) {
	case "/v1/messages", "/messages":
		return true
	}
	return false
}

// IsMessagesCountTokensPath 判断请求是否走 count_tokens 端点。
func IsMessagesCountTokensPath(path string) bool {
	switch anthropicPath(path) {
	case "/v1/messages/count_tokens", "/messages/count_tokens":
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// 流式：chat SSE 帧 -> Anthropic 事件序列
// ---------------------------------------------------------------------------

// MessagesStreamState 是一次 /v1/messages 流式转换的状态。
type MessagesStreamState struct {
	MessageID string // 已带 msg_ 前缀的 message id
	Model     string // 响应模型名，上游 chunk 带 model 时以 chunk 为准
	Started   bool   // 是否已发过 message_start
	Finished  bool   // 是否已发过 message_stop
	Index     int    // 下一个可用的 content block 索引
}

// messagesToolEntry 记录流式过程中一个工具调用块的开合状态。
type messagesToolEntry struct {
	idx    int    // 上游 tool_calls[].index
	block  int    // 分配到的 content block 索引
	id     string // tool_use id
	name   string // 函数名
	opened bool   // 是否已发过 content_block_start
}

// messagesStreamRun 保存一次流转中无法放进公开状态结构里的细节。
type messagesStreamRun struct {
	thinkingOpen bool
	thinkingIdx  int
	textOpen     bool
	textIdx      int
	next         int
	tools        map[int]*messagesToolEntry
	toolOrder    []int
	usage        map[string]any
	stop         string // 已映射成 Anthropic 词表的 stop_reason
	failed       bool
}

// messagesRunLimit 限制登记表规模：被遗弃的流（客户端断开却没收到 message_stop）
// 会一直挂在表里，超限时淘汰最老的一条，避免内存无上限增长。
const messagesRunLimit = 1024

var messagesRuns = struct {
	mu   sync.Mutex
	runs map[*MessagesStreamState]*messagesStreamRun
}{runs: make(map[*MessagesStreamState]*messagesStreamRun)}

// messagesRunFor 取出（或新建）一个状态的流细节。
func messagesRunFor(state *MessagesStreamState) *messagesStreamRun {
	messagesRuns.mu.Lock()
	defer messagesRuns.mu.Unlock()
	run := messagesRuns.runs[state]
	if run == nil {
		if len(messagesRuns.runs) >= messagesRunLimit {
			for stale := range messagesRuns.runs {
				delete(messagesRuns.runs, stale)
				break
			}
		}
		run = &messagesStreamRun{
			next:  state.Index,
			tools: make(map[int]*messagesToolEntry),
		}
		messagesRuns.runs[state] = run
	}
	return run
}

// messagesRunDrop 在流结束后清理登记项。
func messagesRunDrop(state *MessagesStreamState) {
	messagesRuns.mu.Lock()
	delete(messagesRuns.runs, state)
	messagesRuns.mu.Unlock()
}

// anthropicFrame 构造一帧 SSE：event 名 + 只带 data 的紧凑 JSON（内含 type）。
func anthropicFrame(event string, payload map[string]any) SSEEvent {
	body := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		body[k] = v
	}
	body["type"] = event
	return SSEEvent{Event: event, Data: []byte(anthropicCompactJSON(body))}
}

// anthropicStripDataPrefix 从一行 SSE 里取出 data 负载；注释/心跳/空行返回空串。
func anthropicStripDataPrefix(line string) string {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, ":") {
		return ""
	}
	for strings.HasPrefix(line, "data:") {
		line = strings.TrimSpace(line[len("data:"):])
	}
	if line == "" || strings.HasPrefix(line, ":") {
		return ""
	}
	return line
}

// messagesEnsureStart 发 message_start（只发一次）。
func messagesEnsureStart(state *MessagesStreamState, run *messagesStreamRun, chunk map[string]any) []SSEEvent {
	if state.Started {
		return nil
	}
	state.Started = true
	if chunk != nil {
		state.MessageID = anthropicMessageID(chunk["id"])
		if model := anthropicText(chunk["model"]); model != "" {
			state.Model = model
		}
	}
	if state.MessageID == "" {
		state.MessageID = anthropicNewID("msg_")
	}
	return []SSEEvent{anthropicFrame("message_start", map[string]any{
		"message": map[string]any{
			"id":            state.MessageID,
			"type":          "message",
			"role":          "assistant",
			"content":       []any{},
			"model":         state.Model,
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})}
}

// messagesEnsureThinking 打开 thinking 块。
func messagesEnsureThinking(state *MessagesStreamState, run *messagesStreamRun) []SSEEvent {
	if run.thinkingOpen {
		return nil
	}
	run.thinkingIdx = run.next
	run.next++
	state.Index = run.next
	run.thinkingOpen = true
	return []SSEEvent{anthropicFrame("content_block_start", map[string]any{
		"index":         run.thinkingIdx,
		"content_block": map[string]any{"type": "thinking", "thinking": ""},
	})}
}

// messagesEnsureText 打开 text 块；先关掉还开着的 thinking 块。
func messagesEnsureText(state *MessagesStreamState, run *messagesStreamRun) []SSEEvent {
	if run.textOpen {
		return nil
	}
	frames := make([]SSEEvent, 0, 2)
	if run.thinkingOpen {
		run.thinkingOpen = false
		frames = append(frames, anthropicFrame("content_block_stop", map[string]any{
			"index": run.thinkingIdx,
		}))
	}
	run.textIdx = run.next
	run.next++
	state.Index = run.next
	run.textOpen = true
	frames = append(frames, anthropicFrame("content_block_start", map[string]any{
		"index":         run.textIdx,
		"content_block": map[string]any{"type": "text", "text": ""},
	}))
	return frames
}

// messagesFinalize 收尾：补 message_start、关掉所有开着的块，再发
// message_delta（stop_reason + usage）与 message_stop。
func messagesFinalize(state *MessagesStreamState, run *messagesStreamRun) []SSEEvent {
	frames := make([]SSEEvent, 0, 8)
	frames = append(frames, messagesEnsureStart(state, run, nil)...)
	if run.thinkingOpen {
		run.thinkingOpen = false
		frames = append(frames, anthropicFrame("content_block_stop", map[string]any{
			"index": run.thinkingIdx,
		}))
	}
	if run.textOpen {
		run.textOpen = false
		frames = append(frames, anthropicFrame("content_block_stop", map[string]any{
			"index": run.textIdx,
		}))
	}
	for _, idx := range run.toolOrder {
		entry := run.tools[idx]
		if entry == nil || !entry.opened {
			continue
		}
		frames = append(frames, anthropicFrame("content_block_stop", map[string]any{
			"index": entry.block,
		}))
	}
	stop := run.stopReason()
	state.Finished = true
	frames = append(frames, anthropicFrame("message_delta", map[string]any{
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": anthropicUsage(run.usage),
	}))
	frames = append(frames, anthropicFrame("message_stop", map[string]any{}))
	return frames
}

// stopReason 返回已记录的 finish_reason 对应的 stop_reason；未记录时为 end_turn。
func (r *messagesStreamRun) stopReason() string {
	if r == nil {
		return "end_turn"
	}
	if r.stop == "" {
		return "end_turn"
	}
	return r.stop
}

// StreamMessagesEvents 把一段 chat SSE 数据（可能含多行、多帧）翻译成 Anthropic 事件。
//
// 与 Python 的 stream_messages_events 对应，但 Go 侧一次只喂一块数据，所以只在
// 看到 [DONE] 时收尾；上游直接断流（没有 [DONE]）时由调用方补一次
// StreamMessagesDone。SSE 注释行（`: ping` 之类的心跳）会被静默忽略。
func StreamMessagesEvents(data []byte, state *MessagesStreamState) ([]SSEEvent, error) {
	if state == nil {
		return nil, errors.New("messages stream state is required")
	}
	if state.Finished {
		return nil, nil
	}
	run := messagesRunFor(state)
	if run.failed {
		return nil, nil
	}

	frames := make([]SSEEvent, 0, 8)
	sawDone := false
	for _, line := range strings.Split(string(data), "\n") {
		payload := anthropicStripDataPrefix(line)
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			sawDone = true
			break
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if errObj, ok := chunk["error"].(map[string]any); ok {
			run.failed = true
			message := anthropicText(errObj["message"])
			if message == "" {
				message = "upstream error"
			}
			frames = append(frames, anthropicFrame("error", map[string]any{
				"error": map[string]any{
					"type":    AnthropicErrorType(502),
					"message": message,
				},
			}))
			// 保留 run.failed 标记（不立刻清理登记项）：这条流已经以 error 事件
			// 结束，后续数据与 StreamMessagesDone 都必须安静收场，不能补发
			// message_start / message_stop 让客户端以为又起了新一轮。
			return frames, nil
		}
		frames = append(frames, messagesEnsureStart(state, run, chunk)...)
		// usage 要在 choices 判空之前取：上游最后一帧同时带 usage 与
		// finish_reason 且没有 delta，跳过它会让流式 usage 全变 0。
		if usage, ok := chunk["usage"].(map[string]any); ok {
			run.usage = usage
		}
		choices, _ := anthropicSlice(chunk["choices"])
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		if reason := anthropicText(mapGet(delta, "reasoning_content")); reason != "" {
			frames = append(frames, messagesEnsureThinking(state, run)...)
			frames = append(frames, anthropicFrame("content_block_delta", map[string]any{
				"index": run.thinkingIdx,
				"delta": map[string]any{"type": "thinking_delta", "thinking": reason},
			}))
		}
		if text := anthropicText(mapGet(delta, "content")); text != "" {
			frames = append(frames, messagesEnsureText(state, run)...)
			frames = append(frames, anthropicFrame("content_block_delta", map[string]any{
				"index": run.textIdx,
				"delta": map[string]any{"type": "text_delta", "text": text},
			}))
		}
		if calls, ok := anthropicSlice(mapGet(delta, "tool_calls")); ok {
			for _, raw := range calls {
				call, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				idx, okIdx := pyInt(call["index"])
				if !okIdx {
					idx = 0
				}
				entry := run.tools[idx]
				if entry == nil {
					entry = &messagesToolEntry{idx: idx, block: -1}
					run.tools[idx] = entry
					run.toolOrder = append(run.toolOrder, idx)
				}
				if id := anthropicText(call["id"]); id != "" {
					entry.id = id
				}
				fn, _ := call["function"].(map[string]any)
				if name := anthropicText(mapGet(fn, "name")); name != "" {
					entry.name = name
				}
				args := mapGet(fn, "arguments")
				if !entry.opened && pyTruthy(args) {
					// 工具块按出现顺序分配索引；开着的前序块必须先关掉。
					if run.thinkingOpen {
						run.thinkingOpen = false
						frames = append(frames, anthropicFrame("content_block_stop", map[string]any{
							"index": run.thinkingIdx,
						}))
					}
					if run.textOpen {
						run.textOpen = false
						frames = append(frames, anthropicFrame("content_block_stop", map[string]any{
							"index": run.textIdx,
						}))
					}
					entry.opened = true
					entry.block = run.next
					run.next++
					state.Index = run.next
					if entry.id == "" {
						entry.id = fmt.Sprintf("toolu_%d", idx)
					}
					frames = append(frames, anthropicFrame("content_block_start", map[string]any{
						"index": entry.block,
						"content_block": map[string]any{
							"type":  "tool_use",
							"id":    entry.id,
							"name":  entry.name,
							"input": map[string]any{},
						},
					}))
				}
				if entry.opened && pyTruthy(args) {
					frames = append(frames, anthropicFrame("content_block_delta", map[string]any{
						"index": entry.block,
						"delta": map[string]any{
							"type":         "input_json_delta",
							"partial_json": anthropicText(args),
						},
					}))
				}
			}
		}
		if finish := choice["finish_reason"]; pyTruthy(finish) {
			run.stop = anthropicStopReason(finish)
		}
	}

	if sawDone {
		frames = append(frames, messagesFinalize(state, run)...)
		messagesRunDrop(state)
	}
	return frames, nil
}

// StreamMessagesDone 在上游断流（没收到 [DONE]）时补完收尾事件。
//
// 幂等：已经发过 message_stop 的状态返回 nil，所以调用方可以无条件调用。
func StreamMessagesDone(state *MessagesStreamState) ([]SSEEvent, error) {
	if state == nil {
		return nil, errors.New("messages stream state is required")
	}
	if state.Finished {
		return nil, nil
	}
	run := messagesRunFor(state)
	if run.failed {
		messagesRunDrop(state)
		return nil, nil
	}
	frames := messagesFinalize(state, run)
	messagesRunDrop(state)
	return frames, nil
}

// StreamMessagesError 在上游流中途出错时发出 Anthropic error 事件并结束该流。
func StreamMessagesError(state *MessagesStreamState, message string) []SSEEvent {
	if state == nil || state.Finished {
		return nil
	}
	run := messagesRunFor(state)
	if run.failed {
		messagesRunDrop(state)
		return nil
	}
	run.failed = true
	state.Finished = true
	messagesRunDrop(state)
	if strings.TrimSpace(message) == "" {
		message = "upstream stream interrupted"
	}
	return []SSEEvent{anthropicFrame("error", map[string]any{
		"error": map[string]any{
			"type":    AnthropicErrorType(502),
			"message": message,
		},
	})}
}
