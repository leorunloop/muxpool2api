package media

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"muxpool2api/backend/internal/core"
)

// 任务表默认参数（按当前规范现有实现）。
const (
	DefaultConcurrency = 3
	DefaultWorkers     = 3
	DefaultMaxPending  = 20
	DefaultMaxTasks    = 200
	DefaultMaxDiskMB   = 2048
	DefaultTTLDays     = 7
)

// DefaultOutDir 返回产物目录：MUXPOOL2API_MEDIA_DIR 优先；否则 accounts 目录的兄弟 media/。
func DefaultOutDir(accountsDir string) string {
	if override := strings.TrimSpace(os.Getenv("MUXPOOL2API_MEDIA_DIR")); override != "" {
		if abs, err := filepath.Abs(override); err == nil {
			return abs
		}
		return override
	}
	base := "media"
	if strings.TrimSpace(accountsDir) != "" {
		base = filepath.Join(filepath.Dir(accountsDir), "media")
	}
	if abs, err := filepath.Abs(base); err == nil {
		return abs
	}
	return base
}

// Task 是任务表中的一行。字段名与 Python tasks.json 完全一致，可双向读写。
type Task struct {
	ID                    string   `json:"id"`
	Status                string   `json:"status"`
	Model                 string   `json:"model"`
	Realm                 string   `json:"realm"`
	Account               *string  `json:"account"`
	Key                   string   `json:"key"`
	UpstreamID            *string  `json:"upstream_id"`
	Seconds               *int     `json:"seconds"`
	Resolution            *string  `json:"resolution"`
	AspectRatio           *string  `json:"aspect_ratio"`
	EnableAudio           *bool    `json:"enable_audio"`
	ImageToVideo          bool     `json:"image_to_video"`
	HasReferenceMaterials bool     `json:"has_reference_materials"`
	PromptHead            string   `json:"prompt_head"`
	PromptLen             int      `json:"prompt_len"`
	CreatedAt             int64    `json:"created_at"`
	StartedAt             *int64   `json:"started_at"`
	CompletedAt           *int64   `json:"completed_at"`
	Credit                *float64 `json:"credit"`
	Error                 string   `json:"error"`
	Videos                []string `json:"videos"`
	Warnings              []string `json:"warnings"`
}

// Clone 深拷贝一行任务（指针与切片都独立）。
func (t *Task) Clone() *Task {
	if t == nil {
		return nil
	}
	cp := *t
	if t.Account != nil {
		v := *t.Account
		cp.Account = &v
	}
	if t.UpstreamID != nil {
		v := *t.UpstreamID
		cp.UpstreamID = &v
	}
	if t.Seconds != nil {
		v := *t.Seconds
		cp.Seconds = &v
	}
	if t.Resolution != nil {
		v := *t.Resolution
		cp.Resolution = &v
	}
	if t.AspectRatio != nil {
		v := *t.AspectRatio
		cp.AspectRatio = &v
	}
	if t.EnableAudio != nil {
		v := *t.EnableAudio
		cp.EnableAudio = &v
	}
	if t.StartedAt != nil {
		v := *t.StartedAt
		cp.StartedAt = &v
	}
	if t.CompletedAt != nil {
		v := *t.CompletedAt
		cp.CompletedAt = &v
	}
	if t.Credit != nil {
		v := *t.Credit
		cp.Credit = &v
	}
	cp.Videos = append([]string{}, t.Videos...)
	cp.Warnings = append([]string{}, t.Warnings...)
	return &cp
}

// SubmitResult 是提交器的返回值。
type SubmitResult struct {
	UpstreamID string
	Account    string
	Warning    string
}

// SubmitFunc 把排队中的任务真正提交到上游（选号 + 调用）。
type SubmitFunc func(ctx context.Context, task *Task, body map[string]any) (*SubmitResult, error)

