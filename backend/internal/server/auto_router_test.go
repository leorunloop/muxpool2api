package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

// autoTestDays 构造 ExpiringDays 指针（nil 用 np 表示）。
func autoTestDays(d int) *int { return &d }

// autoTestCand 构造一个默认可调度的 auto 候选，调用方按需改写字段。
func autoTestCand(realm, uid string) core.AutoCandidate {
	return core.AutoCandidate{
		Realm:          realm,
		UID:            uid,
		Enabled:        true,
		TokenValid:     true,
		MaxConcurrent:  2,
		SupportsVision: true,
	}
}

func autoTestUIDs(list []core.AutoCandidate) []string {
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, c.UID)
	}
	return out
}

func autoTestSameOrder(t *testing.T, got []core.AutoCandidate, want ...string) {
	t.Helper()
	if strings.Join(autoTestUIDs(got), ",") != strings.Join(want, ",") {
		t.Fatalf("候选顺序 = %v，期望 %v", autoTestUIDs(got), want)
	}
}

// ---------- 配置读取 ----------

func TestAutoPoolConfigDefaultsWhenMissing(t *testing.T) {
	cfg := LoadAutoPoolConfig(nil)
	if !cfg.Enabled {
		t.Fatalf("默认配置应 enabled=true: %+v", cfg)
	}
	if cfg.StickyTTLSeconds != 900 || cfg.MaxFailovers != 3 || len(cfg.ExcludeRealms) != 0 {
		t.Fatalf("默认配置不对: %+v", cfg)
	}

	// 目录里没有 settings.json：回落默认值。
	cfg = LoadAutoPoolConfig(core.OpenSettings(t.TempDir()))
	if !cfg.Enabled || cfg.StickyTTLSeconds != 900 || cfg.MaxFailovers != 3 {
		t.Fatalf("缺省 settings.json 应回落默认值: %+v", cfg)
	}
}

func TestAutoPoolConfigFromSettingsData(t *testing.T) {
	raw := map[string]json.RawMessage{
		"auto_pool":   json.RawMessage(`{"enabled":false,"sticky_ttl_seconds":120,"max_failovers":5,"exclude_realms":["WorkBuddy-CN"," workbuddy-intl ","cn",""]}`),
		"other_field": json.RawMessage(`{"keep":1}`),
	}
	cfg := AutoPoolConfigFromSettingsData(raw)
	if cfg.Enabled {
		t.Fatalf("enabled=false 应生效: %+v", cfg)
	}
	if cfg.StickyTTLSeconds != 120 || cfg.MaxFailovers != 5 {
		t.Fatalf("字段未生效: %+v", cfg)
	}
	// workbuddy-cn→cn（与已归一化的 cn 去重）、workbuddy-intl→intl。
	if strings.Join(cfg.ExcludeRealms, ",") != "cn,intl" {
		t.Fatalf("exclude_realms 归一化不对: %v", cfg.ExcludeRealms)
	}
	if string(raw["other_field"]) != `{"keep":1}` {
		t.Fatalf("其他设置字段不应被改动: %s", raw["other_field"])
	}
}

