package codearts

import (
	"math"
	"sort"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

// QuotaExhaustedReasonPrefix 标识因可用积分归 0 自动停用的账号。
// 这类账号不参与推理调度，但仍允许参与签到、刷新积分与保活，积分恢复后自动重新启用。
const QuotaExhaustedReasonPrefix = "quota_exhausted:"

// isQuotaExhaustedDisabled 报告账号是否仅因积分归 0 被自动停用（s.mu 已持有或只读快照）。
func isQuotaExhaustedDisabled(a *Account) bool {
	return a != nil && a.Disabled && strings.HasPrefix(a.DisabledReason, QuotaExhaustedReasonPrefix)
}

// creditsExhaustedLocked 报告账号是否已拉取到明确的额度信息且可用余量 <= 0（s.mu 已持有）。
func creditsExhaustedLocked(a *Account) bool {
	if a == nil || a.Info == nil {
		return false
	}
	credits, _ := a.Info["credits"].(map[string]any)
	total, _ := credits["total"].(map[string]any)
	if total == nil {
		return false
	}
	if _, hasRemain := total["remain"]; !hasRemain {
		return false
	}
	return asFloat(total["remain"]) <= 0
}

// pickLocked 按「能服务该模型 + 健康 + 有可用积分 + 并发未满」选账号（s.mu 已持有）。
func (s *Service) pickLocked(model, sessionKey string, exclude map[string]bool, allowed map[string]bool) *Account {
	now := s.now()
	nowF := nowUnix(now)
	usable := func(a *Account) bool {
		if exclude[a.UID] {
			return false
		}
		if allowed != nil && !allowed[a.UID] {
			return false
		}
		if creditsExhaustedLocked(a) {
			return false
		}
		if a.IsModelDisabled(model) {
			return false
		}
		if resolved, ok := a.ResolveModel(model); ok && a.IsModelDisabled(resolved) {
			return false
		}
		return a.Healthy(now) && a.ActiveConcurrent < a.MaxConcurrent
	}
	// 会话粘性：同一段对话优先回到上次的账号（已耗尽额度或禁用模型的账号不再粘性锁定）。
	if sessionKey != "" {
		if uid, ok := s.affinity[sessionKey]; ok && uid != "" {
			if a := s.getAccountLocked(uid); a != nil && usable(a) && a.HasModel(model) {
				return a
			}
		}
	}
	var candidates []*Account
	for _, a := range s.accounts {
		if usable(a) {
			candidates = append(candidates, a)
		}
	}
	var capable []*Account
	for _, a := range candidates {
		if a.HasModel(model) {
			capable = append(capable, a)
		}
	}
	pool := capable
	if len(pool) == 0 {
		pool = candidates
	}
	if len(pool) == 0 {
		return nil
	}
	_ = nowF
	sort.SliceStable(pool, func(i, j int) bool {
		wi := float64(pool[i].EffectiveWeight())
		wj := float64(pool[j].EffectiveWeight())
		li := float64(pool[i].ActiveConcurrent) / wi
		lj := float64(pool[j].ActiveConcurrent) / wj
		if li != lj {
			return li < lj
		}
		di := float64(pool[i].DispatchCount) / wi
		dj := float64(pool[j].DispatchCount) / wj
		if di != dj {
			return di < dj
		}
		return pool[i].LastUsed < pool[j].LastUsed
	})
	return pool[0]
}

// Pick 按条件选一个账号。
func (s *Service) Pick(model, sessionKey string, exclude map[string]bool, allowed map[string]bool) *Account {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pickLocked(model, sessionKey, exclude, allowed)
}

// Acquire 占用一个并发名额。
func (s *Service) Acquire(acct *Account) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acct.ActiveConcurrent >= acct.MaxConcurrent {
		return false
	}
	acct.ActiveConcurrent++
	acct.DispatchCount++
	acct.LastUsed = nowUnix(s.now())
	return true
}

// Release 释放一个并发名额。
func (s *Service) Release(acct *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acct.ActiveConcurrent > 0 {
		acct.ActiveConcurrent--
	}
}

