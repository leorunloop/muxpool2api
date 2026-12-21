package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testClock is a mutable clock shared by a test's store and assertions.
type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

func newActivityForTest(t *testing.T, now time.Time) (*ActivityStore, *testClock) {
	t.Helper()
	clock := &testClock{now: now}
	store := NewActivityStore(t.TempDir(), clock.Now, nil)
	return store, clock
}

func activityLine(ts, uid, task, trigger string, ok bool) map[string]any {
	return map[string]any{
		"ts": ts, "uid": uid, "nickname": "nick-" + uid, "realm": "cn",
		"task": task, "trigger": trigger, "ok": ok, "message": "msg",
	}
}

func writeActivityLines(t *testing.T, path string, lines ...map[string]any) {
	t.Helper()
	var buf strings.Builder
	for _, line := range lines {
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatalf("marshal activity line: %v", err)
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir usage dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o600); err != nil {
		t.Fatalf("write activity fixture: %v", err)
	}
}

func readActivityFile(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // 测试读取自己写入的临时活动文件
	if err != nil {
		t.Fatalf("read activity file: %v", err)
	}
	rows := make([]map[string]any, 0)
	for _, raw := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatalf("parse activity line %q: %v", raw, err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestActivitySafeMessageRedaction(t *testing.T) {
	cases := []struct {
		name, input, secret string
	}{
		{"bearer", "upstream said: Authorization: Bearer abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrstuvwxyz"},
		{"basic", "Proxy-Authorization: Basic dXNlcjpwYXNzd29yZA==", "dXNlcjpwYXNzd29yZA=="},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlYWJj reaches us", "eyJhbGciOiJIUzI1NiJ9"},
		{"sk", "bad key sk-abcdefghijklmnop1234 rejected", "sk-abcdefghijklmnop1234"},
		{"key value", "access_token=supersecretvalue123&foo=bar", "supersecretvalue123"},
		{"cookie", "Cookie: session=cookieval", "cookieval"},
		{"hex", "digest deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"},
		{"base64", "blob QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqaw==", "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqaw=="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SafeMessage(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret leaked: %q", got)
			}
			if !strings.Contains(got, "[redacted]") {
				t.Fatalf("expected redaction marker, got %q", got)
			}
			again := SafeMessage(got)
			if again != got {
				t.Fatalf("SafeMessage not idempotent: %q vs %q", got, again)
			}
		})
	}
}

func TestActivitySafeMessageWhitespaceAndTruncation(t *testing.T) {
	if got := SafeMessage("  hello\n\tworld   again  "); got != "hello world again" {
		t.Fatalf("whitespace collapse = %q", got)
	}
	long := strings.Repeat("界", 260)
	got := SafeMessage(long)
	if runes := []rune(got); len(runes) != MaxMessage {
		t.Fatalf("truncated length = %d, want %d", len(runes), MaxMessage)
	}
	if got != strings.Repeat("界", MaxMessage) {
		t.Fatalf("truncation changed content")
	}
	if got := SafeMessage("normal failure message"); got != "normal failure message" {
		t.Fatalf("plain message changed: %q", got)
	}
}

func TestActivityProjectionWhitelistAndRedaction(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)

	line := map[string]any{
		"ts":            now.Add(-time.Hour).Format(time.RFC3339),
		"uid":           "u1",
		"nickname":      "N",
		"realm":         "cn",
		"task":          TaskCheckin,
		"trigger":       TriggerManual,
		"ok":            "true",
		"message":       "failed Authorization: Bearer abcdefghijklmnopqrstuvwxyz",
		"secret_field":  "must-not-leak",
		"nested":        map[string]any{"a": 1},
		"future_column": "drop me",
	}
	writeActivityLines(t, store.Path(), line)

	page, err := store.Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if page.Total != 1 || len(page.Rows) != 1 {
		t.Fatalf("total=%d rows=%d", page.Total, len(page.Rows))
	}
	row := page.Rows[0]
	if !row.OK {
		t.Fatalf("string ok should coerce truthy: %+v", row)
	}
	if strings.Contains(row.Message, "abcdefghijklmnopqrstuvwxyz") || !strings.Contains(row.Message, "[redacted]") {
		t.Fatalf("message not redacted on read: %q", row.Message)
	}

	// The response must expose exactly the whitelist: no extra key leaks out.
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal row: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("unmarshal row: %v", err)
	}
	if len(fields) != 8 {
		t.Fatalf("expected 8 whitelisted fields, got %d: %s", len(fields), encoded)
	}
	for _, key := range []string{"ts", "uid", "nickname", "realm", "task", "trigger", "ok", "message"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing field %q in %s", key, encoded)
		}
	}
	if strings.Contains(string(encoded), "must-not-leak") || strings.Contains(string(encoded), "future_column") {
		t.Fatalf("unknown field leaked: %s", encoded)
	}

	// Compaction rewrites the same strict projection, so unknown fields are
	// dropped from disk as well.
	store.Compact()
	raw, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("read compacted file: %v", err)
	}
	if strings.Contains(string(raw), "secret_field") || strings.Contains(string(raw), "must-not-leak") {
		t.Fatalf("unknown fields survived compaction: %s", raw)
	}
	var fromDisk map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &fromDisk); err != nil {
		t.Fatalf("compacted line not JSON: %v", err)
	}
	if len(fromDisk) != 8 {
		t.Fatalf("compacted row has %d fields, want 8: %s", len(fromDisk), raw)
	}
}

