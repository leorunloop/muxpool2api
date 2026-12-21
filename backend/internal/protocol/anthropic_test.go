package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

// anthDecodeEvents 把 SSEEvent 解成 (事件名, 负载) 形式，并校验 event 名与负载里的
// type 一致（Anthropic 客户端两者都要读）。
func anthDecodeEvents(t *testing.T, frames []SSEEvent) []map[string]any {
	t.Helper()
	out := make([]map[string]any, 0, len(frames))
	for _, frame := range frames {
		var body map[string]any
		if err := json.Unmarshal(frame.Data, &body); err != nil {
			t.Fatalf("帧负载不是合法 JSON：%v（%s）", err, string(frame.Data))
		}
		if got, _ := body["type"].(string); got != frame.Event {
			t.Fatalf("event 名 %q 与负载 type %q 不一致", frame.Event, got)
		}
		out = append(out, body)
	}
	return out
}

// anthEventNames 取出事件序列的名字。
func anthEventNames(events []map[string]any) []string {
	names := make([]string, 0, len(events))
	for _, ev := range events {
		name, _ := ev["type"].(string)
		names = append(names, name)
	}
	return names
}

// anthPickEvents 取出指定名字的全部事件。
func anthPickEvents(events []map[string]any, name string) []map[string]any {
	out := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		if ev["type"] == name {
			out = append(out, ev)
		}
	}
	return out
}

// anthInt 取 JSON 解出来的数字（一律是 float64）并转成 int。
func anthInt(t *testing.T, v any) int {
	t.Helper()
	n, ok := pyInt(v)
	if !ok {
		t.Fatalf("应为整数，实际是 %T（%v）", v, v)
	}
	return n
}

// anthAsMap / anthAsSlice 是测试侧取值的简写，取不到就失败。
func anthAsMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s 应该是对象，实际是 %T", what, v)
	}
	return m
}

func anthAsSlice(t *testing.T, v any, what string) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("%s 应该是数组，实际是 %T", what, v)
	}
	return s
}

// chatMessages 取 chat 请求里的 messages。
func anthChatMessages(t *testing.T, chat map[string]any) []any {
	t.Helper()
	return anthAsSlice(t, chat["messages"], "chat.messages")
}

// anthMustMessagesToChat 调用 MessagesToChat，出错直接终止。
func anthMustMessagesToChat(t *testing.T, req map[string]any) map[string]any {
	t.Helper()
	chat, err := MessagesToChat(req)
	if err != nil {
		t.Fatalf("MessagesToChat 失败：%v", err)
	}
	return chat
}

// ---------------------------------------------------------------------------
// 请求方向：messages -> chat
// ---------------------------------------------------------------------------

func TestMessagesToChatPlainText(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model":       "deepseek-v4.1-flash",
		"max_tokens":  128,
		"stream":      true,
		"temperature": 0.3,
		"messages": []any{
			map[string]any{"role": "user", "content": "你好"},
		},
	})
	if chat["model"] != "deepseek-v4.1-flash" {
		t.Fatalf("model 未保留：%v", chat["model"])
	}
	if chat["max_tokens"] != 128 {
		t.Fatalf("max_tokens 未保留：%v", chat["max_tokens"])
	}
	if chat["stream"] != true {
		t.Fatalf("stream 未保留：%v", chat["stream"])
	}
	if chat["temperature"] != 0.3 {
		t.Fatalf("temperature 未保留：%v", chat["temperature"])
	}
	msgs := anthChatMessages(t, chat)
	if len(msgs) != 1 {
		t.Fatalf("消息数应为 1，实际 %d", len(msgs))
	}
	first := anthAsMap(t, msgs[0], "messages[0]")
	if first["role"] != "user" || first["content"] != "你好" {
		t.Fatalf("纯文本消息被改写：%v", first)
	}
}

func TestMessagesToChatSystemArray(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model": "m",
		"system": []any{
			map[string]any{"type": "text", "text": "sys-a"},
			map[string]any{"type": "text", "text": "sys-b"},
			map[string]any{"type": "text"},
		},
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	msgs := anthChatMessages(t, chat)
	sys := anthAsMap(t, msgs[0], "system 消息")
	if sys["role"] != "system" {
		t.Fatalf("首条应是 system，实际 %v", sys["role"])
	}
	if sys["content"] != "sys-a\nsys-b" {
		t.Fatalf("system 数组未按换行拼接：%q", sys["content"])
	}
}

