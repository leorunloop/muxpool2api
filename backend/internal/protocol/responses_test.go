package protocol

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

func rtJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func rtMessages(t *testing.T, chat map[string]any) []map[string]any {
	t.Helper()
	msgs, ok := chat["messages"].([]map[string]any)
	if !ok {
		t.Fatalf("messages 类型错误: %T", chat["messages"])
	}
	return msgs
}

func rtToolNames(tools []any) []string {
	names := make([]string, 0, len(tools))
	for _, raw := range tools {
		if m, ok := raw.(map[string]any); ok {
			names = append(names, asStringValue(m["name"]))
		}
	}
	return names
}

type rtEvent struct {
	Name string
	Data map[string]any
}

func rtDecodeEvents(t *testing.T, events []SSEEvent) []rtEvent {
	t.Helper()
	out := make([]rtEvent, 0, len(events))
	for i, ev := range events {
		var data map[string]any
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatalf("事件 %d 非法 JSON: %v (%s)", i, err, string(ev.Data))
		}
		typ := asStringValue(data["type"])
		if ev.Event != typ {
			t.Fatalf("事件 %d Event=%q 与 data.type=%q 不一致", i, ev.Event, typ)
		}
		if seq := intFromAny(data["sequence_number"], -1); seq != i+1 {
			t.Fatalf("事件 %d sequence_number=%d，期望 %d", i, seq, i+1)
		}
		out = append(out, rtEvent{Name: typ, Data: data})
	}
	return out
}

func rtEventNames(events []rtEvent) []string {
	names := make([]string, 0, len(events))
	for _, ev := range events {
		names = append(names, ev.Name)
	}
	return names
}

func rtFeedFrames(t *testing.T, st *ResponsesStreamState, frames []string) []SSEEvent {
	t.Helper()
	all := []SSEEvent{}
	for _, frame := range frames {
		evs, err := StreamResponsesEvents([]byte(frame), st)
		if err != nil {
			t.Fatalf("喂入帧 %q 返回错误: %v", frame, err)
		}
		all = append(all, evs...)
	}
	return all
}

func rtAssertNames(t *testing.T, got []rtEvent, want []string) {
	t.Helper()
	gotNames := rtEventNames(got)
	if len(gotNames) != len(want) {
		t.Fatalf("事件序列长度=%d，期望 %d\n got=%v\nwant=%v", len(gotNames), len(want), gotNames, want)
	}
	for i := range want {
		if gotNames[i] != want[i] {
			t.Fatalf("事件 %d=%q，期望 %q\n got=%v\nwant=%v", i, gotNames[i], want[i], gotNames, want)
		}
	}
}

// ---------------------------------------------------------------------------
// 请求方向：Responses -> Chat
// ---------------------------------------------------------------------------

func TestResponsesToChatStringInput(t *testing.T) {
	req := map[string]any{
		"model":        "muxpool2api-test",
		"instructions": "be brief",
		"input":        "hello",
		"stream":       true,
		"store":        false,
		"metadata":     map[string]any{"k": "v"},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	if chat["model"] != "muxpool2api-test" {
		t.Fatalf("model=%v", chat["model"])
	}
	msgs := rtMessages(t, chat)
	if len(msgs) != 2 {
		t.Fatalf("messages 应含 system+user，实际 %#v", msgs)
	}
	if msgs[0]["role"] != "system" || msgs[0]["content"] != "be brief" {
		t.Fatalf("instructions 映射错误: %#v", msgs[0])
	}
	if msgs[1]["role"] != "user" || msgs[1]["content"] != "hello" {
		t.Fatalf("input 映射错误: %#v", msgs[1])
	}
	for _, dropped := range []string{"stream", "store", "metadata", "input", "instructions"} {
		if _, ok := chat[dropped]; ok {
			t.Fatalf("字段 %s 不应透传到 chat", dropped)
		}
	}
}

func TestResponsesToChatMessageArray(t *testing.T) {
	var content []any
	err := json.Unmarshal([]byte(`[
		{"type":"input_text","text":"first line"},
		{"type":"input_text","text":"second line"}
	]`), &content)
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{
		"model": "m",
		"input": []any{
			map[string]any{"type": "message", "role": "developer", "content": "dev rule"},
			map[string]any{"type": "message", "role": "user", "content": content},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "earlier"}}},
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "more"}}},
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	msgs := rtMessages(t, chat)
	if len(msgs) != 3 {
		t.Fatalf("应合并相邻 assistant 消息，实际 %#v", msgs)
	}
	if msgs[0]["role"] != "system" || msgs[0]["content"] != "dev rule" {
		t.Fatalf("developer 应转 system: %#v", msgs[0])
	}
	if msgs[1]["role"] != "user" || msgs[1]["content"] != "first line\nsecond line" {
		t.Fatalf("input_text 扁平化错误: %#v", msgs[1])
	}
	if msgs[2]["role"] != "assistant" || msgs[2]["content"] != "earlier\nmore" {
		t.Fatalf("assistant 合并错误: %#v", msgs[2])
	}
}

func TestResponsesToChatFunctionCallHistory(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "weather?"},
			map[string]any{"type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": "need tool"}}},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": `{"q":"x"}`},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "sunny"},
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	msgs := rtMessages(t, chat)
	if len(msgs) != 3 {
		t.Fatalf("messages 数=%d: %#v", len(msgs), msgs)
	}
	asst := msgs[1]
	if asst["role"] != "assistant" || asst["reasoning_content"] != "need tool" {
		t.Fatalf("assistant reasoning 回填错误: %#v", asst)
	}
	calls, ok := asst["tool_calls"].([]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("tool_calls 缺失: %#v", asst)
	}
	tc := calls[0].(map[string]any)
	if tc["id"] != "call_1" || tc["type"] != "function" {
		t.Fatalf("tool_call id/type 错误: %#v", tc)
	}
	fn := tc["function"].(map[string]any)
	if fn["name"] != "lookup" || fn["arguments"] != `{"q":"x"}` {
		t.Fatalf("function 映射错误: %#v", fn)
	}
	toolMsg := msgs[2]
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_1" || toolMsg["content"] != "sunny" {
		t.Fatalf("tool 输出消息错误: %#v", toolMsg)
	}
}

