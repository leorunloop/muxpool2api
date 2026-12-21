package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 日志缓冲相关常量。
const (
	// DefaultLogCapacity 是内存环形缓冲的容量，按当前规范。
	DefaultLogCapacity = 2000
	// msgMaxLen 单条日志最长字符数，超出截断，避免一条巨日志挤爆缓冲。
	msgMaxLen = 8000
	// DefaultLogTag 是无法推断分类时使用的标签。
	DefaultLogTag = "system"
)

// Entry 是一条内存日志，字段名按当前规范 /logs 返回保持一致。
type Entry struct {
	ID    int64  `json:"id"`
	TS    string `json:"ts"`
	Time  string `json:"time"`
	Level string `json:"level"`
	Tag   string `json:"tag"`
	Msg   string `json:"msg"`
}

// LogQuery 是 /logs 的过滤条件。
type LogQuery struct {
	Limit   int
	Level   string
	Tag     string
	Search  string
	SinceID int64
}

// LogPage 是 /logs 的响应体。
type LogPage struct {
	Total int     `json:"total"`
	Logs  []Entry `json:"logs"`
	MaxID int64   `json:"max_id"`
	Mode  string  `json:"mode"`
}

// LogStore 是线程安全的内存环形缓冲。
type LogStore struct {
	mu       sync.RWMutex
	buf      []Entry
	capacity int
	counter  int64
}

// NewLogStore 创建容量为 capacity 的缓冲；capacity <= 0 时用 DefaultLogCapacity。
func NewLogStore(capacity int) *LogStore {
	if capacity <= 0 {
		capacity = DefaultLogCapacity
	}
	return &LogStore{
		buf:      make([]Entry, 0, capacity),
		capacity: capacity,
	}
}

// Append 追加一条日志，返回落库后的条目（含自增 id）。
func (s *LogStore) Append(msg, level, tag string) Entry {
	msg = truncate(MaskText(strings.TrimSpace(msg)), msgMaxLen)
	level = normalizeLevel(level, msg)
	tag = normalizeTag(tag, msg)
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter++
	entry := Entry{
		ID:    s.counter,
		TS:    now.Format("2006-01-02 15:04:05"),
		Time:  now.Format("15:04:05"),
		Level: level,
		Tag:   tag,
		Msg:   msg,
	}
	if len(s.buf) >= s.capacity {
		copy(s.buf, s.buf[1:])
		s.buf[len(s.buf)-1] = entry
	} else {
		s.buf = append(s.buf, entry)
	}
	return entry
}

// Query 按 当前版本 get_logs 的语义过滤并返回一页。
func (s *LogStore) Query(q LogQuery) LogPage {
	s.mu.RLock()
	defer s.mu.RUnlock()

	needle := strings.ToLower(strings.TrimSpace(q.Search))
	filtered := make([]Entry, 0, len(s.buf))
	var maxID int64
	for _, entry := range s.buf {
		if entry.ID > maxID {
			maxID = entry.ID
		}
		if q.SinceID > 0 && entry.ID <= q.SinceID {
			continue
		}
		if q.Level != "" && !strings.EqualFold(entry.Level, strings.TrimSpace(q.Level)) {
			continue
		}
		if q.Tag != "" && !strings.EqualFold(entry.Tag, strings.TrimSpace(q.Tag)) {
			continue
		}
		if needle != "" &&
			!strings.Contains(strings.ToLower(entry.Msg), needle) &&
			!strings.Contains(strings.ToLower(entry.Tag), needle) {
			continue
		}
		filtered = append(filtered, entry)
	}

	// since_id 模式用于增量轮询，不能截断尾部；否则 limit 取最后 limit 条。
	if q.Limit > 0 && q.SinceID == 0 && len(filtered) > q.Limit {
		filtered = filtered[len(filtered)-q.Limit:]
	}

	return LogPage{Total: len(filtered), Logs: filtered, MaxID: maxID, Mode: "memory"}
}

// Clear 清空缓冲并把序号归零。
func (s *LogStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = s.buf[:0]
	s.counter = 0
}

// Len 返回当前缓冲条数。
func (s *LogStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.buf)
}

// Entries 返回缓冲快照（由旧到新）。
func (s *LogStore) Entries() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Entry, len(s.buf))
	copy(out, s.buf)
	return out
}

// ExportText 生成 /logs/export 的纯文本正文：每行 [ts] [level] [tag] msg。
func (s *LogStore) ExportText() string {
	entries := s.Entries()
	var sb strings.Builder
	for _, entry := range entries {
		sb.WriteString("[" + entry.TS + "] [" + entry.Level + "] [" + entry.Tag + "] " + MaskText(entry.Msg) + "\n")
	}
	return sb.String()
}

