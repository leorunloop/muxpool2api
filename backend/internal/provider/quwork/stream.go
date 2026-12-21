package quwork

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// Stream 是 QuWork 上游的 SSE 流（按当前规范QuWorkStream）。
//
// Next 逐帧返回 data 字段（不含 "data: " 前缀）：普通 chunk、仅含 usage 的
// 合成 chunk、上游缺 finish_reason 时补发的合成 finish chunk，最后是 "[DONE]"。
// 流结束后再次调用返回 io.EOF。
type Stream struct {
	svc   *Service
	acct  *Account
	model string

	body io.ReadCloser
	br   *bufio.Reader

	pending    string
	done       bool
	finishSent bool
	sentDone   bool

	created  int64
	closed   bool
	readOnly bool
}

// Account 返回该流绑定的账号。
func (st *Stream) Account() *Account { return st.acct }

// Model 返回计费模型名。
func (st *Stream) Model() string { return st.model }

// Close 关闭上游响应体并释放并发槽（幂等）。
func (st *Stream) Close() error {
	if st.closed {
		return nil
	}
	st.closed = true
	var err error
	if st.body != nil {
		err = st.body.Close()
	}
	if st.svc != nil && st.acct != nil {
		st.svc.release(st.acct)
	}
	return err
}

func (st *Stream) readData() (string, error) {
	if st.pending != "" {
		d := st.pending
		st.pending = ""
		return d, nil
	}
	for {
		line, err := st.br.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				d := strings.TrimSpace(trimmed[5:])
				if d != "" {
					return d, nil
				}
			}
		}
		if err != nil {
			return "", err
		}
	}
}

// preflight 读取到第一个非空 data 帧并检查其中是否内嵌 error，空流或读取异常时立刻报错以触发切号。
func (st *Stream) preflight() error {
	for {
		line, err := st.br.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				d := strings.TrimSpace(trimmed[5:])
				if d != "" {
					st.pending = d
					if e := st.checkEmbedded(d); e != nil {
						return e
					}
					return nil
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errUnavailable("QuWork 上游返回空流")
			}
			return errUnavailable("QuWork 读取首包失败：%v", err)
		}
	}
}

func (st *Stream) checkEmbedded(data string) *Error {
	if data == "[DONE]" {
		return nil
	}
	var payload map[string]any
	if json.Unmarshal([]byte(data), &payload) != nil {
		return nil
	}
	errv, ok := payload["error"]
	if !ok || errv == nil {
		return nil
	}
	msg, code := "", ""
	switch e := errv.(type) {
	case map[string]any:
		msg = mapStr(e, "message", "msg", "text")
		code = strings.TrimSpace(str(e["code"]))
	case string:
		msg = e
	default:
		msg = fmt.Sprint(e)
	}
	msg = truncateRunes(strings.TrimSpace(msg), 300)
	if msg == "" {
		msg = "QuWork 返回错误"
	}
	low := strings.ToLower(msg)
	if isModelUnavailableMessage(msg) {
		e := errBadRequestMsg(msg)
		e.Code = code
		return e
	}
	if strings.Contains(low, "unauthorized") || strings.Contains(low, "invalid api key") || code == "401" || code == "invalid_api_key" {
		e := errAuth(msg, 401)
		e.Code = code
		return e
	}
	if strings.Contains(low, "insufficient") || strings.Contains(low, "balance") || strings.Contains(low, "quota") {
		e := errUpstream(msg, 429, code)
		if e.Code == "" {
			e.Code = "quota"
		}
		return e
	}
	return errUpstream(msg, 0, code)
}

func (st *Stream) usageChunk(payload map[string]any) string {
	out := map[string]any{
		"id":      firstNonEmptyStr(str(payload["id"]), "chatcmpl-quwork"),
		"object":  "chat.completion.chunk",
		"created": payload["created"],
		"model":   firstNonEmptyStr(str(payload["model"]), st.model),
		"choices": []any{},
		"usage":   payload["usage"],
	}
	if out["created"] == nil {
		out["created"] = st.created
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func (st *Stream) syntheticFinish() string {
	out := map[string]any{
		"id":      "chatcmpl-quwork",
		"object":  "chat.completion.chunk",
		"created": st.created,
		"model":   st.model,
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": "stop",
		}},
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// Next 返回下一个 SSE data 帧（见类型注释）。
func (st *Stream) Next() (string, error) {
	for {
		if st.done {
			if !st.finishSent {
				st.finishSent = true
				return st.syntheticFinish(), nil
			}
			if !st.sentDone {
				st.sentDone = true
				return "[DONE]", nil
			}
			return "", io.EOF
		}
		data, err := st.readData()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if st.finishSent {
					st.done = true
					continue
				}
				if !st.readOnly && st.svc != nil && st.acct != nil {
					st.svc.noteError(st.acct.UID, "流提前中断：EOF", false, true)
				}
				return "", errUnavailable("QuWork 流式响应提前中断")
			}
			if !st.readOnly && st.svc != nil && st.acct != nil {
				st.svc.noteError(st.acct.UID, "流中断："+err.Error(), false, true)
			}
			return "", errUnavailable("QuWork 流式响应中断：%v", err)
		}
		if data == "[DONE]" {
			st.done = true
			continue
		}
		if e := st.checkEmbedded(data); e != nil {
			return "", e
		}
		var payload map[string]any
		if json.Unmarshal([]byte(data), &payload) != nil {
			continue
		}
		choices, _ := payload["choices"].([]any)
		if len(choices) > 0 {
			if ch, ok := choices[0].(map[string]any); ok {
				if str(ch["finish_reason"]) != "" {
					st.finishSent = true
				}
			}
			return data, nil
		}
		if u, ok := payload["usage"].(map[string]any); ok && len(u) > 0 {
			return st.usageChunk(payload), nil
		}
	}
}

