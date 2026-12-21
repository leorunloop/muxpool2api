package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/webagent"
)

// webAgentTestOptions 只供包内测试注入（例如放行 httptest 的 127.0.0.1 网段、
// 注入假搜索引擎）。生产路径保持 nil。
var webAgentTestOptions func(*webagent.Options)

// localWebToolsEnabled 读取 settings.json 的 local_web_tools 开关。
// 每次请求都读，开关切换下一请求即生效；缺省为关闭（与 Python 一致）。
func (d *DataPlane) localWebToolsEnabled() bool {
	if d == nil || d.settings == nil {
		return false
	}
	data, err := d.settings.Load()
	if err != nil {
		return false
	}
	raw, ok := data["local_web_tools"]
	if !ok {
		return false
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil {
		return false
	}
	return enabled
}

type webAgentAction struct {
	Query string
	URL   string
	Fetch bool
}

func webAgentActionFromCall(c webagent.InternalCall) webAgentAction {
	if c.Name == webagent.FetchToolName {
		return webAgentAction{URL: webagent.URLFromCall(c), Fetch: true}
	}
	return webAgentAction{Query: webagent.QueryFromCall(c)}
}

// responsesWebAgent 在 settings.local_web_tools 打开、且请求声明了
// web_search / web_fetch 时接管 /v1/responses：
//
//   - 把请求 tools 里客户端宣告的 web 工具替换为网关自己的 function 定义；
//   - 调用上游，遇到 web_search / web_fetch tool_calls 就在网关本地执行，
//     把结果作为 role=tool 消息回填并续写，直到模型给出最终回答或轮数用尽；
//   - 累加每一轮的 usage 后记账；
//   - 非流式返回带 url_citation annotations 的 Responses 对象；流式则用最终
//     chat completion 经 protocol.StreamResponsesEvents 合成一套完整 SSE。
//
// 返回 false 表示本请求不适用，调用方应继续原来的 responsesCore 流程。
func (d *DataPlane) responsesWebAgent(w http.ResponseWriter, r *http.Request, req map[string]any, record *apiKeyRecord, pinned *core.Account) bool {
	if !d.localWebToolsEnabled() {
		return false
	}
	if req == nil || protocol.IsCompactionRequest(req) {
		return false
	}
	rawTools := []any{}
	if tools, ok := req["tools"].([]any); ok {
		rawTools = append(rawTools, tools...)
	}
	rawTools = append(rawTools, protocol.AdditionalToolsFromInput(req)...)
	wants := webagent.ClientWantsWeb(rawTools)
	if !wants.Any() {
		return false
	}

	chat, err := protocol.ResponsesToChat(req)
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return true
	}
	model, _ := chat["model"].(string)
	if strings.TrimSpace(model) == "" {
		d.jsonError(w, http.StatusBadRequest, "missing model")
		return true
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return true
	}
	realm := d.realmFor(r, record)
	if !realmIsWorkBuddy(realm) {
		d.jsonError(w, http.StatusNotImplemented, "realm not handled by go backend")
		return true
	}

	stream, _ := req["stream"].(bool)
	chatTools, _ := chat["tools"].([]any)
	tools := webagent.InstallToolDefs(chatTools, wants)

	opts := webagent.Options{Registry: d.registry, Timeout: 20 * time.Second}
	if webAgentTestOptions != nil {
		webAgentTestOptions(&opts)
	}
	agent, err := webagent.New(opts)
	if err != nil {
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return true
	}
	defer agent.Close()

	start := time.Now()
	rec := d.newUsageRecorder(record, realm, model, stream, start)

	messages, _ := chat["messages"].([]any)
	convo := append([]any{}, messages...)
	usageSum := map[string]any{}
	var sources []webagent.Source
	var actions []webAgentAction
	var finalChat map[string]any
	maxCalls := agent.MaxRounds() + 2 // 首轮 + 最多 MaxRounds 次续写 + 用尽后的收尾轮

	keyID := autoRecordKeyID(record)
	sessionKey := extractSessionKey(r, req, keyID)
	prefixKey := extractPrefixKey(req, keyID)
	for call := 0; call < maxCalls; call++ {
		body := make(map[string]any, len(chat)+4)
		for k, v := range chat {
			body[k] = v
		}
		body["messages"] = convo
		body["tools"] = tools
		body["stream"] = false
		delete(body, "_web_tools")
		bodyBytes, merr := json.Marshal(body)
		if merr != nil {
			rec.fail(http.StatusInternalServerError, "序列化失败")
			d.jsonError(w, http.StatusInternalServerError, "序列化失败")
			return true
		}
		prepared, perr := d.prepareChatBody(bodyBytes)
		if perr != nil {
			rec.fail(http.StatusBadRequest, perr.Error())
			d.jsonError(w, http.StatusBadRequest, perr.Error())
			return true
		}
		prepared.Model = model
		prepared.Stream = false
		prepared.SessionKey = sessionKey
		prepared.PrefixKey = prefixKey
		resp, acc, status, serr := d.sendChat(r.Context(), r, pinned, record, realm, prepared)
		if serr != nil {
			rec.setAccount(acc)
			rec.fail(status, serr.Error())
			d.jsonError(w, status, serr.Error())
			return true
		}
		rec.setAccount(acc)
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			rec.fail(http.StatusBadGateway, "读取上游响应失败")
			d.jsonError(w, http.StatusBadGateway, "读取上游响应失败")
			return true
		}
		var chatResp map[string]any
		if uerr := json.Unmarshal(raw, &chatResp); uerr != nil {
			rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
			d.jsonError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
			return true
		}
		if usage, ok := chatResp["usage"].(map[string]any); ok && len(usage) > 0 {
			usageSum = webagent.SumUsage(usageSum, usage)
			chatResp["usage"] = usageSum
		}
		calls := webagent.InternalCallsFromChat(chatResp)
		if len(calls) == 0 || call == maxCalls-1 {
			finalChat = chatResp
			break
		}
		giveUp := call >= agent.MaxRounds()
		if giveUp {
			tools = webagent.RemoveInternalTools(tools)
		}
		assistant := map[string]any{"role": "assistant", "content": nil}
		toolCalls := make([]any, 0, len(calls))
		baseID := start.UnixMilli() % 1000000
		for i, c := range calls {
			toolCalls = append(toolCalls, map[string]any{
				"id":   fmt.Sprintf("call_web_%d_%d", baseID, i),
				"type": "function",
				"function": map[string]any{
					"name":      c.Name,
					"arguments": c.Arguments,
				},
			})
		}
		assistant["tool_calls"] = toolCalls
		convo = append(convo, assistant)
		for i, c := range calls {
			callID := toolCalls[i].(map[string]any)["id"].(string)
			result := agent.Execute(r.Context(), c.Name, c.Arguments)
			sources = append(sources, webagent.SourcesFromResult(result)...)
			actions = append(actions, webAgentActionFromCall(c))
			convo = append(convo, map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"name":         c.Name,
				"content":      result,
			})
		}
		if giveUp {
			convo = append(convo, map[string]any{
				"role":    "system",
				"content": "The web tools are no longer available. Answer the user now with what you already have. Do not say that you are searching again.",
			})
		}
	}
	if finalChat == nil {
		rec.fail(http.StatusBadGateway, "web tools loop ended without a response")
		d.jsonError(w, http.StatusBadGateway, "web tools loop ended without a response")
		return true
	}
	if len(usageSum) > 0 {
		if totals, ok := usageFromMap(usageSum); ok {
			rec.totals = totals
			rec.hasUsage = true
		}
	}

	if !stream {
		out := protocol.ChatToResponse(finalChat, req)
		webagent.ApplyCitations(out, sources)
		writeJSON(w, http.StatusOK, out)
		rec.succeed()
		return true
	}

	events := synthesizeWebAgentStream(req, model, finalChat, usageSum, sources, actions)
	sw := newSSEWriter(w)
	if err := sw.WriteEvents(events); err != nil {
		rec.abort("client_aborted")
		return true
	}
	rec.succeed()
	return true
}