func TestMessagesToChatToolUse(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "thinking", "thinking": "secret", "signature": "sig"},
				map[string]any{"type": "text", "text": "先看一下"},
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash",
					"input": map[string]any{"cmd": "ls"}},
			}},
		},
	})
	msgs := anthChatMessages(t, chat)
	if len(msgs) != 1 {
		t.Fatalf("消息数应为 1，实际 %d", len(msgs))
	}
	asst := anthAsMap(t, msgs[0], "assistant 消息")
	if asst["content"] != "先看一下" {
		t.Fatalf("文本块未合并：%v", asst["content"])
	}
	if strings.Contains(anthropicCompactJSON(asst), "secret") {
		t.Fatal("thinking 块不应转发给上游")
	}
	calls := anthAsSlice(t, asst["tool_calls"], "tool_calls")
	if len(calls) != 1 {
		t.Fatalf("tool_calls 数量应为 1，实际 %d", len(calls))
	}
	call := anthAsMap(t, calls[0], "tool_calls[0]")
	fn := anthAsMap(t, call["function"], "function")
	if call["id"] != "toolu_1" || fn["name"] != "Bash" {
		t.Fatalf("tool_use 映射错误：%v", call)
	}
	if fn["arguments"] != `{"cmd":"ls"}` {
		t.Fatalf("arguments 应是紧凑 JSON：%v", fn["arguments"])
	}
}

func TestMessagesToChatToolResult(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_1",
					"content": "a.txt"},
				map[string]any{"type": "text", "text": "next"},
			}},
		},
	})
	msgs := anthChatMessages(t, chat)
	// tool_result 先出，随后才是 role=user 的文本消息。
	if len(msgs) != 2 {
		t.Fatalf("消息数应为 2，实际 %d", len(msgs))
	}
	toolMsg := anthAsMap(t, msgs[0], "tool 消息")
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "toolu_1" {
		t.Fatalf("tool_result 映射错误：%v", toolMsg)
	}
	if toolMsg["content"] != "a.txt" {
		t.Fatalf("纯文本 tool_result 应折叠成字符串：%v", toolMsg["content"])
	}
	userMsg := anthAsMap(t, msgs[1], "user 消息")
	if userMsg["role"] != "user" || userMsg["content"] != "next" {
		t.Fatalf("后续文本消息丢失：%v", userMsg)
	}
}

func TestMessagesToChatToolResultKeepsImage(t *testing.T) {
	img := map[string]any{"type": "image", "source": map[string]any{
		"type": "base64", "media_type": "image/png", "data": "bbb"}}
	chat := anthMustMessagesToChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1",
					"content": []any{
						map[string]any{"type": "text", "text": "screenshot"},
						img,
						map[string]any{"type": "document",
							"source": map[string]any{"type": "text", "data": "doc"}},
					}},
			}},
		},
	})
	msgs := anthChatMessages(t, chat)
	toolMsg := anthAsMap(t, msgs[0], "tool 消息")
	parts := anthAsSlice(t, toolMsg["content"], "tool 消息 content")
	if len(parts) != 3 {
		t.Fatalf("混合 tool_result 应保留 3 段，实际 %d", len(parts))
	}
	if anthAsMap(t, parts[0], "parts[0]")["text"] != "screenshot" {
		t.Fatalf("文本段丢失：%v", parts[0])
	}
	imgPart := anthAsMap(t, parts[1], "parts[1]")
	if imgPart["type"] != "image_url" {
		t.Fatalf("图片段应保留 image_url 结构：%v", imgPart)
	}
	if url := anthAsMap(t, imgPart["image_url"], "image_url")["url"]; url != "data:image/png;base64,bbb" {
		t.Fatalf("data URL 拼接错误：%v", url)
	}
	if docPart := anthAsMap(t, parts[2], "parts[2]"); docPart["type"] != "text" ||
		!strings.Contains(docPart["text"].(string), "doc") {
		t.Fatalf("document 应降级为文本：%v", docPart)
	}
}

func TestMessagesToChatImageBlock(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "look"},
				map[string]any{"type": "image", "source": map[string]any{
					"type": "base64", "media_type": "image/png", "data": "aaa"}},
				map[string]any{"type": "image", "source": map[string]any{
					"type": "url", "url": "https://example.test/a.png"}},
			}},
		},
	})
	msgs := anthChatMessages(t, chat)
	parts := anthAsSlice(t, anthAsMap(t, msgs[0], "user 消息")["content"], "content")
	if len(parts) != 3 {
		t.Fatalf("应保留 3 个部分，实际 %d", len(parts))
	}
	img := anthAsMap(t, parts[1], "parts[1]")
	if url := anthAsMap(t, img["image_url"], "image_url")["url"]; url != "data:image/png;base64,aaa" {
		t.Fatalf("base64 未拼成 data URL：%v", url)
	}
	img2 := anthAsMap(t, parts[2], "parts[2]")
	if url := anthAsMap(t, img2["image_url"], "image_url")["url"]; url != "https://example.test/a.png" {
		t.Fatalf("url 源应原样保留：%v", url)
	}
}

func TestMessagesToChatDocumentBlock(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "document", "title": "README",
					"source": map[string]any{"type": "text", "data": "hello doc"}},
				map[string]any{"type": "document",
					"source": map[string]any{"type": "base64", "media_type": "application/pdf"}},
			}},
		},
	})
	msgs := anthChatMessages(t, chat)
	parts := anthAsSlice(t, anthAsMap(t, msgs[0], "user 消息")["content"], "content")
	first := anthAsMap(t, parts[0], "parts[0]")
	if first["text"] != "README\nhello doc" {
		t.Fatalf("text 源文档降级错误：%v", first["text"])
	}
	second := anthAsMap(t, parts[1], "parts[1]")
	if !strings.Contains(second["text"].(string), "application/pdf") {
		t.Fatalf("base64 文档应留占位说明：%v", second["text"])
	}
}