func TestActivityProjectionNormalizesInvalidEnums(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)
	line := map[string]any{
		"ts":       strings.Repeat("x", 80),
		"uid":      strings.Repeat("u", 200),
		"nickname": strings.Repeat("n", 400),
		"realm":    "unknown-realm",
		"task":     "not-a-task",
		"trigger":  "manual-ish",
		"ok":       false,
		"message":  "plain",
	}
	writeActivityLines(t, store.Path(), line)
	page, err := store.Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	row := page.Rows[0]
	if row.Realm != "" || row.Task != "" || row.Trigger != TriggerUnknown {
		t.Fatalf("invalid enum not normalized: %+v", row)
	}
	if len(row.TS) != 40 || len(row.UID) != 80 || len(row.Nickname) != 120 {
		t.Fatalf("length caps not applied: ts=%d uid=%d nick=%d", len(row.TS), len(row.UID), len(row.Nickname))
	}
}

func TestActivityRecordWhitelistOnWrite(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)
	written, err := store.Record(ActivityRow{
		UID: "u1", Nickname: "N", Realm: "cn", Task: TaskDailyChat,
		Trigger: TriggerManual, OK: true, Message: "Bearer abcdefghijklmnop",
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if written.TS == "" || written.TS != now.In(time.Local).Format(time.RFC3339) {
		t.Fatalf("ts default = %q", written.TS)
	}
	rows := readActivityFile(t, store.Path())
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if len(rows[0]) != 8 {
		t.Fatalf("written line has %d fields: %v", len(rows[0]), rows[0])
	}
	message, _ := rows[0]["message"].(string)
	if strings.Contains(message, "abcdefghijklmnop") {
		t.Fatalf("record did not redact message: %q", message)
	}
}

func TestActivityQueryRangesAndFilters(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)

	twoHours := now.Add(-2 * time.Hour).Format(time.RFC3339)
	dayAgo := now.Add(-26 * time.Hour).Format(time.RFC3339)
	eightDays := now.Add(-8 * 24 * time.Hour).Format(time.RFC3339)
	fortyDays := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339)
	hundredDays := now.Add(-100 * 24 * time.Hour).Format(time.RFC3339)

	writeActivityLines(t, store.Path(),
		activityLine(hundredDays, "a", TaskCheckin, TriggerManual, true),
		activityLine(fortyDays, "c", TaskCheckin, TriggerScheduler, true),
		activityLine(eightDays, "a", TaskDailyChat, TriggerManual, false),
		activityLine(dayAgo, "b", TaskDailyChat, TriggerScheduler, true),
		activityLine(twoHours, "a", TaskCheckin, TriggerManual, true),
	)

	tests := []struct {
		name      string
		query     ActivityQuery
		wantTotal int
		wantFirst string // uid of the newest expected row
	}{
		{"default 7d", ActivityQuery{}, 2, "a"},
		{"today", ActivityQuery{Range: "today"}, 1, "a"},
		{"1d", ActivityQuery{Range: "1d"}, 1, "a"},
		{"7d explicit", ActivityQuery{Range: "7d"}, 2, "a"},
		{"30d", ActivityQuery{Range: "30d"}, 3, "a"},
		{"90d", ActivityQuery{Range: "90d"}, 4, "a"},
		{"all", ActivityQuery{Range: "all"}, 5, "a"},
		{"uid filter", ActivityQuery{Range: "90d", UID: "a"}, 2, "a"},
		{"uid all 100d", ActivityQuery{Range: "all", UID: "a"}, 3, "a"},
		{"uid missing", ActivityQuery{Range: "all", UID: "zzz"}, 0, ""},
		{"task checkin", ActivityQuery{Range: "90d", Task: TaskCheckin}, 2, "a"},
		{"task daily", ActivityQuery{Range: "90d", Task: TaskDailyChat}, 2, "b"},
		{"result ok", ActivityQuery{Range: "90d", Result: "ok"}, 3, "a"},
		{"result success alias", ActivityQuery{Range: "90d", Result: "success"}, 3, "a"},
		{"result succeeded alias", ActivityQuery{Range: "90d", Result: "SUCCEEDED"}, 3, "a"},
		{"result failed", ActivityQuery{Range: "90d", Result: "failed"}, 1, "a"},
		{"result fail alias", ActivityQuery{Range: "90d", Result: "fail"}, 1, "a"},
		{"result failure alias", ActivityQuery{Range: "90d", Result: "failure"}, 1, "a"},
		{"combined", ActivityQuery{Range: "90d", UID: "a", Task: TaskDailyChat, Result: "failed"}, 1, "a"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			page, err := store.Query(tc.query)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if page.Total != tc.wantTotal {
				t.Fatalf("total = %d, want %d (rows=%v)", page.Total, tc.wantTotal, page.Rows)
			}
			if tc.wantTotal > 0 && len(page.Rows) > 0 && page.Rows[0].UID != tc.wantFirst {
				t.Fatalf("newest row uid = %q, want %q", page.Rows[0].UID, tc.wantFirst)
			}
			if page.Range == "" {
				t.Fatalf("page range should be resolved")
			}
		})
	}

	t.Run("limit and defaults", func(t *testing.T) {
		page, err := store.Query(ActivityQuery{Range: "all", Limit: "2"})
		if err != nil {
			t.Fatal(err)
		}
		if page.Limit != 2 || len(page.Rows) != 2 || page.Total != 5 {
			t.Fatalf("limit 2: limit=%d rows=%d total=%d", page.Limit, len(page.Rows), page.Total)
		}
		if page.Rows[0].UID != "a" || page.Rows[1].UID != "b" {
			t.Fatalf("rows not newest-first: %+v", page.Rows)
		}

		for _, tc := range []struct {
			raw, want string
		}{{"", "100"}, {"abc", "100"}, {"0", "1"}, {"-5", "1"}, {"5000", "1000"}} {
			query := ActivityQuery{Range: "all"}
			query.Limit = tc.raw
			got, err := store.Query(query)
			if err != nil {
				t.Fatalf("limit %q: %v", tc.raw, err)
			}
			if fmt.Sprint(got.Limit) != tc.want {
				t.Fatalf("limit %q → %d, want %s", tc.raw, got.Limit, tc.want)
			}
		}
	})

	t.Run("filters echoed", func(t *testing.T) {
		page, err := store.Query(ActivityQuery{Range: "30d", UID: "a", Task: TaskCheckin, Result: "ok"})
		if err != nil {
			t.Fatal(err)
		}
		if page.Filters.UID != "a" || page.Filters.Task != TaskCheckin || page.Filters.Result != "ok" {
			t.Fatalf("filters not echoed: %+v", page.Filters)
		}
		if page.Range != "30d" || page.Limit != DefaultLimit {
			t.Fatalf("range/limit = %q/%d", page.Range, page.Limit)
		}
	})

	t.Run("invalid filters", func(t *testing.T) {
		for _, query := range []ActivityQuery{
			{Range: "2w"}, {Task: "bogus"}, {Result: "maybe"},
		} {
			_, err := store.Query(query)
			if !errors.Is(err, ErrInvalidActivityQuery) {
				t.Fatalf("query %+v: err=%v, want ErrInvalidActivityQuery", query, err)
			}
		}
		if _, err := store.Query(ActivityQuery{Range: "bogus"}); err == nil || !strings.Contains(err.Error(), "range") {
			t.Fatalf("range error should name the field: %v", err)
		}
	})

	t.Run("missing file is empty", func(t *testing.T) {
		empty := NewActivityStore(t.TempDir(), func() time.Time { return now }, nil)
		page, err := empty.Query(ActivityQuery{})
		if err != nil {
			t.Fatal(err)
		}
		if page.Total != 0 || page.Rows == nil || len(page.Rows) != 0 {
			t.Fatalf("empty page: %+v", page)
		}
	})
}

