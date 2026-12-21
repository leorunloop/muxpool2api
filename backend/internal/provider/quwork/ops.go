package quwork

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// fetchBalance 刷新单个账号的积分（按当前规范fetch_balance）。
func (s *Service) fetchBalance(ctx context.Context, acct *Account, timeout time.Duration) (map[string]any, error) {
	data, err := s.accountAPI(ctx, acct, http.MethodGet, epUserSelf, nil, timeout)
	if err != nil {
		return nil, err
	}
	ent, _ := data["points_entitlement"].(map[string]any)
	if ent == nil {
		ent = map[string]any{}
	}
	credits := map[string]any{
		"remain":       toFloat(ent["total_points"]),
		"limited":      toFloat(ent["limited_points"]),
		"permanent":    toFloat(ent["permanent_points"]),
		"subscription": truthy(ent["active_subscription"]),
		"unit":         "points",
		"fetched_at":   nowFloat(),
	}
	nick := strings.TrimSpace(firstNonEmptyStr(
		str(data["display_name"]), str(data["nickname"]), str(data["username"]),
	))
	s.mu.Lock()
	acct.Credits = credits
	acct.CreditsFetchedAt = credits["fetched_at"].(float64)
	if nick != "" && acct.Nickname == acct.UID {
		acct.Nickname = nick
	}
	s.reconcileCreditsLocked(acct)
	_ = s.saveStateLocked()
	s.mu.Unlock()
	return credits, nil
}

// ensureBalance 在 TTL 内复用缓存，过期或 force 时刷新（错误吞掉，返回旧值）。
func (s *Service) ensureBalance(ctx context.Context, acct *Account, force bool, timeout time.Duration) map[string]any {
	if acct.AccessToken == "" {
		return acct.Credits
	}
	cfg := s.Config()
	s.mu.Lock()
	credits := acct.Credits
	fetched := acct.CreditsFetchedAt
	s.mu.Unlock()
	if credits != nil && !force && nowFloat()-fetched < cfg.BalanceTTLSeconds {
		return credits
	}
	out, err := s.fetchBalance(ctx, acct, timeout)
	if err != nil {
		return credits
	}
	return out
}

// checkinAccount 执行单个账号的每日签到（按当前规范checkin_account）。
func (s *Service) checkinAccount(ctx context.Context, acct *Account, timeout time.Duration) map[string]any {
	if strings.TrimSpace(acct.AccessToken) == "" {
		return map[string]any{
			"uid":      acct.UID,
			"nickname": acct.Nickname,
			"ok":       false,
			"message":  "缺少 accessToken，跳过签到",
		}
	}
	status, err := s.accountAPI(ctx, acct, http.MethodGet, epDailyState, nil, timeout)
	if err != nil {
		return map[string]any{
			"uid":      acct.UID,
			"nickname": acct.Nickname,
			"ok":       false,
			"message":  err.Error(),
		}
	}
	canClaim := truthy(status["can_claim"])
	claimed := truthy(status["claimed"])
	nextRefresh := status["next_refresh_at"]
	points := toFloat(status["points"])
	streak := int(rawFloat(status["consecutive_days"]))
	granted := false
	msg := "暂不可签到"

	if canClaim {
		res, cerr := s.accountAPI(ctx, acct, http.MethodPost, epDailyClaim, map[string]any{}, timeout)
		if cerr != nil {
			return map[string]any{
				"uid":      acct.UID,
				"nickname": acct.Nickname,
				"ok":       false,
				"message":  cerr.Error(),
			}
		}
		if v, ok := res["granted"]; ok {
			granted = truthy(v)
		} else {
			granted = true
		}
		claimed = true
		if v, ok := res["points"]; ok && v != nil {
			points = toFloat(v)
		}
		if v, ok := res["consecutive_days"]; ok && v != nil {
			streak = int(rawFloat(v))
		}
		msg = "签到成功 +" + trimFloat(points) + " 积分（连签 " + itoa(streak) + " 天）"
		_, _ = s.fetchBalance(ctx, acct, 10*time.Second)
	} else if claimed {
		msg = "今日已签到（连签 " + itoa(streak) + " 天）"
		s.mu.Lock()
		quotaDisabled := isQuotaExhaustedDisabled(acct)
		s.mu.Unlock()
		if quotaDisabled {
			_, _ = s.fetchBalance(ctx, acct, 10*time.Second)
		}
	}

	record := map[string]any{
		"date":             todayStr(),
		"ok":               claimed,
		"granted":          granted,
		"points":           points,
		"consecutive_days": streak,
		"next_refresh_at":  nextRefresh,
		"message":          msg,
		"at":               time.Now().Unix(),
	}
	s.mu.Lock()
	acct.Checkin = record
	_ = s.saveStateLocked()
	s.mu.Unlock()
	return map[string]any{
		"uid":              acct.UID,
		"nickname":         acct.Nickname,
		"ok":               claimed,
		"granted":          granted,
		"points":           points,
		"consecutive_days": streak,
		"message":          msg,
	}
}

