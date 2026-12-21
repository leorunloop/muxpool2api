package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// 上游计费端点（对齐 现有实现 顶部常量）。
const (
	creditResourcePath           = "/v2/billing/meter/get-user-resource"            //nolint:gosec // G101: 固定 API 路径，不是凭据
	creditResourceSummaryPath    = "/billing/meter/get-user-resource-summary"       //nolint:gosec // G101: 固定 API 路径，不是凭据
	creditFreePackagesPath       = "/billing/meter/get-user-resource-free-packages" //nolint:gosec // G101: 固定 API 路径，不是凭据
	creditPaidPackagesPath       = "/billing/meter/get-user-resource-paid-packages" //nolint:gosec // G101: 固定 API 路径，不是凭据
	creditCheckinStatusPath      = "/v2/billing/meter/checkin-activity-status"      //nolint:gosec // G101: 固定 API 路径，不是凭据
	creditEnterpriseUsagePath    = "/billing/meter/get-enterprise-user-usage"       //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditEnterpriseUsagePathV2  = "/v2/billing/meter/get-enterprise-user-usage"    //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditTierTTLSeconds         = 24 * 3600                                        //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditExpirySentinelDays     = 730                                              //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditLoginExpiredMessage    = "登录已过期，请在账号管理页重新扫码登录"                            //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditLoginExpiredLastError  = "登录已过期，请重新登录"                                    //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditActivityHistoryName    = "activity_history.jsonl"                         //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
	creditActivityMaxLookbackSec = 7200                                             //nolint:gosec // G101: 固定 API 路径/提示文案，不是凭据
)

// CreditFetchOptions 描述一次额度抓取的运行环境。
//
// Client 由调用方提供，必须取自该账号隔离的 netx registry（DataPlane 的
// d.client 已按账号 UID + 凭据摘要分池）。BillingBaseURL / ChatBaseURL 仅供
// 测试与自建网关覆盖；留空时使用 core.RealmConfig。
type CreditFetchOptions struct {
	AccountsDir    string
	UsageDir       string
	Client         creditHTTPDoer
	Now            time.Time
	BillingBaseURL string
	ChatBaseURL    string
	Refresh        func(ctx context.Context) (bool, error)
	Save           func(acc *core.Account) error
}

// creditHTTPDoer 是 *http.Client 的最小接口；单独命名便于测试替换。
type creditHTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

var creditFetchLocks sync.Map // map[string]*sync.Mutex