// AggregateStream 把 SSE 流聚合成一个 chat.completion 响应（按当前规范aggregate_stream）。
func AggregateStream(ctx context.Context, st *Stream, fallbackModel string) (map[string]any, error) {
	var content, reasoning strings.Builder
	finish := "stop"
	model := fallbackModel
	id := ""
	var usage map[string]any
	toolCalls := map[int]map[string]any{}
	start := time.Now()

	for {
		select {
		case <-ctx.Done():
			return nil, errUnavailable("请求已取消")
		default:
		}
		data, err := st.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		if data == "[DONE]" {
			continue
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
		if u, ok := chunk["usage"].(map[string]any); ok && len(u) > 0 {
			if usage == nil || rawFloat(u["total_tokens"]) >= rawFloat(usage["total_tokens"]) {
				usage = u
			}
		}
		choices, _ := chunk["choices"].([]any)
		for _, cv := range choices {
			choice, _ := cv.(map[string]any)
			if choice == nil {
				continue
			}
			delta, _ := choice["delta"].(map[string]any)
			if delta != nil {
				if s, ok := delta["content"].(string); ok {
					content.WriteString(s)
				}
				if s, ok := delta["reasoning_content"].(string); ok {
					reasoning.WriteString(s)
				}
				if tcs, ok := delta["tool_calls"].([]any); ok {
					for _, tcv := range tcs {
						tc, _ := tcv.(map[string]any)
						if tc == nil {
							continue
						}
						idx := len(toolCalls)
						if v, ok := tc["index"]; ok {
							idx = int(rawFloat(v))
						}
						fn, _ := tc["function"].(map[string]any)
						fnName := str(fn["name"])
						fnArgs := str(fn["arguments"])
						callID := str(tc["id"])
						entry := toolCalls[idx]
						if entry == nil {
							entry = map[string]any{
								"id":   callID,
								"type": firstNonEmptyStr(str(tc["type"]), "function"),
								"function": map[string]any{
									"name":      fnName,
									"arguments": fnArgs,
								},
							}
							if callID == "" {
								entry["id"] = "call_" + sha256Hex(fmt.Sprintf("%d-%d", time.Now().UnixNano(), idx))[:24]
							}
							toolCalls[idx] = entry
						} else {
							f, _ := entry["function"].(map[string]any)
							if f == nil {
								f = map[string]any{"name": "", "arguments": ""}
								entry["function"] = f
							}
							if fnName != "" {
								f["name"] = str(f["name"]) + fnName
							}
							if fnArgs != "" {
								f["arguments"] = str(f["arguments"]) + fnArgs
							}
							if callID != "" {
								entry["id"] = callID
							}
						}
					}
				}
			}
			if fr := str(choice["finish_reason"]); fr != "" {
				finish = fr
			}
		}
	}

	if len(toolCalls) > 0 && (finish == "stop" || finish == "") {
		finish = "tool_calls"
	}
	if len(toolCalls) == 0 && finish == "tool_calls" {
		finish = "stop"
	}

	message := map[string]any{"role": "assistant", "content": content.String()}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		idxs := make([]int, 0, len(toolCalls))
		for k := range toolCalls {
			idxs = append(idxs, k)
		}
		sort.Ints(idxs)
		list := make([]any, 0, len(idxs))
		for _, k := range idxs {
			list = append(list, toolCalls[k])
		}
		message["tool_calls"] = list
	}

	if len(usage) == 0 {
		est := estimateTokens(content.String()) + estimateTokens(reasoning.String())
		if est > 0 {
			prompt := est / 2
			if prompt < 1 {
				prompt = 1
			}
			usage = map[string]any{
				"prompt_tokens":     prompt,
				"completion_tokens": est,
				"total_tokens":      prompt + est,
			}
		}
	}

	if id == "" {
		id = "chatcmpl-wb-" + sha256Hex(fmt.Sprintf("%d", time.Now().UnixNano()))[:16]
	}
	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   firstNonEmptyStr(model, fallbackModel),
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
	}
	if usage != nil {
		out["usage"] = usage
	}
	out["elapsed_ms"] = time.Since(start).Milliseconds()
	return out, nil
}

func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	n := len([]rune(s))
	if n < 4 {
		return 1
	}
	return (n + 3) / 4
}