// 掩码规则：键值对、Bearer 令牌与 sk- 前缀密钥一律脱敏。
var (
	reSecretPair = regexp.MustCompile(`(?i)((?:accessToken|refreshToken|apiKey|api_key|password|panel_password)(?:"?\s*[:=]\s*"?))([^\s",;}\]]{3,})`)
	reBearer     = regexp.MustCompile(`(?i)(bearer\s+)([A-Za-z0-9._~+/=\-]{6,})`)
	reSkKey      = regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}`)
)

// MaskText 对日志文本做出口脱敏，可重复调用（幂等）。
func MaskText(text string) string {
	if text == "" {
		return ""
	}
	out := reSecretPair.ReplaceAllStringFunc(text, func(match string) string {
		loc := reSecretPair.FindStringSubmatchIndex(match)
		if loc == nil {
			return match
		}
		// 已经掩码过的值不再二次掩码，保证 MaskText 幂等。
		if strings.Contains(match[loc[2]:], "****") {
			return match
		}
		prefix := match[:loc[3]]
		return prefix + MaskSecret(match[loc[2]:])
	})
	out = reBearer.ReplaceAllStringFunc(out, func(match string) string {
		loc := reBearer.FindStringSubmatchIndex(match)
		if loc == nil {
			return match
		}
		return match[:loc[3]] + MaskSecret(match[loc[2]:])
	})
	out = reSkKey.ReplaceAllString(out, "sk-****")
	return out
}

// LogHandler 是双路 slog 处理器：一条日志同时落到 stderr 与内存缓冲。
type LogHandler struct {
	store *LogStore
	out   io.Writer
	level slog.Leveler
	mu    *sync.Mutex
	attrs []slog.Attr
}

// NewLogHandler 创建双路处理器；store 为 nil 时只写 out。
func NewLogHandler(out io.Writer, store *LogStore) *LogHandler {
	return &LogHandler{store: store, out: out, level: slog.LevelInfo, mu: &sync.Mutex{}}
}

// Enabled 报告该级别是否需要输出。
func (h *LogHandler) Enabled(_ context.Context, level slog.Level) bool {
	minLevel := slog.LevelInfo
	if h.level != nil {
		minLevel = h.level.Level()
	}
	return level >= minLevel
}

// Handle 写出一条日志：结构化一行到 stderr，同时入内存缓冲。
func (h *LogHandler) Handle(_ context.Context, record slog.Record) error {
	tag := ""
	fields := make([]string, 0, record.NumAttrs()+len(h.attrs))
	appendAttr := func(attr slog.Attr) {
		if attr.Key == "tag" {
			tag = attr.Value.String()
			return
		}
		fields = append(fields, attr.Key+"="+attr.Value.String())
	}
	for _, attr := range h.attrs {
		appendAttr(attr)
	}
	record.Attrs(func(attr slog.Attr) bool {
		appendAttr(attr)
		return true
	})

	msg := record.Message
	if len(fields) > 0 {
		msg += " " + strings.Join(fields, " ")
	}
	level := normalizeLevel(LevelString(record.Level), msg)

	if h.store != nil {
		h.store.Append(msg, level, tag)
	}
	if h.out == nil {
		return nil
	}

	payload := map[string]string{
		"time":  record.Time.Format("2006-01-02 15:04:05"),
		"level": level,
		"msg":   MaskText(msg),
	}
	if tag != "" {
		payload["tag"] = tag
	}
	line, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("序列化日志失败: %w", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := h.out.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("写日志失败: %w", err)
	}
	return nil
}

// WithAttrs 返回携带固定属性的处理器副本。
func (h *LogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	next := *h
	next.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &next
}

// WithGroup 返回分组处理器；本实现不引入分组嵌套，直接透传。
func (h *LogHandler) WithGroup(string) slog.Handler { return h }

// LevelString 把 slog 级别映射为 当前版本的 INFO/WARN/ERROR/DEBUG。
func LevelString(level slog.Level) string {
	switch {
	case level <= slog.LevelDebug:
		return "DEBUG"
	case level < slog.LevelWarn:
		return "INFO"
	case level < slog.LevelError:
		return "WARN"
	default:
		return "ERROR"
	}
}

// truncate 按字符数截断，避免中文被切坏。
func truncate(text string, limit int) string {
	if limit <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// normalizeLevel 归一化级别字符串；空值时按关键字推断。
func normalizeLevel(level, msg string) string {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "DEBUG":
		return "DEBUG"
	case "INFO", "INFORMATION":
		return "INFO"
	case "WARN", "WARNING":
		return "WARN"
	case "ERROR", "CRITICAL", "FATAL":
		return "ERROR"
	case "":
		return inferLevel(msg)
	default:
		return "INFO"
	}
}

// inferLevel 从消息文本推断级别，规则按当前规范。
func inferLevel(msg string) string {
	lowered := strings.ToLower(msg)
	if strings.Contains(lowered, "error") || strings.Contains(lowered, "traceback") || strings.Contains(msg, "失败") {
		return "ERROR"
	}
	if strings.Contains(lowered, "warn") || strings.Contains(msg, "警告") {
		return "WARN"
	}
	return "INFO"
}

// normalizeTag 归一化标签；空值时按关键字推断，最后兜底 system。
func normalizeTag(tag, msg string) string {
	if trimmed := strings.TrimSpace(tag); trimmed != "" {
		return trimmed
	}
	return inferTag(msg)
}

// inferTag 依据消息里的关键字猜测分类，猜不到就是 system。
func inferTag(msg string) string {
	lowered := strings.ToLower(msg)
	candidates := []struct {
		needle string
		tag    string
	}{
		{"account", "accounts"},
		{"账号", "accounts"},
		{"usage", "usage"},
		{"用量", "usage"},
		{"panel", "panel"},
		{"面板", "panel"},
		{"proxy", "proxy"},
		{"代理", "proxy"},
		{"upstream", "upstream"},
		{"上游", "upstream"},
		{"fallback", "upstream"},
		{"tool", "tools"},
	}
	for _, candidate := range candidates {
		if strings.Contains(lowered, candidate.needle) {
			return candidate.tag
		}
	}
	return DefaultLogTag
}
