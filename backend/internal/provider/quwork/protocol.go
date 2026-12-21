package quwork

import (
	"sort"
	"strings"

	"muxpool2api/backend/internal/protocol"
)

// ModelSpec 是内置的模型规格（按当前规范SEED_MODEL_SPECS）。
type ModelSpec struct {
	ID              string
	Name            string
	ContextLength   int
	MaxOutputTokens int
	SupportsVision  bool
	Family          string
	Adjustable      bool
}

// SeedModelSpecs 与 Python SEED_MODEL_SPECS 一致。
var SeedModelSpecs = []ModelSpec{
	{
		ID:              "deepseek-flash",
		Name:            "DeepSeek-V4.1-Flash",
		ContextLength:   1000000,
		MaxOutputTokens: 384000,
		SupportsVision:  true,
		Family:          "deepseek",
		Adjustable:      false,
	},
}

// SeedModels 是内置模型 ID 列表。
var SeedModels = []string{"deepseek-flash"}

// passthroughChatKeys 是 build_chat_body 透传的字段（按当前规范）。
var passthroughChatKeys = []string{
	"model", "messages", "tools", "tool_choice", "parallel_tool_calls",
	"temperature", "top_p", "max_tokens", "max_completion_tokens", "stop",
	"presence_penalty", "frequency_penalty", "response_format", "seed", "user",
	"n", "logprobs", "top_logprobs", "logit_bias", "reasoning_effort", "thinking",
}

func findSpec(id string) *ModelSpec {
	low := strings.ToLower(strings.TrimSpace(id))
	for i := range SeedModelSpecs {
		if strings.ToLower(SeedModelSpecs[i].ID) == low {
			return &SeedModelSpecs[i]
		}
	}
	return nil
}

// modelFamily 按当前规范model_family：返回 (family, adjustable)。
func modelFamily(id string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(id))
	if spec := findSpec(low); spec != nil {
		return spec.Family, spec.Adjustable
	}
	switch {
	case strings.HasPrefix(low, "deepseek"):
		return "deepseek", true
	case strings.HasPrefix(low, "glm"):
		return "glm", true
	case strings.HasPrefix(low, "qwen"):
		return "qwen", true
	case strings.HasPrefix(low, "kimi"):
		return "kimi", false
	case strings.HasPrefix(low, "minimax"):
		return "minimax", false
	case strings.HasPrefix(low, "doubao"):
		return "doubao", false
	}
	return "other", false
}

