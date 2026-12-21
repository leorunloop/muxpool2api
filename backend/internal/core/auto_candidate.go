package core

import (
	"math"
	"sort"
	"time"
)

// 全局自动池涉及的通道标识（§3.3）。cn / intl 复用 refresh.go 的同名常量。
const (
	AutoRealmCodeArts   = "codearts"
	AutoRealmQuWork     = "quwork"
	AutoRealmTrae       = "trae"
	AutoRealmDoubaoWork = "doubaowork"
)

// AutoCandidate 是全局自动池的统一候选快照（Phase 1，口径见
// docs/005-muxpool2api全局自动池与临期优先调度方案.md §3.3）。
//
// 它只承载「调度器需要看到的只读事实」：每个字段都必须在纯内存、无网络、
// 无磁盘写的前提下采集，供 Phase 2 的 autoRouter 做硬过滤与临期分桶。
type AutoCandidate struct {
	// Realm 是通道标识："cn" | "intl" | "codearts" | "quwork" | "trae"。
	Realm string
	// UID 是账号在该通道内的唯一标识。
	UID string
	// Enabled 表示通道与账号都处于启用状态（通道启用由上层在聚合时判断）。
	Enabled bool
	// TokenValid 表示当前凭据可用，或虽已过期但具备 refresh_token 可刷新。
	TokenValid bool
	// Cooling 表示账号处于冷却期（CooldownUntil > now）。
	Cooling bool
	// QuotaExhausted 表示本地额度快照明确显示已耗尽。
	QuotaExhausted bool
	// ExpiringDays 是最近到期且仍有余额的积分包剩余天数；nil 表示无精确到期日。
	ExpiringDays *int
	// ExpiringHint 表示「有即将过期积分但没有精确到期日」（如 CodeArts expiring > 0）。
	ExpiringHint bool
	// InFlight 是当前在途并发数。
	InFlight int
	// MaxConcurrent 是该通道单号最大并发数，保底 1。
	MaxConcurrent int
	// LastUsed 是最近一次调度时间戳（秒）；0 表示尚未记录。
	LastUsed float64
	// Weight 是账号手动调度权重（1..100，默认 1），仅在同桶同临期天数内按比例平滑分流。
	Weight int
	// SupportsVision 表示所属通道的缓存目录里存在支持视觉输入的模型。
	SupportsVision bool
	// VisionModels 是通道缓存目录里明确支持视觉输入的模型 ID 列表；
	// 为空时退回按通道级 SupportsVision 判断。
	VisionModels []string
	// Models 是通道当前缓存目录的模型 ID 列表（只读缓存，绝不触发网络请求）。
	Models []string
}

// SetAutoModelCatalog 注入 WorkBuddy 的模型目录只读快照函数（由 server 层在
// Phase 2 装配；Phase 1 未注入时 Models 保持 nil）。
//
// 之所以用回调而不是让 core 反向依赖 server：模型目录缓存在数据面，core
// 不能 import server，否则会形成循环依赖。
func (p *Pool) SetAutoModelCatalog(fn func(realm string) []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.autoModelCatalog = fn
}

// Candidates 返回 WorkBuddy（cn / intl）通道的纯内存候选快照。
//
// 仅读取账号池内存字段与已缓存的临期视图（SetExpiringCredit 的产物），
// 不写盘、不发网络请求；锁只覆盖字段读取，避免调度热路径被 IO 拖慢。
func (p *Pool) Candidates(now time.Time) []AutoCandidate {
	p.mu.RLock()
	catalog := p.autoModelCatalog
	out := make([]AutoCandidate, 0, len(p.accounts))
	for _, acc := range p.accounts {
		if acc == nil {
			continue
		}
		cand := AutoCandidate{
			Realm:          acc.Realm,
			UID:            acc.UID,
			Enabled:        acc.Enabled,
			TokenValid:     accountTokenValid(acc, now),
			Cooling:        acc.CooldownRemaining("", now) > 0,
			QuotaExhausted: creditsExhausted(acc.Credits),
			ExpiringHint:   false, // WorkBuddy 有精确 days_left，不需要 hint
			InFlight:       p.inFlight[acc.UID],
			MaxConcurrent:  4,
			LastUsed:       p.lastUsed[acc.UID],
			Weight:         normalizeWeightValue(acc.Weight),
			SupportsVision: true,
		}
		if days, ok := acc.SoonestExpiringDays(); ok && days >= 0 {
			d := int(math.Floor(days))
			cand.ExpiringDays = &d
		}
		out = append(out, cand)
	}
	p.mu.RUnlock()

	if catalog != nil {
		for i := range out {
			out[i].Models = catalog(out[i].Realm)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}

// accountTokenValid 判断凭据是否可用：静态 Key 永久有效；OAuth 令牌未过期或
// 存在 refresh_token（可由上层刷新）都视为有效。
func accountTokenValid(a *Account, now time.Time) bool {
	if a.AccessToken == "" {
		return false
	}
	if a.HasStaticKey() || a.ExpiresAt == 0 {
		return true
	}
	if a.ExpiresAt > now.Unix() {
		return true
	}
	return a.RefreshToken != ""
}

// creditsExhausted 从 WorkBuddy 的额度快照判断是否明确耗尽。只在能解析出
// 有效余额时返回 true，避免把「未知」误判成「耗尽」。
func creditsExhausted(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return false
	}
	if pkgs, ok := m["packages"].([]any); ok && len(pkgs) > 0 {
		total := 0.0
		known := false
		for _, raw := range pkgs {
			pkg, ok := raw.(map[string]any)
			if !ok || pkg == nil || truthyFlag(pkg["is_expired"]) {
				continue
			}
			if remain, ok := numberValue(pkg["remain"]); ok {
				total += remain
				known = true
			}
		}
		return known && total <= 0
	}
	if remain, ok := numberValue(m["remain"]); ok {
		return remain <= 0
	}
	return false
}

// numberValue 把 JSON 解码后的任意数值收敛为 float64。
func numberValue(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	default:
		return 0, false
	}
}

// truthyFlag 判断 JSON 布尔标记；仅严格 true 生效。
func truthyFlag(v any) bool {
	b, ok := v.(bool)
	return ok && b
}
