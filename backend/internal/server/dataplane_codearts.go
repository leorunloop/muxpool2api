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
	"muxpool2api/backend/internal/provider/codearts"
)

// ---------------------------------------------------------------------------
// Service 生命周期
// ---------------------------------------------------------------------------

var (
	codeartsSvcMu sync.Mutex
	codeartsSvcs  = map[*DataPlane]*codearts.Service{}
)

// codeartsService 返回本 DataPlane 对应的 CodeArts Service（懒建单例）。
func (d *DataPlane) codeartsService() *codearts.Service {
	codeartsSvcMu.Lock()
	defer codeartsSvcMu.Unlock()
	if svc := codeartsSvcs[d]; svc != nil {
		return svc
	}
	svc := codearts.For(d.cfg.AccountsDir, d.registry)
	codeartsSvcs[d] = svc
	return svc
}

// codeartsReleaseService 供 DataPlane.Close 调用：释放本 DataPlane 的 Service 缓存。
func codeartsReleaseService(d *DataPlane) {
	codeartsSvcMu.Lock()
	delete(codeartsSvcs, d)
	codeartsSvcMu.Unlock()
}

// codeartsRealmStats 给 /health 汇聚用：总账号数与可用账号数。
func (d *DataPlane) codeartsRealmStats() (accounts, ready int) {
	return d.codeartsService().RealmStats()
}

// codeartsPinnedAccount 在 codearts 账号池里解析 /u/<ref>/ 的 pinned 引用：
// 先 uid 精确、再昵称、再 uid 前缀（语义与 resolvePinned 一致）。
// 供 handlePinned 在 WorkBuddy 账号池找不到时回退使用。
func (d *DataPlane) codeartsPinnedAccount(ref string) (*core.Account, int, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, http.StatusNotFound, errors.New("no such account")
	}
	accounts := d.codeartsService().Accounts()
	for _, acc := range accounts {
		if acc.UID == ref {
			return &core.Account{UID: acc.UID, Nickname: acc.Nickname, Realm: realmCodeArts}, 0, nil
		}
	}
	var byNick, byPrefix []*codearts.Account
	for _, acc := range accounts {
		if acc.Nickname != "" && acc.Nickname == ref {
			byNick = append(byNick, acc)
		}
		if strings.HasPrefix(acc.UID, ref) {
			byPrefix = append(byPrefix, acc)
		}
	}
	pick := func(list []*codearts.Account) (*core.Account, int, error) {
		if len(list) == 1 {
			acc := list[0]
			return &core.Account{UID: acc.UID, Nickname: acc.Nickname, Realm: realmCodeArts}, 0, nil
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

// ---------------------------------------------------------------------------
// 数据面入口
// ---------------------------------------------------------------------------

// codeartsDataPlane 处理 realm=codearts 的推理端点。
// pinned != nil 时钉在 pinned.UID 对应的 codearts 账号。
func (d *DataPlane) codeartsDataPlane(w http.ResponseWriter, r *http.Request, pinned *core.Account) bool {
	path := r.URL.Path
	if _, rest, ok := splitPinned(path); ok {
		path = rest
	}
	switch path {
	case "/v1/models", "/models":
		d.codeartsModels(w, r)
		return true
	case "/v1/chat/completions", "/chat/completions":
		d.codeartsChat(w, r, pinned, kindChat)
		return true
	case "/v1/completions", "/completions":
		d.codeartsChat(w, r, pinned, kindCompletions)
		return true
	case "/v1/responses", "/responses":
		d.codeartsResponses(w, r, pinned, false)
		return true
	case "/v1/responses/compact":
		d.codeartsResponses(w, r, pinned, true)
		return true
	case "/v1/messages", "/messages":
		d.codeartsMessages(w, r, pinned)
		return true
	case "/v1/messages/count_tokens":
		d.codeartsMessagesCount(w, r)
		return true
	}
	return false
}

// codeartsHTTPStatus 按当前规范`_codearts_error` 的状态码映射。
func codeartsHTTPStatus(err error) int {
	var ce *codearts.Error
	if errors.As(err, &ce) {
		switch ce.Kind {
		case codearts.KindBadRequest:
			return http.StatusBadRequest
		case codearts.KindNotFound, codearts.KindConflict:
			return http.StatusConflict
		case codearts.KindUpstream:
			if ce.Status == http.StatusTooManyRequests {
				return http.StatusTooManyRequests
			}
			return http.StatusBadGateway
		default:
			return http.StatusBadGateway
		}
	}
	return http.StatusBadGateway
}

// codeartsAllowed 把密钥的账号白名单转成 Service.Pick 的 allowed 集合。
func codeartsAllowed(pinned *core.Account, record *apiKeyRecord) map[string]bool {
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

// codeartsModels 处理 /v1/models?realm=codearts 与 /models。
func (d *DataPlane) codeartsModels(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.notFoundFor(w, "not found")
		return
	}
	svc := d.codeartsService()
	entries := svc.ModelEntries()
	runtime, disabledCounts := d.modelListRuntimeFor(realmCodeArts)
	filtered := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		id, _ := entry["id"].(string)
		if record != nil && !record.allowedModel(id) {
			continue
		}
		filtered = append(filtered, annotateEntryDisabledAccounts(entry, disabledCounts))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object":  "list",
		"data":    filtered,
		"realm":   realmCodeArts,
		"catalog": svc.ModelsMeta(),
		"runtime": runtime,
	})
}

