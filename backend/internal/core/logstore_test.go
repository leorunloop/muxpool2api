package core

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// TestConcurrentAppend 验证并发写入下 id 唯一、容量封顶。
func TestConcurrentAppend(t *testing.T) {
	store := NewLogStore(50)
	const goroutines = 8
	const perGoroutine = 50

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			for j := 0; j < perGoroutine; j++ {
				store.Append("并发写入", "INFO", "test")
			}
		}(i)
	}
	wg.Wait()

	if got := store.Len(); got != 50 {
		t.Fatalf("环形缓冲应封顶 50 条，实际 %d", got)
	}
	entries := store.Entries()
	seen := make(map[int64]struct{}, len(entries))
	var lastID int64
	for _, entry := range entries {
		if _, dup := seen[entry.ID]; dup {
			t.Fatalf("日志 id 重复: %d", entry.ID)
		}
		seen[entry.ID] = struct{}{}
		if entry.ID <= lastID {
			t.Fatalf("日志 id 应递增，%d 出现在 %d 之后", entry.ID, lastID)
		}
		lastID = entry.ID
	}
	if want := int64(goroutines * perGoroutine); lastID != want {
		t.Fatalf("自增计数应为 %d，实际 %d", want, lastID)
	}
}

// TestMasking 确认出口脱敏覆盖任务要求的四类字段。
func TestMasking(t *testing.T) {
	store := NewLogStore(10)
	cases := []struct {
		msg     string
		secrets []string
	}{
		{`login ok accessToken=abcdefgh12345678`, []string{"abcdefgh12345678"}},
		{`refresh refreshToken: zyxwvuts9876543210`, []string{"zyxwvuts9876543210"}},
		{`headers apiKey=sk-1234567890abcdef`, []string{"sk-1234567890abcdef"}},
		{`config password=hunter2hunter2`, []string{"hunter2hunter2"}},
		{`Authorization: Bearer abc.def.ghi123456`, []string{"abc.def.ghi123456"}},
	}
	for _, tc := range cases {
		entry := store.Append(tc.msg, "INFO", "test")
		for _, secret := range tc.secrets {
			if strings.Contains(entry.Msg, secret) {
				t.Fatalf("日志未脱敏，仍含 %q: %s", secret, entry.Msg)
			}
		}
		if !strings.Contains(entry.Msg, "****") {
			t.Fatalf("日志应含掩码标记: %s", entry.Msg)
		}
	}

	// 幂等：重复掩码不应继续吃掉字符。
	once := MaskText(`apiKey=sk-1234567890abcdef`)
	twice := MaskText(once)
	if once != twice {
		t.Fatalf("掩码应幂等\n once=%s\ntwice=%s", once, twice)
	}
}

// TestQueryFilters 覆盖 limit/level/tag/search/since_id 语义。
func TestQueryFilters(t *testing.T) {
	store := NewLogStore(100)
	store.Append("账号池刷新完成", "INFO", "accounts")
	store.Append("上游超时 warn", "", "")
	store.Append("请求失败 error", "ERROR", "proxy")

	info := store.Query(LogQuery{Level: "info"})
	if info.Total != 1 || info.Logs[0].Msg != "账号池刷新完成" {
		t.Fatalf("INFO 过滤不正确: %+v", info.Logs)
	}

	warn := store.Query(LogQuery{Level: "WARN"})
	if warn.Total != 1 || warn.Logs[0].Msg != "上游超时 warn" {
		t.Fatalf("WARN 过滤不正确: %+v", warn.Logs)
	}

	byTag := store.Query(LogQuery{Tag: "ACCOUNTS"})
	if byTag.Total != 1 || byTag.Logs[0].Tag != "accounts" {
		t.Fatalf("tag 过滤应忽略大小写: %+v", byTag.Logs)
	}

	bySearch := store.Query(LogQuery{Search: "失败"})
	if bySearch.Total != 1 || bySearch.Logs[0].Level != "ERROR" {
		t.Fatalf("search 过滤不正确: %+v", bySearch.Logs)
	}

	limited := store.Query(LogQuery{Limit: 2})
	if limited.Total != 2 || limited.Logs[1].Msg != "请求失败 error" {
		t.Fatalf("limit 应取最后 N 条: %+v", limited.Logs)
	}
	if limited.Mode != "memory" {
		t.Fatalf("mode 应为 memory，实际 %s", limited.Mode)
	}

	all := store.Query(LogQuery{})
	if all.MaxID != 3 {
		t.Fatalf("max_id 应为 3，实际 %d", all.MaxID)
	}
	incremental := store.Query(LogQuery{SinceID: 2})
	if incremental.Total != 1 || incremental.Logs[0].ID != 3 {
		t.Fatalf("since_id 过滤不正确: %+v", incremental.Logs)
	}
}

