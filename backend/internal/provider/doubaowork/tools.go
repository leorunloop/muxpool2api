package doubaowork

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// OpenAI Tool Calling 协议适配（Prompt 注入 + 流式 <tool_call> 解析）
// ---------------------------------------------------------------------------
//
// 豆包网页/桌面端 /chat/completion 接口只接收纯文本块，没有原生的 tools 参数。
// 当客户端（OpenAI / Responses / Anthropic Messages 经转换后）传入 tools 且
// tool_choice != "none" 时：
//   1. 不再注入「纯文本禁止文件读写/终端」约束，避免模型拒绝使用外部工具；
//   2. 注入客户端工具目录与 <tool_call> JSON 输出协议，并明确禁止调用豆包云端沙箱；
//   3. 流式阶段通过 toolCallParser 拦截 <tool_call>...</tool_call>（及兼容的
//      <mux_tool_call>），实时转换成标准 OpenAI delta.tool_calls 与
//      finish_reason="tool_calls"。

type toolSpec struct {
	Name        string
	Description string
	Parameters  any
}

type chatToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type parsedToolCall struct {
	Name      string
	Arguments string
}

// extractToolSpecs 从 OpenAI 风格 payload 中解析工具目录（兼容 tools / functions / 裸对象）。
func extractToolSpecs(payload map[string]any) []toolSpec {
	if payload == nil {
		return nil
	}
	var rawList []any
	if list, ok := payload["tools"].([]any); ok && len(list) > 0 {
		rawList = list
	} else if list, ok := payload["functions"].([]any); ok && len(list) > 0 {
		rawList = list
	}
	if len(rawList) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(rawList))
	out := make([]toolSpec, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			continue
		}
		fn := m
		if nested, ok := m["function"].(map[string]any); ok && nested != nil {
			fn = nested
		}
		name := strings.TrimSpace(str(fn["name"]))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, toolSpec{
			Name:        name,
			Description: strings.TrimSpace(str(fn["description"])),
			Parameters:  fn["parameters"],
		})
	}
	return out
}

// parseToolChoice 解析 OpenAI tool_choice，返回 (mode, forcedName)。
// mode 取值："auto" | "none" | "required" | "function"。
func parseToolChoice(v any) (string, string) {
	switch t := v.(type) {
	case nil:
		return "auto", ""
	case string:
		s := strings.TrimSpace(t)
		low := strings.ToLower(s)
		switch low {
		case "", "auto":
			return "auto", ""
		case "none":
			return "none", ""
		case "required", "any":
			return "required", ""
		default:
			return "function", s
		}
	case map[string]any:
		typ := strings.ToLower(strings.TrimSpace(str(t["type"])))
		switch typ {
		case "none":
			return "none", ""
		case "required", "any":
			return "required", ""
		case "function", "tool":
			if fn, ok := t["function"].(map[string]any); ok && fn != nil {
				if name := strings.TrimSpace(str(fn["name"])); name != "" {
					return "function", name
				}
			}
			if name := strings.TrimSpace(str(t["name"])); name != "" {
				return "function", name
			}
			return "auto", ""
		default:
			return "auto", ""
		}
	default:
		return "auto", ""
	}
}

// resolveToolConfig 判断本次请求是否启用工具调用模式，返回工具列表、tool_choice 与目录签名。
func resolveToolConfig(payload map[string]any) (tools []toolSpec, mode string, forced string, sig string, active bool) {
	tools = extractToolSpecs(payload)
	mode, forced = parseToolChoice(payload["tool_choice"])
	if len(tools) == 0 || mode == "none" {
		return nil, mode, "", "", false
	}
	sig = toolSpecsSignature(tools)
	return tools, mode, forced, sig, true
}