func TestMessagesToChatToolsAndSkipped(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model":  "m",
		"system": "base prompt",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
		"tools": []any{
			map[string]any{"name": "Bash", "description": "run",
				"input_schema": map[string]any{"type": "object"}},
			map[string]any{"type": "web_search_20250305", "name": "web_search"},
		},
	})
	tools := anthAsSlice(t, chat["tools"], "chat.tools")
	if len(tools) != 1 {
		t.Fatalf("没有 input_schema 的服务端工具应被跳过，实际转发 %d 个", len(tools))
	}
	fn := anthAsMap(t, anthAsMap(t, tools[0], "tools[0]")["function"], "function")
	if fn["name"] != "Bash" || fn["description"] != "run" {
		t.Fatalf("工具字段映射错误：%v", fn)
	}
	if anthAsMap(t, fn["parameters"], "parameters")["type"] != "object" {
		t.Fatalf("input_schema 应映射到 parameters：%v", fn["parameters"])
	}
	sys := anthAsMap(t, anthChatMessages(t, chat)[0], "system 消息")
	if !strings.HasPrefix(sys["content"].(string), "base prompt\n") ||
		!strings.Contains(sys["content"].(string), "web_search") {
		t.Fatalf("跳过说明未追加到 system：%q", sys["content"])
	}
}

func TestMessagesToChatToolChoice(t *testing.T) {
	cases := []struct {
		name  string
		raw   any
		want  any
		extra func(t *testing.T, chat map[string]any)
	}{
		{name: "auto", raw: "auto", want: "auto"},
		{name: "any", raw: map[string]any{"type": "any"}, want: "required"},
		{name: "tool", raw: map[string]any{"type": "tool", "name": "Bash"},
			want: map[string]any{"type": "function",
				"function": map[string]any{"name": "Bash"}}},
		{name: "tool 关闭并行", raw: map[string]any{"type": "tool", "name": "Bash",
			"disable_parallel_tool_use": true},
			want: map[string]any{"type": "function",
				"function": map[string]any{"name": "Bash"}},
			extra: func(t *testing.T, chat map[string]any) {
				if chat["parallel_tool_calls"] != false {
					t.Fatalf("disable_parallel_tool_use 应映射成 parallel_tool_calls=false")
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chat := anthMustMessagesToChat(t, map[string]any{
				"model":       "m",
				"tool_choice": tc.raw,
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			})
			if anthropicCompactJSON(chat["tool_choice"]) != anthropicCompactJSON(tc.want) {
				t.Fatalf("tool_choice 映射错误：%v", chat["tool_choice"])
			}
			if tc.extra != nil {
				tc.extra(t, chat)
			}
		})
	}
}

func TestMessagesToChatSamplingAndStop(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model":          "m",
		"top_p":          0.9,
		"top_k":          5,
		"stop_sequences": []any{"END", "STOP"},
		"metadata":       map[string]any{"user_id": "u-1"},
		"max_tokens":     64,
		"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if _, has := chat["top_k"]; has {
		t.Fatal("top_k 上游不认识，必须丢弃")
	}
	if chat["top_p"] != 0.9 {
		t.Fatalf("top_p 未保留：%v", chat["top_p"])
	}
	if chat["max_tokens"] != 64 {
		t.Fatalf("max_tokens 未保留：%v", chat["max_tokens"])
	}
	stops := anthAsSlice(t, chat["stop"], "chat.stop")
	if len(stops) != 2 || stops[0] != "END" {
		t.Fatalf("stop_sequences 应映射到 stop：%v", stops)
	}
	if chat["user"] != "u-1" {
		t.Fatalf("metadata.user_id 应映射到 user：%v", chat["user"])
	}
	// 未被映射的 Anthropic 专有字段不能泄漏到上游。
	for _, key := range []string{"thinking", "output_config", "context_management", "system"} {
		if _, has := chat[key]; has {
			t.Fatalf("%s 不应转发给上游：%v", key, chat[key])
		}
	}
}