// TestRingBufferDropsOldest 覆盖超过容量后丢最旧记录。
func TestRingBufferDropsOldest(t *testing.T) {
	store := NewLogStore(3)
	for i := 0; i < 5; i++ {
		store.Append("第 "+string(rune('0'+i))+" 条", "INFO", "ring")
	}
	entries := store.Entries()
	if len(entries) != 3 {
		t.Fatalf("容量应为 3，实际 %d", len(entries))
	}
	if entries[0].ID != 3 || entries[2].ID != 5 {
		t.Fatalf("应保留最后 3 条（id 3-5），实际 %+v", entries)
	}
}

// TestLogHandlerDualWrite 确认一行日志同时进 stderr 与内存缓冲。
func TestLogHandlerDualWrite(t *testing.T) {
	var buf bytes.Buffer
	store := NewLogStore(10)
	handler := NewLogHandler(&buf, store)
	logger := slog.New(handler)

	logger.Error("面板登录失败 password=hunter2hunter2", "tag", "panel", "ip", "127.0.0.1")

	if store.Len() != 1 {
		t.Fatalf("内存缓冲应有 1 条，实际 %d", store.Len())
	}
	entry := store.Entries()[0]
	if entry.Level != "ERROR" {
		t.Fatalf("级别应为 ERROR，实际 %s", entry.Level)
	}
	if entry.Tag != "panel" {
		t.Fatalf("标签应来自属性，实际 %s", entry.Tag)
	}
	if strings.Contains(entry.Msg, "127.0.0.1") == false {
		t.Fatalf("msg 应带上非敏感属性: %s", entry.Msg)
	}
	if strings.Contains(entry.Msg, "hunter2hunter2") {
		t.Fatalf("内存日志未脱敏: %s", entry.Msg)
	}

	stderr := buf.String()
	if !strings.Contains(stderr, `"level":"ERROR"`) {
		t.Fatalf("stderr 应输出结构化行: %s", stderr)
	}
	if strings.Contains(stderr, "hunter2hunter2") {
		t.Fatalf("stderr 未脱敏: %s", stderr)
	}
}

// TestExportText 确认导出格式与脱敏。
func TestExportText(t *testing.T) {
	store := NewLogStore(10)
	store.Append("启动完成", "INFO", "system")
	store.Append("apiKey=sk-1234567890abcdef", "WARN", "settings")

	text := store.ExportText()
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("应导出 2 行，实际 %d: %s", len(lines), text)
	}
	if !strings.Contains(lines[0], "[INFO] [system] 启动完成") {
		t.Fatalf("导出行格式不正确: %s", lines[0])
	}
	if strings.Contains(lines[1], "sk-1234567890abcdef") {
		t.Fatalf("导出未脱敏: %s", lines[1])
	}
}

// TestClear 覆盖清空语义。
func TestClear(t *testing.T) {
	store := NewLogStore(5)
	store.Append("a", "INFO", "t")
	store.Clear()
	if store.Len() != 0 {
		t.Fatalf("清空后应为 0 条，实际 %d", store.Len())
	}
	if page := store.Query(LogQuery{}); page.Total != 0 || page.MaxID != 0 {
		t.Fatalf("清空后查询应为空: %+v", page)
	}
}