// Checkin 签到：uid 非空只签到该账号，否则签到全部可签到账号。
func (s *Service) Checkin(ctx context.Context, uid string) (map[string]any, error) {
	s.ensureLoaded()
	uid = strings.TrimSpace(uid)
	timeout := 15 * time.Second
	if uid != "" {
		acct := s.Get(uid)
		if acct == nil {
			return nil, errNotFound("账号不存在：" + uid)
		}
		res := s.checkinAccount(ctx, acct, timeout)
		s.InvalidateOverview()
		return map[string]any{"ok": truthy(res["ok"]), "results": []any{res}, "message": res["message"]}, nil
	}
	s.mu.Lock()
	targets := make([]*Account, 0, len(s.accounts))
	for _, a := range s.accounts {
		if (a.Disabled && !isQuotaExhaustedDisabled(a)) || !a.TasksEnabled || a.AccessToken == "" {
			continue
		}
		targets = append(targets, a)
	}
	s.mu.Unlock()
	if len(targets) == 0 {
		return map[string]any{"ok": true, "results": []any{}, "message": "没有可签到的 QuWork 账号"}, nil
	}
	results := make([]any, 0, len(targets))
	okN := 0
	for _, acct := range targets {
		res := s.checkinAccount(ctx, acct, timeout)
		if truthy(res["ok"]) {
			okN++
		}
		results = append(results, res)
	}
	s.InvalidateOverview()
	return map[string]any{
		"ok":      okN > 0,
		"results": results,
		"message": "签到完成：" + itoa(okN) + "/" + itoa(len(targets)) + " 个账号已签到",
	}, nil
}

// maybeAutoCheckin 是自动签到（配置 auto_checkin 时在推理前异步触发）。
func (s *Service) maybeAutoCheckin() {
	cfg := s.Config()
	if !cfg.AutoCheckin {
		return
	}
	s.autoMu.Lock()
	if nowFloat()-s.autoAt < 300 {
		s.autoMu.Unlock()
		return
	}
	s.autoAt = nowFloat()
	s.autoMu.Unlock()

	s.mu.Lock()
	targets := make([]*Account, 0, len(s.accounts))
	today := todayStr()
	for _, a := range s.accounts {
		if (a.Disabled && !isQuotaExhaustedDisabled(a)) || !a.TasksEnabled || a.AccessToken == "" {
			continue
		}
		if a.Checkin != nil && str(a.Checkin["date"]) == today {
			continue
		}
		targets = append(targets, a)
	}
	s.mu.Unlock()
	for _, acct := range targets {
		s.checkinAccount(context.Background(), acct, 15*time.Second)
	}
	s.InvalidateOverview()
}

// fetchRemoteModels 用池中任一账号拉取远端模型列表；失败返回 nil。
func (s *Service) fetchRemoteModels(ctx context.Context) []map[string]any {
	acct := s.pickAny()
	if acct == nil {
		return nil
	}
	cfg := s.Config()
	timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
	if timeout > 15*time.Second {
		timeout = 15 * time.Second
	}
	data, err := s.llmJSON(ctx, acct, http.MethodGet, epModels, nil, timeout)
	if err != nil {
		return nil
	}
	rawList, _ := data["data"].([]any)
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := strings.TrimSpace(str(m["id"]))
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, FormatModelEntryFromRaw(id, m))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Service) pickAny() *Account {
	s.ensureLoaded()
	cfg := s.Config()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pickLocked("", "", nil, nil, cfg.MaxConcurrent, nowFloat())
}

