package quwork

import (
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

// TestQuWorkCandidatesStates 覆盖启用/停用/Token 过期/冷却/耗尽。
func TestQuWorkCandidatesStates(t *testing.T) {
	now := time.Now()
	nowSec := float64(now.Unix())
	s := New(t.TempDir(), nil)
	s.mu.Lock()
	s.loaded = true
	s.maxConcurrent = 4
	s.accounts = []*Account{
		{UID: "ok", AccessToken: "tk", ExpiresAt: nowSec + 3600},
		{UID: "disabled", AccessToken: "tk", Disabled: true},
		{UID: "expired", AccessToken: "tk", ExpiresAt: nowSec - 10},
		{UID: "cooling", AccessToken: "tk", CoolUntil: nowSec + 60},
		{UID: "exhausted", AccessToken: "tk", Credits: map[string]any{"remain": 0.0}},
	}
	s.mu.Unlock()

	got := map[string]core.AutoCandidate{}
	for _, c := range s.Candidates(now) {
		got[c.UID] = c
	}
	if !got["ok"].Enabled || !got["ok"].TokenValid {
		t.Fatalf("ok 应启用且凭据有效")
	}
	if got["disabled"].Enabled {
		t.Fatalf("disabled 应 Enabled=false")
	}
	if got["expired"].TokenValid {
		t.Fatalf("expired 应 TokenValid=false")
	}
	if !got["cooling"].Cooling {
		t.Fatalf("cooling 应 Cooling=true")
	}
	if !got["exhausted"].QuotaExhausted {
		t.Fatalf("exhausted 应 QuotaExhausted=true")
	}
	if got["ok"].ExpiringDays != nil || got["ok"].ExpiringHint {
		t.Fatalf("QuWork 不应有临期信息")
	}
	if got["ok"].MaxConcurrent != 4 {
		t.Fatalf("MaxConcurrent=%d", got["ok"].MaxConcurrent)
	}
	if got["ok"].Realm != core.AutoRealmQuWork {
		t.Fatalf("Realm=%q", got["ok"].Realm)
	}
	if len(got["ok"].Models) == 0 {
		t.Fatalf("Models 不应为空（应回退 seed）")
	}
}

// TestQuWorkCandidatesConcurrentRead 并发读取无数据竞争。
func TestQuWorkCandidatesConcurrentRead(t *testing.T) {
	s := New(t.TempDir(), nil)
	s.mu.Lock()
	s.loaded = true
	s.accounts = []*Account{{UID: "a", AccessToken: "t"}, {UID: "b", AccessToken: "t"}}
	s.mu.Unlock()
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if got := s.Candidates(now); len(got) != 2 {
					t.Errorf("候选数=%d", len(got))
					return
				}
			}
		}()
	}
	wg.Wait()
}
