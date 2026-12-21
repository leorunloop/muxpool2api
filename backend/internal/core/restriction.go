package core

import (
	"math"
	"sync"
	"time"
)

// 失败治理阈值，按当前规范 constants 保持同名同值。
const (
	// SoftRateBase 是首次软限流（429）的冷却时长。
	SoftRateBase = 600 * time.Second
	// SoftRateMax 是软限流冷却的上限。
	SoftRateMax = 7200 * time.Second
	// SoftRateUnverifiedBase 是未验证账号首次软限流的冷却时长。
	SoftRateUnverifiedBase = 60 * time.Second
	// SoftRateUnverifiedMax 是未验证账号软限流冷却的上限。
	SoftRateUnverifiedMax = 600 * time.Second
	// BreakerThreshold 是触发熔断的连续失败次数。
	BreakerThreshold = 3
	// BreakerBase 是首次熔断的时长。
	BreakerBase = 1800 * time.Second
	// BreakerMax 是熔断时长的上限。
	BreakerMax = 21600 * time.Second
	// DegradeThreshold 是触发降级的窗口内失败次数。
	DegradeThreshold = 5
	// DegradeBase 是首次降级的时长。
	DegradeBase = 600 * time.Second
	// DegradeMax 是降级时长的上限。
	DegradeMax = 7200 * time.Second
	// DefaultFailWindow 是失败计数窗口（可由 MUXPOOL2API_FAIL_WINDOW 覆盖）。
	DefaultFailWindow = 600 * time.Second
	// RestrictedAccountCooldown 是被风控账号的冷却时长（7200 秒）。
	RestrictedAccountCooldown = 7200 * time.Second
	// DefaultRestrictionHold 是风控熔断的全池静默时长（可由 MUXPOOL2API_RESTRICTION_HOLD_SECONDS 覆盖）。
	DefaultRestrictionHold = 600 * time.Second
)

// FailureClass 是上游失败的性质分类：它决定「能不能换号重试」。
type FailureClass int

const (
	// FailureTransient 是网络错误或 5xx：可以换号重试。
	FailureTransient FailureClass = iota
	// FailureRateLimited 是 429 软限流：可以换号重试，本账号按软限流退避。
	FailureRateLimited
	// FailureAuth 是 401 凭证失效：刷新后重试。
	FailureAuth
	// FailureRestricted 是 403 或业务码 11140 的风控信号：绝不换号。
	FailureRestricted
	// FailureRejected 是其余确定性拒绝（4xx 业务错误）：不换号、不重试。
	FailureRejected
)

// Decision 是一次失败治理的结论。
type Decision struct {
	// Retry 表示是否允许换号（或刷新后）重试。
	Retry bool
	// Cooldown 是该账号本次需要冷却的时长（0 表示不冷却）。
	Cooldown time.Duration
	// Breaker 表示本次触发了熔断。
	Breaker bool
	// Degraded 表示本次触发了降级。
	Degraded bool
	// Hold 表示本次触发了全池风控静默。
	Hold bool
	// Reason 是给人看的结论说明。
	Reason string
}

// accountState 是单个账号的内存治理状态。
type accountState struct {
	failures      []time.Time
	softLevel     int
	restricted    bool
	degradedUntil time.Time
	breakUntil    time.Time
}

// Governor 负责失败计数、软限流退避、熔断、降级与风控全池静默。
//
// 一条红线写在这里：上游 403 或业务码 11140 意味着账号被风控盯上了，此时
// **绝不能换号重试**——换号会把同一 IP/设备画像的其它账号拖下水，连坐封号。
// Governor 因此返回 Retry=false 并置位全池 hold。
type Governor struct {
	mu           sync.Mutex
	now          func() time.Time
	failWindow   time.Duration
	holdDuration time.Duration
	holdUntil    time.Time
	states       map[string]*accountState
}

// NewGovernor 构造治理器。
func NewGovernor() *Governor {
	return &Governor{
		now:          time.Now,
		failWindow:   DefaultFailWindow,
		holdDuration: DefaultRestrictionHold,
		states:       make(map[string]*accountState),
	}
}

// SetClock 注入时钟。
func (g *Governor) SetClock(now func() time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = now
}

// SetFailWindow 覆盖失败计数窗口（MUXPOOL2API_FAIL_WINDOW）。
func (g *Governor) SetFailWindow(window time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if window > 0 {
		g.failWindow = window
	}
}

// SetRestrictionHold 覆盖风控静默时长（MUXPOOL2API_RESTRICTION_HOLD_SECONDS）。
func (g *Governor) SetRestrictionHold(hold time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if hold > 0 {
		g.holdDuration = hold
	}
}

// RestrictionHeld 表示全池是否正处于风控静默期。
func (g *Governor) RestrictionHeld() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.heldLocked()
}

// RestrictionHoldRemaining 返回风控静默的剩余时长。
func (g *Governor) RestrictionHoldRemaining() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.heldLocked() {
		return 0
	}
	return g.holdUntil.Sub(g.now())
}

// ResetRestriction 清除全池静默（对应 POST /settings/restriction/reset 的一部分）。
func (g *Governor) ResetRestriction() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holdUntil = time.Time{}
	for _, state := range g.states {
		state.restricted = false
		state.failures = nil
		state.softLevel = 0
	}
}

