package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// 对齐 现有实现 的轮询配额线状态。
const (
	QuotaScanStateName   = "quota_scan.json"
	QuotaScanStateVer    = 1
	QuotaScanInterval    = 6 * 3600.0
	QuotaScanRetryDelay  = 15 * 60.0
	QuotaScanMaxAttempts = 6
	QuotaScanFirstDelay  = 5.0
	QuotaScanFirstStep   = 15.0
	QuotaScanFirstMax    = 3600.0
	QuotaScanBatchLimit  = 6
	QuotaScanGap         = 400 * time.Millisecond
	QuotaScanMaxAge      = 30 * 86400.0
)

// quotaScanRow 是 quota_scan.json 中一条「账号 × 模型」记录。
// 字段顺序保持与 Python dict 的写入顺序一致。
type quotaScanRow struct {
	UID        string  `json:"uid"`
	Model      string  `json:"model"`
	LastScan   float64 `json:"last_scan"`
	NextAt     float64 `json:"next_at"`
	SeenAt     float64 `json:"seen_at"`
	Attempts   int     `json:"attempts"`
	LastTry    float64 `json:"last_try"`
	LastResult string  `json:"last_result"`
	LastDetail string  `json:"last_detail"`
}

type quotaScanState struct {
	Version       int             `json:"version"`
	SavedAt       string          `json:"saved_at"`
	IntervalHours float64         `json:"interval_hours"`
	Scans         []*quotaScanRow `json:"scans"`
}

// quotaScanLocks 串行化同一 accounts 目录的状态读写；不同目录互不影响。
var quotaScanLocks sync.Map // map[string]*sync.Mutex

func quotaScanLock(dir string) *sync.Mutex {
	value, _ := quotaScanLocks.LoadOrStore(dir, &sync.Mutex{})
	return value.(*sync.Mutex)
}

// quotaScanRunLocks 实现 Python run_due 的「同一时刻只允许一轮」。
var quotaScanRunLocks sync.Map // map[string]*sync.Mutex

func quotaSeconds(t time.Time) float64 {
	if t.IsZero() {
		t = time.Now()
	}
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}

func quotaLocalStamp(seconds float64) string {
	return time.Unix(0, int64(math.Round(seconds*1e9))).In(time.Local).Format("2006-01-02 15:04:05")
}

func quotaTruncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func quotaScanPath(accountsDir string) string {
	return filepath.Join(accountsDir, QuotaScanStateName)
}

