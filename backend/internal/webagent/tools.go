package webagent

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Wants 表示客户端在请求里宣告了哪些本地 web 工具。
type Wants struct {
	Search bool
	Fetch  bool
}

// Source 是引用列表里的一条来源。
type Source struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// InternalCall 是模型发起的一次网关代跑的 web 工具调用。
type InternalCall struct {
	Name      string
	Arguments string
}

// IsInternalTool 报告 name 是否是网关自己执行的 web 工具。
func IsInternalTool(name string) bool {
	return name == SearchToolName || name == FetchToolName
}

// ClientWantsWeb 检查请求声明的工具清单里是否包含 web_search / web_fetch。
// tools 是 Responses 原始 tools 与 additional_tools 合并后的清单。
func ClientWantsWeb(tools []any) Wants {
	var w Wants
	var walk func(items []any)
	walk = func(items []any) {
		for _, raw := range items {
			t, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.TrimSpace(asString(t["type"]))
			name := strings.TrimSpace(asString(t["name"]))
			if fn, ok := t["function"].(map[string]any); ok {
				if name == "" {
					name = asString(fn["name"])
				}
			}
			if typ == SearchToolName || name == SearchToolName || strings.HasPrefix(typ, "web_search") || strings.HasPrefix(typ, "web_search_preview") {
				w.Search = true
			}
			if typ == FetchToolName || name == FetchToolName {
				w.Fetch = true
			}
			if nested, ok := t["tools"].([]any); ok {
				walk(nested)
			}
		}
	}
	walk(tools)
	return w
}

// Any 报告是否至少宣告了一个 web 工具。
func (w Wants) Any() bool { return w.Search || w.Fetch }

func functionTool(name, description string, parameters map[string]any) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": description,
			"parameters":  parameters,
		},
	}
}

func webSearchToolDef() map[string]any {
	return functionTool(SearchToolName,
		"Search the live web for current information. Returns numbered results with title, URL and snippet. Cite the URLs you used.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "The search query. Use a few precise keywords.",
				},
				"numResults": map[string]any{
					"type":        "integer",
					"description": "How many results to return (1-10, default 5).",
				},
			},
			"required":             []any{"query"},
			"additionalProperties": false,
		})
}

func webFetchToolDef() map[string]any {
	return functionTool(FetchToolName,
		"Fetch a public web page and return its readable text. Use startIndex to continue when the result says it was truncated.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{
					"type":        "string",
					"description": "The absolute http:// or https:// URL to read.",
				},
				"startIndex": map[string]any{
					"type":        "integer",
					"description": "Character offset to continue reading from (default 0).",
				},
			},
			"required":             []any{"url"},
			"additionalProperties": false,
		})
}

func chatToolName(raw any) string {
	t, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	if fn, ok := t["function"].(map[string]any); ok {
		if name := asString(fn["name"]); name != "" {
			return name
		}
	}
	return asString(t["name"])
}

// InstallToolDefs 把客户端宣告的 web_search / web_fetch 工具替换为网关自己的
// function 定义。客户端自己的其他工具原样保留。
func InstallToolDefs(chatTools []any, wants Wants) []any {
	out := make([]any, 0, len(chatTools)+2)
	for _, raw := range chatTools {
		name := chatToolName(raw)
		if IsInternalTool(name) {
			continue
		}
		if t, ok := raw.(map[string]any); ok {
			if typ := asString(t["type"]); typ == SearchToolName || strings.HasPrefix(typ, "web_search") {
				continue
			}
		}
		out = append(out, raw)
	}
	if wants.Search {
		out = append(out, webSearchToolDef())
	}
	if wants.Fetch {
		out = append(out, webFetchToolDef())
	}
	return out
}

