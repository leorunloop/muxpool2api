package trae

import (
	"math"
	"sort"
	"time"

	"muxpool2api/backend/internal/core"
)

// Candidates 返回 Trae 通道的纯内存候选快照（Phase 1）。
//
// 只读账号池内存状态与模型目录缓存，不触发任何网络请求或磁盘写；模型目录
// 尚未缓存时退回内置 seed 清单（同样是纯内存数据）。
func (m *Manager) Candidates(now time.Time) []core.AutoCandidate {
	models, visionModels := m.cachedModels()

	p := m.pool
	if p == nil {
		return nil
	}
	type snapshot struct {
		uid            string
		enabled        bool
		accessToken    string
		refreshToken   string
		expiresAt      int64
		cooldownUntil  float64
		inFlight       int
		lastUsed       float64
		weight         int
		quotaRemain    *float64
		quotaLimit     *float64
		quotaExpireAt  int64
		disabledModels []string
	}
	p.mu.Lock()
	snaps := make([]snapshot, 0, len(p.accounts))
	for _, acct := range p.accounts {
		if acct == nil {
			continue
		}
		var remainCopy, limitCopy *float64
		if acct.QuotaRemain != nil {
			v := *acct.QuotaRemain
			remainCopy = &v
		}
		if acct.QuotaLimit != nil {
			v := *acct.QuotaLimit
			limitCopy = &v
		}
		snaps = append(snaps, snapshot{
			uid:            acct.UID,
			enabled:        acct.Enabled,
			accessToken:    acct.AccessToken,
			refreshToken:   acct.RefreshToken,
			expiresAt:      acct.ExpiresAt,
			cooldownUntil:  acct.CooldownUntil,
			inFlight:       acct.InFlight,
			lastUsed:       acct.LastUsed,
			weight:         acct.effectiveWeight(),
			quotaRemain:    remainCopy,
			quotaLimit:     limitCopy,
			quotaExpireAt:  acct.QuotaExpireAt,
			disabledModels: append([]string(nil), acct.DisabledModels...),
		})
	}
	maxConcurrent := p.maxConcurrent
	p.mu.Unlock()
	if maxConcurrent < 1 {
		maxConcurrent = 2
	}

	out := make([]core.AutoCandidate, 0, len(snaps))
	for _, snap := range snaps {
		acct := &Account{
			UID:            snap.uid,
			Enabled:        snap.enabled,
			AccessToken:    snap.accessToken,
			RefreshToken:   snap.refreshToken,
			ExpiresAt:      snap.expiresAt,
			CooldownUntil:  snap.cooldownUntil,
			InFlight:       snap.inFlight,
			LastUsed:       snap.lastUsed,
			QuotaRemain:    snap.quotaRemain,
			QuotaLimit:     snap.quotaLimit,
			QuotaExpireAt:  snap.quotaExpireAt,
			DisabledModels: snap.disabledModels,
		}
		acctModels := make([]string, 0, len(models))
		for _, id := range models {
			if !acct.isModelDisabled(id) {
				acctModels = append(acctModels, id)
			}
		}
		acctVision := make([]string, 0, len(visionModels))
		for _, id := range visionModels {
			if !acct.isModelDisabled(id) {
				acctVision = append(acctVision, id)
			}
		}
		cand := core.AutoCandidate{
			Realm:          core.AutoRealmTrae,
			UID:            acct.UID,
			Enabled:        acct.Enabled,
			TokenValid:     traeTokenValid(acct, now),
			Cooling:        acct.CooldownUntil > float64(now.Unix()),
			QuotaExhausted: traeQuotaExhausted(acct),
			ExpiringHint:   false, // Trae 有精确的 quota_expire_at
			InFlight:       acct.InFlight,
			MaxConcurrent:  maxConcurrent,
			LastUsed:       acct.LastUsed,
			Weight:         snap.weight,
			SupportsVision: len(acctVision) > 0,
			VisionModels:   acctVision,
			Models:         acctModels,
		}
		if days, ok := traeExpiringDays(acct, now); ok {
			cand.ExpiringDays = &days
		}
		out = append(out, cand)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}

// cachedModels 读取模型目录缓存（无缓存时用内置 seed），返回全部模型 ID 列表与
// 支持视觉输入的模型 ID 列表。全程只读内存，不会触发 Models() 的远端刷新。
func (m *Manager) cachedModels() ([]string, []string) {
	m.mu.Lock()
	var entries []map[string]any
	if m.modelsCache != nil && len(m.modelsCache.data) > 0 {
		entries = m.modelsCache.data
	}
	m.mu.Unlock()
	if len(entries) == 0 {
		entries = seedEntries()
	}
	ids := make([]string, 0, len(entries))
	var visionIDs []string
	for _, entry := range entries {
		id := modelEntryID(entry)
		if id == "" {
			continue
		}
		ids = append(ids, id)
		if traeEntrySupportsVision(entry, id) {
			visionIDs = append(visionIDs, id)
		}
	}
	return ids, visionIDs
}

// traeTokenValid 判断凭据可用：未过期，或存在 refresh_token 可刷新。
func traeTokenValid(a *Account, now time.Time) bool {
	if a.AccessToken == "" {
		return false
	}
	if a.ExpiresAt == 0 || float64(now.Unix()) < float64(a.ExpiresAt) {
		return true
	}
	return a.RefreshToken != ""
}

// traeQuotaExhausted 与 statusLabel 的 exhausted 判定保持一致。
func traeQuotaExhausted(a *Account) bool {
	if a.QuotaRemain == nil {
		return false
	}
	if a.QuotaLimit != nil && *a.QuotaLimit > 0 {
		return *a.QuotaRemain <= 0
	}
	return *a.QuotaRemain <= 0
}

// traeExpiringDays 按 ceil((quota_expire_at - now)/86400) 计算剩余天数。
//
// 边界：QuotaExpireAt <= 0 表示无精确到期日，返回 false（nil）；已到期
// （delta <= 0）但账号仍有额度时按 0 天处理，让调度器把它归入最紧急桶。
func traeExpiringDays(a *Account, now time.Time) (int, bool) {
	if a.QuotaExpireAt <= 0 {
		return 0, false
	}
	delta := a.QuotaExpireAt - now.Unix()
	if delta <= 0 {
		return 0, true
	}
	return int(math.Ceil(float64(delta) / 86400)), true
}
