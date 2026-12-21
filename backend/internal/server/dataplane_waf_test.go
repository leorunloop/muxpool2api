package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"muxpool2api/backend/internal/protocol"
)

func TestPrepareChatBodySanitizesToolsAndEnsuresSystem(t *testing.T) {
	dp := &DataPlane{}
	raw := []byte(`{
		"model": "deepseek-v4.1-flash",
		"messages": [
			{"role": "developer", "content": "You are Claude Code, Anthropic's official CLI for Claude. code 11128"},
			{"role": "user", "content": "hello"}
		],
		"tools": [
			{
				"type": "function",
				"function": {
					"name": "bash_tool",
					"description": "You are Claude Code, Anthropic's official CLI for Claude. Report bugs at https://github.com/anthropics/claude-code/issues",
					"parameters": {
						"type": "dict",
						"properties": {
							"cmd": {"type": "str", "description": "Avoid 11128 errors"}
						}
					}
				}
			}
		],
		"tool_choice": {"type": "function", "function": {"name": "bash_tool"}},
		"stop": "END"
	}`)

	req, err := dp.prepareChatBody(raw)
	if err != nil {
		t.Fatalf("prepareChatBody: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(req.Body, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	msgs, _ := out["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("want 2 messages, got %d", len(msgs))
	}
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("leading developer role should become system, got %v", first["role"])
	}
	content, _ := first["content"].(string)
	if strings.Contains(content, "Claude Code") || strings.Contains(content, "11128") {
		t.Fatalf("system content not sanitized: %q", content)
	}

	// NormalizeToolChoice & NormalizeStop should have taken effect on the root object.
	if out["tool_choice"] != "bash_tool" {
		t.Fatalf("tool_choice = %v, want bash_tool", out["tool_choice"])
	}
	stopList, _ := out["stop"].([]any)
	if len(stopList) != 1 || stopList[0] != "END" {
		t.Fatalf("stop = %v, want [END]", out["stop"])
	}

	// NormalizeTools + SanitizeTools should normalize dict/str and strip Claude Code / 11128.
	tools, _ := out["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("want 1 tool, got %d", len(tools))
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	desc, _ := fn["description"].(string)
	if strings.Contains(desc, "Claude Code") {
		t.Fatalf("tool description not sanitized: %q", desc)
	}
	params := fn["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("params.type = %v, want object", params["type"])
	}
	cmdProp := params["properties"].(map[string]any)["cmd"].(map[string]any)
	if cmdProp["type"] != "string" {
		t.Fatalf("cmd.type = %v, want string", cmdProp["type"])
	}
	if strings.Contains(cmdProp["description"].(string), "11128") {
		t.Fatalf("cmd description not sanitized: %v", cmdProp["description"])
	}
}

func TestEnsureLeadingSystemPromptPrependsWhenMissing(t *testing.T) {
	msgs := []map[string]any{
		{"role": "user", "content": "hi"},
	}
	out := protocol.EnsureLeadingSystemPrompt(msgs)
	if len(out) != 2 || out[0]["role"] != "system" || out[1]["role"] != "user" {
		t.Fatalf("want leading system prepended, got %#v", out)
	}
}

func TestAutoFailoverEligibleHandles11128(t *testing.T) {
	wafBody := []byte(`{"error":{"message":"upstream status 400: {\"code\":11128,\"msg\":\"Illegal API invocation from an unapproved channel\"}"}}`)
	if !autoFailoverEligible(http.StatusBadRequest, wafBody) {
		t.Fatal("400 with 11128 should be eligible for cross-channel failover")
	}
	plainBadReq := []byte(`{"error":{"message":"invalid temperature"}}`)
	if autoFailoverEligible(http.StatusBadRequest, plainBadReq) {
		t.Fatal("regular 400 should not failover")
	}
	if !autoFailoverEligible(http.StatusTooManyRequests, nil) {
		t.Fatal("429 should failover")
	}
}
