package usage

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// m3StatsDir 是本机对拍夹具目录（在 /tmp 下，不进仓库）。
const m3StatsDir = "/tmp/muxpool2api-dev-data/m3-stats"

// m3StatsReadLines 读一个 JSONL 文件并按行切开（行不带换行，末尾不留空串）。
func m3StatsReadLines(t *testing.T, path string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // 固定本机夹具路径
	if err != nil {
		t.Skipf("m3 stats fixture missing (%s): %v", path, err)
	}
	s := strings.TrimSuffix(string(raw), "\n")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	lines := make([][]byte, len(parts))
	for i := range parts {
		lines[i] = []byte(parts[i])
	}
	return lines
}

// m3StatsLoadExpected 读 Python 生成的期望 JSON（顶层是一个 map）。
func m3StatsLoadExpected(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(m3StatsDir, name)) //nolint:gosec // 固定本机夹具路径
	if err != nil {
		t.Skipf("m3 stats expected file missing (%s): %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", name, err)
	}
	return out
}

// m3StatsParseRows 把有效 JSON 行 ParseRow 成 []Row（坏行跳过，和 Python 聚合一致）。
func m3StatsParseRows(t *testing.T, lines [][]byte) []Row {
	t.Helper()
	rows := make([]Row, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(string(line)) == "" {
			continue
		}
		r, err := ParseRow(line)
		if err != nil {
			continue
		}
		rows = append(rows, *r)
	}
	return rows
}

func m3StatsNear(got, want float64) bool {
	if got == want {
		return true
	}
	if math.IsNaN(got) || math.IsNaN(want) || math.IsInf(got, 0) || math.IsInf(want, 0) {
		return false
	}
	return math.Abs(got-want) <= 1e-9*math.Max(1, math.Abs(want))
}

// m3StatsIgnoreKey 列出与旧 Python 夹具刻意不一致的字段：expected-*.json 是旧口径
// 产物，而 M5 之后「上游没回 credit 就用本地价目表估算」，且新增了 credit_source
// 标记。credit 的新口径由 credit_estimate_test.go 覆盖，这里只对拍其余字段。
func m3StatsIgnoreKey(key string) bool {
	return key == "credit" || key == "credit_source"
}

