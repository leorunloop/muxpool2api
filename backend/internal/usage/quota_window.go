package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// 对齐 现有实现 的模型额度窗口状态与阈值。
const (
	QuotaWindowStateName    = "model_windows.json"
	QuotaWindowStateVer     = 1
	QuotaWindowMaxAttempts  = 20
	QuotaWindowRetryDelay   = 15.0
	QuotaWindowFreshMinimum = 30.0
	QuotaWindowMaxAge       = 7 * 86400.0
	QuotaWindowBatchLimit   = 8
	QuotaWindowGap          = 400 * time.Millisecond
	QuotaWindowProbePrompt  = "Hi"
	QuotaWindowProbeTokens  = 16
)

// QuotaParseRateLimitReset 暴露 现有实现 的等价实现，
// 供 server 层的配额探针把 429 正文解析成 epoch 秒。
func QuotaParseRateLimitReset(detail string) (float64, bool) {
	return remainingParseReset(detail)
}

// quotaWindowRow 是 model_windows.json 的一条窗口记录。字段顺序与 Python 一致。
type quotaWindowRow struct {
	UID        string  `json:"uid"`
	Model      string  `json:"model"`
	ResetAt    float64 `json:"reset_at"`
	Attempts   int     `json:"attempts"`
	LastTry    float64 `json:"last_try"`
	LastResult string  `json:"last_result"`
	Cap        bool    `json:"cap"`
	CapAt      float64 `json:"cap_at"`
}

type quotaWindowState struct {
	Version int               `json:"version"`
	SavedAt string            `json:"saved_at"`
	Windows []*quotaWindowRow `json:"windows"`
}

var quotaWindowLocks sync.Map    // map[string]*sync.Mutex
var quotaWindowRunLocks sync.Map // map[string]*sync.Mutex