// bindSession 记录会话粘性。
func (s *Service) bindSession(sessionKey, uid string) {
	if sessionKey == "" || uid == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.affinity == nil {
		s.affinity = map[string]string{}
	}
	s.affinity[sessionKey] = uid
	if len(s.affinity) > 4096 {
		keys := make([]string, 0, len(s.affinity))
		for k := range s.affinity {
			keys = append(keys, k)
		}
		for i := 0; i < 1024 && i < len(keys); i++ {
			delete(s.affinity, keys[i])
		}
	}
}

// NoteSuccess 清除错误计数与冷却。
func (s *Service) NoteSuccess(acct *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acct.ErrCount != 0 || acct.CoolUntil != 0 || acct.LastError != "" {
		acct.ErrCount = 0
		acct.CoolUntil = 0
		acct.LastError = ""
		s.saveStateLocked()
	}
}

// NoteCooldown 立即将账号置入指定秒数的冷却，并清零连续错误计数。
func (s *Service) NoteCooldown(acct *Account, message string, seconds float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct.LastError = truncate(message, 200)
	acct.CoolUntil = nowUnix(s.now()) + seconds
	acct.ErrCount = 0
	s.saveStateLocked()
}

// markQuotaExhaustedLocked 将账号标记为「积分归 0 自动停用」，并同步清零内存额度余量（s.mu 已持有）。
func (s *Service) markQuotaExhaustedLocked(acct *Account, message string) {
	if acct == nil {
		return
	}
	detail := strings.TrimSpace(message)
	if detail == "" {
		detail = "可用积分已归 0"
	}
	reason := QuotaExhaustedReasonPrefix + " " + truncate(detail, 180)
	acct.Disabled = true
	acct.DisabledReason = reason
	acct.LastError = reason
	acct.CoolUntil = 0
	acct.ErrCount = 0
	if acct.Info != nil {
		if credits, ok := acct.Info["credits"].(map[string]any); ok && credits != nil {
			if total, ok := credits["total"].(map[string]any); ok && total != nil {
				total["remain"] = 0.0
			}
		}
	}
	s.saveStateLocked()
}

// NoteQuotaExhausted 在上游返回积分耗尽时自动停用账号并持久化状态。
func (s *Service) NoteQuotaExhausted(acct *Account, message string) {
	s.mu.Lock()
	s.markQuotaExhaustedLocked(acct, message)
	s.mu.Unlock()
	s.InvalidateOverview()
}

// reconcileCreditsStateLocked 根据最新拉取到的积分信息自动停用或自动恢复账号（s.mu 已持有）。
// 返回是否发生了启用/停用状态变更。
func (s *Service) reconcileCreditsStateLocked(acct *Account, info map[string]any) bool {
	if acct == nil || info == nil {
		return false
	}
	credits, _ := info["credits"].(map[string]any)
	total, _ := credits["total"].(map[string]any)
	if total == nil {
		return false
	}
	if _, hasRemain := total["remain"]; !hasRemain {
		return false
	}
	remain := asFloat(total["remain"])
	if remain <= 0 {
		if !acct.Disabled {
			s.markQuotaExhaustedLocked(acct, "可用积分已归 0")
			return true
		}
		return false
	}
	if isQuotaExhaustedDisabled(acct) {
		acct.Disabled = false
		acct.DisabledReason = ""
		acct.LastError = ""
		acct.ErrCount = 0
		acct.CoolUntil = 0
		s.saveStateLocked()
		return true
	}
	return false
}

// NoteError 记录错误：terminal 停用、soft 冷却 60s、否则累计到 3 次冷却 600s。
func (s *Service) NoteError(acct *Account, message string, soft, terminal bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct.LastError = truncate(message, 200)
	if terminal {
		acct.Disabled = true
		acct.DisabledReason = acct.LastError
	} else if soft {
		acct.CoolUntil = nowUnix(s.now()) + SoftCooldown
	} else {
		acct.ErrCount++
		if acct.ErrCount >= ErrThreshold {
			acct.CoolUntil = nowUnix(s.now()) + ErrCooldown
			acct.ErrCount = 0
		}
	}
	s.saveStateLocked()
}