func TestAutoPoolConfigClampsAndFallbacks(t *testing.T) {
	// 类型异常：整段回落默认，且不影响其他字段解析。
	bad := map[string]json.RawMessage{
		"auto_pool": json.RawMessage(`{"enabled":"yes","sticky_ttl_seconds":"x","max_failovers":[1],"exclude_realms":"cn"}`),
	}
	cfg := AutoPoolConfigFromSettingsData(bad)
	if !cfg.Enabled || cfg.StickyTTLSeconds != 900 || cfg.MaxFailovers != 3 || len(cfg.ExcludeRealms) != 0 {
		t.Fatalf("类型异常应回落默认: %+v", cfg)
	}

	// 越界值：TTL 过小/过大、failovers 过小/过大都被夹到合法区间。
	cases := []struct {
		body   string
		ttl    int
		fails  int
		enable bool
	}{
		{`{"sticky_ttl_seconds":1,"max_failovers":0}`, 900, 3, true},
		{`{"sticky_ttl_seconds":-5,"max_failovers":99}`, 900, 8, true},
		{`{"sticky_ttl_seconds":99999999}`, 86400, 3, true},
		{`{"sticky_ttl_seconds":600.0,"max_failovers":2.0}`, 600, 2, true},
		{`{"enabled":true}`, 900, 3, true},
	}
	for _, tc := range cases {
		cfg := AutoPoolConfigFromSettingsData(map[string]json.RawMessage{"auto_pool": json.RawMessage(tc.body)})
		if cfg.StickyTTLSeconds != tc.ttl || cfg.MaxFailovers != tc.fails || cfg.Enabled != tc.enable {
			t.Fatalf("body=%s 解析结果 %+v 不符合期望 ttl=%d fails=%d", tc.body, cfg, tc.ttl, tc.fails)
		}
	}

	// auto_pool 不是对象 / settings.json 本身损坏：不会 panic，返回默认值。
	if cfg := AutoPoolConfigFromSettingsData(map[string]json.RawMessage{"auto_pool": json.RawMessage(`[1,2]`)}); !cfg.Enabled {
		t.Fatalf("非对象 auto_pool 应回落默认: %+v", cfg)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg := LoadAutoPoolConfig(core.OpenSettings(dir)); !cfg.Enabled || cfg.MaxFailovers != 3 {
		t.Fatalf("损坏的 settings.json 应回落默认: %+v", cfg)
	}

	// 真正落盘读取：其他顶层键必须保留。
	dir2 := t.TempDir()
	body := `{"auto_pool":{"enabled":false,"sticky_ttl_seconds":45,"exclude_realms":["trae"]},"theme":"dark"}`
	if err := os.WriteFile(filepath.Join(dir2, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = LoadAutoPoolConfig(core.OpenSettings(dir2))
	if cfg.Enabled || cfg.StickyTTLSeconds != 45 || strings.Join(cfg.ExcludeRealms, ",") != "trae" {
		t.Fatalf("落盘读取结果不对: %+v", cfg)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir2, "settings.json")) // #nosec G304 -- 测试临时目录
	if err != nil || !strings.Contains(string(onDisk), `"theme":"dark"`) {
		t.Fatalf("读取不应改动 settings.json 其他字段: %v %s", err, onDisk)
	}
}

// ---------- 5 级分桶 ----------

func TestAutoRouteBucketLevels(t *testing.T) {
	cases := []struct {
		name string
		cand core.AutoCandidate
		want int
	}{
		{"nil→Bucket4", core.AutoCandidate{}, 4},
		{"日负→Bucket0", core.AutoCandidate{ExpiringDays: autoTestDays(-3)}, 0},
		{"0天→Bucket0", core.AutoCandidate{ExpiringDays: autoTestDays(0)}, 0},
		{"1天→Bucket0", core.AutoCandidate{ExpiringDays: autoTestDays(1)}, 0},
		{"2天→Bucket1", core.AutoCandidate{ExpiringDays: autoTestDays(2)}, 1},
		{"3天→Bucket1", core.AutoCandidate{ExpiringDays: autoTestDays(3)}, 1},
		{"4天→Bucket2", core.AutoCandidate{ExpiringDays: autoTestDays(4)}, 2},
		{"7天→Bucket2", core.AutoCandidate{ExpiringDays: autoTestDays(7)}, 2},
		{"8天→Bucket3", core.AutoCandidate{ExpiringDays: autoTestDays(8)}, 3},
		{"30天→Bucket3", core.AutoCandidate{ExpiringDays: autoTestDays(30)}, 3},
		{"31天→Bucket4", core.AutoCandidate{ExpiringDays: autoTestDays(31)}, 4},
		{"CodeArts Hint→Bucket2", core.AutoCandidate{ExpiringHint: true}, 2},
		{"QuWork nil→Bucket4", core.AutoCandidate{Realm: "quwork", ExpiringDays: nil}, 4},
		// 有精确天数时以天数为准，Hint 不再改变桶位。
		{"精确天数优先于 Hint(0天)", core.AutoCandidate{ExpiringDays: autoTestDays(0), ExpiringHint: true}, 0},
		{"精确天数优先于 Hint(15天)", core.AutoCandidate{ExpiringDays: autoTestDays(15), ExpiringHint: true}, 3},
	}
	for _, tc := range cases {
		if got := autoRouteBucket(tc.cand); got != tc.want {
			t.Errorf("%s: bucket=%d，期望 %d", tc.name, got, tc.want)
		}
	}
}

func TestAutoRouterSelectBucketPriorityAcrossChannels(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 8})

	c0 := autoTestCand("trae", "trae-1")
	c0.ExpiringDays = autoTestDays(1)
	c1 := autoTestCand("cn", "cn-1")
	c1.ExpiringDays = autoTestDays(3)
	c2exact := autoTestCand("intl", "intl-exact")
	c2exact.ExpiringDays = autoTestDays(6)
	c2hint := autoTestCand("codearts", "codearts-hint")
	c2hint.ExpiringHint = true
	c3 := autoTestCand("intl", "intl-3")
	c3.ExpiringDays = autoTestDays(20)
	c4 := autoTestCand("quwork", "quwork-1")

	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{c4, c2hint, c3, c1, c2exact, c0})
	// 首候选必须是最紧迫的 Bucket 0；再往后的候选按桶位升序给出。
	if len(got) == 0 || got[0].UID != "trae-1" {
		t.Fatalf("首选应是 Bucket 0 的 trae-1，实际 %v", autoTestUIDs(got))
	}
	// 全量队列：桶0 → 桶1 → 桶2（精确优先于 Hint，且 intl 已在桶1入选过，故新通道 codearts-hint 先于 intl-3 顺延）→ 桶4（quwork 为新通道）。
	autoTestSameOrder(t, got, "trae-1", "cn-1", "intl-exact", "codearts-hint", "quwork-1", "intl-3")
}

// ---------- 硬过滤 ----------

func TestAutoRouterHardFilter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{})

	ok := autoTestCand("cn", "ok")
	disabled := autoTestCand("cn", "disabled")
	disabled.Enabled = false
	badToken := autoTestCand("cn", "badtoken")
	badToken.TokenValid = false
	cooling := autoTestCand("cn", "cooling")
	cooling.Cooling = true
	exhausted := autoTestCand("cn", "exhausted")
	exhausted.QuotaExhausted = true
	full := autoTestCand("cn", "full")
	full.InFlight = 2 // MaxConcurrent=2
	zeroConc := autoTestCand("cn", "zero-conc")
	zeroConc.MaxConcurrent = 0 // 保底 1，InFlight=0 可跑
	zeroConc.InFlight = 0

	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{disabled, badToken, cooling, exhausted, full, ok, zeroConc})
	autoTestSameOrder(t, got, "ok", "zero-conc")
}

