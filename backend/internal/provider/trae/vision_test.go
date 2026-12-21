package trae

import "testing"

func TestTraeImageNormalizationAndVisionDetection(t *testing.T) {
	body, err := BuildChatBody(map[string]any{
		"model": "kimi-k3",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_image", "image_url": "data:image/png;base64,QUJD"},
					map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": "image/webp",
							"data":       "QUJD",
						},
					},
				},
			},
		},
	}, "")
	if err != nil {
		t.Fatalf("BuildChatBody 失败: %v", err)
	}
	msgs := body["messages"].([]any)
	parts := msgs[0].(map[string]any)["content"].([]any)
	p0 := parts[0].(map[string]any)
	p1 := parts[1].(map[string]any)
	if p0["type"] != "image_url" || p0["image_url"].(map[string]any)["url"] != "data:image/png;base64,QUJD" {
		t.Fatalf("Trae 应归一化 input_image: %#v", p0)
	}
	if p1["type"] != "image_url" || p1["image_url"].(map[string]any)["url"] != "data:image/webp;base64,QUJD" {
		t.Fatalf("Trae 应归一化 Anthropic image: %#v", p1)
	}

	entries := normalizeUpstreamModels([]map[string]any{
		{"name": "model-a", "multimodal": true},
		{"name": "model-b", "input_modalities": []any{"text", "image"}},
		{"name": "kimi-k3"}, // 上游缺字段时走 seed 兜底
		{"name": "plain-text"},
	})
	if len(entries) != 4 {
		t.Fatalf("entries len = %d", len(entries))
	}
	if entries[0]["supports_vision"] != true || entries[1]["supports_vision"] != true || entries[2]["supports_vision"] != true {
		t.Fatalf("视觉模型识别异常: %#v", entries[:3])
	}
	if entries[3]["supports_vision"] != false {
		t.Fatalf("纯文本模型不应标记为视觉: %#v", entries[3])
	}
}
