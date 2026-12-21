package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/provider/doubaowork"
)

// ---------------------------------------------------------------------------
// Service 生命周期
// ---------------------------------------------------------------------------

// doubaoworkDisabledMessage 是 DoubaoWork 出口未启用时的统一错误文案（与 Python 对齐）。
const doubaoworkDisabledMessage = "豆包工作渠道未启用：请到设置页打开「启用豆包工作渠道」。"

var (
	doubaoworkSvcMu sync.Mutex
	doubaoworkSvcs  = map[*DataPlane]*doubaowork.Service{}
)

// doubaoworkService 返回本 DataPlane 对应的 DoubaoWork Service（懒建单例）。
func (d *DataPlane) doubaoworkService() *doubaowork.Service {
	doubaoworkSvcMu.Lock()
	defer doubaoworkSvcMu.Unlock()
	if svc := doubaoworkSvcs[d]; svc != nil {
		return svc
	}
	accountsDir := ""
	if d.cfg != nil {
		accountsDir = d.cfg.AccountsDir
	}
	svc := doubaowork.New(accountsDir, d.registry)
	doubaoworkSvcs[d] = svc
	return svc
}

// doubaoworkRealmStats 给 /health 汇聚用：总账号数与可用账号数。
func (d *DataPlane) doubaoworkRealmStats() (accounts, ready int) {
	return d.doubaoworkService().RealmStats()
}

// doubaoworkReleaseService 供 DataPlane.Close 调用：释放本 DataPlane 的 Service 缓存。
// 不是必须的（Service 没有后台 goroutine），只是避免长驻进程/测试里指针表增长。
func doubaoworkReleaseService(d *DataPlane) {
	doubaoworkSvcMu.Lock()
	delete(doubaoworkSvcs, d)
	doubaoworkSvcMu.Unlock()
}

// ---------------------------------------------------------------------------
// 错误映射（按当前规范_doubaowork_error / _doubaowork_anthropic_error）
// ---------------------------------------------------------------------------

func doubaoworkErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var qe *doubaowork.Error
	if errors.As(err, &qe) && qe.Message != "" {
		return qe.Message
	}
	return err.Error()
}

// doubaoworkOpenAIStatus 把 DoubaoWork 错误映射成 OpenAI 风格端点的 HTTP 状态码。
func doubaoworkOpenAIStatus(err error) int {
	var qe *doubaowork.Error
	if errors.As(err, &qe) {
		switch qe.Kind {
		case doubaowork.KindBadRequest:
			return http.StatusBadRequest
		case doubaowork.KindAuth:
			return http.StatusBadGateway
		case doubaowork.KindNotFound, doubaowork.KindConflict:
			return http.StatusConflict
		case doubaowork.KindUpstream:
			if qe.Status == http.StatusTooManyRequests {
				return http.StatusTooManyRequests
			}
			return http.StatusBadGateway
		case doubaowork.KindUnavailable:
			return http.StatusBadGateway
		}
		if qe.Status == http.StatusTooManyRequests {
			return http.StatusTooManyRequests
		}
	}
	return http.StatusBadGateway
}

func (d *DataPlane) writeDoubaoworkOpenAIError(w http.ResponseWriter, err error) {
	status := doubaoworkOpenAIStatus(err)
	errType := "invalid_request_error"
	if status == http.StatusTooManyRequests {
		errType = "rate_limit_error"
	}
	writeError(w, status, doubaoworkErrorMessage(err), errType)
}

func (d *DataPlane) writeDoubaoworkAnthropicError(w http.ResponseWriter, err error) {
	status := doubaoworkOpenAIStatus(err)
	errType := "api_error"
	switch status {
	case http.StatusBadRequest, http.StatusConflict:
		errType = "invalid_request_error"
	case http.StatusTooManyRequests:
		errType = "rate_limit_error"
	}
	writeJSON(w, status, map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errType,
			"message": doubaoworkErrorMessage(err),
		},
	})
}

