package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// completionsToChatBody 把 legacy /v1/completions 请求体适配为 chat 请求体：
// prompt（string 或 string 数组）转成一条 user 消息，其余字段原样保留。
func completionsToChatBody(raw []byte) ([]byte, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("请求体不是合法 JSON: %w", err)
	}
	text, err := promptText(obj["prompt"])
	if err != nil {
		return nil, err
	}
	if _, ok := obj["messages"]; !ok {
		obj["messages"] = []any{map[string]any{"role": "user", "content": text}}
	}
	delete(obj, "prompt")
	body, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("请求体重新序列化失败: %w", err)
	}
	return body, nil
}

// promptText 把 legacy prompt 压成一段文本。
func promptText(v any) (string, error) {
	switch t := v.(type) {
	case nil:
		return "", errors.New("missing prompt")
	case string:
		return t, nil
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return "", errors.New("prompt 数组只能包含字符串")
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, "\n"), nil
	default:
		return "", errors.New("prompt 必须是字符串或字符串数组")
	}
}

// textCompletionID 把 chat completion id 换成 legacy cmpl- 前缀形态。
func textCompletionID(id string) string {
	if strings.HasPrefix(id, "chatcmpl-") {
		return "cmpl-" + strings.TrimPrefix(id, "chatcmpl-")
	}
	if id != "" {
		return id
	}
	return fmt.Sprintf("cmpl-%d", time.Now().UnixNano())
}

// chatToTextCompletion 把 chat.completion 响应封装成 legacy text_completion。
func chatToTextCompletion(payload []byte, fallbackModel string) ([]byte, error) {
	var chat map[string]any
	if err := json.Unmarshal(payload, &chat); err != nil {
		return nil, errors.New("上游响应不是合法 JSON")
	}
	out := map[string]any{
		"id":      textCompletionID(stringFieldOf(chat, "id")),
		"object":  "text_completion",
		"created": chat["created"],
		"model":   firstNonEmpty(stringFieldOf(chat, "model"), fallbackModel),
	}
	choices := make([]any, 0, 1)
	if rawChoices, ok := chat["choices"].([]any); ok {
		for _, item := range rawChoices {
			ch, ok := item.(map[string]any)
			if !ok {
				continue
			}
			text := ""
			if msg, ok := ch["message"].(map[string]any); ok {
				if v, ok := msg["content"].(string); ok {
					text = v
				}
			}
			choices = append(choices, map[string]any{
				"text":          text,
				"index":         ch["index"],
				"logprobs":      nil,
				"finish_reason": ch["finish_reason"],
			})
		}
	}
	out["choices"] = choices
	if usage, ok := chat["usage"]; ok {
		out["usage"] = usage
	}
	return json.Marshal(out)
}

// chatChunkToTextCompletion 把一帧 chat.completion.chunk 转成 legacy text_completion 帧。
func chatChunkToTextCompletion(data, fallbackModel string) (string, bool) {
	var chunk map[string]any
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return "", false
	}
	rawChoices, _ := chunk["choices"].([]any)
	out := make([]any, 0, len(rawChoices))
	for _, item := range rawChoices {
		ch, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text := ""
		if delta, ok := ch["delta"].(map[string]any); ok {
			if v, ok := delta["content"].(string); ok {
				text = v
			}
		}
		finish := ch["finish_reason"]
		if text == "" && finish == nil {
			continue
		}
		out = append(out, map[string]any{
			"text":          text,
			"index":         ch["index"],
			"logprobs":      nil,
			"finish_reason": finish,
		})
	}
	if len(out) == 0 {
		return "", false
	}
	frame := map[string]any{
		"id":      textCompletionID(stringFieldOf(chunk, "id")),
		"object":  "text_completion",
		"created": chunk["created"],
		"model":   firstNonEmpty(stringFieldOf(chunk, "model"), fallbackModel),
		"choices": out,
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// relayCompletionsStream 把上游 chat SSE 逐帧转成 legacy completions SSE。
func (d *DataPlane) relayCompletionsStream(w http.ResponseWriter, r *http.Request, resp *http.Response, model string, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	reader := newSSEReader(resp.Body)
	defer func() { _ = reader.Close() }()
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		_, data, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
			} else if !ctxDone(r.Context()) {
				rec.failOutcome(http.StatusBadGateway, "upstream stream interrupted: "+err.Error(), "upstream_aborted")
			} else {
				rec.abort("client_aborted")
			}
			sw.Finish()
			return
		}
		if strings.TrimSpace(data) == "[DONE]" {
			rec.succeed()
			sw.Finish()
			return
		}
		rec.observeChunk(data)
		frame, ok := chatChunkToTextCompletion(data, model)
		if !ok {
			continue
		}
		if werr := sw.WriteChunk(frame); werr != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

// stringFieldOf 读取 map 中的字符串字段（不 trim，保留上游原值）。
func stringFieldOf(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// 保证 io 包被引用（响应体读取错误类型）。
var _ = io.EOF
