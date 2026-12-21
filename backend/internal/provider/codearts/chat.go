package codearts

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"muxpool2api/backend/internal/protocol"
)

const defaultMaxOutputTokens = 65536

var chatAllowedFields = map[string]bool{
	"model": true, "messages": true, "temperature": true, "top_p": true,
	"max_tokens": true, "max_completion_tokens": true, "reasoning_effort": true,
	"tools": true, "tool_choice": true, "stop": true, "frequency_penalty": true,
	"presence_penalty": true, "seed": true, "response_format": true,
	"top_k": true, "parallel_tool_calls": true,
}

// requestedEffort 按所有常见拼写解析客户端推理档位。
func requestedEffort(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if v, ok := payload["reasoning_effort"]; ok && v != nil {
		return strings.ToLower(strings.TrimSpace(str(v)))
	}
	if v, ok := payload["reasoningEffort"]; ok && v != nil {
		return strings.ToLower(strings.TrimSpace(str(v)))
	}
	if thinking, ok := payload["thinking"].(map[string]any); ok {
		kind := strings.ToLower(strings.TrimSpace(str(thinking["type"])))
		if kind == "disabled" {
			return "none"
		}
		if kind == "enabled" {
			return "high"
		}
	}
	if v, ok := payload["enable_thinking"]; ok {
		if asBool(v) {
			return "high"
		}
		return "none"
	}
	return ""
}

// FlattenContent 把 OpenAI / Anthropic / Responses 的 content 数组归一。
func FlattenContent(content any) any {
	if content == nil {
		return ""
	}
	if s, ok := content.(string); ok {
		return s
	}
	list, ok := content.([]any)
	if !ok {
		return fmt.Sprint(content)
	}
	parts := []any{}
	hasImage := false
	for _, raw := range list {
		if s, ok := raw.(string); ok {
			parts = append(parts, map[string]any{"type": "text", "text": s})
			continue
		}
		piece, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ptype := str(piece["type"])
		switch ptype {
		case "text", "input_text", "output_text", "summary_text":
			if piece["text"] != nil {
				parts = append(parts, map[string]any{"type": "text", "text": str(piece["text"])})
			}
			continue
		}
		if ptype != "image_url" && ptype != "input_image" && ptype != "image" && piece["image_url"] == nil {
			continue
		}
		rawURL := piece["image_url"]
		if rawURL == nil {
			rawURL = piece["url"]
		}
		url := ""
		detail := ""
		if m, ok := rawURL.(map[string]any); ok {
			url = str(m["url"])
			detail = str(m["detail"])
		} else if rawURL != nil {
			url = str(rawURL)
		}
		if url == "" {
			if source, ok := piece["source"].(map[string]any); ok {
				switch str(source["type"]) {
				case "base64":
					media := str(source["media_type"])
					if media == "" {
						media = "image/png"
					}
					data := str(source["data"])
					if data != "" {
						url = "data:" + media + ";base64," + data
					}
				case "url":
					url = str(source["url"])
				}
			}
		}
		if url == "" && piece["data"] != nil {
			mime := firstNonEmpty(str(piece["mimeType"]), str(piece["mime_type"]), "image/png")
			url = "data:" + mime + ";base64," + str(piece["data"])
		}
		if url != "" {
			image := map[string]any{"url": url}
			if detail != "" {
				image["detail"] = detail
			}
			parts = append(parts, map[string]any{"type": "image_url", "image_url": image})
			hasImage = true
		}
	}
	if hasImage {
		return parts
	}
	var b strings.Builder
	for _, raw := range parts {
		if m, ok := raw.(map[string]any); ok {
			b.WriteString(str(m["text"]))
		}
	}
	return b.String()
}