func TestAutoRouterVisionAndModelFilters(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 8})

	noVision := autoTestCand("cn", "no-vision")
	noVision.SupportsVision = false
	vision := autoTestCand("trae", "vision")
	vision.Models = []string{"DeepSeek-V4.1-Flash", "glm-5.3"}

	req := AutoRouteRequest{NeedsVision: true}
	got := r.Select(now, req, []core.AutoCandidate{noVision, vision})
	autoTestSameOrder(t, got, "vision")

	// 非默认模型：只在 Models 中匹配（忽略大小写）。
	other := autoTestCand("cn", "only-glm")
	other.Models = []string{"glm-5.3"}
	req = AutoRouteRequest{Model: "GLM-5.3"}
	got = r.Select(now, req, []core.AutoCandidate{vision, other})
	autoTestSameOrder(t, got, "only-glm", "vision") // 同负载同 LastUsed 时按 Realm 兜底：cn < trae

	// 请求模型不在目录中 → 被过滤。
	emptyModels := autoTestCand("quwork", "empty-models")
	req = AutoRouteRequest{Model: "Doubao-Seed-Code"}
	got = r.Select(now, req, []core.AutoCandidate{vision, other, emptyModels})
	autoTestSameOrder(t, got, "empty-models") // Models 为空按不过滤兜底

	// 默认入口模型 & 空模型：四通道都放行（即使 Models 不含它）。
	req = AutoRouteRequest{Model: "deepseek-v4.1-flash"}
	got = r.Select(now, req, []core.AutoCandidate{noVision, vision, other, emptyModels})
	if len(got) != 4 {
		t.Fatalf("默认入口模型应放行所有通道，实际 %v", autoTestUIDs(got))
	}
}

func TestAutoRouterRealmExcludeAndAllowLists(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{ExcludeRealms: []string{"WorkBuddy-CN", "trae"}})

	cn := autoTestCand("cn", "cn-1")
	trae := autoTestCand("trae", "trae-1")
	intl := autoTestCand("intl", "intl-1")
	// ExcludeRealms 归一化后应排除 cn（workbuddy-cn 别名）与 trae。
	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{cn, trae, intl})
	autoTestSameOrder(t, got, "intl-1")

	// EnabledRealms 非空时只在这些通道里选。
	req := AutoRouteRequest{EnabledRealms: map[string]bool{"cn": true}}
	got = r.Select(now, req, []core.AutoCandidate{cn, intl})
	if len(got) != 0 {
		t.Fatalf("cn 已被 exclude，应无候选: %v", autoTestUIDs(got))
	}
	r.SetConfig(AutoPoolConfig{})
	got = r.Select(now, req, []core.AutoCandidate{cn, intl})
	autoTestSameOrder(t, got, "cn-1")

	// API Key 账号白名单。
	req = AutoRouteRequest{AllowedAccounts: map[string]bool{"trae-1": true}}
	got = r.Select(now, req, []core.AutoCandidate{cn, trae, intl})
	autoTestSameOrder(t, got, "trae-1")

	// API Key 模型白名单：命中才继续，未命中的所有候选被过滤。
	cn.Models = []string{"glm-5.3"}
	intl.Models = []string{"glm-5.3"}
	req = AutoRouteRequest{Model: "glm-5.3", AllowedModels: map[string]bool{"GLM-5.3": true}}
	got = r.Select(now, req, []core.AutoCandidate{cn, intl})
	if len(got) != 2 {
		t.Fatalf("模型白名单应放行 cn/intl: %v", autoTestUIDs(got))
	}
	req = AutoRouteRequest{Model: "glm-5.3", AllowedModels: map[string]bool{"claude-4": true}}
	if got = r.Select(now, req, []core.AutoCandidate{cn, intl}); len(got) != 0 {
		t.Fatalf("模型不在白名单应无候选: %v", autoTestUIDs(got))
	}
	// 空模型 + 模型白名单：不得旁路，需白名单含默认入口。
	req = AutoRouteRequest{AllowedModels: map[string]bool{"deepseek-v4.1-flash": true}}
	if got = r.Select(now, req, []core.AutoCandidate{cn}); len(got) != 1 {
		t.Fatalf("白名单含默认入口时空模型应放行: %v", autoTestUIDs(got))
	}
	req = AutoRouteRequest{AllowedModels: map[string]bool{"claude-4": true}}
	if got = r.Select(now, req, []core.AutoCandidate{cn}); len(got) != 0 {
		t.Fatalf("空模型不应旁路模型白名单: %v", autoTestUIDs(got))
	}
}

// ---------- 负载率排序 ----------