// PollClient 是任务表需要的出站能力（*Client 实现它）。
type PollClient interface {
	PollVideoTask(ctx context.Context, acc *core.Account, taskID string) (*VideoOutcome, *Error)
	DownloadVideo(ctx context.Context, acc *core.Account, url, destDir string, index int) (string, *Error)
}

// Options 是 Store 的构造参数。
type Options struct {
	OutDir         string
	Workers        int
	Concurrency    int
	MaxPending     int
	MaxTasks       int
	MaxDiskMB      int
	TTLDays        int
	Client         PollClient
	ResolveAccount func(uid string) *core.Account
	OnFinish       func(*Task)
	Logger         *slog.Logger
	Now            func() time.Time
	PollInterval   time.Duration
	PollTimeout    time.Duration
	NoWorkers      bool
}

type waitingBody struct {
	body  map[string]any
	model string
	realm string
	key   string
}

// Store 是任务表 + 后台轮询 + 产物目录 + 下载令牌。
type Store struct {
	mu        sync.Mutex
	outDir    string
	statePath string

	workers      int
	concurrency  int
	maxPending   int
	maxTasks     int
	maxDiskBytes int64
	ttlSeconds   int64

	clock          func() time.Time
	client         PollClient
	resolveAccount func(string) *core.Account
	logger         *slog.Logger
	onFinish       func(*Task)
	secret         []byte

	tasks   map[string]*Task
	order   []string
	waiting map[string]waitingBody
	cancels map[string]context.CancelFunc

	submitter SubmitFunc

	pollInterval time.Duration
	pollTimeout  time.Duration

	wake     chan struct{}
	stopCh   chan struct{}
	stopOnce sync.Once
	started  bool
	closed   bool
	wg       sync.WaitGroup
}

// NewStore 构造任务表并读回上次的 tasks.json；默认启动后台调度。
func NewStore(opts Options) *Store {
	if opts.OutDir == "" {
		opts.OutDir = DefaultOutDir("")
	}
	if opts.Workers <= 0 {
		opts.Workers = DefaultWorkers
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = DefaultConcurrency
	}
	if opts.MaxPending <= 0 {
		opts.MaxPending = DefaultMaxPending
	}
	if opts.MaxTasks <= 0 {
		opts.MaxTasks = DefaultMaxTasks
	}
	if opts.MaxDiskMB <= 0 {
		opts.MaxDiskMB = DefaultMaxDiskMB
	}
	if opts.TTLDays <= 0 {
		opts.TTLDays = DefaultTTLDays
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = videoPollIntervalSeconds * time.Second
	}
	if opts.PollTimeout <= 0 {
		opts.PollTimeout = videoPollTimeoutSeconds * time.Second
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	s := &Store{
		outDir:         opts.OutDir,
		statePath:      filepath.Join(opts.OutDir, "tasks.json"),
		workers:        opts.Workers,
		concurrency:    opts.Concurrency,
		maxPending:     opts.MaxPending,
		maxTasks:       opts.MaxTasks,
		maxDiskBytes:   int64(opts.MaxDiskMB) * 1024 * 1024,
		ttlSeconds:     int64(opts.TTLDays) * 86400,
		clock:          opts.Now,
		client:         opts.Client,
		resolveAccount: opts.ResolveAccount,
		logger:         opts.Logger,
		onFinish:       opts.OnFinish,
		secret:         secret,
		tasks:          map[string]*Task{},
		waiting:        map[string]waitingBody{},
		cancels:        map[string]context.CancelFunc{},
		pollInterval:   opts.PollInterval,
		pollTimeout:    opts.PollTimeout,
		wake:           make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
	}
	s.load()
	if !opts.NoWorkers {
		s.start()
	}
	return s
}

// OutDir 返回产物目录。
func (s *Store) OutDir() string { return s.outDir }

// StatePath 返回 tasks.json 路径。
func (s *Store) StatePath() string { return s.statePath }

// SetPollTiming 调整轮询节奏（测试用）。
func (s *Store) SetPollTiming(interval, timeout time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if interval > 0 {
		s.pollInterval = interval
	}
	if timeout > 0 {
		s.pollTimeout = timeout
	}
}

// SetSubmitter 注入"怎么提交"（选账号 + 调上游）。
func (s *Store) SetSubmitter(fn SubmitFunc) {
	s.mu.Lock()
	s.submitter = fn
	s.mu.Unlock()
	s.signal()
}

// Concurrency 返回并发生视频上限。
func (s *Store) Concurrency() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.concurrency
}