// ModelEntries 返回模型列表（带 TTL 缓存，失败回退缓存/内置种子）。
func (s *Service) ModelEntries(force bool) []map[string]any {
	cfg := s.Config()
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	now := nowFloat()
	if !force && len(s.modelsEntries) > 0 && now-s.modelsAt < cfg.ModelsTTLSeconds {
		return s.modelsEntries
	}
	fetched := s.fetchRemoteModels(context.Background())
	stale := false
	switch {
	case fetched != nil:
		s.modelsEntries = fetched
		s.modelsStale = false
	case len(s.modelsEntries) > 0:
		stale = true
		s.modelsStale = true
	default:
		s.modelsEntries = FormatSeedModelEntries()
		s.modelsStale = false
	}
	s.modelsAt = now
	_ = stale
	return s.modelsEntries
}

// CachedModelEntries 只读内存中的目录缓存（未缓存时用内置种子），不触发远端拉取。
func (s *Service) CachedModelEntries() []map[string]any {
	s.modelsMu.Lock()
	entries := s.modelsEntries
	s.modelsMu.Unlock()
	if len(entries) == 0 {
		return FormatSeedModelEntries()
	}
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		copied := make(map[string]any, len(entry))
		for key, value := range entry {
			copied[key] = value
		}
		out = append(out, copied)
	}
	return out
}

// ModelsMeta 返回模型目录元信息（按当前规范models_meta）。
func (s *Service) ModelsMeta() map[string]any {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	at := s.modelsAt
	if at <= 0 {
		at = nowFloat()
	}
	return map[string]any{
		"source":     "quwork",
		"fetched_at": at,
		"stale":      s.modelsStale,
	}
}

// RefreshModels 强制刷新远端模型列表。
func (s *Service) RefreshModels(ctx context.Context) map[string]any {
	entries := s.ModelEntries(true)
	return map[string]any{
		"ok":      true,
		"models":  len(entries),
		"data":    entries,
		"catalog": s.ModelsMeta(),
	}
}

// InvalidateModels 清空模型缓存（下一次请求重新拉取）。
func (s *Service) InvalidateModels() {
	s.modelsMu.Lock()
	s.modelsEntries = nil
	s.modelsAt = 0
	s.modelsStale = false
	s.modelsMu.Unlock()
}

// InvalidateOverview 清空 health / overview 相关缓存。
func (s *Service) InvalidateOverview() {
	s.healthMu.Lock()
	s.healthAt = 0
	s.healthCache = nil
	s.healthMu.Unlock()
	s.overviewMu.Lock()
	s.overviewAt = 0
	s.overviewCache = nil
	s.overviewMu.Unlock()
}

// Health 返回轻量健康状态（5s 缓存）。
func (s *Service) Health(force bool) map[string]any {
	cfg := s.Config()
	now := nowFloat()
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if !force && s.healthCache != nil && now-s.healthAt < 5 {
		return s.healthCache
	}
	st := s.Stats()
	out := map[string]any{
		"ok":         cfg.Enabled,
		"configured": cfg.Enabled,
		"accounts":   st["total"],
		"healthy":    st["healthy"],
		"base_url":   LLMBaseURL(),
	}
	s.healthCache = out
	s.healthAt = now
	return out
}