func TestActivityTodayLocalMidnightBoundary(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 0, 30, 0, 0, loc)
	store, _ := newActivityForTest(t, now)

	writeActivityLines(t, store.Path(),
		activityLine(time.Date(2026, 12, 14, 23, 59, 0, 0, loc).Format(time.RFC3339), "yesterday-late", TaskCheckin, TriggerManual, true),
		activityLine(time.Date(2026, 12, 15, 0, 0, 0, 0, loc).Format(time.RFC3339), "today-midnight", TaskCheckin, TriggerManual, true),
		activityLine(time.Date(2026, 12, 15, 0, 5, 0, 0, loc).Format(time.RFC3339), "today-early", TaskCheckin, TriggerManual, true),
	)

	today, err := store.Query(ActivityQuery{Range: "today"})
	if err != nil {
		t.Fatal(err)
	}
	if today.Total != 2 {
		t.Fatalf("today total = %d, want 2 (midnight inclusive): %+v", today.Total, today.Rows)
	}
	for _, row := range today.Rows {
		if row.UID == "yesterday-late" {
			t.Fatalf("today range leaked yesterday's 23:59 row")
		}
	}

	// A rolling-24h interpretation would include 23:59 yesterday; the 1d
	// range does (cutoff = now-24h), proving today is local calendar midnight.
	oneDay, err := store.Query(ActivityQuery{Range: "1d"})
	if err != nil {
		t.Fatal(err)
	}
	if oneDay.Total != 3 {
		t.Fatalf("1d total = %d, want 3", oneDay.Total)
	}

	all, err := store.Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 {
		t.Fatalf("all total = %d", all.Total)
	}
}