// Allow 判断账号此刻是否允许发请求（熔断/降级未到期的账号直接跳过）。
func (g *Governor) Allow(acc *Account, model string) bool {
	if acc == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	state := g.states[acc.UID]
	if state == nil {
		return true
	}
	if now.Before(state.breakUntil) {
		return false
	}
	if !state.degradedUntil.IsZero() && now.Before(state.degradedUntil) {
		return false
	}
	_ = model
	return true
}

// OnSuccess 清空该账号的连续失败计数（窗口内历史失败不再重复惩罚）。
func (g *Governor) OnSuccess(acc *Account, model string) {
	if acc == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.states[acc.UID]
	if state == nil {
		return
	}
	state.failures = nil
	state.softLevel = 0
	state.restricted = false
	_ = model
}

// OnUpstreamStatus 根据上游 HTTP 状态与业务码给出治理结论。
func (g *Governor) OnUpstreamStatus(acc *Account, model string, status int, businessCode int) Decision {
	class := ClassifyStatus(status, businessCode)
	return g.OnFailure(acc, model, class)
}

// OnFailure 记录一次失败并给出是否允许重试的结论。
func (g *Governor) OnFailure(acc *Account, model string, class FailureClass) Decision {
	if acc == nil {
		return Decision{Retry: false, Reason: "账号为空"}
	}
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.states[acc.UID]
	if state == nil {
		state = &accountState{}
		g.states[acc.UID] = state
	}
	state.failures = append(state.failures, now)
	state.failures = pruneOlder(state.failures, now.Add(-g.failWindow))

	switch class {
	case FailureRestricted:
		// 风控红线：先封本账号，再全池静默，绝不换号。
		acc.SetRestricted(now.Add(RestrictedAccountCooldown))
		state.restricted = true
		g.holdUntil = now.Add(g.holdDuration)
		return Decision{Hold: true, Reason: "上游风控（403/11140）：账号已标记 restrictedUntil，全池静默，禁止换号重试"}
	case FailureRejected:
		return Decision{Reason: "上游确定性拒绝：不换号、不重试"}
	case FailureAuth:
		return Decision{Retry: true, Reason: "凭证失效：刷新令牌后重试同一账号"}
	case FailureRateLimited:
		state.softLevel++
		base := SoftRateBase
		limit := SoftRateMax
		if !acc.Verified() {
			base = SoftRateUnverifiedBase
			limit = SoftRateUnverifiedMax
		}
		cooldown := expBackoff(base, limit, state.softLevel)
		acc.SetCooldown(model, now.Add(cooldown))
		return Decision{Retry: true, Cooldown: cooldown, Reason: "上游软限流：本账号冷却后换号重试"}
	case FailureTransient:
		fallthrough
	default:
		consecutive := len(state.failures)
		if consecutive >= DegradeThreshold {
			duration := expBackoff(DegradeBase, DegradeMax, consecutive-DegradeThreshold+1)
			state.degradedUntil = now.Add(duration)
			acc.SetCooldown(model, now.Add(duration))
			return Decision{
				Retry:    true,
				Cooldown: duration,
				Degraded: true,
				Reason:   "窗口内失败过多：账号降级冷却后换号重试",
			}
		}
		if consecutive >= BreakerThreshold {
			duration := expBackoff(BreakerBase, BreakerMax, consecutive-BreakerThreshold+1)
			state.breakUntil = now.Add(duration)
			acc.SetCooldown(model, now.Add(duration))
			return Decision{
				Retry:    true,
				Cooldown: duration,
				Breaker:  true,
				Reason:   "连续失败达到熔断阈值：账号退出调度一段时间",
			}
		}
		cooldown := expBackoff(SoftRateBase, SoftRateMax, consecutive)
		return Decision{Retry: true, Cooldown: cooldown, Reason: "上游暂时不可用：换号重试"}
	}
}

// ClassifyStatus 把 (HTTP 状态码, 业务码) 映射成失败分类。
func ClassifyStatus(status int, businessCode int) FailureClass {
	switch {
	case businessCode == 11140:
		return FailureRestricted
	case status == 403:
		return FailureRestricted
	case status == 429:
		return FailureRateLimited
	case status == 401:
		return FailureAuth
	case status >= 500:
		return FailureTransient
	case status == 0:
		return FailureTransient
	case status >= 400:
		return FailureRejected
	default:
		return FailureTransient
	}
}

// heldLocked 在持锁状态下判断静默期是否生效。
func (g *Governor) heldLocked() bool {
	return !g.holdUntil.IsZero() && g.now().Before(g.holdUntil)
}

// expBackoff 返回 base * 2^(n-1)，并夹到 max。
func expBackoff(base, max time.Duration, n int) time.Duration {
	if n <= 1 {
		return base
	}
	factor := math.Pow(2, float64(n-1))
	duration := time.Duration(float64(base) * factor)
	if duration > max {
		return max
	}
	return duration
}

// pruneOlder 丢弃早于 cutoff 的时间戳。
func pruneOlder(stamps []time.Time, cutoff time.Time) []time.Time {
	kept := stamps[:0]
	for _, stamp := range stamps {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	return kept
}