func TestResponsesToChatCustomToolCallHistory(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": []any{
			map[string]any{"type": "custom_tool_call", "call_id": "call_c", "name": "apply_patch", "input": "*** Begin Patch"},
			map[string]any{"type": "custom_tool_call_output", "call_id": "call_c", "output": "done"},
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	msgs := rtMessages(t, chat)
	if len(msgs) != 2 {
		t.Fatalf("messages=%#v", msgs)
	}
	tc := msgs[0]["tool_calls"].([]any)[0].(map[string]any)
	fn := tc["function"].(map[string]any)
	if fn["name"] != "apply_patch" {
		t.Fatalf("name=%v", fn["name"])
	}
	if fn["arguments"] != `{"input":"*** Begin Patch"}` {
		t.Fatalf("custom input 包装错误: %v", fn["arguments"])
	}
	if msgs[1]["role"] != "tool" || msgs[1]["tool_call_id"] != "call_c" || msgs[1]["content"] != "done" {
		t.Fatalf("custom tool 输出错误: %#v", msgs[1])
	}
}

func TestResponsesToChatCustomToolDowngrade(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": "hi",
		"tools": []any{
			map[string]any{
				"type":        "custom",
				"name":        "apply_patch",
				"description": "patch files",
				"format":      map[string]any{"type": "grammar", "definition": "start: /.*/"},
			},
			map[string]any{
				"type":        "function",
				"name":        "lookup",
				"description": "look up",
				"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	tools := chat["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools=%#v", tools)
	}
	converted := tools[0].(map[string]any)
	if converted["type"] != "function" || converted["name"] != "apply_patch" {
		t.Fatalf("custom 降级类型错误: %#v", converted)
	}
	desc := asStringValue(converted["description"])
	if !strings.Contains(desc, "patch files") || !strings.Contains(desc, "freeform tool") || !strings.Contains(desc, "Grammar:") {
		t.Fatalf("描述未附 freeform 提示/语法: %q", desc)
	}
	params := converted["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("schema type=%v", params["type"])
	}
	props := params["properties"].(map[string]any)
	inputSchema, ok := props["input"].(map[string]any)
	if !ok || inputSchema["type"] != "string" {
		t.Fatalf("input 参数 schema 错误: %#v", props)
	}
	reqd := params["required"].([]any)
	if len(reqd) != 1 || reqd[0] != "input" {
		t.Fatalf("required=%#v", reqd)
	}
	if tools[1].(map[string]any)["type"] != "function" {
		t.Fatalf("普通 function 应原样透传: %#v", tools[1])
	}
}

func TestResponsesToChatOutputLimitAndReasoning(t *testing.T) {
	req := map[string]any{
		"model":             "m",
		"input":             "hi",
		"max_output_tokens": 321,
		"temperature":       0.3,
		"top_p":             0.9,
		"reasoning":         map[string]any{"effort": "high"},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	if chat["max_tokens"] != 321 {
		t.Fatalf("max_tokens=%v", chat["max_tokens"])
	}
	if _, exists := chat["max_output_tokens"]; exists {
		t.Fatal("max_output_tokens 不应保留")
	}
	if chat["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort=%v", chat["reasoning_effort"])
	}
	if chat["temperature"] != 0.3 || chat["top_p"] != 0.9 {
		t.Fatalf("采样参数未透传: %#v", chat)
	}
	if _, exists := chat["reasoning"]; exists {
		t.Fatal("reasoning 对象不应透传")
	}

	req2 := map[string]any{"model": "m", "input": "hi", "reasoning_effort": "low"}
	chat2, err := ResponsesToChat(req2)
	if err != nil {
		t.Fatal(err)
	}
	if chat2["reasoning_effort"] != "low" {
		t.Fatalf("reasoning_effort 顶层回退=%v", chat2["reasoning_effort"])
	}
}

func TestResponsesToChatTextFormat(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": "hi",
		"text": map[string]any{
			"format": map[string]any{
				"type":        "json_schema",
				"name":        "answer",
				"description": "structured",
				"schema":      map[string]any{"type": "object"},
				"strict":      true,
			},
			"verbosity": "high",
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	rf, ok := chat["response_format"].(map[string]any)
	if !ok || rf["type"] != "json_schema" {
		t.Fatalf("response_format=%#v", chat["response_format"])
	}
	js := rf["json_schema"].(map[string]any)
	if js["name"] != "answer" || js["strict"] != true || js["description"] != "structured" {
		t.Fatalf("json_schema 字段错误: %#v", js)
	}
	if _, exists := js["type"]; exists {
		t.Fatalf("json_schema 内不应带 type: %#v", js)
	}
	if _, exists := chat["text"]; exists {
		t.Fatal("text 对象不应透传")
	}

	chat2, err := ResponsesToChat(map[string]any{
		"model": "m", "input": "hi",
		"text": map[string]any{"format": map[string]any{"type": "json_object"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rf2 := chat2["response_format"].(map[string]any)
	if rf2["type"] != "json_object" {
		t.Fatalf("json_object 映射错误: %#v", rf2)
	}
}

func TestResponsesToChatNamespaceExpansion(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": "hi",
		"tools": []any{
			map[string]any{
				"type": "namespace",
				"name": "mcp",
				"tools": []any{
					map[string]any{"type": "function", "name": "search", "description": "web", "parameters": map[string]any{"type": "object"}},
					map[string]any{
						"type": "namespace",
						"name": "inner",
						"children": []any{
							map[string]any{"type": "function", "name": "deep", "parameters": map[string]any{"type": "object"}},
						},
					},
				},
			},
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	tools := chat["tools"].([]any)
	names := rtToolNames(tools)
	if len(names) != 2 || names[0] != "search" || names[1] != "deep" {
		t.Fatalf("展开工具名=%v", names)
	}
	if tools[0].(map[string]any)["type"] != "function" {
		t.Fatalf("展开项应为 function: %#v", tools[0])
	}
	nsMap := chat["_namespace_map"].(map[string]string)
	if nsMap["search"] != "mcp" || nsMap["deep"] != "mcp__inner" {
		t.Fatalf("namespace 映射=%#v", nsMap)
	}
	if nsMap["mcp__search"] != "" {
		t.Fatalf("不应存在拼接后的 key: %#v", nsMap)
	}
	bare, ns := ResolveNamespacedName("search", nsMap)
	if bare != "search" || ns != "mcp" {
		t.Fatalf("resolve search=(%q,%q)", bare, ns)
	}
	bare, ns = ResolveNamespacedName("mcp::deep", nsMap)
	if bare != "deep" || ns != "mcp__inner" {
		t.Fatalf("resolve mcp::deep=(%q,%q)", bare, ns)
	}
	bare, ns = ResolveNamespacedName("mcp__inner__deep", nsMap)
	if bare != "deep" || ns != "mcp__inner" {
		t.Fatalf("resolve mcp__inner__deep=(%q,%q)", bare, ns)
	}
}

func TestResponsesToChatToolChoiceNamespace(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": "hi",
		"tools": []any{
			map[string]any{
				"type":  "namespace",
				"name":  "mcp",
				"tools": []any{map[string]any{"type": "function", "name": "search"}},
			},
		},
		"tool_choice":         map[string]any{"type": "function", "function": map[string]any{"name": "mcp__search"}},
		"parallel_tool_calls": false,
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	tc := chat["tool_choice"].(map[string]any)
	fn := tc["function"].(map[string]any)
	if fn["name"] != "search" {
		t.Fatalf("tool_choice 名称未还原: %#v", tc)
	}
	if chat["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls=%v", chat["parallel_tool_calls"])
	}
}

func TestResponsesToChatAdditionalTools(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "hi"},
			map[string]any{"type": "additional_tools", "tools": []any{
				map[string]any{"type": "function", "name": "extra", "parameters": map[string]any{"type": "object"}},
			}},
		},
		"tools": []any{
			map[string]any{"type": "function", "name": "base", "parameters": map[string]any{"type": "object"}},
		},
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	names := rtToolNames(chat["tools"].([]any))
	if len(names) != 2 || names[0] != "base" || names[1] != "extra" {
		t.Fatalf("additional_tools 未合并: %v", names)
	}
	msgs := rtMessages(t, chat)
	if len(msgs) != 1 || msgs[0]["content"] != "hi" {
		t.Fatalf("additional_tools 不应生成 message: %#v", msgs)
	}
}

func TestResponsesToChatCompactionTrigger(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": []any{map[string]any{"type": "compaction_trigger"}},
		"tools": []any{map[string]any{"type": "function", "name": "lookup"}},
	}
	if !HasCompactionTrigger(req) || !IsCompactionRequest(req) {
		t.Fatal("应识别 compaction_trigger 请求")
	}
	chat, err := ResponsesToChat(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := chat["tools"]; exists {
		t.Fatalf("compaction 回合不应携带 tools: %#v", chat["tools"])
	}
	msgs := rtMessages(t, chat)
	if len(msgs) != 1 || msgs[0]["role"] != "user" || !strings.Contains(asStringValue(msgs[0]["content"]), "CONTEXT CHECKPOINT COMPACTION") {
		t.Fatalf("compaction 提示词未追加: %#v", msgs)
	}
	if !IsCompactionRequest(map[string]any{"input": "please CONTEXT CHECKPOINT COMPACTION"}) {
		t.Fatal("旧版摘要提示词应识别为 compaction")
	}
	if IsCompactionRequest(map[string]any{"input": "normal"}) {
		t.Fatal("普通输入不应识别为 compaction")
	}
}

// ---------------------------------------------------------------------------
// compaction 编解码
// ---------------------------------------------------------------------------

func TestCompactionPathAndSummaryCodec(t *testing.T) {
	for _, path := range []string{"/v1/responses/compact", "/responses/compact/", "/v1/responses/compact?x=1"} {
		if !IsResponsesCompactPath(path) {
			t.Fatalf("%q 应识别为 compact 路径", path)
		}
	}
	for _, path := range []string{"/v1/responses", "/v1/responses/compact_extra", "/v1/compact"} {
		if IsResponsesCompactPath(path) {
			t.Fatalf("%q 不应识别为 compact 路径", path)
		}
	}
	summary := "进展: 完成转换\n下一步: 测试"
	enc := EncodeCompactionSummary(summary)
	if strings.Contains(enc, summary) {
		t.Fatal("encrypted_content 应是不透明 base64")
	}
	if got := DecodeCompactionSummary(enc); got != summary {
		t.Fatalf("roundtrip=%q", got)
	}
	raw, err := decodeBase64Loose(enc)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("解码后应为 JSON: %v", err)
	}
	if payload["v"] != float64(1) || payload["summary"] != summary {
		t.Fatalf("payload=%#v", payload)
	}
	if got := DecodeCompactionSummary(" plain text summary "); got != "plain text summary" {
		t.Fatalf("非 base64 应原样返回: %q", got)
	}
}

func decodeBase64Loose(s string) ([]byte, error) {
	// 测试只编码 v1 JSON；借助标准库解码并避免依赖被测函数。
	enc := s
	for len(enc)%4 != 0 {
		enc += "="
	}
	return base64.StdEncoding.DecodeString(enc)
}

func TestCompactResponsesRequestWithholdsToolsPrompt(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"input": "hello",
		"tools": []any{map[string]any{"type": "function", "name": "lookup"}},
	}
	chat := CompactResponsesRequest(req)
	if _, exists := chat["tools"]; exists {
		t.Fatalf("compact 不应带 tools: %#v", chat)
	}
	if _, exists := chat["tool_choice"]; exists {
		t.Fatal("compact 不应带 tool_choice")
	}
	msgs := rtMessages(t, chat)
	last := msgs[len(msgs)-1]
	if last["role"] != "user" || !strings.Contains(asStringValue(last["content"]), "CONTEXT CHECKPOINT COMPACTION") {
		t.Fatalf("compact 请求缺少摘要提示词: %#v", msgs)
	}
}

func TestResponsesCompactionResponse(t *testing.T) {
	chat := map[string]any{
		"model": "m-up",
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "  the summary  "},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 10.0, "completion_tokens": 4.0, "total_tokens": 14.0},
	}
	obj, err := ResponsesCompactionResponse(chat, map[string]any{"model": "m-req"})
	if err != nil {
		t.Fatal(err)
	}
	if obj["object"] != "response" || obj["status"] != "completed" || obj["model"] != "m-req" {
		t.Fatalf("压缩响应头字段错误: %#v", obj)
	}
	output := obj["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output 数=%d", len(output))
	}
	item := output[0].(map[string]any)
	if item["type"] != "compaction" || !strings.HasPrefix(asStringValue(item["id"]), "cmp_") {
		t.Fatalf("compaction item 错误: %#v", item)
	}
	if DecodeCompactionSummary(asStringValue(item["encrypted_content"])) != "the summary" {
		t.Fatalf("摘要内容错误: %q", DecodeCompactionSummary(asStringValue(item["encrypted_content"])))
	}
	usage := obj["usage"].(map[string]any)
	if usage["input_tokens"] != 10.0 || usage["output_tokens"] != 4.0 || usage["total_tokens"] != 14.0 {
		t.Fatalf("usage 映射错误: %#v", usage)
	}
	if _, err := ResponsesCompactionResponse(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "  "}}}}, nil); err == nil {
		t.Fatal("空摘要应返回错误")
	}
}