// doubaoworkAdminStatus 是管理路由的错误码映射：NotFound→404、BadRequest→400、其它→502。
func doubaoworkAdminStatus(err error) int {
	var qe *doubaowork.Error
	if errors.As(err, &qe) {
		switch qe.Kind {
		case doubaowork.KindNotFound:
			return http.StatusNotFound
		case doubaowork.KindBadRequest:
			return http.StatusBadRequest
		case doubaowork.KindAuth, doubaowork.KindConflict, doubaowork.KindUpstream, doubaowork.KindUnavailable:
			return http.StatusBadGateway
		}
	}
	return http.StatusBadGateway
}

func doubaoworkTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// decodeDoubaoworkObject 把请求体解析成 JSON 对象（数组/标量/非法 JSON 都拒绝）。
func decodeDoubaoworkObject(body []byte) (map[string]any, bool) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// doubaoworkAllowedAccounts 安全读取密钥绑定的账号白名单（record 可能为 nil）。
func doubaoworkAllowedAccounts(record *apiKeyRecord) []string {
	if record == nil {
		return nil
	}
	return record.Accounts
}

// ---------------------------------------------------------------------------
// 数据面入口
// ---------------------------------------------------------------------------

// doubaoworkDataPlane 处理 realm=doubaowork 的推理端点。
// pinned != nil 时钉在 pinned.UID 对应的 doubaowork 账号。
func (d *DataPlane) doubaoworkDataPlane(w http.ResponseWriter, r *http.Request, pinned *core.Account) bool {
	path := r.URL.Path
	kind, isChat := chatPathKind(path)
	isCompact := protocol.IsResponsesCompactPath(path)
	isResponses := protocol.IsResponsesPath(path)
	isMessages := protocol.IsMessagesPath(path)
	isCount := protocol.IsMessagesCountTokensPath(path)
	isModels := path == "/v1/models" || path == "/models"
	if !isChat && !isCompact && !isResponses && !isMessages && !isCount && !isModels {
		return false
	}
	if pinned == nil {
		record := d.matchRecord(apiToken(r))
		if d.realmFor(r, record) != realmDoubaoWork {
			return false
		}
	}
	switch {
	case isModels:
		d.doubaoworkModels(w, r)
	case isChat:
		d.doubaoworkChatCore(w, r, pinned, kind)
	case isCompact:
		d.doubaoworkResponsesCore(w, r, pinned, true)
	case isResponses:
		d.doubaoworkResponsesCore(w, r, pinned, false)
	case isCount:
		d.doubaoworkMessagesCountCore(w, r)
	case isMessages:
		d.doubaoworkMessagesCore(w, r, pinned)
	}
	return true
}

// doubaoworkModels 输出 realm=doubaowork 的模型目录（带 realm 与 catalog 元信息）。
func (d *DataPlane) doubaoworkModels(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.notFoundFor(w, "not found")
		return
	}
	svc := d.doubaoworkService()
	if !svc.Config().Enabled {
		d.jsonError(w, http.StatusServiceUnavailable, doubaoworkDisabledMessage)
		return
	}
	entries := svc.ModelEntries(false)
	runtime, disabledCounts := d.modelListRuntimeFor(realmDoubaoWork)
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		id := stringField(e, "id")
		if id == "" {
			continue
		}
		if record != nil && !record.allowedModel(id) {
			continue
		}
		items = append(items, annotateEntryDisabledAccounts(e, disabledCounts))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object":  "list",
		"data":    items,
		"realm":   realmDoubaoWork,
		"catalog": svc.ModelsMeta(),
		"runtime": runtime,
	})
}

