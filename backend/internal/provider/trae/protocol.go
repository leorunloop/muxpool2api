package trae

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/protocol"
)

// ---------------------------------------------------------------------------
// 请求头
// ---------------------------------------------------------------------------

func deviceHeaders(uid, did, mid string) map[string]string {
	if did == "" {
		did = deriveDeviceID(uid)
	}
	if mid == "" {
		mid = deriveMachineID(uid)
	}
	return map[string]string{
		"X-Device-Cpu":    "Intel",
		"X-Device-Id":     did,
		"X-Machine-Id":    mid,
		"X-Device-Brand":  "PC",
		"X-Device-Type":   "windows",
		"X-Os-Version":    "Windows 11",
		"X-Request-Id":    newUUIDv4(),
		"x-request-id":    newUUIDv4(),
		"X-Device-OS":     "windows",
		"X-Device-Locale": "zh-CN",
	}
}

// authHeaders 生成 Trae 鉴权头（token 为空时返回 AuthError no_token）。
func authHeaders(acct *Account) (map[string]string, error) {
	token := strings.TrimSpace(acct.AccessToken)
	if token == "" {
		return nil, AuthErrorCode("no_token", "Trae 账号缺少 access_token")
	}
	h := map[string]string{
		"X-App-Id":           APP_ID,
		"x-plugin-channel":   PLUGIN_CHANNEL,
		"x-ide-version-code": IDE_VERSION_CODE,
		"x-ide-token":        token,
		"Authorization":      "Cloud-IDE-JWT " + token,
		"Content-Type":       "application/json",
		"Accept":             "application/json",
		"User-Agent":         USER_AGENT,
	}
	for k, v := range deviceHeaders(acct.UID, acct.DeviceID, acct.MachineID) {
		h[k] = v
	}
	return h, nil
}

// ---------------------------------------------------------------------------
// 请求体转换（Python build_chat_body 契约）
// ---------------------------------------------------------------------------

var passthroughOptions = []string{"temperature", "top_p", "max_tokens", "stop", "presence_penalty", "frequency_penalty", "tools", "tool_choice", "parallel_tool_calls"}

