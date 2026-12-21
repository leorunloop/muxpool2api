package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"muxpool2api/backend/internal/core"
)

// SchedulerSettingsKey is where the panel toggle is persisted in settings.json.
const SchedulerSettingsKey = "scheduler_enabled"

// Scheduler is the background task runner.
//
// It owns a single ticker goroutine started by Start and stopped by Close.
// Upstream HTTP is always performed in a separate run goroutine without
// holding any scheduler mutex; `running` is an atomic single-flight gate.
type Scheduler struct {
	svc  *Service
	tick time.Duration

	enabled atomic.Bool
	running atomic.Bool
	started atomic.Bool
	closed  atomic.Bool

	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	lastRun  time.Time
	lastSlot string
	logs     []string

	loopWG sync.WaitGroup
	runWG  sync.WaitGroup
}

func newScheduler(svc *Service, tick time.Duration) *Scheduler {
	if tick <= 0 {
		tick = 30 * time.Second
	}
	s := &Scheduler{svc: svc, tick: tick, logs: make([]string, 0, 32)}
	s.enabled.Store(s.loadEnabled())
	return s
}

func (s *Scheduler) loadEnabled() bool {
	if s.svc.settings == nil {
		return true
	}
	data, err := s.svc.settings.Load()
	if err != nil {
		return true
	}
	raw, ok := data[SchedulerSettingsKey]
	if !ok {
		return true
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil {
		return true
	}
	return enabled
}

func (s *Scheduler) persistEnabled(enabled bool) {
	if s.svc.settings == nil {
		return
	}
	if err := s.svc.settings.Merge(map[string]any{SchedulerSettingsKey: enabled}); err != nil {
		s.log("保存调度器状态失败: " + err.Error())
	}
}

func (s *Scheduler) log(message string) {
	s.mu.Lock()
	s.logs = append(s.logs, message)
	if len(s.logs) > 200 {
		s.logs = s.logs[len(s.logs)-200:]
	}
	s.mu.Unlock()
}

// Enabled reports whether scheduled ticks are active.
func (s *Scheduler) Enabled() bool { return s.enabled.Load() }

// Running reports whether a run (manual or scheduled) is in flight.
func (s *Scheduler) Running() bool { return s.running.Load() }

// Start launches the ticker goroutine. It is safe to call more than once.
func (s *Scheduler) Start() {
	if s.closed.Load() {
		return
	}
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.ctx = ctx
	s.cancel = cancel
	s.mu.Unlock()

	s.loopWG.Add(1)
	go s.loop(ctx)
	s.log("调度器已启动")
}

func (s *Scheduler) loop(ctx context.Context) {
	defer s.loopWG.Done()
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.tickOnce(now)
		}
	}
}

// tickOnce runs the slot logic for one tick. Only one scheduled sweep can be
// in flight at a time; manual triggers share the same single-flight gate.
func (s *Scheduler) tickOnce(now time.Time) {
	if !s.enabled.Load() {
		return
	}
	local := now.In(time.Local)
	hour := local.Hour()
	if hour != 9 && hour != 21 && hour != 22 {
		return
	}
	slotKey := fmt.Sprintf("%s-%02d", local.Format("2006-01-02"), hour)
	s.mu.Lock()
	if s.lastSlot == slotKey {
		s.mu.Unlock()
		return
	}
	s.lastSlot = slotKey
	s.mu.Unlock()
	s.startRun(hour)
}

// startRun starts an asynchronous sweep if no other run is active.
func (s *Scheduler) startRun(hour int) bool {
	if !s.running.CompareAndSwap(false, true) {
		return false
	}
	s.mu.Lock()
	if s.closed.Load() || s.ctx == nil {
		s.mu.Unlock()
		s.running.Store(false)
		return false
	}
	ctx := s.ctx
	s.runWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.runWG.Done()
		defer s.running.Store(false)
		s.runCycle(ctx, hour)
	}()
	return true
}

