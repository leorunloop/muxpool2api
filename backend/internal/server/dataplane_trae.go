package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/provider/trae"
)

// traeGateMessage 与 Python 的 503 / 400 文案保持一致。
const traeGateMessage = "Trae 出口未启用：请到设置页打开「启用 Trae 国内版出口」。"

// ---------------------------------------------------------------------------
// Manager 生命周期（每个 DataPlane 一个懒建单例）
// ---------------------------------------------------------------------------

type traeState struct {
	mu      sync.Mutex
	manager *trae.Manager
}

var traeStates sync.Map // *DataPlane -> *traeState

func (d *DataPlane) traeManager() (*trae.Manager, error) {
	value, _ := traeStates.LoadOrStore(d, &traeState{})
	state := value.(*traeState)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.manager != nil {
		return state.manager, nil
	}
	settings := d.settings
	if settings == nil {
		settings = core.OpenSettings(d.cfg.AccountsDir)
	}
	m, err := trae.NewManager(settings, d.cfg.AccountsDir, d.registry)
	if err != nil {
		return nil, err
	}
	state.manager = m
	return m, nil
}

// traeRealmStats 给 /health 汇聚用：Trae 账号池的总数与可用数。
func (d *DataPlane) traeRealmStats() (accounts, ready int) {
	m, err := d.traeManager()
	if err != nil {
		return 0, 0
	}
	return m.Pool().Counts()
}

// ---------------------------------------------------------------------------
// 数据面入口
// ---------------------------------------------------------------------------

// traeDataPlane 处理 realm=trae 的推理端点。
// pinned != nil 时钉在 pinned.UID 对应的 trae 账号。
func (d *DataPlane) traeDataPlane(w http.ResponseWriter, r *http.Request, pinned *core.Account) bool {
	path := r.URL.Path
	if _, rest, ok := splitPinned(path); ok {
		path = rest
	}
	if pinned != nil && path != "/v1/models" && path != "/models" {
		m, err := d.traeManager()
		if err != nil {
			d.jsonError(w, http.StatusBadGateway, err.Error())
			return true
		}
		if m.Pool().Get(pinned.UID) == nil {
			d.notFoundFor(w, "trae account not found: "+pinned.UID)
			return true
		}
	}
	switch path {
	case "/v1/models", "/models":
		d.traeModels(w, r)
		return true
	case "/v1/chat/completions", "/chat/completions":
		d.traeChat(w, r, pinned, kindChat)
		return true
	case "/v1/completions", "/completions":
		d.traeChat(w, r, pinned, kindCompletions)
		return true
	case "/v1/responses", "/responses":
		d.traeResponses(w, r, pinned, false)
		return true
	case "/v1/responses/compact":
		d.traeResponses(w, r, pinned, true)
		return true
	case "/v1/messages", "/messages":
		d.traeMessages(w, r, pinned)
		return true
	case "/v1/messages/count_tokens":
		d.traeMessagesCount(w, r)
		return true
	}
	return false
}

// traeHTTPStatus 把 trae.Error 映射为 Python `_trae_error` 的 HTTP 状态。
func traeHTTPStatus(err error) int {
	var te *trae.Error
	if errors.As(err, &te) {
		switch te.Kind {
		case trae.KindBadRequest:
			return http.StatusBadRequest
		case trae.KindNotFound, trae.KindConflict:
			return http.StatusConflict
		case trae.KindUpstream:
			if te.Status == http.StatusTooManyRequests {
				return http.StatusTooManyRequests
			}
		case trae.KindAuth, trae.KindUnavailable:
			return http.StatusBadGateway
		}
	}
	return http.StatusBadGateway
}

func traeErrorType(status int) string {
	if status == http.StatusTooManyRequests {
		return "rate_limit_error"
	}
	return "invalid_request_error"
}

