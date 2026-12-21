package usage

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// m3StatsCST 为期望生成时用的本机时区（Asia/Shanghai，无夏令时）。
// 固定下来，避免测试机的 TZ 变化让期望值失真。
var m3StatsCST = time.FixedZone("Asia/Shanghai", 8*3600)

// m3StatsRemainingSpec 是 usage-remaining/accounts.json 的形状。
type m3StatsRemainingSpec struct {
	Now      float64 `json:"now"`
	Accounts []struct {
		UID       string                  `json:"uid"`
		Nickname  string                  `json:"nickname"`
		Realm     string                  `json:"realm"`
		Enabled   *bool                   `json:"enabled"`
		ModelCaps map[string]RemainingCap `json:"model_caps"`
	} `json:"accounts"`
}

func m3StatsReadRemainingSpec(t *testing.T, dir string) m3StatsRemainingSpec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "accounts.json")) //nolint:gosec // 固定本机夹具路径
	if err != nil {
		t.Skipf("remaining fixture accounts.json missing: %v", err)
	}
	var spec m3StatsRemainingSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("unmarshal accounts.json: %v", err)
	}
	return spec
}

func m3StatsRemainingAccounts(spec m3StatsRemainingSpec) []RemainingAccount {
	out := make([]RemainingAccount, 0, len(spec.Accounts))
	for _, a := range spec.Accounts {
		enabled := true // Python Account.enabled 默认 True
		if a.Enabled != nil {
			enabled = *a.Enabled
		}
		out = append(out, RemainingAccount{
			UID:       a.UID,
			Nickname:  a.Nickname,
			Realm:     a.Realm,
			Disabled:  !enabled,
			ModelCaps: a.ModelCaps,
		})
	}
	return out
}

func m3StatsLoadRemainingInputs(t *testing.T) (spec m3StatsRemainingSpec, rows []Row, dir string) {
	t.Helper()
	dir = filepath.Join(m3StatsDir, "usage-remaining")
	spec = m3StatsReadRemainingSpec(t, dir)
	rows = m3StatsParseRows(t, m3StatsReadLines(t, filepath.Join(dir, "usage.jsonl")))
	return spec, rows, dir
}