// ---------------------------------------------------------------------------
// 响应方向：Chat -> Responses
// ---------------------------------------------------------------------------

func TestChatToResponseTextAndUsage(t *testing.T) {
	chat := map[string]any{
		"model": "m-up",
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "Hello world"},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{
			"prompt_tokens":             10,
			"completion_tokens":         5,
			"total_tokens":              15,
			"prompt_tokens_details":     map[string]any{"cached_tokens": 3},
			"completion_tokens_details": map[string]any{"reasoning_tokens": 2},
		},
	}
	resp := ChatToResponse(chat, map[string]any{"model": "m-req", "tool_choice": "required", "parallel_tool_calls": false})
	if resp["id"] == "" || !strings.HasPrefix(asStringValue(resp["id"]), "resp_") {
		t.Fatalf("id=%v", resp["id"])
	}
	if resp["object"] != "response" || resp["status"] != "completed" || resp["model"] != "m-req" {
		t.Fatalf("头字段错误: %#v", resp)
	}
	if resp["output_text"] != "Hello world" {
		t.Fatalf("output_text=%v", resp["output_text"])
	}
	output := resp["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output=%#v", output)
	}
	msg := output[0].(map[string]any)
	if msg["type"] != "message" || msg["role"] != "assistant" || msg["status"] != "completed" {
		t.Fatalf("message item 错误: %#v", msg)
	}
	content := msg["content"].([]any)
	part := content[0].(map[string]any)
	if part["type"] != "output_text" || part["text"] != "Hello world" {
		t.Fatalf("content part 错误: %#v", part)
	}
	usage := resp["usage"].(map[string]any)
	if usage["input_tokens"] != 10 || usage["output_tokens"] != 5 || usage["total_tokens"] != 15 {
		t.Fatalf("usage=%#v", usage)
	}
	inDetails := usage["input_tokens_details"].(map[string]any)
	outDetails := usage["output_tokens_details"].(map[string]any)
	if inDetails["cached_tokens"] != 3 || outDetails["reasoning_tokens"] != 2 {
		t.Fatalf("usage details=%#v %#v", inDetails, outDetails)
	}
	if resp["tool_choice"] != "required" || resp["parallel_tool_calls"] != false {
		t.Fatalf("请求元信息未回显: %#v", resp)
	}
	for _, key := range []string{"prompt_tokens", "completion_tokens", "choices"} {
		if _, exists := resp[key]; exists {
			t.Fatalf("chat 字段 %s 不应出现在 response 中", key)
		}
	}
}

