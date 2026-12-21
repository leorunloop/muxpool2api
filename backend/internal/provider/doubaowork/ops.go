package doubaowork

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// ---------------------------------------------------------------- 额度

func numOf(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		clean := strings.NewReplacer(",", "", " ", "", "¥", "", "$", "").Replace(t)
		f, err := strconv.ParseFloat(strings.TrimSpace(clean), 64)
		if err == nil {
			return f
		}
	}
	return 0
}

type quotaGroup struct {
	Name    string  `json:"name"`
	Total   float64 `json:"total"`
	Used    float64 `json:"used"`
	Percent float64 `json:"percent"`
	EndTime int64   `json:"end_time,omitempty"`
}

// collectQuota 递归找出所有 window_limits 并累加总额与已用。
func collectQuota(v any, groups *[]quotaGroup, total, used *float64) {
	switch t := v.(type) {
	case map[string]any:
		if limits, ok := t["window_limits"].([]any); ok {
			gname, _ := t["feature_group_name"].(string)
			for _, l := range limits {
				lm, ok := l.(map[string]any)
				if !ok {
					continue
				}
				tt := numOf(lm["total_amount"])
				uu := numOf(lm["used_amount"])
				if tt <= 0 && uu <= 0 {
					continue
				}
				*total += tt
				*used += uu
				*groups = append(*groups, quotaGroup{
					Name: gname, Total: tt, Used: uu,
					Percent: numOf(lm["used_percent"]),
					EndTime: int64(numOf(lm["end_time"])),
				})
			}
		}
		for _, child := range t {
			collectQuota(child, groups, total, used)
		}
	case []any:
		for _, child := range t {
			collectQuota(child, groups, total, used)
		}
	}
}

func (s *Service) quotaEndpoint() string {
	if v := envOr("MUXPOOL2API_DOUBAOWORK_QUOTA_URL", ""); v != "" {
		return v
	}
	return upstreamOrigin() + upstreamQuotaPath
}

