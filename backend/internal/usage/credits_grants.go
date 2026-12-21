package usage

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

const (
	grantStatusActive    = "active"
	grantStatusAvailable = "available"
	grantStatusUsedUp    = "used_up"
	grantStatusExpired   = "expired"
	grantActionBefore    = 2 * 3600
	grantActionAfter     = 600
)

type creditGrantAction struct {
	at   float64
	ts   string
	task string
	ok   bool
}

// CreditGrants 从账号内存快照生成积分发放历史，只读磁盘 action_history.jsonl，
// 绝不发上游请求。
func CreditGrants(accounts []*core.Account, usageDir string, now time.Time) map[string]any {
	actions := creditGrantActions(usageDir)
	rows := make([]map[string]any, 0)
	fetched := 0.0
	for _, acc := range accounts {
		if acc == nil {
			continue
		}
		credits := CreditsMap(acc.Credits)
		if credits == nil {
			credits = map[string]any{}
		}
		if updated, ok := creditNumber(credits["updated_at"]); ok && updated > fetched {
			fetched = updated
		}
		for _, item := range creditSlice(credits["packages"]) {
			pkg := CreditsMap(item)
			if pkg == nil {
				continue
			}
			num := func(key string) float64 {
				if v, ok := creditNumber(pkg[key]); ok {
					return v
				}
				return 0
			}
			expireISO := strValue(pkg["expire_time"])
			if expireISO == "" {
				expireISO = strValue(pkg["cycle_end_time"])
			}
			createAt := creditParseStamp(pkg["create_time"])
			var createAtValue any
			if createAt != nil {
				createAtValue = *createAt
			}
			var expireAtValue any
			if expireAt := creditParseStamp(expireISO); expireAt != nil {
				expireAtValue = *expireAt
			}
			nickname := acc.Nickname
			if nickname == "" {
				if len(acc.UID) > 8 {
					nickname = acc.UID[:8]
				} else {
					nickname = acc.UID
				}
			}
			name := strValue(pkg["name"])
			if name == "" {
				name = strValue(pkg["package_code"])
			}
			if name == "" {
				name = "Package"
			}
			product := strValue(pkg["sub_product_name"])
			if product == "" {
				product = strValue(pkg["product_name"])
			}
			unit := strValue(pkg["unit"])
			if unit == "" {
				unit = "credit"
			}
			row := map[string]any{
				"uid": acc.UID, "nickname": nickname, "realm": acc.Realm,
				"name": name, "product": product, "grant_reason": strValue(pkg["grant_reason"]),
				"size": num("size"), "remain": num("remain"), "used": num("used"), "unit": unit,
				"create_at": createAtValue, "create_iso": strValue(pkg["create_time"]),
				"expire_at": expireAtValue, "expire_iso": expireISO,
				"no_expiry": truthy(pkg["no_expiry"]), "days_left": pkg["days_left"],
				"status": creditGrantStatus(pkg, now),
				"action": creditGrantActionAt(actions, acc.UID, createAt),
			}
			rows = append(rows, row)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ai, _ := creditNumber(rows[i]["create_at"])
		aj, _ := creditNumber(rows[j]["create_at"])
		if ai != aj {
			return ai > aj
		}
		if rows[i]["nickname"] != rows[j]["nickname"] {
			return strValue(rows[i]["nickname"]) < strValue(rows[j]["nickname"])
		}
		return strValue(rows[i]["name"]) < strValue(rows[j]["name"])
	})

	size, remain, used := 0.0, 0.0, 0.0
	uids := make(map[string]bool)
	for _, row := range rows {
		s, _ := creditNumber(row["size"])
		r, _ := creditNumber(row["remain"])
		u, _ := creditNumber(row["used"])
		size += s
		remain += r
		used += u
		uids[strValue(row["uid"])] = true
	}
	var fetchedAt any
	var fetchedISO any
	if fetched > 0 {
		fetchedAt = fetched
		fetchedISO = creditLocalTime(time.Unix(int64(fetched), 0)).Format("2006-01-02 15:04:05")
	}
	return map[string]any{
		"ok": true, "generated_at": float64(now.UnixNano()) / 1e9,
		"generated_iso": creditLocalTime(now).Format("2006-01-02 15:04:05"),
		"fetched_at":    fetchedAt, "fetched_iso": fetchedISO,
		"rows": rows,
		"summary": map[string]any{
			"count": len(rows), "size": creditRound2(size), "remain": creditRound2(remain),
			"used": creditRound2(used), "accounts": len(uids),
		},
	}
}

func creditGrantStatus(pkg map[string]any, now time.Time) string {
	remain, _ := creditNumber(pkg["remain"])
	expired := truthy(pkg["is_expired"])
	if expireAt := creditParseStamp(pkg["expire_time"]); expireAt != nil && *expireAt <= float64(now.UnixNano())/1e9 {
		expired = true
	}
	if expired {
		return grantStatusExpired
	}
	if remain <= 0 {
		return grantStatusUsedUp
	}
	if truthy(pkg["in_usage"]) {
		return grantStatusActive
	}
	return grantStatusAvailable
}

func creditParseStamp(v any) *float64 {
	text := strValue(v)
	if text == "" {
		return nil
	}
	if len(text) > 19 {
		text = text[:19]
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", text, time.Local)
	if err != nil {
		return nil
	}
	sec := float64(t.Unix())
	return &sec
}

func creditGrantActions(usageDir string) map[string][]creditGrantAction {
	index := make(map[string][]creditGrantAction)
	if usageDir == "" {
		return index
	}
	file, err := os.Open(filepath.Join(usageDir, creditActivityHistoryName)) //nolint:gosec // 路径来自 usage 数据目录配置
	if err != nil {
		return index
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var raw map[string]any
		if json.Unmarshal([]byte(line), &raw) != nil {
			continue
		}
		task := strValue(raw["task"])
		if task != "checkin" && task != "daily_chat" {
			continue
		}
		ts := strValue(raw["ts"])
		at, ok := creditActivityTime(ts)
		if !ok {
			continue
		}
		uid := strValue(raw["uid"])
		index[uid] = append(index[uid], creditGrantAction{at: at, ts: ts, task: task, ok: truthy(raw["ok"])})
	}
	for uid := range index {
		items := index[uid]
		sort.SliceStable(items, func(i, j int) bool { return items[i].at < items[j].at })
		index[uid] = items
	}
	return index
}

func creditActivityTime(text string) (float64, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, false
	}
	if t, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return float64(t.UnixNano()) / 1e9, true
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return float64(t.UnixNano()) / 1e9, true
		}
	}
	return 0, false
}

func creditGrantActionAt(actions map[string][]creditGrantAction, uid string, at *float64) any {
	if at == nil {
		return nil
	}
	items := actions[uid]
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.at > *at+grantActionAfter {
			continue
		}
		if item.at < *at-grantActionBefore {
			break
		}
		return map[string]any{
			"task": item.task, "ts": item.ts, "ok": item.ok,
			"delta_seconds": int(math.Round(*at - item.at)),
		}
	}
	return nil
}
