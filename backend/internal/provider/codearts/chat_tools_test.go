package codearts

import "testing"

func TestBuildChatBodyNormalizesToolsAndLegacyFunctions(t *testing.T) {
	// 1. 裸工具定义 + Python 风格 schema 类型应被 NormalizeTools 正确清洗。
	payload := map[string]any{
		"model": "GLM-5.2",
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
			map[string]any{
				"type":     "function",
				"function": map[string]any{"name": "bad name with spaces"},
			},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	body, err := BuildChatBody(payload, "sess-1")
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("期望规范化后保留 1 个合法工具，得到 %#v", body["tools"])
	}
	tool0 := tools[0].(map[string]any)
	if tool0["type"] != "function" {
		t.Fatalf("裸工具未包装为 type=function: %#v", tool0)
	}
	fn := tool0["function"].(map[string]any)
	params := fn["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("dict 未归一化为 object: %#v", params)
	}
	if params["properties"].(map[string]any)["path"].(map[string]any)["type"] != "string" {
		t.Fatalf("str 未归一化为 string: %#v", params)
	}

	// 2. 根级 legacy functions 应自动转换为 tools。
	legacy := map[string]any{
		"model": "GLM-5.2",
		"functions": []any{
			map[string]any{"name": "ping", "description": "健康检查"},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	body2, err := BuildChatBody(legacy, "sess-2")
	if err != nil {
		t.Fatalf("BuildChatBody(legacy): %v", err)
	}
	if _, exists := body2["functions"]; exists {
		t.Fatalf("转换后不应保留 functions 键: %#v", body2)
	}
	tools2, ok := body2["tools"].([]any)
	if !ok || len(tools2) != 1 {
		t.Fatalf("legacy functions 未转为 tools: %#v", body2["tools"])
	}
}