// quotaScanFromAny 把磁盘 JSON 转成状态行，并执行 Python _prune 的清洗。
func quotaScanFromAny(raw any, now float64) []*quotaScanRow {
	var stored any
	switch value := raw.(type) {
	case []any:
		stored = value
	case map[string]any:
		stored = value["scans"]
	}
	rows := make([]*quotaScanRow, 0)
	appendRow := func(item any) {
		if item == nil {
			return
		}
		obj, ok := item.(map[string]any)
		if !ok {
			return
		}
		uid := strValue(obj["uid"])
		model := strValue(obj["model"])
		if uid == "" || model == "" {
			return
		}
		lastScan, _ := creditNumber(obj["last_scan"])
		nextAt, _ := creditNumber(obj["next_at"])
		seenAt, _ := creditNumber(obj["seen_at"])
		lastTry, _ := creditNumber(obj["last_try"])
		attemptsValue, _ := creditNumber(obj["attempts"])
		stamp := lastTry
		if stamp == 0 {
			stamp = seenAt
		}
		if stamp > 0 && stamp < now-QuotaScanMaxAge {
			return
		}
		rows = append(rows, &quotaScanRow{
			UID:        uid,
			Model:      model,
			LastScan:   lastScan,
			NextAt:     nextAt,
			SeenAt:     seenAt,
			Attempts:   int(attemptsValue),
			LastTry:    lastTry,
			LastResult: quotaTruncateRunes(strValue(obj["last_result"]), 40),
			LastDetail: quotaTruncateRunes(strValue(obj["last_detail"]), 200),
		})
	}

	switch value := stored.(type) {
	case []any:
		for _, item := range value {
			appendRow(item)
		}
	case map[string]any:
		// Python dict 保留插入顺序；map 没有顺序，按 key 排序得到确定结果。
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

// quotaLoadScans 从磁盘读状态。调用方必须持有 quotaScanLock。
//
// 与 Python 的进程内按目录缓存不同，这里每次从磁盘重建；这样多个 accounts
// 目录、重启与手工修改文件都看到同一份事实。所有修改仍由目录锁串行化。
func quotaLoadScans(accountsDir string, now float64) []*quotaScanRow {
	raw, err := os.ReadFile(quotaScanPath(accountsDir))
	if err != nil {
		return []*quotaScanRow{}
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return []*quotaScanRow{}
	}
	return quotaScanFromAny(parsed, now)
}

func quotaSaveScans(accountsDir string, rows []*quotaScanRow) bool {
	payload := quotaScanState{
		Version:       QuotaScanStateVer,
		SavedAt:       time.Now().In(time.Local).Format("2006-01-02 15:04:05"),
		IntervalHours: QuotaScanInterval / 3600.0,
		Scans:         rows,
	}
	if payload.Scans == nil {
		payload.Scans = []*quotaScanRow{}
	}
	encoded, err := marshalNoEscape(payload, "  ")
	if err != nil {
		return false
	}
	return WriteFileAtomic(quotaScanPath(accountsDir), append(encoded, '\n')) == nil
}

func quotaScanKey(uid, model string) string { return uid + "\x00" + model }

func quotaScanFind(rows []*quotaScanRow, uid, model string) (*quotaScanRow, int) {
	for i, row := range rows {
		if row.UID == uid && row.Model == model {
			return row, i
		}
	}
	return nil, -1
}

func quotaScanNewRow(uid, model string, now float64) *quotaScanRow {
	return &quotaScanRow{UID: uid, Model: model, SeenAt: now}
}

func quotaScanDueAt(row *quotaScanRow) float64 {
	base := 0.0
	if row.LastScan != 0 {
		base = row.LastScan + QuotaScanInterval
	}
	return math.Max(base, row.NextAt)
}

// quotaScanSeed 为未登记组合建立占位，并把首次查询按 5s、20s、35s…排开。
func quotaScanSeed(rows []*quotaScanRow, wanted []QuotaTarget, now float64) ([]*quotaScanRow, bool) {
	delay := QuotaScanFirstDelay
	changed := false
	for _, target := range wanted {
		uid := target.Account.UID
		if _, idx := quotaScanFind(rows, uid, target.Model); idx >= 0 {
			continue
		}
		row := quotaScanNewRow(uid, target.Model, now)
		row.NextAt = now + delay
		rows = append(rows, row)
		changed = true
		delay = math.Min(delay+QuotaScanFirstStep, QuotaScanFirstMax)
	}
	return rows, changed
}

// QuotaScanOptions 是选取本轮应查配额线的输入。
type QuotaScanOptions struct {
	AccountsDir string
	Now         time.Time
	Limit       int
	Force       bool
}

// QuotaTarget 是一条待查询的「账号 × 模型」配额线。
type QuotaTarget struct {
	Account *core.Account
	Model   string
}

// QuotaScanDueTargets 返回本轮该查的配额线，按应查时刻、模型升序。
//
// 过滤顺序按当前规范：未观察的模型、不在池中的账号、已有 429 窗口记录、
// 账号正在冷却、未到下次查询时刻（force 只跳过最后这一条）。
func QuotaScanDueTargets(pool *core.Pool, opts QuotaScanOptions) []QuotaTarget {
	if pool == nil {
		return []QuotaTarget{}
	}
	accountsDir := opts.AccountsDir
	if accountsDir == "" {
		accountsDir = pool.Dir()
	}
	if accountsDir == "" {
		return []QuotaTarget{}
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowF := quotaSeconds(now)
	models := QuotaScanModels(accountsDir)
	if len(models) == 0 {
		return []QuotaTarget{}
	}
	watched := make(map[string]struct{}, len(models))
	for _, model := range models {
		watched[model] = struct{}{}
	}

	poolAccounts := make([]*core.Account, 0)
	for _, account := range pool.Accounts() {
		if account != nil && account.Enabled && account.AccessToken != "" {
			poolAccounts = append(poolAccounts, account)
		}
	}
	if len(poolAccounts) == 0 {
		return []QuotaTarget{}
	}

	// Python 的顺序：模型在外层、账号在内层。
	wanted := make([]QuotaTarget, 0, len(models)*len(poolAccounts))
	for _, model := range models {
		for _, account := range poolAccounts {
			wanted = append(wanted, QuotaTarget{Account: account, Model: model})
		}
	}

	lock := quotaScanLock(accountsDir)
	lock.Lock()
	rows := quotaLoadScans(accountsDir, nowF)
	rows, seeded := quotaScanSeed(rows, wanted, nowF)
	if seeded {
		// Python 的占位先留在进程内，真正记录时才落盘。Go 不缓存整份状态，
		// 所以这里立即持久化，否则首次排队的错峰起点会在每次轮询时被重置。
		quotaSaveScans(accountsDir, rows)
	}
	lock.Unlock()

	byUID := make(map[string]*core.Account, len(poolAccounts))
	for _, account := range poolAccounts {
		if _, exists := byUID[account.UID]; !exists {
			byUID[account.UID] = account
		}
	}

	type candidate struct {
		due     float64
		account *core.Account
		model   string
	}
	candidates := make([]candidate, 0)
	for _, row := range rows {
		if _, ok := watched[row.Model]; !ok {
			continue
		}
		account := byUID[row.UID]
		if account == nil {
			continue
		}
		if QuotaWindowHas(accountsDir, account.UID, row.Model, now) {
			continue
		}
		if account.CooldownRemaining(row.Model, now) > 0 {
			continue
		}
		due := quotaScanDueAt(row)
		if !opts.Force && nowF < due {
			continue
		}
		candidates = append(candidates, candidate{due: due, account: account, model: row.Model})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].due != candidates[j].due {
			return candidates[i].due < candidates[j].due
		}
		return candidates[i].model < candidates[j].model
	})

	limit := opts.Limit
	if limit == 0 {
		limit = QuotaScanBatchLimit
	}
	if limit < 1 {
		limit = 1
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	out := make([]QuotaTarget, 0, len(candidates))
	for _, item := range candidates {
		out = append(out, QuotaTarget{Account: item.account, Model: item.model})
	}
	return out
}

// QuotaProbeFunc 向一条配额线发一次最小请求；返回是否成功、429 重置时刻与详情。
type QuotaProbeFunc func(ctx context.Context, account *core.Account, model string) (bool, float64, string)

// QuotaRunOptions 是扫描一轮所需的依赖。Probe 通常调用真实上游；测试可用替身。
type QuotaRunOptions struct {
	QuotaScanOptions
	Probe   QuotaProbeFunc
	Refresh func(ctx context.Context, account *core.Account) error
	Log     func(message string)
	Sleep   func(ctx context.Context, duration time.Duration) error
}

// RunQuotaScan 查询本轮到点的配额线，返回实际发出的请求数。
//
// 与 Python 一样非阻塞重入：同一账户目录已有一轮在跑时直接返回 0。成功请求
// 推进 last_scan；429 且带未来重置时刻的会登记窗口并设置模型冷却；其余错误
// 15 分钟后重试，连续失败达到上限则推迟到下一个周期。
func RunQuotaScan(ctx context.Context, pool *core.Pool, opts QuotaRunOptions) int {
	if pool == nil {
		return 0
	}
	accountsDir := opts.AccountsDir
	if accountsDir == "" {
		accountsDir = pool.Dir()
	}
	if accountsDir == "" {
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

	runLock := quotaScanRunLock(accountsDir)
	if !runLock.TryLock() {
		return 0
	}
	defer runLock.Unlock()

	stamp := opts.Now
	if stamp.IsZero() {
		stamp = time.Now()
	}
	nowF := quotaSeconds(stamp)
	targets := QuotaScanDueTargets(pool, QuotaScanOptions{
		AccountsDir: accountsDir, Now: stamp, Limit: opts.Limit, Force: opts.Force,
	})
	sent := 0
	for _, target := range targets {
		sent++
		account := target.Account
		model := target.Model
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					uid8 := account.UID
					if runes := []rune(uid8); len(runes) > 8 {
						uid8 = string(runes[:8])
					}
					logf("额度查询：账号 [" + uid8 + "] 的 " + model + " 执行异常: " + strValue(recovered))
				}
			}()
			quotaScanOne(ctx, accountsDir, account, model, opts, logf, nowF)
		}()
		_ = sleeper(ctx, QuotaScanGap)
	}
	return sent
}

