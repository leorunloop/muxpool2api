package tasks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func newSchedulerForTest(t *testing.T, now time.Time, tick time.Duration) (*Scheduler, *core.Settings, string) {
	t.Helper()
	dir := t.TempDir()
	settings := core.OpenSettings(dir)
	svc := New(Options{
		UsageDir:     filepath.Join(dir, "usage"),
		Settings:     settings,
		Now:          func() time.Time { return now },
		TickInterval: tick,
	})
	t.Cleanup(svc.Close)
	return svc.Scheduler(), settings, dir
}

func schedulerLogs(s *Scheduler) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.logs...)
}

func TestSchedulerStatusDefaults(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	sched, _, _ := newSchedulerForTest(t, now, time.Hour)

	if !sched.Enabled() {
		t.Fatal("scheduler should default to enabled when settings has no key")
	}
	status := sched.Status()
	for _, key := range []string{
		"enabled", "mode", "mode_cn", "mode_intl", "last_run_time",
		"next_run_time", "windows", "quota_scans", "daily_chat", "logs",
	} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status missing %q: %v", key, status)
		}
	}
	if status["enabled"] != true {
		t.Fatalf("status enabled = %v", status["enabled"])
	}
	if status["last_run_time"] != "尚未运行" {
		t.Fatalf("last_run_time = %v", status["last_run_time"])
	}
	nextText, _ := status["next_run_time"].(string)
	next, err := time.ParseInLocation("2006-01-02 15:04:05", nextText, time.Local)
	if err != nil {
		t.Fatalf("next_run_time %q: %v", nextText, err)
	}
	if !next.After(now) {
		t.Fatalf("next_run_time %v should be after now %v", next, now)
	}
	if next.Hour() != 21 || next.Minute() != 0 {
		t.Fatalf("next slot after 12:00 should be 21:00, got %v", next)
	}
	chat, ok := status["daily_chat"].(map[string]any)
	if !ok {
		t.Fatalf("daily_chat not an object: %T", status["daily_chat"])
	}
	times, ok := chat["times"].([]string)
	if !ok || len(times) != 2 || times[0] != "09:00" || times[1] != "21:00" {
		t.Fatalf("daily_chat.times = %#v", chat["times"])
	}
	if chat["random"] != false {
		t.Fatalf("daily_chat.random = %v", chat["random"])
	}
}

