package core

import (
	"math"
	"strings"
	"time"
)

// DefaultExpiringWindowDays 是未开启全局临期分层时，固定临期窗口的默认天数。
const DefaultExpiringWindowDays = 7

// SetExpiringCredit 记录积分包的临期视图，由 M3 的 credits 解析在有新样本时
// 调用。windowDays 为 0 表示不启用固定窗口临期优先；soonestDays 为最近到期积分包的
// 剩余天数；remain 为该包里尚未消耗的积分。
//
// 这三项只影响调度，绝不落盘：它们是上游报价的快照，不是凭证的一部分。
func (a *Account) SetExpiringCredit(windowDays int, soonestDays, remain float64) {
	a.expiringWindowDays = windowDays
	a.soonestExpiringDays = soonestDays
	a.soonestExpiringKnown = true
	a.soonestExpiringRemain = remain
	a.soonestRemainKnown = true
}

// ClearExpiringCredit 清除临期视图，让账号回到普通轮询。
func (a *Account) ClearExpiringCredit() {
	a.expiringWindowDays = 0
	a.soonestExpiringKnown = false
	a.soonestRemainKnown = false
}

// HydrateExpiringFromCredits 从持久化的 Credits 快照回填内存临期视图，
// 确保服务重启后无需等待新一轮额度刷新即可正确参与临期调度与全局自动分桶。
func (a *Account) HydrateExpiringFromCredits(now time.Time) {
	if a == nil {
		return
	}
	credits, ok := a.Credits.(map[string]any)
	if !ok || credits == nil {
		return
	}
	pkgs, ok := credits["packages"].([]any)
	if !ok || len(pkgs) == 0 {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	bestDays := math.Inf(1)
	bestRemain := 0.0
	found := false
	for _, raw := range pkgs {
		pkg, ok := raw.(map[string]any)
		if !ok || pkg == nil {
			continue
		}
		if truthyFlag(pkg["no_expiry"]) || truthyFlag(pkg["is_expired"]) {
			continue
		}
		if code, _ := pkg["package_code"].(string); code == "enterprise" {
			continue
		}
		remain, okRemain := numberValue(pkg["remain"])
		if !okRemain || remain <= 0 {
			continue
		}
		days, okDays := packageDaysLeft(pkg, now)
		if !okDays || days < 0 {
			continue
		}
		if days < bestDays {
			bestDays = days
			bestRemain = remain
			found = true
		}
	}
	if !found {
		a.ClearExpiringCredit()
		return
	}
	window := a.expiringWindowDays
	if window <= 0 {
		window = DefaultExpiringWindowDays
	}
	a.SetExpiringCredit(window, bestDays, bestRemain)
}

// packageDaysLeft 优先用持久化的 expire_time / cycle_end_time 现场计算剩余天数，
// 解析失败时回退到快照里的 days_left，避免隔夜重启后天数陈旧。
func packageDaysLeft(pkg map[string]any, now time.Time) (float64, bool) {
	for _, key := range []string{"expire_time", "cycle_end_time"} {
		raw, _ := pkg[key].(string)
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		clean := strings.Replace(raw, "T", " ", 1)
		if len(clean) > 19 {
			clean = clean[:19]
		}
		loc := now.Location()
		if loc == nil {
			loc = time.Local
		}
		if end, err := time.ParseInLocation("2006-01-02 15:04:05", clean, loc); err == nil {
			return end.Sub(now).Seconds() / 86400.0, true
		}
	}
	return numberValue(pkg["days_left"])
}

// ExpiringWindowDays 返回临期窗口天数（0 表示未启用）。
func (a *Account) ExpiringWindowDays() int { return a.expiringWindowDays }

// SoonestExpiringDays 返回最近到期积分包的剩余天数；第二个返回值为 false 表示
// 未知（未知从不参与偏好，避免凭猜测把账号推到队首）。
func (a *Account) SoonestExpiringDays() (float64, bool) {
	return a.soonestExpiringDays, a.soonestExpiringKnown
}

// SoonestExpiringRemain 返回最近到期积分包里未消耗的积分。
func (a *Account) SoonestExpiringRemain() (float64, bool) {
	return a.soonestExpiringRemain, a.soonestRemainKnown
}

// InExpiringWindow 判断该账号是否该插队：窗口内的积分即将过期，先花掉它们。
func (a *Account) InExpiringWindow() bool {
	if a.expiringWindowDays <= 0 {
		return false
	}
	days, ok := a.SoonestExpiringDays()
	if !ok || days < 0 {
		return false
	}
	return days < float64(a.expiringWindowDays)
}
