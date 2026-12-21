package codearts

import (
	"sort"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

// Candidates 返回 CodeArts 通道的纯内存候选快照（Phase 1）。
//
// 只读取已加载的账号内存状态与额度缓存（acct.Info），不触发额度刷新或任何
// HTTP 请求；ensureLoaded 仅在首次调用时做一次磁盘加载，之后走内存。
func (s *Service) Candidates(now time.Time) []core.AutoCandidate {
	s.ensureLoaded()

	type snapshot struct {
		uid            string
		hasToken       bool
		hasRefresh     bool
		disabled       bool
		coolUntil      float64
		inFlight       int
		maxConc        int
		lastUsed       float64
		weight         int
		models         []Model
		disabledModels []string
		info           map[string]any
		expiredNow     bool
	}
	s.mu.Lock()
	snaps := make([]snapshot, 0, len(s.accounts))
	for _, acct := range s.accounts {
		if acct == nil {
			continue
		}
		snaps = append(snaps, snapshot{
			uid:            acct.UID,
			hasToken:       strings.TrimSpace(acct.Auth.str("cloud_dragon_token")) != "",
			hasRefresh:     strings.TrimSpace(acct.Auth.str("refresh_token")) != "",
			disabled:       acct.Disabled,
			coolUntil:      acct.CoolUntil,
			inFlight:       acct.ActiveConcurrent,
			maxConc:        acct.MaxConcurrent,
			lastUsed:       acct.LastUsed,
			weight:         acct.EffectiveWeight(),
			models:         append([]Model(nil), acct.Models...),
			disabledModels: append([]string(nil), acct.DisabledModels...),
			info:           acct.Info,
			expiredNow:     acct.Expired(now),
		})
	}
	s.mu.Unlock()

	out := make([]core.AutoCandidate, 0, len(snaps))
	for _, snap := range snaps {
		maxConc := snap.maxConc
		if maxConc < 1 {
			maxConc = 1
		}
		acct := &Account{DisabledModels: snap.disabledModels}
		allowedModels := make([]Model, 0, len(snap.models))
		for _, m := range snap.models {
			if m.ID != "" && acct.IsModelDisabled(m.ID) {
				continue
			}
			allowedModels = append(allowedModels, m)
		}
		visionModels := codeartsVisionModelIDs(allowedModels)
		cand := core.AutoCandidate{
			Realm:          core.AutoRealmCodeArts,
			UID:            snap.uid,
			Enabled:        !snap.disabled,
			TokenValid:     (snap.hasToken && !snap.expiredNow) || snap.hasRefresh,
			Cooling:        snap.coolUntil > float64(now.Unix()),
			QuotaExhausted: codeartsQuotaExhausted(snap.info),
			ExpiringHint:   codeartsExpiringHint(snap.info),
			InFlight:       snap.inFlight,
			MaxConcurrent:  maxConc,
			LastUsed:       snap.lastUsed,
			Weight:         snap.weight,
			SupportsVision: len(visionModels) > 0,
			VisionModels:   visionModels,
			Models:         codeartsModelIDs(allowedModels),
		}
		out = append(out, cand)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}

// codeartsCreditsTotal 取出额度缓存中的 credits.total 段。
func codeartsCreditsTotal(info map[string]any) map[string]any {
	if info == nil {
		return nil
	}
	credits, ok := info["credits"].(map[string]any)
	if !ok || credits == nil {
		return nil
	}
	total, ok := credits["total"].(map[string]any)
	if !ok {
		return nil
	}
	return total
}

// codeartsExpiringHint 表示「有即将过期积分但没有精确到期日」。
func codeartsExpiringHint(info map[string]any) bool {
	total := codeartsCreditsTotal(info)
	if total == nil {
		return false
	}
	return asFloat(total["expiring"]) > 0
}

// codeartsQuotaExhausted 仅在能读到有效额度且余额耗尽时返回 true。
func codeartsQuotaExhausted(info map[string]any) bool {
	total := codeartsCreditsTotal(info)
	if total == nil {
		return false
	}
	if _, hasRemain := total["remain"]; !hasRemain {
		return false
	}
	return asFloat(total["remain"]) <= 0
}

// codeartsSupportsVision 判断账号目录内是否有支持图片输入的模型。
func codeartsSupportsVision(models []Model) bool {
	return len(codeartsVisionModelIDs(models)) > 0
}

// codeartsVisionModelIDs 提取支持图片输入的模型 ID 列表。
func codeartsVisionModelIDs(models []Model) []string {
	var ids []string
	for _, m := range models {
		if m.ID != "" && m.SupportsImages != nil && *m.SupportsImages {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// codeartsModelIDs 提取模型 ID 列表副本。
func codeartsModelIDs(models []Model) []string {
	if len(models) == 0 {
		return nil
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}
