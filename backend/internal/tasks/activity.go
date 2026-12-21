// Package tasks ports the Python implementation's account task subsystem:
// activity history, check-in / daily-chat attempts, growth tasks and the
// background scheduler.
package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

// Activity history file and retention constants, aligned with 现有实现
const (
	// ActivityFile is the append-only JSONL ledger kept beside usage.jsonl.
	ActivityFile = "activity_history.jsonl"
	// DefaultRange is the default `range` filter.
	DefaultRange = "7d"
	// DefaultLimit is the default number of rows returned.
	DefaultLimit = 100
	// MaxLimit is the hard cap on returned rows.
	MaxLimit = 1000
	// MaxRecords is the number of newest rows compaction retains.
	MaxRecords = 5000
	// MaxAgeDays is the retention window in days.
	MaxAgeDays = 90
	// CompactTriggerBytes triggers compaction once the file grows beyond 2 MB.
	CompactTriggerBytes = 2_000_000
	// CompactIntervalSeconds is the compaction cadence (6 hours).
	CompactIntervalSeconds = 6 * 60 * 60
	// MaxMessage is the longest message kept in a row.
	MaxMessage = 200
)

// Activity task kinds.
const (
	TaskCheckin   = "checkin"
	TaskDailyChat = "daily_chat"
)

// Activity triggers.
const (
	TriggerScheduler     = "scheduler"
	TriggerManual        = "manual"
	TriggerAccountAdd    = "account_add"
	TriggerAccountImport = "account_import"
	TriggerUnknown       = "unknown"
)

// ErrInvalidActivityQuery wraps filter validation failures (HTTP 400).
var ErrInvalidActivityQuery = errors.New("invalid activity query")

// ActivityRow is the whitelisted, projected shape of one activity_history line.
//
// The JSON tags are exactly the allowed field set: anything else found in the
// file is dropped on read, and only these fields are ever written.
type ActivityRow struct {
	TS       string `json:"ts"`
	UID      string `json:"uid"`
	Nickname string `json:"nickname"`
	Realm    string `json:"realm"`
	Task     string `json:"task"`
	Trigger  string `json:"trigger"`
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
}

// ActivityFilters is the canonical echo of the applied filters.
type ActivityFilters struct {
	UID    string `json:"uid"`
	Task   string `json:"task"`
	Result string `json:"result"`
}

// ActivityPage is the GET /activity/history response payload.
type ActivityPage struct {
	Rows    []ActivityRow   `json:"rows"`
	Total   int             `json:"total"`
	Limit   int             `json:"limit"`
	Range   string          `json:"range"`
	Filters ActivityFilters `json:"filters"`
}

// ActivityQuery carries the raw query-string values. Limit is kept as a
// string so an unparsable value can fall back to the default, matching Python.
type ActivityQuery struct {
	Range  string
	UID    string
	Task   string
	Result string
	Limit  string
}

var activityRanges = map[string]int{
	"1d":  1,
	"7d":  7,
	"30d": 30,
	"90d": 90,
}

var activityRangeOrder = []string{"today", "1d", "7d", "30d", "90d", "all"}

var activityResultAliases = map[string]string{
	"ok":        "ok",
	"success":   "ok",
	"succeeded": "ok",
	"fail":      "failed",
	"failed":    "failed",
	"failure":   "failed",
}

var activityTasks = []string{TaskCheckin, TaskDailyChat}

var activityTriggers = map[string]bool{
	TriggerScheduler:     true,
	TriggerManual:        true,
	TriggerAccountAdd:    true,
	TriggerAccountImport: true,
	TriggerUnknown:       true,
}

var activityRealms = map[string]bool{"cn": true, "intl": true}