// synthesizeWebAgentStream 把多轮续写后的最终 chat completion 合成为一套
// Responses SSE 事件（复用 protocol.StreamResponsesEvents / StreamResponsesDone），
// 再补上 url_citation annotations 与 web_search_call 生命周期事件。
//
// 说明：流式请求的上游调用本身按非流式执行（便于多轮聚合），因此客户端
// 收到的是「跑完多轮后一次性回放」的流，而不是逐 token 的实时流。
func synthesizeWebAgentStream(req map[string]any, model string, chat map[string]any, usage map[string]any, sources []webagent.Source, actions []webAgentAction) []protocol.SSEEvent {
	state := &protocol.ResponsesStreamState{Model: model, Request: req}
	var events []protocol.SSEEvent
	feed := func(chunk map[string]any) {
		data, err := json.Marshal(chunk)
		if err != nil {
			return
		}
		evs, err := protocol.StreamResponsesEvents(data, state)
		if err != nil {
			return
		}
		events = append(events, evs...)
	}

	msg := webagent.ChoiceMessage(chat)
	if msg == nil {
		msg = map[string]any{}
	}
	if reasoning := webAgentString(msg["reasoning_content"]); reasoning != "" {
		feed(map[string]any{"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{"role": "assistant", "reasoning_content": reasoning},
		}}})
	}
	text := messageText(msg)
	if text != "" {
		feed(map[string]any{"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{"role": "assistant", "content": text},
		}}})
	}
	if toolCalls, ok := msg["tool_calls"].([]any); ok {
		for i, raw := range toolCalls {
			tc, _ := raw.(map[string]any)
			if tc == nil {
				continue
			}
			fn, _ := tc["function"].(map[string]any)
			if fn == nil {
				continue
			}
			feed(map[string]any{"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{map[string]any{
					"index":    i,
					"id":       webAgentString(tc["id"]),
					"type":     "function",
					"function": map[string]any{"name": webAgentString(fn["name"]), "arguments": webAgentString(fn["arguments"])},
				}}},
			}}})
		}
	}
	finish := webagent.ChoiceFinishReason(chat)
	if finish == "" {
		finish = "stop"
	}
	final := map[string]any{"choices": []any{map[string]any{
		"index":         0,
		"delta":         map[string]any{},
		"finish_reason": finish,
	}}}
	if len(usage) > 0 {
		final["usage"] = usage
	}
	feed(final)
	if done, err := protocol.StreamResponsesDone(state); err == nil {
		events = append(events, done...)
	}

	events = decorateWebAgentEvents(events, sources)
	events = addWebSearchCallEvents(events, actions)
	renumberStreamEvents(events)
	return events
}