// toolSpecsSignature 为工具目录生成稳定短哈希，用于在工具集变化时避免复用无工具旧会话。
func toolSpecsSignature(tools []toolSpec) string {
	if len(tools) == 0 {
		return ""
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	return shortHash("tools:" + strings.Join(names, ","))
}

// buildToolsSystemPrompt 生成首轮（新建会话时）注入的客户端工具定义与调用协议。
func buildToolsSystemPrompt(tools []toolSpec, mode, forced string) string {
	const maxCatalogRunes = 24000
	const compactDescRunes = 320

	var b strings.Builder
	b.WriteString("[外部工具调用协议]\n")
	b.WriteString("当前通过 API 连接到用户的本地客户端，客户端已为你提供下方列出的外部工具（包括文件读写、终端命令、检索等能力）。\n")
	b.WriteString("严格规则：\n")
	b.WriteString("1. 严禁调用豆包自身内置的云端沙箱、豆包本地设备连接或豆包技能文档；所有需要读取文件、执行命令或查询外部信息的操作，都必须通过下方客户端工具完成。\n")
	b.WriteString("2. 调用工具时，必须且只能使用如下 XML 标签包裹合法 JSON 对象（标签内不要加 Markdown 代码块围栏）：\n")
	b.WriteString("<tool_call>\n{\"name\": \"工具名\", \"arguments\": {\"参数名\": \"参数值\"}}\n</tool_call>\n")
	b.WriteString("3. 需要并行调用多个工具时，连续输出多个 <tool_call>...</tool_call> 块即可。\n")
	b.WriteString("4. 输出 <tool_call> 后必须立即停止生成，严禁自行编造工具返回结果；客户端执行后会通过 [工具返回 ...] 将真实结果发给你。\n")
	b.WriteString("5. 不需要调用工具时，直接输出自然语言回复正文，不要输出 <tool_call> 标签。\n")
	switch mode {
	case "required":
		b.WriteString("6. 本轮要求：必须至少调用一个可用工具。\n")
	case "function":
		if forced != "" {
			fmt.Fprintf(&b, "6. 本轮要求：必须调用名为 %q 的工具。\n", forced)
		}
	}
	b.WriteString("\n可用工具列表：\n")

	// 先估算总长度；若工具较多（例如编码 Agent 的 20+ 工具），适当压缩单条描述避免超长触发 502。
	totalEst := 0
	for _, t := range tools {
		totalEst += utf8.RuneCountInString(t.Name) + utf8.RuneCountInString(t.Description) + 200
	}
	compact := totalEst > maxCatalogRunes

	used := 0
	for _, t := range tools {
		desc := t.Description
		if compact && utf8.RuneCountInString(desc) > compactDescRunes {
			desc = clipHeadTail(desc, compactDescRunes)
		}
		entry := map[string]any{"name": t.Name}
		if desc != "" {
			entry["description"] = desc
		}
		if t.Parameters != nil {
			entry["parameters"] = t.Parameters
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		line := "- " + string(raw) + "\n"
		n := utf8.RuneCountInString(line)
		if used+n > maxCatalogRunes && used > 0 {
			// 超出预算时退化为仅输出工具名与简短描述，确保所有工具都可见。
			slim := map[string]any{"name": t.Name}
			if desc != "" {
				slim["description"] = clipHeadTail(desc, 120)
			}
			if sraw, serr := json.Marshal(slim); serr == nil {
				line = "- " + string(sraw) + "\n"
				n = utf8.RuneCountInString(line)
			}
		}
		b.WriteString(line)
		used += n
	}
	b.WriteString("[外部工具调用协议结束]\n\n")
	return b.String()
}

// buildToolsTurnTail 生成每轮末尾的简短执行提醒，避免豆包在多轮对话中忘记格式或误触内置沙箱。
func buildToolsTurnTail(mode, forced string) string {
	switch mode {
	case "required":
		return "\n\n[执行提示] 本轮必须调用客户端工具，请使用 <tool_call>{\"name\":\"...\",\"arguments\":{...}}</tool_call> 格式输出并立即停止，切勿使用豆包内置沙箱。"
	case "function":
		if forced != "" {
			return fmt.Sprintf("\n\n[执行提示] 本轮必须调用工具 %q，请使用 <tool_call>{\"name\":%q,\"arguments\":{...}}</tool_call> 格式输出并立即停止，切勿使用豆包内置沙箱。", forced, forced)
		}
	}
	return "\n\n[执行提示] 如需读写文件、执行命令或查询信息，请直接输出 <tool_call>{\"name\":\"...\",\"arguments\":{...}}</tool_call> 调用客户端工具并立即停止等待结果，切勿使用豆包内置沙箱。"
}

// formatAssistantToolCalls 把历史消息中的 assistant tool_calls 渲染成同一套 <tool_call> 文本。
func formatAssistantToolCalls(calls []chatToolCall) string {
	if len(calls) == 0 {
		return ""
	}
	var b strings.Builder
	for i, c := range calls {
		if i > 0 {
			b.WriteByte('\n')
		}
		argsRaw := strings.TrimSpace(c.Arguments)
		if argsRaw == "" {
			argsRaw = "{}"
		}
		var argsVal any
		if err := json.Unmarshal([]byte(argsRaw), &argsVal); err != nil {
			argsVal = argsRaw
		}
		obj := map[string]any{
			"name":      c.Name,
			"arguments": argsVal,
		}
		raw, err := json.Marshal(obj)
		if err != nil {
			continue
		}
		b.WriteString("<tool_call>\n")
		b.Write(raw)
		b.WriteString("\n</tool_call>")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// 流式 <tool_call> 解析器
// ---------------------------------------------------------------------------

type toolTagPair struct {
	open  string
	close string
}

var supportedToolTags = []toolTagPair{
	{open: "<tool_call>", close: "</tool_call>"},
	{open: "<mux_tool_call>", close: "</mux_tool_call>"},
}

// toolCallParser 以低延迟流式方式把模型输出拆分为普通正文与结构化 tool_calls。
// 任意分片边界（包括标签被切在两个 chunk 之间）都不会泄露原始标签。
type toolCallParser struct {
	buf          string
	inTag        bool
	curPair      toolTagPair
	emittedCalls int
}

// Feed 输入一段新的模型文本增量，返回可立即下发的纯文本和完整解析出的工具调用。
func (p *toolCallParser) Feed(delta string) (string, []parsedToolCall) {
	if delta == "" {
		return "", nil
	}
	p.buf += delta
	var plain strings.Builder
	var calls []parsedToolCall

	for len(p.buf) > 0 {
		if !p.inTag {
			idx, pair := findEarliestOpenTag(p.buf)
			if idx >= 0 {
				if idx > 0 {
					plain.WriteString(p.buf[:idx])
				}
				p.buf = p.buf[idx+len(pair.open):]
				p.inTag = true
				p.curPair = pair
				continue
			}
			// 保留末尾可能是不完整开标签的最长前缀，其余立即刷出。
			hold := trailingOpenTagPrefixLen(p.buf)
			if flush := len(p.buf) - hold; flush > 0 {
				plain.WriteString(p.buf[:flush])
				p.buf = p.buf[flush:]
			}
			break
		}

		// 已在标签内部：等待对应的闭标签。
		endIdx := strings.Index(p.buf, p.curPair.close)
		if endIdx < 0 {
			break
		}
		inner := p.buf[:endIdx]
		p.buf = p.buf[endIdx+len(p.curPair.close):]
		p.inTag = false

		if parsed := parseToolCallPayload(inner); len(parsed) > 0 {
			calls = append(calls, parsed...)
			p.emittedCalls += len(parsed)
		} else {
			// 解析失败时原样回退为正文，不吞掉模型输出。
			plain.WriteString(p.curPair.open)
			plain.WriteString(inner)
			plain.WriteString(p.curPair.close)
		}
	}

	return plain.String(), calls
}

// Flush 在流结束时刷出剩余缓冲内容（兼容模型漏写闭标签的情况）。
func (p *toolCallParser) Flush() (string, []parsedToolCall) {
	if p.buf == "" {
		if p.inTag {
			p.inTag = false
			return p.curPair.open, nil
		}
		return "", nil
	}
	rem := p.buf
	p.buf = ""
	if p.inTag {
		p.inTag = false
		if parsed := parseToolCallPayload(rem); len(parsed) > 0 {
			p.emittedCalls += len(parsed)
			return "", parsed
		}
		return p.curPair.open + rem, nil
	}
	// 如果已经输出过 tool_calls 且末尾只剩空白，直接丢弃避免多余空文本 chunk。
	if p.emittedCalls > 0 && strings.TrimSpace(rem) == "" {
		return "", nil
	}
	return rem, nil
}

func findEarliestOpenTag(s string) (int, toolTagPair) {
	bestIdx := -1
	var bestPair toolTagPair
	for _, pair := range supportedToolTags {
		if idx := strings.Index(s, pair.open); idx >= 0 {
			if bestIdx < 0 || idx < bestIdx {
				bestIdx = idx
				bestPair = pair
			}
		}
	}
	return bestIdx, bestPair
}

func trailingOpenTagPrefixLen(s string) int {
	maxHold := 0
	for _, pair := range supportedToolTags {
		limit := len(pair.open) - 1
		if limit > len(s) {
			limit = len(s)
		}
		for n := limit; n > maxHold; n-- {
			if strings.HasSuffix(s, pair.open[:n]) {
				maxHold = n
				break
			}
		}
	}
	return maxHold
}

// stripCodeFence 去掉标签内可能误加的 ```json ... ``` 围栏。
func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	} else {
		s = strings.TrimPrefix(s, "```")
	}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

// parseToolCallPayload 解析 <tool_call> 标签内的单个 JSON 对象或 JSON 对象数组。
func parseToolCallPayload(raw string) []parsedToolCall {
	cleaned := stripCodeFence(raw)
	if cleaned == "" {
		return nil
	}
	// 1. 单个对象 {"name": "...", "arguments": {...}}
	var single map[string]any
	if err := json.Unmarshal([]byte(cleaned), &single); err == nil && single != nil {
		if c, ok := mapToParsedToolCall(single); ok {
			return []parsedToolCall{c}
		}
		return nil
	}
	// 2. 对象数组 [{"name": "...", "arguments": {...}}, ...]
	var list []map[string]any
	if err := json.Unmarshal([]byte(cleaned), &list); err == nil && len(list) > 0 {
		out := make([]parsedToolCall, 0, len(list))
		for _, m := range list {
			if c, ok := mapToParsedToolCall(m); ok {
				out = append(out, c)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func mapToParsedToolCall(m map[string]any) (parsedToolCall, bool) {
	if m == nil {
		return parsedToolCall{}, false
	}
	// 兼容 {"name": "...", "arguments": ...} 以及 {"function": {"name": "...", "arguments": ...}}。
	target := m
	if fn, ok := m["function"].(map[string]any); ok && fn != nil && strings.TrimSpace(str(m["name"])) == "" {
		target = fn
	}
	name := strings.TrimSpace(str(target["name"]))
	if name == "" {
		return parsedToolCall{}, false
	}
	argsVal, hasArgs := target["arguments"]
	if !hasArgs || argsVal == nil {
		// 兼容部分模型输出 "parameters" 键名。
		if pv, ok := target["parameters"]; ok && pv != nil {
			argsVal = pv
		}
	}
	argsStr := "{}"
	switch v := argsVal.(type) {
	case nil:
		argsStr = "{}"
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			argsStr = trimmed
		}
	default:
		if b, err := json.Marshal(v); err == nil {
			argsStr = string(b)
		}
	}
	return parsedToolCall{Name: name, Arguments: argsStr}, true
}

func newToolCallID() string {
	return "call_" + strings.ReplaceAll(uuid(), "-", "")
}
