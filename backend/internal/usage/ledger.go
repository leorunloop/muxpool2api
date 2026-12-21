package usage

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
)

// Ledger 是 usage.jsonl 的增量索引缓存。
//
// 每次查询都会 stat 文件：size 与 mtime 未变时直接复用已解析的行；文件只增长
// （同一 inode、前缀未变）时只解析尾部新增的字节；截断 / 轮转 / 原地改写
// 则丢弃索引整体重建。所有访问串行在 mu 上，并发查询不会重复做同一份解析。
//
// 10 万行账本下，常驻内存只保留解析后的 []Row（不再保留逐行的原始字节副本）；
// 需要原始行的 recent / perf 从磁盘尾部按需流式读取，重建也改成 bufio 流式
// 扫描，不再 os.ReadFile 整份文件。
type Ledger struct {
	path string

	mu        sync.RWMutex
	loaded    bool
	info      os.FileInfo
	size      int64
	mtime     int64
	consumed  int64  // 已消费到最后一个完整换行的字节偏移
	head      []byte // 文件头部指纹（检测同 inode 的截断重写）
	pendingAt bool   // rows 末尾那一行来自未换行的半行（下一次 feed 先弹出）
	rows      []Row
	nonEmpty  int // 非空行总数（含解析失败的坏行，供 recent 的 total 计数）
	rebuilds  int // 全量重建次数（测试/诊断用）
	appends   int // 增量续读次数
}

// ledgerTailChunk 是尾部逆序读取的块大小。
const ledgerTailChunk = int64(64 * 1024)

// NewLedger 新建一份账本增量索引。
func NewLedger(path string) *Ledger { return &Ledger{path: path} }

// Stats 返回（全量重建次数, 增量续读次数）。
func (l *Ledger) Stats() (rebuilds, appends int) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.rebuilds, l.appends
}

// Rows 返回账本当前全部可解析行的副本（测试 / 诊断用；热路径请用 ViewRows）。
func (l *Ledger) Rows() []Row {
	l.refresh()
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Row, len(l.rows))
	copy(out, l.rows)
	return out
}

// ViewRows 在读锁下把账本的解析行直接交给 fn 遍历，不复制切片。
// fn 必须只读、不得保留 rows（其底层数组只在下一次 refresh 前有效）。
func (l *Ledger) ViewRows(fn func(rows []Row)) {
	l.refresh()
	l.mu.RLock()
	defer l.mu.RUnlock()
	fn(l.rows)
}

// RowCount 返回当前可解析行数。
func (l *Ledger) RowCount() int {
	l.refresh()
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.rows)
}

// NonEmptyLines 返回账本里的非空行总数（含解析不了的坏行），不读原始字节。
func (l *Ledger) NonEmptyLines() int {
	l.refresh()
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.nonEmpty
}

// Stamp 刷新索引后返回账本文件当前的 size 与 mtime（纳秒），供响应缓存拼键。
func (l *Ledger) Stamp() (size, mtime int64) {
	l.refresh()
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.size, l.mtime
}

// refresh 检查文件变化并按需增量或全量重扫。
func (l *Ledger) refresh() {
	l.mu.Lock()
	defer l.mu.Unlock()

	info, err := os.Stat(l.path)
	if err != nil {
		if l.loaded {
			l.loaded = false
			l.info = nil
			l.size, l.mtime, l.consumed = 0, 0, 0
			l.pendingAt = false
			l.head = nil
			l.rows = nil
			l.nonEmpty = 0
		}
		return
	}
	if l.loaded && info.Size() == l.size && info.ModTime().UnixNano() == l.mtime {
		return
	}
	if l.loaded && l.info != nil && os.SameFile(l.info, info) && info.Size() > l.size && l.sameHead() {
		chunk, rerr := readAtRange(l.path, l.consumed, info.Size()-l.consumed)
		if rerr == nil {
			l.feed(chunk)
			l.info, l.size, l.mtime = info, info.Size(), info.ModTime().UnixNano()
			l.appends++
			return
		}
	}
	l.rebuild(info)
}