func TestMessagesToChatEffort(t *testing.T) {
	cases := []struct {
		name string
		req  map[string]any
		want string
	}{
		{name: "output_config 优先",
			req:  map[string]any{"output_config": map[string]any{"effort": "high"}},
			want: "high"},
		{name: "disabled",
			req:  map[string]any{"thinking": map[string]any{"type": "disabled"}},
			want: "none"},
		{name: "budget low",
			req:  map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 1000}},
			want: "low"},
		{name: "budget medium",
			req:  map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 9000}},
			want: "medium"},
		{name: "budget high",
			req:  map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 17000}},
			want: "high"},
		{name: "budget xhigh",
			req:  map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 40000}},
			want: "xhigh"},
		{name: "adaptive 不算 effort",
			req:  map[string]any{"thinking": map[string]any{"type": "adaptive"}},
			want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := map[string]any{
				"model":    "m",
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}
			for k, v := range tc.req {
				req[k] = v
			}
			chat := anthMustMessagesToChat(t, req)
			got, _ := chat["reasoning_effort"].(string)
			if got != tc.want {
				t.Fatalf("reasoning_effort 应为 %q，实际 %q", tc.want, got)
			}
			if tc.want == "" {
				if _, has := chat["reasoning_effort"]; has {
					t.Fatal("不应写入空的 reasoning_effort")
				}
			}
		})
	}
}