// RemoveInternalTools 从 chat tools 列表里去掉网关的 web 工具（轮数用尽时）。
func RemoveInternalTools(chatTools []any) []any {
	out := make([]any, 0, len(chatTools))
	for _, raw := range chatTools {
		if IsInternalTool(chatToolName(raw)) {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// InternalCallsFromChat 从一次 chat completion 响应里挑出网关需要代跑的
// web_search / web_fetch tool_calls；客户端自己的工具调用不在此列。
func InternalCallsFromChat(chat map[string]any) []InternalCall {
	msg := ChoiceMessage(chat)
	if msg == nil {
		return nil
	}
	rawCalls, _ := msg["tool_calls"].([]any)
	var out []InternalCall
	for _, raw := range rawCalls {
		tc, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		fn, _ := tc["function"].(map[string]any)
		if fn == nil {
			continue
		}
		name := asString(fn["name"])
		if !IsInternalTool(name) {
			continue
		}
		args := asString(fn["arguments"])
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		out = append(out, InternalCall{Name: name, Arguments: args})
	}
	return out
}

// ChoiceMessage 返回 choices[0].message。
func ChoiceMessage(chat map[string]any) map[string]any {
	choices, _ := chat["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	first, _ := choices[0].(map[string]any)
	if first == nil {
		return nil
	}
	msg, _ := first["message"].(map[string]any)
	return msg
}

// ChoiceFinishReason 返回 choices[0].finish_reason。
func ChoiceFinishReason(chat map[string]any) string {
	choices, _ := chat["choices"].([]any)
	if len(choices) == 0 {
		return ""
	}
	first, _ := choices[0].(map[string]any)
	if first == nil {
		return ""
	}
	return asString(first["finish_reason"])
}

// parseArgs 解析工具调用 arguments JSON；无效输入视为空对象。
func parseArgs(raw string) map[string]any {
	out := map[string]any{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]any{}
	}
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// queryArgs 接受 query / queries / q；列表以 " or " 连接（与 Python 一致）。
func queryArgs(args map[string]any) string {
	for _, key := range []string{"query", "queries", "q"} {
		v, ok := args[key]
		if !ok || v == nil {
			continue
		}
		switch value := v.(type) {
		case string:
			if s := strings.TrimSpace(value); s != "" {
				return s
			}
		case []any:
			var parts []string
			for _, item := range value {
				if s := strings.TrimSpace(asString(item)); s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " or ")
			}
		}
	}
	return ""
}

// urlArg 接受 url / urls，返回第一个非空值。
func urlArg(args map[string]any) string {
	for _, key := range []string{"url", "urls"} {
		v, ok := args[key]
		if !ok || v == nil {
			continue
		}
		switch value := v.(type) {
		case string:
			if s := strings.TrimSpace(value); s != "" {
				return s
			}
		case []any:
			for _, item := range value {
				if s := strings.TrimSpace(asString(item)); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func intArg(args map[string]any, keys ...string) int {
	for _, key := range keys {
		v, ok := args[key]
		if !ok || v == nil {
			continue
		}
		switch value := v.(type) {
		case float64:
			return int(value)
		case int:
			return value
		case json.Number:
			if n, err := value.Int64(); err == nil {
				return int(n)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
				return n
			}
		}
	}
	return 0
}

func asString(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case json.Number:
		return value.String()
	case float64:
		if value == float64(int64(value)) {
			return strconv.FormatInt(int64(value), 10)
		}
		return strconv.FormatFloat(value, 'f', -1, 64)
	case bool:
		if value {
			return "true"
		}
		return "false"
	}
	return ""
}

var sourcesLineRE = regexp.MustCompile(`(?m)^\d+\.\s*(.+?)\s*\n\s*(https?://\S+)\s*$`)

// SourcesFromResult 从 web_search 的编号结果文本中抽取来源（与 Python 的
// sources_from_result 使用同一正则）。
func SourcesFromResult(result string) []Source {
	matches := sourcesLineRE.FindAllStringSubmatch(result, -1)
	out := make([]Source, 0, len(matches))
	seen := map[string]bool{}
	for _, m := range matches {
		url := strings.TrimSpace(m[2])
		if url == "" || seen[url] {
			continue
		}
		seen[url] = true
		title := strings.TrimSpace(m[1])
		if title == "" {
			title = url
		}
		out = append(out, Source{Title: title, URL: url})
	}
	return out
}

// QueryFromCall 返回一次 web_search 调用的查询串（供网关生成 action 元数据）。
func QueryFromCall(c InternalCall) string {
	return queryArgs(parseArgs(c.Arguments))
}

// URLFromCall 返回一次 web_fetch 调用的 URL（供网关生成 action 元数据）。
func URLFromCall(c InternalCall) string {
	return urlArg(parseArgs(c.Arguments))
}
