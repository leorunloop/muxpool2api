package usage

import (
	"strings"

	"muxpool2api/backend/internal/core"
)

// 虚拟分组名对齐 现有实现 顶部常量。
const (
	CreditGroupExpiring1D     = "__expiring_1d__"     //nolint:gosec // G101: 虚拟分组名字符串，不是凭据
	CreditGroupExpiring3D     = "__expiring_3d__"     //nolint:gosec // G101: 虚拟分组名字符串，不是凭据
	CreditGroupExpiring5D     = "__expiring_5d__"     //nolint:gosec // G101: 虚拟分组名字符串，不是凭据
	CreditGroupExpiring       = "__expiring__"        //nolint:gosec // G101: 虚拟分组名字符串，不是凭据
	CreditGroupNonExpiring    = "__non_expiring__"    //nolint:gosec // G101: 虚拟分组名字符串，不是凭据
	CreditGroupCreditsUnknown = "__credits_unknown__" //nolint:gosec // G101: 虚拟分组名字符串，不是凭据
)

var creditGroupWindows = map[string]float64{
	CreditGroupExpiring1D: 1.0,
	CreditGroupExpiring3D: 3.0,
	CreditGroupExpiring5D: 5.0,
	CreditGroupExpiring:   7.0,
}

// CreditAccountExpiringDays 返回最早到期且仍有余额的积分包剩余天数。
//
// 主要复用 CreditsExpiringDays；当账号没有 packages 时，按 Python
// account_expiring_days 回退读取 credits.earliest_expiring（days_left >= 0 且
// remain 缺失或 > 0）。
func CreditAccountExpiringDays(acc *core.Account) (float64, bool) {
	if acc == nil {
		return 0, false
	}
	credits := CreditsMap(acc.Credits)
	if credits == nil {
		return 0, false
	}
	if days, ok := CreditsExpiringDays(credits); ok {
		return days, true
	}
	if len(creditSlice(credits["packages"])) > 0 {
		return 0, false
	}
	earliest := CreditsMap(credits["earliest_expiring"])
	if earliest == nil {
		return 0, false
	}
	days, ok := creditNumber(earliest["days_left"])
	if !ok || days < 0 {
		return 0, false
	}
	remainRaw, hasRemain := earliest["remain"]
	if hasRemain && remainRaw != nil {
		remain, ok := creditNumber(remainRaw)
		if !ok || remain <= 0 {
			return 0, false
		}
	}
	return days, true
}

// CreditAccountMatchesGroup 按 Python account_matches_group 判断账号是否属于
// 某个虚拟到期分组或手工分组。
func CreditAccountMatchesGroup(acc *core.Account, group string) bool {
	g := strings.TrimSpace(group)
	if acc == nil || g == "" {
		return false
	}
	if g == CreditGroupCreditsUnknown {
		return CreditsMap(acc.Credits) == nil
	}
	if window, ok := creditGroupWindows[g]; ok {
		days, found := CreditAccountExpiringDays(acc)
		return found && days >= 0 && days <= window
	}
	if g == CreditGroupNonExpiring {
		if CreditsMap(acc.Credits) == nil {
			return false
		}
		days, found := CreditAccountExpiringDays(acc)
		return !found || days > 7.0
	}
	return strings.TrimSpace(acc.Group) == g
}