// noteError 小写别名（内部使用）。
func (s *Service) noteError(acct *Account, message string, soft, terminal bool) {
	s.NoteError(acct, message, soft, terminal)
}

// ---------------------------------------------------------------------------
// 管理操作
// ---------------------------------------------------------------------------

// Enable 启用账号。
func (s *Service) Enable(uid string) bool {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return false
	}
	acct.Disabled = false
	acct.DisabledReason = ""
	acct.LastError = ""
	acct.ErrCount = 0
	acct.CoolUntil = 0
	s.saveStateLocked()
	return true
}

// Disable 停用账号。
func (s *Service) Disable(uid, reason string) bool {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return false
	}
	if reason == "" {
		reason = "manual disable"
	}
	acct.Disabled = true
	acct.DisabledReason = reason
	acct.LastError = reason
	s.saveStateLocked()
	return true
}

// Remove 删除账号文件并从池中移除。
func (s *Service) Remove(uid string) bool {
	s.ensureLoaded()
	s.mu.Lock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		s.mu.Unlock()
		return false
	}
	filtered := s.accounts[:0]
	for _, a := range s.accounts {
		if a.UID != uid {
			filtered = append(filtered, a)
		}
	}
	s.accounts = filtered
	s.saveStateLocked()
	s.mu.Unlock()
	s.DeleteAuth(uid)
	return true
}

// ClearCooldown 清除冷却与错误计数。
func (s *Service) ClearCooldown(uid string) bool {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return false
	}
	acct.CoolUntil = 0
	acct.ErrCount = 0
	s.saveStateLocked()
	return true
}

// SetNote 设置备注（最多 200 字符）。
func (s *Service) SetNote(uid, note string) bool {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return false
	}
	acct.Note = truncate(strings.TrimSpace(note), 200)
	s.saveStateLocked()
	return true
}

// SetTasksEnabled 设置是否参与后台任务。
func (s *Service) SetTasksEnabled(uid string, enabled bool) bool {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return false
	}
	acct.TasksEnabled = enabled
	s.saveStateLocked()
	return true
}

// SetWeight 设置调度权重（1..100）。
func (s *Service) SetWeight(uid string, weight int) (int, bool) {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return 0, false
	}
	acct.Weight = normalizeWeight(weight)
	s.saveStateLocked()
	return acct.Weight, true
}

// SetDisabledModels 设置该账号禁用的模型列表（统一小写、去重、排序）。
func (s *Service) SetDisabledModels(uid string, models []string) ([]string, bool) {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return nil, false
	}
	acct.DisabledModels = normalizeDisabledModels(models)
	s.saveStateLocked()
	return acct.DisabledModels, true
}

// SetProxySlot 绑定代理槽并立即生效；返回运行时代理 URL。
func (s *Service) SetProxySlot(uid, slotID string) (string, bool, error) {
	s.ensureLoaded()
	slotID = strings.TrimSpace(slotID)
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return "", false, nil
	}
	acct.ProxySlot = slotID
	acct.Auth.set("proxySlot", slotID)
	saved, err := s.SaveAuth(acct.Auth)
	if err != nil {
		return "", true, err
	}
	acct.Auth = saved
	s.applyProxySlotsLocked()
	return acct.Proxy, true, nil
}

// DropMissingBindings 清掉指向不存在代理槽的绑定。
func (s *Service) DropMissingBindings() {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	slots := map[string]bool{}
	for _, slot := range core.ProxySlots(s.AccountsDir) {
		slots[slot.ID] = true
	}
	changed := false
	for _, acct := range s.accounts {
		if acct.ProxySlot != "" && !slots[acct.ProxySlot] {
			acct.ProxySlot = ""
			acct.Auth.set("proxySlot", "")
			if saved, err := s.SaveAuth(acct.Auth); err == nil {
				acct.Auth = saved
			}
			changed = true
		}
	}
	if changed {
		s.applyProxySlotsLocked()
	}
}

