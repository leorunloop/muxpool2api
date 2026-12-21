package quwork

import (
	"sort"
	"time"

	"muxpool2api/backend/internal/core"
)

// Candidates 返回 QuWork 通道的纯内存候选快照（Phase 1）。
//
// 只读已加载的账号状态与模型目录缓存；ensureLoaded 仅在首次调用时做一次
// 磁盘加载，绝不触发额度刷新或模型远端拉取。
func (s *Service) Candidates(now time.Time) []core.AutoCandidate {
	s.ensureLoaded()
	nowSec := float64(now.Unix())

	s.mu.Lock()
	type snapshot struct {
		uid            string
		access         string
		expiresAt      float64
		disabled       bool
		coolUntil      float64
		inFlight       int
		weight         int
		credits        map[string]any
		disabledModels []string
	}
	snaps := make([]snapshot, 0, len(s.accounts))
	for _, acct := range s.accounts {
		if acct == nil {
			continue
		}
		snaps = append(snaps, snapshot{
			uid:            acct.UID,
			access:         acct.AccessToken,
			expiresAt:      acct.ExpiresAt,
			disabled:       acct.Disabled,
			coolUntil:      acct.CoolUntil,
			inFlight:       acct.ActiveConcurrent,
			weight:         acct.effectiveWeight(),
			credits:        acct.Credits,
			disabledModels: append([]string(nil), acct.DisabledModels...),
		})
	}
	maxConcurrent := s.maxConcurrent
	s.mu.Unlock()
	if maxConcurrent < 1 {
		maxConcurrent = 2
	}

	models, visionModels := s.cachedModelIDs()

	out := make([]core.AutoCandidate, 0, len(snaps))
	for _, snap := range snaps {
		acct := &Account{
			UID:            snap.uid,
			AccessToken:    snap.access,
			ExpiresAt:      snap.expiresAt,
			Disabled:       snap.disabled,
			CoolUntil:      snap.coolUntil,
			Credits:        snap.credits,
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
			Realm:          core.AutoRealmQuWork,
			UID:            snap.uid,
			Enabled:        !snap.disabled,
			TokenValid:     snap.access != "" && !acct.tokenExpired(nowSec),
			Cooling:        acct.cooling(nowSec),
			QuotaExhausted: quworkQuotaExhausted(acct),
			ExpiringDays:   nil,   // QuWork 无积分到期日
			ExpiringHint:   false, // 无临期提示
			InFlight:       snap.inFlight,
			MaxConcurrent:  maxConcurrent,
			LastUsed:       0, // LRUSeq 是轮转序号而非时间戳
			Weight:         snap.weight,
			SupportsVision: len(acctVision) > 0,
			VisionModels:   acctVision,
			Models:         acctModels,
		}
		out = append(out, cand)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}

// quworkQuotaExhausted 仅在能读到明确余额且 <= 0 时判定耗尽。
func quworkQuotaExhausted(acct *Account) bool {
	remain, ok := acct.balanceRemain()
	return ok && remain <= 0
}

// cachedModelIDs 读取模型目录缓存（空则用内置 seed），返回全部模型 ID 与支持视觉的模型 ID。
// 全程只读内存，不会调用 ModelEntries 触发远端刷新。
func (s *Service) cachedModelIDs() ([]string, []string) {
	s.modelsMu.Lock()
	entries := s.modelsEntries
	s.modelsMu.Unlock()

	if len(entries) == 0 {
		return append([]string(nil), SeedModels...), append([]string(nil), SeedModels...)
	}
	ids := make([]string, 0, len(entries))
	var visionIDs []string
	for _, entry := range entries {
		id := str(entry["id"])
		if id == "" {
			id = str(entry["model"])
		}
		if id == "" {
			continue
		}
		ids = append(ids, id)
		if b, ok := entry["supports_vision"].(bool); ok && b {
			visionIDs = append(visionIDs, id)
		}
	}
	return ids, visionIDs
}
