package usage

import (
	"testing"
	"time"
)

func TestTodayUsageByAccount(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	midnight := time.Date(2026, 12, 17, 0, 0, 0, 0, time.Local)
	yesterday := midnight.Add(-time.Second)

	rows := []Row{
		{
			At:           float64(midnight.Unix()),
			Account:      "u1",
			Realm:        "codearts",
			Outcome:      "completed",
			PromptTokens: 1000,
			CachedTokens: 250,
			TotalTokens:  1200,
		},
		{
			At:           float64(midnight.Add(time.Hour).Unix()),
			Account:      "u1",
			Realm:        "codearts",
			Outcome:      "completed",
			PromptTokens: 1000,
			CachedTokens: 750,
			TotalTokens:  1500,
		},
		{
			At:           float64(midnight.Add(time.Hour).Unix()),
			Account:      "u1",
			Realm:        "codearts",
			Outcome:      "failed",
			PromptTokens: 500,
			TotalTokens:  500,
		},
		{
			At:           float64(yesterday.Unix()),
			Account:      "u1",
			Realm:        "codearts",
			Outcome:      "completed",
			PromptTokens: 9999,
			TotalTokens:  9999,
		},
		{
			At:           float64(midnight.Add(time.Hour).Unix()),
			Account:      "u2",
			Realm:        "cn",
			Outcome:      "completed",
			PromptTokens: 0,
			TotalTokens:  30,
		},
	}

	l := NewLedger("")
	l.rows = rows
	got := TodayUsageByAccount(l, "codearts", now, PerfOptions{})
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1 (%v)", len(got), got)
	}
	u1 := got["u1"]
	if u1.Requests != 2 || u1.TotalTokens != 2700 {
		t.Fatalf("u1 = %+v, want requests=2 total=2700", u1)
	}
	pct, ok := u1.CacheHitPct()
	if !ok || pct != 50 {
		t.Fatalf("u1 cache = (%v, %v), want (50, true)", pct, ok)
	}

	gotCN := TodayUsageByAccount(l, "cn", now, PerfOptions{})
	u2 := gotCN["u2"]
	if u2.Requests != 1 || u2.TotalTokens != 30 {
		t.Fatalf("u2 = %+v", u2)
	}
	if _, ok := u2.CacheHitPct(); ok {
		t.Fatalf("prompt_tokens=0 不应返回缓存命中率")
	}
}