// MaxPending 返回未完成任务上限。
func (s *Store) MaxPending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxPending
}

func (s *Store) start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go s.loop()
}

func (s *Store) loop() {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.wake:
		case <-ticker.C:
		}
		s.pump()
	}
}

func (s *Store) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Close 停止后台调度；进行中的任务保持原状（下次启动标 lost）。
func (s *Store) Close() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		for id, cancel := range s.cancels {
			cancel()
			delete(s.cancels, id)
		}
		s.mu.Unlock()
		close(s.stopCh)
	})
}

func (s *Store) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Info(fmt.Sprintf(format, args...), "component", "media-tasks")
	}
}

func (s *Store) nowUnix() int64 { return s.clock().Unix() }

func promptOf(body map[string]any) string {
	if body == nil {
		return ""
	}
	p, _ := body["prompt"].(string)
	return p
}

func hasReferenceMaterials(body map[string]any) bool {
	if body == nil {
		return false
	}
	for _, key := range []string{"reference_images", "reference_videos", "reference_audios"} {
		if items, ok := body[key].([]any); ok && len(items) > 0 {
			return true
		}
	}
	return false
}

func headRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func taskFromParams(id, status, model string, params *VideoParams, body map[string]any, realm, key string, now int64) *Task {
	if params == nil {
		params = &VideoParams{EnableAudio: true}
	}
	prompt := promptOf(body)
	t := &Task{
		ID: id, Status: status, Model: model, Realm: realm, Key: key,
		ImageToVideo:          params.ImageToVideo,
		HasReferenceMaterials: hasReferenceMaterials(body),
		PromptHead:            headRunes(prompt, 80),
		PromptLen:             utf8.RuneCountInString(prompt),
		CreatedAt:             now,
		Error:                 "",
		Videos:                []string{},
		Warnings:              append([]string{}, params.Warnings...),
	}
	seconds := params.Seconds
	t.Seconds = &seconds
	if params.Resolution != "" {
		v := params.Resolution
		t.Resolution = &v
	}
	if params.AspectRatio != "" {
		v := params.AspectRatio
		t.AspectRatio = &v
	}
	audio := params.EnableAudio
	t.EnableAudio = &audio
	return t
}

// Create 登记一个已提交成功的任务（上游已受理、已扣费）。
func (s *Store) Create(model string, params *VideoParams, accountUID string, body map[string]any, upstreamID, realm, key, warning string) *Task {
	now := s.nowUnix()
	id := NewTaskID()
	task := taskFromParams(id, "queued", model, params, body, realm, key, now)
	acc := accountUID
	task.Account = &acc
	up := upstreamID
	task.UpstreamID = &up
	if warning != "" {
		task.Warnings = append(task.Warnings, warning)
	}
	s.mu.Lock()
	s.tasks[id] = task
	s.order = append(s.order, id)
	s.evictLocked()
	s.persistLocked()
	snapshot := task.Clone()
	s.mu.Unlock()
	s.startPolling(id)
	s.signal()
	return snapshot
}

// CreatePending 登记一个还没提交到上游的任务（排队中，没花钱）。
func (s *Store) CreatePending(model string, params *VideoParams, body map[string]any, realm, key string) *Task {
	now := s.nowUnix()
	id := NewTaskID()
	task := taskFromParams(id, "waiting", model, params, body, realm, key, now)
	s.mu.Lock()
	s.tasks[id] = task
	s.order = append(s.order, id)
	s.waiting[id] = waitingBody{body: body, model: model, realm: realm, key: key}
	s.evictLocked()
	s.persistLocked()
	snapshot := task.Clone()
	s.mu.Unlock()
	s.signal()
	return snapshot
}