func textPart(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

func normalizeContent(content any) []any {
	switch c := content.(type) {
	case nil:
		return []any{textPart("")}
	case string:
		return []any{textPart(c)}
	case map[string]any:
		if norm, ok := protocol.NormalizeImagePart(c); ok {
			return []any{norm}
		}
		return []any{c}
	case []any:
		out := make([]any, 0, len(c))
		for _, item := range c {
			switch x := item.(type) {
			case string:
				out = append(out, textPart(x))
			case map[string]any:
				t := strings.TrimSpace(str(x["type"]))
				if t == "" {
					if norm, ok := protocol.NormalizeImagePart(x); ok {
						out = append(out, norm)
					} else if _, ok := x["text"]; ok {
						out = append(out, textPart(str(x["text"])))
					} else {
						out = append(out, x)
					}
					continue
				}
				switch t {
				case "text", "input_text", "output_text":
					out = append(out, textPart(str(x["text"])))
				default:
					if norm, ok := protocol.NormalizeImagePart(x); ok {
						out = append(out, norm)
					} else {
						out = append(out, x)
					}
				}
			default:
				out = append(out, textPart(str(item)))
			}
		}
		if len(out) == 0 {
			out = append(out, textPart(""))
		}
		return out
	default:
		return []any{textPart(str(content))}
	}
}

func normalizeMessages(messages any) ([]any, error) {
	if m, ok := messages.(map[string]any); ok {
		messages = []any{m}
	}
	list, ok := messages.([]any)
	if !ok || len(list) == 0 {
		return nil, BadRequest("messages 不能为空")
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		switch x := item.(type) {
		case string:
			out = append(out, map[string]any{"role": "user", "content": normalizeContent(x)})
		case map[string]any:
			role := strings.ToLower(strings.TrimSpace(str(x["role"])))
			switch role {
			case "", "human":
				role = "user"
			case "ai", "model":
				role = "assistant"
			case "developer":
				role = "system"
			}
			if role != "system" && role != "user" && role != "assistant" && role != "tool" {
				role = "user"
			}
			msg := map[string]any{"role": role, "content": normalizeContent(x["content"])}
			if role == "assistant" {
				if tc, ok := x["tool_calls"]; ok && tc != nil {
					msg["tool_calls"] = tc
				}
			}
			if role == "tool" {
				if id := strings.TrimSpace(str(x["tool_call_id"])); id != "" {
					msg["tool_call_id"] = id
				}
				if name := strings.TrimSpace(str(x["name"])); name != "" {
					msg["name"] = name
				}
			}
			out = append(out, msg)
		default:
			return nil, BadRequest("messages 元素必须是对象")
		}
	}
	return out, nil
}

// BuildChatBody 把 OpenAI/Responses/Messages 形状的请求转换成 Trae llm_raw_chat 请求体。
func BuildChatBody(payload map[string]any, sessionKey string) (map[string]any, error) {
	if payload == nil {
		return nil, BadRequest("请求体必须是 JSON 对象")
	}
	model := strings.TrimSpace(str(payload["model"]))
	if model == "" {
		return nil, BadRequest("缺少 model 参数")
	}
	messages, err := normalizeMessages(payload["messages"])
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"model_name": model,
		"messages":   messages,
		"stream":     true,
	}
	for _, key := range passthroughOptions {
		if v, ok := payload[key]; ok && v != nil {
			body[key] = v
		}
	}
	if _, hasTools := body["tools"]; !hasTools {
		if funcs, ok := payload["functions"]; ok && funcs != nil {
			body["functions"] = funcs
		}
	}
	if _, hasTools := body["tools"]; hasTools || body["functions"] != nil {
		if norm, ok := protocol.NormalizeTools(body).(map[string]any); ok {
			body = norm
		}
	}
	if tools, ok := body["tools"].([]any); !ok || len(tools) == 0 {
		delete(body, "tool_choice")
		delete(body, "parallel_tool_calls")
	}
	if strings.TrimSpace(sessionKey) != "" {
		body["session_id"] = sessionKey
	}
	return body, nil
}

// ---------------------------------------------------------------------------
// usage 转换
// ---------------------------------------------------------------------------

func intField(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if f := floatOr(v, 0); f != 0 {
				return int64(f)
			}
		}
	}
	return 0
}

// traeUsageToOpenAI 把 Trae token_usage 字段转换成 OpenAI usage 结构。
func traeUsageToOpenAI(data map[string]any) map[string]any {
	prompt := intField(data, "prompt_tokens", "promptTokens", "input_tokens")
	completion := intField(data, "completion_tokens", "completionTokens", "output_tokens")
	total := intField(data, "total_tokens", "totalTokens")
	if total == 0 {
		total = prompt + completion
	}
	usage := map[string]any{
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
		"total_tokens":      total,
	}
	cached := intField(data, "cache_read_input_tokens", "cacheReadInputTokens")
	reasoning := intField(data, "reasoning_tokens", "reasoningTokens")
	usage["prompt_tokens_details"] = map[string]any{"cached_tokens": cached}
	usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": reasoning}
	return usage
}

// ---------------------------------------------------------------------------
// SSE 解析
// ---------------------------------------------------------------------------

type eventReader struct {
	r *bufio.Reader
}

func newEventReader(r io.Reader) *eventReader {
	return &eventReader{r: bufio.NewReaderSize(r, 64*1024)}
}