func TestActivityCompactionRetentionAndCountCap(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)

	lines := make([]map[string]any, 0, 10)
	for i := 0; i < 10; i++ {
		lines = append(lines, map[string]any{
			"ts":  now.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339),
			"uid": fmt.Sprintf("u%d", i), "nickname": "n", "realm": "cn",
			"task": TaskCheckin, "trigger": TriggerManual, "ok": true, "message": "m",
		})
	}
	writeActivityLines(t, store.Path(), lines...)

	kept, dropped := store.CompactWithLimits(3, MaxAgeDays)
	if kept != 3 || dropped != 7 {
		t.Fatalf("kept=%d dropped=%d, want 3/7", kept, dropped)
	}
	rows := readActivityFile(t, store.Path())
	if len(rows) != 3 {
		t.Fatalf("rows after cap = %d", len(rows))
	}
	// We wrote newest first here, so the last three lines are the oldest of
	// this fixture: the cap must keep the last maxRecords lines (file order).
	if rows[0]["uid"] != "u7" || rows[2]["uid"] != "u9" {
		t.Fatalf("cap did not keep the tail: %v", []any{rows[0]["uid"], rows[1]["uid"], rows[2]["uid"]})
	}
	entries, err := os.ReadDir(filepath.Dir(store.Path()))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".activity_history-") {
			t.Fatalf("temp file left behind: %s", entry.Name())
		}
	}

	// Age retention: 100d old dropped, 89d kept, unparsable timestamp kept.
	old := now.Add(-100 * 24 * time.Hour).Format(time.RFC3339)
	edge := now.Add(-89 * 24 * time.Hour).Format(time.RFC3339)
	writeActivityLines(t, store.Path(),
		activityLine(old, "old", TaskCheckin, TriggerManual, true),
		activityLine(edge, "edge", TaskCheckin, TriggerManual, true),
		activityLine("not-a-timestamp", "unparsable", TaskCheckin, TriggerManual, true),
		activityLine(now.Format(time.RFC3339), "fresh", TaskCheckin, TriggerManual, true),
	)
	kept, dropped = store.CompactWithLimits(MaxRecords, MaxAgeDays)
	if kept != 3 || dropped != 1 {
		t.Fatalf("age compaction kept=%d dropped=%d, want 3/1", kept, dropped)
	}
	rows = readActivityFile(t, store.Path())
	for _, row := range rows {
		if row["uid"] == "old" {
			t.Fatalf("100-day-old row survived retention")
		}
	}

	// The default cap is 5000 newest rows.
	big := make([]map[string]any, 0, MaxRecords+3)
	for i := 0; i < MaxRecords+3; i++ {
		big = append(big, map[string]any{
			"ts": now.Format(time.RFC3339), "uid": fmt.Sprintf("b%d", i), "realm": "cn",
			"task": TaskCheckin, "trigger": TriggerManual, "ok": true, "message": "m",
		})
	}
	writeActivityLines(t, store.Path(), big...)
	kept, dropped = store.Compact()
	if kept != MaxRecords || dropped != 3 {
		t.Fatalf("default cap kept=%d dropped=%d, want %d/3", kept, dropped, MaxRecords)
	}
	rows = readActivityFile(t, store.Path())
	if len(rows) != MaxRecords || rows[len(rows)-1]["uid"] != "b5002" {
		t.Fatalf("default cap kept wrong tail: len=%d last=%v", len(rows), rows[len(rows)-1]["uid"])
	}
}