func (s *Store) pump() {
	for {
		s.mu.Lock()
		if s.closed || s.submitter == nil || s.activeLocked() >= s.concurrency {
			s.mu.Unlock()
			return
		}
		candidate := ""
		for _, id := range s.order {
			if t := s.tasks[id]; t != nil && t.Status == "waiting" {
				candidate = id
				break
			}
		}
		if candidate == "" {
			s.mu.Unlock()
			return
		}
		s.tasks[candidate].Status = "submitting"
		snapshot := s.tasks[candidate].Clone()
		payload := s.waiting[candidate].body
		delete(s.waiting, candidate)
		submitter := s.submitter
		s.mu.Unlock()

		s.wg.Add(1)
		go func(id string, task *Task, body map[string]any, fn SubmitFunc) {
			defer s.wg.Done()
			ctx := context.Background()
			result, err := fn(ctx, task, body)
			if err != nil {
				message := err.Error()
				var me *Error
				if errors.As(err, &me) {
					message = me.Message
				}
				s.finish(id, "rejected", message, nil, nil)
				return
			}
			if result == nil || result.UpstreamID == "" {
				s.finish(id, "rejected", "上游没有返回任务 id", nil, nil)
				return
			}
			s.mu.Lock()
			t := s.tasks[id]
			if t == nil {
				s.mu.Unlock()
				return
			}
			t.Status = "queued"
			up := result.UpstreamID
			t.UpstreamID = &up
			if result.Account != "" {
				a := result.Account
				t.Account = &a
			}
			if result.Warning != "" {
				t.Warnings = append(t.Warnings, result.Warning)
			}
			s.persistLocked()
			s.mu.Unlock()
			s.startPolling(id)
			s.signal()
		}(candidate, snapshot, payload, submitter)
	}
}

func (s *Store) startPolling(id string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancels[id] = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runTask(ctx, id)
	}()
}

func (s *Store) runTask(ctx context.Context, id string) {
	s.mu.Lock()
	t := s.tasks[id]
	if t == nil || t.Status != "queued" {
		s.mu.Unlock()
		return
	}
	uid := ""
	if t.Account != nil {
		uid = *t.Account
	}
	upstream := ""
	if t.UpstreamID != nil {
		upstream = *t.UpstreamID
	}
	client := s.client
	resolver := s.resolveAccount
	s.mu.Unlock()

	if client == nil {
		s.finish(id, "failed", "缺少媒体客户端", nil, nil)
		return
	}
	var acc *core.Account
	if resolver != nil && uid != "" {
		acc = resolver(uid)
	}
	if acc == nil {
		s.finish(id, "lost", "提交该任务的账号当前不可用，上游任务可能仍在进行且已扣费", nil, nil)
		return
	}
	now := s.nowUnix()
	s.mu.Lock()
	if cur := s.tasks[id]; cur != nil && cur.Status == "queued" {
		cur.Status = "running"
		cur.StartedAt = &now
		s.persistLocked()
	}
	s.mu.Unlock()

	outcome, err := s.waitVideo(ctx, acc, upstream)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		s.finish(id, "failed", err.Message, nil, nil)
		return
	}
	paths := make([]string, 0, len(outcome.Videos))
	for i, url := range outcome.Videos {
		path, derr := client.DownloadVideo(ctx, acc, url, s.outDir, i)
		if derr != nil {
			s.finish(id, "failed", "下载产物失败："+derr.Message, outcome.Credit, append([]string{}, outcome.Videos...))
			return
		}
		paths = append(paths, path)
	}
	s.finish(id, "completed", "", outcome.Credit, paths)
}