func TestSchedulerStartTogglePersistTriggerClose(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	sched, settings, dir := newSchedulerForTest(t, now, time.Hour)

	sched.Start()
	sched.Start() // idempotent
	if !sched.Running() && !sched.started.Load() {
		t.Fatal("scheduler did not start")
	}
	if !strings.Contains(strings.Join(schedulerLogs(sched), "\n"), "调度器已启动") {
		t.Fatalf("start not logged: %v", schedulerLogs(sched))
	}

	// Toggle flips, persists to settings.json, and reports the new state.
	off := sched.Toggle()
	if off["enabled"] != false {
		t.Fatalf("toggle off status = %v", off["enabled"])
	}
	if sched.Enabled() {
		t.Fatal("scheduler still enabled after toggle")
	}
	data, err := settings.Load()
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := data[SchedulerSettingsKey]
	if !ok {
		t.Fatalf("settings.json missing %q", SchedulerSettingsKey)
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil || enabled {
		t.Fatalf("persisted enabled = %s (err=%v)", raw, err)
	}
	disk, err := os.ReadFile(filepath.Join(dir, "settings.json")) //nolint:gosec // 测试临时目录
	if err != nil || !strings.Contains(string(disk), "scheduler_enabled") {
		t.Fatalf("settings.json on disk: %s (err=%v)", disk, err)
	}

	// A fresh service on the same settings reads the persisted disabled state.
	fresh := New(Options{UsageDir: filepath.Join(dir, "usage2"), Settings: settings, Now: func() time.Time { return now }})
	if fresh.Scheduler().Enabled() {
		t.Fatal("persisted disabled state was not loaded")
	}
	fresh.Close()

	on := sched.Toggle()
	if on["enabled"] != true {
		t.Fatalf("toggle on status = %v", on["enabled"])
	}
	data, _ = settings.Load()
	if err := json.Unmarshal(data[SchedulerSettingsKey], &enabled); err != nil || !enabled {
		t.Fatalf("persisted enabled after second toggle = %s", data[SchedulerSettingsKey])
	}

	// TriggerNow runs a background sweep; WaitRun confirms it finishes.
	ack := sched.TriggerNow()
	if ack["ok"] != true {
		t.Fatalf("trigger ack = %v", ack)
	}
	if !sched.WaitRun(5 * time.Second) {
		t.Fatal("scheduled sweep did not finish within 5s")
	}
	status := sched.Status()
	if status["last_run_time"] == "尚未运行" {
		t.Fatal("last_run_time not set after trigger")
	}
	if sched.lastRun.IsZero() {
		t.Fatal("lastRun not recorded")
	}

	// Close stops the loop and is idempotent; a closed scheduler rejects triggers.
	sched.Close()
	sched.Close()
	if !sched.closed.Load() {
		t.Fatal("scheduler not marked closed")
	}
	again := sched.TriggerNow()
	if again["ok"] != false {
		t.Fatalf("trigger after close = %v", again)
	}
	if msg, _ := again["msg"].(string); msg == "" {
		t.Fatal("trigger after close should carry a message")
	}
	// Start after Close is a no-op and must not spawn a goroutine.
	sched.Start()
	if sched.ctx == nil {
		t.Fatal("started scheduler lost its context")
	}
}

func TestSchedulerTickOnceSlots(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 30, 0, 0, time.Local)
	sched, _, _ := newSchedulerForTest(t, now, time.Hour)
	sched.Start()

	// Outside the scheduled hours nothing happens.
	sched.tickOnce(time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local))
	if sched.lastSlot != "" {
		t.Fatalf("12:00 should not be a slot, got %q", sched.lastSlot)
	}

	sched.tickOnce(now)
	if sched.lastSlot != "2026-12-15-09" {
		t.Fatalf("lastSlot = %q", sched.lastSlot)
	}
	if !sched.WaitRun(5 * time.Second) {
		t.Fatal("09:00 slot run did not finish")
	}

	// Same hour on the same day is de-duplicated: no second run is started.
	sched.mu.Lock()
	sched.lastRun = time.Time{}
	sched.mu.Unlock()
	sched.tickOnce(now)
	time.Sleep(20 * time.Millisecond)
	if !sched.lastRun.IsZero() {
		t.Fatal("duplicate tick for the same slot started a second sweep")
	}

	// Another scheduled hour starts a new sweep.
	sched.tickOnce(time.Date(2026, 12, 15, 21, 15, 0, 0, time.Local))
	if sched.lastSlot != "2026-12-15-21" {
		t.Fatalf("lastSlot after 21:00 tick = %q", sched.lastSlot)
	}
	if !sched.WaitRun(5 * time.Second) {
		t.Fatal("21:00 slot run did not finish")
	}
}

func TestSchedulerDisabledTickDoesNothing(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 30, 0, 0, time.Local)
	sched, _, _ := newSchedulerForTest(t, now, time.Hour)
	sched.Start()
	sched.Toggle() // disable

	sched.tickOnce(now)
	if sched.lastSlot != "" {
		t.Fatalf("disabled scheduler recorded a slot %q", sched.lastSlot)
	}
	if !sched.lastRun.IsZero() {
		t.Fatal("disabled scheduler ran a sweep")
	}
}

func TestSchedulerWaitRunIdle(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	sched, _, _ := newSchedulerForTest(t, now, time.Hour)
	if !sched.WaitRun(50 * time.Millisecond) {
		t.Fatal("idle scheduler reported busy")
	}
	if sched.Running() {
		t.Fatal("new scheduler should be idle")
	}
}