// Overview 汇总账号、积分、模型（按当前规范overview）。
func (s *Service) Overview(ctx context.Context, force bool) map[string]any {
	s.ensureLoaded()
	cfg := s.Config()
	s.mu.Lock()
	snapshot := make([]*Account, len(s.accounts))
	copy(snapshot, s.accounts)
	s.mu.Unlock()

	for _, acct := range snapshot {
		s.mu.Lock()
		token := acct.AccessToken
		disabled := acct.Disabled
		quotaDisabled := isQuotaExhaustedDisabled(acct)
		s.mu.Unlock()
		if token != "" && (!disabled || quotaDisabled) {
			s.ensureBalance(ctx, acct, force, 8*time.Second)
		}
	}

	st := s.Stats()
	statsAny := map[string]any{}
	for k, v := range st {
		statsAny[k] = v
	}
	var sumRemain, sumLimited, sumPermanent float64
	for _, acct := range snapshot {
		s.mu.Lock()
		credits := acct.Credits
		s.mu.Unlock()
		if credits == nil {
			continue
		}
		sumRemain += rawFloat(credits["remain"])
		sumLimited += rawFloat(credits["limited"])
		sumPermanent += rawFloat(credits["permanent"])
	}
	statsAny["credits"] = round2(sumRemain)
	statsAny["credits_limited"] = round2(sumLimited)
	statsAny["credits_permanent"] = round2(sumPermanent)

	return map[string]any{
		"service":  "quwork",
		"region":   "cn",
		"online":   cfg.Enabled,
		"base_url": LLMBaseURL(),
		"stats":    statsAny,
		"accounts": s.List(),
		"models":   s.ModelEntries(false),
	}
}

// RefreshCredits 刷新积分：传 uid 时仅刷新指定账号，否则刷新所有带 accessToken 的账号。
func (s *Service) RefreshCredits(ctx context.Context, uids ...string) map[string]any {
	s.ensureLoaded()
	targetUID := ""
	if len(uids) > 0 {
		targetUID = strings.TrimSpace(uids[0])
	}
	if targetUID != "" {
		acct := s.Get(targetUID)
		if acct == nil {
			return map[string]any{"ok": false, "refreshed": 0, "message": "账号不存在：" + targetUID}
		}
		s.mu.Lock()
		token := acct.AccessToken
		nick := acct.Nickname
		s.mu.Unlock()
		if token == "" {
			return map[string]any{"ok": false, "refreshed": 0, "message": "该账号缺少 accessToken，无法刷新积分"}
		}
		if _, err := s.fetchBalance(ctx, acct, 12*time.Second); err != nil {
			return map[string]any{"ok": false, "refreshed": 0, "message": "积分刷新失败：" + err.Error()}
		}
		s.InvalidateOverview()
		return map[string]any{
			"ok":        true,
			"refreshed": 1,
			"total":     1,
			"message":   "已刷新 " + nick + " 的 QuWork 积分",
		}
	}

	s.mu.Lock()
	snapshot := make([]*Account, len(s.accounts))
	copy(snapshot, s.accounts)
	s.mu.Unlock()
	total := 0
	okN := 0
	for _, acct := range snapshot {
		s.mu.Lock()
		token := acct.AccessToken
		s.mu.Unlock()
		if token == "" {
			continue
		}
		total++
		if _, err := s.fetchBalance(ctx, acct, 12*time.Second); err == nil {
			okN++
		}
	}
	s.InvalidateOverview()
	if total == 0 {
		return map[string]any{"ok": true, "refreshed": 0, "message": "没有包含 accessToken 的账号可刷新积分"}
	}
	return map[string]any{
		"ok":        okN > 0,
		"refreshed": okN,
		"total":     total,
		"message":   "已刷新 " + itoa(okN) + "/" + itoa(total) + " 个账号的 QuWork 积分",
	}
}