func TestChatToResponseToolCalls(t *testing.T) {
	chat := map[string]any{
		"model": "m",
		"choices": []any{map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"q":"x"}`}},
					map[string]any{"id": "", "type": "function", "function": map[string]any{"name": "missing_args"}},
				},
			},
			"finish_reason": "tool_calls",
		}},
	}
	resp := ChatToResponse(chat, map[string]any{"model": "m"})
	output := resp["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("output 应为 2 个 function_call（无空 message）: %#v", output)
	}
	first := output[0].(map[string]any)
	if first["type"] != "function_call" || first["call_id"] != "call_1" || first["name"] != "lookup" || first["arguments"] != `{"q":"x"}` {
		t.Fatalf("function_call 映射错误: %#v", first)
	}
	if !strings.HasPrefix(asStringValue(first["id"]), "fc_") {
		t.Fatalf("fc item id=%v", first["id"])
	}
	second := output[1].(map[string]any)
	if !strings.HasPrefix(asStringValue(second["call_id"]), "call_") || second["arguments"] != "{}" {
		t.Fatalf("缺省 call_id/arguments 处理错误: %#v", second)
	}
	if _, exists := resp["usage"]; exists {
		t.Fatal("上游无 usage 时不应造 usage")
	}
}

func TestChatToResponseCustomAndNamespaceCalls(t *testing.T) {
	req := map[string]any{
		"model": "m",
		"tools": []any{
			map[string]any{"type": "custom", "name": "apply_patch"},
			map[string]any{
				"type": "namespace", "name": "mcp",
				"tools": []any{map[string]any{"type": "function", "name": "search"}},
			},
		},
	}
	chat := map[string]any{
		"choices": []any{map[string]any{
			"message": map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{"id": "call_c", "type": "function", "function": map[string]any{"name": "apply_patch", "arguments": `{"input":"*** Begin Patch\n+hi"}`}},
					map[string]any{"id": "call_s", "type": "function", "function": map[string]any{"name": "search", "arguments": `{"q":"go"}`}},
				},
			},
			"finish_reason": "tool_calls",
		}},
	}
	resp := ChatToResponse(chat, req)
	output := resp["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("output=%#v", output)
	}
	custom := output[0].(map[string]any)
	if custom["type"] != "custom_tool_call" || custom["name"] != "apply_patch" || custom["input"] != "*** Begin Patch\n+hi" {
		t.Fatalf("custom_tool_call 还原错误: %#v", custom)
	}
	if !strings.HasPrefix(asStringValue(custom["id"]), "ctc_") {
		t.Fatalf("custom item id=%v", custom["id"])
	}
	search := output[1].(map[string]any)
	if search["type"] != "function_call" || search["name"] != "search" || search["namespace"] != "mcp" {
		t.Fatalf("namespace 回填错误: %#v", search)
	}
	tools := resp["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["type"] != "custom" {
		t.Fatalf("response.tools 应回显原始请求 tools: %#v", tools)
	}
}

func TestChatToResponseReasoningAndLength(t *testing.T) {
	chat := map[string]any{
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "partial", "reasoning_content": "thinking"},
			"finish_reason": "length",
		}},
	}
	resp := ChatToResponse(chat, map[string]any{"model": "m"})
	if resp["status"] != "incomplete" {
		t.Fatalf("status=%v", resp["status"])
	}
	details := resp["incomplete_details"].(map[string]any)
	if details["reason"] != "max_output_tokens" {
		t.Fatalf("incomplete_details=%#v", details)
	}
	output := resp["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("应含 reasoning+message: %#v", output)
	}
	reasoning := output[0].(map[string]any)
	if reasoning["type"] != "reasoning" || reasoning["status"] != "completed" {
		t.Fatalf("reasoning item=%#v", reasoning)
	}
	summary := reasoning["summary"].([]any)[0].(map[string]any)
	if summary["type"] != "summary_text" || summary["text"] != "thinking" {
		t.Fatalf("reasoning summary=%#v", summary)
	}
	if output[1].(map[string]any)["type"] != "message" {
		t.Fatalf("output[1]=%#v", output[1])
	}
}

func TestChatToResponseDSMLFallback(t *testing.T) {
	dsml := "before <|DSML|calls><|DSML|invoke name=\"lookup\"><|DSML|parameter name=\"q\">golang</|DSML|parameter></|DSML|invoke></|DSML|calls> after"
	chat := map[string]any{
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": dsml},
			"finish_reason": "stop",
		}},
	}
	resp := ChatToResponse(chat, map[string]any{"model": "m"})
	output := resp["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("应产生 function_call + clean message: %#v", output)
	}
	call := output[0].(map[string]any)
	if call["type"] != "function_call" || call["name"] != "lookup" {
		t.Fatalf("DSML 回退调用错误: %#v", call)
	}
	if !strings.Contains(asStringValue(call["arguments"]), "golang") {
		t.Fatalf("DSML arguments=%v", call["arguments"])
	}
	text := asStringValue(resp["output_text"])
	if strings.Contains(text, "DSML") || !strings.Contains(text, "before") || !strings.Contains(text, "after") {
		t.Fatalf("DSML 清理后文本错误: %q", text)
	}
	msg := output[1].(map[string]any)
	part := msg["content"].([]any)[0].(map[string]any)
	if part["text"] != text {
		t.Fatalf("message 文本与 output_text 不一致: %v vs %v", part["text"], text)
	}
}

func TestChatToResponseCompactionRequest(t *testing.T) {
	chat := map[string]any{
		"model": "m",
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "handoff summary"},
			"finish_reason": "stop",
		}},
	}
	req := map[string]any{"model": "m", "input": []any{map[string]any{"type": "compaction_trigger"}}}
	resp := ChatToResponse(chat, req)
	output := resp["output"].([]any)
	if len(output) != 1 || output[0].(map[string]any)["type"] != "compaction" {
		t.Fatalf("compaction 请求应输出唯一 compaction item: %#v", resp)
	}
	if resp["output_text"] != "" {
		t.Fatalf("output_text=%q", resp["output_text"])
	}
}

// ---------------------------------------------------------------------------
// 流式状态机
// ---------------------------------------------------------------------------

func TestStreamResponsesTextAndToolLifecycle(t *testing.T) {
	state := &ResponsesStreamState{
		ResponseID: "resp_fixed",
		Model:      "m",
		Created:    1234,
		ItemIDs:    map[string]string{},
	}
	frames := []string{
		`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"lo"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":9,"total_tokens":16}}`,
		`[DONE]`,
	}
	rawEvents := rtFeedFrames(t, state, frames)
	events := rtDecodeEvents(t, rawEvents)
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.delta",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.output_item.done",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}
	rtAssertNames(t, events, want)

	// created / in_progress 不携带 usage。
	created := events[0].Data["response"].(map[string]any)
	if created["id"] != "resp_fixed" || created["status"] != "in_progress" || created["created_at"] != float64(1234) {
		t.Fatalf("created response 错误: %#v", created)
	}
	if _, exists := created["usage"]; exists {
		t.Fatalf("created 不应带 usage: %#v", created)
	}

	// message item added。
	msgAdded := events[2].Data
	if intFromAny(msgAdded["output_index"], -1) != 0 {
		t.Fatalf("message output_index=%v", msgAdded["output_index"])
	}
	msgItem := msgAdded["item"].(map[string]any)
	if msgItem["type"] != "message" || msgItem["status"] != "in_progress" || msgItem["role"] != "assistant" {
		t.Fatalf("message added item=%#v", msgItem)
	}
	msgID := asStringValue(msgItem["id"])
	partAdded := events[3].Data
	if partAdded["item_id"] != msgID || partAdded["content_index"] != float64(0) {
		t.Fatalf("content_part.added=%#v", partAdded)
	}
	d1 := events[4].Data
	d2 := events[5].Data
	if d1["delta"] != "Hel" || d2["delta"] != "lo" || d1["delta"].(string)+d2["delta"].(string) != "Hello" {
		t.Fatalf("文本 delta 错误: %#v %#v", d1, d2)
	}

	// function_call item added。
	fnAdded := events[6].Data
	if intFromAny(fnAdded["output_index"], -1) != 1 {
		t.Fatalf("function output_index=%v", fnAdded["output_index"])
	}
	fnItem := fnAdded["item"].(map[string]any)
	if fnItem["type"] != "function_call" || fnItem["call_id"] != "call_1" || fnItem["name"] != "lookup" || fnItem["arguments"] != "" {
		t.Fatalf("function added item=%#v", fnItem)
	}
	fcID := asStringValue(fnItem["id"])
	if state.ItemIDs["call_1"] != fcID {
		t.Fatalf("ItemIDs 未记录映射: %#v", state.ItemIDs)
	}
	ad1 := events[7].Data
	ad2 := events[8].Data
	if ad1["delta"] != `{"q":` || ad2["delta"] != `"x"}` {
		t.Fatalf("arguments delta 错误: %#v %#v", ad1, ad2)
	}
	if ad1["item_id"] != fcID || ad1["call_id"] != "call_1" {
		t.Fatalf("arguments delta 元信息错误: %#v", ad1)
	}
	adDone := events[9].Data
	if adDone["arguments"] != `{"q":"x"}` || adDone["item_id"] != fcID {
		t.Fatalf("arguments done=%#v", adDone)
	}
	fnDone := events[10].Data
	fnDoneItem := fnDone["item"].(map[string]any)
	if fnDoneItem["status"] != "completed" || fnDoneItem["arguments"] != `{"q":"x"}` || fnDoneItem["type"] != "function_call" {
		t.Fatalf("function item done=%#v", fnDoneItem)
	}

	// message done。
	textDone := events[11].Data
	if textDone["text"] != "Hello" || textDone["item_id"] != msgID {
		t.Fatalf("output_text.done=%#v", textDone)
	}
	cpDone := events[12].Data
	cpPart := cpDone["part"].(map[string]any)
	if cpPart["type"] != "output_text" || cpPart["text"] != "Hello" {
		t.Fatalf("content_part.done=%#v", cpDone)
	}
	msgDone := events[13].Data
	msgDoneItem := msgDone["item"].(map[string]any)
	if msgDoneItem["status"] != "completed" || msgDoneItem["type"] != "message" {
		t.Fatalf("message done item=%#v", msgDoneItem)
	}
	msgContent := msgDoneItem["content"].([]any)[0].(map[string]any)
	if msgContent["text"] != "Hello" {
		t.Fatalf("message done content=%#v", msgContent)
	}

	// completed response。
	completed := events[14].Data["response"].(map[string]any)
	if completed["status"] != "completed" || completed["output_text"] != "Hello" {
		t.Fatalf("completed response=%#v", completed)
	}
	out := completed["output"].([]any)
	if len(out) != 2 || out[0].(map[string]any)["type"] != "message" || out[1].(map[string]any)["type"] != "function_call" {
		t.Fatalf("completed output=%#v", out)
	}
	usage := completed["usage"].(map[string]any)
	if usage["input_tokens"] != float64(7) || usage["output_tokens"] != float64(9) || usage["total_tokens"] != float64(16) {
		t.Fatalf("completed usage=%#v", usage)
	}
	if !state.Started || !state.Finished {
		t.Fatalf("state flags Started=%v Finished=%v", state.Started, state.Finished)
	}
}