// fetchQuota 调豆包可信额度接口，返回规范化额度快照。
func (s *Service) fetchQuota(ctx context.Context, a *account, timeout time.Duration) (map[string]any, error) {
	u, err := url.Parse(s.quotaEndpoint())
	if err != nil {
		return nil, err
	}
	q := u.Query()
	for k, v := range defaultChatQuery {
		if _, exists := q[k]; !exists {
			q.Set(k, v)
		}
	}
	q.Set("device_id", deviceOf(a))
	u.RawQuery = q.Encode()

	cctx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		cctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	httpReq, err := http.NewRequestWithContext(cctx, http.MethodPost, u.String(), strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	for k, v := range s.accountHeaders(a) {
		httpReq.Header.Set(k, v)
	}
	client, err := s.clientFor(a)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, errUnavailable("查询豆包工作额度失败：%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, errAuth("豆包工作 Cookie 失效（额度查询）", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errUpstream("额度查询 HTTP "+resp.Status, resp.StatusCode, "")
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, errUpstream("额度响应解析失败："+err.Error(), 502, "")
	}
	var total, used float64
	var groups []quotaGroup
	if data, ok := payload["data"].(map[string]any); ok {
		collectQuota(data, &groups, &total, &used)
	}
	remaining := total - used
	if remaining < 0 {
		remaining = 0
	}
	percent := 0.0
	if total > 0 {
		percent = float64(int(used/total*1000)) / 10
	}
	out := map[string]any{
		"total": total, "used": used, "remaining": remaining, "percent": percent,
		"groups": groups, "at": nowFloat(),
	}
	if data, ok := payload["data"].(map[string]any); ok {
		if v, ok := data["quota_remaining_amount"]; ok && v != nil {
			out["remaining_amount"] = numOf(v)
		}
	}
	if total <= 0 {
		// 解析不到任何 quota window 时保留上游原文，便于定位新返回结构。
		out["raw"] = truncateRunes(string(raw), 800)
	}
	return out, nil
}

func (s *Service) storeQuota(uid string, q map[string]any, qerr error) {
	s.ensureLoaded()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.acnts[uid]
	if a == nil {
		return
	}
	if q != nil {
		a.Quota = q
		a.QuotaAt = nowFloat()
		if rawFloat(q["total"]) > 0 {
			if rawFloat(q["remaining"]) <= 0 {
				if !a.Disabled {
					reason := QuotaExhaustedReasonPrefix + " 可用额度已归 0"
					a.Disabled = true
					a.DisabledReason = reason
					a.LastError = reason
					a.CoolUntil = 0
				}
			} else {
				delete(q, "exhausted")
				if isQuotaExhaustedDisabled(a) {
					a.Disabled = false
					a.DisabledReason = ""
					a.LastError = ""
					a.CoolUntil = 0
				}
			}
		}
	} else if qerr != nil {
		a.LastError = qerr.Error()
	}
	a.UpdatedAt = nowFloat()
	_ = s.saveLocked(a)
}

// RefreshCredits 刷新额度快照：传 uid 时仅刷新指定账号，否则刷新所有启用账号。
func (s *Service) RefreshCredits(ctx context.Context, uids ...string) map[string]any {
	s.ensureLoaded()
	targetUID := ""
	if len(uids) > 0 {
		targetUID = strings.TrimSpace(uids[0])
	}
	if targetUID != "" {
		a := s.Get(targetUID)
		if a == nil {
			return map[string]any{"ok": false, "refreshed": 0, "message": "账号不存在：" + targetUID}
		}
		if a.Cookie == "" {
			return map[string]any{"ok": false, "refreshed": 0, "message": "该账号缺少 Cookie，无法刷新积分"}
		}
		q, err := s.fetchQuota(ctx, a, 15*time.Second)
		s.storeQuota(a.UID, q, err)
		s.InvalidateOverview()
		if err != nil {
			return map[string]any{"ok": false, "refreshed": 0, "message": "积分刷新失败：" + err.Error()}
		}
		return map[string]any{
			"ok":        true,
			"refreshed": 1,
			"total":     1,
			"message":   "已刷新 " + a.Name + " 的豆包工作积分",
		}
	}

	s.mu.RLock()
	snaps := make([]*account, 0, len(s.order))
	for _, uid := range s.order {
		if a := s.acnts[uid]; a != nil {
			cp := *a
			snaps = append(snaps, &cp)
		}
	}
	s.mu.RUnlock()

	total, okN := 0, 0
	for _, a := range snaps {
		if (a.Disabled && !isQuotaExhaustedDisabled(a)) || a.Cookie == "" {
			continue
		}
		total++
		q, err := s.fetchQuota(ctx, a, 15*time.Second)
		s.storeQuota(a.UID, q, err)
		if err == nil {
			okN++
		}
	}
	s.InvalidateOverview()
	return map[string]any{
		"ok":        okN > 0,
		"refreshed": okN,
		"total":     total,
		"message":   "已刷新 " + itoa(okN) + "/" + itoa(total) + " 个账号的豆包工作额度",
	}
}

// ---------------------------------------------------------------- 签到

// doCheckin 执行签到，具体协议见 checkin.go。
func (s *Service) doCheckin(ctx context.Context, a *account, timeout time.Duration) map[string]any {
	return s.doCampaignCheckin(ctx, a, timeout)
}

// checkinPendingCooldown 是「上游已受理但未结算」状态下的重试间隔：
// 上游对同一账号的领奖请求只会回「领取结果确认中」，短时间内反复重试
// 既打不开口子也会刷满上游风控，因此冷却期内直接复用上次结果。
var checkinPendingCooldown = 10 * time.Minute

func formatReward(n int) string {
	if n <= 0 {
		return ""
	}
	return itoa(n) + " 积分"
}

func sameDay(ts float64, now time.Time) bool {
	if ts <= 0 {
		return false
	}
	t := time.Unix(int64(ts), 0).Local()
	return t.Year() == now.Year() && t.YearDay() == now.YearDay()
}

// Checkin 手动触发签到：uid 为空表示全部启用（或因额度归 0 自动停用）且有 Cookie 的账号
// （同一自然日内重复调用直接返回缓存，不重复打上游）。
func (s *Service) Checkin(ctx context.Context, uid string) (map[string]any, error) {
	s.ensureLoaded()
	uid = strings.TrimSpace(uid)
	now := time.Now()

	s.mu.RLock()
	var targets []*account
	for _, id := range s.order {
		a := s.acnts[id]
		if a == nil {
			continue
		}
		if uid != "" {
			if a.UID != uid {
				continue
			}
		} else if (a.Disabled && !isQuotaExhaustedDisabled(a)) || strings.TrimSpace(a.Cookie) == "" {
			continue
		}
		cp := *a
		targets = append(targets, &cp)
	}
	s.mu.RUnlock()
	if uid != "" && len(targets) == 0 {
		return nil, errNotFound("账号不存在：" + uid)
	}
	if uid == "" && len(targets) == 0 {
		return map[string]any{
			"ok":      false,
			"results": []map[string]any{},
			"total":   0,
			"message": "当前没有可签到的豆包工作账号（请先启用账号并配置 Cookie）",
		}, nil
	}

	checkinOne := func(a *account) map[string]any {
		if sameDay(a.CheckinAt, now) {
			st, _ := a.Checkin["status"].(string)
			cached := st == "ok" || st == "already" ||
				(st == "pending" && now.Sub(time.Unix(int64(a.CheckinAt), 0)) < checkinPendingCooldown)
			if cached {
				cp := map[string]any{}
				for k, v := range a.Checkin {
					cp[k] = v
				}
				cp["cached"] = true
				// 缓存命中同样补一次额度刷新：签到奖励到账后需要立刻反映到面板。
				s.refreshQuotaAfterCheckin(ctx, a.UID, cp)
				return cp
			}
		}
		res := s.doCheckin(ctx, a, 20*time.Second)
		if st, _ := res["status"].(string); st == "ok" || st == "already" {
			s.refreshQuotaAfterCheckin(ctx, a.UID, res)
		}
		s.storeCheckin(a.UID, res)
		return res
	}

	results := make([]map[string]any, len(targets))
	if len(targets) == 1 {
		results[0] = checkinOne(targets[0])
		if uid != "" {
			return results[0], nil
		}
		return map[string]any{"ok": true, "results": results, "total": len(results)}, nil
	}

	const maxParallel = 3
	sem := make(chan struct{}, maxParallel)
	var wg sync.WaitGroup
	for i, a := range targets {
		wg.Add(1)
		go func(idx int, acct *account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = checkinOne(acct)
		}(i, a)
	}
	wg.Wait()
	return map[string]any{"ok": true, "results": results, "total": len(results)}, nil
}

// refreshQuotaAfterCheckin 在签到成功/幂等命中后立即拉一次额度快照，让
// 「签到生效」体现在面板上：额度、剩余量、以及因额度不足被自动停用的状态
// 都随之更新（奖励到账后账号可立即恢复调度）。
func (s *Service) refreshQuotaAfterCheckin(ctx context.Context, uid string, res map[string]any) {
	s.mu.RLock()
	a := s.acnts[uid]
	var snap account
	if a != nil {
		snap = *a
	}
	s.mu.RUnlock()
	if a == nil {
		return
	}
	q, err := s.fetchQuota(ctx, &snap, 15*time.Second)
	if err != nil {
		res["quota_error"] = err.Error()
		return
	}
	s.storeQuota(uid, q, nil)
	res["quota"] = q

	if rawFloat(q["remaining"]) > 0 {
		_ = s.mutate(uid, func(ac *account) {
			if strings.Contains(ac.DisabledReason, "额度") {
				ac.Disabled = false
				ac.DisabledReason = ""
				ac.CoolUntil = 0
				ac.UpdatedAt = nowFloat()
			}
		})
	} else {
		s.InvalidateOverview()
	}
}

func (s *Service) storeCheckin(uid string, res map[string]any) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.acnts[uid]
	if a == nil {
		return
	}
	a.Checkin = res
	a.CheckinAt = nowFloat()
	a.UpdatedAt = nowFloat()
	_ = s.saveLocked(a)
}