// TestAccount 对指定 QuWork 账号发起最小流式会话测试（不写用量、失败不自动停用）。
func (s *Service) TestAccount(ctx context.Context, uid string) map[string]any {
	start := time.Now()
	s.ensureLoaded()
	uid = strings.TrimSpace(uid)
	acct := s.Get(uid)
	if acct == nil {
		msg := "账号不存在：" + uid
		return map[string]any{"ok": false, "uid": uid, "latency_ms": int64(0), "reply": "", "error": msg, "message": msg}
	}
	targetModel := s.ResolveModel("deepseek-flash")
	if strings.TrimSpace(targetModel) == "" {
		targetModel = SeedModels[0]
	}
	formatLatency := func(ms int64) string {
		if ms >= 1000 {
			return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
		}
		return fmt.Sprintf("%dms", ms)
	}
	fail := func(reason string) map[string]any {
		latency := time.Since(start).Milliseconds()
		for _, secret := range []string{acct.APIKey, acct.AccessToken} {
			if len(secret) >= 6 {
				reason = strings.ReplaceAll(reason, secret, "***")
			}
		}
		reason = truncateRunes(strings.TrimSpace(reason), 260)
		if reason == "" {
			reason = "对话测试失败"
		}
		return map[string]any{
			"ok":         false,
			"uid":        uid,
			"model":      targetModel,
			"latency_ms": latency,
			"reply":      "",
			"error":      reason,
			"message":    fmt.Sprintf("对话测试失败（%s · %s）：%s", formatLatency(latency), targetModel, reason),
		}
	}
	if strings.TrimSpace(acct.APIKey) == "" {
		return fail("该账号缺少 API Key")
	}
	cfg := s.Config()
	timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
	if timeout <= 0 || timeout > 25*time.Second {
		timeout = 25 * time.Second
	}
	rawBody, err := json.Marshal(map[string]any{
		"model":       targetModel,
		"messages":    []any{map[string]any{"role": "user", "content": "请只回复OK"}},
		"stream":      true,
		"max_tokens":  16,
		"temperature": 0,
	})
	if err != nil {
		return fail("构造最小会话请求失败")
	}

	s.mu.Lock()
	acct.ActiveConcurrent++
	s.mu.Unlock()
	st, err := s.clientChat(ctx, acct, rawBody, targetModel, timeout)
	if err != nil {
		s.release(acct)
		return fail(err.Error())
	}
	st.readOnly = true
	defer func() { _ = st.Close() }()

	agg, err := AggregateStream(ctx, st, targetModel)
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

	balHint := ""
	if strings.TrimSpace(acct.AccessToken) != "" {
		if credits, berr := s.fetchBalance(ctx, acct, 8*time.Second); berr == nil {
			balHint = " · 积分 " + trimFloat(toFloat(credits["remain"]))
		}
	}
	s.noteSuccess(uid)
	s.InvalidateOverview()
	latency := time.Since(start).Milliseconds()
	return map[string]any{
		"ok":         true,
		"uid":        uid,
		"model":      targetModel,
		"latency_ms": latency,
		"reply":      preview,
		"error":      "",
		"message":    fmt.Sprintf("对话测试通过（%s · %s · 回复: %s%s）", formatLatency(latency), targetModel, preview, balHint),
	}
}

// Enable 重新启用账号。
func (s *Service) Enable(uid string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	acct := s.Get(uid)
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	s.mu.Lock()
	acct.Disabled = false
	acct.DisabledReason = ""
	acct.CoolUntil = 0
	acct.LastError = ""
	_ = s.saveStateLocked()
	s.mu.Unlock()
	s.InvalidateOverview()
	return map[string]any{"ok": true, "uid": uid, "message": "已启用 " + acct.Nickname}, nil
}

// Disable 手动停用账号。
func (s *Service) Disable(uid, reason string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	acct := s.Get(uid)
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "手动停用"
	}
	reason = truncateRunes(reason, 120)
	s.mu.Lock()
	acct.Disabled = true
	acct.DisabledReason = reason
	_ = s.saveStateLocked()
	s.mu.Unlock()
	s.InvalidateOverview()
	return map[string]any{"ok": true, "uid": uid, "message": "已停用 " + acct.Nickname}, nil
}

// ClearCooldown 清除冷却与错误计数。
func (s *Service) ClearCooldown(uid string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	acct := s.Get(uid)
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	s.mu.Lock()
	acct.CoolUntil = 0
	acct.LastError = ""
	acct.ErrorCount = 0
	s.mu.Unlock()
	s.InvalidateOverview()
	return map[string]any{"ok": true, "uid": uid, "message": "已清除 " + acct.Nickname + " 冷却"}, nil
}

// SetNote 保存账号备注。
func (s *Service) SetNote(uid, note string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	acct := s.Get(uid)
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	note = truncateRunes(strings.TrimSpace(note), 120)
	s.mu.Lock()
	acct.Note = note
	_ = s.saveStateLocked()
	s.mu.Unlock()
	return map[string]any{"ok": true, "uid": uid, "note": note, "message": "备注已保存"}, nil
}

