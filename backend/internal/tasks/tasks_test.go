package tasks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func TestCheckinStateClassification(t *testing.T) {
	cases := []struct {
		code int
		msg  string
		want string
	}{
		{0, "success", "checked"},
		{0, "签到成功", "checked"},
		{0, "签到失败", "failed"},
		{10001, "今日已签到", "already"},
		{1, "系统繁忙，请稍后再试", "pending"},
		{0, "处理中", "pending"},
		{42, "unknown", "failed"},
	}
	for _, tc := range cases {
		if got := CheckinState(tc.code, tc.msg); got != tc.want {
			t.Fatalf("CheckinState(%d, %q) = %q, want %q", tc.code, tc.msg, got, tc.want)
		}
	}
}

func TestCheckinRecordsOneActivityPerRealAttempt(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	var hits atomic.Int32
	var pathSeen atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		pathSeen.Store(r.URL.Path)
		if r.URL.Path != "/v2/billing/meter/daily-checkin" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":{"credits":5}}`))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	svc := New(Options{
		AccountsDir:   dir,
		UsageDir:      dir,
		Now:           func() time.Time { return now },
		BillingBaseCN: upstream.URL,
		ChatBaseCN:    upstream.URL,
	})
	acc := &core.Account{UID: "cn-uid-1", Realm: "cn", Nickname: "CN Nick", TasksEnabled: true, AccessToken: "token-abc"}

	result := svc.Checkin(context.Background(), acc, TriggerManual)
	if result["ok"] != true {
		t.Fatalf("checkin result = %v", result)
	}
	if got, _ := pathSeen.Load().(string); got != "/v2/billing/meter/daily-checkin" {
		t.Fatalf("upstream path = %q", got)
	}
	page, err := svc.Activity().Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 {
		t.Fatalf("activity rows after manual checkin = %d, want 1", page.Total)
	}
	row := page.Rows[0]
	if row.Task != TaskCheckin || row.Trigger != TriggerManual || !row.OK || row.UID != "cn-uid-1" || row.Realm != "cn" {
		t.Fatalf("unexpected activity row: %+v", row)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d", hits.Load())
	}

	// A nested call is modelled by an empty trigger: the upstream attempt is
	// real but must not add a second activity row.
	result = svc.Checkin(context.Background(), acc, "")
	if result["ok"] != true {
		t.Fatalf("nested checkin result = %v", result)
	}
	if hits.Load() != 2 {
		t.Fatalf("nested call did not reach upstream: hits=%d", hits.Load())
	}
	page, _ = svc.Activity().Query(ActivityQuery{Range: "all"})
	if page.Total != 1 {
		t.Fatalf("nested checkin double-logged: total=%d", page.Total)
	}

	// A later top-level manual attempt adds exactly one more row.
	svc.Checkin(context.Background(), acc, TriggerManual)
	page, _ = svc.Activity().Query(ActivityQuery{Range: "all"})
	if page.Total != 2 {
		t.Fatalf("total after second manual checkin = %d, want 2", page.Total)
	}

	// A scheduled attempt also logs its own row with the scheduler trigger.
	svc.Checkin(context.Background(), acc, TriggerScheduler)
	page, _ = svc.Activity().Query(ActivityQuery{Range: "all"})
	if page.Total != 3 || page.Rows[0].Trigger != TriggerScheduler {
		t.Fatalf("scheduler row missing: total=%d first=%+v", page.Total, page.Rows[0])
	}
}

func TestCheckinFailedAttemptIsStillRecorded(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":500,"msg":"boom"}`))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	svc := New(Options{
		AccountsDir:   dir,
		UsageDir:      dir,
		Now:           func() time.Time { return now },
		BillingBaseCN: upstream.URL,
	})
	acc := &core.Account{UID: "cn-uid-2", Realm: "cn", Nickname: "CN Nick", TasksEnabled: true, AccessToken: "token-abc"}
	result := svc.Checkin(context.Background(), acc, TriggerManual)
	if result["ok"] != false {
		t.Fatalf("failed checkin should report ok=false: %v", result)
	}
	page, err := svc.Activity().Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Rows[0].OK {
		t.Fatalf("failed attempt row: total=%d rows=%+v", page.Total, page.Rows)
	}
	if page.Rows[0].Task != TaskCheckin || page.Rows[0].Trigger != TriggerManual {
		t.Fatalf("failed row metadata: %+v", page.Rows[0])
	}
}

func TestDailyChatRecordsOneActivityPerRealAttempt(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v2/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	svc := New(Options{
		AccountsDir:     dir,
		UsageDir:        dir,
		Now:             func() time.Time { return now },
		ChatBaseIntl:    upstream.URL,
		BillingBaseIntl: upstream.URL,
	})
	acc := &core.Account{UID: "intl-uid-1", Realm: "intl", Nickname: "Intl Nick", TasksEnabled: true, AccessToken: "token-xyz"}

	result := svc.DailyChat(context.Background(), acc, TriggerManual)
	if result["ok"] != true {
		t.Fatalf("daily chat result = %v", result)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d", hits.Load())
	}
	page, err := svc.Activity().Query(ActivityQuery{Range: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 {
		t.Fatalf("daily chat rows = %d, want 1", page.Total)
	}
	row := page.Rows[0]
	if row.Task != TaskDailyChat || row.Trigger != TriggerManual || !row.OK || row.UID != "intl-uid-1" || row.Realm != "intl" {
		t.Fatalf("unexpected daily chat row: %+v", row)
	}

	// Reset the same-day guard so the nested (empty-trigger) call reaches
	// upstream again; it must not add an activity row.
	acc.LastDailyChat = ""
	result = svc.DailyChat(context.Background(), acc, "")
	if result["ok"] != true {
		t.Fatalf("nested daily chat result = %v", result)
	}
	if hits.Load() != 2 {
		t.Fatalf("nested daily chat did not reach upstream: hits=%d", hits.Load())
	}
	page, _ = svc.Activity().Query(ActivityQuery{Range: "all"})
	if page.Total != 1 {
		t.Fatalf("nested daily chat double-logged: total=%d", page.Total)
	}
}

func TestDailyChatSkipsAfterSameDaySuccess(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	svc := New(Options{
		AccountsDir:  dir,
		UsageDir:     dir,
		Now:          func() time.Time { return now },
		ChatBaseIntl: upstream.URL,
	})
	acc := &core.Account{UID: "intl-uid-2", Realm: "intl", TasksEnabled: true, AccessToken: "token"}
	if res := svc.DailyChat(context.Background(), acc, TriggerManual); res["ok"] != true {
		t.Fatalf("first daily chat: %v", res)
	}
	res := svc.DailyChat(context.Background(), acc, TriggerManual)
	if res["skipped"] != true {
		t.Fatalf("second daily chat should be skipped: %v", res)
	}
	if hits.Load() != 1 {
		t.Fatalf("skipped daily chat hit upstream: hits=%d", hits.Load())
	}
	page, _ := svc.Activity().Query(ActivityQuery{Range: "all"})
	if page.Total != 1 {
		t.Fatalf("skip should not add an activity row: total=%d", page.Total)
	}
}
