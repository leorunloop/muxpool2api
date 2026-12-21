package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func quotaTestDir(t *testing.T) string {
	t.Helper()
	root := "/tmp/muxpool2api-dev-data"
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatalf("创建测试根目录失败: %v", err)
	}
	dir, err := os.MkdirTemp(root, "m3-usage-")
	if err != nil {
		t.Fatalf("创建测试临时目录失败: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func quotaTestPool(t *testing.T, accountsDir string, uids ...string) *core.Pool {
	t.Helper()
	if err := os.MkdirAll(accountsDir, 0o750); err != nil {
		t.Fatalf("创建 accounts 目录失败: %v", err)
	}
	for i, uid := range uids {
		doc := fmt.Sprintf(`{"uid":%q,"nickname":%q,"realm":"intl","accessToken":"tok-%d","enabled":true,"product":"workbuddy"}`, uid, uid, i)
		if err := os.WriteFile(filepath.Join(accountsDir, fmt.Sprintf("acc%d.json", i)), []byte(doc), 0o600); err != nil {
			t.Fatalf("写账号文件失败: %v", err)
		}
	}
	pool := core.NewPool(accountsDir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	return pool
}

func quotaTestNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pricing-") {
			t.Errorf("原子写临时文件未清理: %s", entry.Name())
		}
	}
}

func TestQuotaScanRunWritesScanState(t *testing.T) {
	dir := quotaTestDir(t)
	accountsDir := filepath.Join(dir, "accounts")
	if err := os.MkdirAll(accountsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountsDir, "settings.json"), []byte(`{"quota_scan_models":["m1"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := quotaTestPool(t, accountsDir, "u1")
	now := time.Unix(1_760_000_000, 0)
	var mu sync.Mutex
	var seen []string
	sent := RunQuotaScan(context.Background(), pool, QuotaRunOptions{
		QuotaScanOptions: QuotaScanOptions{AccountsDir: accountsDir, Now: now, Limit: 10, Force: true},
		Probe: func(_ context.Context, account *core.Account, model string) (bool, float64, string) {
			mu.Lock()
			seen = append(seen, account.UID+"/"+model)
			mu.Unlock()
			return true, 0, ""
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if sent != 1 || len(seen) != 1 || seen[0] != "u1/m1" {
		t.Fatalf("RunQuotaScan sent=%d seen=%v, 期望 u1/m1 一次", sent, seen)
	}
	raw, err := os.ReadFile(filepath.Join(accountsDir, QuotaScanStateName)) //nolint:gosec // 测试固定临时目录
	if err != nil {
		t.Fatalf("读取 quota_scan.json 失败: %v", err)
	}
	var state struct {
		Version       int              `json:"version"`
		SavedAt       string           `json:"saved_at"`
		IntervalHours float64          `json:"interval_hours"`
		Scans         []map[string]any `json:"scans"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("解析 quota_scan.json 失败: %v", err)
	}
	if state.Version != 1 || state.IntervalHours != 6 || state.SavedAt == "" || len(state.Scans) != 1 {
		t.Fatalf("quota_scan.json 形态不对: %s", raw)
	}
	row := state.Scans[0]
	if row["uid"] != "u1" || row["model"] != "m1" || row["last_result"] != "ok" || row["last_scan"] != float64(now.Unix()) {
		t.Fatalf("quota_scan 扫描行不对: %v", row)
	}
	for _, key := range []string{"uid", "model", "last_scan", "next_at", "seen_at", "attempts", "last_try", "last_result", "last_detail"} {
		if _, ok := row[key]; !ok {
			t.Errorf("quota_scan 扫描行缺少字段 %q", key)
		}
	}
	quotaTestNoTempFiles(t, accountsDir)

	// 未到 6 小时周期且未 force：不应再次发送；force 才发送。
	noForce := QuotaRunOptions{QuotaScanOptions: QuotaScanOptions{AccountsDir: accountsDir, Now: now.Add(2 * time.Hour)},
		Probe: func(context.Context, *core.Account, string) (bool, float64, string) { return true, 0, "" },
		Sleep: func(context.Context, time.Duration) error { return nil }}
	if got := RunQuotaScan(context.Background(), pool, noForce); got != 0 {
		t.Fatalf("未到期扫描 sent=%d, 期望 0", got)
	}
	noForce.Force = true
	noForce.Now = now.Add(2 * time.Hour)
	if got := RunQuotaScan(context.Background(), pool, noForce); got != 1 {
		t.Fatalf("force 扫描 sent=%d, 期望 1", got)
	}
}

