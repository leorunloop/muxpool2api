package protocol

import "testing"

func TestNormalizeChatMessagesImages(t *testing.T) {
	msgs := []any{
		map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "看图"},
				map[string]any{"type": "input_image", "image_url": "data:image/png;base64,QUJD", "detail": "high"},
				map[string]any{
					"type": "image",
					"source": map[string]any{
						"type":       "base64",
						"media_type": "image/jpeg",
						"data":       "QUJD",
					},
				},
				map[string]any{"type": "image_url", "image_url": "data:image/png;base64,REVG"},
			},
		},
	}

	got := NormalizeChatMessagesImages(msgs).([]any)
	parts, ok := got[0].(map[string]any)["content"].([]any)
	if !ok || len(parts) != 4 {
		t.Fatalf("parts 异常: %#v", got[0])
	}

	p1 := parts[1].(map[string]any)
	if p1["type"] != "image_url" {
		t.Fatalf("input_image 应归一为 image_url: %#v", p1)
	}
	img1 := p1["image_url"].(map[string]any)
	if img1["url"] != "data:image/png;base64,QUJD" || img1["detail"] != "high" {
		t.Fatalf("input_image 字段异常: %#v", img1)
	}

	p2 := parts[2].(map[string]any)
	img2 := p2["image_url"].(map[string]any)
	if p2["type"] != "image_url" || img2["url"] != "data:image/jpeg;base64,QUJD" {
		t.Fatalf("Anthropic image 块转换异常: %#v", p2)
	}

	p3 := parts[3].(map[string]any)
	img3 := p3["image_url"].(map[string]any)
	if p3["type"] != "image_url" || img3["url"] != "data:image/png;base64,REVG" {
		t.Fatalf("字符串形态 image_url 转换异常: %#v", p3)
	}
}