func TestStreamResponsesReasoningThenText(t *testing.T) {
	state := &ResponsesStreamState{ResponseID: "resp_r", Model: "m", Created: 99, ItemIDs: map[string]string{}}
	frames := []string{
		`{"choices":[{"delta":{"reasoning_content":"think "}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"more"}}]}`,
		`{"choices":[{"delta":{"content":"answer"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		`[DONE]`,
	}
	events := rtDecodeEvents(t, rtFeedFrames(t, state, frames))
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.reasoning_summary_part.added",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.done",
		"response.reasoning_summary_part.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}
	rtAssertNames(t, events, want)

	reasonAdded := events[2].Data
	if intFromAny(reasonAdded["output_index"], -1) != 0 {
		t.Fatalf("reasoning output_index=%v", reasonAdded["output_index"])
	}
	rsItem := reasonAdded["item"].(map[string]any)
	if rsItem["type"] != "reasoning" || rsItem["status"] != "in_progress" {
		t.Fatalf("reasoning added item=%#v", rsItem)
	}
	rsID := asStringValue(rsItem["id"])
	if events[3].Data["item_id"] != rsID || events[3].Data["summary_index"] != float64(0) {
		t.Fatalf("reasoning summary part added=%#v", events[3].Data)
	}
	if events[4].Data["delta"] != "think " || events[5].Data["delta"] != "more" {
		t.Fatalf("reasoning delta=%#v %#v", events[4].Data, events[5].Data)
	}
	if events[6].Data["text"] != "think more" {
		t.Fatalf("reasoning done text=%#v", events[6].Data)
	}
	if events[7].Data["part"].(map[string]any)["text"] != "think more" {
		t.Fatalf("reasoning part done=%#v", events[7].Data)
	}
	rsDone := events[8].Data
	if rsDone["item"].(map[string]any)["status"] != "completed" {
		t.Fatalf("reasoning item done=%#v", rsDone)
	}
	msgAdded := events[9].Data
	if intFromAny(msgAdded["output_index"], -1) != 1 {
		t.Fatalf("message index 应在 reasoning 之后: %#v", msgAdded)
	}
	if events[11].Data["output_index"] != float64(1) {
		t.Fatalf("text delta output_index=%v", events[11].Data["output_index"])
	}

	final := events[len(events)-1].Data["response"].(map[string]any)
	out := final["output"].([]any)
	if len(out) != 2 || out[0].(map[string]any)["type"] != "reasoning" || out[1].(map[string]any)["type"] != "message" {
		t.Fatalf("final output=%#v", out)
	}
	rsFinal := out[0].(map[string]any)
	if rsFinal["summary"].([]any)[0].(map[string]any)["text"] != "think more" {
		t.Fatalf("final reasoning=%#v", rsFinal)
	}
	if final["output_text"] != "answer" {
		t.Fatalf("output_text=%v", final["output_text"])
	}
}

func TestStreamResponsesCustomTool(t *testing.T) {
	state := &ResponsesStreamState{
		ResponseID: "resp_custom",
		Model:      "m",
		ItemIDs:    map[string]string{},
		Request: map[string]any{
			"model": "m",
			"input": "patch it",
			"tools": []any{map[string]any{"type": "custom", "name": "apply_patch"}},
		},
	}
	frames := []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_c","function":{"name":"apply_patch","arguments":"{\"input\":\"*** Begin"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":" Patch\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}
	events := rtDecodeEvents(t, rtFeedFrames(t, state, frames))
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.done",
		"response.output_item.done",
		"response.completed",
	}
	rtAssertNames(t, events, want)
	added := events[2].Data["item"].(map[string]any)
	if added["type"] != "custom_tool_call" || added["name"] != "apply_patch" || added["input"] != "" || added["status"] != "in_progress" {
		t.Fatalf("custom added item=%#v", added)
	}
	if !strings.HasPrefix(asStringValue(added["id"]), "ctc_") {
		t.Fatalf("custom item id=%v", added["id"])
	}
	if events[3].Data["delta"] != `{"input":"*** Begin` || events[4].Data["delta"] != ` Patch"}` {
		t.Fatalf("custom delta=%#v %#v", events[3].Data, events[4].Data)
	}
	if events[5].Data["input"] != "*** Begin Patch" {
		t.Fatalf("custom done input=%#v", events[5].Data)
	}
	doneItem := events[6].Data["item"].(map[string]any)
	if doneItem["type"] != "custom_tool_call" || doneItem["status"] != "completed" || doneItem["input"] != "*** Begin Patch" {
		t.Fatalf("custom done item=%#v", doneItem)
	}
	for _, ev := range events {
		if ev.Name == "response.function_call_arguments.done" {
			t.Fatalf("custom 工具不应发 function_call 事件")
		}
	}
	final := events[len(events)-1].Data["response"].(map[string]any)
	out := final["output"].([]any)
	if len(out) != 1 || out[0].(map[string]any)["type"] != "custom_tool_call" {
		t.Fatalf("final output=%#v", out)
	}
	if final["output_text"] != "" {
		t.Fatalf("无文本时 output_text=%q", final["output_text"])
	}
}

func TestStreamResponsesNamespaceTool(t *testing.T) {
	state := &ResponsesStreamState{
		ResponseID: "resp_ns",
		Model:      "m",
		ItemIDs:    map[string]string{},
		Request: map[string]any{
			"model": "m",
			"input": "hi",
			"tools": []any{
				map[string]any{
					"type": "namespace", "name": "mcp",
					"tools": []any{map[string]any{"type": "function", "name": "search", "parameters": map[string]any{"type": "object"}}},
				},
			},
		},
	}
	frames := []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_s","function":{"name":"search","arguments":"{\"q\":\"go\"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}
	events := rtDecodeEvents(t, rtFeedFrames(t, state, frames))
	var addedItem, doneItem map[string]any
	for _, ev := range events {
		if ev.Name == "response.output_item.added" {
			item := ev.Data["item"].(map[string]any)
			if item["type"] == "function_call" {
				addedItem = item
			}
		}
		if ev.Name == "response.output_item.done" {
			item := ev.Data["item"].(map[string]any)
			if item["type"] == "function_call" {
				doneItem = item
			}
		}
	}
	if addedItem == nil || doneItem == nil {
		t.Fatalf("缺少 function_call 生命周期事件: %v", rtEventNames(events))
	}
	if addedItem["name"] != "search" || addedItem["namespace"] != "mcp" {
		t.Fatalf("added 应带 namespace 且 name 裸名: %#v", addedItem)
	}
	if doneItem["name"] != "search" || doneItem["namespace"] != "mcp" {
		t.Fatalf("done 应带 namespace: %#v", doneItem)
	}
	final := events[len(events)-1].Data["response"].(map[string]any)
	tools := final["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("回显 tools=%#v", tools)
	}
}

func TestStreamResponsesTruncatedToolDropped(t *testing.T) {
	state := &ResponsesStreamState{ResponseID: "resp_trunc", Model: "m", ItemIDs: map[string]string{}}
	frames := []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_bad","function":{"name":"lookup","arguments":"{\"q\":"}}]},"finish_reason":"length"}]}`,
		`[DONE]`,
	}
	events := rtDecodeEvents(t, rtFeedFrames(t, state, frames))
	names := rtEventNames(events)
	for _, ev := range events {
		if ev.Name == "response.function_call_arguments.done" {
			t.Fatalf("截断调用不应发 arguments.done: %v", names)
		}
	}
	final := events[len(events)-1]
	if final.Name != "response.completed" {
		t.Fatalf("最后一个事件=%s", final.Name)
	}
	resp := final.Data["response"].(map[string]any)
	if resp["status"] != "incomplete" {
		t.Fatalf("status=%v", resp["status"])
	}
	details := resp["incomplete_details"].(map[string]any)
	if details["reason"] != "max_output_tokens" {
		t.Fatalf("incomplete_details=%#v", details)
	}
	for _, raw := range resp["output"].([]any) {
		if raw.(map[string]any)["type"] == "function_call" {
			t.Fatalf("截断的 function_call 不应出现在 output: %#v", raw)
		}
	}
}

