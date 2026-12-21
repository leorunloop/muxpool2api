package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestLedgerViewRowsAndNonEmpty 校验读锁遍历不复制切片、坏行仍计入非空行数。
func TestLedgerViewRowsAndNonEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	body := strings.Join([]string{ledgerLine("a"), "", "not-json", ledgerLine("b")}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(path)
	var got []string
	l.ViewRows(func(rows []Row) {
		for i := range rows {
			got = append(got, rows[i].Model)
		}
	})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("ViewRows 模型 = %v，期望 [a b]", got)
	}
	if n := l.NonEmptyLines(); n != 3 {
		t.Fatalf("NonEmptyLines = %d，期望 3（含坏行）", n)
	}
	// RowCount 与 ViewRows 看到的行数一致。
	if n := l.RowCount(); n != 2 {
		t.Fatalf("RowCount = %d，期望 2", n)
	}
	// Stamp 返回当前文件状态。
	size, mtime := l.Stamp()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if size != info.Size() || mtime != info.ModTime().UnixNano() {
		t.Fatalf("Stamp = (%d,%d)，期望 (%d,%d)", size, mtime, info.Size(), info.ModTime().UnixNano())
	}
}

// TestLedgerTailLinesCrossChunk 验证跨 64KB 块边界的尾部读取顺序与内容正确。
func TestLedgerTailLinesCrossChunk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	var sb strings.Builder
	const total = 2000
	for i := 0; i < total; i++ {
		sb.WriteString(ledgerLine("m" + strconv.Itoa(i)))
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Size() < 2*ledgerTailChunk {
		t.Fatalf("样本文件太小（%d 字节），不能覆盖多块逆读", info.Size())
	}
	l := NewLedger(path)

	tail := l.TailLines(5)
	if len(tail) != 5 {
		t.Fatalf("TailLines(5) 返回 %d 条", len(tail))
	}
	for i, raw := range tail {
		want := "m" + strconv.Itoa(total-5+i)
		if !strings.Contains(string(raw), `"model":"`+want+`"`) {
			t.Fatalf("TailLines[%d] = %s，期望 model %s", i, raw, want)
		}
	}
	// 超过总行数时返回全部，顺序依旧是旧→新。
	all := l.TailLines(total + 10)
	if len(all) != total {
		t.Fatalf("TailLines(全部) = %d，期望 %d", len(all), total)
	}
	if !strings.Contains(string(all[0]), `"model":"m0"`) {
		t.Fatalf("all[0] = %s", all[0])
	}

	// ScanTail 从新到旧，回调返回 false 立即停。
	seen := 0
	l.ScanTail(func([]byte) bool {
		seen++
		return seen < 3
	})
	if seen != 3 {
		t.Fatalf("ScanTail 提前停止后回调 %d 次，期望 3", seen)
	}
}

// ledgerRichLine 带 realm / account / key 的样本行，用于 recent / perf 对拍。
func ledgerRichLine(at int, model, realm, account, key string, pt, ct int) string {
	row := map[string]any{
		"at": float64(at), "model": model, "stream": true, "outcome": "completed",
		"kind": "chat", "elapsed_ms": 100, "prompt_tokens": pt, "completion_tokens": ct,
		"total_tokens": pt + ct, "account": account, "key": key,
	}
	if realm != "" {
		row["realm"] = realm
	}
	raw, _ := json.Marshal(row)
	return string(raw)
}

func ledgerRichSample() []string {
	return []string{
		ledgerRichLine(1797291000, "hy4-preview", "intl", "u1", "k1", 10, 5),
		ledgerRichLine(1797291060, "hy4-preview", "cn", "u2", "k2", 20, 5),
		ledgerRichLine(1797291120, "deepseek-v3", "", "u1", "k1", 7, 3),
		ledgerRichLine(1797291180, "hy4-preview", "cn", "u2", "k2", 30, 8),
		ledgerRichLine(1797291240, "hy4-preview", "intl", "u1", "k1", 15, 6),
	}
}

// TestRecentUsageFromLedgerMatchesLines 验证账本版 recent 与行版逐字节一致。
func TestRecentUsageFromLedgerMatchesLines(t *testing.T) {
	sample := ledgerRichSample()
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(sample, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(path)
	lines := make([][]byte, len(sample))
	for i, s := range sample {
		lines[i] = []byte(s)
	}
	base := RecentOptions{
		AccountRealms: map[string]string{"u1": "intl", "u2": "cn"},
		CurrentRealm:  "intl",
		KeyNames:      map[string]string{"k1": "主 key"},
	}
	for _, tc := range []struct {
		name  string
		realm string
		limit int
		page  int
	}{
		{"all-page1", "", 2, 1},
		{"all-page2", "all", 2, 2},
		{"all-page-out", "", 2, 99},
		{"intl", "intl", 3, 1},
		{"cn", "cn", 1, 2},
		{"cn-page2", "cn", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := base
			opts.Limit, opts.Page, opts.Realm = tc.limit, tc.page, tc.realm
			want, _ := json.Marshal(RecentUsageFromLines(lines, opts, nil))
			got, _ := json.Marshal(RecentUsageFromLedger(l, opts, nil))
			if string(got) != string(want) {
				t.Fatalf("recent 不一致\n got=%s\nwant=%s", got, want)
			}
		})
	}
}

// TestPerfStatsFromLedgerMatchesLines 验证账本版 perf 与行版逐字节一致。
func TestPerfStatsFromLedgerMatchesLines(t *testing.T) {
	sample := ledgerRichSample()
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(sample, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(path)
	lines := make([][]byte, len(sample))
	for i, s := range sample {
		lines[i] = []byte(s)
	}
	for _, tc := range []struct {
		name   string
		realm  string
		sample int
	}{
		{"all-sample10", "", 10},
		{"all-sample3", "all", 3},
		{"intl-sample10", "intl", 10},
		{"cn-sample3", "cn", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := PerfOptions{
				Realm: tc.realm, Sample: tc.sample,
				AccountRealms: map[string]string{"u1": "intl", "u2": "cn"},
				CurrentRealm:  "intl",
			}
			want, _ := json.Marshal(PerfStatsFromLines(lines, opts))
			got, _ := json.Marshal(PerfStatsFromLedger(l, opts))
			if string(got) != string(want) {
				t.Fatalf("perf 不一致\n got=%s\nwant=%s", got, want)
			}
		})
	}
}