// SetTasksEnabled 开关该账号的自动签到任务。
func (s *Service) SetTasksEnabled(uid string, enabled bool) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	acct := s.Get(uid)
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	s.mu.Lock()
	acct.TasksEnabled = enabled
	_ = s.saveStateLocked()
	s.mu.Unlock()
	word := "已暂停"
	if enabled {
		word = "已开启"
	}
	return map[string]any{
		"ok":            true,
		"uid":           uid,
		"tasks_enabled": enabled,
		"message":       word + " " + acct.Nickname + " 签到任务",
	}, nil
}

// SetProxySlot 绑定/解绑出口代理槽。
func (s *Service) SetProxySlot(uid, slotID string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	acct := s.Get(uid)
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" {
		found := false
		for _, sl := range core.ProxySlots(s.accountsDir) {
			if sl.ID == slotID {
				found = true
				break
			}
		}
		if !found {
			return nil, errBadRequestMsg("代理槽不存在：" + slotID)
		}
	}
	s.mu.Lock()
	acct.ProxySlot = slotID
	_ = s.saveStateLocked()
	s.applyProxySlotsLocked()
	s.mu.Unlock()
	return map[string]any{"ok": true, "uid": uid, "proxy_slot": slotID, "message": "出口代理已更新"}, nil
}

// SetWeight 设置账号调度权重（1..100）。
func (s *Service) SetWeight(uid string, weight int) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	s.ensureLoaded()
	w := normalizeWeight(weight)
	s.mu.Lock()
	acct := s.byUID[uid]
	if acct == nil {
		s.mu.Unlock()
		return nil, errNotFound("账号不存在：" + uid)
	}
	acct.Weight = w
	_ = s.saveStateLocked()
	s.mu.Unlock()
	return map[string]any{"ok": true, "uid": uid, "weight": w, "message": "调度权重已更新"}, nil
}

// SetDisabledModels 设置该账号禁用的模型列表。
func (s *Service) SetDisabledModels(uid string, models []string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errBadRequest("uid required")
	}
	s.ensureLoaded()
	list := normalizeDisabledModels(models)
	s.mu.Lock()
	acct := s.byUID[uid]
	if acct == nil {
		s.mu.Unlock()
		return nil, errNotFound("账号不存在：" + uid)
	}
	acct.DisabledModels = list
	_ = s.saveStateLocked()
	s.mu.Unlock()
	return map[string]any{"ok": true, "uid": uid, "disabled_models": list, "message": "禁用模型已更新"}, nil
}

// AddManualAccount 手动添加/更新 QuWork 账号（按当前规范add_manual_account）。
func (s *Service) AddManualAccount(ctx context.Context, apiKey, accessToken, nickname, uid, note string) (map[string]any, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, errBadRequest("请填写 QURIVS_LLM_API_KEY")
	}
	accessToken = strings.TrimSpace(accessToken)
	session := map[string]any{}
	if accessToken != "" {
		session["accessToken"] = accessToken
	}
	auth := BuildAuthFromSession(apiKey, session, "manual", strings.TrimSpace(nickname), strings.TrimSpace(uid))
	var notePtr *string
	if strings.TrimSpace(note) != "" {
		n := strings.TrimSpace(note)
		notePtr = &n
	}
	acct, created, err := s.Upsert(auth, notePtr)
	if err != nil {
		return nil, err
	}
	if accessToken != "" {
		_, _ = s.fetchBalance(ctx, acct, 10*time.Second)
	}
	s.InvalidateOverview()
	s.InvalidateModels()
	word := "已添加"
	if !created {
		word = "已更新"
	}
	return map[string]any{
		"ok":      true,
		"created": created,
		"account": s.publicOf(acct),
		"message": word + " QuWork 账号：" + acct.Nickname,
	}, nil
}

func (s *Service) publicOf(acct *Account) map[string]any {
	cfg := s.Config()
	s.mu.Lock()
	defer s.mu.Unlock()
	return acct.public(cfg.MaxConcurrent, nowFloat())
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func trimFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', 2, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}