func TestStreamResponsesIdempotentDone(t *testing.T) {
	state := &ResponsesStreamState{ResponseID: "resp_idem", Model: "m", ItemIDs: map[string]string{}}
	frames := []string{
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
		`[DONE]`,
	}
	first := rtFeedFrames(t, state, frames)
	if len(first) == 0 {
		t.Fatal("首次流应产生事件")
	}
	if !state.Finished {
		t.Fatal("完成后 Finished 应为 true")
	}
	again, err := StreamResponsesEvents([]byte("[DONE]"), state)
	if err != nil || len(again) != 0 {
		t.Fatalf("重复 [DONE] 应无事件无错误: events=%d err=%v", len(again), err)
	}
	again2, err := StreamResponsesDone(state)
	if err != nil || len(again2) != 0 {
		t.Fatalf("重复 StreamResponsesDone 应幂等: events=%d err=%v", len(again2), err)
	}
	more, err := StreamResponsesEvents([]byte(`{"choices":[{"delta":{"content":"late"}}]}`), state)
	if err != nil || len(more) != 0 {
		t.Fatalf("完成后的数据帧应被忽略: events=%d err=%v", len(more), err)
	}
	countCompleted := 0
	for _, raw := range first {
		if raw.Event == "response.completed" {
			countCompleted++
		}
	}
	if countCompleted != 1 {
		t.Fatalf("response.completed 数=%d，期望 1", countCompleted)
	}
}

