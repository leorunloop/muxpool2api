package codearts

import (
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func candInfo(amount, remain, expiring float64) map[string]any {
	return map[string]any{
		"credits": map[string]any{
			"total": map[string]any{"amount": amount, "remain": remain, "used": amount - remain, "expiring": expiring},
		},
	}
}

// TestCodeArtsCandidatesExpiringHint 覆盖 expiring>0 的 hint 与 expiring==0 的区分。
func TestCodeArtsCandidatesExpiringHint(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour).Format(time.RFC3339)
	s := For(t.TempDir(), nil)
	s.mu.Lock()
	s.loaded = true
	s.accounts = []*Account{
		{UID: "hint", Auth: authDoc{"expiration": future}, MaxConcurrent: 3, Info: candInfo(100, 50, 10), Models: []Model{{ID: "glm-5.3"}}},
		{UID: "no-hint", Auth: authDoc{"expiration": future}, Info: candInfo(100, 50, 0)},
		{UID: "consumed", Auth: authDoc{"expiration": future}, Info: candInfo(100, 0, 5)},
		{UID: "disabled", Auth: authDoc{"expiration": future}, Disabled: true},
		{UID: "cooling", Auth: authDoc{"expiration": future}, CoolUntil: float64(now.Unix() + 60)},
	}
	s.mu.Unlock()

	got := map[string]core.AutoCandidate{}
	for _, c := range s.Candidates(now) {
		got[c.UID] = c
	}
	if !got["hint"].ExpiringHint {
		t.Fatalf("hint 应 ExpiringHint=true")
	}
	if got["no-hint"].ExpiringHint {
		t.Fatalf("no-hint 应 ExpiringHint=false")
	}
	if got["hint"].ExpiringDays != nil {
		t.Fatalf("CodeArts ExpiringDays 应为 nil")
	}
	if !got["consumed"].QuotaExhausted {
		t.Fatalf("consumed 应标记 QuotaExhausted")
	}
	if got["disabled"].Enabled {
		t.Fatalf("disabled 应 Enabled=false")
	}
	if !got["cooling"].Cooling {
		t.Fatalf("cooling 应 Cooling=true")
	}
	if got["hint"].MaxConcurrent != 3 {
		t.Fatalf("MaxConcurrent=%d", got["hint"].MaxConcurrent)
	}
	if got["hint"].Realm != core.AutoRealmCodeArts {
		t.Fatalf("Realm=%q", got["hint"].Realm)
	}
}

// TestCodeArtsCandidatesConcurrentRead 并发读取无数据竞争。
func TestCodeArtsCandidatesConcurrentRead(t *testing.T) {
	now := time.Now()
	s := For(t.TempDir(), nil)
	s.mu.Lock()
	s.loaded = true
	s.accounts = []*Account{{UID: "a", Auth: authDoc{}}, {UID: "b", Auth: authDoc{}}}
	s.mu.Unlock()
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
