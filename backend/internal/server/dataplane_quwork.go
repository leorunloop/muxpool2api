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
	"muxpool2api/backend/internal/provider/quwork"
)

// ---------------------------------------------------------------------------
// Service 生命周期
// ---------------------------------------------------------------------------

// quworkDisabledMessage 是 QuWork 出口未启用时的统一错误文案（与 Python 对齐）。
const quworkDisabledMessage = "QuWork 出口未启用：请到设置页打开「启用 QuWork 出口」。"

var (
	quworkSvcMu sync.Mutex
	quworkSvcs  = map[*DataPlane]*quwork.Service{}
)

// quworkService 返回本 DataPlane 对应的 QuWork Service（懒建单例）。
func (d *DataPlane) quworkService() *quwork.Service {
	quworkSvcMu.Lock()
	defer quworkSvcMu.Unlock()
	if svc := quworkSvcs[d]; svc != nil {
		return svc
	}
	accountsDir := ""
	if d.cfg != nil {
		accountsDir = d.cfg.AccountsDir
	}
	svc := quwork.New(accountsDir, d.registry)
	quworkSvcs[d] = svc
	return svc
}

// quworkRealmStats 给 /health 汇聚用：总账号数与可用账号数。
func (d *DataPlane) quworkRealmStats() (accounts, ready int) {
	return d.quworkService().RealmStats()
}

// quworkReleaseService 供 DataPlane.Close 调用：释放本 DataPlane 的 Service 缓存。
// 不是必须的（Service 没有后台 goroutine），只是避免长驻进程/测试里指针表增长。
func quworkReleaseService(d *DataPlane) {
	quworkSvcMu.Lock()
	delete(quworkSvcs, d)
	quworkSvcMu.Unlock()
}

// ---------------------------------------------------------------------------
// 错误映射（按当前规范_quwork_error / _quwork_anthropic_error）
// ---------------------------------------------------------------------------

func quworkErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var qe *quwork.Error
	if errors.As(err, &qe) && qe.Message != "" {
		return qe.Message
	}
	return err.Error()
}

// quworkOpenAIStatus 把 QuWork 错误映射成 OpenAI 风格端点的 HTTP 状态码。
func quworkOpenAIStatus(err error) int {
	var qe *quwork.Error
	if errors.As(err, &qe) {
		switch qe.Kind {
		case quwork.KindBadRequest:
			return http.StatusBadRequest
		case quwork.KindAuth:
			return http.StatusBadGateway
		case quwork.KindNotFound, quwork.KindConflict:
			return http.StatusConflict
		case quwork.KindUpstream:
			if qe.Status == http.StatusTooManyRequests {
				return http.StatusTooManyRequests
			}
			return http.StatusBadGateway
		case quwork.KindUnavailable:
			return http.StatusBadGateway
		}
		if qe.Status == http.StatusTooManyRequests {
			return http.StatusTooManyRequests
		}
	}
	return http.StatusBadGateway
}

func (d *DataPlane) writeQuworkOpenAIError(w http.ResponseWriter, err error) {
	status := quworkOpenAIStatus(err)
	errType := "invalid_request_error"
	if status == http.StatusTooManyRequests {
		errType = "rate_limit_error"
	}
	writeError(w, status, quworkErrorMessage(err), errType)
}

func (d *DataPlane) writeQuworkAnthropicError(w http.ResponseWriter, err error) {
	status := quworkOpenAIStatus(err)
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
			"message": quworkErrorMessage(err),
		},
	})
}

// quworkAdminStatus 是管理路由的错误码映射：NotFound→404、BadRequest→400、其它→502。
func quworkAdminStatus(err error) int {
	var qe *quwork.Error
	if errors.As(err, &qe) {
		switch qe.Kind {
		case quwork.KindNotFound:
			return http.StatusNotFound
		case quwork.KindBadRequest:
			return http.StatusBadRequest
		case quwork.KindAuth, quwork.KindConflict, quwork.KindUpstream, quwork.KindUnavailable:
			return http.StatusBadGateway
		}
	}
	return http.StatusBadGateway
}

