package codearts

import (
	"strings"
	"sync"
	"time"
)

var checkinLocks sync.Map // uid -> *sync.Mutex

func checkinLock(uid string) *sync.Mutex {
	lock, _ := checkinLocks.LoadOrStore(uid, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func isCheckinCampaign(item map[string]any) bool {
	if id := asInt(item["campaignId"]); id == 1 || id == 4 {
		return true
	}
	if strings.ToUpper(str(item["type"])) == "USER_LOGIN" {
		return true
	}
	if extra, ok := item["extra"].(map[string]any); ok {
		if strings.ToLower(str(extra["triggerEvent"])) == "user.login" {
			return true
		}
	}
	return false
}

func (s *Service) creditRequest(acct *Account, method, path string, payload map[string]any, timeout time.Duration) (map[string]any, error) {
	rawURL := s.EP.SnapHost + path
	if method == "GET" {
		return s.SignedGet(acct, rawURL, nil, timeout, "PromptCenter")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	return s.SignedPost(acct, rawURL, payload, nil, timeout, "PromptCenter")
}

// CheckinAccount 单个账号签到（同账号串行，非阻塞）。
func (s *Service) CheckinAccount(acct *Account, timeout time.Duration) map[string]any {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	lock := checkinLock(acct.UID)
	if !lock.TryLock() {
		return map[string]any{
			"ok": false, "credits": 0.0, "campaigns": []any{},
			"message": "该账号签到正在进行中，稍后刷新即可",
		}
	}
	defer lock.Unlock()
	return s.checkinAccountLocked(acct, timeout)
}

func (s *Service) checkinAccountLocked(acct *Account, timeout time.Duration) map[string]any {
	data, err := s.creditRequest(acct, "GET", EPCreditDeliver+"?channel=IDE", nil, timeout)
	if err != nil {
		return map[string]any{"ok": false, "credits": 0.0, "campaigns": []any{}, "message": err.Error()}
	}
	inner, _ := data["data"].(map[string]any)
	items, _ := inner["items"].([]any)
	results := []map[string]any{}
	totalCredits := 0.0
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil || !isCheckinCampaign(item) {
			continue
		}
		campaignID := item["campaignId"]
		status := strings.TrimSpace(str(item["status"]))
		title := str(item["title"])
		if title == "" {
			title = "积分活动 " + str(campaignID)
		}
		if unit := str(item["benefitUnit"]); unit != "" && unit != "CREDIT" {
			continue
		}
		if status == "CONFIRMED" || status == "CONSUMED" {
			results = append(results, map[string]any{
				"campaign_id": campaignID, "title": title, "ok": true,
				"status": status, "message": "已领取",
			})
			continue
		}
		if status == "ELIGIBLE" {
			if !asBool(item["claimable"]) {
				results = append(results, map[string]any{
					"campaign_id": campaignID, "title": title, "ok": false,
					"status": status, "message": "暂不可领取，稍后重试",
				})
				continue
			}
			claim := map[string]any{
				"campaignId":    campaignID,
				"channel":       "IDE",
				"idempotentKey": "claim_" + str(campaignID) + "_" + itoa(int(s.now().UnixMilli())),
			}
			if _, err := s.creditRequest(acct, "POST", EPCreditClaim, claim, timeout); err != nil {
				results = append(results, map[string]any{
					"campaign_id": campaignID, "title": title, "ok": false,
					"status": status, "message": err.Error(),
				})
				continue
			}
			credits := asFloat(item["pendingTotalAmount"])
			if credits == 0 {
				credits = asFloat(item["benefitAmount"])
			}
			totalCredits += credits
			status = "CLAIMED"
		}
		if status == "CLAIMED" || status == "ELIGIBLE" {
			if _, err := s.creditRequest(acct, "POST", EPCreditConfirm, map[string]any{"campaignId": campaignID}, timeout); err != nil {
				results = append(results, map[string]any{
					"campaign_id": campaignID, "title": title, "ok": false,
					"status": status, "message": err.Error(),
				})
				continue
			}
			message := "已补确认"
			if totalCredits > 0 {
				message = "领取成功（" + formatCredit(totalCredits) + " 积分）"
			}
			results = append(results, map[string]any{
				"campaign_id": campaignID, "title": title, "ok": true,
				"status": "CONFIRMED", "credits": totalCredits, "message": message,
			})
		} else if status != "CONFIRMED" && status != "CONSUMED" {
			results = append(results, map[string]any{
				"campaign_id": campaignID, "title": title, "ok": false,
				"status": status, "message": "未获得活动资格",
			})
		}
	}
	parts := make([]string, 0, len(results))
	allOK := true
	for _, r := range results {
		parts = append(parts, str(r["title"])+": "+str(r["message"]))
		if ok, _ := r["ok"].(bool); !ok {
			allOK = false
		}
	}
	message := strings.Join(parts, "; ")
	if message == "" {
		message = "无可领取的签到或新手活动"
	}
	if len(results) == 0 {
		allOK = true
	}
	s.mu.Lock()
	acct.Checkin = map[string]any{
		"ok":         allOK,
		"message":    message,
		"checked_at": s.now().Format("2006-01-02T15:04:05"),
	}
	acct.InfoFetchedAt = 0
	if totalCredits > 0 && isQuotaExhaustedDisabled(acct) {
		acct.Disabled = false
		acct.DisabledReason = ""
		acct.LastError = ""
		acct.ErrCount = 0
		acct.CoolUntil = 0
	}
	s.saveStateLocked()
	s.mu.Unlock()
	return map[string]any{
		"ok": allOK, "credits": totalCredits, "message": message,
		"campaigns": results,
	}
}

func formatCredit(v float64) string {
	s := strconvFormat(v)
	return s
}

func strconvFormat(v float64) string {
	if v == float64(int64(v)) {
		return itoa(int(v))
	}
	return strings.TrimRight(strings.TrimRight(formatFloat(v), "0"), ".")
}

func formatFloat(v float64) string {
	// 最多 6 位小数，去掉尾零。
	neg := v < 0
	if neg {
		v = -v
	}
	whole := int64(v)
	frac := v - float64(whole)
	digits := ""
	for i := 0; i < 6 && frac > 0; i++ {
		frac *= 10
		d := int(frac)
		digits += itoa(d)
		frac -= float64(d)
	}
	out := itoa(int(whole))
	if digits != "" {
		out += "." + digits
	}
	if neg {
		out = "-" + out
	}
	return out
}

// Checkin 手动签到入口：指定 uid 或全部启用账号。
func (s *Service) Checkin(uid string) (map[string]any, bool) {
	s.ensureLoaded()
	if uid != "" {
		acct := s.GetAccount(uid)
		if acct == nil {
			return nil, false
		}
		if err := s.ensureToken(acct); err != nil {
			return map[string]any{"ok": false, "credits": 0.0, "message": err.Error(), "campaigns": []any{}}, true
		}
		return s.CheckinAccount(acct, 30*time.Second), true
	}
	results := []map[string]any{}
	total := 0.0
	allOK := true
	for _, acct := range s.Accounts() {
		if acct.Disabled && !isQuotaExhaustedDisabled(acct) {
			continue
		}
		if err := s.ensureToken(acct); err != nil {
			results = append(results, map[string]any{"uid": acct.UID, "ok": false, "message": err.Error()})
			allOK = false
			continue
		}
		res := s.CheckinAccount(acct, 30*time.Second)
		merged := map[string]any{"uid": acct.UID}
		for k, v := range res {
			merged[k] = v
		}
		results = append(results, merged)
		total += asFloat(res["credits"])
		if ok, _ := res["ok"].(bool); !ok {
			allOK = false
		}
	}
	if len(results) == 0 {
		allOK = true
	}
	return map[string]any{
		"ok":      allOK,
		"credits": total,
		"message": "已处理 " + itoa(len(results)) + " 个账号，共领取 " + formatCredit(total) + " 积分",
		"results": results,
	}, true
}