func validChatID(value any) bool {
	text := strings.TrimSpace(str(value))
	if len(text) != 32 {
		return false
	}
	for _, c := range text {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func deriveChatID(sessionKey string, messages []map[string]any) string {
	if sessionKey != "" {
		sum := sha256.Sum256([]byte(sessionKey))
		return hex.EncodeToString(sum[:])[:32]
	}
	for _, item := range messages {
		if str(item["role"]) == "user" {
			if text, ok := item["content"].(string); ok && text != "" {
				sum := sha256.Sum256([]byte("codearts:" + text))
				return hex.EncodeToString(sum[:])[:32]
			}
		}
	}
	return randHex(16)
}

func otSessionID(uid string) string {
	sum := sha256.Sum256([]byte("codearts-ot-session:" + uid))
	return hex.EncodeToString(sum[:])[:32]
}

func otSessionEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(envOr("MUXPOOL2API_CODEARTS_OT_SESSION", "")))
	return v != "0" && v != "false" && v != "no" && v != "off"
}

// BuildChatBody 把客户端载荷收敛成 CodeArts /api/v2/chat/completions 请求体。
func BuildChatBody(payload map[string]any, sessionKey string) (map[string]any, error) {
	if payload == nil {
		return nil, newError(KindBadRequest, 400, "", "request body must be a JSON object")
	}
	body := map[string]any{}
	for k, v := range payload {
		if chatAllowedFields[k] {
			body[k] = v
		}
	}
	model := str(payload["model"])
	if model == "" {
		model = "GLM-5.2"
	}
	body["model"] = model
	effort := requestedEffort(payload)
	if allowed, ok := reasoningEfforts[strings.ToLower(model)]; ok && effort != "" {
		if !containsString(allowed, effort) {
			if effort == "none" && !containsString(allowed, "none") {
				effort = allowed[0]
			} else {
				return nil, newError(KindBadRequest, 400, "",
					"reasoning_effort must be one of %s for %s", strings.Join(allowed, "/"), model)
			}
		}
		body["reasoning_effort"] = effort
	} else if effort == "" {
		delete(body, "reasoning_effort")
	} else {
		body["reasoning_effort"] = effort
	}

	rawMessages, _ := payload["messages"].([]any)
	messages := make([]map[string]any, 0, len(rawMessages))
	for _, raw := range rawMessages {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if str(item["role"]) == "developer" {
			copied := make(map[string]any, len(item))
			for k, v := range item {
				copied[k] = v
			}
			copied["role"] = "system"
			item = copied
		}
		if content, ok := item["content"].([]any); ok {
			copied := make(map[string]any, len(item))
			for k, v := range item {
				copied[k] = v
			}
			copied["content"] = FlattenContent(content)
			item = copied
		}
		messages = append(messages, item)
	}
	messages = protocol.MergeAdjacentToolCalls(messages)
	messages = protocol.RepackToolResultBlocks(messages)
	messages = protocol.CleanupOrphanToolCalls(messages)
	if len(messages) == 0 {
		return nil, newError(KindBadRequest, 400, "", "messages is empty")
	}
	body["messages"] = messages

	if _, hasTools := body["tools"]; !hasTools {
		if funcs, ok := payload["functions"]; ok {
			body["functions"] = funcs
		}
	}
	if _, hasTools := body["tools"]; hasTools || body["functions"] != nil {
		if norm, ok := protocol.NormalizeTools(body).(map[string]any); ok {
			body = norm
		}
	}
	if choice, ok := body["tool_choice"].(map[string]any); ok {
		fn, _ := choice["function"].(map[string]any)
		name := str(fn["name"])
		if name != "" {
			if tools, ok := body["tools"].([]any); ok {
				filtered := []any{}
				for _, raw := range tools {
					tool, _ := raw.(map[string]any)
					if tool == nil {
						continue
					}
					fn, _ := tool["function"].(map[string]any)
					if fn != nil && str(fn["name"]) == name {
						filtered = append(filtered, tool)
					}
				}
				if len(filtered) > 0 {
					body["tools"] = filtered
					body["tool_choice"] = "required"
				} else {
					delete(body, "tool_choice")
				}
			} else {
				delete(body, "tool_choice")
			}
		} else {
			delete(body, "tool_choice")
		}
	}
	if tools, ok := body["tools"].([]any); !ok || len(tools) == 0 {
		delete(body, "tool_choice")
	}
	if stop, ok := body["stop"].(string); ok {
		body["stop"] = []any{stop}
	}
	if body["max_completion_tokens"] != nil && body["max_tokens"] == nil {
		body["max_tokens"] = body["max_completion_tokens"]
		delete(body, "max_completion_tokens")
	}
	chatID := payload["conversation_id"]
	if !validChatID(chatID) {
		chatID = deriveChatID(sessionKey, messages)
	}
	body["chat_id"] = chatID
	body["prompt_cache_key"] = chatID
	body["stream"] = true
	body["tool_stream"] = true
	return body, nil
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// canonicalModel 把客户端请求的模型名解析为 CodeArts 上游实际模型 ID（含大小写与带日期变体）。
func (s *Service) canonicalModel(acct *Account, model string) string {
	mid := strings.TrimSpace(model)
	if mid == "" {
		return mid
	}
	lower := strings.ToLower(mid)
	s.mu.Lock()
	resolved, ok := acct.ResolveModel(mid)
	s.mu.Unlock()
	if ok {
		return resolved
	}
	seeds := append(append([]string{}, SeedKnownModels...), SeedBenefitModels...)
	for _, seed := range seeds {
		if strings.ToLower(seed) == lower {
			return seed
		}
	}
	if lower == "deepseek-v4.1-flash" {
		seedModels := make([]Model, 0, len(seeds))
		for _, seed := range seeds {
			seedModels = append(seedModels, Model{ID: seed})
		}
		if dated, ok := matchDatedModel(seedModels, "deepseek-v4.1-flash"); ok {
			return dated
		}
		if dated, ok := matchDatedModel(seedModels, "deepseek-v4-flash"); ok {
			return dated
		}
	}
	static := map[string]string{
		"snap-chat": "GLM-5.2", "glm-5.2": "GLM-5.2",
		"glm-5.1": "GLM-5.1", "glm-4.7": "GLM-4.7",
		"qwen3-vl-235b":        "Qwen3-VL-235B",
		"qwen3.5-397b-a17b-vl": "Qwen3.5-397B-A17B-VL",
		"qwen3.6-27b-vl":       "Qwen3.6-27B-VL",
	}
	if v, ok := static[lower]; ok {
		return v
	}
	return mid
}

func (s *Service) modelOutputLimit(acct *Account, model string) int {
	key := strings.ToLower(strings.TrimSpace(model))
	s.mu.Lock()
	for _, item := range acct.Models {
		if strings.ToLower(strings.TrimSpace(item.ID)) != key {
			continue
		}
		if item.MaxTokens > 0 {
			s.mu.Unlock()
			return item.MaxTokens
		}
	}
	s.mu.Unlock()
	return defaultMaxOutputTokens
}

func (s *Service) clampOutputTokens(acct *Account, model string, body map[string]any) error {
	key := ""
	if body["max_tokens"] != nil {
		key = "max_tokens"
	} else if body["max_completion_tokens"] != nil {
		key = "max_completion_tokens"
	}
	if key == "" {
		return nil
	}
	raw := body[key]
	if _, isBool := raw.(bool); isBool {
		return newError(KindBadRequest, 400, "", "%s must be a positive integer", key)
	}
	requested := asInt(raw)
	if requested <= 0 {
		return newError(KindBadRequest, 400, "", "%s must be a positive integer", key)
	}
	limit := s.modelOutputLimit(acct, model)
	if requested > limit {
		body[key] = limit
	}
	return nil
}

func (s *Service) chatHeaders(acct *Account, benefit bool) map[string]string {
	headers := map[string]string{
		"Content-Type":    "application/json",
		"Accept":          "text/event-stream",
		"x-auth-token":    acct.Auth.str("cloud_dragon_token"),
		"x-snap-traceid":  randHex(16),
		"X-Language":      "zh-cn",
		"app-id":          "CodeAgent3.0",
		"is_confidential": "false",
	}
	if benefit {
		headers["maas_type"] = "benefit"
	}
	return headers
}

// CodeArtsStream 把华为云 SSE 归一成标准 OpenAI chunk 序列。
type CodeArtsStream struct {
	raw        io.ReadCloser
	reader     *bufio.Reader
	model      string
	acct       *Account
	svc        *Service
	pending    []byte
	done       bool
	finishSent bool
	lastText   string
	usage      map[string]any
	created    int64
	closed     bool
	finished   bool
}

func newCodeArtsStream(raw io.ReadCloser, model string, acct *Account, svc *Service) *CodeArtsStream {
	return &CodeArtsStream{
		raw:     raw,
		reader:  bufio.NewReaderSize(raw, 64*1024),
		model:   model,
		acct:    acct,
		svc:     svc,
		created: time.Now().Unix(),
	}
}

func (st *CodeArtsStream) Close() {
	if st.closed {
		return
	}
	st.closed = true
	if st.raw != nil {
		_ = st.raw.Close()
	}
	if st.svc != nil && st.acct != nil {
		st.svc.Release(st.acct)
	}
}

func (st *CodeArtsStream) readLine() ([]byte, error) {
	return st.reader.ReadBytes('\n')
}

func (st *CodeArtsStream) embeddedError(data []byte) error {
	text := string(data)
	if text == "[DONE]" {
		return nil
	}
	var payload map[string]any
	if json.Unmarshal(data, &payload) != nil || payload == nil {
		return nil
	}
	code := payload["error_code"]
	if code == nil {
		code = payload["code"]
	}
	if code == nil || str(code) == "" || str(code) == "0" {
		return nil
	}
	message := str(payload["error_msg"])
	if message == "" {
		message = str(payload["message"])
	}
	if message == "" {
		message = text
	}
	message = truncate(message, 300)
	lowered := strings.ToLower(message)
	if isQuotaExhaustedMessage(message) {
		return newError(KindUpstream, 429, "quota_exhausted", "%s", message)
	}
	if strings.Contains(lowered, "request param is invalid") ||
		strings.Contains(lowered, "request model is not multimodal") ||
		strings.Contains(lowered, "tool function cannot empty") ||
		isModelPermissionMessage(message) {
		return newError(KindBadRequest, 400, str(code), "%s", message)
	}
	return newError(KindUpstream, 502, str(code), "%s", message)
}

// Preflight 读到首个 data 事件，抛出 HTTP 200 里内嵌的业务错误或空流异常。
func (st *CodeArtsStream) Preflight() error {
	for {
		line, err := st.readLine()
		if len(line) == 0 && err != nil {
			if errors.Is(err, io.EOF) {
				return newError(KindUnavailable, 502, "", "CodeArts 上游返回空流")
			}
			return err
		}
		stripped := bytes.TrimSpace(line)
		if !bytes.HasPrefix(stripped, []byte("data:")) {
			if errors.Is(err, io.EOF) {
				return newError(KindUnavailable, 502, "", "CodeArts 上游返回空流")
			}
			continue
		}
		data := bytes.TrimSpace(stripped[5:])
		if len(data) == 0 {
			continue
		}
		st.pending = append([]byte{}, line...)
		if err := st.embeddedError(data); err != nil {
			return err
		}
		return nil
	}
}

func (st *CodeArtsStream) chunk(delta map[string]any, finish any) string {
	if delta == nil {
		delta = map[string]any{}
	}
	payload := map[string]any{
		"id":      "chatcmpl-codearts",
		"object":  "chat.completion.chunk",
		"created": st.created,
		"model":   st.model,
		"choices": []any{map[string]any{
			"index": 0, "delta": delta, "finish_reason": finish,
		}},
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func (st *CodeArtsStream) textDelta(text string) string {
	if text == "" || text == st.lastText {
		return ""
	}
	var delta string
	if strings.HasPrefix(text, st.lastText) {
		delta = text[len(st.lastText):]
	} else {
		delta = text
	}
	st.lastText = text
	if delta == "" {
		return ""
	}
	return st.chunk(map[string]any{"content": delta}, nil)
}

// Next 返回下一个标准 OpenAI chunk（不含 "data: " 前缀）。
// 流结束时返回 "[DONE]" 与 nil；随后再调用返回 io.EOF。
func (st *CodeArtsStream) Next() (string, error) {
	if st.finished {
		return "", io.EOF
	}
	for {
		var line []byte
		var err error
		if st.pending != nil {
			line, st.pending = st.pending, nil
		} else {
			line, err = st.readLine()
		}
		if len(line) == 0 && err != nil {
			if errors.Is(err, io.EOF) {
				if st.finishSent || st.done {
					st.done = true
				} else {
					st.Close()
					return "", newError(KindUnavailable, 502, "", "CodeArts 流式响应提前中断")
				}
			} else {
				st.Close()
				return "", err
			}
		}
		if len(line) > 0 {
			stripped := bytes.TrimSpace(line)
			if bytes.HasPrefix(stripped, []byte("data:")) {
				data := bytes.TrimSpace(stripped[5:])
				if len(data) > 0 {
					text := string(data)
					if text == "[DONE]" {
						st.done = true
					} else if e := st.embeddedError(data); e != nil {
						st.Close()
						return "", e
					} else {
						out, err := st.processEvent(data)
						if err != nil {
							st.Close()
							return "", err
						}
						if out != "" {
							return out, nil
						}
						if st.done {
							break
						}
						continue
					}
				}
			}
		}
		if st.done {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			st.Close()
			return "", err
		}
	}
	// 收尾：finish chunk + usage + [DONE]
	if !st.finishSent {
		st.finishSent = true
		return st.chunk(map[string]any{}, "stop"), nil
	}
	if st.usage != nil {
		usage := st.usage
		st.usage = nil
		payload := map[string]any{
			"id":      "chatcmpl-codearts",
			"object":  "chat.completion.chunk",
			"created": st.created,
			"model":   st.model,
			"choices": []any{},
			"usage":   usage,
		}
		b, _ := json.Marshal(payload)
		return string(b), nil
	}
	st.finished = true
	return "[DONE]", nil
}

func (st *CodeArtsStream) processEvent(data []byte) (string, error) {
	var payload map[string]any
	if json.Unmarshal(data, &payload) != nil || payload == nil {
		return "", nil
	}
	if usage, ok := payload["usage"].(map[string]any); ok {
		st.usage = usage
	}
	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		choice, _ := choices[0].(map[string]any)
		if choice == nil {
			choice = map[string]any{}
		}
		delta, ok := choice["delta"].(map[string]any)
		if !ok {
			if message, ok := choice["message"].(map[string]any); ok {
				delta = map[string]any{
					"role":    firstNonEmpty(str(message["role"]), "assistant"),
					"content": message["content"],
				}
				if tc, ok := message["tool_calls"]; ok {
					delta["tool_calls"] = tc
				}
			} else {
				delta = map[string]any{}
			}
		}
		out := map[string]any{
			"id":      firstNonEmpty(str(payload["id"]), "chatcmpl-codearts"),
			"object":  "chat.completion.chunk",
			"created": asInt(payload["created"]),
			"model":   firstNonEmpty(str(payload["model"]), st.model),
			"choices": []any{map[string]any{
				"index":         choice["index"],
				"delta":         delta,
				"finish_reason": choice["finish_reason"],
			}},
		}
		if out["created"] == 0 {
			out["created"] = st.created
		}
		if out["choices"].([]any)[0].(map[string]any)["index"] == nil {
			out["choices"].([]any)[0].(map[string]any)["index"] = 0
		}
		if choice["finish_reason"] != nil && str(choice["finish_reason"]) != "" {
			st.finishSent = true
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}
	if delta, ok := payload["delta"].(map[string]any); ok {
		return st.chunk(delta, nil), nil
	}
	if textValue, ok := payload["text"]; ok {
		text := str(textValue)
		if strings.TrimSpace(text) == "[DONE]" || strings.ToLower(strings.TrimSpace(text)) == "done" {
			st.done = true
			return "", nil
		}
		return st.textDelta(text), nil
	}
	if output, ok := payload["output"].([]any); ok {
		var b strings.Builder
		for _, raw := range output {
			item, _ := raw.(map[string]any)
			if item != nil && str(item["type"]) == "output_text" {
				b.WriteString(str(item["text"]))
			}
		}
		return st.textDelta(b.String()), nil
	}
	return "", nil
}

// ChatResult 是一次打开成功的上游会话。
type ChatResult struct {
	Stream  *CodeArtsStream
	Account *Account
	Model   string
}

func isConcurrencyMessage(message string) bool {
	text := strings.ToLower(message)
	return strings.Contains(text, "并发会话") || strings.Contains(text, "tm.00001041") ||
		strings.Contains(text, "concurrent session") || strings.Contains(text, "maximum number of active")
}

// isQuotaExhaustedMessage 识别「当前账号积分/额度已耗尽」类错误，用于触发账号自动停用与自动轮转。
func isQuotaExhaustedMessage(message string) bool {
	lowered := strings.ToLower(message)
	return strings.Contains(message, "积分已耗尽") ||
		strings.Contains(message, "积分已用完") ||
		strings.Contains(message, "积分已用尽") ||
		strings.Contains(message, "积分用完") ||
		strings.Contains(message, "积分不足") ||
		strings.Contains(message, "额度已耗尽") ||
		strings.Contains(message, "额度已用尽") ||
		strings.Contains(message, "额度已用完") ||
		strings.Contains(message, "额度不足") ||
		strings.Contains(message, "免费额度") ||
		strings.Contains(message, "套餐额度") ||
		strings.Contains(message, "余额不足") ||
		strings.Contains(lowered, "quota exhausted") ||
		strings.Contains(lowered, "quota exceeded") ||
		strings.Contains(lowered, "credit exhausted") ||
		strings.Contains(lowered, "credits exhausted") ||
		strings.Contains(lowered, "credit is not enough") ||
		strings.Contains(lowered, "no remaining credit") ||
		strings.Contains(lowered, "insufficient credit") ||
		strings.Contains(lowered, "insufficient quota") ||
		strings.Contains(lowered, "out of credits")
}

// isModelPermissionMessage 识别「当前账号/出口无权调用该模型」类错误，避免把健康账号误打进冷却。
func isModelPermissionMessage(message string) bool {
	lowered := strings.ToLower(message)
	return strings.Contains(message, "无权调用该模型") ||
		strings.Contains(lowered, "not authorized to call this model") ||
		strings.Contains(lowered, "not authorized to access this model") ||
		strings.Contains(lowered, "model is not registered") ||
		strings.Contains(lowered, "model not found") ||
		strings.Contains(lowered, "model does not exist")
}

func (s *Service) modelMissingMessage(model string, accounts []*Account) string {
	seen := map[string]bool{}
	ids := []string{}
	s.mu.Lock()
	for _, acct := range accounts {
		for _, item := range acct.Models {
			mid := strings.TrimSpace(item.ID)
			if mid != "" && !seen[mid] {
				seen[mid] = true
				ids = append(ids, mid)
			}
		}
	}
	s.mu.Unlock()
	base := strings.TrimSpace(model)
	text := fmt.Sprintf("CodeArts 出口的账号目录中没有模型「%s」。", base)
	if len(ids) > 0 {
		limit := len(ids)
		suffix := "。"
		if limit > 8 {
			limit = 8
			suffix = "…"
		}
		return text + "该出口可用模型：" + strings.Join(ids[:limit], "、") + suffix
	}
	return text
}

// clientChat 向 CodeArts 发起一次聊天请求（含并发重试）。
func (s *Service) clientChat(ctx context.Context, acct *Account, body map[string]any, sessionKey string) (*CodeArtsStream, string, error) {
	model := s.canonicalModel(acct, str(body["model"]))
	chatID := str(body["chat_id"])
	messages, _ := body["messages"].([]map[string]any)
	if !validChatID(chatID) {
		chatID = deriveChatID(sessionKey, messages)
	}
	sum := sha256.Sum256([]byte("codearts-session:" + chatID))
	sessionID := hex.EncodeToString(sum[:])[:32]
	upstream := make(map[string]any, len(body)+4)
	for k, v := range body {
		upstream[k] = v
	}
	upstream["model"] = model
	upstream["chat_id"] = chatID
	upstream["prompt_cache_key"] = chatID
	upstream["stream"] = true
	upstream["tool_stream"] = true
	if err := s.clampOutputTokens(acct, model, upstream); err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(upstream)
	if err != nil {
		return nil, "", err
	}
	headers := s.chatHeaders(acct, acct.IsBenefit(model))
	signed, err := s.signedHeaders(acct, http.MethodPost, s.EP.SnapHost+EPChat, headers, raw)
	if err != nil {
		return nil, "", err
	}
	headers = signed
	headers["Chat-Id"] = chatID
	headers["Session-Id"] = sessionID
	if otSessionEnabled() {
		ot := otSessionID(acct.UID)
		headers["x-ot-session-id"] = ot
		headers["user-session-id"] = ot
		headers["x-ot-trace-id"] = randHex(16)
	}
	cfg := LoadConfig(s.AccountsDir)
	timeout := time.Duration(cfg.StreamTimeoutSeconds * float64(time.Second))
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequest(http.MethodPost, s.EP.SnapHost+EPChat, bytes.NewReader(raw))
		if err != nil {
			return nil, "", err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		client, err := s.clientFor(acct.UID, acct.Proxy, acct.Auth.str("cloud_dragon_token"), timeout)
		if err != nil {
			return nil, "", err
		}
		resp, err := client.Do(req.WithContext(ctx))
		if err != nil {
			return nil, "", newError(KindUnavailable, 0, "", "连不上 CodeArts 聊天接口：%v", err)
		}
		if resp.StatusCode >= 400 {
			rawErr, _ := readAllLimit(resp.Body, 256*1024)
			_ = resp.Body.Close()
			message := errorText(rawErr)
			switch {
			case isQuotaExhaustedMessage(message):
				return nil, "", newError(KindUpstream, 429, "quota_exhausted", "%s", message)
			case isModelPermissionMessage(message):
				return nil, "", newError(KindBadRequest, 400, "", "%s", message)
			case resp.StatusCode == 401 || resp.StatusCode == 403:
				return nil, "", newError(KindAuth, resp.StatusCode, "", "%s", message)
			case resp.StatusCode == 400 && isConcurrencyMessage(message):
				lastErr = newError(KindUpstream, 429, "TM.00001041", "%s", message)
				if attempt < 2 {
					time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
					continue
				}
				return nil, "", lastErr
			case resp.StatusCode == 400:
				return nil, "", newError(KindBadRequest, 400, "", "%s", message)
			case resp.StatusCode == 429:
				return nil, "", newError(KindUpstream, 429, "429", "%s", message)
			default:
				return nil, "", newError(KindUpstream, resp.StatusCode, "", "CodeArts 返回 HTTP %d：%s", resp.StatusCode, message)
			}
		}
		stream := newCodeArtsStream(resp.Body, model, acct, nil)
		if err := stream.Preflight(); err != nil {
			stream.Close()
			if isConcurrencyMessage(err.Error()) {
				lastErr = err
				if attempt < 2 {
					time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
					continue
				}
			}
			return nil, "", err
		}
		stream.svc = s
		return stream, model, nil
	}
	if lastErr != nil {
		return nil, "", lastErr
	}
	return nil, "", newError(KindUpstream, 429, "TM.00001041", "CodeArts 并发会话已满")
}

// OpenChat 选号、续期、发现模型并打开 SSE。
func (s *Service) OpenChat(ctx context.Context, body map[string]any, sessionKey string, allowed map[string]bool) (*ChatResult, error) {
	cfg := LoadConfig(s.AccountsDir)
	if !cfg.Enabled {
		return nil, newError(KindBadRequest, 400, "", "CodeArts 出口未启用：请到设置页打开「启用 CodeArts 出口」。")
	}
	s.ensureLoaded()
	model := str(body["model"])
	exclude := map[string]bool{}
	var missingModelAccounts []*Account
	var lastErr error
	s.mu.Lock()
	attempts := len(s.accounts) + 1
	s.mu.Unlock()
	if attempts < 2 {
		attempts = 2
	}
	const maxBusyWaits = 300 // 最多等待 15 秒（300 * 50ms），不消耗切号次数
	busyWaits := 0
	for attemptsDone := 0; attemptsDone < attempts; {
		acct := s.Pick(model, sessionKey, exclude, allowed)
		if acct == nil {
			busy := false
			now := s.now()
			s.mu.Lock()
			for _, a := range s.accounts {
				if exclude[a.UID] {
					continue
				}
				if allowed != nil && !allowed[a.UID] {
					continue
				}
				if creditsExhaustedLocked(a) || !a.Healthy(now) {
					continue
				}
				if a.IsModelDisabled(model) {
					continue
				}
				if resolved, ok := a.ResolveModel(model); ok && a.IsModelDisabled(resolved) {
					continue
				}
				if a.ActiveConcurrent > 0 {
					busy = true
					break
				}
			}
			s.mu.Unlock()
			if busy && busyWaits < maxBusyWaits {
				busyWaits++
				select {
				case <-ctx.Done():
					return nil, newError(KindUnavailable, 503, "", "请求已取消")
				case <-time.After(50 * time.Millisecond):
					continue
				}
			}
			break
		}
		attemptsDone++
		if !s.Acquire(acct) {
			exclude[acct.UID] = true
			continue
		}
		if err := s.ensureToken(acct); err != nil {
			s.Release(acct)
			exclude[acct.UID] = true
			lastErr = err
			if IsAuthError(err) {
				s.NoteError(acct, err.Error(), false, true)
			}
			continue
		}
		_ = s.EnsureModels(acct, false, 8*time.Second)
		s.mu.Lock()
		missing := model != "" && len(acct.Models) > 0 && !acct.HasModel(model)
		modelDisabled := false
		if !missing && model != "" {
			if acct.IsModelDisabled(model) {
				modelDisabled = true
			} else if resolved, ok := acct.ResolveModel(model); ok && acct.IsModelDisabled(resolved) {
				modelDisabled = true
			}
		}
		s.mu.Unlock()
		if missing {
			missingModelAccounts = append(missingModelAccounts, acct)
			exclude[acct.UID] = true
			s.Release(acct)
			continue
		}
		if modelDisabled {
			exclude[acct.UID] = true
			s.Release(acct)
			continue
		}
		stream, used, err := s.clientChat(ctx, acct, body, sessionKey)
		if err != nil {
			s.Release(acct)
			exclude[acct.UID] = true
			lastErr = err
			switch errorKind(err) {
			case KindBadRequest:
				if isModelPermissionMessage(err.Error()) {
					continue
				}
				return nil, err
			case KindAuth:
				s.NoteError(acct, err.Error(), false, true)
			case KindUpstream:
				if isQuotaExhaustedMessage(err.Error()) {
					s.NoteQuotaExhausted(acct, err.Error())
				} else {
					var ce *Error
					soft := false
					if asError(err, &ce) && (ce.Status == 429 || strings.Contains(ce.Code, "429")) {
						soft = true
					}
					s.NoteError(acct, err.Error(), soft, false)
				}
			case KindUnavailable:
				s.NoteError(acct, err.Error(), true, false)
			default:
				s.NoteError(acct, err.Error(), false, false)
			}
			continue
		}
		s.NoteSuccess(acct)
		s.bindSession(sessionKey, acct.UID)
		return &ChatResult{Stream: stream, Account: acct, Model: used}, nil
	}
	if lastErr == nil && len(missingModelAccounts) > 0 {
		return nil, newError(KindBadRequest, 400, "", "%s", s.modelMissingMessage(model, missingModelAccounts))
	}
	if lastErr != nil {
		return nil, lastErr
	}
	reasons := []string{}
	now := s.now().Unix()
	s.mu.Lock()
	for _, acct := range s.accounts {
		if acct.Disabled {
			reasons = append(reasons, acct.Nickname+" 已停用："+firstNonEmpty(acct.DisabledReason, "手动停用"))
		} else if acct.CoolUntil > float64(now) {
			reasons = append(reasons, acct.Nickname+" 冷却中："+firstNonEmpty(acct.LastError, "稍后重试"))
		}
	}
	s.mu.Unlock()
	if len(reasons) > 2 {
		reasons = reasons[:2]
	}
	if len(reasons) > 0 {
		return nil, newError(KindUnavailable, 503, "", "没有可用的 CodeArts 账号：%s", strings.Join(reasons, "；"))
	}
	return nil, newError(KindUnavailable, 503, "", "没有可用的 CodeArts 账号：请在看板「账号」页添加并启用至少一个账号。")
}