// ---------------------------------------------------------------- 概览 / 健康

func (s *Service) InvalidateOverview() {
	s.overviewMu.Lock()
	s.overviewAt = 0
	s.overviewCache = nil
	s.overviewMu.Unlock()
}

// Health 返回轻量健康状态（5s 缓存）。
func (s *Service) Health(force bool) map[string]any {
	cfg := s.Config()
	now := nowFloat()
	s.overviewMu.Lock()
	defer s.overviewMu.Unlock()
	if !force && s.overviewCache != nil && now-s.overviewAt < 5 {
		if h, ok := s.overviewCache["health"].(map[string]any); ok {
			return h
		}
	}
	total, ready := s.RealmStats()
	out := map[string]any{
		"ok":            cfg.Enabled && total > 0,
		"configured":    cfg.Enabled,
		"accounts":      total,
		"healthy":       ready,
		"base_url":      "/v1",
		"default_model": cfg.DefaultModel,
	}
	return out
}

// Overview 汇总账号、额度、模型。
func (s *Service) Overview(ctx context.Context, force bool) map[string]any {
	s.ensureLoaded()
	cfg := s.Config()
	now := nowFloat()
	if !force && s.overviewCache != nil && now-s.overviewAt < 5 {
		return s.overviewCache
	}

	st := s.Stats()
	stats := map[string]any{}
	for k, v := range st {
		stats[k] = v
	}
	sumRemain := 0.0
	known := 0
	s.mu.RLock()
	for _, a := range s.acnts {
		if a.Quota != nil {
			if v, ok := a.Quota["remaining"]; ok {
				sumRemain += rawFloat(v)
				known++
			}
		}
	}
	s.mu.RUnlock()
	stats["quota_remaining"] = round1(sumRemain)
	stats["quota_accounts"] = known

	out := map[string]any{
		"service":  AccountKind,
		"region":   "cn",
		"online":   cfg.Enabled,
		"base_url": "/v1",
		"stats":    stats,
		"accounts": s.List(),
		"models":   s.ModelEntries(false),
		"config":   s.MaskedConfig(),
	}

	s.overviewMu.Lock()
	s.overviewCache = out
	s.overviewAt = nowFloat()
	s.overviewMu.Unlock()
	return out
}