func quworkTruthy(v any) bool {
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

// decodeQuworkObject 把请求体解析成 JSON 对象（数组/标量/非法 JSON 都拒绝）。
func decodeQuworkObject(body []byte) (map[string]any, bool) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// quworkAllowedAccounts 安全读取密钥绑定的账号白名单（record 可能为 nil）。
func quworkAllowedAccounts(record *apiKeyRecord) []string {
	if record == nil {
		return nil
	}
	return record.Accounts
}

// ---------------------------------------------------------------------------
// 数据面入口
// ---------------------------------------------------------------------------

// quworkDataPlane 处理 realm=quwork 的推理端点。
// pinned != nil 时钉在 pinned.UID 对应的 quwork 账号。
func (d *DataPlane) quworkDataPlane(w http.ResponseWriter, r *http.Request, pinned *core.Account) bool {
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
		if d.realmFor(r, record) != realmQuWork {
			return false
		}
	}
	switch {
	case isModels:
		d.quworkModels(w, r)
	case isChat:
		d.quworkChatCore(w, r, pinned, kind)
	case isCompact:
		d.quworkResponsesCore(w, r, pinned, true)
	case isResponses:
		d.quworkResponsesCore(w, r, pinned, false)
	case isCount:
		d.quworkMessagesCountCore(w, r)
	case isMessages:
		d.quworkMessagesCore(w, r, pinned)
	}
	return true
}

// quworkModels 输出 realm=quwork 的模型目录（带 realm 与 catalog 元信息）。
func (d *DataPlane) quworkModels(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.notFoundFor(w, "not found")
		return
	}
	svc := d.quworkService()
	if !svc.Config().Enabled {
		d.jsonError(w, http.StatusServiceUnavailable, quworkDisabledMessage)
		return
	}
	entries := svc.ModelEntries(false)
	runtime, disabledCounts := d.modelListRuntimeFor(realmQuWork)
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
		"realm":   realmQuWork,
		"catalog": svc.ModelsMeta(),
		"runtime": runtime,
	})
}

