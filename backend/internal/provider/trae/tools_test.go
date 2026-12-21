package trae

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestBuildChatBodyToolsAndToolMessages(t *testing.T) {
	payload := map[string]any{
		"model":               "kimi-k3",
		"parallel_tool_calls": true,
		"tool_choice":         "auto",
		"tools": []any{
			map[string]any{
				"name":        "read_file",
				"description": "读取文件",
				"parameters": map[string]any{
					"type": "dict",
					"properties": map[string]any{
						"path": map[string]any{"type": "str"},
					},
				},
			},
		},
		"messages": []any{
			map[string]any{"role": "developer", "content": "遵守规则"},
			map[string]any{"role": "user", "content": "读取 go.mod"},
			map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "read_file",
							"arguments": `{"path":"go.mod"}`,
						},
					},
				},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": "call_1",
				"name":         "read_file",
				"content":      "module muxpool2api",
			},
		},
	}

	body, err := BuildChatBody(payload, "sess-tools")
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	if body["tool_choice"] != "auto" || body["parallel_tool_calls"] != true {
		t.Fatalf("tool_choice / parallel_tool_calls 未透传: %#v", body)
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v", body["tools"])
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "read_file" {
		t.Fatalf("裸函数未规范化包装: %#v", tools[0])
	}
	params := fn["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("schema type 未归一化为 object: %#v", params)
	}
	pathProp := params["properties"].(map[string]any)["path"].(map[string]any)
	if pathProp["type"] != "string" {
		t.Fatalf("str 未归一化为 string: %#v", pathProp)
	}

	msgs := body["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages len = %d", len(msgs))
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("developer 应映射为 system: %#v", msgs[0])
	}
	asst := msgs[2].(map[string]any)
	if asst["role"] != "assistant" || asst["tool_calls"] == nil {
		t.Fatalf("assistant.tool_calls 丢失: %#v", asst)
	}
	toolMsg := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_1" || toolMsg["name"] != "read_file" {
		t.Fatalf("tool 消息元数据丢失: %#v", toolMsg)
	}
}

func TestStreamToolCallsFinishReason(t *testing.T) {
	sse := "event: output\n" +
		`data: {"tool_calls":[{"index":0,"id":"call_t1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]}` + "\n\n" +
		"event: done\n" +
		`data: {"finish_reason":"stop"}` + "\n\n"

	s := NewStream(io.NopCloser(strings.NewReader(sse)), nil, nil, "kimi-k3", nil)
	if err := s.Preflight(); err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	lines := readAllStream(t, s)
	var finish string
	for _, line := range lines {
		if line == "[DONE]" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		for _, raw := range obj["choices"].([]any) {
			if fr, ok := raw.(map[string]any)["finish_reason"].(string); ok && fr != "" {
				finish = fr
			}
		}
	}
	if finish != "tool_calls" {
		t.Fatalf("带 tool_calls 的流 finish_reason = %q, want tool_calls", finish)
	}
}

func TestTraeModelsDeclareSupportsToolCalls(t *testing.T) {
	for _, e := range seedEntries() {
		if e["supports_tool_calls"] != true {
			t.Fatalf("seed 模型 %v 缺少 supports_tool_calls=true", e["id"])
		}
	}
	up := normalizeUpstreamModels([]map[string]any{{"name": "DeepSeek-V4-Flash-Official"}})
	if len(up) != 1 || up[0]["supports_tool_calls"] != true {
		t.Fatalf("upstream 模型缺少 supports_tool_calls=true: %#v", up)
	}
}