func TestStreamResponsesInvalidJSONAndErrorFrame(t *testing.T) {
	state := &ResponsesStreamState{ResponseID: "resp_err", Model: "m", ItemIDs: map[string]string{}}
	if _, err := StreamResponsesEvents([]byte("{not json"), state); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
	events, err := StreamResponsesEvents([]byte(`{"error":{"message":"upstream overloaded","code":"server_error"}}`), state)
	if err == nil {
		t.Fatal("错误帧应返回错误")
	}
	if len(events) != 0 {
		t.Fatalf("错误帧不应产生事件: %d", len(events))
	}
	if !strings.Contains(err.Error(), "upstream overloaded") || !strings.Contains(err.Error(), "server_error") {
		t.Fatalf("错误信息应保留 message/code: %v", err)
	}
	if _, err := StreamResponsesEvents([]byte(`{"type":"error","message":"boom"}`), state); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("type=error 帧应返回错误: %v", err)
	}
	// 错误帧不应把状态标记为完成，后续正常帧仍可处理。
	if state.Finished {
		t.Fatal("错误帧后 Finished 不应为 true")
	}
}

func TestStreamResponsesCompaction(t *testing.T) {
	state := &ResponsesStreamState{
		ResponseID: "resp_cmp",
		Model:      "m",
		ItemIDs:    map[string]string{},
		Compaction: true,
	}
	frames := []string{
		`{"choices":[{"delta":{"content":"hand"}}]}`,
		`{"choices":[{"delta":{"content":"off"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
		`[DONE]`,
	}
	perFrame := [][]SSEEvent{}
	for _, frame := range frames {
		evs, err := StreamResponsesEvents([]byte(frame), state)
		if err != nil {
			t.Fatalf("frame %q err=%v", frame, err)
		}
		perFrame = append(perFrame, evs)
	}
	for i := 0; i < 3; i++ {
		if len(perFrame[i]) != 0 {
			t.Fatalf("压缩回合中间帧 %d 不应发事件，实际 %d", i, len(perFrame[i]))
		}
	}
	events := rtDecodeEvents(t, perFrame[3])
	rtAssertNames(t, events, []string{
		"response.created",
		"response.in_progress",
		"response.output_item.done",
		"response.completed",
	})
	created := events[0].Data["response"].(map[string]any)
	if _, exists := created["usage"]; exists {
		t.Fatalf("created 不应带 usage: %#v", created)
	}
	if len(created["output"].([]any)) != 0 {
		t.Fatalf("created output 应为空: %#v", created["output"])
	}
	doneEv := events[2].Data
	if intFromAny(doneEv["output_index"], -1) != 0 {
		t.Fatalf("output_index=%v", doneEv["output_index"])
	}
	item := doneEv["item"].(map[string]any)
	if item["type"] != "compaction" {
		t.Fatalf("item=%#v", item)
	}
	if DecodeCompactionSummary(asStringValue(item["encrypted_content"])) != "handoff" {
		t.Fatalf("摘要=%q", DecodeCompactionSummary(asStringValue(item["encrypted_content"])))
	}
	final := events[3].Data["response"].(map[string]any)
	if final["status"] != "completed" {
		t.Fatalf("status=%v", final["status"])
	}
	out := final["output"].([]any)
	if len(out) != 1 || out[0].(map[string]any)["type"] != "compaction" {
		t.Fatalf("final output=%#v", out)
	}
	if final["output_text"] != "" {
		t.Fatalf("output_text=%q", final["output_text"])
	}
	usage := final["usage"].(map[string]any)
	if usage["input_tokens"] != float64(3) || usage["output_tokens"] != float64(2) || usage["total_tokens"] != float64(5) {
		t.Fatalf("usage=%#v", usage)
	}
}

func TestStreamResponsesCompactionEmptySummaryError(t *testing.T) {
	state := &ResponsesStreamState{ResponseID: "resp_cmp_empty", Model: "m", Compaction: true}
	if _, err := StreamResponsesEvents([]byte(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`), state); err != nil {
		t.Fatal(err)
	}
	if _, err := StreamResponsesEvents([]byte("[DONE]"), state); err == nil {
		t.Fatal("压缩回合无文本时应返回错误")
	}
}