// quworkChatCore 处理 /v1/chat/completions 与 /v1/completions（含 SSE 转发）。
func (d *DataPlane) quworkChatCore(w http.ResponseWriter, r *http.Request, pinned *core.Account, kind pathKind) {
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
	chatBody := body
	if kind == kindCompletions {
		converted, err := completionsToChatBody(body)
		if err != nil {
			d.jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		chatBody = converted
	}
	payload, ok := decodeQuworkObject(chatBody)
	if !ok {
		d.jsonError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	model := stringField(payload, "model")
	if model == "" {
		model = quwork.SeedModels[0]
	}
	wantStream, _ := payload["stream"].(bool)
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	built, err := quwork.BuildChatBody(payload)
	if err != nil {
		d.writeQuworkOpenAIError(w, err)
		return
	}
	upstreamBody, err := json.Marshal(built)
	if err != nil {
		d.jsonError(w, http.StatusInternalServerError, "请求体序列化失败")
		return
	}

	rec := d.newUsageRecorder(record, realmQuWork, model, wantStream, start)
	pinnedUID := ""
	if pinned != nil {
		pinnedUID = pinned.UID
	}
	res, err := d.quworkService().OpenChat(r.Context(), quwork.ChatRequest{
		Body:            upstreamBody,
		SessionKey:      extractSessionKey(r, payload, autoRecordKeyID(record)),
		AllowedAccounts: quworkAllowedAccounts(record),
		PinnedUID:       pinnedUID,
	})
	if err != nil {
		rec.fail(quworkOpenAIStatus(err), quworkErrorMessage(err))
		d.writeQuworkOpenAIError(w, err)
		return
	}
	defer func() { _ = res.Stream.Close() }()
	rec.setAccount(&core.Account{UID: res.Account.UID})

	if !wantStream {
		agg, err := quwork.AggregateStream(r.Context(), res.Stream, model)
		if err != nil {
			rec.fail(quworkOpenAIStatus(err), quworkErrorMessage(err))
			d.writeQuworkOpenAIError(w, err)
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

	d.quworkRelayChatStream(w, r, res.Stream, model, kind, rec)
}

// quworkRelayChatStream 把 QuWork SSE 逐帧转发给客户端（completions 走形态转换）。
func (d *DataPlane) quworkRelayChatStream(w http.ResponseWriter, r *http.Request, st *quwork.Stream, model string, kind pathKind, rec *usageRecorder) {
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
			d.logger.Warn("quwork 流中断", "err", err)
			msg := "quwork stream interrupted: " + err.Error()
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

// quworkResponsesCore 处理 /v1/responses（以及 /v1/responses/compact）。
func (d *DataPlane) quworkResponsesCore(w http.ResponseWriter, r *http.Request, pinned *core.Account, compact bool) {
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
	req, ok := decodeQuworkObject(body)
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
		model = quwork.SeedModels[0]
	}
	if !record.allowedModel(model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	built, err := quwork.BuildChatBody(chat)
	if err != nil {
		d.writeQuworkOpenAIError(w, err)
		return
	}
	upstreamBody, err := json.Marshal(built)
	if err != nil {
		d.jsonError(w, http.StatusInternalServerError, "请求体序列化失败")
		return
	}

	rec := d.newUsageRecorder(record, realmQuWork, model, wantStream, start)
	pinnedUID := ""
	if pinned != nil {
		pinnedUID = pinned.UID
	}
	res, err := d.quworkService().OpenChat(r.Context(), quwork.ChatRequest{
		Body:            upstreamBody,
		SessionKey:      extractSessionKey(r, req, autoRecordKeyID(record)),
		AllowedAccounts: quworkAllowedAccounts(record),
		PinnedUID:       pinnedUID,
	})
	if err != nil {
		rec.fail(quworkOpenAIStatus(err), quworkErrorMessage(err))
		d.writeQuworkOpenAIError(w, err)
		return
	}
	defer func() { _ = res.Stream.Close() }()
	rec.setAccount(&core.Account{UID: res.Account.UID})

	if !wantStream {
		agg, err := quwork.AggregateStream(r.Context(), res.Stream, model)
		if err != nil {
			rec.fail(quworkOpenAIStatus(err), quworkErrorMessage(err))
			d.writeQuworkOpenAIError(w, err)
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

	d.quworkRelayResponsesStream(w, r, res.Stream, model, req, rec)
}

// quworkRelayResponsesStream 把 QuWork SSE 转换成 Responses 事件流。
func (d *DataPlane) quworkRelayResponsesStream(w http.ResponseWriter, r *http.Request, st *quwork.Stream, model string, req map[string]any, rec *usageRecorder) {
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
				d.logger.Warn("quwork responses 流中断", "err", err)
				msg := "quwork stream interrupted: " + err.Error()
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

// quworkMessagesCore 处理 /v1/messages（Anthropic Messages 形态）。
func (d *DataPlane) quworkMessagesCore(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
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
		d.writeQuworkAnthropicError(w, &quwork.Error{Kind: quwork.KindUpstream, Message: "concurrency limit reached", Status: http.StatusTooManyRequests})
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
	req, ok := decodeQuworkObject(body)
	if !ok {
		d.writeQuworkAnthropicError(w, &quwork.Error{Kind: quwork.KindBadRequest, Message: "请求体必须是 JSON 对象"})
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
		model = quwork.SeedModels[0]
	}
	if !record.allowedModel(model) {
		d.writeQuworkAnthropicError(w, &quwork.Error{Kind: quwork.KindBadRequest, Message: "model not allowed for this api key"})
		return
	}
	built, err := quwork.BuildChatBody(chat)
	if err != nil {
		d.writeQuworkAnthropicError(w, err)
		return
	}
	upstreamBody, err := json.Marshal(built)
	if err != nil {
		d.writeAnthropicError(w, http.StatusInternalServerError, "请求体序列化失败")
		return
	}

	rec := d.newUsageRecorder(record, realmQuWork, model, wantStream, start)
	pinnedUID := ""
	if pinned != nil {
		pinnedUID = pinned.UID
	}
	res, err := d.quworkService().OpenChat(r.Context(), quwork.ChatRequest{
		Body:            upstreamBody,
		SessionKey:      extractSessionKey(r, req, autoRecordKeyID(record)),
		AllowedAccounts: quworkAllowedAccounts(record),
		PinnedUID:       pinnedUID,
	})
	if err != nil {
		rec.fail(quworkOpenAIStatus(err), quworkErrorMessage(err))
		d.writeQuworkAnthropicError(w, err)
		return
	}
	defer func() { _ = res.Stream.Close() }()
	rec.setAccount(&core.Account{UID: res.Account.UID})

	if !wantStream {
		agg, err := quwork.AggregateStream(r.Context(), res.Stream, model)
		if err != nil {
			rec.fail(quworkOpenAIStatus(err), quworkErrorMessage(err))
			d.writeQuworkAnthropicError(w, err)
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

	d.quworkRelayMessagesStream(w, r, res.Stream, model, rec)
}

// quworkRelayMessagesStream 把 QuWork SSE 转换成 Anthropic Messages 事件流。
func (d *DataPlane) quworkRelayMessagesStream(w http.ResponseWriter, r *http.Request, st *quwork.Stream, model string, rec *usageRecorder) {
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
				d.logger.Warn("quwork messages 流中断", "err", err)
				msg := "quwork stream interrupted: " + err.Error()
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

// quworkMessagesCountCore 处理 /v1/messages/count_tokens。
func (d *DataPlane) quworkMessagesCountCore(w http.ResponseWriter, r *http.Request) {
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
	req, ok := decodeQuworkObject(body)
	if !ok {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return
	}
	writeJSON(w, http.StatusOK, protocol.CountTokensMessages(req))
}

// ---------------------------------------------------------------------------
// 管理路由 /quwork/*
// ---------------------------------------------------------------------------

// quworkAdminRoute 处理全部 /quwork/* 管理路由（调用方已过面板鉴权）。
func (d *DataPlane) quworkAdminRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != "/quwork" && !strings.HasPrefix(path, "/quwork/") {
		return false
	}
	svc := d.quworkService()
	cfg := svc.Config()

	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch path {
		case "/quwork/overview":
			if !cfg.Enabled {
				writeError(w, http.StatusServiceUnavailable, quworkDisabledMessage, "invalid_request_error")
				return true
			}
			data := svc.Overview(r.Context(), false)
			health := svc.Health(false)
			out := make(map[string]any, len(data)+3)
			for k, v := range data {
				out[k] = v
			}
			out["accounts"] = d.attachTodayUsage(data["accounts"], realmQuWork)
			okBool, _ := health["ok"].(bool)
			out["online"] = okBool
			out["health"] = health
			writeJSON(w, http.StatusOK, out)
			return true
		case "/quwork/accounts":
			if !cfg.Enabled {
				writeError(w, http.StatusServiceUnavailable, quworkDisabledMessage, "invalid_request_error")
				return true
			}
			data := svc.Overview(r.Context(), false)
			writeJSON(w, http.StatusOK, map[string]any{
				"provider": "quwork",
				"accounts": d.attachTodayUsage(data["accounts"], realmQuWork),
				"stats":    data["stats"],
				"models":   data["models"],
				"base_url": quwork.LLMBaseURL(),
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
	payload, ok := decodeQuworkObject(body)
	if !ok {
		writeError(w, http.StatusBadRequest, "expected a JSON object", "invalid_request_error")
		return true
	}

	if !cfg.Enabled {
		writeError(w, http.StatusServiceUnavailable, quworkDisabledMessage, "invalid_request_error")
		return true
	}

	uid := stringField(payload, "uid")
	var (
		result map[string]any
		err    error
	)
	invalidated := true
	switch path {
	case "/quwork/test":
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
	case "/quwork/qr/start":
		invalidated = false
		result, err = svc.QRStart(r.Context(), stringField(payload, "proxy_slot"))
	case "/quwork/qr/poll":
		invalidated = false
		result, err = svc.QRPoll(r.Context(), stringField(payload, "id"))
	case "/quwork/qr/cancel":
		invalidated = false
		result = svc.QRCancel(stringField(payload, "id"))
	case "/quwork/accounts/add":
		result, err = svc.AddManualAccount(r.Context(), stringField(payload, "api_key"),
			stringField(payload, "access_token"), stringField(payload, "nickname"),
			stringField(payload, "uid"), stringField(payload, "note"))
	case "/quwork/models/refresh":
		result = svc.RefreshModels(r.Context())
	case "/quwork/credits/refresh":
		result = svc.RefreshCredits(r.Context(), uid)
	case "/quwork/accounts/checkin":
		result, err = svc.Checkin(r.Context(), uid)
	default:
		switch path {
		case "/quwork/accounts/proxy", "/quwork/accounts/note", "/quwork/accounts/tasks",
			"/quwork/accounts/weight", "/quwork/accounts/disabled-models",
			"/quwork/accounts/test", "/quwork/accounts/enable", "/quwork/accounts/disable",
			"/quwork/accounts/delete", "/quwork/accounts/clear-cooldown":
		default:
			writeError(w, http.StatusNotFound, "unknown quwork endpoint", "invalid_request_error")
			return true
		}
		if uid == "" {
			writeError(w, http.StatusBadRequest, "uid required", "invalid_request_error")
			return true
		}
		switch path {
		case "/quwork/accounts/proxy":
			result, err = svc.SetProxySlot(uid, stringField(payload, "slot_id"))
		case "/quwork/accounts/note":
			result, err = svc.SetNote(uid, stringField(payload, "note"))
		case "/quwork/accounts/tasks":
			result, err = svc.SetTasksEnabled(uid, quworkTruthy(payload["enabled"]))
		case "/quwork/accounts/weight":
			weight, perr := parsePolicyWeight(payload)
			if perr != nil {
				writeError(w, http.StatusBadRequest, perr.Error(), "invalid_request_error")
				return true
			}
			result, err = svc.SetWeight(uid, weight)
		case "/quwork/accounts/disabled-models":
			models, perr := parsePolicyDisabledModels(payload)
			if perr != nil {
				writeError(w, http.StatusBadRequest, perr.Error(), "invalid_request_error")
				return true
			}
			result, err = svc.SetDisabledModels(uid, models)
		case "/quwork/accounts/test":
			result = svc.TestAccount(r.Context(), uid)
		case "/quwork/accounts/enable":
			result, err = svc.Enable(uid)
		case "/quwork/accounts/disable":
			result, err = svc.Disable(uid, stringField(payload, "reason"))
		case "/quwork/accounts/delete":
			result, err = svc.Remove(uid)
		case "/quwork/accounts/clear-cooldown":
			result, err = svc.ClearCooldown(uid)
		default:
			writeError(w, http.StatusNotFound, "unknown quwork endpoint", "invalid_request_error")
			return true
		}
	}
	if err != nil {
		writeError(w, quworkAdminStatus(err), quworkErrorMessage(err), "invalid_request_error")
		return true
	}
	if invalidated {
		svc.InvalidateOverview()
	}
	if result == nil {
		result = map[string]any{"ok": true}
	}
	writeJSON(w, http.StatusOK, result)
	return true
}

// quworkPinnedAccount 解析 /u/<ref>/ 里的 quwork 账号引用（uid 精确 > nickname > uid 前缀）。
// 供 handlePinned 在 WorkBuddy 账号池找不到时回退使用：quwork 账号不在 core pool 里。
func (d *DataPlane) quworkPinnedAccount(ref string) (*core.Account, int, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, http.StatusNotFound, errors.New("no such account")
	}
	accounts := d.quworkService().List()
	toCore := func(a map[string]any) *core.Account {
		return &core.Account{UID: stringField(a, "uid"), Nickname: stringField(a, "nickname"), Realm: realmQuWork}
	}
	var exact, byNick, byPrefix []map[string]any
	for _, a := range accounts {
		uid := stringField(a, "uid")
		if uid == ref {
			exact = append(exact, a)
		}
		if nick := stringField(a, "nickname"); nick != "" && nick == ref {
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