func TestAutoRouterLoadRatioOrdering(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})

	a := autoTestCand("trae", "a-1of5")
	a.InFlight = 1
	a.MaxConcurrent = 5 // 0.2
	b := autoTestCand("trae", "b-1of2")
	b.InFlight = 1
	b.MaxConcurrent = 2 // 0.5
	c := autoTestCand("codearts", "c-0of1")
	c.InFlight = 0
	c.MaxConcurrent = 1 // 0
	d := autoTestCand("cn", "d-2of2")
	d.InFlight = 2
	d.MaxConcurrent = 2 // 满载，被过滤

	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{a, b, c, d})
	if len(got) != 3 {
		t.Fatalf("应剩 3 个候选，实际 %v", autoTestUIDs(got))
	}
	// 负载率最低者优先（0 < 0.2 < 0.5）；满载的 d 被硬过滤。
	autoTestSameOrder(t, got, "c-0of1", "a-1of5", "b-1of2")
	if autoRouteLoad(a) != 0.2 || autoRouteLoad(b) != 0.5 {
		t.Fatalf("负载率计算错误 %v %v", autoRouteLoad(a), autoRouteLoad(b))
	}
}

func TestAutoRouterTieBreakers(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 5})

	older := autoTestCand("cn", "older")
	older.LastUsed = 100
	newer := autoTestCand("cn", "newer")
	newer.LastUsed = 200
	// 同天数同负载率：LastUsed 小者优先（最久未用先轮转）。
	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{newer, older})
	autoTestSameOrder(t, got, "older", "newer")

	// 同 Days 同负载同 LastUsed：按 (Realm, UID) 稳定兜底。
	x := autoTestCand("intl", "u1")
	y := autoTestCand("cn", "u2")
	got = r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{x, y})
	autoTestSameOrder(t, got, "u2", "u1")

	// 有精确天数优先于仅 ExpiringHint（同在 Bucket 2）。
	exact7 := autoTestCand("trae", "exact7")
	exact7.ExpiringDays = autoTestDays(7)
	exact6 := autoTestCand("trae", "exact6")
	exact6.ExpiringDays = autoTestDays(6)
	hint := autoTestCand("codearts", "hint")
	hint.ExpiringHint = true
	got = r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{hint, exact7, exact6})
	// 队列构造：首选桶内按排序键 → exact6（精确天数升序，优先于 Hint）；
	// 其后优先新通道 codearts/hint（不突破桶），再顺延同通道 exact7。
	autoTestSameOrder(t, got, "exact6", "hint", "exact7")
}

// ---------- 会话粘性 ----------

func TestAutoRouterStickySameBucket(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{})

	a := autoTestCand("cn", "A")
	a.ExpiringDays = autoTestDays(5)
	b := autoTestCand("intl", "B")
	b.ExpiringDays = autoTestDays(5)
	c := autoTestCand("trae", "C")
	c.ExpiringDays = autoTestDays(5)

	req := AutoRouteRequest{StickyKey: "sess-1"}
	// 无粘性时按常规排序（同为 Bucket 2、同负载同 LastUsed，按 Realm 兜底）。
	first := r.Select(now, req, []core.AutoCandidate{a, b, c})
	if first[0].UID != "A" {
		t.Fatalf("Bucket2 常规首选应是 cn/A，实际 %v", autoTestUIDs(first))
	}
	// 上一轮实际落到了 C（例如 A 冷却），记录粘性。
	r.RecordSticky(now, "sess-1", "trae", "C")

	got := r.Select(now.Add(time.Second), req, []core.AutoCandidate{a, b, c})
	if got[0].UID != "C" {
		t.Fatalf("同桶粘性命中后应首选 C，实际 %v", autoTestUIDs(got))
	}
	// 同一队列里其他候选仍按常规顺序，不应重复。
	autoTestSameOrder(t, got, "C", "A", "B")

	// 另一个会话没有粘性 → 不受影响。
	other := r.Select(now.Add(time.Second), AutoRouteRequest{StickyKey: "sess-2"}, []core.AutoCandidate{a, b, c})
	if other[0].UID != "A" {
		t.Fatalf("其他会话不应受粘性影响: %v", autoTestUIDs(other))
	}
}

func TestAutoRouterStickyTTLExpiry(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{StickyTTLSeconds: 60})

	x := autoTestCand("cn", "x")
	y := autoTestCand("cn", "y")
	r.RecordSticky(now, "k", "cn", "y")

	if got := r.Select(now.Add(59*time.Second), AutoRouteRequest{StickyKey: "k"}, []core.AutoCandidate{x, y}); got[0].UID != "y" {
		t.Fatalf("TTL 内应保持粘性: %v", autoTestUIDs(got))
	}
	// 恰好到期（now >= ExpiresAt）即失效，回落到常规排序：y 的 LastUsed 同 x，但 UID x<y，兜底 x 在前。
	got := r.Select(now.Add(60*time.Second), AutoRouteRequest{StickyKey: "k"}, []core.AutoCandidate{x, y})
	if got[0].UID != "x" {
		t.Fatalf("TTL 过期后应失效: %v", autoTestUIDs(got))
	}
	// 过期条目在下次扫描时被删除。
	if n := r.StickyLen(); n != 0 {
		t.Fatalf("过期条目应被惰性清理，剩余 %d", n)
	}
}

