package doubaowork

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func extractBodyText(t *testing.T, raw []byte) string {
	t.Helper()
	var body struct {
		Messages []struct {
			ContentBlock []struct {
				Content struct {
					TextBlock struct {
						Text string `json:"text"`
					} `json:"text_block"`
				} `json:"content"`
			} `json:"content_block"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if len(body.Messages) == 0 || len(body.Messages[0].ContentBlock) == 0 {
		t.Fatalf("missing text block in body: %s", raw)
	}
	return body.Messages[0].ContentBlock[0].Content.TextBlock.Text
}

func sampleTools() []any {
	return []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": "读取本地仓库文件",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
					},
					"required": []any{"path"},
				},
			},
		},
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "run_cmd",
				"description": "执行终端命令",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"cmd": map[string]any{"type": "string"},
					},
				},
			},
		},
	}
}

func TestModelEntriesSupportsToolCalls(t *testing.T) {
	entries := ModelEntries(DefaultConfig())
	if len(entries) == 0 {
		t.Fatal("ModelEntries 为空")
	}
	for _, e := range entries {
		if e["supports_tool_calls"] != true {
			t.Fatalf("模型 %v 应声明 supports_tool_calls=true", e["id"])
		}
	}
}

func TestBuildChatBodyToolsInjectionAndHistory(t *testing.T) {
	cfg := DefaultConfig()
	payload := map[string]any{
		"model":       "deepseek-v4-flash",
		"tools":       sampleTools(),
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "read_file"}},
		"messages": []any{
			map[string]any{"role": "system", "content": "你是代码助手"},
			map[string]any{"role": "user", "content": "看看 README"},
			map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_prev1",
						"type": "function",
						"function": map[string]any{
							"name":      "read_file",
							"arguments": `{"path":"README.md"}`,
						},
					},
				},
			},
			map[string]any{
				"role":         "tool",
				"name":         "read_file",
				"tool_call_id": "call_prev1",
				"content":      "# muxpool2api",
			},
		},
	}
	prep := Prepare(payload, cfg)
	raw, _, err := BuildChatBody(payload, prep.Model, buildBodyOptions{Config: cfg, Flatten: true, Effort: prep.Effort})
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	text := extractBodyText(t, raw)
	if strings.Contains(text, "[API运行约束] 当前处于纯文本 API 对话环境") {
		t.Fatalf("带 tools 时不应注入纯文本禁用约束: %s", text)
	}
	for _, want := range []string{
		"[外部工具调用协议]",
		`"name":"read_file"`,
		`"name":"run_cmd"`,
		`必须调用名为 "read_file" 的工具`,
		`{"arguments":{"path":"README.md"},"name":"read_file"}`,
		`[工具返回 name=read_file call_id=call_prev1]`,
		"# muxpool2api",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("构造文本缺少 %q:\n%s", want, text)
		}
	}

	// tool_choice=none 时回退纯文本约束，不注入工具协议。
	payloadNone := map[string]any{
		"model":       "deepseek-v4-flash",
		"tools":       sampleTools(),
		"tool_choice": "none",
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
	}
	rawNone, _, err := BuildChatBody(payloadNone, prep.Model, buildBodyOptions{Config: cfg, Flatten: true, Effort: prep.Effort})
	if err != nil {
		t.Fatalf("BuildChatBody(none): %v", err)
	}
	textNone := extractBodyText(t, rawNone)
	if !strings.Contains(textNone, "[API运行约束] 当前处于纯文本 API 对话环境") {
		t.Fatalf("tool_choice=none 应回退纯文本约束: %s", textNone)
	}
	if strings.Contains(textNone, "[外部工具调用协议]") {
		t.Fatalf("tool_choice=none 不应注入工具协议: %s", textNone)
	}
}

func TestToolCallParserChunkSplitsAndEdgeCases(t *testing.T) {
	// 1. 标签跨 chunk 切分 + 前导正文 + 并行双调用 + Markdown 围栏兼容。
	chunks := []string{
		"我先读取两",
		"个文件。<to",
		"ol_ca",
		"ll>\n```json\n{\"name\":\"read_file\",\"arguments\":{\"path\":\"a.go\"}}\n```\n</to",
		"ol_call>\n<mux_tool_",
		"call>{\"name\":\"run_cmd\",\"arguments\":{\"cmd\":\"go test\"}}</mux_tool_call>  ",
	}
	var p toolCallParser
	var plain strings.Builder
	var calls []parsedToolCall
	for _, ch := range chunks {
		t1, c1 := p.Feed(ch)
		plain.WriteString(t1)
		calls = append(calls, c1...)
	}
	t2, c2 := p.Flush()
	plain.WriteString(t2)
	calls = append(calls, c2...)

	if plain.String() != "我先读取两个文件。\n" && strings.TrimSpace(plain.String()) != "我先读取两个文件。" {
		t.Fatalf("plain = %q", plain.String())
	}
	if strings.Contains(plain.String(), "tool_call") {
		t.Fatalf("原始标签泄露到正文: %q", plain.String())
	}
	if len(calls) != 2 {
		t.Fatalf("解析调用数 = %d, want 2 (%+v)", len(calls), calls)
	}
	if calls[0].Name != "read_file" || calls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("calls[0] = %+v", calls[0])
	}
	if calls[1].Name != "run_cmd" || calls[1].Arguments != `{"cmd":"go test"}` {
		t.Fatalf("calls[1] = %+v", calls[1])
	}

	// 2. 非法 JSON 回退为纯文本，不吞输出。
	var pBad toolCallParser
	b1, bc1 := pBad.Feed("前缀<tool_call>not json</tool_call>后缀")
	b2, bc2 := pBad.Flush()
	if len(bc1) != 0 || len(bc2) != 0 {
		t.Fatalf("非法 JSON 不应产出 tool_call: %+v %+v", bc1, bc2)
	}
	if b1+b2 != "前缀<tool_call>not json</tool_call>后缀" {
		t.Fatalf("非法 JSON 回退文本异常: %q", b1+b2)
	}

	// 3. 缺闭标签在 EOF 时仍可容错解析。
	var pEOF toolCallParser
	_, ec1 := pEOF.Feed(`<tool_call>{"name":"read_file","arguments":{"path":"b.go"}}`)
	_, ec2 := pEOF.Flush()
	allEOF := append(ec1, ec2...)
	if len(allEOF) != 1 || allEOF[0].Name != "read_file" {
		t.Fatalf("EOF 容错解析失败: %+v", allEOF)
	}
}

func TestStreamAndAggregateToolCallsEndToEnd(t *testing.T) {
	sse := "event: SSE_ACK\n" +
		"data: {\"ack_client_meta\":{\"conversation_id\":\"conv-tools-1\",\"section_id\":\"sec-1\"}}\n\n" +
		"event: CHUNK_DELTA\n" +
		"data: {\"text\":\"<to\"}\n\n" +
		"event: CHUNK_DELTA\n" +
		"data: {\"text\":\"ol_call>{\\\"name\\\":\\\"read_file\\\",\\\"arguments\\\":{\\\"path\\\":\\\"go.mod\\\"}}</tool_call>\"}\n\n" +
		"event: SSE_REPLY_END\n" +
		"data: {\"end_type\":1,\"msg_finish_attr\":{\"brief\":\"\"}}\n\n"

	// 1. 流式验证。
	newSSEUpstream(t, sse, http.StatusOK)
	svc := newTestService(t)
	payload := map[string]any{
		"model":    "deepseek-v4-flash",
		"stream":   true,
		"tools":    sampleTools(),
		"messages": []any{map[string]any{"role": "user", "content": "读取 go.mod"}},
	}
	res, err := svc.OpenChat(context.Background(), ChatRequest{
		Payload:    payload,
		Prepared:   Prepare(payload, svc.Config()),
		SessionKey: "sess-tools",
	})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	chunks := collectStream(t, res.Stream)
	_ = res.Stream.Close()

	var finish string
	var gotCalls []map[string]any
	var content strings.Builder
	for _, c := range chunks {
		for _, raw := range c["choices"].([]any) {
			ch := raw.(map[string]any)
			delta := ch["delta"].(map[string]any)
			if s, ok := delta["content"].(string); ok {
				content.WriteString(s)
			}
			if tcs, ok := delta["tool_calls"].([]any); ok {
				for _, tc := range tcs {
					gotCalls = append(gotCalls, tc.(map[string]any))
				}
			}
			if fr, ok := ch["finish_reason"].(string); ok && fr != "" {
				finish = fr
			}
		}
	}
	if content.String() != "" {
		t.Fatalf("纯工具调用不应泄露正文: %q", content.String())
	}
	if finish != "tool_calls" {
		t.Fatalf("finish_reason = %q, want tool_calls", finish)
	}
	if len(gotCalls) != 1 {
		t.Fatalf("tool_calls 数量 = %d, want 1 (%+v)", len(gotCalls), gotCalls)
	}
	fn := gotCalls[0]["function"].(map[string]any)
	if fn["name"] != "read_file" || fn["arguments"] != `{"path":"go.mod"}` {
		t.Fatalf("tool_call function = %+v", fn)
	}
	if id, _ := gotCalls[0]["id"].(string); !strings.HasPrefix(id, "call_") {
		t.Fatalf("tool_call id = %q", id)
	}

	// 2. 非流式 AggregateStream 验证。
	res2, err := svc.OpenChat(context.Background(), ChatRequest{
		Payload:    payload,
		Prepared:   Prepare(payload, svc.Config()),
		SessionKey: "sess-tools-agg",
	})
	if err != nil {
		t.Fatalf("OpenChat(agg) 失败: %v", err)
	}
	agg, err := AggregateStream(context.Background(), res2.Stream, "deepseek-v4-flash")
	_ = res2.Stream.Close()
	if err != nil {
		t.Fatalf("AggregateStream 失败: %v", err)
	}
	choice := agg["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("agg finish_reason = %v, want tool_calls", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	if msg["content"] != nil {
		t.Fatalf("纯工具调用 agg content 应为 nil, got %#v", msg["content"])
	}
	aggCalls, ok := msg["tool_calls"].([]any)
	if !ok || len(aggCalls) != 1 {
		t.Fatalf("agg tool_calls = %#v", msg["tool_calls"])
	}
	aggFn := aggCalls[0].(map[string]any)["function"].(map[string]any)
	if aggFn["name"] != "read_file" || aggFn["arguments"] != `{"path":"go.mod"}` {
		t.Fatalf("agg function = %+v", aggFn)
	}
}
