package doubaowork

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestBuildChatBodyOmitsModelExtraParams 锁住一个上游兼容性约束：
// 网页版 Cookie 账户收到 option.model_config.model_extra_params 时会返回
// STREAM_ERROR 710020202 common invalid param，因此请求体绝不能带该字段。
func TestBuildChatBodyOmitsModelExtraParams(t *testing.T) {
	payload := map[string]any{
		"model":  "deepseek-v4-flash",
		"stream": true,
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	cfg := DefaultConfig()
	prep := Prepare(payload, cfg)
	raw, _, err := BuildChatBody(payload, prep.Model, buildBodyOptions{Config: cfg, Flatten: true, Effort: prep.Effort})
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	if strings.Contains(string(raw), "model_extra_params") {
		t.Fatalf("请求体不应包含 model_extra_params：%s", raw)
	}
	var body struct {
		Option struct {
			ModelConfig struct {
				ModelItemKey    string `json:"model_item_key"`
				ReasoningEffort int    `json:"reasoning_effort"`
			} `json:"model_config"`
		} `json:"option"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Option.ModelConfig.ModelItemKey == "" {
		t.Fatal("model_config.model_item_key 不能为空")
	}
}