// normalizeThinking 按当前规范_normalize_thinking。
func normalizeThinking(body map[string]any) {
	effort := ""
	if v, ok := body["reasoning_effort"]; ok {
		if s, ok := v.(string); ok {
			effort = strings.ToLower(strings.TrimSpace(s))
		}
		delete(body, "reasoning_effort")
	}
	thinkingType := ""
	if v, ok := body["thinking"]; ok {
		switch t := v.(type) {
		case map[string]any:
			if s, ok := t["type"].(string); ok {
				thinkingType = strings.ToLower(strings.TrimSpace(s))
			}
		case bool:
			if t {
				thinkingType = "enabled"
			} else {
				thinkingType = "disabled"
			}
		case string:
			thinkingType = strings.ToLower(strings.TrimSpace(t))
		}
		delete(body, "thinking")
	}

	family, adjustable := modelFamily(str(body["model"]))
	if !adjustable {
		return
	}

	switch effort {
	case "off", "none", "disabled", "false", "0":
		body["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	if thinkingType == "disabled" {
		body["thinking"] = map[string]any{"type": "disabled"}
		return
	}

	switch effort {
	case "low", "medium", "high", "max", "xhigh":
		body["thinking"] = map[string]any{"type": "enabled"}
		if family == "deepseek" || family == "qwen" {
			if effort == "xhigh" {
				body["reasoning_effort"] = "high"
			} else {
				body["reasoning_effort"] = effort
			}
		}
		return
	}
	if thinkingType == "enabled" {
		body["thinking"] = map[string]any{"type": "enabled"}
	}
}

// BuildChatBody 把客户端请求体转成 QuWork 上游 chat 请求体（按当前规范build_chat_body）。
func BuildChatBody(payload map[string]any) (map[string]any, error) {
	if payload == nil {
		return nil, errBadRequest("请求体必须是 JSON 对象")
	}
	out := make(map[string]any, len(passthroughChatKeys)+2)
	for _, k := range passthroughChatKeys {
		if v, ok := payload[k]; ok && v != nil {
			out[k] = v
		}
	}
	if msgs, ok := out["messages"]; ok && msgs != nil {
		out["messages"] = protocol.NormalizeChatMessagesImages(msgs)
	}
	if strings.TrimSpace(str(out["model"])) == "" {
		out["model"] = SeedModels[0]
	}
	normalizeThinking(out)
	out["stream"] = true
	out["stream_options"] = map[string]any{"include_usage": true}
	return out, nil
}

// rawModelSupportsVision 从上游 /v1/models 原始对象推断视觉能力。
func rawModelSupportsVision(id string, raw map[string]any) bool {
	if raw != nil {
		for _, k := range []string{
			"supports_vision", "supportsVision", "vision",
			"supports_images", "supportsImages", "multimodal", "is_multimodal",
		} {
			if v, exists := raw[k]; exists && v != nil {
				if truthy(v) {
					return true
				}
			}
		}
		for _, k := range []string{"capabilities", "modalities", "input_modalities"} {
			switch v := raw[k].(type) {
			case map[string]any:
				if truthy(v["vision"]) || truthy(v["image"]) || truthy(v["images"]) || truthy(v["multimodal"]) {
					return true
				}
			case []any:
				for _, item := range v {
					s := strings.ToLower(strings.TrimSpace(str(item)))
					if s == "image" || s == "images" || s == "vision" || s == "multimodal" {
						return true
					}
				}
			}
		}
	}
	low := strings.ToLower(strings.TrimSpace(id))
	return strings.HasSuffix(low, "-vl") || strings.Contains(low, "-vl-") || strings.Contains(low, "vision")
}

// FormatModelEntry 按当前规范format_model_entry。
func FormatModelEntry(id string) map[string]any {
	return FormatModelEntryFromRaw(id, nil)
}

// FormatModelEntryFromRaw 构造模型条目，并保留上游 /v1/models 返回的视觉能力标记。
func FormatModelEntryFromRaw(id string, raw map[string]any) map[string]any {
	id = strings.TrimSpace(id)
	spec := findSpec(id)
	name := id
	supportsVision := false
	contextLength := 1000000
	maxOutputTokens := 128000
	family := "other"
	adjustable := false
	if spec != nil {
		if spec.Name != "" {
			name = spec.Name
		}
		supportsVision = spec.SupportsVision
		if spec.ContextLength > 0 {
			contextLength = spec.ContextLength
		}
		if spec.MaxOutputTokens > 0 {
			maxOutputTokens = spec.MaxOutputTokens
		}
		family = spec.Family
		adjustable = spec.Adjustable
	} else {
		family, adjustable = modelFamily(id)
		supportsVision = rawModelSupportsVision(id, raw)
	}
	out := map[string]any{
		"id":                  id,
		"object":              "model",
		"owned_by":            "quwork",
		"name":                name,
		"supports_vision":     supportsVision,
		"supports_tool_calls": true,
		"supports_reasoning":  true,
		"context_length":      contextLength,
		"max_output_tokens":   maxOutputTokens,
	}
	if adjustable {
		out["reasoning_can_disable"] = true
		if family == "deepseek" || family == "qwen" {
			out["reasoning_efforts"] = []string{"low", "medium", "high", "max"}
		} else {
			out["reasoning_efforts"] = []string{"enabled", "disabled"}
		}
	} else {
		out["reasoning_can_disable"] = false
	}
	return out
}

// FormatSeedModelEntries 返回内置模型条目（按 ID 排序）。
func FormatSeedModelEntries() []map[string]any {
	ids := append([]string(nil), SeedModels...)
	sort.Strings(ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, FormatModelEntry(id))
	}
	return out
}