func TestAutoRouterStickyBrokenByMoreUrgentBucket(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{})

	old := autoTestCand("trae", "old")
	old.ExpiringDays = autoTestDays(6) // Bucket 2
	urgent := autoTestCand("cn", "urgent")
	urgent.ExpiringDays = autoTestDays(1) // Bucket 0
	r.RecordSticky(now, "sess", "trae", "old")

	// 有 Bucket 0 出现时，即使旧粘性还在 Bucket 2、仍通过硬过滤，也必须打破。
	got := r.Select(now, AutoRouteRequest{StickyKey: "sess"}, []core.AutoCandidate{old, urgent})
	if got[0].UID != "urgent" {
		t.Fatalf("更紧迫桶出现时必须打破粘性，实际 %v", autoTestUIDs(got))
	}
	// Bucket 0 冷却后，粘性理应恢复（旧绑定还在 TTL 内且回到了最高桶）。
	urgent.Cooling = true
	got = r.Select(now, AutoRouteRequest{StickyKey: "sess"}, []core.AutoCandidate{old, urgent})
	if got[0].UID != "old" {
		t.Fatalf("紧迫桶不可用后应回到同桶粘性 old: %v", autoTestUIDs(got))
	}
}

func TestAutoRouterStickyBrokenWhenTargetUnavailable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{})

	a := autoTestCand("cn", "a")
	b := autoTestCand("intl", "b")
	r.RecordSticky(now, "k", "cn", "a")

	// 冷却 → 自动切到 b。
	cooled := a
	cooled.Cooling = true
	got := r.Select(now, AutoRouteRequest{StickyKey: "k"}, []core.AutoCandidate{cooled, b})
	if len(got) == 0 || got[0].UID != "b" {
		t.Fatalf("粘性号冷却时应切换到 b: %v", autoTestUIDs(got))
	}
	// 耗尽 → 同样切换。
	exhausted := a
	exhausted.QuotaExhausted = true
	got = r.Select(now, AutoRouteRequest{StickyKey: "k"}, []core.AutoCandidate{exhausted, b})
	if len(got) == 0 || got[0].UID != "b" {
		t.Fatalf("粘性号耗尽时应切换到 b: %v", autoTestUIDs(got))
	}
	// 被排除（不在 EnabledRealms / 不在白名单）→ 同样切换。
	got = r.Select(now, AutoRouteRequest{StickyKey: "k", EnabledRealms: map[string]bool{"intl": true}}, []core.AutoCandidate{a, b})
	if len(got) == 0 || got[0].UID != "b" {
		t.Fatalf("粘性号不在 EnabledRealms 时应切换: %v", autoTestUIDs(got))
	}
	// 同名不同 Realm 的账号不误命中（粘性绑定的是 (cn, a)，不是 UID=a 的任意通道）：
	// 首选回落到常规排序 intl/a（同桶同负载，realm 兜底 intl < trae/cn 之外唯一候选）。
	r2 := newAutoRouter(AutoPoolConfig{})
	r2.RecordSticky(now, "k", "cn", "a")
	sameUIDOtherRealm := autoTestCand("intl", "a")
	got = r2.Select(now, AutoRouteRequest{StickyKey: "k"}, []core.AutoCandidate{sameUIDOtherRealm, b})
	if len(got) == 0 || got[0].Realm != "intl" {
		t.Fatalf("粘性命中必须匹配 (Realm,UID)，不应命中 intl/a: %v", got)
	}
	// 同 Realm 不同 UID 也不误命中：首选回落常规排序 cn/other（cn < intl 兜底）。
	got = r2.Select(now, AutoRouteRequest{StickyKey: "k"}, []core.AutoCandidate{autoTestCand("cn", "other"), b})
	if len(got) == 0 || got[0].UID != "other" {
		t.Fatalf("同通道不同 UID 不应命中粘性: %v", autoTestUIDs(got))
	}
}

// ---------- 跨通道候选队列 ----------

func TestAutoRouterFailoverQueuePrefersDifferentRealm(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})

	trae1 := autoTestCand("trae", "trae-1")
	trae1.InFlight = 0
	trae1.LastUsed = 10
	trae2 := autoTestCand("trae", "trae-2")
	trae2.InFlight = 0
	trae2.LastUsed = 20
	cn := autoTestCand("cn", "cn-1")
	cn.InFlight = 1
	cn.MaxConcurrent = 2 // 负载率 0.5，排在同桶 trae 之后
	codearts := autoTestCand("codearts", "codearts-1")
	codearts.InFlight = 1
	codearts.MaxConcurrent = 2

	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{trae1, trae2, cn, codearts})
	if len(got) != 3 {
		t.Fatalf("应返回 3 个候选: %v", autoTestUIDs(got))
	}
	// 首选按常规排序是 trae-1；第 2 候选必须是不同 Realm（cn 或 codearts），不能是 trae-2。
	if got[0].UID != "trae-1" {
		t.Fatalf("首选应为 trae-1: %v", autoTestUIDs(got))
	}
	if got[1].Realm == "trae" {
		t.Fatalf("第 2 候选应优先跨通道，实际仍是 trae: %v", autoTestUIDs(got))
	}
	if got[1].UID != "cn-1" {
		t.Fatalf("同桶另一通道 cn-1 应先于 codearts-1（负载率相同时按 Realm 兜底）: %v", autoTestUIDs(got))
	}
	// 第 3 候选同样优先「新通道」：codearts。trae-2 要排到同通道顺延区。
	if got[2].UID != "codearts-1" {
		t.Fatalf("第 3 候选应为 codearts-1: %v", autoTestUIDs(got))
	}
	// 去重：每个 (Realm, UID) 只出现一次。
	seen := map[string]bool{}
	for _, c := range got {
		key := c.Realm + "/" + c.UID
		if seen[key] {
			t.Fatalf("候选队列出现重复: %v", autoTestUIDs(got))
		}
		seen[key] = true
	}
	// MaxFailovers=8 时才会把同通道的 trae-2 也顺延进来（无其他新通道后）。
	r.SetConfig(AutoPoolConfig{MaxFailovers: 8})
	got = r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{trae1, trae2, cn, codearts})
	if len(got) != 4 {
		t.Fatalf("放宽 MaxFailovers 后应返回全部 4 个: %v", autoTestUIDs(got))
	}
	if got[3].UID != "trae-2" {
		t.Fatalf("新通道耗尽后才顺延同通道账号，实际末尾为 %s", got[3].UID)
	}
}