func (s *Store) waitVideo(ctx context.Context, acc *core.Account, upstreamID string) (*VideoOutcome, *Error) {
	started := time.Now()
	s.mu.Lock()
	interval := s.pollInterval
	timeout := s.pollTimeout
	s.mu.Unlock()
	for {
		if time.Since(started) > timeout {
			return nil, newError(CodeUpstream, fmt.Sprintf("轮询超过 %d 秒仍未完成（task %s）", int(timeout.Seconds()), upstreamID))
		}
		outcome, err := s.client.PollVideoTask(ctx, acc, upstreamID)
		if err != nil {
			return nil, err
		}
		if outcome.Status == "completed" && len(outcome.Videos) > 0 {
			return outcome, nil
		}
		if outcome.Status == "failed" {
			reason := outcome.Error
			if reason == "" {
				reason = "上游没有给出原因"
			}
			return nil, newError(CodeUpstream, "生视频任务失败："+reason)
		}
		select {
		case <-ctx.Done():
			return nil, &Error{Code: CodeUpstream, Message: "轮询已取消：" + ctx.Err().Error()}
		case <-time.After(interval):
		}
	}
}

// finish 把任务置为终态；回调在锁外调用。
func (s *Store) finish(id, status, errMsg string, credit *float64, videos []string) {
	now := s.nowUnix()
	s.mu.Lock()
	t := s.tasks[id]
	if t == nil {
		s.mu.Unlock()
		return
	}
	if t.Status == "cancelled" {
		s.mu.Unlock()
		return
	}
	t.Status = status
	t.CompletedAt = &now
	t.Error = errMsg
	if credit != nil {
		v := *credit
		t.Credit = &v
	}
	if videos != nil {
		t.Videos = append([]string{}, videos...)
	}
	s.persistLocked()
	snapshot := t.Clone()
	if cancel := s.cancels[id]; cancel != nil {
		delete(s.cancels, id)
		cancel()
	}
	s.mu.Unlock()

	if s.onFinish != nil {
		s.onFinish(snapshot)
	}
	s.pruneOutputs()
	s.signal()
}

// Get 返回任务副本。
func (s *Store) Get(id string) *Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[id].Clone()
}

// List 返回最近的任务（按提交顺序倒序）。
func (s *Store) List(limit int) []*Task {
	if limit < 1 {
		limit = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Task, 0, limit)
	for i := len(s.order) - 1; i >= 0 && len(out) < limit; i-- {
		if t := s.tasks[s.order[i]]; t != nil {
			out = append(out, t.Clone())
		}
	}
	return out
}

func (s *Store) activeLocked() int {
	n := 0
	for _, t := range s.tasks {
		switch t.Status {
		case "queued", "running", "submitting":
			n++
		}
	}
	return n
}

// ActiveCount 返回已经提交到上游、还没结束（含正在提交）的任务数。
func (s *Store) ActiveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeLocked()
}

// BusyAccounts 返回正在跑任务的账号 uid 集合。
func (s *Store) BusyAccounts() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for _, t := range s.tasks {
		if t.Status == "queued" || t.Status == "running" {
			if t.Account != nil && *t.Account != "" {
				out[*t.Account] = true
			}
		}
	}
	return out
}

// WaitingCount 返回排队等提交的任务数。
func (s *Store) WaitingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.tasks {
		if t.Status == "waiting" {
			n++
		}
	}
	return n
}

// PendingCount 返回 queued+running 的任务数（提交上限闸门）。
func (s *Store) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.tasks {
		if t.Status == "queued" || t.Status == "running" {
			n++
		}
	}
	return n
}

// QueuePosition 返回排队位次（1 = 下一个被提交）；不在队列里返回 0。
func (s *Store) QueuePosition(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	if t == nil || t.Status != "waiting" {
		return 0
	}
	pos := 0
	for _, tid := range s.order {
		if cur := s.tasks[tid]; cur != nil && cur.Status == "waiting" {
			pos++
			if tid == id {
				return pos
			}
		}
	}
	return 0
}