// doubaoworkChatCore 处理 /v1/chat/completions 与 /v1/completions（含 SSE 转发）。
func (d *DataPlane) doubaoworkChatCore(w http.ResponseWriter, r *http.Request, pinned *core.Account, kind pathKind) {
	start := time.Now()
	cfg := d.doubaoworkService().Config()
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
	chatBody := body
	if kind == kindCompletions {
		converted, err := completionsToChatBody(body)
		if err != nil {
			d.jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		chatBody = converted
	}
	payload, ok := decodeDoubaoworkObject(chatBody)
	if !ok {
		d.jsonError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	model := stringField(payload, "model")
	if model == "" {
		model = doubaowork.DefaultModelName
	}
	wantStream, _ := payload["stream"].(bool)
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	rec := d.newUsageRecorder(record, realmDoubaoWork, model, wantStream, start)
	pinnedUID := ""
	if pinned != nil {
		pinnedUID = pinned.UID
	}
	res, err := d.doubaoworkService().OpenChat(r.Context(), doubaowork.ChatRequest{
		Payload:         payload,
		Prepared:        doubaowork.Prepare(payload, cfg),
		SessionKey:      extractSessionKey(r, payload, autoRecordKeyID(record)),
		AllowedAccounts: doubaoworkAllowedAccounts(record),
		PinnedUID:       pinnedUID,
	})
	if err != nil {
		rec.fail(doubaoworkOpenAIStatus(err), doubaoworkErrorMessage(err))
		d.writeDoubaoworkOpenAIError(w, err)
		return
	}
	defer func() { _ = res.Stream.Close() }()
	rec.setAccount(&core.Account{UID: res.UID})

	if !wantStream {
		agg, err := doubaowork.AggregateStream(r.Context(), res.Stream, model)
		if err != nil {
			rec.fail(doubaoworkOpenAIStatus(err), doubaoworkErrorMessage(err))
			d.writeDoubaoworkOpenAIError(w, err)
			return
		}
		raw, err := json.Marshal(agg)
		if err != nil {
			rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
			d.jsonError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
			return
		}
		rec.observeBody(raw)
		if kind == kindCompletions {
			out, err := chatToTextCompletion(raw, model)
			if err != nil {
				rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
				d.jsonError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(out)
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		}
		rec.succeed()
		return
	}

	d.doubaoworkRelayChatStream(w, r, res.Stream, model, kind, rec)
}

// doubaoworkRelayChatStream 把 DoubaoWork SSE 逐帧转发给客户端（completions 走形态转换）。
func (d *DataPlane) doubaoworkRelayChatStream(w http.ResponseWriter, r *http.Request, st *doubaowork.Stream, model string, kind pathKind, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := st.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
				sw.Finish()
				return
			}
			if ctxDone(r.Context()) {
				rec.abort("client_aborted")
				return
			}
			d.logger.Warn("doubaowork 流中断", "err", err)
			msg := "doubaowork stream interrupted: " + err.Error()
			rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
			frame := protocol.ChatStreamErrorFrame(msg, "upstream_stream_error")
			if payload, merr := json.Marshal(frame); merr == nil {
				_ = sw.WriteChunk(string(payload))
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
		if kind == kindCompletions {
			converted, ok := chatChunkToTextCompletion(data, model)
			if !ok {
				continue
			}
			if err := sw.WriteChunk(converted); err != nil {
				rec.abort("client_aborted")
				return
			}
			continue
		}
		if err := sw.WriteChunk(data); err != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

// doubaoworkResponsesCore 处理 /v1/responses（以及 /v1/responses/compact）。
func (d *DataPlane) doubaoworkResponsesCore(w http.ResponseWriter, r *http.Request, pinned *core.Account, compact bool) {
	start := time.Now()
	cfg := d.doubaoworkService().Config()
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
	req, ok := decodeDoubaoworkObject(body)
	if !ok {
		d.jsonError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	var chat map[string]any
	if compact {
		chat = protocol.CompactResponsesRequest(req)
	} else {
		converted, err := protocol.ResponsesToChat(req)
		if err != nil {
			d.jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		chat = converted
	}
	wantStream := false
	if compact {
		wantStream = false
	} else if v, ok := req["stream"].(bool); ok {
		wantStream = v
	}
	model := stringField(chat, "model")
	if model == "" {
		model = stringField(req, "model")
	}
	if model == "" {
		model = doubaowork.DefaultModelName
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	rec := d.newUsageRecorder(record, realmDoubaoWork, model, wantStream, start)
	pinnedUID := ""
	if pinned != nil {
		pinnedUID = pinned.UID
	}
	res, err := d.doubaoworkService().OpenChat(r.Context(), doubaowork.ChatRequest{
		Payload:         chat,
		Prepared:        doubaowork.Prepare(chat, cfg),
		SessionKey:      extractSessionKey(r, req, autoRecordKeyID(record)),
		AllowedAccounts: doubaoworkAllowedAccounts(record),
		PinnedUID:       pinnedUID,
	})
	if err != nil {
		rec.fail(doubaoworkOpenAIStatus(err), doubaoworkErrorMessage(err))
		d.writeDoubaoworkOpenAIError(w, err)
		return
	}
	defer func() { _ = res.Stream.Close() }()
	rec.setAccount(&core.Account{UID: res.UID})

	if !wantStream {
		agg, err := doubaowork.AggregateStream(r.Context(), res.Stream, model)
		if err != nil {
			rec.fail(doubaoworkOpenAIStatus(err), doubaoworkErrorMessage(err))
			d.writeDoubaoworkOpenAIError(w, err)
			return
		}
		raw, err := json.Marshal(agg)
		if err != nil {
			rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
			d.jsonError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
			return
		}
		rec.observeBody(raw)
		if compact {
			out, err := protocol.ResponsesCompactionResponse(agg, req)
			if err != nil {
				rec.fail(http.StatusBadGateway, err.Error())
				d.jsonError(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, out)
		} else {
			writeJSON(w, http.StatusOK, protocol.ChatToResponse(agg, req))
		}
		rec.succeed()
		return
	}

	d.doubaoworkRelayResponsesStream(w, r, res.Stream, model, req, rec)
}

// doubaoworkRelayResponsesStream 把 DoubaoWork SSE 转换成 Responses 事件流。
func (d *DataPlane) doubaoworkRelayResponsesStream(w http.ResponseWriter, r *http.Request, st *doubaowork.Stream, model string, req map[string]any, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.ResponsesStreamState{Model: model, Request: req}
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := st.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
				if events, derr := protocol.StreamResponsesDone(state); derr == nil {
					_ = sw.WriteEvents(events)
				}
			} else if !ctxDone(r.Context()) {
				d.logger.Warn("doubaowork responses 流中断", "err", err)
				msg := "doubaowork stream interrupted: " + err.Error()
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

// doubaoworkMessagesCore 处理 /v1/messages（Anthropic Messages 形态）。
func (d *DataPlane) doubaoworkMessagesCore(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
	start := time.Now()
	cfg := d.doubaoworkService().Config()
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
		d.writeDoubaoworkAnthropicError(w, &doubaowork.Error{Kind: doubaowork.KindUpstream, Message: "concurrency limit reached", Status: http.StatusTooManyRequests})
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
	req, ok := decodeDoubaoworkObject(body)
	if !ok {
		d.writeDoubaoworkAnthropicError(w, &doubaowork.Error{Kind: doubaowork.KindBadRequest, Message: "请求体必须是 JSON 对象"})
		return
	}
	chat, err := protocol.MessagesToChat(req)
	if err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, err.Error())
		return
	}
	wantStream, _ := req["stream"].(bool)
	model := stringField(chat, "model")
	if model == "" {
		model = stringField(req, "model")
	}
	if model == "" {
		model = doubaowork.DefaultModelName
	}
	if !record.allowedModel(model) {
		d.writeDoubaoworkAnthropicError(w, &doubaowork.Error{Kind: doubaowork.KindBadRequest, Message: "model not allowed for this api key"})
		return
	}
	rec := d.newUsageRecorder(record, realmDoubaoWork, model, wantStream, start)
	pinnedUID := ""
	if pinned != nil {
		pinnedUID = pinned.UID
	}
	res, err := d.doubaoworkService().OpenChat(r.Context(), doubaowork.ChatRequest{
		Payload:         chat,
		Prepared:        doubaowork.Prepare(chat, cfg),
		SessionKey:      extractSessionKey(r, req, autoRecordKeyID(record)),
		AllowedAccounts: doubaoworkAllowedAccounts(record),
		PinnedUID:       pinnedUID,
	})
	if err != nil {
		rec.fail(doubaoworkOpenAIStatus(err), doubaoworkErrorMessage(err))
		d.writeDoubaoworkAnthropicError(w, err)
		return
	}
	defer func() { _ = res.Stream.Close() }()
	rec.setAccount(&core.Account{UID: res.UID})

	if !wantStream {
		agg, err := doubaowork.AggregateStream(r.Context(), res.Stream, model)
		if err != nil {
			rec.fail(doubaoworkOpenAIStatus(err), doubaoworkErrorMessage(err))
			d.writeDoubaoworkAnthropicError(w, err)
			return
		}
		raw, err := json.Marshal(agg)
		if err != nil {
			rec.fail(http.StatusBadGateway, "上游响应不是合法 JSON")
			d.writeAnthropicError(w, http.StatusBadGateway, "上游响应不是合法 JSON")
			return
		}
		rec.observeBody(raw)
		writeJSON(w, http.StatusOK, protocol.ChatToMessages(agg, req))
		rec.succeed()
		return
	}

	d.doubaoworkRelayMessagesStream(w, r, res.Stream, model, rec)
}

// doubaoworkRelayMessagesStream 把 DoubaoWork SSE 转换成 Anthropic Messages 事件流。
func (d *DataPlane) doubaoworkRelayMessagesStream(w http.ResponseWriter, r *http.Request, st *doubaowork.Stream, model string, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.MessagesStreamState{Model: model}
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		data, err := st.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
				if events, derr := protocol.StreamMessagesDone(state); derr == nil {
					_ = sw.WriteEvents(events)
				}
			} else if !ctxDone(r.Context()) {
				d.logger.Warn("doubaowork messages 流中断", "err", err)
				msg := "doubaowork stream interrupted: " + err.Error()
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

// doubaoworkMessagesCountCore 处理 /v1/messages/count_tokens。
func (d *DataPlane) doubaoworkMessagesCountCore(w http.ResponseWriter, r *http.Request) {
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
	req, ok := decodeDoubaoworkObject(body)
	if !ok {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	writeJSON(w, http.StatusOK, protocol.CountTokensMessages(req))
}

// ---------------------------------------------------------------------------
// 管理路由 /doubaowork/*
// ---------------------------------------------------------------------------

// doubaoworkAdminRoute 处理全部 /doubaowork/* 管理路由（调用方已过面板鉴权）。
func (d *DataPlane) doubaoworkAdminRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != "/doubaowork" && !strings.HasPrefix(path, "/doubaowork/") {
		return false
	}
	svc := d.doubaoworkService()
	cfg := svc.Config()

	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch path {
		case "/doubaowork/probe":
			writeJSON(w, http.StatusOK, svc.Probe())
			return true
		case "/doubaowork/overview":
			if !cfg.Enabled {
				writeError(w, http.StatusServiceUnavailable, doubaoworkDisabledMessage, "invalid_request_error")
				return true
			}
			data := svc.Overview(r.Context(), false)
			health := svc.Health(false)
			out := make(map[string]any, len(data)+3)
			for k, v := range data {
				out[k] = v
			}
			out["accounts"] = d.attachTodayUsage(data["accounts"], realmDoubaoWork)
			okBool, _ := health["ok"].(bool)
			out["online"] = okBool
			out["health"] = health
			writeJSON(w, http.StatusOK, out)
			return true
		case "/doubaowork/accounts":
			if !cfg.Enabled {
				writeError(w, http.StatusServiceUnavailable, doubaoworkDisabledMessage, "invalid_request_error")
				return true
			}
			data := svc.Overview(r.Context(), false)
			writeJSON(w, http.StatusOK, map[string]any{
				"provider": "doubaowork",
				"accounts": d.attachTodayUsage(data["accounts"], realmDoubaoWork),
				"stats":    data["stats"],
				"models":   data["models"],
				"base_url": "/v1",
			})
			return true
		}
		return false
	}

	if r.Method != http.MethodPost {
		return false
	}

	body, ok := d.readBody(w, r)
	if !ok {
		return true
	}
	payload, ok := decodeDoubaoworkObject(body)
	if !ok {
		// POST /doubaowork/probe 允许空请求体（探测不需要参数）。
		if path == "/doubaowork/probe" && strings.TrimSpace(string(body)) == "" {
			writeJSON(w, http.StatusOK, svc.Probe())
			return true
		}
		writeError(w, http.StatusBadRequest, "expected a JSON object", "invalid_request_error")
		return true
	}

	if path == "/doubaowork/probe" {
		writeJSON(w, http.StatusOK, svc.Probe())
		return true
	}

	// 扫码登录是独立授权入口：登录本身不依赖已有账号，渠道未启用时也应可用。
	var (
		qrResult map[string]any
		qrErr    error
		qrHit    = true
	)
	switch path {
	case "/doubaowork/qr/start":
		qrResult, qrErr = svc.QRStart(r.Context(), stringField(payload, "proxy_slot"))
	case "/doubaowork/qr/poll":
		qrResult, qrErr = svc.QRPoll(r.Context(), stringField(payload, "id"))
	case "/doubaowork/qr/cancel":
		qrResult = svc.QRCancel(stringField(payload, "id"))
	default:
		qrHit = false
	}
	if qrHit {
		if qrErr != nil {
			writeError(w, doubaoworkAdminStatus(qrErr), doubaoworkErrorMessage(qrErr), "invalid_request_error")
			return true
		}
		writeJSON(w, http.StatusOK, qrResult)
		return true
	}

	if !cfg.Enabled {
		writeError(w, http.StatusServiceUnavailable, doubaoworkDisabledMessage, "invalid_request_error")
		return true
	}

	uid := stringField(payload, "uid")
	var (
		result map[string]any
		err    error
	)
	switch path {
	case "/doubaowork/test":
		health := svc.Health(true)
		okBool, _ := health["ok"].(bool)
		if !okBool {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "health": health})
			return true
		}
		data := svc.Overview(r.Context(), true)
		models, _ := data["models"].([]map[string]any)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"health": health,
			"stats":  data["stats"],
			"models": len(models),
		})
		return true
	case "/doubaowork/accounts/add":
		cookie := doubaowork.ParseCookieHeader(stringField(payload, "cookie"))
		if cookie == "" {
			cookie = doubaowork.ParseCookieHeader(stringField(payload, "cookie_header"))
		}
		a, uerr := svc.ImportCookie(r.Context(), stringField(payload, "name"), cookie,
			stringField(payload, "device_id"), stringField(payload, "web_id"),
			stringField(payload, "local_app_id"), stringField(payload, "note"))
		if uerr != nil {
			err = uerr
		} else {
			result = map[string]any{"ok": true, "uid": a.UID, "name": a.Name}
		}
	case "/doubaowork/accounts/cookie":
		if uid == "" {
			writeError(w, http.StatusBadRequest, "uid required", "invalid_request_error")
			return true
		}
		if uerr := svc.UpdateCookie(uid, stringField(payload, "cookie")); uerr != nil {
			err = uerr
		} else {
			result = map[string]any{"ok": true, "uid": uid}
		}
	case "/doubaowork/models/refresh":
		result = svc.RefreshModels(r.Context())
	case "/doubaowork/credits/refresh":
		result = svc.RefreshCredits(r.Context(), uid)
	case "/doubaowork/accounts/checkin":
		result, err = svc.Checkin(r.Context(), uid)
	default:
		switch path {
		case "/doubaowork/accounts/proxy", "/doubaowork/accounts/note",
			"/doubaowork/accounts/weight", "/doubaowork/accounts/disabled-models",
			"/doubaowork/accounts/test", "/doubaowork/accounts/enable",
			"/doubaowork/accounts/disable", "/doubaowork/accounts/delete",
			"/doubaowork/accounts/clear-cooldown":
		default:
			writeError(w, http.StatusNotFound, "unknown doubaowork endpoint", "invalid_request_error")
			return true
		}
		if uid == "" {
			writeError(w, http.StatusBadRequest, "uid required", "invalid_request_error")
			return true
		}
		switch path {
		case "/doubaowork/accounts/proxy":
			err = svc.SetProxySlot(uid, stringField(payload, "slot_id"))
		case "/doubaowork/accounts/note":
			err = svc.SetNote(uid, stringField(payload, "note"))
		case "/doubaowork/accounts/weight":
			weight, perr := parsePolicyWeight(payload)
			if perr != nil {
				writeError(w, http.StatusBadRequest, perr.Error(), "invalid_request_error")
				return true
			}
			var saved int
			saved, err = svc.SetWeight(uid, weight)
			if err == nil {
				result = map[string]any{"ok": true, "uid": uid, "weight": saved, "message": "调度权重已更新"}
			}
		case "/doubaowork/accounts/disabled-models":
			models, perr := parsePolicyDisabledModels(payload)
			if perr != nil {
				writeError(w, http.StatusBadRequest, perr.Error(), "invalid_request_error")
				return true
			}
			var saved []string
			saved, err = svc.SetDisabledModels(uid, models)
			if err == nil {
				result = map[string]any{"ok": true, "uid": uid, "disabled_models": saved, "message": "禁用模型已更新"}
			}
		case "/doubaowork/accounts/test":
			result = svc.TestAccount(r.Context(), uid)
		case "/doubaowork/accounts/enable":
			err = svc.Enable(uid)
		case "/doubaowork/accounts/disable":
			err = svc.Disable(uid, stringField(payload, "reason"))
		case "/doubaowork/accounts/delete":
			err = svc.Remove(uid)
		case "/doubaowork/accounts/clear-cooldown":
			err = svc.ClearCooldown(uid)
		default:
			writeError(w, http.StatusNotFound, "unknown doubaowork endpoint", "invalid_request_error")
			return true
		}
		if err == nil && result == nil {
			result = map[string]any{"ok": true, "uid": uid}
		}
	}
	if err != nil {
		writeError(w, doubaoworkAdminStatus(err), doubaoworkErrorMessage(err), "invalid_request_error")
		return true
	}
	svc.InvalidateOverview()
	if result == nil {
		result = map[string]any{"ok": true}
	}
	writeJSON(w, http.StatusOK, result)
	return true
}

// doubaoworkPinnedAccount 解析 /u/<ref>/ 里的 doubaowork 账号引用（uid 精确 > nickname > uid 前缀）。
// 供 handlePinned 在 WorkBuddy 账号池找不到时回退使用：doubaowork 账号不在 core pool 里。
func (d *DataPlane) doubaoworkPinnedAccount(ref string) (*core.Account, int, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, http.StatusNotFound, errors.New("no such account")
	}
	accounts := d.doubaoworkService().List()
	toCore := func(a map[string]any) *core.Account {
		return &core.Account{UID: stringField(a, "uid"), Nickname: stringField(a, "name"), Realm: realmDoubaoWork}
	}
	var exact, byNick, byPrefix []map[string]any
	for _, a := range accounts {
		uid := stringField(a, "uid")
		if uid == ref {
			exact = append(exact, a)
		}
		if nick := stringField(a, "name"); nick != "" && nick == ref {
			byNick = append(byNick, a)
		}
		if uid != "" && strings.HasPrefix(uid, ref) {
			byPrefix = append(byPrefix, a)
		}
	}
	if len(exact) == 1 {
		return toCore(exact[0]), 0, nil
	}
	if len(byNick) == 1 {
		return toCore(byNick[0]), 0, nil
	}
	if len(byNick) > 1 {
		return nil, http.StatusConflict, errors.New("ambiguous account reference")
	}
	if len(byPrefix) == 1 {
		return toCore(byPrefix[0]), 0, nil
	}
	if len(byPrefix) > 1 {
		return nil, http.StatusConflict, errors.New("ambiguous account reference")
	}
	return nil, http.StatusNotFound, errors.New("no such account")
}