// ---------------------------------------------------------------------------
// health / overview
// ---------------------------------------------------------------------------

// Health 返回 CodeArts 通道健康快照（5 秒缓存）。
func (s *Service) Health(force bool) map[string]any {
	cfg := LoadConfig(s.AccountsDir)
	now := s.now()
	s.healthMu.Lock()
	if !force && s.healthCache != nil && now.Sub(s.healthCached) < 5*time.Second {
		out := cloneMap(s.healthCache)
		s.healthMu.Unlock()
		return out
	}
	s.healthMu.Unlock()
	stats := s.Stats()
	value := map[string]any{
		"ok":         cfg.Enabled,
		"configured": cfg.Enabled,
		"accounts":   stats["total"],
		"healthy":    stats["healthy"],
		"base_url":   s.EP.SnapHost,
	}
	s.healthMu.Lock()
	s.healthCache = cloneMap(value)
	s.healthCached = now
	s.healthMu.Unlock()
	return value
}

// InvalidateOverview 清空 health 缓存。
func (s *Service) InvalidateOverview() {
	s.healthMu.Lock()
	s.healthCache = nil
	s.healthCached = time.Time{}
	s.healthMu.Unlock()
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Overview 返回面板总览：账号视图、统计、模型并集。
func (s *Service) Overview(force bool) map[string]any {
	cfg := LoadConfig(s.AccountsDir)
	accounts := s.Accounts()
	for _, acct := range accounts {
		if err := s.ensureToken(acct); err != nil {
			continue
		}
		_, _ = s.EnsureAccountInfo(acct, force, 8*time.Second)
	}
	stats := s.Stats()
	creditRemain, creditTotal, creditUsed := 0.0, 0.0, 0.0
	s.mu.Lock()
	for _, acct := range s.accounts {
		if acct.Info == nil {
			continue
		}
		credits, _ := acct.Info["credits"].(map[string]any)
		total, _ := credits["total"].(map[string]any)
		if total == nil {
			continue
		}
		creditRemain += asFloat(total["remain"])
		creditTotal += asFloat(total["amount"])
		creditUsed += asFloat(total["used"])
	}
	s.mu.Unlock()
	statsAny := map[string]any{
		"total":         stats["total"],
		"healthy":       stats["healthy"],
		"disabled":      stats["disabled"],
		"cooling":       stats["cooling"],
		"credits":       math.Round(creditRemain*100) / 100,
		"credits_total": math.Round(creditTotal*100) / 100,
		"credits_used":  math.Round(creditUsed*100) / 100,
	}
	seen := map[string]bool{}
	models := make([]map[string]any, 0, 16)
	s.mu.Lock()
	for _, acct := range s.accounts {
		if acct.Info != nil {
			if infos, ok := acct.Info["models"].([]any); ok && len(infos) > 0 {
				for _, raw := range infos {
					item, _ := raw.(map[string]any)
					if item == nil {
						continue
					}
					mid := str(item["id"])
					key := strings.ToLower(mid)
					if mid == "" || seen[key] {
						continue
					}
					seen[key] = true
					name := str(item["name"])
					if name == "" {
						name = mid
					}
					models = append(models, map[string]any{
						"id":          mid,
						"name":        name,
						"description": str(item["description"]),
					})
				}
				continue
			}
		}
		for _, item := range acct.Models {
			key := strings.ToLower(item.ID)
			if item.ID == "" || seen[key] {
				continue
			}
			seen[key] = true
			models = append(models, map[string]any{"id": item.ID})
		}
	}
	s.mu.Unlock()
	if len(models) == 0 {
		for _, mid := range SeedModels {
			models = append(models, map[string]any{"id": mid})
		}
	}
	return map[string]any{
		"service":  "codearts",
		"region":   "cn",
		"online":   cfg.Enabled,
		"base_url": s.EP.SnapHost,
		"stats":    statsAny,
		"accounts": s.List(),
		"models":   models,
		"schedule": map[string]any{"watch": map[string]any{"enabled": false}},
	}
}