// redactPatterns is the port of activity.py's _REDACT_PATTERNS. Order matters:
// authorization schemes are consumed before generic token assignments.
var redactPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)\b(?:access[_-]?token|refresh[_-]?token|api[_-]?key|apikey|authorization|cookie|set-cookie|password|secret|token)\b\s*[:=]\s*\S+`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}\b`),
	regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`),
	regexp.MustCompile(`\b[A-Za-z0-9+/]{40,}={0,2}\b`),
}

// SafeMessage collapses whitespace, removes credential-like substrings and
// truncates to MaxMessage runes. It is idempotent and applied on both write
// and read.
func SafeMessage(message string) string {
	text := strings.Join(strings.Fields(message), " ")
	for _, pattern := range redactPatterns {
		text = pattern.ReplaceAllString(text, "[redacted]")
	}
	runes := []rune(text)
	if len(runes) > MaxMessage {
		text = string(runes[:MaxMessage])
	}
	return text
}

// truncateRunes mirrors Python's str[:n].
func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}

// rawString extracts a string from a raw JSON value the way Python's str()
// would for the common primitive cases.
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "true" {
		return "True"
	}
	if trimmed == "false" {
		return "False"
	}
	if trimmed == "null" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return ""
	}
	return trimmed
}

var truthyStrings = map[string]bool{
	"1": true, "true": true, "yes": true, "ok": true, "success": true,
}

// rawTruthy ports the lenient boolean coercion used when reading `ok`.
func rawTruthy(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	if trimmed == "true" {
		return true
	}
	if trimmed == "false" {
		return false
	}
	var number float64
	if err := json.Unmarshal(raw, &number); err == nil {
		return number != 0
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return truthyStrings[strings.ToLower(strings.TrimSpace(s))]
	}
	return false
}

// projectRaw applies the strict whitelist and redaction to a raw JSON object.
func projectRaw(raw map[string]json.RawMessage) ActivityRow {
	row := ActivityRow{
		TS:       truncateRunes(rawString(raw["ts"]), 40),
		UID:      truncateRunes(rawString(raw["uid"]), 80),
		Nickname: truncateRunes(rawString(raw["nickname"]), 120),
		Realm:    rawString(raw["realm"]),
		Task:     rawString(raw["task"]),
		Trigger:  rawString(raw["trigger"]),
		OK:       rawTruthy(raw["ok"]),
		Message:  SafeMessage(rawString(raw["message"])),
	}
	if !activityRealms[row.Realm] {
		row.Realm = ""
	}
	if row.Task != TaskCheckin && row.Task != TaskDailyChat {
		row.Task = ""
	}
	if !activityTriggers[row.Trigger] {
		row.Trigger = TriggerUnknown
	}
	return row
}

// project normalizes a struct produced by our own code.
func project(row ActivityRow) ActivityRow {
	row.TS = truncateRunes(row.TS, 40)
	row.UID = truncateRunes(row.UID, 80)
	row.Nickname = truncateRunes(row.Nickname, 120)
	if !activityRealms[row.Realm] {
		row.Realm = ""
	}
	if row.Task != TaskCheckin && row.Task != TaskDailyChat {
		row.Task = ""
	}
	if !activityTriggers[row.Trigger] {
		row.Trigger = TriggerUnknown
	}
	row.Message = SafeMessage(row.Message)
	return row
}

// readRawRows parses a JSONL file, skipping blank and malformed lines.
func readRawRows(path string) ([]map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is the configured usage ledger
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	lines := bytes.Split(data, []byte("\n"))
	rows := make([]map[string]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(line, &raw); err != nil || raw == nil {
			continue
		}
		rows = append(rows, raw)
	}
	return rows, nil
}

// marshalActivityRow encodes one row without HTML escaping, matching Python's
// ensure_ascii=False output for the characters we normally log.
func marshalActivityRow(row ActivityRow) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(row); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// ActivityStore is the concurrency-safe activity_history.jsonl store.
type ActivityStore struct {
	path   string
	now    func() time.Time
	logger *slog.Logger
}

// NewActivityStore constructs a store rooted at usageDir.
func NewActivityStore(usageDir string, now func() time.Time, logger *slog.Logger) *ActivityStore {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ActivityStore{
		path:   filepath.Join(usageDir, ActivityFile),
		now:    now,
		logger: logger,
	}
}

// Path returns the ledger path.
func (s *ActivityStore) Path() string { return s.path }

// activityMu serializes every activity read-modify-write in this process. The
// flock beneath it guards against other processes sharing the same usage dir.
var (
	activityMu             sync.Mutex
	activityLastCompaction = make(map[string]time.Time)
)

// activityCutoff returns the inclusive lower bound for a range key and
// whether a lower bound applies. `today` is local calendar midnight, not a
// rolling 24 hours, and is derived from the wall clock date (DST-safe).
func activityCutoff(rangeKey string, now time.Time) (time.Time, bool) {
	switch rangeKey {
	case "today":
		local := now.In(now.Location())
		return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location()), true
	case "all":
		return time.Time{}, false
	}
	days, ok := activityRanges[rangeKey]
	if !ok {
		return time.Time{}, false
	}
	return now.Add(-time.Duration(days) * 24 * time.Hour), true
}

// validActivityRange reports whether rangeKey names a known range.
func validActivityRange(rangeKey string) bool {
	if rangeKey == "today" || rangeKey == "all" {
		return true
	}
	_, ok := activityRanges[rangeKey]
	return ok
}

// tsLayouts are accepted timestamp spellings (datetime.fromisoformat in Python
// accepts all of these).
var tsLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999-0700",
	"2006-01-02T15:04:05-0700",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05Z07:00",
	"2006-01-02 15:04:05.999999999-0700",
	"2006-01-02 15:04:05-0700",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

// parseTS parses a timestamp; naive values are interpreted in local time.
func parseTS(value string) (time.Time, bool) {
	text := strings.TrimSpace(value)
	if text == "" {
		return time.Time{}, false
	}
	for _, layout := range tsLayouts {
		if t, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// readProjects loads and projects all rows in file order (oldest first).
func (s *ActivityStore) readProjects() ([]ActivityRow, error) {
	raws, err := readRawRows(s.path)
	if err != nil {
		return nil, err
	}
	rows := make([]ActivityRow, 0, len(raws))
	for _, raw := range raws {
		rows = append(rows, projectRaw(raw))
	}
	return rows, nil
}

// Query applies range/uid/task/result filters and returns newest-first rows.
func (s *ActivityStore) Query(query ActivityQuery) (ActivityPage, error) {
	rangeKey := strings.ToLower(strings.TrimSpace(query.Range))
	if rangeKey == "" {
		rangeKey = DefaultRange
	}
	if !validActivityRange(rangeKey) {
		return ActivityPage{}, fmt.Errorf("%w: range must be one of: %s", ErrInvalidActivityQuery, strings.Join(activityRangeOrder, ", "))
	}
	task := strings.TrimSpace(query.Task)
	if task != "" && task != TaskCheckin && task != TaskDailyChat {
		return ActivityPage{}, fmt.Errorf("%w: task must be one of: %s", ErrInvalidActivityQuery, strings.Join(activityTasks, ", "))
	}
	result := strings.ToLower(strings.TrimSpace(query.Result))
	if result != "" {
		canonical, ok := activityResultAliases[result]
		if !ok {
			return ActivityPage{}, fmt.Errorf("%w: result must be one of: ok, failed", ErrInvalidActivityQuery)
		}
		result = canonical
	}
	limit := DefaultLimit
	if strings.TrimSpace(query.Limit) != "" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(query.Limit)); err == nil {
			limit = parsed
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	uid := strings.TrimSpace(query.UID)

	now := s.now()
	cutoff, hasCutoff := activityCutoff(rangeKey, now)

	rows, err := s.readProjects()
	if err != nil {
		return ActivityPage{}, err
	}
	matched := make([]ActivityRow, 0, len(rows))
	// The file is append-ordered, so reverse iteration is newest-first.
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if uid != "" && row.UID != uid {
			continue
		}
		if task != "" && row.Task != task {
			continue
		}
		if result != "" && row.OK != (result == "ok") {
			continue
		}
		if hasCutoff {
			ts, ok := parseTS(row.TS)
			// An unparsable timestamp cannot prove it is inside a bounded
			// range, so it is excluded (range=all has no lower bound).
			if !ok || ts.Before(cutoff) {
				continue
			}
		}
		matched = append(matched, row)
	}
	page := ActivityPage{
		Rows:  make([]ActivityRow, 0, min(len(matched), limit)),
		Total: len(matched),
		Limit: limit,
		Range: rangeKey,
		Filters: ActivityFilters{
			UID:    uid,
			Task:   task,
			Result: result,
		},
	}
	if len(matched) > limit {
		page.Rows = append(page.Rows, matched[:limit]...)
	} else {
		page.Rows = append(page.Rows, matched...)
	}
	return page, nil
}

// Record appends one projected row. Failures are returned for the caller to
// log; the Python version swallows them, so callers should not treat a failed
// activity append as a failed task attempt.
func (s *ActivityStore) Record(row ActivityRow) (ActivityRow, error) {
	now := s.now()
	if strings.TrimSpace(row.TS) == "" {
		row.TS = now.In(time.Local).Format(time.RFC3339)
	}
	row = project(row)
	if row.Trigger == "" {
		row.Trigger = TriggerUnknown
	}

	activityMu.Lock()
	defer activityMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil { //nolint:gosec // matches the usage dir permission
		return ActivityRow{}, err
	}
	lock := flock.New(s.path + ".lock")
	if err := lock.Lock(); err != nil {
		return ActivityRow{}, fmt.Errorf("acquire activity lock: %w", err)
	}
	defer func() { _ = lock.Unlock() }()

	line, err := marshalActivityRow(row)
	if err != nil {
		return ActivityRow{}, err
	}
	file, err := os.OpenFile(s.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644) //nolint:gosec // ledger permissions match usage.jsonl
	if err != nil {
		return ActivityRow{}, err
	}
	payload := append(line, '\n')
	_, writeErr := file.Write(payload)
	closeErr := file.Close()
	if writeErr != nil {
		return ActivityRow{}, writeErr
	}
	if closeErr != nil {
		return ActivityRow{}, closeErr
	}

	if s.compactionDueLocked(now) {
		s.compactLockedLocked(MaxRecords, MaxAgeDays)
	}
	return row, nil
}

// RecordAttempt is the single logging entry point for task attempts. An empty
// trigger means this is a nested call: nested calls must not add a second row.
func (s *ActivityStore) RecordAttempt(account ActivityAccount, task, trigger string, ok bool, message string) {
	if trigger == "" {
		return
	}
	realm := account.Realm
	if !activityRealms[realm] {
		realm = ""
	}
	if _, err := s.Record(ActivityRow{
		UID:      account.UID,
		Nickname: account.Nickname,
		Realm:    realm,
		Task:     task,
		Trigger:  trigger,
		OK:       ok,
		Message:  message,
	}); err != nil {
		s.logger.Warn("activity history append failed", "path", s.path, "err", err)
	}
}

// compactionDueLocked reports whether compaction is due. The caller must hold
// activityMu.
func (s *ActivityStore) compactionDueLocked(now time.Time) bool {
	if last, ok := activityLastCompaction[s.path]; !ok || now.Sub(last) >= time.Duration(CompactIntervalSeconds)*time.Second {
		return true
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	return info.Size() > CompactTriggerBytes
}

// Compact applies the retention policy immediately.
func (s *ActivityStore) Compact() (kept, dropped int) {
	activityMu.Lock()
	defer activityMu.Unlock()
	return s.compactLockedLocked(MaxRecords, MaxAgeDays)
}

// CompactWithLimits is Compact with explicit thresholds (testing helper).
func (s *ActivityStore) CompactWithLimits(maxRecords, maxAgeDays int) (kept, dropped int) {
	activityMu.Lock()
	defer activityMu.Unlock()
	return s.compactLockedLocked(maxRecords, maxAgeDays)
}

// compactLockedLocked rewrites the ledger via a temp file in the same
// directory and an atomic rename. The caller must hold activityMu. The
// compaction timestamp advances at entry even on failure, just like Python.
func (s *ActivityStore) compactLockedLocked(maxRecords, maxAgeDays int) (kept, dropped int) {
	now := s.now()
	activityLastCompaction[s.path] = now

	rows, err := s.readProjects()
	if err != nil {
		s.logger.Warn("activity compaction read failed", "path", s.path, "err", err)
		return 0, 0
	}
	if len(rows) == 0 {
		return 0, 0
	}
	cutoff := now.Add(-time.Duration(maxAgeDays) * 24 * time.Hour)
	keep := make([]ActivityRow, 0, len(rows))
	for _, row := range rows {
		ts, ok := parseTS(row.TS)
		// Rows with unparsable timestamps are never dropped for age: losing
		// them silently would be worse than letting the count cap handle it.
		if ok && ts.Before(cutoff) {
			continue
		}
		keep = append(keep, row)
	}
	if maxRecords > 0 && len(keep) > maxRecords {
		keep = keep[len(keep)-maxRecords:]
	}

	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".activity_history-*.tmp")
	if err != nil {
		s.logger.Warn("activity compaction temp file failed", "path", s.path, "err", err)
		return len(rows), 0
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	writeFailed := false
	for _, row := range keep {
		line, err := marshalActivityRow(row)
		if err != nil {
			writeFailed = true
			break
		}
		if _, err := tmp.Write(append(line, '\n')); err != nil {
			writeFailed = true
			break
		}
	}
	if writeFailed {
		_ = tmp.Close()
		cleanup()
		s.logger.Warn("activity compaction write failed", "path", s.path)
		return len(rows), 0
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		s.logger.Warn("activity compaction sync failed", "path", s.path, "err", err)
		return len(rows), 0
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		s.logger.Warn("activity compaction close failed", "path", s.path, "err", err)
		return len(rows), 0
	}
	if err := os.Chmod(tmpName, 0o644); err != nil { //nolint:gosec // ledger permission matches usage.jsonl
		cleanup()
		return len(rows), 0
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		cleanup()
		s.logger.Warn("activity compaction rename failed", "path", s.path, "err", err)
		return len(rows), 0
	}
	return len(keep), len(rows) - len(keep)
}

// ActivityAccount is the subset of account metadata an activity row needs.
type ActivityAccount struct {
	UID        string
	Nickname   string
	Realm      string
	Enterprise bool
}