// messageText 从 chat message 的 content 字段取文本（字符串或 parts 数组）。
func messageText(msg map[string]any) string {
	switch content := msg["content"].(type) {
	case string:
		return content
	case []any:
		var b strings.Builder
		for _, raw := range content {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if t := webAgentString(part["text"]); t != "" {
				b.WriteString(t)
			}
		}
		return b.String()
	}
	return ""
}

func webAgentString(v any) string {
	s, _ := v.(string)
	return s
}

func annotationsValue(text string, sources []webagent.Source) []any {
	anns := webagent.BuildCitations(text, sources)
	out := make([]any, 0, len(anns))
	for _, a := range anns {
		out = append(out, a)
	}
	return out
}

// decorateWebAgentEvents 给 content_part.done / output_item.done / completed
// 里最终文本补上 url_citation annotations（与 Python build_citations 一致）。
func decorateWebAgentEvents(events []protocol.SSEEvent, sources []webagent.Source) []protocol.SSEEvent {
	if len(sources) == 0 {
		return events
	}
	for i := range events {
		var payload map[string]any
		if json.Unmarshal(events[i].Data, &payload) != nil {
			continue
		}
		switch events[i].Event {
		case "response.content_part.done":
			if part, ok := payload["part"].(map[string]any); ok && webAgentString(part["type"]) == "output_text" {
				part["annotations"] = annotationsValue(webAgentString(part["text"]), sources)
			}
		case "response.output_item.done":
			if item, ok := payload["item"].(map[string]any); ok {
				webagent.AnnotateMessageItem(item, sources)
			}
		case "response.completed":
			if resp, ok := payload["response"].(map[string]any); ok {
				webagent.ApplyCitations(resp, sources)
			}
		default:
			continue
		}
		if data, err := json.Marshal(payload); err == nil {
			events[i].Data = data
		}
	}
	return events
}

