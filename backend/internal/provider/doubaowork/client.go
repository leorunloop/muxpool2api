package doubaowork

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/netx"
)

const poolTimeout = 30 * time.Minute

// Prepared 是解析后的请求参数（模型映射 + 思考强度）。
type Prepared struct {
	Model  ParsedModel
	Effort string
}

// Prepare 解析 OpenAI 请求体里的模型名与思考强度。
func Prepare(payload map[string]any, cfg Config) Prepared {
	model := ParseModel(str(payload["model"]), cfg.DefaultModel)
	effort := ResolveEffort(model, payload["reasoning_effort"], cfg.ReasoningEffort)
	return Prepared{Model: model, Effort: effort}
}

// ChatRequest 是一次 OpenChat 调用所需的全部输入。
type ChatRequest struct {
	Payload         map[string]any
	Prepared        Prepared
	SessionKey      string
	AllowedAccounts []string
	PinnedUID       string
}

// ChatResult 是一次成功对话的结果。
type ChatResult struct {
	Stream  *Stream
	UID     string
	Name    string
	Model   string
	Account string
}

// ---------------------------------------------------------------- 账号选择

func (s *Service) eligibleLocked(a *account, now float64) bool {
	if a == nil || a.Disabled || a.Cookie == "" {
		return false
	}
	if quotaExhaustedLocked(a) {
		return false
	}
	return a.CoolUntil <= now
}

