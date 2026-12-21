package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestPool 构造一个已加载的账号池，账号按给定 uid 顺序写入磁盘。
func newTestPool(t *testing.T, accounts ...*Account) *Pool {
	t.Helper()
	dir := t.TempDir()
	for _, acc := range accounts {
		if err := acc.Save(dir); err != nil {
			t.Fatalf("写入账号失败: %v", err)
		}
	}
	pool := NewPool(dir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	return pool
}

func testAccount(uid, realm string) *Account {
	return &Account{
		UID:         uid,
		Realm:       realm,
		Nickname:    uid,
		Source:      "oauth",
		Product:     "workbuddy",
		Enabled:     true,
		AccessToken: "token-" + uid,
		Weight:      1,
	}
}

func TestPoolLoadIgnoresNonAccountFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"settings.json", "active_realm.json", "model_windows.json", "quota_scan.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"not":"an account"}`), 0o600); err != nil {
			t.Fatalf("写入 %s 失败: %v", name, err)
		}
	}
	acc := testAccount("uid-1", "intl")
	if err := acc.Save(dir); err != nil {
		t.Fatalf("写入账号失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("写入杂项失败: %v", err)
	}

	pool := NewPool(dir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	if pool.Len() != 1 {
		t.Fatalf("应只加载 1 个账号，实际 %d", pool.Len())
	}
	if got := pool.Get("uid-1"); got == nil || got.UID != "uid-1" {
		t.Fatalf("账号未加载: %+v", got)
	}
}

func TestPickFiltersRealmExcludeAndAllowed(t *testing.T) {
	intl := testAccount("uid-intl", "intl")
	cn := testAccount("uid-cn", "cn")
	pool := newTestPool(t, intl, cn)

	picked := pool.Pick(PickOptions{Realm: "cn"})
	if picked == nil || picked.UID != "uid-cn" {
		t.Fatalf("realm 过滤失败: %+v", picked)
	}

	picked = pool.Pick(PickOptions{Realm: "intl", Exclude: map[string]bool{"uid-intl": true}})
	if picked != nil {
		t.Fatalf("排除后 intl 已无可用账号，实际选中 %s", picked.UID)
	}

	picked = pool.Pick(PickOptions{Allowed: map[string]bool{"uid-cn": true}})
	if picked == nil || picked.UID != "uid-cn" {
		t.Fatalf("白名单过滤失败: %+v", picked)
	}

	disabled := testAccount("uid-off", "intl")
	disabled.Enabled = false
	pool2 := newTestPool(t, disabled)
	if got := pool2.Pick(PickOptions{}); got != nil {
		t.Fatalf("禁用账号不应被选中: %s", got.UID)
	}
	if pool2.ReadyCount(PickOptions{}) != 0 {
		t.Fatal("禁用账号不应计入 ready")
	}
}

func TestPickWeightedProportionalWithoutStarvation(t *testing.T) {
	heavy := testAccount("uid-heavy", "intl")
	heavy.Weight = 2
	light := testAccount("uid-light", "intl")
	light.Weight = 1
	pool := newTestPool(t, heavy, light)

	// 全池平滑加权轮询：×2 与 ×1 严格按 2:1 交替分流，不饿死 ×1。
	counts := map[string]int{}
	for i := 0; i < 9; i++ {
		acc := pool.Pick(PickOptions{})
		if acc == nil {
			t.Fatal("应能选中账号")
		}
		counts[acc.UID]++
	}
	if counts["uid-heavy"] != 6 || counts["uid-light"] != 3 {
		t.Fatalf("×2 与 ×1 应按 2:1 平滑分摊，实际 %v", counts)
	}

	// 同权重账号平滑分担，不搞先后站队。
	peer := testAccount("uid-peer", "intl")
	peer.Weight = 90
	pool2 := newTestPool(t, heavy2(), peer)
	counts2 := map[string]int{}
	for i := 0; i < 20; i++ {
		acc := pool2.Pick(PickOptions{})
		if acc == nil {
			t.Fatal("应能选中账号")
		}
		counts2[acc.UID]++
	}
	if counts2["uid-heavy"] < 8 || counts2["uid-peer"] < 8 {
		t.Fatalf("同权重账号应平滑分担，实际 %v", counts2)
	}
}

func TestPickGlobalExpiringTierBeatsManualWeightAndUsesIntegerDays(t *testing.T) {
	day5Low := testAccount("uid-5d-w1", "cn")
	day5Low.Weight = 1
	day5High := testAccount("uid-5d-w2", "cn")
	day5High.Weight = 2
	day6High := testAccount("uid-6d-w2", "cn")
	day6High.Weight = 2

	pool := newTestPool(t, day5Low, day5High, day6High)
	pool.SetGlobalExpiringFirst(true)
	pool.Get("uid-5d-w1").SetExpiringCredit(7, 5.2, 3000)
	pool.Get("uid-5d-w2").SetExpiringCredit(7, 5.8, 3000)
	pool.Get("uid-6d-w2").SetExpiringCredit(7, 6.1, 3000)

	counts := map[string]int{}
	for i := 0; i < 12; i++ {
		acc := pool.Pick(PickOptions{Realm: "cn"})
		if acc == nil {
			t.Fatal("应能选中账号")
		}
		counts[acc.UID]++
	}
	if counts["uid-6d-w2"] != 0 {
		t.Fatalf("剩 6 天的 ×2 账号不应抢占剩 5 天的梯队，实际 %v", counts)
	}
	if counts["uid-5d-w2"] <= counts["uid-5d-w1"] || counts["uid-5d-w1"] == 0 {
		t.Fatalf("同为剩 5 天梯队内应按权重平滑分流，实际 %v", counts)
	}
}

func TestPoolLoadHydratesExpiringFromCredits(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	dir := t.TempDir()
	acc := testAccount("uid-hydrated", "cn")
	acc.Credits = map[string]any{
		"remain": 3000.0,
		"packages": []any{
			map[string]any{
				"remain":      3000.0,
				"expire_time": now.Add(5*24*time.Hour + 6*time.Hour).Format("2006-01-02 15:04:05"),
				"days_left":   9.0,
				"is_expired":  false,
				"no_expiry":   false,
			},
		},
	}
	if err := acc.Save(dir); err != nil {
		t.Fatalf("保存账号失败: %v", err)
	}

	pool := NewPool(dir)
	pool.SetClock(func() time.Time { return now })
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	loaded := pool.Get("uid-hydrated")
	days, ok := loaded.SoonestExpiringDays()
	if !ok {
		t.Fatal("Pool.Load 应从持久化 Credits 回填临期天数")
	}
	if int(days) != 5 {
		t.Fatalf("按 expire_time 现场计算剩余天数应为 5.x，实际 %.2f", days)
	}
	if loaded.ExpiringWindowDays() != DefaultExpiringWindowDays {
		t.Fatalf("回填临期窗口应为默认值 %d，实际 %d", DefaultExpiringWindowDays, loaded.ExpiringWindowDays())
	}
}

func TestPickForSessionWarmAffinityRespectsExpiringTier(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	u5 := testAccount("uid-5d", "cn")
	u6 := testAccount("uid-6d", "cn")
	u6.Weight = 2
	pool := newTestPool(t, u5, u6)
	pool.SetClock(func() time.Time { return now })
	pool.Affinity().SetClock(func() time.Time { return now })
	pool.SetGlobalExpiringFirst(true)

	// 初始阶段仅 u6 有 6 天临期数据，L1/L3 预热在 u6 上。
	pool.Get("uid-6d").SetExpiringCredit(7, 6.2, 3000)
	opt := PickOptions{Realm: "cn", Model: "deepseek-v4.1-flash", PreferWarm: true}
	if first := pool.PickForSession("sess-old", opt); first == nil || first.UID != "uid-6d" {
		t.Fatalf("预期初始命中 uid-6d，实际 %v", first)
	}

	// 随后 u5 刷新出 5 天临期数据：活跃会话 sess-old 仍保缓存粘在 u6，新会话应立刻切到 u5。
	pool.Get("uid-5d").SetExpiringCredit(7, 5.1, 3000)
	if keep := pool.PickForSession("sess-old", opt); keep == nil || keep.UID != "uid-6d" {
		t.Fatalf("L1 活跃会话应保持在 uid-6d 保护缓存，实际 %v", keep)
	}
	if fresh := pool.PickForSession("sess-new", opt); fresh == nil || fresh.UID != "uid-5d" {
		t.Fatalf("新会话不应被旧 6 天热号劫持，应切到 uid-5d，实际 %v", fresh)
	}
}

// heavy2 返回一个与 heavy 同权重的新账号（避免复用同一个指针导致状态串味）。
func heavy2() *Account {
	acc := testAccount("uid-heavy", "intl")
	acc.Weight = 90
	return acc
}

func TestRotateCoversAllAccounts(t *testing.T) {
	accounts := []*Account{
		testAccount("uid-a", "intl"),
		testAccount("uid-b", "intl"),
		testAccount("uid-c", "intl"),
		testAccount("uid-d", "intl"),
	}
	pool := newTestPool(t, accounts...)
	counts := map[string]int{}
	for i := 0; i < 8; i++ {
		acc := pool.Pick(PickOptions{})
		if acc == nil {
			t.Fatal("应能选中账号")
		}
		counts[acc.UID]++
	}
	for _, uid := range []string{"uid-a", "uid-b", "uid-c", "uid-d"} {
		if counts[uid] != 2 {
			t.Fatalf("8 次轮询应每个账号各 2 次，实际 %v", counts)
		}
	}
}

func TestPickForSessionSticksToRecentAccount(t *testing.T) {
	a := testAccount("uid-a", "intl")
	b := testAccount("uid-b", "intl")
	pool := newTestPool(t, a, b)

	first := pool.PickForSession("sess-1", PickOptions{})
	if first == nil {
		t.Fatal("首次应选中账号")
	}
	for i := 0; i < 5; i++ {
		again := pool.PickForSession("sess-1", PickOptions{})
		if again == nil || again.UID != first.UID {
			t.Fatalf("同一会话应粘在同一账号上，首次 %s 第 %d 次 %v", first.UID, i+1, again)
		}
	}
	// 另一会话不应被上一会话的绑定影响（在没有任何绑定前，走池子偏好）。
	other := pool.PickForSession("sess-2", PickOptions{})
	if other == nil {
		t.Fatal("另一会话应能选中账号")
	}
}

func TestPickForSessionDemoteFallsBack(t *testing.T) {
	a := testAccount("uid-a", "intl")
	b := testAccount("uid-b", "intl")
	pool := newTestPool(t, a, b)

	first := pool.PickForSession("sess-1", PickOptions{})
	if first == nil {
		t.Fatal("首次应选中账号")
	}
	pool.Affinity().Demote("sess-1", first.UID)
	// 上一个账号被 Demote 后（仍可能有其它历史），下一次选择不应与它冲突。
	next := pool.PickForSession("sess-1", PickOptions{Exclude: map[string]bool{first.UID: true}})
	if next == nil {
		t.Fatal("排除失败账号后应仍有可用账号")
	}
	if next.UID == first.UID {
		t.Fatalf("被排除的账号不应再次被选中: %s", next.UID)
	}
}

func TestPoolRemoveAndAdd(t *testing.T) {
	pool := newTestPool(t, testAccount("uid-a", "intl"))
	extra := testAccount("uid-b", "cn")
	if err := pool.Add(extra); err != nil {
		t.Fatalf("添加失败: %v", err)
	}
	if pool.Len() != 2 {
		t.Fatalf("添加后应有 2 个账号，实际 %d", pool.Len())
	}
	if err := pool.Remove("uid-a"); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if pool.Len() != 1 || pool.Get("uid-a") != nil {
		t.Fatalf("删除后应只剩 uid-b，实际 %d", pool.Len())
	}
	if _, err := os.Stat(filepath.Join(pool.Dir(), "uid-a.json")); !os.IsNotExist(err) {
		t.Fatalf("账号文件应被删除，err=%v", err)
	}
}

func TestPoolSetRemainingWeightsPrefersLowBalance(t *testing.T) {
	a := testAccount("uid-a", "intl")
	b := testAccount("uid-b", "intl")
	pool := newTestPool(t, a, b)
	pool.SetRemainingWeights("gpt-4o", map[string]int{"uid-a": 50, "uid-b": 1})

	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		acc := pool.Pick(PickOptions{Model: "gpt-4o"})
		if acc == nil {
			t.Fatal("应能选中账号")
		}
		counts[acc.UID]++
	}
	if counts["uid-a"] < 7 {
		t.Fatalf("剩余用量偏低的账号应优先，实际 %v", counts)
	}
}