func TestMessagesToChatMidConversationSystem(t *testing.T) {
	chat := anthMustMessagesToChat(t, map[string]any{
		"model":  "m",
		"system": "top",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "system", "content": []any{
				map[string]any{"type": "text", "text": "hook context"}}},
			map[string]any{"role": "assistant", "content": "ok"},
		},
	})
	roles := make([]string, 0, 4)
	for _, raw := range anthChatMessages(t, chat) {
		roles = append(roles, anthAsMap(t, raw, "消息")["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,system,assistant" {
		t.Fatalf("mid-conversation system 应就地保留：%v", roles)
	}
}

func TestMessagesToChatErrors(t *testing.T) {
	cases := []struct {
		name string
		req  map[string]any
		want string
	}{
		{name: "缺少 model", req: map[string]any{"messages": []any{}},
			want: "model is required"},
		{name: "messages 不是数组", req: map[string]any{"model": "m", "messages": "x"},
			want: "messages must be a list"},
		{name: "messages 为空", req: map[string]any{"model": "m", "messages": []any{}},
			want: "messages must not be empty"},
		{name: "非法角色", req: map[string]any{"model": "m", "messages": []any{
			map[string]any{"role": "tool", "content": "x"}}},
			want: "must be user or assistant"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := MessagesToChat(tc.req)
			if err == nil {
				t.Fatal("应该报错")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息应包含 %q，实际 %q", tc.want, err.Error())
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 响应方向：chat -> messages
// ---------------------------------------------------------------------------

func TestChatToMessagesText(t *testing.T) {
	msg := ChatToMessages(map[string]any{
		"id":    "chatcmpl_1",
		"model": "deepseek-v4.1-flash",
		"choices": []any{map[string]any{
			"finish_reason": "stop",
			"message":       map[string]any{"role": "assistant", "content": "hello"},
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
	}, nil)
	if msg["id"] != "msg_chatcmpl_1" {
		t.Fatalf("id 应带 msg_ 前缀：%v", msg["id"])
	}
	if msg["type"] != "message" || msg["role"] != "assistant" {
		t.Fatalf("响应类型错误：%v", msg)
	}
	if msg["stop_reason"] != "end_turn" {
		t.Fatalf("stop 应映射成 end_turn：%v", msg["stop_reason"])
	}
	if _, has := msg["stop_sequence"]; !has || msg["stop_sequence"] != nil {
		t.Fatalf("stop_sequence 必须是 null：%v", msg["stop_sequence"])
	}
	content := anthAsSlice(t, msg["content"], "content")
	if len(content) != 1 {
		t.Fatalf("content 应只有一段文本，实际 %d", len(content))
	}
	block := anthAsMap(t, content[0], "content[0]")
	if block["type"] != "text" || block["text"] != "hello" {
		t.Fatalf("文本块错误：%v", block)
	}
}

func TestChatToMessagesToolUse(t *testing.T) {
	msg := ChatToMessages(map[string]any{
		"id":    "c2",
		"model": "m",
		"choices": []any{map[string]any{
			"finish_reason": "tool_calls",
			"message": map[string]any{
				"reasoning_content": "secret",
				"content":           "hello",
				"tool_calls": []any{map[string]any{
					"id": "call_1", "type": "function",
					"function": map[string]any{"name": "Bash", "arguments": `{"cmd":"ls"}`},
				}},
			},
		}},
	}, nil)
	content := anthAsSlice(t, msg["content"], "content")
	if len(content) != 3 {
		t.Fatalf("content 应有 thinking/text/tool_use 三段，实际 %d", len(content))
	}
	if anthAsMap(t, content[0], "content[0]")["type"] != "thinking" {
		t.Fatalf("reasoning_content 应成为首个 thinking 块：%v", content[0])
	}
	if anthAsMap(t, content[1], "content[1]")["type"] != "text" {
		t.Fatalf("text 块位置错误：%v", content[1])
	}
	tool := anthAsMap(t, content[2], "content[2]")
	if tool["type"] != "tool_use" || tool["id"] != "call_1" || tool["name"] != "Bash" {
		t.Fatalf("tool_use 块错误：%v", tool)
	}
	if input := anthAsMap(t, tool["input"], "tool.input"); input["cmd"] != "ls" {
		t.Fatalf("arguments 未解析成 input：%v", input)
	}
	if msg["stop_reason"] != "tool_use" {
		t.Fatalf("tool_calls 应映射成 tool_use：%v", msg["stop_reason"])
	}
}

func TestChatToMessagesStopReason(t *testing.T) {
	cases := map[string]string{
		"length":         "max_tokens",
		"tool_calls":     "tool_use",
		"function_call":  "tool_use",
		"content_filter": "refusal",
		"stop":           "end_turn",
		"":               "end_turn",
	}
	for finish, want := range cases {
		t.Run(finish, func(t *testing.T) {
			msg := ChatToMessages(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": finish,
					"message":       map[string]any{"content": "x"},
				}},
			}, nil)
			if msg["stop_reason"] != want {
				t.Fatalf("finish_reason=%q 应映射成 %q，实际 %v", finish, want, msg["stop_reason"])
			}
		})
	}
}

func TestChatToMessagesUsage(t *testing.T) {
	msg := ChatToMessages(map[string]any{
		"choices": []any{map[string]any{
			"finish_reason": "stop",
			"message":       map[string]any{"content": "x"},
		}},
		"usage": map[string]any{
			"prompt_tokens": 10, "completion_tokens": 5,
			"prompt_cache_hit_tokens": 4, "prompt_cache_write_tokens": 2,
		},
	}, nil)
	usage := anthAsMap(t, msg["usage"], "usage")
	if usage["input_tokens"] != 4 {
		t.Fatalf("input_tokens 应是未缓存输入（10-4-2），实际 %v", usage["input_tokens"])
	}
	if usage["output_tokens"] != 5 {
		t.Fatalf("output_tokens 错误：%v", usage["output_tokens"])
	}
	if usage["cache_read_input_tokens"] != 4 || usage["cache_creation_input_tokens"] != 2 {
		t.Fatalf("缓存字段映射错误：%v", usage)
	}
	// 没有任何 usage 时也必须给出完整的四字段零值。
	empty := ChatToMessages(map[string]any{"choices": []any{}}, nil)
	emptyUsage := anthAsMap(t, empty["usage"], "usage")
	for _, key := range []string{"input_tokens", "output_tokens",
		"cache_read_input_tokens", "cache_creation_input_tokens"} {
		if emptyUsage[key] != 0 {
			t.Fatalf("空 usage 的 %s 应为 0：%v", key, emptyUsage[key])
		}
	}
}

// ---------------------------------------------------------------------------
// 流式
// ---------------------------------------------------------------------------

func TestStreamMessagesTextDeltas(t *testing.T) {
	state := &MessagesStreamState{Model: "m"}
	events := make([]map[string]any, 0, 16)
	for _, chunk := range []string{
		`data: {"id":"chatcmpl_2","model":"upstream-m","choices":[{"delta":{"content":"hel"}}]}` + "\n\n",
		`data: {"id":"chatcmpl_2","model":"upstream-m","choices":[{"delta":{"content":"lo"}}]}` + "\n\n",
		`data: {"id":"chatcmpl_2","model":"upstream-m","choices":[{"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}` + "\n\n",
		"data: [DONE]\n\n",
	} {
		frames, err := StreamMessagesEvents([]byte(chunk), state)
		if err != nil {
			t.Fatalf("流式转换失败：%v", err)
		}
		events = append(events, anthDecodeEvents(t, frames)...)
	}
	names := anthEventNames(events)
	if names[0] != "message_start" {
		t.Fatalf("首个事件应是 message_start：%v", names)
	}
	if names[len(names)-1] != "message_stop" {
		t.Fatalf("末尾事件应是 message_stop：%v", names)
	}
	if names[len(names)-2] != "message_delta" {
		t.Fatalf("message_stop 之前应是 message_delta：%v", names)
	}
	start := anthPickEvents(events, "message_start")[0]
	message := anthAsMap(t, start["message"], "message_start.message")
	if message["id"] != "msg_chatcmpl_2" {
		t.Fatalf("message id 错误：%v", message["id"])
	}
	if message["model"] != "upstream-m" {
		t.Fatalf("chunk 的 model 应覆盖请求侧 model：%v", message["model"])
	}
	if len(anthAsSlice(t, message["content"], "content")) != 0 {
		t.Fatal("message_start 的 content 应为空数组")
	}

	var text strings.Builder
	for _, ev := range anthPickEvents(events, "content_block_delta") {
		delta := anthAsMap(t, ev["delta"], "delta")
		if delta["type"] != "text_delta" {
			t.Fatalf("应是 text_delta：%v", delta)
		}
		text.WriteString(delta["text"].(string))
	}
	if text.String() != "hello" {
		t.Fatalf("文本增量未拼出 hello：%q", text.String())
	}
	if stops := anthPickEvents(events, "content_block_stop"); len(stops) != 1 {
		t.Fatalf("文本块应只关闭一次：%v", stops)
	}
	delta := anthPickEvents(events, "message_delta")[0]
	if anthAsMap(t, delta["delta"], "delta")["stop_reason"] != "end_turn" {
		t.Fatalf("stop_reason 错误：%v", delta["delta"])
	}
	usage := anthAsMap(t, delta["usage"], "usage")
	if anthInt(t, usage["input_tokens"]) != 2 || anthInt(t, usage["output_tokens"]) != 2 {
		t.Fatalf("流式 usage 未映射：%v", usage)
	}
	if !state.Finished {
		t.Fatal("收到 [DONE] 后状态应标记完成")
	}
}

func TestStreamMessagesToolInputJSON(t *testing.T) {
	state := &MessagesStreamState{Model: "m"}
	frames, err := StreamMessagesEvents([]byte(
		`data: {"id":"chatcmpl_3","model":"m","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"Bash","arguments":"{\"cmd\":"}}]}}]}`+"\n\n"+
			`data: {"id":"chatcmpl_3","model":"m","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n"), state)
	if err != nil {
		t.Fatalf("流式转换失败：%v", err)
	}
	events := anthDecodeEvents(t, frames)

	start := anthPickEvents(events, "content_block_start")[0]
	block := anthAsMap(t, start["content_block"], "content_block")
	if block["type"] != "tool_use" || block["id"] != "call_1" || block["name"] != "Bash" {
		t.Fatalf("tool_use 块错误：%v", block)
	}
	if len(anthAsMap(t, block["input"], "input")) != 0 {
		t.Fatalf("tool_use 起始的 input 应为空对象：%v", block["input"])
	}
	var partial strings.Builder
	for _, ev := range anthPickEvents(events, "content_block_delta") {
		delta := anthAsMap(t, ev["delta"], "delta")
		if delta["type"] != "input_json_delta" {
			t.Fatalf("应是 input_json_delta：%v", delta)
		}
		partial.WriteString(delta["partial_json"].(string))
	}
	if partial.String() != `{"cmd":"ls"}` {
		t.Fatalf("分片 JSON 未拼回原样：%q", partial.String())
	}

	// 没有 [DONE]：由 StreamMessagesDone 收尾。
	done, err := StreamMessagesDone(state)
	if err != nil {
		t.Fatalf("收尾失败：%v", err)
	}
	tail := anthDecodeEvents(t, done)
	tailNames := anthEventNames(tail)
	if strings.Join(tailNames, ",") != "content_block_stop,message_delta,message_stop" {
		t.Fatalf("收尾事件序列错误：%v", tailNames)
	}
	if stop := anthInt(t, anthAsMap(t, anthPickEvents(tail, "content_block_stop")[0], "stop")["index"]); stop != 0 {
		t.Fatalf("工具块索引应为 0：%v", stop)
	}
	if anthAsMap(t, anthPickEvents(tail, "message_delta")[0]["delta"], "delta")["stop_reason"] != "tool_use" {
		t.Fatalf("finish_reason=tool_calls 应映射成 tool_use")
	}
}

func TestStreamMessagesBlockIndexes(t *testing.T) {
	// thinking -> text -> tool_use 三段，索引必须 0/1/2 且只有一段是开着的。
	state := &MessagesStreamState{Model: "m"}
	frames, err := StreamMessagesEvents([]byte(
		`data: {"id":"c","model":"m","choices":[{"delta":{"reasoning_content":"hmm"}}]}`+"\n\n"+
			`data: {"id":"c","model":"m","choices":[{"delta":{"content":"42"}}]}`+"\n\n"+
			`data: {"id":"c","model":"m","choices":[{"delta":{"tool_calls":[{"index":0,"id":"t1","function":{"name":"Read","arguments":"{}"}}]}}]}`+"\n\n"+
			`data: {"id":"c","model":"m","choices":[{"finish_reason":"tool_calls","delta":{}}]}`+"\n\n"+
			"data: [DONE]\n\n"), state)
	if err != nil {
		t.Fatalf("流式转换失败：%v", err)
	}
	events := anthDecodeEvents(t, frames)

	starts := anthPickEvents(events, "content_block_start")
	if len(starts) != 3 {
		t.Fatalf("应有 3 个 content_block_start，实际 %d", len(starts))
	}
	wantTypes := []string{"thinking", "text", "tool_use"}
	for i, start := range starts {
		if idx := anthInt(t, start["index"]); idx != i {
			t.Fatalf("第 %d 个块索引应为 %d，实际 %v", i, i, idx)
		}
		if typ := anthAsMap(t, start["content_block"], "content_block")["type"]; typ != wantTypes[i] {
			t.Fatalf("第 %d 个块类型应为 %s，实际 %v", i, wantTypes[i], typ)
		}
	}
	stopIdx := make([]int, 0, 3)
	for _, ev := range anthPickEvents(events, "content_block_stop") {
		stopIdx = append(stopIdx, anthInt(t, ev["index"]))
	}
	if len(stopIdx) != 3 || stopIdx[0] != 0 || stopIdx[1] != 1 || stopIdx[2] != 2 {
		t.Fatalf("块关闭顺序错误：%v", stopIdx)
	}

	var thinking strings.Builder
	for _, ev := range anthPickEvents(events, "content_block_delta") {
		delta := anthAsMap(t, ev["delta"], "delta")
		if delta["type"] == "thinking_delta" {
			thinking.WriteString(delta["thinking"].(string))
		}
	}
	if thinking.String() != "hmm" {
		t.Fatalf("thinking_delta 未拼出内容：%q", thinking.String())
	}
}

func TestStreamMessagesDoneIdempotent(t *testing.T) {
	state := &MessagesStreamState{Model: "m"}
	if _, err := StreamMessagesEvents([]byte(
		`data: {"id":"c","model":"m","choices":[{"delta":{"content":"x"}}]}`+"\n\n"+
			"data: [DONE]\n\n"), state); err != nil {
		t.Fatalf("流式转换失败：%v", err)
	}
	again, err := StreamMessagesDone(state)
	if err != nil {
		t.Fatalf("重复收尾不应报错：%v", err)
	}
	if len(again) != 0 {
		t.Fatalf("已完成的流不应再输出事件：%v", anthEventNames(anthDecodeEvents(t, again)))
	}
	// 后续 chunk 也必须被忽略，不能出现第二个 message_stop。
	more, err := StreamMessagesEvents([]byte(
		`data: {"id":"c","model":"m","choices":[{"delta":{"content":"y"}}]}`+"\n\n"), state)
	if err != nil {
		t.Fatalf("完成后继续喂数据不应报错：%v", err)
	}
	if len(more) != 0 {
		t.Fatalf("已完成的流不应再输出事件：%v", anthEventNames(anthDecodeEvents(t, more)))
	}
}

func TestStreamMessagesDoneOnEmptyStream(t *testing.T) {
	state := &MessagesStreamState{Model: "m"}
	frames, err := StreamMessagesDone(state)
	if err != nil {
		t.Fatalf("空流收尾失败：%v", err)
	}
	events := anthDecodeEvents(t, frames)
	names := anthEventNames(events)
	if strings.Join(names, ",") != "message_start,message_delta,message_stop" {
		t.Fatalf("空流收尾序列错误：%v", names)
	}
	if !strings.HasPrefix(state.MessageID, "msg_") {
		t.Fatalf("应生成 msg_ 前缀的 id：%v", state.MessageID)
	}
	usage := anthAsMap(t, anthPickEvents(events, "message_delta")[0]["usage"], "usage")
	if anthInt(t, usage["input_tokens"]) != 0 || anthInt(t, usage["output_tokens"]) != 0 {
		t.Fatalf("空流 usage 应为 0：%v", usage)
	}
}

func TestStreamMessagesPingIgnored(t *testing.T) {
	state := &MessagesStreamState{Model: "m"}
	frames, err := StreamMessagesEvents([]byte(
		": ping\n\n"+
			"event: ping\ndata: {\"type\":\"ping\"}\n\n"+
			`data: {"id":"c","model":"m","choices":[{"delta":{"content":"x"}}]}`+"\n\n"), state)
	if err != nil {
		t.Fatalf("流式转换失败：%v", err)
	}
	events := anthDecodeEvents(t, frames)
	if names := anthEventNames(events); names[0] != "message_start" {
		t.Fatalf("心跳行不应产生事件：%v", names)
	}
	// 心跳帧没有 choices，不应产生内容块。
	if starts := anthPickEvents(events, "content_block_start"); len(starts) != 1 {
		t.Fatalf("应只有文本块一个 start，实际 %d", len(starts))
	}
}

func TestStreamMessagesError(t *testing.T) {
	state := &MessagesStreamState{Model: "m"}
	frames, err := StreamMessagesEvents([]byte(`data: {"error":{"message":"boom"}}`+"\n\n"), state)
	if err != nil {
		t.Fatalf("流式转换失败：%v", err)
	}
	events := anthDecodeEvents(t, frames)
	if len(events) != 1 || events[0]["type"] != "error" {
		t.Fatalf("应只输出一个 error 事件：%v", anthEventNames(events))
	}
	inner := anthAsMap(t, events[0]["error"], "error")
	if inner["type"] != "api_error" || inner["message"] != "boom" {
		t.Fatalf("错误信封内容错误：%v", inner)
	}
	// 失败后不再补 message_start / message_stop。
	rest, err := StreamMessagesDone(state)
	if err != nil {
		t.Fatalf("失败后收尾不应报错：%v", err)
	}
	if len(rest) != 0 {
		t.Fatalf("失败后不应再输出事件：%v", anthEventNames(anthDecodeEvents(t, rest)))
	}
	if state.Finished {
		t.Fatal("失败流不应标记为正常完成")
	}
}

func TestStreamMessagesUsageBeforeChoices(t *testing.T) {
	// 上游最后一帧只带 usage（没有 choices）：仍必须记进 message_delta。
	state := &MessagesStreamState{Model: "m"}
	frames, err := StreamMessagesEvents([]byte(
		`data: {"id":"c","model":"m","choices":[{"delta":{"content":"x"}}]}`+"\n\n"+
			`data: {"id":"c","model":"m","usage":{"prompt_tokens":7,"completion_tokens":3}}`+"\n\n"+
			"data: [DONE]\n\n"), state)
	if err != nil {
		t.Fatalf("流式转换失败：%v", err)
	}
	usage := anthAsMap(t, anthPickEvents(anthDecodeEvents(t, frames), "message_delta")[0]["usage"], "usage")
	if anthInt(t, usage["input_tokens"]) != 7 || anthInt(t, usage["output_tokens"]) != 3 {
		t.Fatalf("usage 帧被漏掉了：%v", usage)
	}
}

// ---------------------------------------------------------------------------
// count_tokens / 错误信封 / 路径判定
// ---------------------------------------------------------------------------

func TestCountTokensMessages(t *testing.T) {
	got := CountTokensMessages(map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": "你好 hello"},
		},
	})
	tokens, ok := got["input_tokens"].(int)
	if !ok {
		t.Fatalf("应返回 input_tokens 整数：%v", got)
	}
	// "你好 hello"：2 个 CJK 各记 1，余下 6 个字符按 3.6 折算成 1。
	if tokens != 3 {
		t.Fatalf("估算应为 3，实际 %d", tokens)
	}

	// 工具定义也计入估算，且 CJK 系数一致。
	withTools := CountTokensMessages(map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools": []any{map[string]any{"name": "Bash",
			"input_schema": map[string]any{"type": "object"}}},
	})
	if withTools["input_tokens"].(int) <= tokens {
		t.Fatalf("工具定义应额外贡献 token：base=%d withTools=%v", tokens, withTools)
	}
	if withTools["input_tokens"].(int) == 0 {
		t.Fatalf("带工具时估算不应为 0：%v", withTools)
	}

	// 不合法请求返回 400 错误信封。
	bad := CountTokensMessages(map[string]any{"model": "m", "messages": []any{}})
	if bad["type"] != "error" {
		t.Fatalf("非法请求应返回错误信封：%v", bad)
	}
	inner := anthAsMap(t, bad["error"], "error")
	if inner["type"] != "invalid_request_error" {
		t.Fatalf("错误类型错误：%v", inner["type"])
	}
}

func TestEstimateTokensAnthropic(t *testing.T) {
	cases := map[string]int{
		"":        0,
		"hello":   1,
		"你好":      3, // 2 个 CJK + 至少 1
		"1234567": 1, // 7/3.6 = 1
	}
	for text, want := range cases {
		if got := estimateTokensAnthropic(text); got != want {
			t.Fatalf("%q 估算应为 %d，实际 %d", text, want, got)
		}
	}
}

func TestAnthropicErrorObj(t *testing.T) {
	cases := map[int]string{
		400: "invalid_request_error",
		422: "invalid_request_error",
		401: "authentication_error",
		403: "permission_error",
		404: "not_found_error",
		429: "rate_limit_error",
		500: "api_error",
		502: "api_error",
		503: "overloaded_error",
		529: "overloaded_error",
	}
	for status, want := range cases {
		obj := AnthropicErrorObj(status, "boom")
		if obj["type"] != "error" {
			t.Fatalf("status=%d 外层 type 应为 error：%v", status, obj)
		}
		inner := anthAsMap(t, obj["error"], "error")
		if inner["type"] != want {
			t.Fatalf("status=%d 应映射成 %s，实际 %v", status, want, inner["type"])
		}
		if inner["message"] != "boom" {
			t.Fatalf("status=%d 消息被改写：%v", status, inner["message"])
		}
	}
	// 空消息回退到默认文案。
	if msg := anthAsMap(t, AnthropicErrorObj(500, "")["error"], "error")["message"]; msg != "upstream error" {
		t.Fatalf("空消息应回退默认文案：%v", msg)
	}
}

func TestMessagesPaths(t *testing.T) {
	messagesPaths := []string{"/v1/messages", "/messages", "/v1/messages?beta=true"}
	for _, path := range messagesPaths {
		if !IsMessagesPath(path) {
			t.Fatalf("%q 应判定为 messages 路径", path)
		}
	}
	countPaths := []string{"/v1/messages/count_tokens", "/messages/count_tokens"}
	for _, path := range countPaths {
		if !IsMessagesCountTokensPath(path) {
			t.Fatalf("%q 应判定为 count_tokens 路径", path)
		}
	}
	// count_tokens 不能被当成普通 messages，反之亦然。
	if IsMessagesPath("/v1/messages/count_tokens") {
		t.Fatal("count_tokens 不应判定为 messages")
	}
	if IsMessagesCountTokensPath("/v1/messages") {
		t.Fatal("messages 不应判定为 count_tokens")
	}
	for _, path := range []string{"/v1/chat/completions", "/messages/", "", "/v2/messages"} {
		if IsMessagesPath(path) || IsMessagesCountTokensPath(path) {
			t.Fatalf("%q 不应命中任何 messages 路由", path)
		}
	}
}