func quotaScanRunLock(dir string) *sync.Mutex {
	value, _ := quotaScanRunLocks.LoadOrStore(dir, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func quotaUID8(uid string) string {
	runes := []rune(uid)
	if len(runes) > 8 {
		return string(runes[:8])
	}
	return uid
}

func quotaScanRefresh(ctx context.Context, account *core.Account, opts QuotaRunOptions, nowF float64) {
	expires := account.ExpiresAt
	if expires == 0 {
		expires = core.JWTExp(account.AccessToken)
	}
	if expires > 0 && float64(expires)-nowF < 120 && opts.Refresh != nil {
		_ = opts.Refresh(ctx, account)
	}
}

func quotaScanProbe(ctx context.Context, account *core.Account, model string, probe QuotaProbeFunc) (ok bool, resetAt float64, detail string) {
	if probe == nil {
		return false, 0, "未配置配额探针"
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			ok, resetAt, detail = false, 0, quotaTruncateRunes(strValue(recovered), 200)
		}
	}()
	ok, resetAt, detail = probe(ctx, account, model)
	return ok, resetAt, detail
}

func quotaScanOne(ctx context.Context, accountsDir string, account *core.Account, model string, opts QuotaRunOptions, logf func(string), nowF float64) string {
	uid := account.UID
	uid8 := quotaUID8(uid)
	quotaScanRefresh(ctx, account, opts, nowF)

	ok, resetAt, detail := quotaScanProbe(ctx, account, model, opts.Probe)
	if ok {
		// clear_model_cooldown(model)：把该模型冷却置为过去；账号级冷却不动。
		account.SetCooldown(model, time.Unix(0, 0))
		quotaScanRecord(accountsDir, uid, model, nowF, &nowF, 0, intPtr(0), "ok", "")
		logf("✓ 额度查询：账号 [" + uid8 + "] 的 " + model + " 正常（未达限额）")
		return "ok"
	}

	lock := quotaScanLock(accountsDir)
	lock.Lock()
	rows := quotaLoadScans(accountsDir, nowF)
	row, _ := quotaScanFind(rows, uid, model)
	attempts := 0
	if row != nil {
		attempts = row.Attempts
	}
	lock.Unlock()

	if resetAt > 0 && resetAt > nowF+5 {
		until := time.Unix(0, int64(math.Round(resetAt*1e9)))
		if wait := resetAt - nowF; wait < 1 {
			wait = 1
		}
		account.SetLastError("HTTP 429 (model throttled)")
		account.SetCooldown(model, until)
		scheduled := false
		func() {
			defer func() { _ = recover() }()
			scheduled = QuotaWindowSchedule(accountsDir, uid, model, resetAt, time.Unix(0, int64(math.Round(nowF*1e9))), false, 0)
		}()
		zero := 0
		quotaScanRecord(accountsDir, uid, model, nowF, &nowF, 0, &zero, "throttled", detail)
		if scheduled {
			logf("额度查询：账号 [" + uid8 + "] 的 " + model + " 已达限额，已登记窗口（" + quotaLocalStamp(resetAt) + " 到点）")
		} else {
			logf("额度查询：账号 [" + uid8 + "] 的 " + model + " 已达限额，冷却至 " + quotaLocalStamp(resetAt))
		}
		return "throttled"
	}

	attempts++
	result := "error"
	if strings.Contains(detail, "429") {
		result = "throttled"
	}
	if attempts >= QuotaScanMaxAttempts {
		zero := 0
		quotaScanRecord(accountsDir, uid, model, nowF, &nowF, 0, &zero, result, detail)
		shown := detail
		if shown == "" {
			shown = "无详情"
		}
		logf("额度查询：账号 [" + uid8 + "] 的 " + model + " 连续 " + strValue(attempts) + " 次失败，推迟到下一个周期（" + shown + "）")
		return result
	}
	next := nowF + QuotaScanRetryDelay
	quotaScanRecord(accountsDir, uid, model, nowF, nil, next, &attempts, result, detail)
	shown := detail
	if shown == "" {
		shown = "无详情"
	}
	logf("额度查询：账号 [" + uid8 + "] 的 " + model + " 未完成检查（" + shown + "），" + strValue(int(QuotaScanRetryDelay)) + " 秒后重试 (" + strValue(attempts) + "/" + strValue(QuotaScanMaxAttempts) + ")")
	return result
}

func intPtr(v int) *int { return &v }

// quotaScanRecord 写回一条记录。lastScan 为 nil 表示本次不算「查过」。
func quotaScanRecord(accountsDir, uid, model string, now float64, lastScan *float64, nextAt float64, attempts *int, result, detail string) *quotaScanRow {
	lock := quotaScanLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadScans(accountsDir, now)
	row, idx := quotaScanFind(rows, uid, model)
	if row == nil {
		row = quotaScanNewRow(uid, model, now)
		idx = -1
	}
	if lastScan != nil && *lastScan != 0 {
		if *lastScan > row.LastScan {
			row.LastScan = *lastScan
		}
	}
	row.NextAt = nextAt
	if attempts != nil {
		row.Attempts = *attempts
	}
	row.LastTry = now
	row.LastResult = quotaTruncateRunes(result, 40)
	row.LastDetail = quotaTruncateRunes(detail, 200)
	if idx >= 0 {
		rows[idx] = row
	} else {
		rows = append(rows, row)
	}
	quotaSaveScans(accountsDir, rows)
	return row
}

// QuotaScanSnapshot 返回按应查时刻升序的只读快照（最多 limit 条，默认 20）。
func QuotaScanSnapshot(accountsDir string, now time.Time, limit int) []map[string]any {
	if accountsDir == "" {
		return []map[string]any{}
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowF := quotaSeconds(now)
	lock := quotaScanLock(accountsDir)
	lock.Lock()
	rows := quotaLoadScans(accountsDir, nowF)
	copies := make([]quotaScanRow, 0, len(rows))
	for _, row := range rows {
		copies = append(copies, *row)
	}
	lock.Unlock()

	models := QuotaScanModels(accountsDir)
	watched := make(map[string]struct{}, len(models))
	for _, model := range models {
		watched[model] = struct{}{}
	}
	out := make([]map[string]any, 0, len(copies))
	for i := range copies {
		row := &copies[i]
		due := quotaScanDueAt(row)
		_, isWatched := watched[row.Model]
		dueIn := int(due - nowF)
		if dueIn < 0 {
			dueIn = 0
		}
		out = append(out, map[string]any{
			"uid":         row.UID,
			"uid8":        quotaUID8(row.UID),
			"model":       row.Model,
			"watched":     isWatched,
			"pending":     QuotaWindowHas(accountsDir, row.UID, row.Model, now),
			"last_scan":   row.LastScan,
			"last_result": row.LastResult,
			"last_detail": row.LastDetail,
			"due_in":      dueIn,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, _ := out[i]["due_in"].(int)
		dj, _ := out[j]["due_in"].(int)
		if di != dj {
			return di < dj
		}
		mi, _ := out[i]["model"].(string)
		mj, _ := out[j]["model"].(string)
		if mi != mj {
			return mi < mj
		}
		ui, _ := out[i]["uid"].(string)
		uj, _ := out[j]["uid"].(string)
		return ui < uj
	})
	if limit == 0 {
		limit = 20
	}
	if limit < 1 {
		limit = 1
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// QuotaScanDrop 撤销一条观察记录，存在并移除时返回 true。
func QuotaScanDrop(accountsDir, uid, model string) bool {
	if accountsDir == "" {
		return false
	}
	nowF := quotaSeconds(time.Now())
	lock := quotaScanLock(accountsDir)
	lock.Lock()
	defer lock.Unlock()
	rows := quotaLoadScans(accountsDir, nowF)
	_, idx := quotaScanFind(rows, uid, model)
	if idx < 0 {
		return false
	}
	rows = append(rows[:idx], rows[idx+1:]...)
	quotaSaveScans(accountsDir, rows)
	return true
}
