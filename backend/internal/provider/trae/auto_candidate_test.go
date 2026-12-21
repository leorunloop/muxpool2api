package trae

import (
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func floatPtr(v float64) *float64 { return &v }

// TestTraeCandidatesExpiring 验证 quota_expire_at 的向上取整与边界。
func TestTraeCandidatesExpiring(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	oneHour := &Account{UID: "one-hour", AccessToken: "tk", Enabled: true, QuotaExpireAt: now.Unix() + 3600, QuotaRemain: floatPtr(10), QuotaLimit: floatPtr(100)}
	twoDay := &Account{UID: "two-day", AccessToken: "tk", Enabled: true, QuotaExpireAt: now.Unix() + 25*3600, QuotaRemain: floatPtr(10), QuotaLimit: floatPtr(100)}
	unknown := &Account{UID: "unknown", AccessToken: "tk", Enabled: true}
	expired := &Account{UID: "expired", AccessToken: "tk", Enabled: true, QuotaExpireAt: now.Unix() - 10, QuotaRemain: floatPtr(0), QuotaLimit: floatPtr(100)}
	cooling := &Account{UID: "cooling", AccessToken: "tk", Enabled: true, CooldownUntil: float64(now.Unix() + 60)}

	p := &Pool{accounts: []*Account{oneHour, twoDay, unknown, expired, cooling}}
	p.SetMaxConcurrent(5)
	m := &Manager{pool: p}

	got := map[string]core.AutoCandidate{}
	for _, c := range m.Candidates(now) {
		got[c.UID] = c
	}
	if len(got) != 5 {
		t.Fatalf("候选数 = %d, 期望 5", len(got))
	}
	if d := got["one-hour"].ExpiringDays; d == nil || *d != 1 {
		t.Fatalf("one-hour ExpiringDays = %v, 期望 1", d)
	}
	if d := got["two-day"].ExpiringDays; d == nil || *d != 2 {
		t.Fatalf("two-day ExpiringDays = %v, 期望 2", d)
	}
	if d := got["unknown"].ExpiringDays; d != nil {
		t.Fatalf("unknown ExpiringDays = %v, 期望 nil", d)
	}
	if d := got["expired"].ExpiringDays; d == nil || *d != 0 {
		t.Fatalf("expired ExpiringDays = %v, 期望 0", d)
	}
	if !got["expired"].QuotaExhausted {
		t.Fatalf("expired 应标记 QuotaExhausted")
	}
	if !got["cooling"].Cooling {
		t.Fatalf("cooling 应标记 Cooling")
	}
	if got["one-hour"].MaxConcurrent != 5 {
		t.Fatalf("MaxConcurrent = %d, 期望 5", got["one-hour"].MaxConcurrent)
	}
	if got["one-hour"].Realm != core.AutoRealmTrae {
		t.Fatalf("Realm = %q", got["one-hour"].Realm)
	}
}

// TestTraeCandidatesConcurrentRead 并发读取无数据竞争。
func TestTraeCandidatesConcurrentRead(t *testing.T) {
	p := &Pool{accounts: []*Account{{UID: "a", AccessToken: "t", Enabled: true}, {UID: "b", AccessToken: "t", Enabled: true}}}
	p.SetMaxConcurrent(3)
	m := &Manager{pool: p}
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if got := m.Candidates(now); len(got) != 2 {
					t.Errorf("候选数 = %d", len(got))
					return
				}
			}
		}()
	}
	wg.Wait()
}