// addWebSearchCallEvents 在 response.completed 之前插入 web_search_call
// 项目及其生命周期事件（App 据此画原生「已搜寻网路」卡片）。
func addWebSearchCallEvents(events []protocol.SSEEvent, actions []webAgentAction) []protocol.SSEEvent {
	if len(actions) == 0 {
		return events
	}
	completedIdx := -1
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Event == "response.completed" {
			completedIdx = i
			break
		}
	}
	if completedIdx < 0 {
		return events
	}
	var payload map[string]any
	if json.Unmarshal(events[completedIdx].Data, &payload) != nil {
		return events
	}
	resp, _ := payload["response"].(map[string]any)
	if resp == nil {
		return events
	}
	output, _ := resp["output"].([]any)
	base := len(output)
	extra := make([]protocol.SSEEvent, 0, len(actions)*5)
	for i, act := range actions {
		id := "ws_" + webAgentRandomHex(8)
		idx := base + i
		item := map[string]any{"id": id, "type": "web_search_call", "status": "completed"}
		if act.Fetch {
			if act.URL != "" {
				item["action"] = map[string]any{"type": "open_page", "url": act.URL}
			}
		} else if act.Query != "" {
			item["action"] = map[string]any{"type": "search", "query": act.Query}
		}
		appendEvent := func(name string, fields map[string]any) {
			fields["type"] = name
			data, err := json.Marshal(fields)
			if err == nil {
				extra = append(extra, protocol.SSEEvent{Event: name, Data: data})
			}
		}
		appendEvent("response.output_item.added", map[string]any{
			"output_index": idx,
			"item":         map[string]any{"id": id, "type": "web_search_call", "status": "in_progress"},
		})
		appendEvent("response.web_search_call.in_progress", map[string]any{"output_index": idx, "item_id": id})
		appendEvent("response.web_search_call.searching", map[string]any{"output_index": idx, "item_id": id})
		appendEvent("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		appendEvent("response.web_search_call.completed", map[string]any{"output_index": idx, "item_id": id})
		output = append(output, item)
	}
	resp["output"] = output
	if data, err := json.Marshal(payload); err == nil {
		events[completedIdx].Data = data
	}
	out := make([]protocol.SSEEvent, 0, len(events)+len(extra))
	out = append(out, events[:completedIdx]...)
	out = append(out, extra...)
	out = append(out, events[completedIdx:]...)
	return out
}

// renumberStreamEvents 在插入事件后重新给 sequence_number 连续编号。
func renumberStreamEvents(events []protocol.SSEEvent) {
	for i := range events {
		var payload map[string]any
		if json.Unmarshal(events[i].Data, &payload) != nil {
			continue
		}
		if _, ok := payload["sequence_number"]; !ok {
			continue
		}
		payload["sequence_number"] = i
		if data, err := json.Marshal(payload); err == nil {
			events[i].Data = data
		}
	}
}

func webAgentRandomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