// ---------------------------------------------------------------- 模型

// ModelEntries 返回模型目录（内置静态目录，force 参数保留以对齐渠道接口）。
func (s *Service) ModelEntries(force bool) []map[string]any {
	cfg := s.Config()
	return ModelEntries(cfg)
}

// ModelsMeta 返回模型目录元信息。
func (s *Service) ModelsMeta() map[string]any {
	cfg := s.Config()
	return map[string]any{
		"models":        ModelEntries(cfg),
		"default_model": cfg.DefaultModel,
		"source":        "builtin",
		"count":         len(builtinModels),
	}
}

// RefreshModels 刷新模型目录（内置静态目录，无需远端拉取）。
func (s *Service) RefreshModels(ctx context.Context) map[string]any {
	return map[string]any{
		"ok":      true,
		"models":  s.ModelEntries(true),
		"count":   len(builtinModels),
		"message": "豆包工作模型目录为内置静态目录",
	}
}

// InvalidateModels 兼容渠道接口（内置目录无需失效）。
func (s *Service) InvalidateModels() {}

// Probe 返回服务自检信息。
func (s *Service) Probe() map[string]any {
	cfg := s.Config()
	total, ready := s.RealmStats()
	return map[string]any{
		"ok": true, "service": AccountKind, "enabled": cfg.Enabled,
		"accounts": total, "healthy": ready,
	}
}

