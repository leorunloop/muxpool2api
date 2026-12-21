package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/provider/workbuddy"
)

// chatRequest 是清洗后的 chat 请求。
type chatRequest struct {
	// Body 是清洗并重新序列化后的请求体。
	Body []byte
	// Model 是请求模型名。
	Model string
	// Stream 表示是否流式。
	Stream bool
	// SessionKey 是 L1 会话亲和键。
	SessionKey string
	// PrefixKey 是 L2 公共前缀（system+tools）亲和键。
	PrefixKey string
}

// prepareChatBody 执行消息/工具清洗管线。
func (d *DataPlane) prepareChatBody(raw []byte) (*chatRequest, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("请求体不是合法 JSON: %w", err)
	}
	obj = protocol.TranslateMaxCompletionTokens(obj)

	model, _ := obj["model"].(string)
	req := &chatRequest{
		Model:      strings.TrimSpace(model),
		SessionKey: extractSessionKey(nil, obj, ""),
		PrefixKey:  extractPrefixKey(obj, ""),
	}
	if stream, ok := obj["stream"].(bool); ok {
		req.Stream = stream
	}
	if rawMsgs, ok := obj["messages"].([]any); ok {
		msgs := make([]map[string]any, 0, len(rawMsgs))
		for _, item := range rawMsgs {
			if m, ok := item.(map[string]any); ok {
				msgs = append(msgs, m)
			}
		}
		msgs = protocol.SanitizeMessages(msgs)
		msgs = protocol.EnsureLeadingSystemPrompt(msgs)
		msgs = protocol.MergeAdjacentToolCalls(msgs)
		var thinking *bool
		if v, ok := obj["reasoning_content"].(bool); ok {
			thinking = &v
		}
		msgs = protocol.BackfillReasoningContent(msgs, req.Model, thinking)
		out := make([]any, len(msgs))
		for i := range msgs {
			out[i] = msgs[i]
		}
		obj["messages"] = protocol.NormalizeChatMessagesImages(out)
	}
	if norm, ok := protocol.NormalizeTools(obj).(map[string]any); ok {
		obj = norm
	}
	if v, ok := obj["tools"]; ok {
		obj["tools"] = protocol.SanitizeTools(v)
	}
	if norm, ok := protocol.NormalizeToolChoice(obj).(map[string]any); ok {
		obj = norm
	}
	if norm, ok := protocol.NormalizeStop(obj).(map[string]any); ok {
		obj = norm
	}
	body, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("请求体重新序列化失败: %w", err)
	}
	req.Body = body
	return req, nil
}

// identityProduct 决定出站身份族：
// 请求头 X-Identity > 账号持久化的 acc.Product > settings.identity_product > workbuddy。
func (d *DataPlane) identityProduct(acc *core.Account, r *http.Request) string {
	if r != nil {
		if v := strings.TrimSpace(r.Header.Get("X-Identity")); v != "" {
			return netx.NormalizeProduct(v)
		}
	}
	if acc != nil && strings.TrimSpace(acc.Product) != "" {
		return netx.NormalizeProduct(strings.TrimSpace(acc.Product))
	}
	if d.settings != nil {
		if data, err := d.settings.Load(); err == nil {
			var v string
			if raw, ok := data["identity_product"]; ok && json.Unmarshal(raw, &v) == nil && strings.TrimSpace(v) != "" {
				return netx.NormalizeProduct(v)
			}
		}
	}
	return netx.ProductWorkBuddy
}