func (s *Service) pickAndAcquire(req ChatRequest, exclude map[string]bool) (*account, bool, error) {
	cfg := s.Config()
	s.ensureLoaded()
	now := nowFloat()

	var allowed map[string]bool
	if len(req.AllowedAccounts) > 0 {
		allowed = make(map[string]bool, len(req.AllowedAccounts))
		for _, u := range req.AllowedAccounts {
			allowed[strings.TrimSpace(u)] = true
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var cands []*account
	hasBusy := false
	reqModelRaw := req.Prepared.Model.Raw
	reqModelDisplay := req.Prepared.Model.DisplayModel
	reqPayloadModel := str(req.Payload["model"])
	for _, uid := range s.order {
		a := s.acnts[uid]
		if !s.eligibleLocked(a, now) {
			continue
		}
		if exclude != nil && exclude[a.UID] {
			continue
		}
		if allowed != nil && !allowed[a.UID] && !allowed[a.Name] {
			continue
		}
		if req.PinnedUID != "" && a.UID != req.PinnedUID {
			continue
		}
		if a.isModelDisabled(reqModelRaw, reqModelDisplay, reqPayloadModel) {
			continue
		}
		if max := cfg.MaxConcurrent; max > 0 && a.active >= max {
			hasBusy = true
			continue
		}
		cands = append(cands, a)
	}
	if len(cands) == 0 {
		return nil, hasBusy, errUnavailable("豆包工作没有可用账号")
	}
	// 会话亲和：同一 sessionKey 优先回到上一次成功的账号。
	if req.SessionKey != "" {
		if uid := s.sessions[req.SessionKey]; uid != "" {
			for _, a := range cands {
				if a.UID == uid {
					a.active++
					a.dispatchCount++
					a.LastUsed = now
					return a, false, nil
				}
			}
		}
	}
	// 其余按有效并发负载、加权派发比例、最近最少使用挑。
	best := cands[0]
	better := func(a, b *account) bool {
		wa := float64(a.effectiveWeight())
		wb := float64(b.effectiveWeight())
		la := float64(a.active) / wa
		lb := float64(b.active) / wb
		if la != lb {
			return la < lb
		}
		da := float64(a.dispatchCount) / wa
		db := float64(b.dispatchCount) / wb
		if da != db {
			return da < db
		}
		return a.LastUsed < b.LastUsed
	}
	for _, a := range cands[1:] {
		if better(a, best) {
			best = a
		}
	}
	best.active++
	best.dispatchCount++
	best.LastUsed = now
	if req.SessionKey != "" {
		s.sessions[req.SessionKey] = best.UID
	}
	return best, false, nil
}

func (s *Service) releaseAccount(uid string) {
	s.mu.Lock()
	if a := s.acnts[uid]; a != nil && a.active > 0 {
		a.active--
	}
	s.mu.Unlock()
}

func (s *Service) setConversation(uid, sessionKey, conv string) {
	if sessionKey == "" || conv == "" {
		return
	}
	s.mu.Lock()
	s.conv[uid+"|"+sessionKey] = conv
	s.mu.Unlock()
}

func (s *Service) conversation(uid, sessionKey string) string {
	if sessionKey == "" {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.conv[uid+"|"+sessionKey]
}

func isQuotaExhaustedMessage(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"quota", "credit", "insufficient", "balance", "exhausted", "limit exceeded",
		"余额", "额度", "积分", "点数", "用完", "耗尽", "次数已达上限", "次数用完", "免费次数",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// recordFailure 把一次上游失败记到账号上并落盘（401 停用、额度耗尽自动停用、429 冷却）。
func (s *Service) recordFailure(a *account, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = &Error{Kind: KindUpstream, Message: err.Error()}
	}
	now := nowFloat()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.acnts[a.UID]
	if cur == nil {
		return
	}
	switch {
	case e.Code == "quota_exhausted" || isQuotaExhaustedMessage(e.Message):
		reason := QuotaExhaustedReasonPrefix + " 额度已耗尽：" + truncateRunes(e.Message, 80)
		cur.Disabled = true
		cur.DisabledReason = reason
		cur.CoolUntil = 0
		cur.LastError = e.Message
		cur.ErrorCount++
		if cur.Quota == nil {
			cur.Quota = map[string]any{}
		}
		cur.Quota["remaining"] = 0.0
		cur.Quota["exhausted"] = true
	case e.Kind == KindAuth:
		cur.Disabled = true
		cur.DisabledReason = "Cookie 失效：" + truncateRunes(e.Message, 80)
		cur.LastError = e.Message
		cur.ErrorCount++
	case e.Kind == KindUpstream:
		if e.Status == 429 {
			cur.CoolUntil = now + 120
			cur.LastError = e.Message
			cur.ErrorCount++
		} else if e.Status >= 500 {
			cur.CoolUntil = now + 30
			cur.LastError = e.Message
			cur.ErrorCount++
		} else {
			cur.LastError = e.Message
			cur.ErrorCount++
		}
	default:
		cur.LastError = e.Message
		cur.ErrorCount++
	}
	cur.UpdatedAt = now
	_ = s.saveLocked(cur)
	// 回写内存指针的字段，保证同一次 OpenChat 后续可见。
	a.Disabled = cur.Disabled
	a.DisabledReason = cur.DisabledReason
	a.CoolUntil = cur.CoolUntil
	a.LastError = cur.LastError
	a.ErrorCount = cur.ErrorCount
}

func (s *Service) recordSuccess(a *account) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.acnts[a.UID]
	if cur == nil {
		return
	}
	if cur.ErrorCount != 0 || cur.LastError != "" || cur.CoolUntil != 0 {
		cur.ErrorCount = 0
		cur.LastError = ""
		cur.CoolUntil = 0
		cur.UpdatedAt = nowFloat()
		_ = s.saveLocked(cur)
	}
}

func failoverEligible(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Kind {
	case KindAuth, KindUnavailable:
		return true
	case KindUpstream:
		return e.Status == 429 || e.Status >= 500 || e.Code == "quota_exhausted" || isQuotaExhaustedMessage(e.Message)
	default:
		return false
	}
}

// ---------------------------------------------------------------- 上游 HTTP

func upstreamOrigin() string {
	return strings.TrimRight(envOr("MUXPOOL2API_DOUBAOWORK_ORIGIN", "https://www.doubao.com"), "/")
}

func chatEndpoint() string {
	if v := envOr("MUXPOOL2API_DOUBAOWORK_CHAT_URL", ""); v != "" {
		return v
	}
	return upstreamOrigin() + upstreamChatPath
}

var defaultDoubaoHTTPClient = &http.Client{Timeout: poolTimeout}

func (s *Service) clientFor(a *account) (*http.Client, error) {
	if s.registry == nil {
		return defaultDoubaoHTTPClient, nil
	}
	pool, err := s.registry.Pool(netx.PoolConfig{
		AccountUID:       a.UID,
		CredentialDigest: sha256Hex("doubaowork:" + a.Cookie),
		Proxy:            s.proxyURLForSlot(a.ProxySlot),
		Timeout:          poolTimeout,
	})
	if err != nil {
		return nil, errUnavailable("获取豆包工作连接池失败：%v", err)
	}
	return pool.HTTPClient(), nil
}

func deviceOf(a *account) string {
	if strings.TrimSpace(a.DeviceID) != "" {
		return a.DeviceID
	}
	return shortHash(a.Cookie)
}

func buildChatURL(endpoint string, a *account) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range defaultChatQuery {
		if _, exists := q[k]; !exists {
			q.Set(k, v)
		}
	}
	dev := deviceOf(a)
	if a.LocalAppID == "497858" {
		q.Set("aid", "497858")
		q.Set("real_aid", "497858")
		q.Set("web_platform", "browser")
		q.Set("doubao_device_platform", "web")
		q.Del("client_platform")
		q.Del("runtime")
		q.Del("runtime_version")
	}
	q.Set("device_id", dev)
	fp := cookieValue(a.Cookie, "s_v_web_id")
	if fp == "" {
		fp = "verify_" + dev
	}
	q.Set("fp", fp)
	q.Set("tea_uuid", dev)
	if a.WebID != "" {
		q.Set("web_id", a.WebID)
	} else {
		q.Set("web_id", dev)
	}
	q.Set("web_tab_id", uuid())
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (s *Service) accountHeaders(a *account) map[string]string {
	h := map[string]string{
		"Content-Type":  "application/json",
		"Accept":        "*/*",
		"Referer":       "https://www.doubao.com/",
		"User-Agent":    upstreamUserAgent,
		"Cookie":        a.Cookie,
		"agw-js-conv":   "str, str",
		"last-event-id": "undefined",
		"x-flow-trace":  "04-0000000000000000000000000000000-0000000000000000-01",
	}
	if csrf := cookieValue(a.Cookie, "passport_csrf_token"); csrf != "" {
		h["X-Tt-Passport-Csrf-Token"] = csrf
	}
	return h
}

// OpenChat 选择账号并发起一次豆包工作对话。失败时按 401/额度耗尽停用、429 冷却并自动换号。
func (s *Service) OpenChat(ctx context.Context, req ChatRequest) (*ChatResult, error) {
	cfg := s.Config()
	if !cfg.Enabled {
		return nil, errUnavailable("豆包工作渠道未启用")
	}
	if req.Prepared.Model.Raw == "" {
		req.Prepared = Prepare(req.Payload, cfg)
	}
	s.ensureLoaded()
	s.mu.RLock()
	maxAttempts := len(s.order)
	s.mu.RUnlock()
	if maxAttempts < 3 {
		maxAttempts = 3
	}
	if maxAttempts > 20 {
		maxAttempts = 20
	}
	if req.PinnedUID != "" {
		maxAttempts = 1
	}

	exclude := map[string]bool{}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var a *account
		var pickErr error
		for wait := 0; wait < 300; wait++ {
			var hasBusy bool
			a, hasBusy, pickErr = s.pickAndAcquire(req, exclude)
			if pickErr == nil || !hasBusy {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		if pickErr != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, pickErr
		}
		res, err := s.tryChat(ctx, a, req, cfg)
		if err == nil {
			return res, nil
		}
		s.releaseAccount(a.UID)
		exclude[a.UID] = true
		lastErr = err
		s.recordFailure(a, err)
		if req.PinnedUID != "" || !failoverEligible(err) {
			return nil, err
		}
		// 清掉失败的会话亲和，下一次换号。
		if req.SessionKey != "" {
			s.mu.Lock()
			delete(s.sessions, req.SessionKey)
			s.mu.Unlock()
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errUnavailable("豆包工作没有可用账号")
}

func (s *Service) tryChat(ctx context.Context, a *account, req ChatRequest, cfg Config) (*ChatResult, error) {
	_, _, _, toolSig, toolsActive := resolveToolConfig(req.Payload)
	convKey := req.SessionKey
	if convKey != "" && toolSig != "" {
		convKey = convKey + "|tools:" + toolSig
	}
	conv := s.conversation(a.UID, convKey)

	// 兼容历史「粘贴 Cookie」账号：缺 web_id / local_app_id 时按 Cookie 现场解析并持久化。
	// local_app_id 决定桌面版(582478)/网页版(497858)通道，用错会让上游直接断开 SSE。
	ac := *a
	if ac.WebID == "" || ac.LocalAppID == "" || ac.DeviceID == "" {
		ident := s.resolveCookieIdentity(ctx, ac.Cookie)
		if ac.DeviceID == "" {
			ac.DeviceID = ident.DeviceID
		}
		if ac.WebID == "" {
			ac.WebID = ident.WebID
		}
		if ac.LocalAppID == "" {
			ac.LocalAppID = ident.LocalAppID
		}
		if ac.WebID != "" || ac.LocalAppID != "" {
			if uerr := s.UpdateIdentity(ac.UID, ac.WebID, ac.LocalAppID); uerr == nil {
				slog.Info("doubaowork 已补全账号身份", "uid", ac.UID, "web_id", ac.WebID, "local_app_id", ac.LocalAppID)
			}
		}
	}

	var uploadedImages []UploadedImage
	if imgs := ExtractCurrentTurnImages(req.Payload); len(imgs) > 0 {
		var uerr error
		uploadedImages, uerr = s.uploadImages(ctx, &ac, imgs)
		if uerr != nil {
			return nil, uerr
		}
	}

	o := buildBodyOptions{
		Config:          cfg,
		ConversationID:  conv,
		Flatten:         conv == "",
		MaxHistoryRunes: cfg.MaxHistoryRunes,
		Effort:          req.Prepared.Effort,
		Images:          uploadedImages,
	}
	raw, _, err := BuildChatBody(req.Payload, req.Prepared.Model, o)
	if err != nil {
		return nil, err
	}

	endpoint, err := buildChatURL(chatEndpoint(), &ac)
	if err != nil {
		return nil, errBadRequest("构造豆包工作请求地址失败：%v", err)
	}

	// 豆包工作上游始终以 SSE 流式返回，非流式/compact 请求同样可能耗时较长，统一取较长流式超时。
	timeout := cfg.StreamTimeoutSeconds
	if cfg.TimeoutSeconds > timeout {
		timeout = cfg.TimeoutSeconds
	}
	if timeout <= 0 {
		timeout = 300
	}
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout*float64(time.Second)))
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(string(raw)))
	if err != nil {
		cancel()
		return nil, errBadRequest("构造豆包工作请求失败：%v", err)
	}
	for k, v := range s.accountHeaders(&ac) {
		httpReq.Header.Set(k, v)
	}
	client, err := s.clientFor(&ac)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		cancel()
		if reqCtx.Err() == context.DeadlineExceeded {
			return nil, errUpstream("豆包工作上游超时", http.StatusGatewayTimeout, "")
		}
		return nil, errUnavailable("连不上豆包工作接口：%v", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()
		msg := truncateRunes(strings.TrimSpace(string(body)), 200)
		if resp.StatusCode != http.StatusUnauthorized && isQuotaExhaustedMessage(msg) {
			return nil, errUpstream(fmt.Sprintf("豆包工作额度已耗尽（HTTP %d）%s", resp.StatusCode, msg), http.StatusTooManyRequests, "quota_exhausted")
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, errAuth(fmt.Sprintf("豆包工作 Cookie 失效（HTTP %d）%s", resp.StatusCode, msg), resp.StatusCode)
		case http.StatusTooManyRequests:
			return nil, errUpstream("豆包工作上游限流（HTTP 429）", 429, "")
		default:
			return nil, errUpstream(fmt.Sprintf("豆包工作上游 HTTP %d: %s", resp.StatusCode, msg), resp.StatusCode, "")
		}
	}

	promptTokens := estimatePromptTokens(req.Payload["messages"])
	rawHead := &strings.Builder{}
	st := &Stream{
		id:           "chatcmpl-" + shortHash(a.UID+uuid()),
		created:      time.Now().Unix(),
		model:        req.Prepared.Model.DisplayModel,
		includeUsage: wantUsage(req.Payload),
		promptTokens: promptTokens,
		body:         resp.Body,
		cancel:       cancel,
		contentType:  resp.Header.Get("Content-Type"),
		raw:          rawHead,
		br:           bufio.NewReaderSize(io.TeeReader(resp.Body, &headWriter{b: rawHead}), 64<<10),
		accountUID:   a.UID,
		accountName:  a.Name,
		toolsActive:  toolsActive,
	}
	st.onConv = func(conv string) {
		s.setConversation(a.UID, convKey, conv)
	}
	st.onDone = func() { s.recordSuccess(a) }
	st.release = func() { s.releaseAccount(a.UID) }
	return &ChatResult{Stream: st, UID: a.UID, Name: a.Name, Model: req.Prepared.Model.DisplayModel, Account: a.Name}, nil
}

func wantUsage(p map[string]any) bool {
	if v, ok := p["stream_options"].(map[string]any); ok {
		return truthy(v["include_usage"])
	}
	return false
}

// ---------------------------------------------------------------- Stream

// Stream 把豆包工作 SSE 翻译成 OpenAI chat.completion.chunk 的 JSON 字符串序列。
type Stream struct {
	id           string
	created      int64
	model        string
	includeUsage bool
	promptTokens int

	body        io.ReadCloser
	cancel      context.CancelFunc
	br          *bufio.Reader
	contentType string
	raw         *strings.Builder

	pending  []string
	sawEnd   bool
	sentDone bool
	closed   bool

	sawChunkDelta bool
	sawText       bool
	roleSent      bool
	lastReason    string
	completion    strings.Builder

	toolsActive   bool
	toolParser    toolCallParser
	toolCallCount int

	accountUID  string
	accountName string

	onConv  func(string)
	onDone  func()
	release func()

	mu sync.Mutex
}

// AccountUID 返回处理本次对话的账号 uid。
func (s *Stream) AccountUID() string { return s.accountUID }

func (s *Stream) chunk(delta map[string]any, finish any) string {
	m := map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (s *Stream) usage() map[string]any {
	comp := estimateTokens(s.completion.String())
	return map[string]any{
		"prompt_tokens":     s.promptTokens,
		"completion_tokens": comp,
		"total_tokens":      s.promptTokens + comp,
	}
}

func (s *Stream) ensureRole() {
	if s.roleSent {
		return
	}
	s.roleSent = true
	s.pending = append(s.pending, s.chunk(map[string]any{"role": "assistant", "content": ""}, nil))
}

func (s *Stream) emitRawContent(text string) {
	if text == "" {
		return
	}
	s.ensureRole()
	s.sawText = true
	s.completion.WriteString(text)
	s.pending = append(s.pending, s.chunk(map[string]any{"content": text}, nil))
}

func (s *Stream) emitToolCall(call parsedToolCall) {
	s.ensureRole()
	idx := s.toolCallCount
	s.toolCallCount++
	s.completion.WriteString(call.Name)
	s.completion.WriteString(call.Arguments)
	delta := map[string]any{
		"tool_calls": []any{
			map[string]any{
				"index": idx,
				"id":    newToolCallID(),
				"type":  "function",
				"function": map[string]any{
					"name":      call.Name,
					"arguments": call.Arguments,
				},
			},
		},
	}
	s.pending = append(s.pending, s.chunk(delta, nil))
}

func (s *Stream) flushToolParser() {
	if !s.toolsActive {
		return
	}
	plain, calls := s.toolParser.Flush()
	if plain != "" {
		s.emitRawContent(plain)
	}
	for _, c := range calls {
		s.emitToolCall(c)
	}
}

func (s *Stream) emitContent(text string) {
	if text == "" {
		return
	}
	if !s.toolsActive {
		s.emitRawContent(text)
		return
	}
	plain, calls := s.toolParser.Feed(text)
	if plain != "" {
		s.emitRawContent(plain)
	}
	for _, c := range calls {
		s.emitToolCall(c)
	}
}

func (s *Stream) emitReason(text string) {
	text = strings.TrimSpace(text)
	if text == "" || text == s.lastReason {
		return
	}
	if s.lastReason != "" {
		text = "\n" + text
	}
	s.ensureRole()
	s.completion.WriteString(text)
	s.pending = append(s.pending, s.chunk(map[string]any{"reasoning_content": text}, nil))
	s.lastReason = text
}

type streamChunkPayload struct {
	PatchOp []struct {
		PatchValue struct {
			ContentBlock []struct {
				BlockType int `json:"block_type"`
				Content   struct {
					TextBlock *struct {
						Text string `json:"text"`
					} `json:"text_block"`
					ThinkingBlock *struct {
						StreamingTitle string `json:"streaming_title"`
						FinishTitle    string `json:"finish_title"`
					} `json:"thinking_block"`
					FileOperationBlock *struct {
						Header *struct {
							Summary string `json:"summary"`
						} `json:"header"`
					} `json:"file_operation_block"`
				} `json:"content"`
			} `json:"content_block"`
		} `json:"patch_value"`
	} `json:"patch_op"`
}

func (s *Stream) handle(event, payload string) {
	switch event {
	case "CHUNK_DELTA":
		var d struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(payload), &d) == nil && d.Text != "" {
			s.sawChunkDelta = true
			s.emitContent(d.Text)
		}
	case "STREAM_CHUNK":
		var d streamChunkPayload
		if json.Unmarshal([]byte(payload), &d) != nil {
			return
		}
		for _, op := range d.PatchOp {
			for _, b := range op.PatchValue.ContentBlock {
				switch b.BlockType {
				case 10000:
					if !s.sawChunkDelta && b.Content.TextBlock != nil && b.Content.TextBlock.Text != "" {
						s.emitContent(b.Content.TextBlock.Text)
					}
				case 10040:
					if b.Content.ThinkingBlock != nil {
						t := b.Content.ThinkingBlock.StreamingTitle
						if t == "" {
							t = b.Content.ThinkingBlock.FinishTitle
						}
						if t != "" {
							s.emitReason(t)
						}
					}
				case 10019:
					if b.Content.FileOperationBlock != nil && b.Content.FileOperationBlock.Header != nil && b.Content.FileOperationBlock.Header.Summary != "" {
						s.emitReason("[" + b.Content.FileOperationBlock.Header.Summary + "]")
					}
				}
			}
		}
	case "SSE_ACK":
		var d struct {
			AckClientMeta struct {
				ConversationID string `json:"conversation_id"`
				SectionID      string `json:"section_id"`
			} `json:"ack_client_meta"`
		}
		if json.Unmarshal([]byte(payload), &d) == nil && d.AckClientMeta.ConversationID != "" && s.onConv != nil {
			s.onConv(d.AckClientMeta.ConversationID)
		}
	case "SSE_REPLY_END":
		var d struct {
			EndType       int `json:"end_type"`
			MsgFinishAttr struct {
				Brief string `json:"brief"`
			} `json:"msg_finish_attr"`
		}
		_ = json.Unmarshal([]byte(payload), &d)
		s.flushToolParser()
		if !s.sawText && s.toolCallCount == 0 && strings.TrimSpace(d.MsgFinishAttr.Brief) != "" {
			s.emitContent(d.MsgFinishAttr.Brief)
			s.flushToolParser()
		}
		s.ensureRole()
		finishReason := "stop"
		if s.toolCallCount > 0 {
			finishReason = "tool_calls"
		}
		s.pending = append(s.pending, s.chunk(map[string]any{}, finishReason))
		if s.includeUsage {
			u := s.usage()
			m := map[string]any{
				"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model,
				"choices": []any{}, "usage": u,
			}
			b, _ := json.Marshal(m)
			s.pending = append(s.pending, string(b))
		}
		s.sawEnd = true
		if s.onDone != nil {
			s.onDone()
		}
	}
}

func (s *Stream) readEvent() (string, string, error) {
	var event string
	var data []string
	for {
		line, err := s.br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(data) > 0 || event != "" {
					ev := event
					payload := strings.Join(data, "\n")
					return ev, payload, nil
				}
				return "", "", io.EOF
			}
			return "", "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if event == "" && len(data) == 0 {
				continue
			}
			return event, strings.Join(data, "\n"), nil
		}
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		case strings.HasPrefix(line, ":"):
			// 注释帧（含 : ping 心跳）。
			_ = line
		}
	}
}