func creditFetchLock(uid string) *sync.Mutex {
	actual, _ := creditFetchLocks.LoadOrStore(uid, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

// CreditsMap 返回账号额度字典；旧式数字或空值返回 nil。
func CreditsMap(v any) map[string]any {
	switch c := v.(type) {
	case map[string]any:
		return c
	case json.RawMessage:
		var out map[string]any
		if json.Unmarshal(c, &out) == nil {
			return out
		}
	}
	return nil
}

// TierPaidValue 对齐 Account.tier_paid：三元真值（已知 false 与未知 None 不同）。
func TierPaidValue(v any) (bool, bool) {
	tier := CreditsMap(v)
	if len(tier) == 0 {
		return false, false
	}
	paid, ok := tier["paid"]
	if !ok || paid == nil {
		return false, false
	}
	return truthy(paid), true
}

// TierIsFresh 对齐 Account.tier_is_fresh：已知 paid 且 checked_at 在 TTL 内。
func TierIsFresh(v any, now time.Time) bool {
	tier := CreditsMap(v)
	if len(tier) == 0 {
		return false
	}
	if paid, ok := tier["paid"]; !ok || paid == nil {
		return false
	}
	checked, ok := creditNumber(tier["checked_at"])
	if !ok || checked <= 0 {
		return false
	}
	return float64(now.UnixNano())/1e9-checked < creditTierTTLSeconds
}

// CreditsExpiringDays 返回最早到期且仍有余额的积分包剩余天数（对齐
// Account.soonest_expiring_days）。没有可解析的字典/有效包时返回 false。
func CreditsExpiringDays(v any) (float64, bool) {
	credits := CreditsMap(v)
	if credits == nil {
		return 0, false
	}
	soonest := math.Inf(1)
	found := false
	for _, item := range creditSlice(credits["packages"]) {
		pkg := CreditsMap(item)
		if pkg == nil || truthy(pkg["no_expiry"]) || strValue(pkg["package_code"]) == "enterprise" || truthy(pkg["is_expired"]) {
			continue
		}
		days, ok := creditNumber(pkg["days_left"])
		remain, ok2 := creditNumber(pkg["remain"])
		if !ok || !ok2 || days < 0 || remain <= 0 {
			continue
		}
		if days < soonest {
			soonest, found = days, true
		}
	}
	return soonest, found
}

// applyExpiringView 把额度快照中的临期信息喂给调度器（只改内存，不落盘）。
func applyExpiringView(acc *core.Account, credits map[string]any) {
	if acc == nil {
		return
	}
	if days, ok := CreditsExpiringDays(credits); ok {
		remain := 0.0
		if pkg := creditEarliestPackage(credits); pkg != nil {
			remain, _ = creditNumber(pkg["remain"])
		}
		window := acc.ExpiringWindowDays()
		if window <= 0 {
			window = core.DefaultExpiringWindowDays
		}
		acc.SetExpiringCredit(window, days, remain)
		return
	}
	acc.ClearExpiringCredit()
}

// creditEarliestPackage 找到 days_left 最小的有效包（用于读取对应的 remain）。
func creditEarliestPackage(credits map[string]any) map[string]any {
	if credits == nil {
		return nil
	}
	var best map[string]any
	bestDays := math.Inf(1)
	for _, item := range creditSlice(credits["packages"]) {
		pkg := CreditsMap(item)
		if pkg == nil || truthy(pkg["no_expiry"]) || strValue(pkg["package_code"]) == "enterprise" || truthy(pkg["is_expired"]) {
			continue
		}
		days, ok := creditNumber(pkg["days_left"])
		remain, ok2 := creditNumber(pkg["remain"])
		if !ok || !ok2 || days < 0 || remain <= 0 {
			continue
		}
		if days < bestDays {
			best, bestDays = pkg, days
		}
	}
	return best
}

// FetchAccountCredits 刷新一个账号的额度（含 tier），按 account 串行。
//
// 返回 Python 同形的 map：ok=true 时带 credits（以及新拿到的 tier），失败时
// 带 error，必要时带 need_relogin。账户内存字段与落盘由本函数负责。
func FetchAccountCredits(ctx context.Context, acc *core.Account, opts CreditFetchOptions) map[string]any {
	if acc == nil {
		return map[string]any{"ok": false, "error": "未找到指定账号"}
	}
	lock := creditFetchLock(acc.UID)
	lock.Lock()
	defer lock.Unlock()

	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	res := fetchCreditsRaw(ctx, acc, opts, now)
	if truthy(res["ok"]) {
		applyExpiringView(acc, CreditsMap(acc.Credits))
		if acc.ReconcileCreditsState() {
			creditSave(acc, opts)
		}
		if tier := refreshTierIfDue(ctx, acc, opts, now); tier != nil {
			out := make(map[string]any, len(res)+1)
			for k, v := range res {
				out[k] = v
			}
			out["tier"] = tier
			res = out
		}
	}
	return res
}

func creditSave(acc *core.Account, opts CreditFetchOptions) {
	if acc == nil {
		return
	}
	if opts.Save != nil {
		_ = opts.Save(acc)
		return
	}
	if opts.AccountsDir != "" {
		_ = acc.Save(opts.AccountsDir)
	}
}

// fetchCreditsRaw 对齐 Account._fetch_credits_raw 的分支顺序。
func fetchCreditsRaw(ctx context.Context, acc *core.Account, opts CreditFetchOptions, now time.Time) map[string]any {
	if acc.IsAPIKey() {
		return fetchCreditsEnterprise(ctx, acc, opts, now)
	}
	if acc.Realm == "cn" {
		res := fetchCreditsCNDetailed(ctx, acc, opts, now)
		credits := CreditsMap(res["credits"])
		size, _ := creditNumber(creditNumberOr(acc.Credits, "size"))
		if credits != nil {
			size, _ = creditNumber(credits["size"])
		}
		if truthy(res["ok"]) && size == 0 && creditIsEnterprise(acc) {
			if ent := fetchCreditsEnterprise(ctx, acc, opts, now); truthy(ent["ok"]) {
				return ent
			}
		}
		if truthy(res["ok"]) {
			return res
		}
		errText := strValue(res["error"])
		if errText != "" && (creditAuthFailureText(errText) || strings.Contains(errText, "登录")) {
			acc.SetLastError(creditLoginExpiredLastError)
			return res
		}
		if creditIsEnterprise(acc) {
			if ent := fetchCreditsEnterprise(ctx, acc, opts, now); truthy(ent["ok"]) {
				return ent
			}
		}
	}
	return fetchCreditsFallback(ctx, acc, opts, now)
}

// fetchCreditsCNDetailed 对齐 Account._fetch_credits_cn_detailed。
func fetchCreditsCNDetailed(ctx context.Context, acc *core.Account, opts CreditFetchOptions, now time.Time) map[string]any {
	cfg := core.RealmConfig(acc.Realm)
	base := opts.BillingBaseURL
	if base == "" {
		base = cfg.BillingUpstream
	}
	chatBase := opts.ChatBaseURL
	if chatBase == "" {
		chatBase = cfg.ChatUpstream
	}
	headers := creditBillingHeaders(acc, cfg, opts, now, true)
	sRes, err := creditPostJSON(ctx, opts.Client, base+creditResourceSummaryPath, map[string]any{}, headers, 15*time.Second)
	if err != nil {
		if creditIs401(err) {
			retried, ok := creditRetryAfterRefresh(ctx, acc, opts, now, func() (map[string]any, error) {
				h := creditBillingHeaders(acc, cfg, opts, now, true)
				return creditPostJSON(ctx, opts.Client, base+creditResourceSummaryPath, map[string]any{}, h, 15*time.Second)
			})
			if !ok {
				acc.SetLastError(creditLoginExpiredLastError)
				return map[string]any{"ok": false, "error": creditLoginExpiredMessage, "need_relogin": true}
			}
			sRes = retried
		} else {
			// Python 的详细路径把非认证异常抛给上层，最终落到 fallback。
			return fetchCreditsFallback(ctx, acc, opts, now)
		}
	}
	if !creditCodeZero(sRes["code"]) {
		msg := strValue(sRes["msg"])
		if msg == "" {
			msg = fmt.Sprintf("code %v", sRes["code"])
		}
		return map[string]any{"ok": false, "error": msg}
	}
	sData := CreditsMap(sRes["data"])
	if sData == nil {
		sData = map[string]any{}
	}
	if !creditIsEnterprise(acc) {
		if tier := creditTierFromSummary(sData, now); tier != nil {
			applyTier(acc, tier)
		}
	}
	paidFlag, known := TierPaidValue(acc.Tier)
	if !known {
		paidFlag = truthy(sData["IsPaidUser"])
	}
	summaryPkgs := creditSlice(sData["Packages"])
	pkgCodes := make([]any, 0, len(summaryPkgs))
	for _, item := range summaryPkgs {
		sp := CreditsMap(item)
		if sp != nil && strValue(sp["PackageCode"]) != "" {
			pkgCodes = append(pkgCodes, sp["PackageCode"])
		}
	}
	freeAccounts := []any{}
	paidAccounts := []any{}
	if len(pkgCodes) > 0 {
		if fRes, ferr := creditPostJSON(ctx, opts.Client, base+creditFreePackagesPath, map[string]any{
			"PackageCodes": pkgCodes, "PageNumber": 1, "PageSize": 200, "Status": []any{0},
		}, headers, 15*time.Second); ferr == nil {
			if data := CreditsMap(fRes["data"]); data != nil {
				freeAccounts = creditSlice(data["Accounts"])
			}
		}
		if pRes, perr := creditPostJSON(ctx, opts.Client, base+creditPaidPackagesPath, map[string]any{
			"PackageCodes": pkgCodes, "PageNumber": 1, "PageSize": 200, "Status": []any{0, 3}, "NeedRenewInfo": true,
		}, headers, 15*time.Second); perr == nil {
			if data := CreditsMap(pRes["data"]); data != nil {
				paidAccounts = creditSlice(data["Accounts"])
			}
		}
	}

	var checkin any
	if cRes, cerr := creditPostJSON(ctx, opts.Client, strings.TrimRight(chatBase, "/")+creditCheckinStatusPath, map[string]any{}, headers, 10*time.Second); cerr == nil {
		if cData := CreditsMap(cRes["data"]); len(cData) > 0 {
			checkin = map[string]any{
				"today_checked_in": creditDefault(cData, "today_checked_in", false),
				"streak_days":      creditDefault(cData, "streak_days", 0),
				"daily_credit":     creditDefault(cData, "daily_credit", 0),
				"today_credit":     creditDefault(cData, "today_credit", 0),
				"active":           creditDefault(cData, "active", true),
			}
		}
	}

	packages := make([]any, 0, len(freeAccounts)+len(paidAccounts))
	seen := make(map[string]bool)
	for _, raw := range append(append([]any{}, freeAccounts...), paidAccounts...) {
		accMap := CreditsMap(raw)
		if accMap == nil {
			continue
		}
		id := strValue(accMap["AccountId"])
		if id != "" && seen[id] {
			continue
		}
		if id != "" {
			seen[id] = true
		}
		packages = append(packages, creditParsePackage(accMap, now))
	}

	totRemain, totUsed, totSize := 0.0, 0.0, 0.0
	for _, p := range packages {
		pm := CreditsMap(p)
		r, _ := creditNumber(pm["remain"])
		u, _ := creditNumber(pm["used"])
		s, _ := creditNumber(pm["size"])
		totRemain += r
		totUsed += u
		totSize += s
	}
	if len(packages) == 0 && len(summaryPkgs) > 0 {
		for _, item := range summaryPkgs {
			sp := CreditsMap(item)
			if sp == nil {
				continue
			}
			s, _ := creditNumber(sp["CycleTotalCapacity"])
			r, _ := creditNumber(sp["CycleRemainCapacity"])
			u, _ := creditNumber(sp["CycleUsedCapacity"])
			totSize += s
			totRemain += r
			totUsed += u
		}
	}
	packages = creditSortPackages(packages)

	credits := creditBuildCredits(totRemain, totUsed, totSize, paidFlag, checkin, packages, now)
	acc.Credits = credits
	creditSave(acc, opts)
	return map[string]any{"ok": true, "credits": credits}
}

// fetchCreditsFallback 对齐 Account._fetch_credits_fallback。
func fetchCreditsFallback(ctx context.Context, acc *core.Account, opts CreditFetchOptions, now time.Time) map[string]any {
	cfg := core.RealmConfig(acc.Realm)
	base := opts.BillingBaseURL
	if base == "" {
		base = cfg.BillingUpstream
	}
	body := map[string]any{
		"PageNumber": 1, "PageSize": 100, "ProductCode": "p_tcaca", "Status": []any{0, 3},
		"PackageEndTimeRangeBegin": creditLocalTime(now).Format("2006-01-02 15:04:05"),
		"PackageEndTimeRangeEnd":   "2036-01-01 00:00:00",
	}
	headers := creditBillingHeaders(acc, cfg, opts, now, false)
	res, err := creditPostJSON(ctx, opts.Client, base+creditResourcePath, body, headers, 30*time.Second)
	if err != nil {
		if creditIs401(err) {
			retryRes, ok := creditRetryAfterRefresh(ctx, acc, opts, now, func() (map[string]any, error) {
				h := creditBillingHeaders(acc, cfg, opts, now, false)
				return creditPostJSON(ctx, opts.Client, base+creditResourcePath, body, h, 30*time.Second)
			})
			if !ok {
				acc.SetLastError(creditLoginExpiredLastError)
				return map[string]any{"ok": false, "error": creditLoginExpiredMessage, "need_relogin": true}
			}
			res = retryRes
		} else {
			return map[string]any{"ok": false, "error": err.Error()}
		}
	}
	packages := creditFallbackPackages(res, acc, now)
	paidFlag, known := TierPaidValue(acc.Tier)
	if !known {
		paidFlag = false
	}
	var checkin any
	if old := CreditsMap(acc.Credits); old != nil {
		if v, ok := old["checkin"]; ok {
			checkin = v
		}
	}
	totRemain, totUsed, totSize := 0.0, 0.0, 0.0
	for _, p := range packages {
		pm := CreditsMap(p)
		r, _ := creditNumber(pm["remain"])
		u, _ := creditNumber(pm["used"])
		s, _ := creditNumber(pm["size"])
		totRemain += r
		totUsed += u
		totSize += s
	}
	packages = creditSortPackages(packages)
	credits := creditBuildCredits(totRemain, totUsed, totSize, paidFlag, checkin, packages, now)
	acc.Credits = credits
	creditSave(acc, opts)
	return map[string]any{"ok": true, "credits": credits}
}

func creditFallbackPackages(res map[string]any, acc *core.Account, now time.Time) []any {
	data := CreditsMap(res["data"])
	if data == nil {
		return []any{}
	}
	resp := CreditsMap(data["Response"])
	if resp == nil {
		return []any{}
	}
	inner := CreditsMap(resp["Data"])
	if inner == nil {
		return []any{}
	}
	result := make([]any, 0)
	for _, raw := range creditSlice(inner["Accounts"]) {
		if m := CreditsMap(raw); m != nil {
			result = append(result, creditParsePackage(m, now))
		}
	}
	return result
}

// fetchCreditsEnterprise 对齐 Account._fetch_credits_enterprise。
func fetchCreditsEnterprise(ctx context.Context, acc *core.Account, opts CreditFetchOptions, now time.Time) map[string]any {
	cfg := core.RealmConfig(acc.Realm)
	base := opts.BillingBaseURL
	if base == "" {
		base = cfg.BillingUpstream
	}
	path := creditEnterpriseUsagePath
	if acc.IsAPIKey() {
		path = creditEnterpriseUsagePathV2
	}
	headers := creditBillingHeaders(acc, cfg, opts, now, true)
	res, err := creditPostJSON(ctx, opts.Client, base+path, map[string]any{}, headers, 15*time.Second)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	data := CreditsMap(res["data"])
	if data == nil {
		data = map[string]any{}
	}
	used, _ := creditNumber(data["credit"])
	used = creditRound2(used)
	size, _ := creditNumber(data["limitNum"])
	size = creditRound2(size)
	remain := 0.0
	if size > 0 {
		remain = creditRound2(math.Max(0, size-used))
	}
	cycleStart := strValue(data["cycleStartTime"])
	cycleEnd := strValue(data["cycleEndTime"])
	if cycleEnd == "" {
		cycleEnd = strValue(data["cycleResetTime"])
	}
	pkg := map[string]any{
		"name":         "企业周期额度",
		"package_code": "enterprise",
		"product_name": "", "sub_product_name": "", "grant_reason": "企业空间发放",
		"resource_id": "", "deal_name": "", "create_time": cycleStart,
		"remain": remain, "used": used, "size": size, "unit": "credits",
		"in_usage": used > 0, "auto_renew": true,
		"cycle_start_time": cycleStart, "cycle_end_time": cycleEnd, "expire_time": "",
		"no_expiry": true, "days_left": nil, "is_expired": false, "status": 0,
	}
	if size > 0 {
		pkg["name"] = "企业额度"
	}
	pkgs := []any{}
	if size > 0 {
		pkgs = append(pkgs, pkg)
	}
	credits := creditBuildCredits(remain, used, size, true, nil, pkgs, now)
	credits["is_enterprise"] = true
	acc.Credits = credits
	creditSave(acc, opts)
	return map[string]any{"ok": true, "credits": credits}
}

func creditBuildCredits(remain, used, size float64, paid any, checkin any, packages []any, now time.Time) map[string]any {
	remain = creditRound2(remain)
	used = creditRound2(used)
	size = creditRound2(size)
	usedPct, remainPct := "0.0%", "100.0%"
	if size > 0 {
		usedPct = fmt.Sprintf("%.1f%%", used/size*100)
		remainPct = fmt.Sprintf("%.1f%%", remain/size*100)
	}
	var earliest any
	var active []any
	for _, p := range packages {
		pm := CreditsMap(p)
		if pm == nil || truthy(pm["is_expired"]) {
			continue
		}
		r, _ := creditNumber(pm["remain"])
		if r > 0 && pm["days_left"] != nil {
			active = append(active, p)
		}
	}
	sort.SliceStable(active, func(i, j int) bool {
		di, _ := creditNumber(CreditsMap(active[i])["days_left"])
		dj, _ := creditNumber(CreditsMap(active[j])["days_left"])
		return di < dj
	})
	if len(active) > 0 {
		ep := CreditsMap(active[0])
		earliest = map[string]any{
			"name": ep["name"], "package_code": ep["package_code"], "remain": ep["remain"],
			"cycle_end_time": ep["cycle_end_time"], "days_left": ep["days_left"],
		}
	}
	return map[string]any{
		"remain": remain, "used": used, "size": size,
		"used_percent": usedPct, "remain_percent": remainPct,
		"is_paid_user": paid, "checkin": checkin, "earliest_expiring": earliest,
		"packages": packages, "updated_at": float64(now.UnixNano()) / 1e9,
		"updated_iso": creditLocalTime(now).Format("2006-01-02 15:04:05"),
	}
}

// creditSortPackages 按当前规范 _pkg_sort_key。
func creditSortPackages(packages []any) []any {
	sort.SliceStable(packages, func(i, j int) bool {
		a, b := CreditsMap(packages[i]), CreditsMap(packages[j])
		ai, bi := 0, 0
		if !truthy(a["in_usage"]) {
			ai = 1
		}
		if !truthy(b["in_usage"]) {
			bi = 1
		}
		if ai != bi {
			return ai < bi
		}
		ae, be := 0, 0
		if truthy(a["is_expired"]) {
			ae = 1
		}
		if truthy(b["is_expired"]) {
			be = 1
		}
		if ae != be {
			return ae < be
		}
		ad, aok := creditNumber(a["days_left"])
		bd, bok := creditNumber(b["days_left"])
		if !aok {
			ad = 99999
		}
		if !bok {
			bd = 99999
		}
		if ad < 0 {
			ad = 99999 + math.Abs(ad)
		}
		if bd < 0 {
			bd = 99999 + math.Abs(bd)
		}
		if ad != bd {
			return ad < bd
		}
		ar, _ := creditNumber(a["remain"])
		br, _ := creditNumber(b["remain"])
		return ar > br
	})
	return packages
}

// creditParsePackage 对齐 Account._parse_package_account 的逐字段输出。
func creditParsePackage(raw map[string]any, now time.Time) map[string]any {
	name := strValue(raw["PackageName"])
	if name == "" {
		name = "Package"
	}
	pkgCode := strValue(raw["PackageCode"])
	val := func(keys ...string) float64 {
		for _, key := range keys {
			if raw[key] == nil || raw[key] == "" {
				continue
			}
			if f, ok := creditNumber(raw[key]); ok {
				return f
			}
		}
		return 0
	}
	size := val("CycleCapacitySizePrecise", "CycleCapacitySize", "CapacitySizePrecise", "CapacitySize")
	remain := val("CycleCapacityRemainPrecise", "CycleCapacityRemain", "CapacityRemainPrecise", "CapacityRemain")
	used := val("CycleCapacityUsedPrecise", "CycleCapacityUsed", "CapacityUsedPrecise", "CapacityUsed")
	if size > 0 && used <= 0 && remain <= size {
		used = math.Max(0, size-remain)
	} else if size > 0 && remain <= 0 && used < size {
		remain = math.Max(0, size-used)
	}
	grantReason := ""
	for _, item := range creditSlice(raw["AccountAttributes"]) {
		attr := CreditsMap(item)
		if attr != nil && strValue(attr["Key"]) == "grantReason" {
			grantReason = strValue(attr["Value"])
			break
		}
	}
	createTime := ""
	if rawCreate := raw["CreateTime"]; truthy(rawCreate) {
		if ts, ok := creditNumber(rawCreate); ok {
			if ts > 1e11 {
				ts /= 1000
			}
			createTime = creditLocalTime(time.Unix(int64(ts), 0)).Format("2006-01-02 15:04:05")
		} else {
			createTime = strValue(rawCreate)
		}
	}
	endStr := strValue(raw["CycleEndTime"])
	if endStr == "" {
		endStr = strValue(raw["ExpiredTime"])
	}
	expireStr := creditDeductionEndText(raw)
	if expireStr == "" {
		expireStr = endStr
	}
	var daysLeft any
	isExpired, noExpiry := false, false
	if expireStr != "" {
		clean := strings.Replace(expireStr, "T", " ", 1)
		if len(clean) > 19 {
			clean = clean[:19]
		}
		if end, err := time.ParseInLocation("2006-01-02 15:04:05", clean, creditLocalLocation(now)); err == nil {
			diff := end.Sub(now).Seconds()
			if diff > creditExpirySentinelDays*86400 {
				noExpiry = true
			} else {
				daysLeft = creditRound(diff/86400, 1)
				isExpired = diff < 0
			}
		}
	}
	inUsage := truthy(raw["InUsage"])
	if !inUsage && !isExpired && remain > 0 && used > 0 {
		inUsage = true
	}
	return map[string]any{
		"name": name, "package_code": pkgCode,
		"product_name": strValue(raw["ProductName"]), "sub_product_name": strValue(raw["SubProductName"]),
		"grant_reason": grantReason, "resource_id": strValue(raw["ResourceId"]), "deal_name": strValue(raw["DealName"]),
		"create_time": createTime, "remain": creditRound2(remain), "used": creditRound2(used), "size": creditRound2(size),
		"unit": strValueDefault(raw["CapacityUnit"], "credits"), "in_usage": inUsage,
		"auto_renew":       truthy(raw["AutoRenewFlag"]) || truthy(raw["SupportAutoRenew"]),
		"cycle_start_time": strValue(raw["CycleStartTime"]), "cycle_end_time": endStr,
		"expire_time": expireStr, "no_expiry": noExpiry, "days_left": daysLeft, "is_expired": isExpired,
		"status": creditDefault(raw, "Status", 0),
	}
}

func creditDeductionEndText(raw map[string]any) string {
	v := raw["DeductionEndTime"]
	if v == nil || v == "" || v == float64(0) || v == "0" || v == 0 {
		return ""
	}
	stamp, ok := creditNumber(v)
	if !ok {
		return ""
	}
	if stamp > 1e11 {
		stamp /= 1000
	}
	return creditLocalTime(time.Unix(int64(stamp), 0)).Format("2006-01-02 15:04:05")
}

// creditTierFromSummary 对齐 tier_from_summary；缺少 IsPaidUser 时返回 nil。
func creditTierFromSummary(data map[string]any, now time.Time) map[string]any {
	if data == nil {
		return nil
	}
	if _, ok := data["IsPaidUser"]; !ok {
		return nil
	}
	trial := int64(0)
	if f, ok := creditNumber(data["ProTrialStatus"]); ok {
		trial = int64(f)
	}
	return map[string]any{
		"paid": truthy(data["IsPaidUser"]), "package": strValue(data["SubscriptionPackageName"]),
		"package_code": strValue(data["SubscriptionPackageCode"]), "protected_price": truthy(data["IsProtectedPriceUser"]),
		"trial": trial, "checked_at": float64(now.UnixNano()) / 1e9, "source": "billing",
	}
}

func applyTier(acc *core.Account, info map[string]any) bool {
	if acc == nil || info == nil {
		return false
	}
	paid, ok := info["paid"]
	if !ok || paid == nil {
		return false
	}
	acc.Tier = info
	if credits, ok := acc.Credits.(map[string]any); ok {
		credits["is_paid_user"] = truthy(paid)
	}
	return true
}

// refreshTierIfDue 对齐 Account._refresh_tier_if_due。
func refreshTierIfDue(ctx context.Context, acc *core.Account, opts CreditFetchOptions, now time.Time) map[string]any {
	if TierIsFresh(acc.Tier, now) {
		return nil
	}
	info := fetchTierSummary(ctx, acc, opts)
	if info == nil || !applyTier(acc, info) {
		return nil
	}
	creditSave(acc, opts)
	return info
}

// fetchTierSummary 对齐 Account._fetch_tier_summary。
func fetchTierSummary(ctx context.Context, acc *core.Account, opts CreditFetchOptions) map[string]any {
	if acc.IsAPIKey() || creditIsEnterprise(acc) {
		return nil
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	if acc.RestrictedUntil > now.Unix() {
		return nil
	}
	cfg := core.RealmConfig(acc.Realm)
	base := opts.BillingBaseURL
	if base == "" {
		base = cfg.BillingUpstream
	}
	headers := creditBillingHeaders(acc, cfg, opts, now, true)
	res, err := creditPostJSON(ctx, opts.Client, base+creditResourceSummaryPath, map[string]any{}, headers, 15*time.Second)
	if err != nil || !creditCodeZero(res["code"]) {
		return nil
	}
	return creditTierFromSummary(CreditsMap(res["data"]), now)
}

// ---- 通用转换工具 ----

func creditNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func creditNumberOr(v any, key string) any {
	if m := CreditsMap(v); m != nil {
		return m[key]
	}
	return nil
}

func creditRound(v float64, places int) float64 {
	factor := math.Pow10(places)
	return math.Round(v*factor) / factor
}

func creditRound2(v float64) float64 { return creditRound(v, 2) }

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func strValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == math.Trunc(x) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return fmt.Sprint(v)
}

func strValueDefault(v any, def string) string {
	if s := strValue(v); s != "" {
		return s
	}
	return def
}

func creditDefault(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok && v != nil {
		return v
	}
	return def
}

func creditSlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []map[string]any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = x[i]
		}
		return out
	}
	return nil
}

func creditLocalLocation(now time.Time) *time.Location {
	if now.Location() != nil {
		return now.Location()
	}
	return time.Local
}

func creditLocalTime(t time.Time) time.Time { return t.In(time.Local) }

func creditIsEnterprise(acc *core.Account) bool {
	if acc == nil {
		return false
	}
	raw := acc.ToMap()
	for _, key := range []string{"enterpriseId", "enterprise_id"} {
		if v := strValue(raw[key]); v != "" {
			return true
		}
	}
	// JWT 的 enterprise_id 声明是上游企业空间的另一证据来源。
	if exp := creditJWTClaimString(acc.AccessToken, "enterprise_id"); exp != "" {
		return true
	}
	return false
}

func creditCodeZero(v any) bool {
	if v == nil {
		// Python None != 0；缺失 code 不算成功。
		return false
	}
	f, ok := creditNumber(v)
	if ok {
		return f == 0
	}
	return false
}
