package quwork

import "testing"

func TestQuWorkImageNormalizationAndRemoteVision(t *testing.T) {
	body, err := BuildChatBody(map[string]any{
		"model": "deepseek-flash",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_image", "image_url": "data:image/png;base64,QUJD"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildChatBody 失败: %v", err)
	}
	msgs := body["messages"].([]any)
	parts := msgs[0].(map[string]any)["content"].([]any)
	p0 := parts[0].(map[string]any)
	img := p0["image_url"].(map[string]any)
	if p0["type"] != "image_url" || img["url"] != "data:image/png;base64,QUJD" {
		t.Fatalf("QuWork 应归一化 input_image: %#v", p0)
	}

	// 动态模型保留上游视觉标记与 -vl 命名识别。
	e1 := FormatModelEntryFromRaw("custom-model", map[string]any{"id": "custom-model", "multimodal": true})
	if e1["supports_vision"] != true {
		t.Fatalf("multimodal=true 应标记 supports_vision=true: %#v", e1)
	}
	e2 := FormatModelEntryFromRaw("qwen3-vl", map[string]any{"id": "qwen3-vl"})
	if e2["supports_vision"] != true {
		t.Fatalf("-vl 模型应标记 supports_vision=true: %#v", e2)
	}
	e3 := FormatModelEntryFromRaw("qwen-max", map[string]any{"id": "qwen-max"})
	if e3["supports_vision"] != false {
		t.Fatalf("普通纯文本模型应为 supports_vision=false: %#v", e3)
	}
}
