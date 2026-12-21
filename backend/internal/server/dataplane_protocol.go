package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/protocol"
)

// handleResponses 处理 /v1/responses 系列。
func (d *DataPlane) handleResponses(w http.ResponseWriter, r *http.Request) {
	d.responsesCore(w, r, nil)
}

// handleResponsesPinned 处理 pinned responses 路由。
func (d *DataPlane) handleResponsesPinned(w http.ResponseWriter, r *http.Request, acc *core.Account) {
	d.responsesCore(w, r, acc)
}

// responsesCore 把 Responses 请求转成 chat 后转发，再转回 Responses 形态。
func (d *DataPlane) responsesCore(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if !d.acquireKey(record) {
		w.Header().Set("Retry-After", "1")
		d.jsonError(w, http.StatusTooManyRequests, "concurrency limit reached")
		return
	}
	defer d.releaseKey(record)

	if r.Method != http.MethodPost {
		d.notFoundFor(w, "not found")
		return
	}
	body, ok := d.readBody(w, r)
	if !ok {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		d.jsonError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	// 本地 WebAgent（web_search/web_fetch 工具执行 + 多轮 tool_call 续写）：
	// 开关关闭或请求未声明 web 工具时返回 false，继续常规 Responses 转换。
	if d.responsesWebAgent(w, r, req, record, pinned) {
		return
	}
	chat, err := protocol.ResponsesToChat(req)
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	// 上游是按 chat 协议的 SSE 说话，所以流式开关必须回写到转换后的请求体里
	// （ResponsesToChat 按契约不把 stream 透传进 chat 字段）。
	stream, _ := req["stream"].(bool)
	if stream {
		chat["stream"] = true
	}
	chatBody, err := json.Marshal(chat)
	if err != nil {
		d.jsonError(w, http.StatusInternalServerError, "序列化失败")
		return
	}
	model, _ := chat["model"].(string)
	if strings.TrimSpace(model) == "" {
		d.jsonError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	realm := d.realmFor(r, record)
	if !realmIsWorkBuddy(realm) {
		d.jsonError(w, http.StatusNotImplemented, "realm not handled by go backend")
		return
	}
	prepared, err := d.prepareChatBody(chatBody)
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	keyID := autoRecordKeyID(record)
	prepared.Model = model
	prepared.Stream = stream
	prepared.SessionKey = extractSessionKey(r, req, keyID)
	prepared.PrefixKey = extractPrefixKey(req, keyID)
	rec := d.newUsageRecorder(record, realm, model, stream, time.Now())
	resp, acc, status, err := d.sendChat(r.Context(), r, pinned, record, realm, prepared)
	if err != nil {
		rec.setAccount(acc)
		rec.fail(status, err.Error())
		d.jsonError(w, status, err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	rec.setAccount(acc)

	if !stream {
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			rec.fail(http.StatusBadGateway, "读取上游响应失败")
			d.jsonError(w, http.StatusBadGateway, "读取上游响应失败")
			return
		}
		rec.observeBody(payload)
		var chatResp map[string]any
		if err := json.Unmarshal(payload, &chatResp); err != nil {
			rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
			d.jsonError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
			return
		}
		out := protocol.ChatToResponse(chatResp, req)
		writeJSON(w, http.StatusOK, out)
		rec.succeed()
		return
	}

	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.ResponsesStreamState{Model: model, Request: req}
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
				if events, derr := protocol.StreamResponsesDone(state); derr == nil {
					_ = sw.WriteEvents(events)
				}
			} else if !ctxDone(r.Context()) {
				d.logger.Warn("responses 流中断", "err", err)
				msg := "responses stream interrupted: " + err.Error()
				rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
				_ = sw.WriteEvents(protocol.StreamResponsesError(state, msg, "upstream_stream_error"))
			} else {
				rec.abort("client_aborted")
			}
			return
		}
		if strings.TrimSpace(data) == "[DONE]" {
			rec.succeed()
			if events, derr := protocol.StreamResponsesDone(state); derr == nil {
				_ = sw.WriteEvents(events)
			}
			return
		}
		rec.observeChunk(data)
		events, err := protocol.StreamResponsesEvents([]byte(data), state)
		if err != nil {
			continue
		}
		if err := sw.WriteEvents(events); err != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

// handleResponsesCompact 处理 compaction 请求。
func (d *DataPlane) handleResponsesCompact(w http.ResponseWriter, r *http.Request) {
	d.responsesCompactCore(w, r, nil)
}

// handleResponsesCompactPinned 处理 pinned compaction。
func (d *DataPlane) handleResponsesCompactPinned(w http.ResponseWriter, r *http.Request, acc *core.Account) {
	d.responsesCompactCore(w, r, acc)
}

func (d *DataPlane) responsesCompactCore(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if !d.acquireKey(record) {
		w.Header().Set("Retry-After", "1")
		d.jsonError(w, http.StatusTooManyRequests, "concurrency limit reached")
		return
	}
	defer d.releaseKey(record)

	if r.Method != http.MethodPost {
		d.notFoundFor(w, "not found")
		return
	}
	body, ok := d.readBody(w, r)
	if !ok {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		d.jsonError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	chat := protocol.CompactResponsesRequest(req)
	chatBody, err := json.Marshal(chat)
	if err != nil {
		d.jsonError(w, http.StatusInternalServerError, "序列化失败")
		return
	}
	model, _ := chat["model"].(string)
	if strings.TrimSpace(model) == "" {
		d.jsonError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	realm := d.realmFor(r, record)
	if !realmIsWorkBuddy(realm) {
		d.jsonError(w, http.StatusNotImplemented, "realm not handled by go backend")
		return
	}
	prepared, err := d.prepareChatBody(chatBody)
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	keyID := autoRecordKeyID(record)
	prepared.Model = model
	prepared.SessionKey = extractSessionKey(r, req, keyID)
	prepared.PrefixKey = extractPrefixKey(req, keyID)
	rec := d.newUsageRecorder(record, realm, model, false, time.Now())
	resp, acc, status, err := d.sendChat(r.Context(), r, pinned, record, realm, prepared)
	if err != nil {
		rec.setAccount(acc)
		rec.fail(status, err.Error())
		d.jsonError(w, status, err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	rec.setAccount(acc)
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		rec.fail(http.StatusBadGateway, "读取上游响应失败")
		d.jsonError(w, http.StatusBadGateway, "读取上游响应失败")
		return
	}
	rec.observeBody(payload)
	var chatResp map[string]any
	if err := json.Unmarshal(payload, &chatResp); err != nil {
		rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
		d.jsonError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
		return
	}
	out, err := protocol.ResponsesCompactionResponse(chatResp, req)
	if err != nil {
		rec.fail(http.StatusBadGateway, err.Error())
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
	rec.succeed()
}

// handleMessages 处理 /v1/messages。
func (d *DataPlane) handleMessages(w http.ResponseWriter, r *http.Request) {
	d.messagesCore(w, r, nil)
}

// handleMessagesPinned 处理 pinned messages。
func (d *DataPlane) handleMessagesPinned(w http.ResponseWriter, r *http.Request, acc *core.Account) {
	d.messagesCore(w, r, acc)
}

func (d *DataPlane) messagesCore(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if !d.anthropicEnabled() {
		d.writeAnthropicError(w, http.StatusNotFound, "anthropic messages api is disabled")
		return
	}
	if !d.acquireKey(record) {
		w.Header().Set("Retry-After", "1")
		d.writeAnthropicError(w, http.StatusTooManyRequests, "concurrency limit reached")
		return
	}
	defer d.releaseKey(record)

	if r.Method != http.MethodPost {
		d.notFoundFor(w, "not found")
		return
	}
	body, ok := d.readBody(w, r)
	if !ok {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	chat, err := protocol.MessagesToChat(req)
	if err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, err.Error())
		return
	}
	chatBody, err := json.Marshal(chat)
	if err != nil {
		d.writeAnthropicError(w, http.StatusInternalServerError, "序列化失败")
		return
	}
	model, _ := chat["model"].(string)
	if strings.TrimSpace(model) == "" {
		d.writeAnthropicError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(model) {
		d.writeAnthropicError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	realm := d.realmFor(r, record)
	if !realmIsWorkBuddy(realm) {
		d.writeAnthropicError(w, http.StatusNotImplemented, "realm not handled by go backend")
		return
	}
	stream, _ := req["stream"].(bool)
	prepared, err := d.prepareChatBody(chatBody)
	if err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, err.Error())
		return
	}
	keyID := autoRecordKeyID(record)
	prepared.Model = model
	prepared.Stream = stream
	prepared.SessionKey = extractSessionKey(r, req, keyID)
	prepared.PrefixKey = extractPrefixKey(req, keyID)
	rec := d.newUsageRecorder(record, realm, model, stream, time.Now())
	resp, acc, status, err := d.sendChat(r.Context(), r, pinned, record, realm, prepared)
	if err != nil {
		rec.setAccount(acc)
		rec.fail(status, err.Error())
		d.writeAnthropicError(w, status, err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	rec.setAccount(acc)

	if !stream {
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			rec.fail(http.StatusBadGateway, "读取上游响应失败")
			d.writeAnthropicError(w, http.StatusBadGateway, "读取上游响应失败")
			return
		}
		rec.observeBody(payload)
		var chatResp map[string]any
		if err := json.Unmarshal(payload, &chatResp); err != nil {
			rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
			d.writeAnthropicError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
			return
		}
		writeJSON(w, http.StatusOK, protocol.ChatToMessages(chatResp, req))
		rec.succeed()
		return
	}

	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.MessagesStreamState{}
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
				if events, derr := protocol.StreamMessagesDone(state); derr == nil {
					_ = sw.WriteEvents(events)
				}
			} else if !ctxDone(r.Context()) {
				d.logger.Warn("messages 流中断", "err", err)
				msg := "messages stream interrupted: " + err.Error()
				rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
				_ = sw.WriteEvents(protocol.StreamMessagesError(state, msg))
			} else {
				rec.abort("client_aborted")
			}
			return
		}
		if strings.TrimSpace(data) == "[DONE]" {
			rec.succeed()
			if events, derr := protocol.StreamMessagesDone(state); derr == nil {
				_ = sw.WriteEvents(events)
			}
			return
		}
		rec.observeChunk(data)
		events, err := protocol.StreamMessagesEvents([]byte(data), state)
		if err != nil {
			continue
		}
		if err := sw.WriteEvents(events); err != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

// handleMessagesCount 处理 count_tokens。
func (d *DataPlane) handleMessagesCount(w http.ResponseWriter, r *http.Request) {
	d.messagesCountCore(w, r)
}

// handleMessagesCountPinned 处理 pinned count_tokens。
func (d *DataPlane) handleMessagesCountPinned(w http.ResponseWriter, r *http.Request, _ *core.Account) {
	d.messagesCountCore(w, r)
}

func (d *DataPlane) messagesCountCore(w http.ResponseWriter, r *http.Request) {
	if _, ok := d.authorizeAPI(w, r); !ok {
		return
	}
	if !d.anthropicEnabled() {
		d.writeAnthropicError(w, http.StatusNotFound, "anthropic messages api is disabled")
		return
	}
	if r.Method != http.MethodPost {
		d.notFoundFor(w, "not found")
		return
	}
	body, ok := d.readBody(w, r)
	if !ok {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	writeJSON(w, http.StatusOK, protocol.CountTokensMessages(req))
}

// writeAnthropicError 输出 Anthropic 错误信封。
func (d *DataPlane) writeAnthropicError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, protocol.AnthropicErrorObj(status, message))
}

// anthropicEnabled 报告 settings.enable_anthropic_messages 是否开启（默认开启）。
func (d *DataPlane) anthropicEnabled() bool {
	if d.settings == nil {
		return true
	}
	data, err := d.settings.Load()
	if err != nil {
		return true
	}
	raw, ok := data["enable_anthropic_messages"]
	if !ok {
		return true
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil {
		return true
	}
	return enabled
}