// Next 返回下一个 OpenAI chunk 的 JSON 字符串，最后一个是 "[DONE]"；读完后返回 io.EOF。
func (s *Stream) Next() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if len(s.pending) > 0 {
			out := s.pending[0]
			s.pending = s.pending[1:]
			return out, nil
		}
		if s.sentDone {
			return "", io.EOF
		}
		if s.sawEnd {
			s.pending = append(s.pending, "[DONE]")
			s.sentDone = true
			continue
		}
		ev, data, err := s.readEvent()
		if err != nil {
			if errors.Is(err, io.EOF) {
				snippet := truncateRunes(strings.TrimSpace(s.raw.String()), 500)
				slog.Warn("doubaowork 上游流异常结束", "content_type", s.contentType, "snippet", snippet)
				return "", fmt.Errorf("豆包工作上游流在 SSE_REPLY_END 前结束（content-type=%s）", s.contentType)
			}
			return "", err
		}
		s.handle(ev, data)
	}
}

// Close 释放上游流并归还账号并发额度。可重复调用。
func (s *Stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	err := s.body.Close()
	if s.release != nil {
		s.release()
	}
	return err
}

// AggregateStream 把 chunk 流聚合成一个 OpenAI chat.completion 响应。
func AggregateStream(ctx context.Context, st *Stream, fallbackModel string) (map[string]any, error) {
	var content, reasoning strings.Builder
	type aggToolCall struct {
		id   string
		name string
		args strings.Builder
	}
	var toolCalls []*aggToolCall
	toolCallIdx := map[int]int{}
	finish := "stop"
	model := fallbackModel
	id := ""
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		line, err := st.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if line == "[DONE]" {
			break
		}
		var c struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(line), &c) != nil {
			continue
		}
		if c.ID != "" {
			id = c.ID
		}
		if c.Model != "" {
			model = c.Model
		}
		for _, ch := range c.Choices {
			content.WriteString(ch.Delta.Content)
			reasoning.WriteString(ch.Delta.ReasoningContent)
			for _, tc := range ch.Delta.ToolCalls {
				pos, exists := toolCallIdx[tc.Index]
				if !exists {
					pos = len(toolCalls)
					toolCallIdx[tc.Index] = pos
					toolCalls = append(toolCalls, &aggToolCall{})
				}
				item := toolCalls[pos]
				if tc.ID != "" {
					item.id = tc.ID
				}
				if tc.Function.Name != "" {
					item.name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					item.args.WriteString(tc.Function.Arguments)
				}
			}
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				finish = *ch.FinishReason
			}
		}
	}
	if id == "" {
		id = st.id
	}
	msg := map[string]any{"role": "assistant", "content": content.String()}
	if len(toolCalls) > 0 {
		calls := make([]any, 0, len(toolCalls))
		for _, tc := range toolCalls {
			callID := tc.id
			if callID == "" {
				callID = newToolCallID()
			}
			calls = append(calls, map[string]any{
				"id":   callID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.name,
					"arguments": tc.args.String(),
				},
			})
		}
		msg["tool_calls"] = calls
		if content.Len() == 0 {
			msg["content"] = nil
		}
		if finish == "stop" {
			finish = "tool_calls"
		}
	}
	if reasoning.Len() > 0 {
		msg["reasoning_content"] = reasoning.String()
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": st.created,
		"model":   model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
		"usage":   st.usage(),
	}, nil
}

// headWriter 截留上游响应的前 4KB，便于流异常结束时定位原因。
type headWriter struct {
	b *strings.Builder
	n int
}

func (h *headWriter) Write(p []byte) (int, error) {
	if h.n < 4096 {
		k := 4096 - h.n
		if len(p) < k {
			k = len(p)
		}
		h.b.Write(p[:k])
		h.n += k
	}
	return len(p), nil
}