func TestAutoRouterFailoverQueueFallsToNextBucketAfterAllRealmsUsed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 4})

	a := autoTestCand("trae", "a")
	a.ExpiringDays = autoTestDays(1) // Bucket 0
	b := autoTestCand("cn", "b")
	b.ExpiringDays = autoTestDays(1) // Bucket 0（同通道集合已穷尽）
	c := autoTestCand("intl", "c")
	c.ExpiringDays = autoTestDays(5) // Bucket 2，新通道
	d := autoTestCand("intl", "d")
	d.ExpiringDays = autoTestDays(9) // Bucket 3
	e := autoTestCand("cn", "e")
	e.ExpiringDays = autoTestDays(1) // Bucket 0 同通道/同桶第二号

	got := r.Select(now, AutoRouteRequest{}, []core.AutoCandidate{a, b, c, d, e})
	// Bucket 0 内按排序键：b(cn) 先于 a(trae)，二者不同通道 → 前两位 b、a。
	// 之后 Bucket 0 只剩 e（cn，已入选过的通道）→ 同桶无新通道，顺延下一桶的新通道 intl/c；
	// d 与 c 同通道且桶位更后，不入选。
	autoTestSameOrder(t, got, "b", "a", "c", "e")
	if got[1].Realm == got[0].Realm {
		t.Fatalf("第 2 候选应跨通道: %v", autoTestUIDs(got))
	}
}

func TestAutoRouterEmptyAndLimit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{})
	if got := r.Select(now, AutoRouteRequest{}, nil); len(got) != 0 {
		t.Fatalf("无候选应返回空: %v", autoTestUIDs(got))
	}
	// 默认 MaxFailovers=3。
	var list []core.AutoCandidate
	for i := 0; i < 10; i++ {
		list = append(list, autoTestCand("cn", fmt.Sprintf("u%02d", i)))
	}
	if got := r.Select(now, AutoRouteRequest{}, list); len(got) != 3 {
		t.Fatalf("默认队列长度应为 3，实际 %d", len(got))
	}
	// MaxFailovers 夹到 8。
	r.SetConfig(AutoPoolConfig{MaxFailovers: 100})
	if got := r.Select(now, AutoRouteRequest{}, list); len(got) != 8 {
		t.Fatalf("MaxFailovers 应夹到 8，实际 %d", len(got))
	}
	// 不修改传入的切片。
	if list[0].UID != "u00" {
		t.Fatalf("Select 不应修改入参: %v", autoTestUIDs(list))
	}
}

// ---------- 有界缓存 ----------

func TestAutoRouterStickyCapacityBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{})
	r.capacity = 3

	for i := 0; i < 10; i++ {
		r.RecordSticky(now.Add(time.Duration(i)*time.Second), fmt.Sprintf("s%d", i), "cn", fmt.Sprintf("u%d", i))
	}
	if n := r.StickyLen(); n != 3 {
		t.Fatalf("粘性表应受容量上限约束为 3，实际 %d", n)
	}
	// 最旧的 s0..s6 应被淘汰，留下 s7/s8/s9。
	for _, gone := range []string{"s0", "s6"} {
		if _, ok := r.lookupSticky(now, gone); ok {
			t.Fatalf("%s 应已被淘汰", gone)
		}
	}
	for _, kept := range []string{"s7", "s8", "s9"} {
		if _, ok := r.lookupSticky(now, kept); !ok {
			t.Fatalf("%s 应仍在粘性表中", kept)
		}
	}
	// 默认上限是 4096，不是无限 map：批量再写也受约束。
	r2 := newAutoRouter(AutoPoolConfig{})
	for i := 0; i < autoPoolStickyCapacity+200; i++ {
		r2.RecordSticky(now, fmt.Sprintf("k%d", i), "cn", "uid")
	}
	if n := r2.StickyLen(); n != autoPoolStickyCapacity {
		t.Fatalf("粘性表容量上限应为 %d，实际 %d", autoPoolStickyCapacity, n)
	}
	// 写入时顺便清理过期项：早期条目 TTL 已过，也不会一直占着槽位。
	r3 := newAutoRouter(AutoPoolConfig{StickyTTLSeconds: 30})
	r3.RecordSticky(now, "old", "cn", "u")
	r3.RecordSticky(now.Add(time.Hour), "fresh", "cn", "u")
	if _, ok := r3.lookupSticky(now.Add(time.Hour), "old"); ok {
		t.Fatalf("过期的 old 应在写入新条目时被清理")
	}
}

// ---------- StickyKey ----------

