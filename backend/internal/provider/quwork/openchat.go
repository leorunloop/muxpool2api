package quwork

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ChatRequest 是一次 QuWork 推理请求的输入。
type ChatRequest struct {
	// Body 是已经转换成上游 chat/completions 形状的 JSON 请求体。
	Body []byte
	// SessionKey 用于同一会话优先复用同一账号。
	SessionKey string
	// AllowedAccounts 非空时只允许使用其中的账号 UID（API Key 的账号白名单）。
	AllowedAccounts []string
	// PinnedUID 非空时只允许使用这一个账号（pinned 路由）。
	PinnedUID string
}

// ChatResult 是 OpenChat 的成功结果。调用方必须 Close Stream。
type ChatResult struct {
	Stream  *Stream
	Account *Account
	Model   string
}

// resolveModelInEntries 在给定模型目录里解析客户端请求的模型名：
//  1. 精确匹配目录 id（忽略大小写）；
//  2. 精确匹配目录显示名 name（如 DeepSeek-V4.1-Flash -> deepseek-flash）；
//  3. 针对 deepseek-v4.1-flash（及带日期变体），优先映射到目录里的 deepseek-flash / deepseek-v4-flash，
//     若目录未命中则回退到 QuWork 默认的 deepseek-flash。
func resolveModelInEntries(model string, entries []map[string]any) string {
	mid := strings.TrimSpace(model)
	if mid == "" {
		return SeedModels[0]
	}
	low := strings.ToLower(mid)
	for _, e := range entries {
		if id := strings.TrimSpace(str(e["id"])); id != "" && strings.ToLower(id) == low {
			return id
		}
	}
	for _, e := range entries {
		name := strings.TrimSpace(str(e["name"]))
		id := strings.TrimSpace(str(e["id"]))
		if id != "" && name != "" && strings.ToLower(name) == low {
			return id
		}
	}
	if low == "deepseek-v4.1-flash" || strings.HasPrefix(low, "deepseek-v4.1-flash-") {
		for _, candidate := range []string{"deepseek-flash", "deepseek-v4-flash"} {
			for _, e := range entries {
				if id := strings.TrimSpace(str(e["id"])); id != "" && strings.ToLower(id) == candidate {
					return id
				}
			}
		}
		return "deepseek-flash"
	}
	return mid
}

// ResolveModel 把客户端请求的模型名解析为 QuWork 上游实际可调用的模型 ID。
func (s *Service) ResolveModel(model string) string {
	mid := strings.TrimSpace(model)
	if mid == "" {
		return SeedModels[0]
	}
	return resolveModelInEntries(mid, s.ModelEntries(false))
}