// next 读取一条 Trae SSE 事件（event + data），与 Python _iter_trae_events 对齐。
func (er *eventReader) next() (string, any, error) {
	event := ""
	var dataLines []string
	dispatch := func() (string, any) {
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		ev := event
		event = ""
		if ev == "" {
			ev = "message"
		}
		if strings.TrimSpace(payload) == "[DONE]" {
			return "done", map[string]any{"finish_reason": "stop"}
		}
		var parsed any
		if json.Unmarshal([]byte(payload), &parsed) != nil {
			parsed = payload
		}
		return ev, parsed
	}
	for {
		line, err := er.r.ReadString('\n')
		if err != nil && len(line) == 0 {
			if len(dataLines) > 0 {
				ev, data := dispatch()
				return ev, data, nil
			}
			return "", nil, err
		}
		text := strings.TrimRight(line, "\r\n")
		if text == "" {
			if len(dataLines) > 0 {
				ev, data := dispatch()
				return ev, data, nil
			}
			event = ""
			if err != nil {
				return "", nil, err
			}
			continue
		}
		if strings.HasPrefix(text, ":") {
			if err != nil {
				if len(dataLines) > 0 {
					ev, data := dispatch()
					return ev, data, nil
				}
				return "", nil, err
			}
			continue
		}
		field, value, found := strings.Cut(text, ":")
		if !found {
			value = ""
		}
		field = strings.TrimSpace(field)
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = strings.TrimSpace(value)
		case "data":
			dataLines = append(dataLines, value)
		}
		if err != nil {
			if len(dataLines) > 0 {
				ev, data := dispatch()
				return ev, data, nil
			}
			return "", nil, err
		}
	}
}

// ---------------------------------------------------------------------------
// Trae 流 → OpenAI chat.completion.chunk
// ---------------------------------------------------------------------------

// Stream 把 Trae 上游 SSE 事件转换成 OpenAI chat.completion.chunk 序列。
type Stream struct {
	body   io.ReadCloser
	reader *eventReader
	cancel context.CancelFunc
	pool   *Pool
	acct   *Account

	Model   string
	ID      string
	Created int64

	pending      string
	pendingVal   any
	hasPending   bool
	sentRole     bool
	sawToolCalls bool
	finishSent   bool
	doneSent     bool
	usage        map[string]any

	mu     sync.Mutex
	closed bool
}

// NewStream 包装已打开的 Trae SSE 响应体。
func NewStream(body io.ReadCloser, pool *Pool, acct *Account, model string, cancel context.CancelFunc) *Stream {
	return &Stream{
		body:    body,
		reader:  newEventReader(body),
		cancel:  cancel,
		pool:    pool,
		acct:    acct,
		Model:   model,
		ID:      "chatcmpl-trae-" + randomHex(6),
		Created: time.Now().Unix(),
	}
}

func (s *Stream) chunk(delta map[string]any, finish any) string {
	choices := []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
	obj := map[string]any{
		"id":      s.ID,
		"object":  "chat.completion.chunk",
		"created": s.Created,
		"model":   s.Model,
		"choices": choices,
	}
	if s.usage != nil {
		obj["usage"] = s.usage
	}
	return marshalJSON(obj)
}

func (s *Stream) finishChunk(reason string) string {
	return s.chunk(map[string]any{}, reason)
}

func (s *Stream) usageChunk() string {
	obj := map[string]any{
		"id":      s.ID,
		"object":  "chat.completion.chunk",
		"created": s.Created,
		"model":   s.Model,
		"choices": []any{},
		"usage":   s.usage,
	}
	return marshalJSON(obj)
}

func marshalJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// errorFromStreamData 按 Trae 错误 code 分类。
func errorFromStreamData(data any) *Error {
	code := ""
	msg := ""
	switch d := data.(type) {
	case map[string]any:
		code = str(firstNonNil(d, "code", "Code"))
		msg = str(firstNonNil(d, "message", "msg", "error"))
		if msg == "" {
			msg = str(d)
		}
	case string:
		msg = d
	default:
		msg = str(data)
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	if isQuotaExhaustedMessage(msg) {
		return newError(KindUpstream, 429, "quota_exhausted", msg)
	}
	switch code {
	case errAuth:
		return newError(KindAuth, 401, code, msg)
	case errParam:
		return newError(KindBadRequest, 400, code, msg)
	case errModelUnknown:
		return newError(KindNotFound, 404, code, msg)
	case errRejected, errRisk:
		return newError(KindUpstream, 429, code, msg)
	}
	return newError(KindUpstream, 502, code, msg)
}

func cooldownFor(err *Error) float64 {
	if err == nil {
		return cooldownSeconds
	}
	if err.Code == errRisk {
		return riskCooldownSeconds
	}
	return cooldownSeconds
}

func (s *Stream) note(err *Error) {
	if err == nil || err.Kind == KindBadRequest || err.Kind == KindNotFound {
		return
	}
	if s.pool != nil && s.acct != nil {
		s.pool.noteError(s.acct, err.Error(), cooldownFor(err))
	}
}

// Preflight 先消费开头的 metadata 事件，遇到第一个业务事件或 error 时返回。
func (s *Stream) Preflight() error {
	for {
		ev, data, err := s.reader.next()
		if errors.Is(err, io.EOF) {
			e := UpstreamError(502, "Trae 上游返回空流")
			if s.pool != nil && s.acct != nil {
				s.pool.noteError(s.acct, e.Error(), softCooldownSeconds)
			}
			return e
		}
		if err != nil {
			e := UpstreamError(502, "读取 Trae 流失败：%s", err.Error())
			if s.pool != nil && s.acct != nil {
				s.pool.noteError(s.acct, e.Error(), softCooldownSeconds)
			}
			return e
		}
		if ev == "error" {
			e := errorFromStreamData(data)
			s.note(e)
			return e
		}
		if ev == "metadata" {
			continue
		}
		s.pending, s.pendingVal, s.hasPending = ev, data, true
		return nil
	}
}

// Next 返回下一个 OpenAI chunk（JSON 文本），流结束时依次返回终止 chunk、"[DONE]" 与 io.EOF。
func (s *Stream) Next() (string, error) {
	if s.doneSent {
		return "", io.EOF
	}
	for {
		ev := s.pending
		data := s.pendingVal
		if s.hasPending {
			s.hasPending = false
		} else {
			e, d, err := s.reader.next()
			if errors.Is(err, io.EOF) {
				if !s.finishSent {
					er := UpstreamError(502, "Trae 流式响应提前中断")
					if s.pool != nil && s.acct != nil {
						s.pool.noteError(s.acct, "流提前中断：EOF", softCooldownSeconds)
					}
					return "", er
				}
				s.doneSent = true
				return "[DONE]", nil
			}
			if err != nil {
				er := UpstreamError(502, "读取 Trae 流失败：%s", err.Error())
				if s.pool != nil && s.acct != nil {
					s.pool.noteError(s.acct, "流中断："+err.Error(), softCooldownSeconds)
				}
				return "", er
			}
			ev, data = e, d
		}

		switch ev {
		case "error":
			er := errorFromStreamData(data)
			s.note(er)
			return "", er
		case "output":
			m, ok := data.(map[string]any)
			if !ok {
				continue
			}
			delta := map[string]any{}
			if !s.sentRole {
				delta["role"] = "assistant"
			}
			if c := str(m["response"]); c != "" {
				delta["content"] = c
			}
			if r := str(m["reasoning_content"]); r != "" {
				delta["reasoning_content"] = r
			}
			if tc, ok := m["tool_calls"]; ok && tc != nil {
				delta["tool_calls"] = tc
				s.sawToolCalls = true
			}
			s.sentRole = true
			if _, ok := delta["content"]; !ok {
				if _, ok := delta["reasoning_content"]; !ok {
					if _, ok := delta["tool_calls"]; !ok {
						continue
					}
				}
			}
			return s.chunk(delta, nil), nil
		case "token_usage", "usage":
			m, ok := data.(map[string]any)
			if !ok {
				continue
			}
			s.usage = traeUsageToOpenAI(m)
			return s.usageChunk(), nil
		case "done":
			if !s.finishSent {
				reason := "stop"
				if m, ok := data.(map[string]any); ok {
					if r := str(m["finish_reason"]); r != "" {
						reason = r
					}
				}
				if reason == "stop" && s.sawToolCalls {
					reason = "tool_calls"
				}
				s.finishSent = true
				return s.finishChunk(reason), nil
			}
		default:
			// metadata 与其他未知事件跳过。
		}
	}
}

// Close 关闭上游流并释放账号并发名额（幂等）。
func (s *Stream) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	if s.body != nil {
		_ = s.body.Close()
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.pool != nil && s.acct != nil {
		s.pool.release(s.acct)
	}
}

// ---------------------------------------------------------------------------
// 非流式聚合
// ---------------------------------------------------------------------------

type toolCallState struct {
	id   string
	typ  string
	name string
	args strings.Builder
}

// Aggregate 把 Stream 输出的 OpenAI chunk 折叠为 chat.completion 响应。
func Aggregate(s *Stream, model string) (map[string]any, error) {
	var content, reasoning strings.Builder
	calls := map[int]*toolCallState{}
	finish := ""
	var usage map[string]any
	usageTotal := -1.0
	id := ""
	created := s.Created
	for {
		data, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if data == "[DONE]" {
			break
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if v := str(chunk["id"]); v != "" {
			id = v
		}
		if v := str(chunk["model"]); v != "" {
			model = v
		}
		if u, ok := chunk["usage"].(map[string]any); ok && u != nil {
			total := floatOr(u["total_tokens"], 0)
			if usage == nil || total >= usageTotal {
				usage = u
				usageTotal = total
			}
		}
		choices, _ := chunk["choices"].([]any)
		for _, c := range choices {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if fr := str(cm["finish_reason"]); fr != "" {
				finish = fr
			}
			delta, _ := cm["delta"].(map[string]any)
			if delta == nil {
				continue
			}
			if v := str(delta["content"]); v != "" {
				content.WriteString(v)
			}
			if v := str(delta["reasoning_content"]); v != "" {
				reasoning.WriteString(v)
			}
			if raw, ok := delta["tool_calls"].([]any); ok {
				for _, t := range raw {
					tm, ok := t.(map[string]any)
					if !ok {
						continue
					}
					idx := intOr(tm["index"], 0)
					st := calls[idx]
					if st == nil {
						st = &toolCallState{}
						calls[idx] = st
					}
					if v := str(tm["id"]); v != "" {
						st.id = v
					}
					if v := str(tm["type"]); v != "" {
						st.typ = v
					}
					if fn, ok := tm["function"].(map[string]any); ok {
						if v := str(fn["name"]); v != "" {
							st.name = v
						}
						if v := str(fn["arguments"]); v != "" {
							st.args.WriteString(v)
						}
					}
				}
			}
		}
	}
	if id == "" {
		id = "chatcmpl-trae-" + randomHex(6)
	}
	message := map[string]any{"role": "assistant", "content": content.String()}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(calls) > 0 {
		indexes := make([]int, 0, len(calls))
		for i := range calls {
			indexes = append(indexes, i)
		}
		sort.Ints(indexes)
		toolCalls := make([]any, 0, len(calls))
		for _, i := range indexes {
			st := calls[i]
			cid := st.id
			if cid == "" {
				cid = "call_" + randomHex(6)
			}
			typ := st.typ
			if typ == "" {
				typ = "function"
			}
			toolCalls = append(toolCalls, map[string]any{
				"id": cid, "type": typ,
				"function": map[string]any{"name": st.name, "arguments": st.args.String()},
			})
		}
		message["tool_calls"] = toolCalls
	}
	if finish == "" {
		finish = "stop"
	}
	if finish == "stop" && len(calls) > 0 {
		finish = "tool_calls"
	}
	if finish == "tool_calls" && len(calls) == 0 {
		finish = "stop"
	}
	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []any{map[string]any{
			"index": 0, "message": message, "finish_reason": finish,
		}},
	}
	if usage != nil {
		out["usage"] = usage
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 非流式 HTTP 辅助
// ---------------------------------------------------------------------------

func timeoutCtx(ctx context.Context, seconds float64) (context.Context, context.CancelFunc) {
	if seconds <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Duration(seconds*float64(time.Second)))
}

func describeHTTPStatus(code int) string {
	return fmt.Sprintf("HTTP %d", code)
}