// codeartsOpen 选号并打开上游 SSE。
func (d *DataPlane) codeartsOpen(r *http.Request, svc *codearts.Service, body map[string]any,
	sessionKey string, pinned *core.Account, record *apiKeyRecord) (*codearts.ChatResult, error) {
	return svc.OpenChat(r.Context(), body, sessionKey, codeartsAllowed(pinned, record))
}

func codeartsUsageAccount(res *codearts.ChatResult) *core.Account {
	if res == nil || res.Account == nil {
		return nil
	}
	return &core.Account{UID: res.Account.UID}
}

// ---------------------------------------------------------------------------
// chat / completions
// ---------------------------------------------------------------------------

func (d *DataPlane) codeartsChat(w http.ResponseWriter, r *http.Request, pinned *core.Account, kind pathKind) {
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
	req, err := d.prepareChatBody(body)
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Model == "" {
		d.jsonError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(req.Model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		d.jsonError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	sessionKey := extractSessionKeyFromRaw(r, body, autoRecordKeyID(record))
	if sessionKey == "" {
		sessionKey = req.SessionKey
	}
	chatBody, err := codearts.BuildChatBody(payload, sessionKey)
	if err != nil {
		d.jsonError(w, codeartsHTTPStatus(err), err.Error())
		return
	}
	svc := d.codeartsService()
	rec := d.newUsageRecorder(record, realmCodeArts, req.Model, req.Stream, start)
	res, err := d.codeartsOpen(r, svc, chatBody, sessionKey, pinned, record)
	if err != nil {
		rec.fail(codeartsHTTPStatus(err), err.Error())
		d.jsonError(w, codeartsHTTPStatus(err), err.Error())
		return
	}
	defer res.Stream.Close()
	rec.setAccount(codeartsUsageAccount(res))
	if req.Stream {
		d.codeartsRelayChatStream(w, r, res, req, kind, rec)
		return
	}
	chatResp, err := codeartsAggregate(res.Stream)
	if err != nil {
		rec.fail(http.StatusBadGateway, err.Error())
		d.jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	chatResp["model"] = req.Model
	payloadOut, err := json.Marshal(chatResp)
	if err != nil {
		rec.fail(http.StatusBadGateway, "序列化失败")
		d.jsonError(w, http.StatusBadGateway, "序列化失败")
		return
	}
	rec.observeBody(payloadOut)
	if kind == kindCompletions {
		converted, cerr := chatToTextCompletion(payloadOut, req.Model)
		if cerr != nil {
			rec.fail(http.StatusBadGateway, cerr.Error())
			d.jsonError(w, http.StatusBadGateway, cerr.Error())
			return
		}
		payloadOut = converted
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(payloadOut)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payloadOut)
	rec.succeed()
}

// codeartsRelayChatStream 把归一后的 OpenAI chunk 写给客户端。
func (d *DataPlane) codeartsRelayChatStream(w http.ResponseWriter, r *http.Request,
	res *codearts.ChatResult, req *chatRequest, kind pathKind, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	failed := false
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		chunk, err := res.Stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if ctxDone(r.Context()) {
				rec.abort("client_aborted")
				return
			}
			msg := "codearts stream interrupted: " + err.Error()
			rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
			if kind != kindCompletions {
				frame := protocol.ChatStreamErrorFrame(msg, "upstream_stream_error")
				if payload, merr := json.Marshal(frame); merr == nil {
					_ = sw.WriteChunk(string(payload))
				}
			}
			failed = true
			break
		}
		if chunk == "[DONE]" {
			break
		}
		rec.observeChunk(chunk)
		if kind == kindCompletions {
			frame, ok := chatChunkToTextCompletion(chunk, req.Model)
			if !ok {
				continue
			}
			chunk = frame
		}
		if werr := sw.WriteChunk(chunk); werr != nil {
			rec.abort("client_aborted")
			return
		}
	}
	if !failed {
		rec.succeed()
	}
	sw.Finish()
}

// ---------------------------------------------------------------------------
// 聚合 CodeArts SSE 成非流式 chat.completion
// ---------------------------------------------------------------------------

type codeartsToolCall struct {
	id        string
	name      string
	arguments strings.Builder
}

type codeartsAgg struct {
	id        string
	model     string
	created   int64
	content   strings.Builder
	reasoning strings.Builder
	toolCalls map[int]*codeartsToolCall
	order     []int
	finish    string
	usage     map[string]any
	role      string
}

func (a *codeartsAgg) addChunk(data string) {
	var chunk map[string]any
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return
	}
	if v := strField(chunk["id"]); v != "" {
		a.id = v
	}
	if v := strField(chunk["model"]); v != "" {
		a.model = v
	}
	if v, ok := chunk["created"].(float64); ok && v != 0 {
		a.created = int64(v)
	}
	if usage, ok := chunk["usage"].(map[string]any); ok && len(usage) > 0 {
		a.usage = usage
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	choice, _ := choices[0].(map[string]any)
	if choice == nil {
		return
	}
	if fr := strField(choice["finish_reason"]); fr != "" {
		a.finish = fr
	}
	delta, _ := choice["delta"].(map[string]any)
	if delta == nil {
		return
	}
	if v := strField(delta["role"]); v != "" {
		a.role = v
	}
	if v, ok := delta["content"].(string); ok {
		a.content.WriteString(v)
	}
	if v, ok := delta["reasoning_content"].(string); ok {
		a.reasoning.WriteString(v)
	}
	toolCalls, _ := delta["tool_calls"].([]any)
	for _, raw := range toolCalls {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		index := 0
		if v, ok := item["index"].(float64); ok {
			index = int(v)
		}
		slot := a.toolCalls[index]
		if slot == nil {
			slot = &codeartsToolCall{}
			a.toolCalls[index] = slot
			a.order = append(a.order, index)
		}
		if v := strField(item["id"]); v != "" {
			slot.id = v
		}
		if fn, ok := item["function"].(map[string]any); ok {
			if v := strField(fn["name"]); v != "" {
				slot.name = v
			}
			if v, ok := fn["arguments"].(string); ok {
				slot.arguments.WriteString(v)
			}
		}
	}
}

func strField(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// codeartsAggregate 读取完整条 CodeArts SSE 并合成 chat.completion 对象。
func codeartsAggregate(stream *codearts.CodeArtsStream) (map[string]any, error) {
	agg := &codeartsAgg{toolCalls: map[int]*codeartsToolCall{}, created: time.Now().Unix()}
	for {
		chunk, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if chunk == "[DONE]" {
			break
		}
		agg.addChunk(chunk)
	}
	if agg.id == "" {
		agg.id = "chatcmpl-codearts"
	}
	if agg.role == "" {
		agg.role = "assistant"
	}
	if agg.finish == "" {
		agg.finish = "stop"
	}
	message := map[string]any{
		"role":    agg.role,
		"content": agg.content.String(),
	}
	if agg.reasoning.Len() > 0 {
		message["reasoning_content"] = agg.reasoning.String()
	}
	if len(agg.order) > 0 {
		toolCalls := make([]any, 0, len(agg.order))
		for _, index := range agg.order {
			slot := agg.toolCalls[index]
			toolCalls = append(toolCalls, map[string]any{
				"id":   slot.id,
				"type": "function",
				"function": map[string]any{
					"name":      slot.name,
					"arguments": slot.arguments.String(),
				},
			})
		}
		message["tool_calls"] = toolCalls
	}
	out := map[string]any{
		"id":      agg.id,
		"object":  "chat.completion",
		"created": agg.created,
		"model":   agg.model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": agg.finish,
		}},
	}
	if agg.usage != nil {
		out["usage"] = agg.usage
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// /v1/responses（含 compact）
// ---------------------------------------------------------------------------

func (d *DataPlane) codeartsResponses(w http.ResponseWriter, r *http.Request, pinned *core.Account, compact bool) {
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
	if err := json.Unmarshal(body, &req); err != nil {
		d.jsonError(w, http.StatusBadRequest, "请求体不是合法 JSON")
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
	// protocol 包返回的 chat 可能包含具名切片类型（messages 是 []map[string]any），
	// 而 codearts.BuildChatBody 期望 JSON 解码后的 []any；与 traeNormalizeChat
	// 一样走一次 JSON 往返，避免合法 Responses 请求被误报 "messages is empty"。
	normalized, nerr := codeartsNormalizeChat(chat)
	if nerr != nil {
		d.jsonError(w, http.StatusBadRequest, "请求体转换失败")
		return
	}
	chat = normalized
	stream := false
	if !compact {
		stream, _ = req["stream"].(bool)
		if stream {
			chat["stream"] = true
		}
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
	sessionKey := extractSessionKey(r, req, autoRecordKeyID(record))
	chatBody, err := codearts.BuildChatBody(chat, sessionKey)
	if err != nil {
		d.jsonError(w, codeartsHTTPStatus(err), err.Error())
		return
	}
	svc := d.codeartsService()
	rec := d.newUsageRecorder(record, realmCodeArts, model, stream, start)
	res, err := d.codeartsOpen(r, svc, chatBody, sessionKey, pinned, record)
	if err != nil {
		rec.fail(codeartsHTTPStatus(err), err.Error())
		d.jsonError(w, codeartsHTTPStatus(err), err.Error())
		return
	}
	defer res.Stream.Close()
	rec.setAccount(codeartsUsageAccount(res))

	if compact || !stream {
		chatResp, err := codeartsAggregate(res.Stream)
		if err != nil {
			rec.fail(http.StatusBadGateway, err.Error())
			d.jsonError(w, http.StatusBadGateway, err.Error())
			return
		}
		chatResp["model"] = model
		if raw, merr := json.Marshal(chatResp); merr == nil {
			rec.observeBody(raw)
		}
		if compact {
			out, cerr := protocol.ResponsesCompactionResponse(chatResp, req)
			if cerr != nil {
				rec.fail(http.StatusBadGateway, cerr.Error())
				d.jsonError(w, http.StatusBadGateway, cerr.Error())
				return
			}
			rec.succeed()
			writeJSON(w, http.StatusOK, out)
			return
		}
		out := protocol.ChatToResponse(chatResp, req)
		rec.succeed()
		writeJSON(w, http.StatusOK, out)
		return
	}

	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	state := &protocol.ResponsesStreamState{Model: model, Request: req}
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		chunk, err := res.Stream.Next()
		if errors.Is(err, io.EOF) || chunk == "[DONE]" {
			rec.succeed()
			if events, derr := protocol.StreamResponsesDone(state); derr == nil {
				_ = sw.WriteEvents(events)
			}
			return
		}
		if err != nil {
			if ctxDone(r.Context()) {
				rec.abort("client_aborted")
				return
			}
			msg := "responses stream interrupted: " + err.Error()
			rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
			_ = sw.WriteEvents(protocol.StreamResponsesError(state, msg, "upstream_stream_error"))
			return
		}
		rec.observeChunk(chunk)
		events, cerr := protocol.StreamResponsesEvents([]byte(chunk), state)
		if cerr != nil {
			continue
		}
		if err := sw.WriteEvents(events); err != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

// codeartsNormalizeChat 把 protocol 包返回的 chat 统一成 JSON 解码后的形状。
func codeartsNormalizeChat(chat map[string]any) (map[string]any, error) {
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

// ---------------------------------------------------------------------------
// /v1/messages（Anthropic）
// ---------------------------------------------------------------------------

func (d *DataPlane) codeartsMessages(w http.ResponseWriter, r *http.Request, pinned *core.Account) {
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
	if err := json.Unmarshal(body, &req); err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	chat, err := protocol.MessagesToChat(req)
	if err != nil {
		d.writeAnthropicError(w, http.StatusBadRequest, err.Error())
		return
	}
	stream, _ := req["stream"].(bool)
	model, _ := chat["model"].(string)
	if strings.TrimSpace(model) == "" {
		d.writeAnthropicError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(model) {
		d.writeAnthropicError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	sessionKey := extractSessionKey(r, req, autoRecordKeyID(record))
	chatBody, err := codearts.BuildChatBody(chat, sessionKey)
	if err != nil {
		d.writeAnthropicError(w, codeartsHTTPStatus(err), err.Error())
		return
	}
	svc := d.codeartsService()
	rec := d.newUsageRecorder(record, realmCodeArts, model, stream, start)
	res, err := d.codeartsOpen(r, svc, chatBody, sessionKey, pinned, record)
	if err != nil {
		rec.fail(codeartsHTTPStatus(err), err.Error())
		d.writeAnthropicError(w, codeartsHTTPStatus(err), err.Error())
		return
	}
	defer res.Stream.Close()
	rec.setAccount(codeartsUsageAccount(res))

	if !stream {
		chatResp, err := codeartsAggregate(res.Stream)
		if err != nil {
			rec.fail(http.StatusBadGateway, err.Error())
			d.writeAnthropicError(w, http.StatusBadGateway, err.Error())
			return
		}
		chatResp["model"] = model
		if raw, merr := json.Marshal(chatResp); merr == nil {
			rec.observeBody(raw)
		}
		out := protocol.ChatToMessages(chatResp, req)
		rec.succeed()
		writeJSON(w, http.StatusOK, out)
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
		chunk, err := res.Stream.Next()
		if errors.Is(err, io.EOF) || chunk == "[DONE]" {
			rec.succeed()
			if events, derr := protocol.StreamMessagesDone(state); derr == nil {
				_ = sw.WriteEvents(events)
			}
			return
		}
		if err != nil {
			if ctxDone(r.Context()) {
				rec.abort("client_aborted")
				return
			}
			msg := "messages stream interrupted: " + err.Error()
			rec.failOutcome(http.StatusBadGateway, msg, "upstream_aborted")
			_ = sw.WriteEvents(protocol.StreamMessagesError(state, msg))
			return
		}
		rec.observeChunk(chunk)
		events, cerr := protocol.StreamMessagesEvents([]byte(chunk), state)
		if cerr != nil {
			continue
		}
		if err := sw.WriteEvents(events); err != nil {
			rec.abort("client_aborted")
			return
		}
	}
}

func (d *DataPlane) codeartsMessagesCount(w http.ResponseWriter, r *http.Request) {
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

// ---------------------------------------------------------------------------
// 管理路由 /codearts/*
// ---------------------------------------------------------------------------

// codeartsAdminRoute 处理全部 /codearts/* 管理路由（面板鉴权由调用方完成）。
func (d *DataPlane) codeartsAdminRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if !strings.HasPrefix(path, "/codearts") {
		return false
	}
	svc := d.codeartsService()
	cfg := codearts.LoadConfig(d.cfg.AccountsDir)

	if r.Method == http.MethodGet && path == "/codearts/overview" {
		if !cfg.Enabled {
			d.jsonError(w, http.StatusServiceUnavailable, "CodeArts 出口未启用：请到设置页填写 Base URL 和 API Key。")
			return true
		}
		data := svc.Overview(false)
		health := svc.Health(false)
		out := map[string]any{}
		for k, v := range data {
			out[k] = v
		}
		out["accounts"] = d.attachTodayUsage(data["accounts"], realmCodeArts)
		out["online"] = cfg.Enabled
		out["health"] = health
		out["base_url"] = svc.EP.SnapHost
		writeJSON(w, http.StatusOK, out)
		return true
	}
	if r.Method == http.MethodGet && path == "/codearts/accounts" {
		if !cfg.Enabled {
			d.jsonError(w, http.StatusServiceUnavailable, "CodeArts 出口未启用：请到设置页填写 Base URL 和 API Key。")
			return true
		}
		data := svc.Overview(false)
		writeJSON(w, http.StatusOK, map[string]any{
			"provider": "codearts",
			"accounts": d.attachTodayUsage(data["accounts"], realmCodeArts),
			"stats":    data["stats"],
			"models":   data["models"],
			"base_url": svc.EP.SnapHost,
		})
		return true
	}

	// 其余 /codearts/* 都是变更路由，只接受 POST。GET 等其它方法按未知路由
	// 返回 404，避免链接预取或误点触发刷新、启停与删除。
	if r.Method != http.MethodPost {
		d.jsonError(w, http.StatusNotFound, "not found")
		return true
	}

	payload := map[string]any{}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &payload); err != nil {
				d.jsonError(w, http.StatusBadRequest, "expected a JSON object")
				return true
			}
		}
	}
	if !cfg.Enabled {
		d.jsonError(w, http.StatusServiceUnavailable, "CodeArts 出口未启用：请到设置页填写 Base URL 和 API Key。")
		return true
	}
	uid := strings.TrimSpace(strField(payload["uid"]))

	fail := func(err error) {
		d.jsonError(w, codeartsHTTPStatus(err), err.Error())
	}

	switch path {
	case "/codearts/test":
		health := svc.Health(true)
		if ok, _ := health["ok"].(bool); !ok {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "health": health})
			return true
		}
		data := svc.Overview(true)
		models, _ := data["models"].([]any)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "health": health, "stats": data["stats"], "models": len(models),
		})
		return true
	case "/codearts/accounts/oauth/start":
		port := d.codeartsCallbackPort(r)
		out, err := svc.OAuthStart(port)
		if err != nil {
			fail(err)
			return true
		}
		writeJSON(w, http.StatusOK, out)
		return true
	case "/codearts/accounts/oauth/poll":
		out, err := svc.OAuthPoll(strField(payload["session_id"]))
		if err != nil {
			fail(err)
			return true
		}
		writeJSON(w, http.StatusOK, out)
		return true
	case "/codearts/accounts/oauth/callback":
		out, err := svc.OAuthCallback(strField(payload["session_id"]), strField(payload["callback_url"]))
		if err != nil {
			fail(err)
			return true
		}
		writeJSON(w, http.StatusOK, out)
		return true
	case "/codearts/keepalive":
		out := svc.Keepalive()
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, out)
		return true
	case "/codearts/models/refresh":
		writeJSON(w, http.StatusOK, svc.RefreshModels())
		return true
	case "/codearts/credits/refresh":
		writeJSON(w, http.StatusOK, svc.RefreshCredits(uid))
		return true
	case "/codearts/accounts/checkin":
		out, found := svc.Checkin(uid)
		if !found {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, out)
		return true
	}

	switch path {
	case "/codearts/accounts/proxy", "/codearts/accounts/note", "/codearts/accounts/tasks",
		"/codearts/accounts/weight", "/codearts/accounts/disabled-models",
		"/codearts/accounts/test", "/codearts/accounts/enable", "/codearts/accounts/disable",
		"/codearts/accounts/delete", "/codearts/accounts/clear-cooldown":
	default:
		d.jsonError(w, http.StatusNotFound, "unknown codearts endpoint")
		return true
	}
	if uid == "" {
		d.jsonError(w, http.StatusBadRequest, "uid required")
		return true
	}
	switch path {
	case "/codearts/accounts/proxy":
		proxy, found, err := svc.SetProxySlot(uid, strField(payload["slot_id"]))
		if err != nil {
			fail(err)
			return true
		}
		if !found {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "uid": uid, "proxy_slot": strings.TrimSpace(strField(payload["slot_id"])),
			"proxy": proxy, "message": "出口已更新",
		})
		return true
	case "/codearts/accounts/note":
		if !svc.SetNote(uid, strField(payload["note"])) {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "note": strField(payload["note"])})
		return true
	case "/codearts/accounts/tasks":
		enabled := true
		if v, ok := payload["enabled"].(bool); ok {
			enabled = v
		}
		if !svc.SetTasksEnabled(uid, enabled) {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "tasks_enabled": enabled})
		return true
	case "/codearts/accounts/weight":
		weight, err := parsePolicyWeight(payload)
		if err != nil {
			d.jsonError(w, http.StatusBadRequest, err.Error())
			return true
		}
		saved, found := svc.SetWeight(uid, weight)
		if !found {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "weight": saved, "message": "调度权重已更新"})
		return true
	case "/codearts/accounts/disabled-models":
		models, err := parsePolicyDisabledModels(payload)
		if err != nil {
			d.jsonError(w, http.StatusBadRequest, err.Error())
			return true
		}
		saved, found := svc.SetDisabledModels(uid, models)
		if !found {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "disabled_models": saved, "message": "禁用模型已更新"})
		return true
	case "/codearts/accounts/test":
		out, found := svc.TestAccount(r.Context(), uid, strField(payload["model"]))
		if !found {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		writeJSON(w, http.StatusOK, out)
		return true
	case "/codearts/accounts/enable":
		if !svc.Enable(uid) {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已启用 " + uid})
		return true
	case "/codearts/accounts/disable":
		reason := strField(payload["reason"])
		if reason == "" {
			reason = "manual disable"
		}
		if !svc.Disable(uid, reason) {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已停用 " + uid})
		return true
	case "/codearts/accounts/delete":
		if !svc.Remove(uid) {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已删除 " + uid})
		return true
	case "/codearts/accounts/clear-cooldown":
		if !svc.ClearCooldown(uid) {
			d.jsonError(w, http.StatusNotFound, "account not found")
			return true
		}
		svc.InvalidateOverview()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已清冷却 " + uid})
		return true
	}
	d.jsonError(w, http.StatusNotFound, "unknown codearts endpoint")
	return true
}

// parsePolicyWeight 校验账号调度权重（1..100 的整数）。
func parsePolicyWeight(payload map[string]any) (int, error) {
	raw, ok := payload["weight"]
	if !ok || raw == nil {
		return 0, errors.New("weight must be an integer between 1 and 100")
	}
	switch v := raw.(type) {
	case float64:
		n := int(v)
		if v != float64(n) || n < 1 || n > 100 {
			return 0, errors.New("weight must be an integer between 1 and 100")
		}
		return n, nil
	case int:
		if v < 1 || v > 100 {
			return 0, errors.New("weight must be an integer between 1 and 100")
		}
		return v, nil
	default:
		return 0, errors.New("weight must be an integer between 1 and 100")
	}
}

// parsePolicyDisabledModels 校验账号禁用模型列表（支持 disabled_models / disabledModels）。
func parsePolicyDisabledModels(payload map[string]any) ([]string, error) {
	raw, ok := payload["disabled_models"]
	if !ok {
		raw, ok = payload["disabledModels"]
	}
	if !ok {
		return nil, errors.New("disabled_models must be a list of strings")
	}
	if raw == nil {
		return []string{}, nil
	}
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...), nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("disabled_models must be a list of strings")
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, errors.New("disabled_models must be a list of strings")
	}
}

// codeartsCallbackPort 解析当前网关的监听端口（OAuth 回调落在此端口）。
func (d *DataPlane) codeartsCallbackPort(r *http.Request) int {
	if d.cfg != nil && d.cfg.Port > 0 {
		return d.cfg.Port
	}
	if host := r.Host; host != "" {
		if i := strings.LastIndex(host, ":"); i >= 0 {
			if p, err := strconv.Atoi(host[i+1:]); err == nil && p > 0 {
				return p
			}
		}
	}
	return 8790
}

// ---------------------------------------------------------------------------
// 公开 GET /oauth/callback
// ---------------------------------------------------------------------------

// codeartsOAuthCallback 处理公开的 GET /oauth/callback（无面板鉴权）。
func (d *DataPlane) codeartsOAuthCallback(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/oauth/callback" {
		return false
	}
	svc := d.codeartsService()
	status, html := svc.OAuthCallbackGet(r.URL.Query())
	raw := "<!doctype html><meta charset=\"utf-8\"><body style=\"font-family:sans-serif;" +
		"padding:32px;line-height:1.7\">" + html + "</body>"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, raw) //nolint:gosec // 本机公开 OAuth 回调页，raw 为内部生成的固定 HTML 模板
	return true
}