func TestExpiringWindowPrefersUrgentAccount(t *testing.T) {
	a := testAccount("uid-a", "intl")
	b := testAccount("uid-b", "intl")
	pool := newTestPool(t, a, b)
	a.SetExpiringCredit(7, 0.5, 500)
	b.SetExpiringCredit(7, 6.5, 500)

	if !a.InExpiringWindow() {
		t.Fatal("0.5 天到期应在 7 天窗口内")
	}
	if !b.InExpiringWindow() {
		t.Fatal("6.5 天到期同样在 7 天窗口内")
	}

	counts := map[string]int{}
	for i := 0; i < 6; i++ {
		acc := pool.Pick(PickOptions{})
		if acc == nil {
			t.Fatal("应能选中账号")
		}
		counts[acc.UID]++
	}
	if counts["uid-a"] == 0 {
		t.Fatalf("更紧迫的账号应获得调度，实际 %v", counts)
	}
	a.ClearExpiringCredit()
	if a.InExpiringWindow() {
		t.Fatal("清除后不应再处于临期窗口")
	}
}

func TestPoolClockInjection(t *testing.T) {
	fixed := time.Unix(1_700_000_000, 0)
	pool := newTestPool(t, testAccount("uid-a", "intl"))
	// 冷却属于运行期状态，必须在加载之后设置（不会被落盘剥离）。
	acc := pool.Get("uid-a")
	acc.SetCooldown("", fixed.Add(10*time.Hour))
	pool.SetClock(func() time.Time { return fixed })
	if got := pool.Pick(PickOptions{}); got != nil {
		t.Fatalf("冷却期内不应被选中，实际 %s", got.UID)
	}
	later := fixed.Add(11 * time.Hour)
	pool.SetClock(func() time.Time { return later })
	if got := pool.Pick(PickOptions{}); got == nil {
		t.Fatal("冷却结束后应可被选中")
	}
}