// TestAccount 对指定豆包工作账号发起一次最小真实会话测试（不写用量、失败不自动停用）。
func (s *Service) TestAccount(ctx context.Context, uid string) map[string]any {
	start := time.Now()
	uid = strings.TrimSpace(uid)
	a := s.Get(uid)
	if a == nil {
		msg := "账号不存在：" + uid
		return map[string]any{"ok": false, "uid": uid, "latency_ms": int64(0), "reply": "", "error": msg, "message": msg}
	}
	cfg := s.Config()
	modelName := strings.TrimSpace(cfg.DefaultModel)
	if modelName == "" {
		modelName = DefaultModelName
	}
	formatLatency := func(ms int64) string {
		if ms >= 1000 {
			return strconv.FormatFloat(float64(ms)/1000.0, 'f', 1, 64) + "s"
		}
		return itoa(int(ms)) + "ms"
	}
	fail := func(reason string) map[string]any {
		latency := time.Since(start).Milliseconds()
		if len(a.Cookie) >= 6 {
			reason = strings.ReplaceAll(reason, a.Cookie, "***")
		}
		reason = truncateRunes(strings.TrimSpace(reason), 260)
		if reason == "" {
			reason = "对话测试失败"
		}
		return map[string]any{
			"ok":         false,
			"uid":        uid,
			"model":      modelName,
			"latency_ms": latency,
			"reply":      "",
			"error":      reason,
			"message":    "对话测试失败（" + formatLatency(latency) + " · " + modelName + "）：" + reason,
		}
	}
	if strings.TrimSpace(a.Cookie) == "" {
		return fail("该账号缺少 Cookie")
	}

	payload := map[string]any{
		"model":       modelName,
		"messages":    []any{map[string]any{"role": "user", "content": "请只回复OK"}},
		"stream":      true,
		"max_tokens":  16,
		"temperature": 0,
	}
	prepared := Prepare(payload, cfg)
	if prepared.Model.DisplayModel != "" {
		modelName = prepared.Model.DisplayModel
	}

	tctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req := ChatRequest{
		Payload:    payload,
		Prepared:   prepared,
		SessionKey: "__muxpool2api_probe__:" + a.UID,
		PinnedUID:  a.UID,
	}
	res, err := s.tryChat(tctx, a, req, cfg)
	if err != nil {
		return fail(err.Error())
	}
	// TestAccount 未占用并发槽，置空 release/onDone 避免误扣并发计数或跳过空回复校验。
	res.Stream.release = nil
	res.Stream.onDone = nil
	defer func() { _ = res.Stream.Close() }()

	agg, err := AggregateStream(tctx, res.Stream, modelName)
	if err != nil {
		return fail(err.Error())
	}
	reply := ""
	if choices, ok := agg["choices"].([]any); ok && len(choices) > 0 {
		if ch, ok := choices[0].(map[string]any); ok {
			if msg, ok := ch["message"].(map[string]any); ok {
				reply = strings.TrimSpace(str(msg["content"]))
				if reply == "" {
					reply = strings.TrimSpace(str(msg["reasoning_content"]))
				}
			}
		}
	}
	if reply == "" {
		return fail("模型返回空回复")
	}
	reply = strings.ReplaceAll(strings.ReplaceAll(reply, "\r", " "), "\n", " ")
	preview := truncateRunes(strings.TrimSpace(reply), 40)

	s.recordSuccess(a)
	s.InvalidateOverview()
	latency := time.Since(start).Milliseconds()
	return map[string]any{
		"ok":         true,
		"uid":        uid,
		"model":      modelName,
		"latency_ms": latency,
		"reply":      preview,
		"error":      "",
		"message":    "对话测试通过（" + formatLatency(latency) + " · " + modelName + " · 回复: " + preview + "）",
	}
}

// ---------------------------------------------------------------- 自动池候选

// Candidates 返回豆包工作渠道的纯内存候选快照。
func (s *Service) Candidates(now time.Time) []core.AutoCandidate {
	s.ensureLoaded()
	nowSec := float64(now.Unix())
	cfg := s.Config()
	maxC := cfg.MaxConcurrent
	if maxC < 1 {
		maxC = 1
	}
	models := make([]string, 0, len(builtinModels))
	for _, sp := range builtinModels {
		models = append(models, sp.ID)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]core.AutoCandidate, 0, len(s.acnts))
	for _, uid := range s.order {
		a := s.acnts[uid]
		if a == nil {
			continue
		}
		exhausted := quotaExhaustedLocked(a)
		acctModels := make([]string, 0, len(models))
		for _, id := range models {
			if !a.isModelDisabled(id) {
				acctModels = append(acctModels, id)
			}
		}
		out = append(out, core.AutoCandidate{
			Realm:          core.AutoRealmDoubaoWork,
			UID:            a.UID,
			Enabled:        !a.Disabled,
			TokenValid:     a.Cookie != "",
			Cooling:        a.CoolUntil > nowSec,
			QuotaExhausted: exhausted,
			InFlight:       a.active,
			MaxConcurrent:  maxC,
			LastUsed:       a.LastUsed,
			Weight:         a.effectiveWeight(),
			SupportsVision: len(acctModels) > 0,
			VisionModels:   append([]string(nil), acctModels...),
			Models:         acctModels,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}

var _ = errors.Is
