package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/gofrs/flock"
)

// LedgerFile 是默认账本文件名。
const LedgerFile = "usage.jsonl"

// Store 是 usage.jsonl 的并发安全追加器。
//
// 进程内用 sync.Mutex 串行化，跨进程靠独立的 <path>.lock 文件 flock 互斥
// （不锁数据文件本身，避免阻塞读侧），落盘用 O_APPEND 上的单次 write。
type Store struct {
	path   string
	mu     sync.Mutex
	logger *slog.Logger
}

// NewStore 构造账本追加器。path 为空时跳到临时目录，避免写到当前目录。
func NewStore(path string, logger *slog.Logger) *Store {
	if logger == nil {
		logger = slog.Default()
	}
	if path == "" {
		path = filepath.Join(os.TempDir(), "muxpool2api-usage", LedgerFile)
	}
	return &Store{path: path, logger: logger}
}

// Path 返回账本绝对路径。
func (s *Store) Path() string { return s.path }

// Append 把一行对象序列化后原子追加。
func (s *Store) Append(row any) error {
	data, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("usage 行序列化失败: %w", err)
	}
	return s.AppendRaw(data)
}

// AppendRaw 原子追加一行 JSON（会自动去掉尾部换行并补一个）。
func (s *Store) AppendRaw(line []byte) error {
	payload := make([]byte, 0, len(line)+1)
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	payload = append(payload, line...)
	payload = append(payload, '\n')

	dir := filepath.Dir(s.path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // 目录权限按当前规范，账本与面板读同一目录
			return fmt.Errorf("创建 usage 目录失败: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	lockPath := s.path + ".lock"
	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return fmt.Errorf("获取 usage 锁失败: %w", err)
	}
	defer func() { _ = fl.Unlock() }()

	f, err := os.OpenFile(s.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644) //nolint:gosec // 文件权限按当前规范 usage.jsonl（0644）
	if err != nil {
		return fmt.Errorf("打开 usage 账本失败: %w", err)
	}
	defer func() { _ = f.Close() }()

	n, err := f.Write(payload)
	if err != nil || n != len(payload) {
		if err == nil {
			err = io.ErrShortWrite
		}
		return fmt.Errorf("写 usage 账本失败: %w", err)
	}
	return nil
}

// Record 追加一行并在失败时只记 warn，不影响调用方（推理请求）。
func (s *Store) Record(row any) {
	if err := s.Append(row); err != nil && s.logger != nil {
		s.logger.Warn("usage 记录写入失败", "path", s.path, "err", err)
	}
}

// ErrEmptyLine 表示空行（不是错误，只是跳过）。
var ErrEmptyLine = errors.New("empty usage line")