// traeAdminError 输出管理路由的错误（Python `_trae_admin_error` 的映射）。
func (d *DataPlane) traeAdminError(w http.ResponseWriter, err error) {
	d.jsonError(w, traeHTTPStatus(err), err.Error())
}

// traeAnthropicError 输出 Anthropic 错误信封，类型按 Python `_trae_anthropic_error`。
func (d *DataPlane) traeAnthropicError(w http.ResponseWriter, err error) {
	status := traeHTTPStatus(err)
	kind := "api_error"
	switch status {
	case http.StatusBadRequest, http.StatusConflict:
		kind = "invalid_request_error"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	}
	writeJSON(w, status, map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    kind,
			"message": err.Error(),
		},
	})
}

// traeAllowed 把密钥的账号白名单转成 OpenChat 的 allowed 集合；nil 表示不限。
func traeAllowed(pinned *core.Account, record *apiKeyRecord) map[string]bool {
	if pinned != nil {
		return map[string]bool{pinned.UID: true}
	}
	if record == nil || len(record.Accounts) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(record.Accounts))
	for _, uid := range record.Accounts {
		allowed[uid] = true
	}
	return allowed
}

// traeStringValue 把 payload 中的标量转成字符串（Python str() 的近似）。
func traeStringValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func traePayloadString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key]; ok && v != nil {
			if s := strings.TrimSpace(traeStringValue(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// /v1/models
// ---------------------------------------------------------------------------

func (d *DataPlane) traeModels(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.notFoundFor(w, "not found")
		return
	}
	m, err := d.traeManager()
	if err != nil {
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	if !m.Config().Enabled {
		d.jsonError(w, http.StatusServiceUnavailable, traeGateMessage)
		return
	}
	entries, meta := m.Models(false)
	runtime, disabledCounts := d.modelListRuntimeFor(realmTrae)
	data := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		id, _ := entry["id"].(string)
		if record != nil && !record.allowedModel(id) {
			continue
		}
		data = append(data, annotateEntryDisabledAccounts(entry, disabledCounts))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object":  "list",
		"data":    data,
		"realm":   realmTrae,
		"catalog": meta,
		"runtime": runtime,
	})
}

// ---------------------------------------------------------------------------
// chat / completions
// ---------------------------------------------------------------------------

func (d *DataPlane) traeChat(w http.ResponseWriter, r *http.Request, pinned *core.Account, kind pathKind) {
	start := time.Now()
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
	if kind == kindCompletions {
		converted, cerr := completionsToChatBody(body)
		if cerr != nil {
			d.jsonError(w, http.StatusBadRequest, cerr.Error())
			return
		}
		body = converted
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		d.jsonError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	model := strings.TrimSpace(traeStringValue(payload["model"]))
	if model == "" {
		// Python `_handle_trae_chat` 的默认模型。
		model = "doubao-seed-2.0-code"
		payload["model"] = model
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	stream, _ := payload["stream"].(bool)

	m, err := d.traeManager()
	if err != nil {
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	if !m.Config().Enabled {
		// Python 在 _open_trae_chat 里抛 TraeBadRequest，聊天路径得到 400。
		d.jsonError(w, http.StatusBadRequest, traeGateMessage)
		return
	}
	chatBody, err := trae.BuildChatBody(payload, extractSessionKey(r, payload, autoRecordKeyID(record)))
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return
	}

	rec := d.newUsageRecorder(record, realmTrae, model, stream, start)
	up, acct, err := m.OpenChat(r.Context(), chatBody, traeAllowed(pinned, record))
	if err != nil {
		rec.setAccount(traeUsageAccount(acct))
		rec.fail(traeHTTPStatus(err), err.Error())
		d.jsonError(w, traeHTTPStatus(err), err.Error())
		return
	}
	defer up.Close()
	rec.setAccount(traeUsageAccount(acct))

	if stream {
		if kind == kindCompletions {
			d.traeRelayCompletionsStream(w, r, up, model, rec)
			return
		}
		d.traeRelayChatStream(w, r, up, rec)
		return
	}

	chatResp, err := trae.Aggregate(up, model)
	if err != nil {
		rec.fail(http.StatusBadGateway, "upstream stream error: "+err.Error())
		d.jsonError(w, http.StatusBadGateway, "upstream stream error: "+err.Error())
		return
	}
	out, err := json.Marshal(chatResp)
	if err != nil {
		rec.fail(http.StatusBadGateway, "序列化失败")
		d.jsonError(w, http.StatusBadGateway, "序列化失败")
		return
	}
	rec.observeBody(out)
	if kind == kindCompletions {
		converted, cerr := chatToTextCompletion(out, model)
		if cerr != nil {
			rec.fail(http.StatusBadGateway, cerr.Error())
			d.jsonError(w, http.StatusBadGateway, cerr.Error())
			return
		}
		out = converted
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
	rec.succeed()
}

// traeNormalizeChat 把 protocol 转换结果做一次 JSON 往返，得到与 Python dict 一致的通用形状。
func traeNormalizeChat(chat map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(chat)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func traeUsageAccount(acct *trae.Account) *core.Account {
	if acct == nil {
		return nil
	}
	return &core.Account{UID: acct.UID}
}

// traeRelayChatStream 把 Trae 转换后的 OpenAI chat SSE 逐帧透传给客户端（零缓冲）。
func (d *DataPlane) traeRelayChatStream(w http.ResponseWriter, r *http.Request, up *trae.Stream, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := up.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
			} else if !ctxDone(r.Context()) {
				msg := "upstream stream interrupted: " + err.Error()
				rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
				frame := protocol.ChatStreamErrorFrame(msg, "upstream_stream_error")
				if payload, merr := json.Marshal(frame); merr == nil {
					_ = sw.WriteChunk(string(payload))
				}
			} else {
				rec.abort("client_aborted")
			}
			sw.Finish()
			return
		}
		rec.observeChunk(data)
		if err := sw.WriteChunk(data); err != nil {
			rec.abort("client_aborted")
			return
		}
		if strings.TrimSpace(data) == "[DONE]" {
			rec.succeed()
			return
		}
	}
}

// traeRelayCompletionsStream 把 chat SSE 逐帧转成 legacy completions SSE。
func (d *DataPlane) traeRelayCompletionsStream(w http.ResponseWriter, r *http.Request, up *trae.Stream, model string, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := up.Next()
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
		if err := sw.WriteChunk(frame); err != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

// ---------------------------------------------------------------------------
// /v1/responses (+ /compact)
// ---------------------------------------------------------------------------

func (d *DataPlane) traeResponses(w http.ResponseWriter, r *http.Request, pinned *core.Account, compact bool) {
	start := time.Now()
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
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		d.jsonError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	var chat map[string]any
	var err error
	if compact {
		chat = protocol.CompactResponsesRequest(req)
	} else {
		chat, err = protocol.ResponsesToChat(req)
		if err != nil {
			d.jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	// protocol 包返回的 chat 可能包含具名切片类型，统一走一次 JSON 往返，
	// 与 Python 的 dict 形状（messages 为 list[dict]）保持一致。
	chat, err = traeNormalizeChat(chat)
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, "请求体转换失败")
		return
	}
	stream, _ := req["stream"].(bool)
	model := strings.TrimSpace(traeStringValue(chat["model"]))
	if model == "" {
		d.jsonError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}

	m, err := d.traeManager()
	if err != nil {
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	if !m.Config().Enabled {
		d.jsonError(w, http.StatusBadRequest, traeGateMessage)
		return
	}
	chatBody, err := trae.BuildChatBody(chat, extractSessionKey(r, req, autoRecordKeyID(record)))
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return
	}

	rec := d.newUsageRecorder(record, realmTrae, model, stream, start)
	up, acct, err := m.OpenChat(r.Context(), chatBody, traeAllowed(pinned, record))
	if err != nil {
		rec.setAccount(traeUsageAccount(acct))
		rec.fail(traeHTTPStatus(err), err.Error())
		d.jsonError(w, traeHTTPStatus(err), err.Error())
		return
	}
	defer up.Close()
	rec.setAccount(traeUsageAccount(acct))

	if !stream {
		chatResp, err := trae.Aggregate(up, model)
		if err != nil {
			rec.fail(http.StatusBadGateway, "upstream stream error: "+err.Error())
			d.jsonError(w, http.StatusBadGateway, "upstream stream error: "+err.Error())
			return
		}
		out, err := json.Marshal(chatResp)
		if err != nil {
			rec.fail(http.StatusBadGateway, "序列化失败")
			d.jsonError(w, http.StatusBadGateway, "序列化失败")
			return
		}
		rec.observeBody(out)
		if compact {
			obj, cerr := protocol.ResponsesCompactionResponse(chatResp, req)
			if cerr != nil {
				rec.fail(http.StatusBadGateway, cerr.Error())
				d.jsonError(w, http.StatusBadGateway, cerr.Error())
				return
			}
			writeJSON(w, http.StatusOK, obj)
			rec.succeed()
			return
		}
		writeJSON(w, http.StatusOK, protocol.ChatToResponse(chatResp, req))
		rec.succeed()
		return
	}

	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.ResponsesStreamState{Model: model, Request: req, Compaction: compact}
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := up.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
				if events, derr := protocol.StreamResponsesDone(state); derr == nil {
					_ = sw.WriteEvents(events)
				}
			} else if !ctxDone(r.Context()) {
				d.logger.Warn("trae responses 流中断", "err", err)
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

// ---------------------------------------------------------------------------
// /v1/messages (+ count_tokens)
// ---------------------------------------------------------------------------

func (d *DataPlane) traeMessages(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
	start := time.Now()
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
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	chat, err := protocol.MessagesToChat(req)
	if err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, err.Error())
		return
	}
	model := strings.TrimSpace(traeStringValue(chat["model"]))
	if model == "" {
		d.writeAnthropicError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(model) {
		d.writeAnthropicError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	chat, err = traeNormalizeChat(chat)
	if err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体转换失败")
		return
	}
	stream, _ := req["stream"].(bool)

	m, err := d.traeManager()
	if err != nil {
		d.traeAnthropicError(w, err)
		return
	}
	if !m.Config().Enabled {
		d.traeAnthropicError(w, trae.BadRequest("%s", traeGateMessage))
		return
	}
	chatBody, err := trae.BuildChatBody(chat, extractSessionKey(r, req, autoRecordKeyID(record)))
	if err != nil {
		d.traeAnthropicError(w, err)
		return
	}

	rec := d.newUsageRecorder(record, realmTrae, model, stream, start)
	up, acct, err := m.OpenChat(r.Context(), chatBody, traeAllowed(pinned, record))
	if err != nil {
		rec.setAccount(traeUsageAccount(acct))
		rec.fail(traeHTTPStatus(err), err.Error())
		d.traeAnthropicError(w, err)
		return
	}
	defer up.Close()
	rec.setAccount(traeUsageAccount(acct))

	if !stream {
		chatResp, err := trae.Aggregate(up, model)
		if err != nil {
			rec.fail(http.StatusBadGateway, "upstream stream error: "+err.Error())
			d.writeAnthropicError(w, http.StatusBadGateway, "upstream stream error: "+err.Error())
			return
		}
		out, err := json.Marshal(chatResp)
		if err != nil {
			rec.fail(http.StatusBadGateway, "序列化失败")
			d.writeAnthropicError(w, http.StatusBadGateway, "序列化失败")
			return
		}
		rec.observeBody(out)
		writeJSON(w, http.StatusOK, protocol.ChatToMessages(chatResp, req))
		rec.succeed()
		return
	}

	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.MessagesStreamState{}
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := up.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
				if events, derr := protocol.StreamMessagesDone(state); derr == nil {
					_ = sw.WriteEvents(events)
				}
			} else if !ctxDone(r.Context()) {
				d.logger.Warn("trae messages 流中断", "err", err)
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

func (d *DataPlane) traeMessagesCount(w http.ResponseWriter, r *http.Request) {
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
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	writeJSON(w, http.StatusOK, protocol.CountTokensMessages(req))
}

// ---------------------------------------------------------------------------
// /trae/* 管理路由（调用方已过面板鉴权）
// ---------------------------------------------------------------------------

func (d *DataPlane) traeAdminRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if !strings.HasPrefix(path, "/trae/") {
		return false
	}
	m, err := d.traeManager()
	if err != nil {
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return true
	}
	if !m.Config().Enabled {
		d.jsonError(w, http.StatusServiceUnavailable, traeGateMessage)
		return true
	}

	// GET /trae/overview、/trae/accounts
	if path == "/trae/overview" || path == "/trae/accounts" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			d.jsonError(w, http.StatusNotFound, "unknown trae endpoint")
			return true
		}
		if path == "/trae/overview" {
			out := m.Overview(false)
			health := m.Health()
			out["accounts"] = d.attachTodayUsage(out["accounts"], realmTrae)
			out["online"] = health["ok"]
			out["health"] = health
			out["base_url"] = trae.CoreURL()
			writeJSON(w, http.StatusOK, out)
			return true
		}
		view := m.AccountsView()
		view["accounts"] = d.attachTodayUsage(view["accounts"], realmTrae)
		writeJSON(w, http.StatusOK, view)
		return true
	}

	if r.Method != http.MethodPost {
		d.jsonError(w, http.StatusNotFound, "unknown trae endpoint")
		return true
	}
	body, ok := d.readBody(w, r)
	if !ok {
		return true
	}
	payload := map[string]any{}
	if len(strings.TrimSpace(string(body))) == 0 {
		d.jsonError(w, http.StatusBadRequest, "expected a JSON object")
		return true
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		d.jsonError(w, http.StatusBadRequest, "expected a JSON object")
		return true
	}

	writeResult := func(out map[string]any, err error) {
		if err != nil {
			d.traeAdminError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}

	switch path {
	case "/trae/test":
		health := m.Health()
		if okValue, _ := health["ok"].(bool); !okValue {
			writeJSON(w, http.StatusOK, health)
			return true
		}
		data := m.Overview(true)
		out := make(map[string]any, len(health)+2)
		for k, v := range health {
			out[k] = v
		}
		out["stats"] = data["stats"]
		if models, ok := data["models"].([]map[string]any); ok {
			out["models"] = len(models)
		} else {
			out["models"] = 0
		}
		writeJSON(w, http.StatusOK, out)
		return true

	case "/trae/accounts/oauth/start":
		out, err := m.OAuthStart(traePayloadString(payload, "redirect_uri"))
		writeResult(out, err)
		return true

	case "/trae/accounts/oauth/status":
		out, err := m.OAuthStatus(traePayloadString(payload, "state"))
		writeResult(out, err)
		return true

	case "/trae/accounts/oauth/complete":
		callback := payload["callback"]
		if callback == nil || strings.TrimSpace(traeStringValue(callback)) == "" {
			callback = payload["url"]
		}
		out, err := m.OAuthComplete(callback, traePayloadString(payload, "state"))
		writeResult(out, err)
		return true

	case "/trae/accounts/oauth/cancel":
		out, err := m.OAuthCancel(traePayloadString(payload, "state"))
		writeResult(out, err)
		return true

	case "/trae/accounts/add":
		out, err := m.AddAccount(payload)
		writeResult(out, err)
		return true

	case "/trae/models/refresh":
		out, err := m.RefreshModels()
		writeResult(out, err)
		return true

	case "/trae/credits/refresh":
		out, err := m.RefreshCredits(traePayloadString(payload, "uid"))
		writeResult(out, err)
		return true

	case "/trae/accounts/checkin":
		out, err := m.Checkin(traePayloadString(payload, "uid"))
		writeResult(out, err)
		return true

	case "/trae/accounts/refresh":
		out, err := m.RefreshTokens(traePayloadString(payload, "uid"))
		writeResult(out, err)
		return true

	case "/trae/accounts/test":
		out, err := m.Test(r.Context(), traePayloadString(payload, "uid"), traePayloadString(payload, "model"))
		writeResult(out, err)
		return true
	}

	uid := traePayloadString(payload, "uid")
	if uid == "" {
		d.jsonError(w, http.StatusBadRequest, "missing uid")
		return true
	}
	var out map[string]any
	switch path {
	case "/trae/accounts/proxy":
		out, err = m.SetProxySlot(uid, traePayloadString(payload, "slot_id"))
	case "/trae/accounts/note":
		out, err = m.SetNote(uid, traePayloadString(payload, "note"))
	case "/trae/accounts/tasks":
		enabled, _ := payload["enabled"].(bool)
		out, err = m.SetTasksEnabled(uid, enabled)
	case "/trae/accounts/weight":
		weight, perr := parsePolicyWeight(payload)
		if perr != nil {
			d.jsonError(w, http.StatusBadRequest, perr.Error())
			return true
		}
		out, err = m.SetWeight(uid, weight)
	case "/trae/accounts/disabled-models":
		models, perr := parsePolicyDisabledModels(payload)
		if perr != nil {
			d.jsonError(w, http.StatusBadRequest, perr.Error())
			return true
		}
		out, err = m.SetDisabledModels(uid, models)
	case "/trae/accounts/enable":
		out, err = m.SetEnabled(uid, true)
	case "/trae/accounts/disable":
		out, err = m.SetEnabled(uid, false)
	case "/trae/accounts/delete":
		out, err = m.DeleteAccount(uid)
	case "/trae/accounts/clear-cooldown":
		out, err = m.ClearCooldown(uid)
	default:
		d.jsonError(w, http.StatusNotFound, "unknown trae endpoint")
		return true
	}
	writeResult(out, err)
	return true
}

// traePinnedAccount 在 Trae 账号池里解析 /u/<ref>/ 的账号引用（uid / 昵称 / uid 前缀），
// 供 handlePinned 在 WorkBuddy 账号池查不到时回退使用（与 codeartsPinnedAccount 同构）。
func (d *DataPlane) traePinnedAccount(ref string) (*core.Account, int, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, http.StatusNotFound, errors.New("no such account")
	}
	m, err := d.traeManager()
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	accounts := m.Pool().Accounts()
	for _, acc := range accounts {
		if acc.UID == ref {
			return &core.Account{UID: acc.UID, Nickname: acc.Nickname, Realm: realmTrae}, 0, nil
		}
	}
	var byNick, byPrefix []*trae.Account
	for _, acc := range accounts {
		if acc.Nickname != "" && acc.Nickname == ref {
			byNick = append(byNick, acc)
		}
		if strings.HasPrefix(acc.UID, ref) {
			byPrefix = append(byPrefix, acc)
		}
	}
	pick := func(list []*trae.Account) (*core.Account, int, error) {
		if len(list) == 1 {
			acc := list[0]
			return &core.Account{UID: acc.UID, Nickname: acc.Nickname, Realm: realmTrae}, 0, nil
		}
		if len(list) > 1 {
			return nil, http.StatusConflict, errors.New("ambiguous account reference")
		}
		return nil, 0, nil
	}
	if acc, status, err := pick(byNick); acc != nil || err != nil {
		return acc, status, err
	}
	if acc, status, err := pick(byPrefix); acc != nil || err != nil {
		return acc, status, err
	}
	return nil, http.StatusNotFound, errors.New("no such account")
}