func quotaWindowLock(dir string) *sync.Mutex {
	value, _ := quotaWindowLocks.LoadOrStore(dir, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func quotaWindowRunLock(dir string) *sync.Mutex {
	value, _ := quotaWindowRunLocks.LoadOrStore(dir, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func quotaWindowPath(accountsDir string) string {
	return filepath.Join(accountsDir, QuotaWindowStateName)
}

func quotaWindowFromAny(raw any, now float64) []*quotaWindowRow {
	var stored any
	switch value := raw.(type) {
	case []any:
		stored = value
	case map[string]any:
		stored = value["windows"]
	}
	rows := make([]*quotaWindowRow, 0)
	appendRow := func(item any) {
		obj, ok := item.(map[string]any)
		if !ok {
			return
		}
		uid := strValue(obj["uid"])
		model := strValue(obj["model"])
		if uid == "" || model == "" {
			return
		}
		resetAt, ok := creditNumber(obj["reset_at"])
		if !ok || resetAt <= 0 {
			return
		}
		if resetAt < now-QuotaWindowMaxAge {
			return
		}
		attemptsFloat, _ := creditNumber(obj["attempts"])
		lastTry, _ := creditNumber(obj["last_try"])
		capAt, _ := creditNumber(obj["cap_at"])
		rows = append(rows, &quotaWindowRow{
			UID:        uid,
			Model:      model,
			ResetAt:    resetAt,
			Attempts:   int(attemptsFloat),
			LastTry:    lastTry,
			LastResult: quotaTruncateRunes(strValue(obj["last_result"]), 200),
			Cap:        truthy(obj["cap"]),
			CapAt:      capAt,
		})
	}
	switch value := stored.(type) {
	case []any:
		for _, item := range value {
			appendRow(item)
		}
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			appendRow(value[key])
		}
	}
	return rows
}

func quotaLoadWindows(accountsDir string, now float64) []*quotaWindowRow {
	raw, err := os.ReadFile(quotaWindowPath(accountsDir))
	if err != nil {
		return []*quotaWindowRow{}
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return []*quotaWindowRow{}
	}
	return quotaWindowFromAny(parsed, now)
}

func quotaSaveWindows(accountsDir string, rows []*quotaWindowRow) bool {
	payload := quotaWindowState{
		Version: QuotaWindowStateVer,
		SavedAt: time.Now().In(time.Local).Format("2006-01-02 15:04:05"),
		Windows: rows,
	}
	if payload.Windows == nil {
		payload.Windows = []*quotaWindowRow{}
	}
	encoded, err := marshalNoEscape(payload, "  ")
	if err != nil {
		return false
	}
	return WriteFileAtomic(quotaWindowPath(accountsDir), append(encoded, '\n')) == nil
}

func quotaWindowFind(rows []*quotaWindowRow, uid, model string) (*quotaWindowRow, int) {
	for i, row := range rows {
		if row.UID == uid && row.Model == model {
			return row, i
		}
	}
	return nil, -1
}

// QuotaWindowHas 报告这条配额线是否已经登记过 429 窗口。
func QuotaWindowHas(accountsDir, uid, model string, now time.Time) bool {
	if accountsDir == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadWindows(accountsDir, quotaSeconds(now))
	_, idx := quotaWindowFind(rows, uid, model)
	return idx >= 0
}

// QuotaWindowSchedule 登记一个额度窗口，返回是否新增或更新了记录。
//
// 同一个窗口的重复 429（重置时刻相差不足 1 秒）不会重写整条，除非本次带来了
// cap 标记且旧记录还没有；后者只补 cap/cap_at。cap 表示上游明确判定“额度用满”，
// 与普通限流分开保存，便于跨重启展示。
func QuotaWindowSchedule(accountsDir, uid, model string, resetAt float64, now time.Time, capFlag bool, capAt float64) bool {
	if accountsDir == "" || uid == "" || model == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowF := quotaSeconds(now)
	if math.IsNaN(resetAt) || math.IsInf(resetAt, 0) || resetAt <= nowF {
		return false
	}
	if math.IsNaN(capAt) || math.IsInf(capAt, 0) {
		capAt = 0
	}
	if !QuotaWindowProbeEnabled(accountsDir) {
		return false
	}

	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadWindows(accountsDir, nowF)
	row, idx := quotaWindowFind(rows, uid, model)
	if row != nil && math.Abs(row.ResetAt-resetAt) < 1.0 {
		if capFlag && !row.Cap {
			row.Cap = true
			if capAt == 0 {
				capAt = quotaSeconds(time.Now())
			}
			row.CapAt = capAt
			quotaSaveWindows(accountsDir, rows)
			return true
		}
		return false
	}
	if capFlag && capAt == 0 {
		capAt = quotaSeconds(time.Now())
	}
	fresh := &quotaWindowRow{
		UID:      uid,
		Model:    model,
		ResetAt:  resetAt,
		Attempts: 0,
		LastTry:  0,
		Cap:      capFlag,
		CapAt:    capAt,
	}
	if idx >= 0 {
		rows[idx] = fresh
	} else {
		rows = append(rows, fresh)
	}
	quotaSaveWindows(accountsDir, rows)
	return true
}

// QuotaWindowDrop 撤销一个窗口，存在并移除时返回 true。
func QuotaWindowDrop(accountsDir, uid, model string) bool {
	if accountsDir == "" {
		return false
	}
	nowF := quotaSeconds(time.Now())
	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadWindows(accountsDir, nowF)
	_, idx := quotaWindowFind(rows, uid, model)
	if idx < 0 {
		return false
	}
	rows = append(rows[:idx], rows[idx+1:]...)
	quotaSaveWindows(accountsDir, rows)
	return true
}

// QuotaWindowSecondsUntilDue 返回最近窗口还有多久到点；没有记录时 ok=false。
func QuotaWindowSecondsUntilDue(accountsDir string, now time.Time) (float64, bool) {
	if accountsDir == "" {
		return 0, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowF := quotaSeconds(now)
	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	rows := quotaLoadWindows(accountsDir, nowF)
	lock.Unlock()
	if len(rows) == 0 {
		return 0, false
	}
	soonest := rows[0].ResetAt
	for _, row := range rows[1:] {
		if row.ResetAt < soonest {
			soonest = row.ResetAt
		}
	}
	if wait := soonest - nowF; wait > 0 {
		return wait, true
	}
	return 0, true
}

// QuotaWindowSnapshot 返回按 reset_at 升序的只读窗口快照。
func QuotaWindowSnapshot(accountsDir string, now time.Time) []map[string]any {
	if accountsDir == "" {
		return []map[string]any{}
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowF := quotaSeconds(now)
	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	rows := quotaLoadWindows(accountsDir, nowF)
	copies := make([]quotaWindowRow, 0, len(rows))
	for _, row := range rows {
		copies = append(copies, *row)
	}
	lock.Unlock()
	sort.SliceStable(copies, func(i, j int) bool { return copies[i].ResetAt < copies[j].ResetAt })
	out := make([]map[string]any, 0, len(copies))
	for i := range copies {
		row := &copies[i]
		resetIn := int(row.ResetAt - nowF)
		if resetIn < 0 {
			resetIn = 0
		}
		out = append(out, map[string]any{
			"uid":         row.UID,
			"uid8":        quotaUID8(row.UID),
			"model":       row.Model,
			"reset_at":    row.ResetAt,
			"reset_in":    resetIn,
			"attempts":    row.Attempts,
			"last_result": row.LastResult,
			"cap":         row.Cap,
			"cap_at":      row.CapAt,
		})
	}
	return out
}

// quotaWindowUpdate 更新已有窗口；不存在时返回 false，不新建。
func quotaWindowUpdate(accountsDir, uid, model string, resetAt float64, attempts int, lastResult string, nowF float64) bool {
	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadWindows(accountsDir, nowF)
	row, _ := quotaWindowFind(rows, uid, model)
	if row == nil {
		return false
	}
	row.ResetAt = resetAt
	row.Attempts = attempts
	row.LastTry = nowF
	row.LastResult = quotaTruncateRunes(lastResult, 200)
	quotaSaveWindows(accountsDir, rows)
	return true
}

func quotaWindowGet(accountsDir, uid, model string, nowF float64) *quotaWindowRow {
	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadWindows(accountsDir, nowF)
	row, _ := quotaWindowFind(rows, uid, model)
	if row == nil {
		return nil
	}
	copyRow := *row
	return &copyRow
}

// QuotaWindowRunOptions 是执行到期窗口探针的依赖。
type QuotaWindowRunOptions struct {
	AccountsDir string
	Now         time.Time
	Limit       int
	Probe       QuotaProbeFunc
	Refresh     func(ctx context.Context, account *core.Account) error
	Log         func(message string)
	Sleep       func(ctx context.Context, duration time.Duration) error
}

// RunQuotaWindows 执行所有到点的额度窗口探针，返回实际发出的探针数。
//
// 探针成功会清除该模型的冷却并删除窗口；上游仍限流且给出更晚重置点时刷新
// 窗口；否则最多重试 20 次（15 秒一轮），超过后放弃该窗口，等待下一次 429
// 重新登记。和 Python 一样，同一时刻只允许一轮。
func RunQuotaWindows(ctx context.Context, pool *core.Pool, opts QuotaWindowRunOptions) int {
	if pool == nil {
		return 0
	}
	accountsDir := opts.AccountsDir
	if accountsDir == "" {
		accountsDir = pool.Dir()
	}
	if accountsDir == "" || !QuotaWindowProbeEnabled(accountsDir) {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	logf := opts.Log
	if logf == nil {
		logf = func(string) {}
	}
	sleeper := opts.Sleep
	if sleeper == nil {
		sleeper = func(ctx context.Context, duration time.Duration) error {
			timer := time.NewTimer(duration)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowF := quotaSeconds(now)

	runLock := quotaWindowRunLock(accountsDir)
	if !runLock.TryLock() {
		return 0
	}
	defer runLock.Unlock()

	lock := quotaWindowLock(accountsDir)
	lock.Lock()
	rows := quotaLoadWindows(accountsDir, nowF)
	due := make([]quotaWindowRow, 0)
	for _, row := range rows {
		if row.ResetAt <= nowF {
			due = append(due, *row)
		}
	}
	lock.Unlock()
	sort.SliceStable(due, func(i, j int) bool { return due[i].ResetAt < due[j].ResetAt })

	limit := opts.Limit
	if limit == 0 {
		limit = QuotaWindowBatchLimit
	}
	if limit < 1 {
		limit = 1
	}
	if len(due) > limit {
		due = due[:limit]
	}

	sent := 0
	for i := range due {
		row := &due[i]
		account := pool.Get(row.UID)
		if account == nil {
			logf("窗口探针：账号 [" + quotaUID8(row.UID) + "] 已不在池中，丢弃 " + row.Model + " 的窗口记录")
			QuotaWindowDrop(accountsDir, row.UID, row.Model)
			continue
		}
		if !account.Enabled || account.AccessToken == "" {
			continue
		}
		sent++
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					logf("窗口探针：账号 [" + quotaUID8(row.UID) + "] 的 " + row.Model + " 执行异常: " + strValue(recovered))
				}
			}()
			quotaWindowFire(ctx, accountsDir, account, row.Model, opts, logf, nowF)
		}()
		_ = sleeper(ctx, QuotaWindowGap)
	}
	return sent
}

func quotaWindowRefresh(ctx context.Context, account *core.Account, opts QuotaWindowRunOptions, nowF float64) {
	expires := account.ExpiresAt
	if expires == 0 {
		expires = core.JWTExp(account.AccessToken)
	}
	if expires > 0 && float64(expires)-nowF < 120 && opts.Refresh != nil {
		_ = opts.Refresh(ctx, account)
	}
}

func quotaWindowFire(ctx context.Context, accountsDir string, account *core.Account, model string, opts QuotaWindowRunOptions, logf func(string), nowF float64) {
	uid := account.UID
	uid8 := quotaUID8(uid)
	quotaWindowRefresh(ctx, account, opts, nowF)
	ok, resetAt, detail := quotaScanProbe(ctx, account, model, opts.Probe)
	if ok {
		account.SetCooldown(model, time.Unix(0, 0))
		QuotaWindowDrop(accountsDir, uid, model)
		logf("✓ 窗口探针：账号 [" + uid8 + "] 的 " + model + " 已开始新一轮计时（探针请求成功）")
		return
	}
	if resetAt > nowF+QuotaWindowFreshMinimum {
		quotaWindowUpdate(accountsDir, uid, model, resetAt, 0, detail, nowF)
		logf("窗口探针：账号 [" + uid8 + "] 的 " + model + " 仍在限流，下一轮重置 " + quotaLocalStamp(resetAt))
		return
	}
	row := quotaWindowGet(accountsDir, uid, model, nowF)
	attempts := 1
	if row != nil {
		attempts = row.Attempts + 1
	}
	if attempts >= QuotaWindowMaxAttempts {
		QuotaWindowDrop(accountsDir, uid, model)
		logf("窗口探针：账号 [" + uid8 + "] 的 " + model + " 连续 " + strValue(attempts) + " 次未重置，放弃（下一次 429 会重新登记）")
		return
	}
	nextAt := nowF + QuotaWindowRetryDelay
	quotaWindowUpdate(accountsDir, uid, model, nextAt, attempts, detail, nowF)
	shown := detail
	if shown == "" {
		shown = "无详情"
	}
	logf("窗口探针：账号 [" + uid8 + "] 的 " + model + " 尚未重置（" + shown + "），" + strValue(int(QuotaWindowRetryDelay)) + " 秒后重试 (" + strValue(attempts) + "/" + strValue(QuotaWindowMaxAttempts) + ")")
}