func TestBuildStickyKey(t *testing.T) {
	if got := BuildStickyKey(" sess ", "conv", "key", "hello"); got != "sess" {
		t.Fatalf("session_id 优先，实际 %q", got)
	}
	if got := BuildStickyKey("", " conv ", "key", "hello"); got != "conv" {
		t.Fatalf("其次 conversation_id，实际 %q", got)
	}
	a := BuildStickyKey("", "", "key-1", "hello world")
	b := BuildStickyKey("", "", "key-1", "hello world")
	if a != b || !strings.HasPrefix(a, "digest:") || len(a) != len("digest:")+64 {
		t.Fatalf("摘要键不稳定或格式不对: %q / %q", a, b)
	}
	if c := BuildStickyKey("", "", "key-2", "hello world"); c == a {
		t.Fatalf("不同 API Key 的摘要键不应相同")
	}
	if d := BuildStickyKey("", "", "key-1", "hello wo!"); d == a {
		t.Fatalf("不同文本的摘要键不应相同")
	}
	// 只取前 256 字节：第 257 字节起不同不影响键。
	base := strings.Repeat("a", 256)
	if BuildStickyKey("", "", "k", base+"XYZ") != BuildStickyKey("", "", "k", base+"123") {
		t.Fatalf("超过 256 字节的后缀不应影响摘要键")
	}
	if BuildStickyKey("", "", "k", base+"X") == BuildStickyKey("", "", "k", base[:255]+"bbbb") {
		t.Fatalf("前 256 字节内不同应产生不同键")
	}
	if got := BuildStickyKey("", "", "", ""); got != "" {
		t.Fatalf("全空应返回空串: %q", got)
	}
	if got := BuildStickyKey("", "", "key-only", ""); !strings.HasPrefix(got, "digest:") {
		t.Fatalf("仅有 API Key 也应有摘要键: %q", got)
	}
}

// ---------- 并发 ----------

func TestAutoRouterConcurrentSelectRecordSticky(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 4})
	r.capacity = 16

	realmUIDs := []string{"u0", "u1", "u2"}
	var cands []core.AutoCandidate
	for _, realm := range []string{"cn", "intl", "codearts", "trae", "quwork"} {
		for _, uid := range realmUIDs {
			c := autoTestCand(realm, uid)
			c.ExpiringDays = autoTestDays(len(uid) + len(realm))
			cands = append(cands, c)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan string, 64)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				key := fmt.Sprintf("s-%d-%d", g, i%7)
				got := r.Select(now.Add(time.Duration(i)*time.Second), AutoRouteRequest{StickyKey: key}, cands)
				if len(got) == 0 {
					errCh <- fmt.Sprintf("goroutine %d 第 %d 次 Select 为空", g, i)
					return
				}
				// 队列内部必须去重。
				seen := map[string]bool{}
				for _, c := range got {
					k := c.Realm + "/" + c.UID
					if seen[k] {
						errCh <- fmt.Sprintf("重复候选 %s", k)
						return
					}
					seen[k] = true
				}
				pick := got[0]
				r.RecordSticky(now.Add(time.Duration(i)*time.Second), key, pick.Realm, pick.UID)
				_ = r.Config()
				_ = r.StickyLen()
				if i%50 == 0 {
					r.SetConfig(AutoPoolConfig{MaxFailovers: 1 + i%8, ExcludeRealms: []string{"quwork"}})
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
	if n := r.StickyLen(); n > r.capacity {
		t.Fatalf("并发写入后粘性表超出容量上限: %d > %d", n, r.capacity)
	}
}

func TestAutoRouterConfigReturnsCopy(t *testing.T) {
	r := newAutoRouter(AutoPoolConfig{ExcludeRealms: []string{"trae"}})
	cfg := r.Config()
	cfg.ExcludeRealms[0] = "hacked"
	if r.Config().ExcludeRealms[0] != "trae" {
		t.Fatalf("Config() 必须返回 ExcludeRealms 副本")
	}
}

func TestAutoRouterStickyPreservedAcrossNonUrgentBuckets(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})

	active := autoTestCand("trae", "active-b3")
	active.ExpiringDays = autoTestDays(15) // Bucket 3
	other := autoTestCand("cn", "other-b2")
	other.ExpiringDays = autoTestDays(5) // Bucket 2（非紧急，topBucket=2 > 0）
	r.RecordSticky(now, "long-sess", "trae", "active-b3")

	// 非紧急桶（Bucket 1/2/3）出现时，不应踢出活跃长会话，避免重建 KV Cache。
	got := r.Select(now.Add(time.Second), AutoRouteRequest{StickyKey: "long-sess"}, []core.AutoCandidate{active, other})
	autoTestSameOrder(t, got, "active-b3", "other-b2")

	// 一旦 Bucket 0（≤1 天紧急临期）出现，仍必须抢占。
	urgent := autoTestCand("intl", "urgent-b0")
	urgent.ExpiringDays = autoTestDays(1) // Bucket 0
	got = r.Select(now.Add(2*time.Second), AutoRouteRequest{StickyKey: "long-sess"}, []core.AutoCandidate{active, other, urgent})
	if len(got) == 0 || got[0].UID != "urgent-b0" {
		t.Fatalf("Bucket 0 紧急临期应打破低桶粘性，实际 %v", autoTestUIDs(got))
	}
}