func TestQuotaScanThrottleRegistersWindowAndCooldown(t *testing.T) {
	dir := quotaTestDir(t)
	accountsDir := filepath.Join(dir, "accounts")
	if err := os.MkdirAll(accountsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountsDir, "settings.json"), []byte(`{"quota_scan_models":["m1"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := quotaTestPool(t, accountsDir, "u1")
	now := time.Unix(1_760_000_000, 0)
	resetAt := now.Add(30 * time.Minute)
	sent := RunQuotaScan(context.Background(), pool, QuotaRunOptions{
		QuotaScanOptions: QuotaScanOptions{AccountsDir: accountsDir, Now: now, Force: true},
		Probe: func(context.Context, *core.Account, string) (bool, float64, string) {
			return false, float64(resetAt.Unix()), "quota exhausted"
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if sent != 1 {
		t.Fatalf("RunQuotaScan sent=%d, 期望 1", sent)
	}
	if !QuotaWindowHas(accountsDir, "u1", "m1", now) {
		t.Fatal("429 且带未来 reset 的探针结果必须登记 model_windows.json")
	}
	raw, err := os.ReadFile(filepath.Join(accountsDir, QuotaWindowStateName)) //nolint:gosec // 测试固定临时目录
	if err != nil {
		t.Fatalf("读取 model_windows.json 失败: %v", err)
	}
	var win struct {
		Version int              `json:"version"`
		Windows []map[string]any `json:"windows"`
	}
	if err := json.Unmarshal(raw, &win); err != nil || win.Version != 1 || len(win.Windows) != 1 {
		t.Fatalf("model_windows.json 形态错误: %v body=%s", err, raw)
	}
	if win.Windows[0]["reset_at"] != float64(resetAt.Unix()) || win.Windows[0]["uid"] != "u1" || win.Windows[0]["model"] != "m1" {
		t.Fatalf("窗口记录不对: %v", win.Windows[0])
	}
	if remaining := pool.Get("u1").CooldownRemaining("m1", now); remaining <= 0 {
		t.Fatalf("429 窗口应给该账号模型设置冷却, remaining=%v", remaining)
	}
	if targets := QuotaScanDueTargets(pool, QuotaScanOptions{AccountsDir: accountsDir, Now: now, Force: true}); len(targets) != 0 {
		t.Fatalf("有窗口/冷却的配额线不应到点: %+v", targets)
	}
	quotaTestNoTempFiles(t, accountsDir)
}

func TestQuotaWindowFileAndSettings(t *testing.T) {
	dir := quotaTestDir(t)
	rawSettings := `{"quota_scan_models":"m1, m2; m1\nm3","window_probe":false}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(rawSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	gotModels := QuotaScanModels(dir)
	if strings.Join(gotModels, ",") != "m1,m2,m3" {
		t.Fatalf("quota_scan_models 解析 = %v, 期望 [m1 m2 m3]", gotModels)
	}
	if QuotaWindowProbeEnabled(dir) {
		t.Fatal("window_probe=false 应关闭窗口探针")
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"window_probe":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !QuotaWindowProbeEnabled(dir) {
		t.Fatal("window_probe=true 应开启窗口探针")
	}
	now := time.Now()
	resetAt := now.Add(time.Hour)
	if !QuotaWindowSchedule(dir, "u1", "m1", float64(resetAt.Unix()), now, false, 0) {
		t.Fatal("QuotaWindowSchedule 写入失败")
	}
	if !QuotaWindowHas(dir, "u1", "m1", now) {
		t.Fatal("刚写入的窗口应可见")
	}
	if !QuotaWindowSchedule(dir, "u1", "m1", float64(resetAt.Unix()), now, true, float64(now.Add(2*time.Minute).Unix())) {
		t.Fatal("同 reset 的 cap 更新失败")
	}
	raw, err := os.ReadFile(filepath.Join(dir, QuotaWindowStateName)) //nolint:gosec // 测试固定临时目录
	if err != nil {
		t.Fatalf("读取 model_windows.json 失败: %v", err)
	}
	var state struct {
		Version int              `json:"version"`
		SavedAt string           `json:"saved_at"`
		Windows []map[string]any `json:"windows"`
	}
	if err := json.Unmarshal(raw, &state); err != nil || state.Version != 1 || state.SavedAt == "" || len(state.Windows) != 1 {
		t.Fatalf("model_windows.json 形态错误: %v body=%s", err, raw)
	}
	row := state.Windows[0]
	if row["uid"] != "u1" || row["model"] != "m1" || row["reset_at"] != float64(resetAt.Unix()) || row["cap"] != true {
		t.Fatalf("窗口记录不对: %v", row)
	}
	for _, key := range []string{"uid", "model", "reset_at", "attempts", "last_try", "last_result", "cap", "cap_at"} {
		if _, ok := row[key]; !ok {
			t.Errorf("窗口记录缺少字段 %q", key)
		}
	}
	if state.SavedAt == "" {
		t.Fatal("saved_at 不应为空")
	}
	quotaTestNoTempFiles(t, dir)
	if !QuotaWindowDrop(dir, "u1", "m1") {
		t.Fatal("QuotaWindowDrop 未删除窗口")
	}
	if QuotaWindowHas(dir, "u1", "m1", now) {
		t.Fatal("删除后的窗口仍存在")
	}
}

func TestCreditsSweepGapParsing(t *testing.T) {
	cases := []struct {
		raw    string
		lo, hi time.Duration
	}{
		{"", 800 * time.Millisecond, 1200 * time.Millisecond},
		{"50-20", 20 * time.Millisecond, 50 * time.Millisecond},
		{"1200", 1200 * time.Millisecond, 1200 * time.Millisecond},
		{"-7", 800 * time.Millisecond, 1200 * time.Millisecond},
		{"0--5", 0, 0},
		{"not-a-number", 800 * time.Millisecond, 1200 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Setenv("MUXPOOL2API_CREDITS_SWEEP_GAP_MS", tc.raw)
			lo, hi := CreditsSweepGap()
			if lo != tc.lo || hi != tc.hi {
				t.Fatalf("CreditsSweepGap(%q) = %v..%v, 期望 %v..%v", tc.raw, lo, hi, tc.lo, tc.hi)
			}
		})
	}
}

func TestSweepAccountCreditsConcurrencyAndOrder(t *testing.T) {
	accounts := make([]*core.Account, 0, 6)
	for i := 0; i < 6; i++ {
		account, err := core.AccountFromJSON([]byte(fmt.Sprintf(`{"uid":"u%d","realm":"intl","accessToken":"t%d","enabled":true,"product":"workbuddy"}`, i, i)))
		if err != nil {
			t.Fatalf("构造账号失败: %v", err)
		}
		accounts = append(accounts, account)
	}
	var current, peak int32
	gate := make(chan struct{})
	var once sync.Once
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fetch := func(ctx context.Context, account *core.Account) map[string]any {
		now := atomic.AddInt32(&current, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if now <= old || atomic.CompareAndSwapInt32(&peak, old, now) {
				break
			}
		}
		if now == 2 {
			once.Do(func() { close(gate) })
		}
		select {
		case <-gate:
		case <-ctx.Done():
			atomic.AddInt32(&current, -1)
			return map[string]any{"ok": false, "error": ctx.Err().Error()}
		}
		time.Sleep(5 * time.Millisecond)
		atomic.AddInt32(&current, -1)
		return map[string]any{"ok": true}
	}
	results := SweepAccountCredits(ctx, accounts, CreditSweepOptions{Fetch: fetch, Concurrency: 2})
	if ctx.Err() != nil {
		t.Fatalf("并发 sweep 超时: %v", ctx.Err())
	}
	if len(results) != len(accounts) {
		t.Fatalf("结果数 = %d, 期望 %d", len(results), len(accounts))
	}
	for i, result := range results {
		if result["uid"] != fmt.Sprintf("u%d", i) || result["ok"] != true {
			t.Errorf("结果[%d] = %v, 应保持输入顺序且成功", i, result)
		}
	}
	if got := atomic.LoadInt32(&peak); got != 2 {
		t.Fatalf("最大并发 = %d, 期望受 SetLimit 限制为 2", got)
	}
}

func TestSweepAccountCreditsPacedAndPanicsAreIsolated(t *testing.T) {
	t.Setenv("MUXPOOL2API_CREDITS_SWEEP_GAP_MS", "30-30")
	accounts := make([]*core.Account, 0, 4)
	for i := 0; i < 4; i++ {
		account, err := core.AccountFromJSON([]byte(fmt.Sprintf(`{"uid":"u%d","realm":"intl","accessToken":"t%d","enabled":true,"product":"workbuddy"}`, i, i)))
		if err != nil {
			t.Fatalf("构造账号失败: %v", err)
		}
		accounts = append(accounts, account)
	}
	var mu sync.Mutex
	var starts []time.Time
	fetch := func(_ context.Context, account *core.Account) (result map[string]any) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		if account.UID == "u1" {
			panic("mock panic")
		}
		return map[string]any{"ok": true}
	}
	results := SweepAccountCredits(context.Background(), accounts, CreditSweepOptions{Fetch: fetch, Paced: true, Concurrency: 4})
	if len(results) != 4 {
		t.Fatalf("结果数 = %d, 期望 4", len(results))
	}
	if results[1]["ok"] != false || !strings.Contains(fmt.Sprint(results[1]["error"]), "mock panic") {
		t.Fatalf("单账号 panic 应变成该账号失败结果: %v", results[1])
	}
	if results[0]["ok"] != true || results[2]["ok"] != true || results[3]["ok"] != true {
		t.Fatalf("其他账号不应受 panic 影响: %v", results)
	}
	mu.Lock()
	sorted := append([]time.Time(nil), starts...)
	mu.Unlock()
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	if len(sorted) != 4 {
		t.Fatalf("启动时间点数 = %d", len(sorted))
	}
	for i := 1; i < len(sorted); i++ {
		if gap := sorted[i].Sub(sorted[i-1]); gap < 25*time.Millisecond {
			t.Fatalf("第 %d 个启动间隔 = %v, 应受 MUXPOOL2API_CREDITS_SWEEP_GAP_MS 节流", i, gap)
		}
	}
}