// Stats 返回任务表统计。
func (s *Store) Stats() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[string]int{}
	for _, t := range s.tasks {
		counts[t.Status]++
	}
	waiting := 0
	for _, t := range s.tasks {
		if t.Status == "waiting" {
			waiting++
		}
	}
	pending := 0
	for _, t := range s.tasks {
		if t.Status == "queued" || t.Status == "running" {
			pending++
		}
	}
	busy := map[string]bool{}
	for _, t := range s.tasks {
		if (t.Status == "queued" || t.Status == "running") && t.Account != nil && *t.Account != "" {
			busy[*t.Account] = true
		}
	}
	return map[string]any{
		"total":         len(s.tasks),
		"pending":       pending,
		"by_status":     counts,
		"queue_depth":   waiting,
		"workers":       s.workers,
		"concurrency":   s.concurrency,
		"active":        s.activeLocked(),
		"waiting":       waiting,
		"busy_accounts": len(busy),
	}
}

// Cancel 放弃一个还没交到上游的任务；返回是否成功。
func (s *Store) Cancel(id string) bool {
	s.mu.Lock()
	t := s.tasks[id]
	if t == nil {
		s.mu.Unlock()
		return false
	}
	switch t.Status {
	case "waiting":
		t.Status = "cancelled"
		t.Error = "cancelled while queued (未提交到上游，未扣费)"
		now := s.nowUnix()
		t.CompletedAt = &now
		delete(s.waiting, id)
		s.persistLocked()
		s.mu.Unlock()
		s.signal()
		return true
	case "queued":
		t.Status = "cancelled"
		t.Error = "cancelled before polling（上游已受理，仍会跑完并计费）"
		now := s.nowUnix()
		t.CompletedAt = &now
		if cancel := s.cancels[id]; cancel != nil {
			cancel()
			delete(s.cancels, id)
		}
		s.persistLocked()
		s.mu.Unlock()
		s.signal()
		return true
	}
	s.mu.Unlock()
	return false
}