func TestActivityCompactionTriggers(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, clock := newActivityForTest(t, now)

	// First record always compacts (no last-compaction timestamp yet).
	if _, err := store.Record(ActivityRow{UID: "seed", Task: TaskCheckin, Trigger: TriggerManual, OK: true}); err != nil {
		t.Fatal(err)
	}
	// Pin the last compaction to "now".
	activityMu.Lock()
	activityLastCompaction[store.Path()] = now
	activityMu.Unlock()

	small := readActivityFile(t, store.Path())
	if len(small) != 1 {
		t.Fatalf("seed rows = %d", len(small))
	}
	activityMu.Lock()
	if store.compactionDueLocked(now) {
		activityMu.Unlock()
		t.Fatal("compaction should not be due immediately after a recent compaction")
	}
	// 6 hours boundary.
	if store.compactionDueLocked(now.Add(6*time.Hour - time.Second)) {
		activityMu.Unlock()
		t.Fatal("compaction due before the 6h interval")
	}
	if !store.compactionDueLocked(now.Add(6 * time.Hour)) {
		activityMu.Unlock()
		t.Fatal("compaction should be due at exactly 6h")
	}
	activityMu.Unlock()

	// The 2MB size trigger: grow the file beyond the threshold with valid but
	// verbose rows (projection truncates the message, so compaction shrinks it).
	bigMessage := strings.Repeat("x", 90_000)
	bigLines := make([]map[string]any, 0, 25)
	for i := 0; i < 25; i++ {
		bigLines = append(bigLines, map[string]any{
			"ts": now.Format(time.RFC3339), "uid": fmt.Sprintf("big%d", i), "realm": "cn",
			"task": TaskCheckin, "trigger": TriggerManual, "ok": true, "message": bigMessage,
		})
	}
	f, err := os.OpenFile(store.Path(), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(f)
	for _, line := range bigLines {
		if err := encoder.Encode(line); err != nil {
			t.Fatalf("append big line: %v", err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(store.Path()); err != nil || info.Size() <= CompactTriggerBytes {
		t.Fatalf("ledger not grown past threshold: size=%v err=%v", info.Size(), err)
	}
	activityMu.Lock()
	if !store.compactionDueLocked(now.Add(time.Minute)) {
		activityMu.Unlock()
		t.Fatal("compaction should be due when the file exceeds 2MB")
	}
	activityMu.Unlock()

	// A Record past the threshold triggers the rewrite.
	clock.now = now.Add(time.Minute)
	if _, err := store.Record(ActivityRow{UID: "after", Task: TaskCheckin, Trigger: TriggerManual, OK: true}); err != nil {
		t.Fatalf("record: %v", err)
	}
	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > CompactTriggerBytes {
		t.Fatalf("record did not compact a >2MB ledger: size=%d", info.Size())
	}
	rows := readActivityFile(t, store.Path())
	if len(rows) != 27 || rows[len(rows)-1]["uid"] != "after" {
		t.Fatalf("post-compaction rows = %d, last=%v", len(rows), rows[len(rows)-1]["uid"])
	}

	// The 6h periodic trigger works through Record too.
	clock.now = now.Add(7 * time.Hour)
	if _, err := store.Record(ActivityRow{UID: "later", Task: TaskCheckin, Trigger: TriggerManual, OK: true}); err != nil {
		t.Fatal(err)
	}
	activityMu.Lock()
	last := activityLastCompaction[store.Path()]
	activityMu.Unlock()
	if !last.Equal(clock.now) {
		t.Fatalf("last compaction = %v, want %v", last, clock.now)
	}
}

func TestActivityAutoCompactionAt5000OnRecord(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)

	lines := make([]map[string]any, 0, MaxRecords+5)
	for i := 0; i < MaxRecords+5; i++ {
		lines = append(lines, map[string]any{
			"ts": now.Format(time.RFC3339), "uid": fmt.Sprintf("x%d", i), "realm": "cn",
			"task": TaskCheckin, "trigger": TriggerManual, "ok": true, "message": "m",
		})
	}
	writeActivityLines(t, store.Path(), lines...)

	// The very first Record finds no last-compaction timestamp, so the due
	// check runs the 5000-row cap and drops the five oldest lines.
	if _, err := store.Record(ActivityRow{UID: "newest", Task: TaskCheckin, Trigger: TriggerManual, OK: true}); err != nil {
		t.Fatal(err)
	}
	rows := readActivityFile(t, store.Path())
	if len(rows) != MaxRecords {
		t.Fatalf("after auto compaction rows = %d, want %d", len(rows), MaxRecords)
	}
	if rows[len(rows)-1]["uid"] != "newest" {
		t.Fatalf("newest row missing after auto compaction: %v", rows[len(rows)-1]["uid"])
	}
}

func TestActivityRecordAttemptNoDoubleLog(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, _ := newActivityForTest(t, now)
	account := ActivityAccount{UID: "u1", Nickname: "Nick", Realm: "cn"}

	store.RecordAttempt(account, TaskCheckin, TriggerManual, true, "checked in")
	// Embedded/nested calls pass an empty trigger and must not add a row.
	store.RecordAttempt(account, TaskCheckin, "", true, "nested call")
	store.RecordAttempt(account, TaskCheckin, "", false, "nested failure")

	page, err := store.Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 {
		t.Fatalf("nested calls added rows: total=%d rows=%+v", page.Total, page.Rows)
	}
	if page.Rows[0].Trigger != TriggerManual || !page.Rows[0].OK {
		t.Fatalf("row = %+v", page.Rows[0])
	}

	store.RecordAttempt(account, TaskCheckin, TriggerScheduler, false, "scheduled attempt")
	page, err = store.Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("total after second real attempt = %d, want 2", page.Total)
	}
}

func TestActivityConcurrentRecord(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	store, clock := newActivityForTest(t, now)
	// Avoid the first-record compaction path racing inside the goroutines.
	store.RecordAttempt(ActivityAccount{UID: "seed", Realm: "cn"}, TaskCheckin, TriggerManual, true, "seed")
	activityMu.Lock()
	activityLastCompaction[store.Path()] = clock.now
	activityMu.Unlock()

	const workers = 20
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			store.RecordAttempt(ActivityAccount{UID: fmt.Sprintf("u%d", i), Realm: "cn"},
				TaskCheckin, TriggerManual, true, "concurrent")
		}(i)
	}
	wg.Wait()

	page, err := store.Query(ActivityQuery{Range: "all", Limit: "1000"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != workers+1 {
		t.Fatalf("concurrent records total = %d, want %d", page.Total, workers+1)
	}
	// Every line must still be valid JSON.
	if rows := readActivityFile(t, store.Path()); len(rows) != workers+1 {
		t.Fatalf("file lines = %d, want %d", len(rows), workers+1)
	}
}