// TriggerNow starts a full manual sweep in the background.
func (s *Scheduler) TriggerNow() map[string]any {
	if s.closed.Load() {
		return map[string]any{"ok": false, "msg": "调度器已停止"}
	}
	// A started scheduler has s.ctx; before Start (tests / cold server) use a
	// background context so a manual trigger still works.
	s.mu.Lock()
	if s.ctx == nil {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	s.mu.Unlock()
	if !s.startRun(0) {
		return map[string]any{"ok": false, "msg": "已有巡检正在执行，请稍候再试"}
	}
	return map[string]any{"ok": true, "msg": "已触发后台调度执行"}
}

// runCycle performs one sweep. hour==0 means a manual full sweep.
func (s *Scheduler) runCycle(ctx context.Context, hour int) {
	defer func() {
		s.mu.Lock()
		s.lastRun = s.svc.now()
		s.mu.Unlock()
	}()

	full := hour == 0
	cnTasks := s.svc.TaskAccounts("cn")
	intlTasks := s.svc.TaskAccounts("intl")
	now := s.svc.now()

	runCheckin := full || hour == 9 || hour == 21
	runDailyChat := full || hour == 9 || hour == 21
	runReports := full || hour == 9 || hour == 22

	if runCheckin {
		for _, acc := range cnTasks {
			if ctx.Err() != nil {
				return
			}
			if !CanCheckin(acc, now) {
				continue
			}
			s.svc.Checkin(ctx, acc, TriggerScheduler)
		}
	}
	if runDailyChat {
		for _, acc := range intlTasks {
			if ctx.Err() != nil {
				return
			}
			if !CanDailyChat(acc, now) {
				continue
			}
			s.svc.DailyChat(ctx, acc, TriggerScheduler)
		}
	}
	if runReports {
		seen := make(map[string]bool)
		all := make([]*core.Account, 0, len(cnTasks)+len(intlTasks))
		all = append(all, cnTasks...)
		all = append(all, intlTasks...)
		for _, acc := range all {
			if ctx.Err() != nil {
				return
			}
			if seen[acc.UID] || !CanReportActivity(acc, now) {
				continue
			}
			seen[acc.UID] = true
			s.svc.ReportActivity(ctx, acc)
		}
	}
	s.log(fmt.Sprintf("巡检完成（时段 %d）", hour))
}

// Toggle flips the enabled state, persists it and returns the new status.
func (s *Scheduler) Toggle() map[string]any {
	next := !s.enabled.Load()
	s.enabled.Store(next)
	s.persistEnabled(next)
	if next {
		s.log("用户切换调度器状态为: 启用")
	} else {
		s.log("用户切换调度器状态为: 暂停")
	}
	return s.Status()
}

// Close stops the ticker goroutine and waits for any in-flight sweep to end.
func (s *Scheduler) Close() {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.loopWG.Wait()
	s.runWG.Wait()
}

// WaitRun waits until no run is in flight or the timeout elapses. It reports
// whether the scheduler is idle.
func (s *Scheduler) WaitRun(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !s.running.Load() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return !s.running.Load()
}

func (s *Scheduler) nextRunTime(now time.Time) time.Time {
	local := now.In(time.Local)
	for _, hour := range []int{9, 21, 22} {
		candidate := time.Date(local.Year(), local.Month(), local.Day(), hour, 0, 0, 0, local.Location())
		if candidate.After(local) {
			return candidate
		}
	}
	next := local.AddDate(0, 0, 1)
	return time.Date(next.Year(), next.Month(), next.Day(), 9, 0, 0, 0, local.Location())
}

func (s *Scheduler) dailyChatTimes() []string {
	if s.svc.settings != nil {
		if data, err := s.svc.settings.Load(); err == nil {
			if times := rawStringArray(data["daily_chat_times"]); len(times) > 0 {
				return times
			}
		}
	}
	return []string{"09:00", "21:00"}
}

func rawStringArray(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil
	}
	return values
}

// Status mirrors Scheduler.status() from 现有实现
func (s *Scheduler) Status() map[string]any {
	now := s.svc.now()
	s.mu.Lock()
	lastRun := s.lastRun
	logs := append([]string(nil), s.logs...)
	s.mu.Unlock()
	if len(logs) > 20 {
		logs = logs[len(logs)-20:]
	}

	lastRunText := "尚未运行"
	if !lastRun.IsZero() {
		lastRunText = lastRun.In(time.Local).Format("2006-01-02 15:04:05")
	}
	modeCN := "整点排程 (签到 09:00/21:00 · 猫猫旅行 09:00/21:00 · 每日活跃上报 09:00/22:00 · Token保活 22:00 · 夜猫 01:00) + 模型额度窗口探针"
	modeIntl := "账号 Token 自动保活与凭证常驻 (每日 22:00 集中巡检) + 模型额度窗口探针"
	times := s.dailyChatTimes()

	return map[string]any{
		"enabled":       s.enabled.Load(),
		"mode":          modeCN,
		"mode_cn":       modeCN,
		"mode_intl":     modeIntl,
		"last_run_time": lastRunText,
		"next_run_time": s.nextRunTime(now).Format("2006-01-02 15:04:05"),
		"windows":       []any{},
		"quota_scans":   []any{},
		"daily_chat": map[string]any{
			"times":      times,
			"random":     false,
			"done_slots": []string{},
			"next_slot":  "",
			"live":       []any{},
			"budget_s":   0,
			"abandoned":  0,
		},
		"logs": logs,
	}
}