// Wait 阻塞到终态或超时（给 ?wait=1 的客户端）。
func (s *Store) Wait(ctx context.Context, id string, timeout time.Duration) *Task {
	deadline := time.Now().Add(timeout)
	for {
		t := s.Get(id)
		if t == nil {
			return nil
		}
		switch t.Status {
		case "waiting", "submitting", "queued", "running":
		default:
			return t
		}
		if time.Now().After(deadline) {
			return t
		}
		select {
		case <-ctx.Done():
			return t
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// ---------------------------------------------------------------- 产物与令牌

// ContentPath 返回某任务第 index 个产物的磁盘路径（文件不存在返回 false）。
func (s *Store) ContentPath(id string, index int) (string, bool) {
	t := s.Get(id)
	if t == nil || index < 0 || index >= len(t.Videos) {
		return "", false
	}
	path := t.Videos[index]
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	return path, true
}

func (s *Store) signAt(taskID string, index int, exp int64) string {
	message := fmt.Sprintf("%s|%d|%d", SafeToken(taskID), index, exp)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(message))
	digest := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("%d.%s", exp, digest[:32])
}

// Sign 生成下载令牌：<exp>.<hex(hmac-sha256(secret, "task|index|exp"))[:32]>。
func (s *Store) Sign(taskID string, index int, ttl int64) string {
	return s.signAt(taskID, index, s.clock().Unix()+ttl)
}

// Verify 校验下载令牌（含过期）。
func (s *Store) Verify(taskID string, index int, token string) bool {
	expText, _, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(expText, 10, 64)
	if err != nil {
		return false
	}
	if exp < s.clock().Unix() {
		return false
	}
	expected := s.signAt(taskID, index, exp)
	return hmac.Equal([]byte(expected), []byte(token))
}

// ---------------------------------------------------------------- 内部状态

func (s *Store) evictLocked() {
	if len(s.order) <= s.maxTasks {
		return
	}
	kept := make([]string, 0, len(s.order))
	removed := 0
	for _, id := range s.order {
		if len(s.order)-removed <= s.maxTasks {
			kept = append(kept, id)
			continue
		}
		t := s.tasks[id]
		if t == nil {
			removed++
			continue
		}
		switch t.Status {
		case "completed", "failed", "rejected", "lost", "cancelled":
			delete(s.tasks, id)
			removed++
		default:
			kept = append(kept, id)
		}
	}
	s.order = kept
}

func (s *Store) pruneOutputs() {
	now := s.nowUnix()
	type victim struct {
		id     string
		videos []string
	}
	var victims []victim
	s.mu.Lock()
	total := int64(0)
	type entry struct {
		id          string
		completedAt int64
		size        int64
		videos      []string
	}
	var entries []entry
	for _, id := range s.order {
		t := s.tasks[id]
		if t == nil || len(t.Videos) == 0 {
			continue
		}
		var size int64
		for _, path := range t.Videos {
			if info, err := os.Stat(path); err == nil {
				size += info.Size()
			}
		}
		completedAt := int64(0)
		if t.CompletedAt != nil {
			completedAt = *t.CompletedAt
		}
		entries = append(entries, entry{id: id, completedAt: completedAt, size: size, videos: append([]string{}, t.Videos...)})
		total += size
	}
	for _, e := range entries {
		expired := e.completedAt != 0 && now-e.completedAt > s.ttlSeconds
		oversized := total > s.maxDiskBytes
		if !expired && !oversized {
			continue
		}
		victims = append(victims, victim{id: e.id, videos: e.videos})
		total -= e.size
	}
	s.mu.Unlock()
	for _, v := range victims {
		for _, path := range v.videos {
			_ = os.Remove(path)
		}
		s.mu.Lock()
		if t := s.tasks[v.id]; t != nil {
			t.Videos = []string{}
		}
		s.mu.Unlock()
		s.logf("media task %s: 产物已清理（超期或超量）", v.id)
	}
}

// ---------------------------------------------------------------- 落盘

type statePayload struct {
	SavedAt int64   `json:"saved_at"`
	Tasks   []*Task `json:"tasks"`
}

func (s *Store) persistLocked() {
	if err := os.MkdirAll(s.outDir, 0o750); err != nil {
		s.logf("media tasks: 落盘失败 %v", err)
		return
	}
	payload := statePayload{SavedAt: s.nowUnix(), Tasks: make([]*Task, 0, len(s.order))}
	for _, id := range s.order {
		if t := s.tasks[id]; t != nil {
			payload.Tasks = append(payload.Tasks, t)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		s.logf("media tasks: 落盘失败 %v", err)
		return
	}
	if err := writeFileAtomic(s.statePath, bytes.TrimRight(buf.Bytes(), "\n"), 0o644); err != nil {
		s.logf("media tasks: 落盘失败 %v", err)
	}
}

func (s *Store) load() {
	raw, err := os.ReadFile(s.statePath)
	if err != nil {
		return
	}
	var payload statePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}
	for _, task := range payload.Tasks {
		if task == nil || task.ID == "" {
			continue
		}
		switch task.Status {
		case "queued", "running":
			task.Status = "lost"
			task.Error = "网关重启时任务仍在进行，上游可能已扣费"
		case "waiting", "submitting":
			task.Status = "failed"
			task.Error = "排队期间网关重启（未提交到上游，未扣费），请重新提交"
		}
		if task.Videos == nil {
			task.Videos = []string{}
		}
		if task.Warnings == nil {
			task.Warnings = []string{}
		}
		s.tasks[task.ID] = task
		s.order = append(s.order, task.ID)
	}
	s.logf("media tasks: 读回 %d 条历史任务", len(s.order))
}