// OpenChat 选账号、发请求并做 SSE 预检（按当前规范quwork.open_chat）。
func (s *Service) OpenChat(ctx context.Context, req ChatRequest) (*ChatResult, error) {
	cfg := s.Config()
	if !cfg.Enabled {
		return nil, errBadRequestMsg("QuWork 出口未启用：请到设置页打开「启用 QuWork 出口」。")
	}
	if cfg.AutoCheckin {
		go s.maybeAutoCheckin() //nolint:gosec // G118: 自动签到是请求结束后仍需继续的独立后台任务，刻意不绑定请求 ctx（按当前规范daemon 线程）
	}

	model := ""
	upstreamBody := req.Body
	var payload map[string]any
	if json.Unmarshal(req.Body, &payload) == nil && payload != nil {
		model = strings.TrimSpace(str(payload["model"]))
	}
	if model == "" {
		model = SeedModels[0]
	}
	resolved := s.ResolveModel(model)
	if resolved != "" && resolved != model && payload != nil {
		payload["model"] = resolved
		if encoded, err := json.Marshal(payload); err == nil {
			upstreamBody = encoded
		}
		model = resolved
	}
	maxConc := s.maxConcurrentFor(cfg)
	timeout := time.Duration(cfg.StreamTimeoutSeconds * float64(time.Second))
	if timeout <= 0 {
		timeout = 600 * time.Second
	}

	var allowed map[string]bool
	if req.PinnedUID != "" {
		allowed = map[string]bool{strings.TrimSpace(req.PinnedUID): true}
	} else if len(req.AllowedAccounts) > 0 {
		allowed = map[string]bool{}
		for _, u := range req.AllowedAccounts {
			if u = strings.TrimSpace(u); u != "" {
				allowed[u] = true
			}
		}
	}

	exclude := map[string]bool{}
	var lastErr error
	const maxBusyWaits = 300 // 最多等待 15 秒（300 * 50ms），不消耗切号次数
	busyWaits := 0

	for {
		if ctx.Err() != nil {
			return nil, errUnavailable("请求已取消")
		}
		acct := s.pickAccount(model, req.SessionKey, exclude, allowed, maxConc)
		if acct == nil {
			if busyWaits < maxBusyWaits && s.hasBusyCandidate(model, exclude, allowed) {
				busyWaits++
				select {
				case <-ctx.Done():
					return nil, errUnavailable("请求已取消")
				case <-time.After(50 * time.Millisecond):
				}
				continue
			}
			break
		}
		if !s.tryAcquire(acct, maxConc) {
			continue
		}
		st, err := s.clientChat(ctx, acct, upstreamBody, model, timeout)
		if err != nil {
			s.release(acct)
			var qe *Error
			hasQE := errors.As(err, &qe) && qe != nil
			quotaExhausted := (hasQE && qe.Code == "quota_exhausted") || isQuotaExhaustedMessage(err.Error())
			if !quotaExhausted && hasQE && qe.Kind == KindBadRequest {
				return nil, err
			}
			if quotaExhausted {
				s.noteQuotaExhausted(acct.UID, err.Error())
			} else {
				s.noteError(acct.UID, err.Error(), false, true)
			}
			exclude[acct.UID] = true
			lastErr = err
			continue
		}
		s.noteSuccess(acct.UID)
		s.bindSession(req.SessionKey, acct.UID)
		return &ChatResult{Stream: st, Account: acct, Model: model}, nil
	}

	if lastErr != nil {
		return nil, lastErr
	}
	accounts := s.List()
	if len(accounts) > 0 {
		reasons := make([]string, 0, 2)
		for _, a := range accounts {
			uid := str(a["uid"])
			nick := firstNonEmptyStr(str(a["nickname"]), uid)
			if truthy(a["disabled"]) {
				reasons = append(reasons, nick+" 已停用")
			} else if truthy(a["cooling"]) {
				reasons = append(reasons, nick+" 冷却中")
			}
			if len(reasons) >= 2 {
				break
			}
		}
		if len(reasons) > 0 {
			return nil, errUnavailable("没有可用的 QuWork 账号：%s", strings.Join(reasons, "；"))
		}
	}
	return nil, errUnavailable("没有可用的 QuWork 账号：请在看板「账号」页的 QuWork 视图抓取本机账号或导入快照。")
}

// clientChat 向单个账号发送 chat/completions 请求并完成 SSE 预检。
func (s *Service) clientChat(ctx context.Context, acct *Account, body []byte, model string, timeout time.Duration) (*Stream, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	resp, err := s.doHTTP(cctx, acct, acct.APIKey, http.MethodPost, LLMBaseURL()+epChat, llmHeaders(acct.APIKey, true), body)
	if err != nil {
		cancel()
		return nil, errUnavailable("连不上 QuWork 推理接口：%v", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyMax))
		_ = resp.Body.Close()
		cancel()
		e := responseError(resp, raw)
		if e.Kind == KindUpstream && resp.StatusCode != 429 && e.Status == 0 {
			e.Message = fmt.Sprintf("QuWork 返回 HTTP %d：%s", resp.StatusCode, errorText(raw))
			e.Status = resp.StatusCode
		}
		return nil, e
	}
	st := &Stream{
		acct:    acct,
		model:   model,
		body:    &cancelReadCloser{ReadCloser: resp.Body, cancel: cancel},
		br:      bufio.NewReaderSize(resp.Body, 64*1024),
		created: time.Now().Unix(),
	}
	if err := st.preflight(); err != nil {
		_ = st.Close()
		return nil, err
	}
	st.svc = s
	return st, nil
}

func (s *Service) pickAccount(model, sessionKey string, exclude, allowed map[string]bool, maxConcurrent int) *Account {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pickLocked(model, sessionKey, exclude, allowed, maxConcurrent, nowFloat())
}

func (s *Service) tryAcquire(acct *Account, maxConcurrent int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acquireLocked(acct, maxConcurrent)
}

func (s *Service) bindSession(sessionKey, uid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindSessionLocked(sessionKey, uid)
}

func (s *Service) hasBusyCandidate(model string, exclude, allowed map[string]bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := nowFloat()
	for _, a := range s.accounts {
		if exclude[a.UID] {
			continue
		}
		if allowed != nil && !allowed[a.UID] {
			continue
		}
		if a.Disabled || a.APIKey == "" || a.CoolUntil > now || isQuotaExhausted(a) {
			continue
		}
		if a.isModelDisabled(model) {
			continue
		}
		if a.ActiveConcurrent > 0 {
			return true
		}
	}
	return false
}