// rebuild 丢掉索引，从文件头以 bufio 流式重扫（不再整份读进内存）。
//
// 先数一遍换行符做一次性精确预分配：append 的 doubling 会把容量撑到 1.2–2
// 倍，10 万行下光是多余容量就多占 6–30 MB，并且这些页在重扫期间全被驻留。
// 再用 ReadSlice 直接切读缓冲（不产生逐行 []byte 垃圾），峰值只留下最终
// 那份 []Row 与本行解析出的字符串。
func (l *Ledger) rebuild(info os.FileInfo) {
	f, err := os.Open(l.path) //nolint:gosec // 账本路径由配置决定
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	head := make([]byte, 64)
	n, _ := f.ReadAt(head, 0)

	l.nonEmpty = 0
	l.pendingAt = false
	l.consumed = 0
	l.head = append([]byte{}, head[:n]...)
	l.rows = make([]Row, 0, countNewlines(f)+1)
	_, _ = f.Seek(0, io.SeekStart)

	reader := bufio.NewReaderSize(f, 64*1024)
	var carried []byte
	for {
		line, rerr := reader.ReadSlice('\n')
		if errors.Is(rerr, bufio.ErrBufferFull) {
			// 超过读缓冲的长行：拼起来，等下一次读到换行为止。
			carried = append(carried, line...)
			continue
		}
		if len(carried) > 0 {
			carried = append(carried, line...)
			line = carried
			carried = nil
		}
		if len(line) > 0 {
			if line[len(line)-1] == '\n' {
				l.addLine(line[:len(line)-1])
				l.consumed += int64(len(line))
			} else if len(bytes.TrimSpace(line)) > 0 {
				// 文件尾部尚未换行的半行：与增量 feed 一样当作临时行。
				if row, perr := ParseRow(bytes.TrimSpace(line)); perr == nil {
					l.rows = append(l.rows, *row)
					l.nonEmpty++
					l.pendingAt = true
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	l.info, l.size, l.mtime = info, info.Size(), info.ModTime().UnixNano()
	l.loaded = true
	l.rebuilds++
}

// countNewlines 顺序读一遍文件数换行符（只数不存）；调用方负责之后 Seek(0)。
func countNewlines(f *os.File) int {
	buf := make([]byte, 256*1024)
	n := 0
	for {
		m, rerr := f.Read(buf)
		n += bytes.Count(buf[:m], []byte{'\n'})
		if rerr != nil {
			return n
		}
	}
}

// feed 消化一段新字节：完整行直接入索引，末尾没有换行的半行当作临时行
// （下次有新增字节时先弹出它，再按完整行重新解析）。
func (l *Ledger) feed(chunk []byte) {
	if l.pendingAt {
		l.rows = l.rows[:len(l.rows)-1]
		l.nonEmpty--
		l.pendingAt = false
	}
	buf := chunk
	for {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			break
		}
		l.addLine(buf[:i])
		l.consumed += int64(i + 1)
		buf = buf[i+1:]
	}
	if len(bytes.TrimSpace(buf)) > 0 {
		if row, err := ParseRow(bytes.TrimSpace(buf)); err == nil {
			l.rows = append(l.rows, *row)
			l.nonEmpty++
			l.pendingAt = true
		}
	}
}

// sameHead 确认文件头部仍是上次见到的那 64 字节（防止同 inode 的截断重写）。
func (l *Ledger) sameHead() bool {
	if len(l.head) == 0 {
		return true
	}
	cur, err := readAtRange(l.path, 0, int64(len(l.head)))
	if err != nil {
		return false
	}
	return bytes.Equal(cur, l.head)
}

// addLine 解析一行完整行（不含换行）；坏行只计入 nonEmpty，不进 rows。
func (l *Ledger) addLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	l.nonEmpty++
	if row, err := ParseRow(trimmed); err == nil {
		l.rows = append(l.rows, *row)
	}
}

// ScanTail 从文件尾部向开头逐行回调非空原始行（新→旧），直到 fn 返回 false。
// 只按块逆序读文件尾部，不把整份账本读进内存；返回找到的行数。
func (l *Ledger) ScanTail(fn func(line []byte) bool) int {
	l.refresh()
	l.mu.RLock()
	size := l.size
	l.mu.RUnlock()
	if size <= 0 {
		return 0
	}
	f, err := os.Open(l.path) //nolint:gosec // 账本路径由配置决定
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()

	found := 0
	var rest []byte // 已读到但尚未处理的字节（比当前块更新的部分）
	pos := size
	for pos > 0 {
		n := ledgerTailChunk
		if n > pos {
			n = pos
		}
		pos -= n
		chunk := make([]byte, n+int64(len(rest)))
		if _, rerr := f.ReadAt(chunk[:n], pos); rerr != nil && !errors.Is(rerr, io.EOF) {
			return found
		}
		copy(chunk[n:], rest)
		rest = chunk

		// rest 里按 '\n' 分段：第一段可能是被块边界截断的半行（pos>0 且尚未
		// 碰到文件开头），处理前要保留到下一块；其余完整行从后往前回调。
		parts := bytes.Split(rest, []byte("\n"))
		start := 0
		if pos > 0 {
			rest = append([]byte{}, parts[0]...)
			start = 1
		} else {
			rest = nil
		}
		last := len(parts)
		if last > start && len(parts[last-1]) == 0 {
			last-- // 最后一个换行后的空段
		}
		for i := last - 1; i >= start; i-- {
			line := parts[i]
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			found++
			if !fn(line) {
				return found
			}
		}
	}
	return found
}

// TailLines 返回账本末尾最多 limit 条原始行（按文件顺序，不含行尾换行）。
func (l *Ledger) TailLines(limit int) [][]byte {
	if limit <= 0 {
		return nil
	}
	out := make([][]byte, 0, limit)
	l.ScanTail(func(line []byte) bool {
		out = append(out, append([]byte{}, line...))
		return len(out) < limit
	})
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// readAtRange 从 offset 起读 n 字节。
func readAtRange(path string, offset, n int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // 账本路径由配置决定
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, offset)
	if err != nil && got == 0 {
		return nil, err
	}
	return buf[:got], nil
}
