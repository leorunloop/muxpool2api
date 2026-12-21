package usage

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func ledgerLine(model string) string {
	return `{"at":1797291000,"model":"` + model + `","outcome":"completed","prompt_tokens":10,"completion_tokens":1,"total_tokens":11,"realm":"intl","account":"u1"}`
}

// TestLedgerIncrementalAppend 只追加时复用索引，不重扫前缀。
func TestLedgerIncrementalAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	body := ledgerLine("m1") + "\n" + ledgerLine("m2") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(path)
	if got := len(l.Rows()); got != 2 {
		t.Fatalf("初始行数 = %d", got)
	}
	r, a := l.Stats()
	if r != 1 || a != 0 {
		t.Fatalf("初始 stats = (%d,%d)，期望 (1,0)", r, a)
	}
	// 未变化：不重扫。
	_ = l.Rows()
	l.ViewRows(func([]Row) {})
	if r, a = l.Stats(); r != 1 || a != 0 {
		t.Fatalf("未变化时 stats = (%d,%d)", r, a)
	}
	// 追加两行 → 只增量。
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录里的账本文件
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(ledgerLine("m3") + "\n" + ledgerLine("m4") + "\n")
	_ = f.Close()
	if got := len(l.Rows()); got != 4 {
		t.Fatalf("追加后行数 = %d", got)
	}
	if r, a = l.Stats(); r != 1 || a != 1 {
		t.Fatalf("追加后 stats = (%d,%d)，期望 (1,1)", r, a)
	}
	if got := l.Rows()[3].Model; got != "m4" {
		t.Fatalf("最后一行 model = %q", got)
	}
}

// TestLedgerRebuildOnTruncate 截断与轮转都会触发重建。
func TestLedgerRebuildOnTruncate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	if err := os.WriteFile(path, []byte(ledgerLine("m1")+"\n"+ledgerLine("m2")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(path)
	if got := len(l.Rows()); got != 2 {
		t.Fatalf("行数 = %d", got)
	}
	// 截断成更短的内容（同 inode）→ 必须重建而不是续读。
	if err := os.WriteFile(path, []byte(ledgerLine("only")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := l.Rows()
	if len(rows) != 1 || rows[0].Model != "only" {
		t.Fatalf("截断后读到 %d 行: %+v", len(rows), rows)
	}
	if r, _ := l.Stats(); r != 2 {
		t.Fatalf("截断后 rebuilds = %d，期望 2", r)
	}
	// 轮转：新文件、新 inode，同名替换 → 重建。
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(ledgerLine("rot1")+"\n"+ledgerLine("rot2")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	rows = l.Rows()
	if len(rows) != 2 || rows[0].Model != "rot1" {
		t.Fatalf("轮转后读到 %d 行: %+v", len(rows), rows)
	}
	if r, _ := l.Stats(); r != 3 {
		t.Fatalf("轮转后 rebuilds = %d，期望 3", r)
	}
}

// TestLedgerPartialLine 文件尾部没有换行时先当半行，补齐后重新解析。
func TestLedgerPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	if err := os.WriteFile(path, []byte(ledgerLine("p1")), 0o600); err != nil { // 无换行
		t.Fatal(err)
	}
	l := NewLedger(path)
	if got := len(l.Rows()); got != 1 {
		t.Fatalf("半行应可见，行数 = %d", got)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录里的账本文件
	_, _ = f.WriteString("\n" + ledgerLine("p2") + "\n")
	_ = f.Close()
	rows := l.Rows()
	if len(rows) != 2 || rows[0].Model != "p1" || rows[1].Model != "p2" {
		t.Fatalf("补齐半行后 = %+v", rows)
	}
}

// TestLedgerConcurrent Rows 在并发读取 + 追加下不丢行、不重复（-race 覆盖）。
func TestLedgerConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	if err := os.WriteFile(path, []byte(ledgerLine("c0")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(path)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				_ = l.Rows()
			}
		}()
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录里的账本文件
	for i := 1; i <= 20; i++ {
		_, _ = f.WriteString(ledgerLine("c"+strings.Repeat("x", i%3)) + "\n")
	}
	_ = f.Close()
	wg.Wait()
	if got := len(l.Rows()); got != 21 {
		t.Fatalf("并发后行数 = %d，期望 21", got)
	}
}