func TestRemainingUsageMatchesPython(t *testing.T) {
	spec, rows, dir := m3StatsLoadRemainingInputs(t)

	events, err := LoadRemainingEvents(filepath.Join(dir, "limit-events.jsonl"))
	if err != nil {
		t.Fatalf("LoadRemainingEvents: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("events = %d, want 4", len(events))
	}
	daily, err := LoadRemainingDaily(filepath.Join(dir, "estimate-daily.json"))
	if err != nil {
		t.Fatalf("LoadRemainingDaily: %v", err)
	}
	if len(daily) != 2 {
		t.Fatalf("daily days = %d, want 2", len(daily))
	}

	got := RemainingUsage(rows, RemainingOptions{
		Now:      spec.Now,
		Location: m3StatsCST,
		Accounts: m3StatsRemainingAccounts(spec),
		Events:   events,
		Daily:    daily,
	})
	expected := m3StatsLoadExpected(t, "expected-remaining.json")
	m3StatsCompareJSON(t, "remaining_usage", got, expected)
}

func TestRemainingUsageNoAccountsMatchesPython(t *testing.T) {
	spec, rows, dir := m3StatsLoadRemainingInputs(t)
	events, err := LoadRemainingEvents(filepath.Join(dir, "limit-events.jsonl"))
	if err != nil {
		t.Fatalf("LoadRemainingEvents: %v", err)
	}
	daily, err := LoadRemainingDaily(filepath.Join(dir, "estimate-daily.json"))
	if err != nil {
		t.Fatalf("LoadRemainingDaily: %v", err)
	}

	// 等同于 Python remaining_usage() 在 POOL 为 None 时的输入：没有账号可展开，
	// rows/models 为空，但事件用于估计的 budgets 仍在（active=false）。
	got := RemainingUsage(rows, RemainingOptions{
		Now:      spec.Now,
		Location: m3StatsCST,
		Events:   events,
		Daily:    daily,
	})
	expected := m3StatsLoadExpected(t, "expected-remaining-empty.json")
	m3StatsCompareJSON(t, "remaining_usage_no_accounts", got, expected)
}

func TestRemainingActivityFloorUsesPreviousLocalMidnight(t *testing.T) {
	// 2026-12-15 13:30:00 Asia/Shanghai → 2026-12-14 00:00:00 Asia/Shanghai。
	const now = 1797312600.0
	got := remainingActivityFloor(now, m3StatsCST)
	if got != 1797177600.0 {
		t.Fatalf("activity floor = %v, want 1797177600", got)
	}
}

func TestRemainingUsageEmpty(t *testing.T) {
	got := RemainingUsage(nil, RemainingOptions{Now: 1797312600.0, Location: m3StatsCST})
	if got["window_seconds"] != 86400 {
		t.Errorf("window_seconds = %v, want 86400", got["window_seconds"])
	}
	if got["generated_at"] != 1797312600.0 {
		t.Errorf("generated_at = %v, want 1797312600", got["generated_at"])
	}
	if got["activity_floor"] != 1797177600.0 {
		t.Errorf("activity_floor = %v, want 1797177600", got["activity_floor"])
	}
	for _, k := range []string{"budgets", "models", "rows"} {
		slice, ok := got[k].([]any)
		if !ok {
			t.Errorf("%s type = %T, want []any", k, got[k])
			continue
		}
		if len(slice) != 0 {
			t.Errorf("%s len = %d, want 0", k, len(slice))
		}
	}
}

func TestRemainingCreditBalanceSummaryMatchesPython(t *testing.T) {
	t.Setenv("MUXPOOL2API_PROXY_DEFAULT_REALM", "intl")

	snapshots := []CreditSnapshot{
		{Enabled: true, Realm: "intl", Remain: 100.0, UpdatedAt: 1000.0},
		{Enabled: true, Realm: "intl", Remain: "50.555", UpdatedAt: 2000.0},
		{Enabled: true, Realm: "intl", Remain: -3.0, UpdatedAt: 3000.0},
		{Enabled: false, Realm: "intl", Remain: 999.0},
		{Enabled: true, Realm: "cn", Remain: 7.0},
		{Enabled: true, Realm: "intl", Remain: "abc"},
		{Enabled: true, Realm: "intl", Remain: math.NaN(), UpdatedAt: math.Inf(1)},
		{Enabled: true, Realm: "intl"},
	}
	cases := []struct {
		name  string
		realm string
		want  map[string]any
	}{
		{
			name: "realm_none", realm: "",
			want: map[string]any{"balance": 157.56, "unit": "credit", "realm": "intl",
				"accounts_enabled": 7.0, "accounts_with_credit_data": 3.0, "updated_at": 2000.0},
		},
		{
			name: "realm_intl", realm: "intl",
			want: map[string]any{"balance": 150.56, "unit": "credit", "realm": "intl",
				"accounts_enabled": 6.0, "accounts_with_credit_data": 2.0, "updated_at": 2000.0},
		},
		{
			name: "realm_cn", realm: "cn",
			want: map[string]any{"balance": 7.0, "unit": "credit", "realm": "cn",
				"accounts_enabled": 1.0, "accounts_with_credit_data": 1.0, "updated_at": nil},
		},
		{
			name: "realm_all", realm: "all",
			want: map[string]any{"balance": 157.56, "unit": "credit", "realm": "all",
				"accounts_enabled": 7.0, "accounts_with_credit_data": 3.0, "updated_at": 2000.0},
		},
	}
	for _, tc := range cases {
		got := CreditBalanceSummary(snapshots, tc.realm)
		m3StatsCompareJSON(t, "credit_balance_summary/"+tc.name, got, tc.want)
	}

	empty := CreditBalanceSummary(nil, "")
	m3StatsCompareJSON(t, "credit_balance_summary/empty", empty, map[string]any{
		"balance": nil, "unit": "credit", "realm": "intl",
		"accounts_enabled": 0.0, "accounts_with_credit_data": 0.0, "updated_at": nil,
	})
}
