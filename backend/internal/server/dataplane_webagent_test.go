package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"muxpool2api/backend/internal/webagent"
)

// useFakeWebSearch 在测试期间替换搜索引擎并放行 httptest 的 127.0.0.1。
func useFakeWebSearch(t *testing.T) {
	t.Helper()
	old := webAgentTestOptions
	webAgentTestOptions = func(o *webagent.Options) {
		o.AllowPrivate = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
		o.Engines = []webagent.Engine{{
			Name: "fake",
			Search: func(ctx context.Context, client *http.Client, query string, n int) ([]webagent.Result, error) {
				return []webagent.Result{{
					Title:   "Go docs",
					URL:     "https://go.dev/doc/",
					Snippet: "The Go programming language",
				}}, nil
			},
		}}
	}
	t.Cleanup(func() { webAgentTestOptions = old })
}

func runResponsesWebAgent(t *testing.T, dp *DataPlane, payload string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		t.Fatalf("bad payload: %v", err)
	}
	httpReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	handled := dp.responsesWebAgent(rec, httpReq, req, &apiKeyRecord{Realm: "intl"}, nil)
	return rec, handled
}

// TestResponsesWebAgentSettingOffDoesNotIntercept 验证 local_web_tools 关闭时
// responsesWebAgent 不接管、不调用上游，留给原 responsesCore 流程处理。
func TestResponsesWebAgentSettingOffDoesNotIntercept(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()
	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	payload := `{"model":"hy4-preview","input":"what is go","tools":[{"type":"web_search"}],"stream":false}`

	rec, handled := runResponsesWebAgent(t, dp, payload)
	if handled {
		t.Fatal("settings 缺省关闭时应返回 false，不应接管")
	}
	if rec.Body.Len() != 0 || calls.Load() != 0 {
		t.Fatalf("关闭时不应写响应或调用上游: body=%q calls=%d", rec.Body.String(), calls.Load())
	}

	// 显式写 false 也一样。
	if err := dp.settings.Merge(map[string]any{"local_web_tools": false}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if rec2, handled2 := runResponsesWebAgent(t, dp, payload); handled2 || rec2.Body.Len() != 0 {
		t.Fatal("local_web_tools=false 时不应接管")
	}

	// 打开开关，但请求没有声明 web 工具：仍然不接管。
	if err := dp.settings.Merge(map[string]any{"local_web_tools": true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	plain := `{"model":"hy4-preview","input":"hi"}`
	if rec3, handled3 := runResponsesWebAgent(t, dp, plain); handled3 || rec3.Body.Len() != 0 {
		t.Fatal("没有 web 工具的请求不应被 webagent 接管")
	}
	if calls.Load() != 0 {
		t.Fatalf("以上路径都不应调用上游，calls=%d", calls.Load())
	}
}

// TestResponsesWebAgentMultiRoundNonStream 验证：网关替换 tools、执行
// web_search、把结果回填为 role=tool 并续写，最终返回带 citations 的响应，
// usage 为多轮累加。
func TestResponsesWebAgentMultiRoundNonStream(t *testing.T) {
	useFakeWebSearch(t)

	var mu sync.Mutex
	var bodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"id":"cmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_from_model","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"golang webagent test\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"cmpl-2","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"See [Go docs](https://go.dev/doc/) for details."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`)
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"local_web_tools": true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	payload := `{"model":"hy4-preview","input":"what is go","tools":[{"type":"web_search"}],"stream":false}`
	rec, handled := runResponsesWebAgent(t, dp, payload)
	if !handled {
		t.Fatal("local_web_tools 打开时应接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("上游调用次数 = %d，want 2（首轮 + 一次续写）", len(bodies))
	}

	// 首轮：tools 已被替换为网关自己的 function 定义。
	firstTools, _ := bodies[0]["tools"].([]any)
	foundSearch := false
	for _, rawTool := range firstTools {
		tool, _ := rawTool.(map[string]any)
		if tool == nil {
			continue
		}
		if tool["type"] != "function" {
			t.Fatalf("tools 里仍有非 function 的原生 web 工具: %+v", tool)
		}
		fn, _ := tool["function"].(map[string]any)
		if fn != nil && fn["name"] == "web_search" {
			foundSearch = true
			params, _ := fn["parameters"].(map[string]any)
			props, _ := params["properties"].(map[string]any)
			if _, ok := props["query"]; !ok {
				t.Fatalf("web_search 定义缺少 query 参数: %+v", fn)
			}
		}
	}
	if !foundSearch {
		t.Fatalf("首轮上游没有收到网关的 web_search 定义: %+v", firstTools)
	}
	if stream, _ := bodies[0]["stream"].(bool); stream {
		t.Fatal("多轮续写的上游调用必须是 stream=false")
	}

	// 第二轮：assistant(tool_calls) + role=tool 已回填，且 tool_call_id 对齐。
	msgs, _ := bodies[1]["messages"].([]any)
	var sawAssistant, sawTool bool
	var toolCallID string
	for _, rawMsg := range msgs {
		msg, _ := rawMsg.(map[string]any)
		if msg == nil {
			continue
		}
		switch msg["role"] {
		case "assistant":
			if calls, ok := msg["tool_calls"].([]any); ok && len(calls) > 0 {
				sawAssistant = true
				first, _ := calls[0].(map[string]any)
				toolCallID, _ = first["id"].(string)
			}
		case "tool":
			sawTool = true
			if got, _ := msg["tool_call_id"].(string); got != toolCallID {
				t.Errorf("tool_call_id = %q，assistant 的 id = %q", got, toolCallID)
			}
			if content, _ := msg["content"].(string); !strings.Contains(content, "Go docs") || !strings.Contains(content, "https://go.dev/doc/") {
				t.Errorf("role=tool 内容不是搜索结果: %q", content)
			}
		}
	}
	if !sawAssistant || !sawTool {
		t.Fatalf("第二轮 messages 缺少 assistant(tool_calls) 或 role=tool: %s", bodies[1]["messages"])
	}

	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if out["object"] != "response" {
		t.Fatalf("object = %v", out["object"])
	}
	usage, _ := out["usage"].(map[string]any)
	if usage["input_tokens"] != float64(30) || usage["output_tokens"] != float64(7) || usage["total_tokens"] != float64(37) {
		t.Fatalf("usage 应为两轮累加 (30/7/37)，实际 %+v", usage)
	}
	output, _ := out["output"].([]any)
	if len(output) == 0 {
		t.Fatalf("output 为空: %s", rec.Body.String())
	}
	foundAnnotation := false
	for _, rawItem := range output {
		item, _ := rawItem.(map[string]any)
		content, _ := item["content"].([]any)
		for _, rawPart := range content {
			part, _ := rawPart.(map[string]any)
			if part == nil {
				continue
			}
			anns, _ := part["annotations"].([]any)
			for _, rawAnn := range anns {
				ann, _ := rawAnn.(map[string]any)
				if ann != nil && ann["type"] == "url_citation" && ann["url"] == "https://go.dev/doc/" && ann["title"] == "Go docs" {
					foundAnnotation = true
					start, _ := ann["start_index"].(float64)
					end, _ := ann["end_index"].(float64)
					text, _ := part["text"].(string)
					runes := []rune(text)
					if int(end) > len(runes) || !strings.Contains(string(runes[int(start):int(end)]), "https://go.dev/doc/") {
						t.Errorf("citation 偏移不正确: start=%v end=%v text=%q", start, end, text)
					}
				}
			}
		}
	}
	if !foundAnnotation {
		t.Fatalf("最终响应缺少 url_citation annotation: %s", rec.Body.String())
	}
}

// TestResponsesWebAgentStreamSynthesized 验证流式请求：上游按非流式跑多轮，
// 网关合成 Responses SSE（含 web_search_call 生命周期与 citations、累计 usage）。
func TestResponsesWebAgentStreamSynthesized(t *testing.T) {
	useFakeWebSearch(t)

	var sawStream atomic.Bool
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if stream, _ := body["stream"].(bool); stream {
			sawStream.Store(true)
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"id":"cmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"golang webagent test\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"cmpl-2","choices":[{"index":0,"message":{"role":"assistant","content":"See [Go docs](https://go.dev/doc/) for details."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`)
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"local_web_tools": true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	payload := `{"model":"hy4-preview","input":"what is go","tools":[{"type":"web_search"}],"stream":true}`
	rec, handled := runResponsesWebAgent(t, dp, payload)
	if !handled {
		t.Fatal("流式请求应被接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if sawStream.Load() {
		t.Fatal("网关内部多轮调用不应向上游请求 stream=true")
	}
	if calls.Load() != 2 {
		t.Fatalf("上游调用次数 = %d, want 2", calls.Load())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"event: response.created",
		"event: response.output_text.delta",
		"event: response.web_search_call.completed",
		"event: response.completed",
		`"url_citation"`,
		"https://go.dev/doc/",
		`"input_tokens":30`,
		`"output_tokens":7`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("SSE 缺少 %q:\n%s", want, body)
		}
	}
	if !strings.Contains(body, `"query":"golang webagent test"`) {
		t.Errorf("SSE 缺少 web_search_call 的 query:\n%s", body)
	}
}

// TestResponsesWebAgentDropsToolsAfterMaxRounds 验证轮数用尽后：去掉网关的
// web 工具定义、追加固定 system 提示，再让模型用已有结果收尾。
func TestResponsesWebAgentDropsToolsAfterMaxRounds(t *testing.T) {
	useFakeWebSearch(t)
	t.Setenv("MUXPOOL2API_MAX_WEB_ROUNDS", "0")

	var mu sync.Mutex
	var bodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"id":"cmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"golang webagent test\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"cmpl-2","choices":[{"index":0,"message":{"role":"assistant","content":"Based on what I already have."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`)
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"local_web_tools": true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	rec, handled := runResponsesWebAgent(t, dp, `{"model":"hy4-preview","input":"what is go","tools":[{"type":"web_search"}],"stream":false}`)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("上游调用次数 = %d, want 2", len(bodies))
	}
	if tools, _ := bodies[1]["tools"].([]any); len(tools) != 0 {
		t.Fatalf("轮数用尽后应移除网关 web 工具定义，仍有: %+v", tools)
	}
	msgs, _ := bodies[1]["messages"].([]any)
	last, _ := msgs[len(msgs)-1].(map[string]any)
	if last["role"] != "system" || !strings.Contains(last["content"].(string), "The web tools are no longer available.") {
		t.Fatalf("最后一条应为固定的 system 收尾提示: %+v", last)
	}
}