func TestAutoRouterL2PrefixStickyInTopBucket(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})

	a := autoTestCand("cn", "A")
	a.ExpiringDays = autoTestDays(5)
	b := autoTestCand("intl", "B")
	b.ExpiringDays = autoTestDays(5)
	// 上一个会话把前缀 pfx:abc 预热在了 intl/B 上。
	r.RecordSticky(now, "pfx:abc", "intl", "B")

	// 新会话 L1 StickyKey 未命中，但携带相同 PrefixKey → 首轮直接命中 intl/B。
	got := r.Select(now.Add(time.Second), AutoRouteRequest{
		StickyKey: "brand-new-session",
		PrefixKey: "pfx:abc",
	}, []core.AutoCandidate{a, b})
	autoTestSameOrder(t, got, "B", "A")
}

func TestAutoRouterWeightAppliesWithinSameTierOnly(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)

	// 1. 跨天不抢占：6 天 ×5 绝不能压过 5 天 ×1。
	r1 := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})
	d5 := autoTestCand("cn", "day5-w1")
	d5.ExpiringDays = autoTestDays(5)
	d5.Weight = 1
	d6 := autoTestCand("cn", "day6-w5")
	d6.ExpiringDays = autoTestDays(6)
	d6.Weight = 5
	for i := 0; i < 6; i++ {
		got := r1.Select(now, AutoRouteRequest{}, []core.AutoCandidate{d6, d5})
		if len(got) == 0 || got[0].UID != "day5-w1" {
			t.Fatalf("第 %d 次：剩 6 天 ×5 不应抢占剩 5 天 ×1，实际 %v", i+1, autoTestUIDs(got))
		}
	}

	// 2. 同桶同天且空载：×2 与 ×1 按 2:1 平滑分流，不饿死 ×1。
	r2 := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})
	a := autoTestCand("cn", "d5-w2")
	a.ExpiringDays = autoTestDays(5)
	a.Weight = 2
	b := autoTestCand("cn", "d5-w1")
	b.ExpiringDays = autoTestDays(5)
	b.Weight = 1
	counts := map[string]int{}
	for i := 0; i < 6; i++ {
		got := r2.Select(now, AutoRouteRequest{}, []core.AutoCandidate{a, b})
		counts[got[0].UID]++
	}
	if counts["d5-w2"] != 4 || counts["d5-w1"] != 2 {
		t.Fatalf("同天 ×2 与 ×1 应按 2:1 分流，实际 %v", counts)
	}

	// 3. Bucket 4 长效桶（如 QuWork 无到期日）：×3 与 ×1 按 3:1 平滑分流。
	r3 := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})
	q1 := autoTestCand("quwork", "qw-w3")
	q1.Weight = 3
	q2 := autoTestCand("quwork", "qw-w1")
	q2.Weight = 1
	qCounts := map[string]int{}
	for i := 0; i < 8; i++ {
		got := r3.Select(now, AutoRouteRequest{}, []core.AutoCandidate{q1, q2})
		qCounts[got[0].UID]++
	}
	if qCounts["qw-w3"] != 6 || qCounts["qw-w1"] != 2 {
		t.Fatalf("长效桶 ×3 与 ×1 应按 3:1 分流，实际 %v", qCounts)
	}

	// 4. 在途并发时按有效负载率 InFlight / (MaxConcurrent * Weight) 排序。
	r4 := newAutoRouter(AutoPoolConfig{MaxFailovers: 3})
	busyW1 := autoTestCand("cn", "busy-w1")
	busyW1.InFlight = 1
	busyW1.MaxConcurrent = 2
	busyW1.Weight = 1 // 有效负载 0.5
	busyW2 := autoTestCand("cn", "busy-w2")
	busyW2.InFlight = 1
	busyW2.MaxConcurrent = 2
	busyW2.Weight = 2 // 有效负载 0.25
	got := r4.Select(now, AutoRouteRequest{}, []core.AutoCandidate{busyW1, busyW2})
	autoTestSameOrder(t, got, "busy-w2", "busy-w1")
}

func TestSyncPoolExpiringFirst(t *testing.T) {
	dir := t.TempDir()
	pool := core.NewPool(dir)
	settings := core.OpenSettings(dir)

	// 1. settings.json 未配置时默认开启全局临期分层。
	u5 := &core.Account{UID: "u5", Realm: "cn", Enabled: true, AccessToken: "t5", Weight: 1}
	u6 := &core.Account{UID: "u6", Realm: "cn", Enabled: true, AccessToken: "t6", Weight: 2}
	if err := pool.Add(u5); err != nil {
		t.Fatal(err)
	}
	if err := pool.Add(u6); err != nil {
		t.Fatal(err)
	}
	u5.SetExpiringCredit(0, 5.1, 1000)
	u6.SetExpiringCredit(0, 6.1, 1000)

	syncPoolExpiringFirst(pool, settings)
	if picked := pool.Pick(core.PickOptions{Realm: "cn"}); picked == nil || picked.UID != "u5" {
		t.Fatalf("默认开启 global_expiring_first 时应选中 5 天号 u5，实际 %v", picked)
	}

	// 2. 显式关闭后回落权重分流（窗口为 0 不命中固定窗口）。
	if err := settings.Merge(map[string]any{"global_expiring_first": false}); err != nil {
		t.Fatal(err)
	}
	syncPoolExpiringFirst(pool, settings)
	if picked := pool.Pick(core.PickOptions{Realm: "cn"}); picked == nil || picked.UID != "u6" {
		t.Fatalf("关闭 global_expiring_first 后无窗口命中应按权重首选中 u6，实际 %v", picked)
	}
}
