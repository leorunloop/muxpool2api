package usage

import (
	"os"
	"path/filepath"
	"testing"
)

// m3StatsPricing 用仓库 pricing/pricing.json 构造与 Python 现有实现 对齐的定价器。
func m3StatsPricing(t *testing.T) *Pricing {
	t.Helper()
	pricePath, err := filepath.Abs(filepath.Join("..", "..", "..", "pricing", "pricing.json"))
	if err != nil {
		t.Fatalf("pricing path: %v", err)
	}
	if _, err := os.Stat(pricePath); err != nil {
		t.Skipf("pricing.json missing: %v", err)
	}
	t.Setenv("MUXPOOL2API_PRICING_FILE", pricePath)
	return NewPricing(m3StatsDir, "")
}

func TestRecentUsageFromLinesMatchesPython(t *testing.T) {
	pricing := m3StatsPricing(t)
	lines := m3StatsReadLines(t, filepath.Join(m3StatsDir, "usage", "usage.jsonl"))
	expected := m3StatsLoadExpected(t, "expected-big.json")

	cases := []struct {
		name string
		opts RecentOptions
	}{
		{"recent_p1", RecentOptions{Limit: 5}},
		{"recent_intl_p2", RecentOptions{Limit: 7, Page: 2, Realm: "intl"}},
		{"recent_page999", RecentOptions{Limit: 5, Page: 999}},
	}
	for _, tc := range cases {
		got := RecentUsageFromLines(lines, tc.opts, pricing)
		m3StatsCompareJSON(t, tc.name, got, expected[tc.name])
	}

	// realm "all" 与空 realm 是同一个分支。
	all := RecentUsageFromLines(lines, RecentOptions{Limit: 5, Realm: "all"}, pricing)
	m3StatsCompareJSON(t, "recent_all", all, expected["recent_p1"])

	// 空 realm 的 total 包含两条无效 JSON 行（count_usage_rows 的语义）。
	if total, ok := expected["recent_p1"].(map[string]any)["total"].(float64); !ok || total != 278 {
		t.Fatalf("fixture changed: recent_p1 total = %v, want 278", expected["recent_p1"].(map[string]any)["total"])
	}
}

func TestRecentUsageRowsSmoke(t *testing.T) {
	lines := m3StatsReadLines(t, filepath.Join(m3StatsDir, "usage", "usage.jsonl"))
	rows := m3StatsParseRows(t, lines)
	if len(rows) != 276 {
		t.Fatalf("parsed rows = %d, want 276 (2 invalid lines skipped)", len(rows))
	}
	pricing := m3StatsPricing(t)

	got := RecentUsage(rows, 5, 1, pricing)
	if total, ok := got["total"].(int); !ok || total != len(rows) {
		t.Errorf("total = %v, want %d", got["total"], len(rows))
	}
	if got["page"] != 1 || got["limit"] != 5 || got["total_pages"] != 56 {
		t.Errorf("page/limit/total_pages = %v/%v/%v, want 1/5/56", got["page"], got["limit"], got["total_pages"])
	}
	outRows, ok := got["rows"].([]any)
	if !ok || len(outRows) != 5 {
		t.Fatalf("rows = %T len %d, want 5", got["rows"], len(outRows))
	}
	first, ok := outRows[0].(map[string]any)
	if !ok {
		t.Fatalf("rows[0] = %T, want object", outRows[0])
	}
	if first["key_name"] != "k1" {
		t.Errorf("first key_name = %v, want k1", first["key_name"])
	}

	// Row 入口丢掉的字段（error/status/message 之外的原始扩展字段等）不参与比较；
	// 这里只核对由 Row 仍能算出的 cost 基本字段与 Python 期望一致。
	expected := m3StatsLoadExpected(t, "expected-big.json")
	wantRows, ok := expected["recent_p1"].(map[string]any)["rows"].([]any)
	if !ok || len(wantRows) == 0 {
		t.Fatal("expected recent_p1.rows missing")
	}
	wantFirst, ok := wantRows[0].(map[string]any)
	if !ok {
		t.Fatal("expected recent_p1.rows[0] is not an object")
	}
	extra := map[string]any{}
	for _, k := range []string{"key_name", "cost_cny", "cost_band", "cost_source", "cost_source_at",
		"cost_backfilled", "cost_rates", "cost_unit", "cost_currency", "cost_usd_cny",
		"cost_or_id", "cost_via", "cost_inherited_from", "cost_override_from",
		"cost_band_note", "cost_via_derived"} {
		extra[k] = first[k]
	}
	wantExtra := map[string]any{}
	for _, k := range []string{"key_name", "cost_cny", "cost_band", "cost_source", "cost_source_at",
		"cost_backfilled", "cost_rates", "cost_unit", "cost_currency", "cost_usd_cny",
		"cost_or_id", "cost_via", "cost_inherited_from", "cost_override_from",
		"cost_band_note", "cost_via_derived"} {
		wantExtra[k] = wantFirst[k]
	}
	m3StatsCompareJSON(t, "recent row cost fields", extra, wantExtra)

	// 默认 limit=100, page=1。
	def := RecentUsage(rows, 0, 0, pricing)
	if def["limit"] != 100 || def["page"] != 1 || def["total_pages"] != 3 {
		t.Errorf("default limit/page/total_pages = %v/%v/%v, want 100/1/3", def["limit"], def["page"], def["total_pages"])
	}
}

func TestRecentUsageEmpty(t *testing.T) {
	got := RecentUsage(nil, 10, 1, nil)
	if got["total"] != 0 || got["page"] != 1 || got["limit"] != 10 || got["total_pages"] != 1 {
		t.Errorf("empty RecentUsage header = %v/%v/%v/%v", got["total"], got["page"], got["limit"], got["total_pages"])
	}
	if got["usd_cny"] != 1.0 {
		t.Errorf("nil pricing usd_cny = %v, want 1.0", got["usd_cny"])
	}
	rows, ok := got["rows"].([]any)
	if !ok || len(rows) != 0 {
		t.Errorf("empty RecentUsage rows = %v", got["rows"])
	}
}