// m3StatsDiff 递归比较两个已经 JSON 归一化（数字都是 float64）的值。
// 数字允许 1e-9 的相对误差；字符串 / 布尔 / null / 键名 / 数组长度必须一致。
func m3StatsDiff(got, want any, path string) string {
	switch w := want.(type) {
	case nil:
		if got != nil {
			return fmt.Sprintf("%s: got %v, want null", path, got)
		}
		return ""
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: got %T, want object", path, got)
		}
		var missing, extra []string
		for k := range w {
			if m3StatsIgnoreKey(k) {
				continue
			}
			if _, found := g[k]; !found {
				missing = append(missing, k)
			}
		}
		for k := range g {
			if m3StatsIgnoreKey(k) {
				continue
			}
			if _, found := w[k]; !found {
				extra = append(extra, k)
			}
		}
		if len(missing) > 0 || len(extra) > 0 {
			sort.Strings(missing)
			sort.Strings(extra)
			return fmt.Sprintf("%s: keys mismatch missing=%v extra=%v", path, missing, extra)
		}
		keys := make([]string, 0, len(w))
		for k := range w {
			if m3StatsIgnoreKey(k) {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if d := m3StatsDiff(g[k], w[k], path+"."+k); d != "" {
				return d
			}
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok {
			return fmt.Sprintf("%s: got %T, want array", path, got)
		}
		if len(g) != len(w) {
			return fmt.Sprintf("%s: len got %d, want %d", path, len(g), len(w))
		}
		for i := range w {
			if d := m3StatsDiff(g[i], w[i], fmt.Sprintf("%s[%d]", path, i)); d != "" {
				return d
			}
		}
		return ""
	case float64:
		g, ok := got.(float64)
		if !ok {
			return fmt.Sprintf("%s: got %T, want number %v", path, got, w)
		}
		if m3StatsNear(g, w) {
			return ""
		}
		return fmt.Sprintf("%s: got %v, want %v", path, g, w)
	case string:
		g, ok := got.(string)
		if !ok || g != w {
			return fmt.Sprintf("%s: got %v, want %q", path, got, w)
		}
		return ""
	case bool:
		g, ok := got.(bool)
		if !ok || g != w {
			return fmt.Sprintf("%s: got %v, want %v", path, got, w)
		}
		return ""
	default:
		return fmt.Sprintf("%s: unsupported expected type %T", path, want)
	}
}

func m3StatsNormalize(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return normalized
}

func m3StatsCompareJSON(t *testing.T, name string, got, want any) {
	t.Helper()
	normalizedGot := m3StatsNormalize(t, got)
	normalizedWant := m3StatsNormalize(t, want)
	if d := m3StatsDiff(normalizedGot, normalizedWant, "$"); d != "" {
		t.Errorf("%s: %s", name, d)
	}
}

func TestPerfStatsFromLinesMatchesPython(t *testing.T) {
	lines := m3StatsReadLines(t, filepath.Join(m3StatsDir, "usage", "usage.jsonl"))
	expected := m3StatsLoadExpected(t, "expected-big.json")

	// 默认 wrapper：realm=intl，sample=5000，无时间窗口。
	got := PerfStatsFromLines(lines, PerfOptions{Realm: "intl"})
	m3StatsCompareJSON(t, "perf_default", got, expected["perf_default"])

	// 显式 Sample<=0 必须与默认 5000 一致。
	got = PerfStatsFromLines(lines, PerfOptions{Realm: "intl", Sample: 5000})
	m3StatsCompareJSON(t, "perf_default_explicit_sample", got, expected["perf_default"])
}

func TestPerfStatsSampleWindowMatchesPython(t *testing.T) {
	lines := m3StatsReadLines(t, filepath.Join(m3StatsDir, "usage", "usage.jsonl"))
	expected := m3StatsLoadExpected(t, "expected-big.json")

	got := PerfStatsFromLines(lines, PerfOptions{Sample: 40})
	m3StatsCompareJSON(t, "perf_sample40_all", got, expected["perf_sample40_all"])

	const now = 1797312600.0
	since := now - 6*3600
	until := now - 3600
	got = PerfStatsFromLines(lines, PerfOptions{Since: &since, Until: &until})
	m3StatsCompareJSON(t, "perf_window", got, expected["perf_window"])

	// 窗口外过严的边界不应崩溃：完全空的结果集。
	empty := PerfStatsFromLines(lines, PerfOptions{Since: &until, Until: &since})
	if empty["sampled"] != 0 {
		t.Errorf("inverted window sampled = %v, want 0", empty["sampled"])
	}
}

func TestPerfStatsRowsAgreeWithLinesOnFullRows(t *testing.T) {
	lines := m3StatsReadLines(t, filepath.Join(m3StatsDir, "usage", "usage.jsonl"))
	cleanLines := make([][]byte, 0, len(lines))
	rows := make([]Row, 0, len(lines))

	for _, line := range lines {
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			continue
		}
		if perfOutcomeFromMap(m) != "completed" {
			continue
		}
		complete := true
		for _, key := range []string{"ttft_ms", "gen_ms", "elapsed_ms", "tokens_per_sec", "cache_hit_pct"} {
			v, ok := m[key]
			if !ok || v == nil || asFloat(v) <= 0 {
				complete = false
				break
			}
		}
		if !complete {
			continue
		}
		r, err := ParseRow(line)
		if err != nil {
			continue
		}
		cleanLines = append(cleanLines, line)
		rows = append(rows, *r)
	}
	if len(rows) == 0 {
		t.Fatal("no clean completed rows in fixture; cannot exercise PerfStats([]Row)")
	}

	fromLines := PerfStatsFromLines(cleanLines, PerfOptions{Sample: len(cleanLines) + 100})
	fromRows := PerfStats(rows, PerfOptions{Sample: len(rows) + 100})
	m3StatsCompareJSON(t, "perf rows vs lines (clean subset)", fromRows, fromLines)
}

func TestPerfStatsEmptyInput(t *testing.T) {
	got := PerfStatsFromLines(nil, PerfOptions{})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"sampled", "success", "errors", "client_aborted"} {
		if v, ok := m[key].(float64); !ok || v != 0 {
			t.Errorf("%s = %v, want 0", key, m[key])
		}
	}
	if m["sample_capped"] != false {
		t.Errorf("sample_capped = %v, want false", m["sample_capped"])
	}
	for _, key := range []string{"sample_from", "success_rate_pct", "ttft_ms", "generation_ms", "wall_ms", "tokens_per_sec", "cache_hit_pct"} {
		if v, ok := m[key]; !ok || v != nil {
			t.Errorf("%s = %v (present=%v), want null", key, v, ok)
		}
	}
}
