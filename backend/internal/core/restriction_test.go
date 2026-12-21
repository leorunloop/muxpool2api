package core

import (
	"testing"
	"time"
)

func newTestGovernor(now time.Time) (*Governor, func(time.Duration)) {
	clock := now
	gov := NewGovernor()
	gov.SetClock(func() time.Time { return clock })
	return gov, func(d time.Duration) { clock = clock.Add(d) }
}

func TestClassifyStatus(t *testing.T) {
	cases := []struct {
		status int
		code   int
		want   FailureClass
	}{
		{403, 0, FailureRestricted},
		{200, 11140, FailureRestricted},
		{429, 0, FailureRateLimited},
		{401, 0, FailureAuth},
		{500, 0, FailureTransient},
		{502, 0, FailureTransient},
		{0, 0, FailureTransient},
		{400, 0, FailureRejected},
		{404, 0, FailureRejected},
	}
	for _, tc := range cases {
		if got := ClassifyStatus(tc.status, tc.code); got != tc.want {
			t.Fatalf("status=%d code=%d 期望 %v，实际 %v", tc.status, tc.code, tc.want, got)
		}
	}
}

func TestRestrictedSignalHoldsWholePoolAndNeverRetries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   int
	}{
		{"403", 403, 0},
		{"业务码 11140", 200, 11140},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1_700_000_000, 0)
			gov, _ := newTestGovernor(now)
			acc := testAccount("uid-a", "intl")

			decision := gov.OnUpstreamStatus(acc, "gpt-4o", tc.status, tc.code)
			if decision.Retry {
				t.Fatal("风控信号绝不允许换号重试（防连坐封号）")
			}
			if !decision.Hold {
				t.Fatal("风控信号必须触发全池静默")
			}
			if !gov.RestrictionHeld() {
				t.Fatal("全池应处于静默期")
			}
			if acc.RestrictedUntil != now.Add(RestrictedAccountCooldown).Unix() {
				t.Fatalf("restrictedUntil 应为 now+%s，实际 %d", RestrictedAccountCooldown, acc.RestrictedUntil)
			}
			if acc.Ready("gpt-4o", now) {
				t.Fatal("被风控账号不应 ready")
			}
			if remaining := gov.RestrictionHoldRemaining(); remaining != DefaultRestrictionHold {
				t.Fatalf("静默剩余时长应为 %s，实际 %s", DefaultRestrictionHold, remaining)
			}
		})
	}
}

func TestRateLimitGivesCooldownAndAllowsRetry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, advance := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")
	acc.SetVerified(true)

	decision := gov.OnUpstreamStatus(acc, "gpt-4o", 429, 0)
	if !decision.Retry {
		t.Fatal("软限流应允许换号重试")
	}
	if decision.Cooldown != SoftRateBase {
		t.Fatalf("首次软限流冷却应为 %s，实际 %s", SoftRateBase, decision.Cooldown)
	}
	if acc.CooldownRemaining("gpt-4o", now) <= 0 {
		t.Fatal("账号应进入冷却")
	}

	advance(SoftRateBase + time.Second)
	second := gov.OnUpstreamStatus(acc, "gpt-4o", 429, 0)
	if second.Cooldown != 2*SoftRateBase {
		t.Fatalf("第二次软限流应指数退避到 %s，实际 %s", 2*SoftRateBase, second.Cooldown)
	}
}

func TestRateLimitUnauthenticatedUsesShortBase(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl") // verified=false
	decision := gov.OnUpstreamStatus(acc, "gpt-4o", 429, 0)
	if decision.Cooldown != SoftRateUnverifiedBase {
		t.Fatalf("未验证账号应使用短退避 %s，实际 %s", SoftRateUnverifiedBase, decision.Cooldown)
	}
}

func TestAuthFailureAllowsRefreshRetry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")
	decision := gov.OnUpstreamStatus(acc, "gpt-4o", 401, 0)
	if !decision.Retry || decision.Hold {
		t.Fatalf("401 应允许刷新后重试且不触发静默: %+v", decision)
	}
	if decision.Cooldown != 0 {
		t.Fatalf("401 不应冷却账号: %s", decision.Cooldown)
	}
}

func TestRejectedStatusDoesNotRetry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")
	decision := gov.OnUpstreamStatus(acc, "gpt-4o", 400, 0)
	if decision.Retry {
		t.Fatal("确定性 4xx 拒绝不应换号重试")
	}
	if decision.Hold {
		t.Fatal("普通 4xx 不应触发全池静默")
	}
}

func TestConsecutiveFailuresBreaker(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")

	var last Decision
	for i := 1; i <= BreakerThreshold; i++ {
		last = gov.OnUpstreamStatus(acc, "gpt-4o", 500, 0)
		if i < BreakerThreshold && last.Breaker {
			t.Fatalf("第 %d 次失败不应熔断", i)
		}
	}
	if !last.Breaker {
		t.Fatalf("连续 %d 次失败应触发熔断", BreakerThreshold)
	}
	if last.Cooldown != BreakerBase {
		t.Fatalf("首次熔断时长应为 %s，实际 %s", BreakerBase, last.Cooldown)
	}
	if gov.Allow(acc, "gpt-4o") {
		t.Fatal("熔断期内不应允许请求")
	}
}

func TestDegradeAfterManyFailures(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")

	var last Decision
	for i := 1; i <= DegradeThreshold; i++ {
		last = gov.OnUpstreamStatus(acc, "gpt-4o", 500, 0)
	}
	if !last.Degraded {
		t.Fatalf("窗口内 %d 次失败应触发降级", DegradeThreshold)
	}
	if last.Cooldown < DegradeBase {
		t.Fatalf("降级冷却不应短于 %s，实际 %s", DegradeBase, last.Cooldown)
	}
	if gov.Allow(acc, "gpt-4o") {
		t.Fatal("降级期内不应允许请求")
	}
}

func TestSuccessResetsCounters(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")

	gov.OnUpstreamStatus(acc, "gpt-4o", 500, 0)
	gov.OnUpstreamStatus(acc, "gpt-4o", 500, 0)
	gov.OnSuccess(acc, "gpt-4o")
	// 失败计数清零后，再失败两次不应熔断。
	gov.OnUpstreamStatus(acc, "gpt-4o", 500, 0)
	third := gov.OnUpstreamStatus(acc, "gpt-4o", 500, 0)
	if third.Breaker {
		t.Fatal("成功之后计数应清零，两次失败不该熔断")
	}
}

func TestResetRestriction(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	acc := testAccount("uid-a", "intl")
	gov.OnUpstreamStatus(acc, "gpt-4o", 403, 0)
	if !gov.RestrictionHeld() {
		t.Fatal("应处于静默期")
	}
	gov.ResetRestriction()
	if gov.RestrictionHeld() {
		t.Fatal("重置后不应再静默")
	}
	if gov.RestrictionHoldRemaining() != 0 {
		t.Fatal("重置后剩余时长应为 0")
	}
	if !gov.Allow(acc, "gpt-4o") {
		t.Fatal("重置后应允许请求")
	}
}

func TestGovernorHoldDurationOverride(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gov, _ := newTestGovernor(now)
	gov.SetRestrictionHold(30 * time.Second)
	gov.SetFailWindow(5 * time.Minute)
	acc := testAccount("uid-a", "intl")
	gov.OnUpstreamStatus(acc, "gpt-4o", 403, 0)
	if got := gov.RestrictionHoldRemaining(); got != 30*time.Second {
		t.Fatalf("静默时长应被覆盖为 30s，实际 %s", got)
	}
}