// identityVersions 读取 settings.identity_versions 覆盖表，并桥接
// settings.identity.private_data（"true"/"false"）供 netx.NewIdentity 使用。
func (d *DataPlane) identityVersions() map[string]string {
	if d.settings == nil {
		return nil
	}
	data, err := d.settings.Load()
	if err != nil {
		return nil
	}
	out := make(map[string]string)
	if raw, ok := data["identity_versions"]; ok {
		_ = json.Unmarshal(raw, &out)
	}
	if _, exists := out["private_data"]; !exists {
		if rawID, ok := data["identity"]; ok {
			if obj := core.RawObject(rawID); obj != nil {
				mode := strings.ToLower(strings.TrimSpace(core.RawString(obj, "private_data")))
				if mode == "true" || mode == "false" {
					out["private_data"] = mode
				}
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildIdentity 组装出站身份。
func (d *DataPlane) buildIdentity(acc *core.Account, realm string, r *http.Request) netx.Identity {
	uid := acc.UID
	if uid == "" {
		uid = "anonymous"
	}
	sessionKey := ""
	if r != nil {
		sessionKey = r.Header.Get("X-Conversation-ID")
	}
	return netx.NewIdentity(d.identityProduct(acc, r), realm, uid, acc.AccessToken, sessionKey, d.identityVersions())
}

// handleChat 处理 chat/completions 与 completions。
func (d *DataPlane) handleChat(w http.ResponseWriter, r *http.Request, kind pathKind) {
	d.chatCore(w, r, nil, kind)
}

// handleChatPinned 处理 /u/<ref>/chat/completions。
func (d *DataPlane) handleChatPinned(w http.ResponseWriter, r *http.Request, kind pathKind, acc *core.Account) {
	d.chatCore(w, r, acc, kind)
}

// chatCore 是 chat 主流程：鉴权 -> 清洗 -> 选号 -> 上游 -> 回写。
func (d *DataPlane) chatCore(w http.ResponseWriter, r *http.Request, pinned *core.Account, kind pathKind) {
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
	keyID := autoRecordKeyID(record)
	if sk := extractSessionKeyFromRaw(r, body, keyID); sk != "" {
		req.SessionKey = sk
	}
	if pk := extractPrefixKeyFromRaw(body, keyID); pk != "" {
		req.PrefixKey = pk
	}
	if req.Model == "" {
		d.jsonError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !record.allowedModel(req.Model) {
		d.jsonError(w, http.StatusForbidden, "model not allowed for this api key")
		return
	}
	realm := d.realmFor(r, record)
	if !realmIsWorkBuddy(realm) {
		d.jsonError(w, http.StatusNotImplemented, "realm not handled by go backend")
		return
	}

	rec := d.newUsageRecorder(record, realm, req.Model, req.Stream, start)
	resp, acc, status, err := d.sendChat(r.Context(), r, pinned, record, realm, req)
	if err != nil {
		rec.setAccount(acc)
		rec.fail(status, err.Error())
		d.jsonError(w, status, err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	rec.setAccount(acc)

	if req.Stream {
		if kind == kindCompletions {
			d.relayCompletionsStream(w, r, resp, req.Model, rec)
			return
		}
		d.relayChatStream(w, r, resp, req.Model, start, rec)
		return
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		rec.fail(http.StatusBadGateway, "读取上游响应失败")
		d.jsonError(w, http.StatusBadGateway, "读取上游响应失败")
		return
	}
	rec.observeBody(payload)
	if kind == kindCompletions {
		converted, cerr := chatToTextCompletion(payload, req.Model)
		if cerr != nil {
			rec.fail(http.StatusBadGateway, cerr.Error())
			d.jsonError(w, http.StatusBadGateway, cerr.Error())
			return
		}
		payload = converted
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
	rec.succeed()
}

// sendChat 按重试策略挑选账号并调用上游，返回 200 响应。
func (d *DataPlane) sendChat(
	ctx context.Context,
	r *http.Request,
	pinned *core.Account,
	record *apiKeyRecord,
	realm string,
	req *chatRequest,
) (*http.Response, *core.Account, int, error) {
	// 本轮 Turn 只构造一次：换号/重试共用同一个 RootRequestID（X-Conversation-Request-ID），
	// 每次上游尝试的 RequestID/MessageID 由 identity 层现场生成。
	roundTurn := netx.Turn{RootRequestID: netx.NewTurnRequestID()}
	exclude := make(map[string]bool)
	var lastStatus = http.StatusServiceUnavailable
	var lastErr string
	for switches := 0; switches < maxAccountSwitches; switches++ {
		var acc *core.Account
		if pinned != nil {
			if switches > 0 {
				break
			}
			acc = pinned
		} else {
			opt := core.PickOptions{
				Realm:      realm,
				Model:      req.Model,
				Exclude:    exclude,
				PrefixKey:  req.PrefixKey,
				PreferWarm: true,
			}
			if record != nil && len(record.Accounts) > 0 {
				allowed := make(map[string]bool, len(record.Accounts))
				for _, uid := range record.Accounts {
					allowed[uid] = true
				}
				opt.Allowed = allowed
			}
			acc = d.pool.PickForSession(req.SessionKey, opt)
		}
		if acc == nil {
			break
		}
		if !record.allowedAccount(acc.UID) {
			exclude[acc.UID] = true
			continue
		}
		if d.gov != nil && !d.gov.Allow(acc, req.Model) {
			exclude[acc.UID] = true
			continue
		}
		if d.gov != nil && d.gov.RestrictionHeld() {
			wait := d.gov.RestrictionHoldRemaining()
			if wait > 0 {
				return nil, acc, http.StatusServiceUnavailable,
					fmt.Errorf("restriction hold active, retry after %ds", int(wait.Seconds()))
			}
		}

		turn := roundTurn
		if turn.ConversationID == "" {
			if derived := netx.ConversationIDFor(acc.UID, req.SessionKey); derived != "" {
				turn.ConversationID = derived
			} else {
				turn.ConversationID = netx.UUID7()
			}
		}
		demote := func() {
			if d.pool != nil {
				d.pool.DemoteSession(req.SessionKey, req.PrefixKey, realm, req.Model, acc.UID)
			}
		}
		d.pool.BeginRequest(acc.UID)
		var endOnce sync.Once
		endReq := func() { endOnce.Do(func() { d.pool.EndRequest(acc.UID) }) }
		resp, err := d.callUpstream(ctx, r, acc, realm, req, turn)
		if err != nil {
			endReq()
			exclude[acc.UID] = true
			demote()
			lastErr = err.Error()
			lastStatus = http.StatusBadGateway
			if d.gov != nil {
				d.gov.OnFailure(acc, req.Model, core.FailureTransient)
			}
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK:
			if d.gov != nil {
				d.gov.OnSuccess(acc, req.Model)
			}
			resp.Body = wrapBodyOnClose(resp.Body, endReq)
			return resp, acc, 0, nil
		case http.StatusUnauthorized:
			_ = resp.Body.Close()
			refreshed, rerr := d.refresher.Refresh(ctx, d.pool, acc)
			if rerr != nil {
				d.logger.Warn("上游 401 且刷新失败", "uid", acc.UID, "err", rerr)
			}
			if refreshed {
				d.client.CloseIdle(acc)
				resp2, err2 := d.callUpstream(ctx, r, acc, realm, req, turn)
				if err2 == nil && resp2.StatusCode == http.StatusOK {
					if d.gov != nil {
						d.gov.OnSuccess(acc, req.Model)
					}
					resp2.Body = wrapBodyOnClose(resp2.Body, endReq)
					return resp2, acc, 0, nil
				}
				if resp2 != nil {
					_ = resp2.Body.Close()
				}
			}
			endReq()
			exclude[acc.UID] = true
			demote()
			lastStatus = http.StatusUnauthorized
			lastErr = "upstream unauthorized"
		case http.StatusTooManyRequests:
			detail := workbuddy.ReadError(resp.Body)
			_ = resp.Body.Close()
			endReq()
			if isWorkBuddyQuotaExhausted(detail) {
				acc.MarkQuotaExhausted(detail)
				if d.pool != nil {
					_ = d.pool.Save(acc)
				}
				exclude[acc.UID] = true
				demote()
				lastStatus = http.StatusTooManyRequests
				lastErr = "account quota exhausted"
				continue
			}
			decision := core.Decision{}
			if d.gov != nil {
				decision = d.gov.OnUpstreamStatus(acc, req.Model, resp.StatusCode, 0)
			}
			exclude[acc.UID] = true
			demote()
			lastStatus = http.StatusTooManyRequests
			lastErr = "upstream rate limited"
			if decision.Breaker || decision.Degraded {
				// 继续换号，但保留可用性降级语义。
				_ = decision
			}
		case http.StatusForbidden:
			detail := workbuddy.ReadError(resp.Body)
			code := businessCode(detail)
			_ = resp.Body.Close()
			endReq()
			if isWorkBuddyQuotaExhausted(detail) {
				acc.MarkQuotaExhausted(detail)
				if d.pool != nil {
					_ = d.pool.Save(acc)
				}
				exclude[acc.UID] = true
				demote()
				lastStatus = http.StatusTooManyRequests
				lastErr = "account quota exhausted"
				continue
			}
			decision := core.Decision{}
			if d.gov != nil {
				decision = d.gov.OnUpstreamStatus(acc, req.Model, resp.StatusCode, code)
			}
			d.persistRestriction(acc)
			lastStatus = http.StatusForbidden
			lastErr = "upstream forbidden"
			if !decision.Retry {
				// 风控红线：不换号，直接返回。
				msg := "upstream restricted"
				if detail != "" {
					msg = "upstream restricted: " + truncate(detail, 200)
				}
				return nil, acc, http.StatusForbidden, errors.New(msg)
			}
			exclude[acc.UID] = true
			demote()
		default:
			detail := workbuddy.ReadError(resp.Body)
			_ = resp.Body.Close()
			endReq()
			if isWorkBuddyQuotaExhausted(detail) {
				acc.MarkQuotaExhausted(detail)
				if d.pool != nil {
					_ = d.pool.Save(acc)
				}
				exclude[acc.UID] = true
				demote()
				lastStatus = http.StatusTooManyRequests
				lastErr = "account quota exhausted"
				continue
			}
			code := businessCode(detail)
			decision := core.Decision{}
			if d.gov != nil {
				decision = d.gov.OnUpstreamStatus(acc, req.Model, resp.StatusCode, code)
			}
			d.persistRestriction(acc)
			lastStatus = http.StatusBadGateway
			lastErr = fmt.Sprintf("upstream status %d", resp.StatusCode)
			if !decision.Retry {
				msg := lastErr
				if detail != "" {
					msg += ": " + truncate(detail, 200)
				}
				// 按上游真实状态码返回：4xx 透传原码，5xx 统一 502。
				status := http.StatusBadGateway
				if resp.StatusCode >= 400 && resp.StatusCode < 500 {
					status = resp.StatusCode
				}
				return nil, acc, status, errors.New(msg)
			}
			exclude[acc.UID] = true
			demote()
		}
	}
	if lastErr == "" {
		lastErr = "no available account"
	}
	return nil, nil, lastStatus, errors.New(lastErr)
}

// persistRestriction 在风控触发后立即把受限账号原子落盘，
// 保证进程重启后受限账号不会重新上岗。
func (d *DataPlane) persistRestriction(acc *core.Account) {
	if acc == nil || acc.RestrictedUntil <= 0 || d.pool == nil {
		return
	}
	if err := d.pool.Save(acc); err != nil && d.logger != nil {
		d.logger.Warn("受限账号落盘失败", "uid", acc.UID, "err", err)
	}
}

// trackedReadCloser 在响应体关闭时触发一次回调，用于精确释放账号在途计数。
type trackedReadCloser struct {
	io.ReadCloser
	onClose func()
}

func (t *trackedReadCloser) Close() error {
	err := t.ReadCloser.Close()
	if t.onClose != nil {
		t.onClose()
	}
	return err
}

func wrapBodyOnClose(body io.ReadCloser, onClose func()) io.ReadCloser {
	if body == nil {
		if onClose != nil {
			onClose()
		}
		return nil
	}
	return &trackedReadCloser{ReadCloser: body, onClose: onClose}
}

// callUpstream 发送一次上游请求。
func (d *DataPlane) callUpstream(ctx context.Context, r *http.Request, acc *core.Account, realm string, req *chatRequest, turn netx.Turn) (*http.Response, error) {
	identity := d.buildIdentity(acc, realm, r)
	if req != nil && req.SessionKey != "" {
		identity.SessionKey = req.SessionKey
	}
	timeout := defaultUpstreamTimeout
	if req.Stream {
		timeout = 0
	}
	return d.client.Do(ctx, workbuddy.Request{
		Account:  acc,
		Identity: identity,
		Turn:     turn,
		Body:     req.Body,
		Timeout:  timeout,
		BaseURL:  d.upstreamOverride,
	})
}

// relayChatStream 零缓冲转发上游 SSE，逐帧 Flush 并维持定时心跳。
func (d *DataPlane) relayChatStream(w http.ResponseWriter, r *http.Request, resp *http.Response, model string, start time.Time, rec *usageRecorder) {
	sw := newSSEWriter(w)
	stopKA := sw.StartKeepalive(r.Context())
	defer stopKA()

	reader := newSSEReader(resp.Body)
	defer func() { _ = reader.Close() }()
	for {
		if ctxDone(r.Context()) {
			rec.abort("client_aborted")
			return
		}
		event, data, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				rec.succeed()
			} else if !ctxDone(r.Context()) {
				rec.failOutcome(http.StatusBadGateway, "upstream stream interrupted: "+err.Error(), "upstream_aborted")
				frame := protocol.ChatStreamErrorFrame("upstream stream interrupted: "+err.Error(), "upstream_stream_error")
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
		if event != "" {
			if err := sw.WriteSSE(event, data); err != nil {
				rec.abort("client_aborted")
				return
			}
			continue
		}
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

// isWorkBuddyQuotaExhausted 判断上游错误是否表示账号积分/额度已耗尽。
func isWorkBuddyQuotaExhausted(detail string) bool {
	low := strings.ToLower(strings.TrimSpace(detail))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"quota", "credit", "insufficient", "balance", "exhausted", "limit exceeded",
		"余额", "额度", "积分", "点数", "用完", "耗尽", "不足",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// businessCode 从上游错误体里取业务码（如 11140）。
func businessCode(detail string) int {
	if detail == "" {
		return 0
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(detail), &payload); err != nil {
		return 0
	}
	for _, key := range []string{"code", "errCode", "errorCode", "status"} {
		if v, ok := payload[key]; ok {
			if n := intFrom(v); n != 0 {
				return n
			}
		}
	}
	if inner, ok := payload["error"].(map[string]any); ok {
		if v, ok := inner["code"]; ok {
			return intFrom(v)
		}
	}
	return 0
}

// truncate 截断字符串。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// notFoundFor 输出 404。
func (d *DataPlane) notFoundFor(w http.ResponseWriter, msg string) {
	d.jsonError(w, http.StatusNotFound, msg)
}

// sseReader 逐帧读取 SSE。
type sseReader struct {
	body io.ReadCloser
	rd   *bufio.Reader
}

// newSSEReader 构造 SSE 读取器。
func newSSEReader(body io.ReadCloser) *sseReader {
	return &sseReader{body: body, rd: bufio.NewReaderSize(body, 32<<10)}
}

// Close 关闭底层响应体。
func (s *sseReader) Close() error {
	if s.body == nil {
		return nil
	}
	return s.body.Close()
}

// Next 返回下一帧的 event 与 data；数据流结束时返回 io.EOF。
func (s *sseReader) Next() (string, string, error) {
	var event string
	var dataLines []string
	for {
		line, err := s.rd.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", "", err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "":
			if len(dataLines) > 0 || event != "" {
				return event, strings.Join(dataLines, "\n"), nil
			}
		case strings.HasPrefix(trimmed, ":"):
			// 注释帧，忽略。
		case strings.HasPrefix(trimmed, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
		case strings.HasPrefix(trimmed, "data:"):
			dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " "))
		}
		if errors.Is(err, io.EOF) {
			if len(dataLines) > 0 || event != "" {
				return event, strings.Join(dataLines, "\n"), nil
			}
			return "", "", io.EOF
		}
	}
}
