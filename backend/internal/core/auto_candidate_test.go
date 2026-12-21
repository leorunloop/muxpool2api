package core

import (
	"sync"
	"testing"
	"time"
)

// TestPoolCandidatesWorkBuddy 覆盖 WorkBuddy 候选快照的临期、耗尽、冷却与凭据状态。
func TestPoolCandidatesWorkBuddy(t *testing.T) {
	normal := testAccount("a-normal", RealmCN)
	zero := testAccount("b-zero", RealmCN)
	missing := testAccount("c-missing", RealmIntl)
	exhausted := testAccount("d-exhausted", RealmCN)
	cooling := testAccount("e-cooling", RealmCN)
	noToken := testAccount("f-notoken", RealmCN)
	noToken.AccessToken = ""

	pool := newTestPool(t, normal, zero, missing, exhausted, cooling, noToken)

	byUID := map[string]*Account{}
	for _, acc := range pool.Accounts() {
		byUID[acc.UID] = acc
	}
	// 临期视图只存在于内存，需在 Load 之后回填。
	byUID["a-normal"].SetExpiringCredit(7, 3, 500)
	byUID["b-zero"].SetExpiringCredit(7, 0, 500)
	byUID["d-exhausted"].SetExpiringCredit(7, 2, 0)
	byUID["d-exhausted"].Credits = map[string]any{
		"packages": []any{map[string]any{"remain": 0.0}},
	}
	byUID["e-cooling"].SetCooldown("", time.Now().Add(90*time.Second))

	pool.SetAutoModelCatalog(func(realm string) []string {
		return []string{"deepseek-v4.1-flash", "glm-5.3"}
	})

	cands := pool.Candidates(time.Now())
	if len(cands) != 6 {
		t.Fatalf("候选数 = %d, 期望 6", len(cands))
	}
	got := map[string]AutoCandidate{}
	for _, c := range cands {
		got[c.UID] = c
	}

	if d := got["a-normal"].ExpiringDays; d == nil || *d != 3 {
		t.Fatalf("a-normal ExpiringDays = %v, 期望 3", d)
	}
	if d := got["b-zero"].ExpiringDays; d == nil || *d != 0 {
		t.Fatalf("b-zero ExpiringDays = %v, 期望 0", d)
	}
	if d := got["c-missing"].ExpiringDays; d != nil {
		t.Fatalf("c-missing ExpiringDays = %v, 期望 nil", d)
	}
	if !got["d-exhausted"].QuotaExhausted {
		t.Fatalf("d-exhausted 应标记 QuotaExhausted")
	}
	if !got["e-cooling"].Cooling {
		t.Fatalf("e-cooling 应标记 Cooling")
	}
	if got["f-notoken"].TokenValid {
		t.Fatalf("f-notoken TokenValid 应为 false")
	}
	if got["a-normal"].MaxConcurrent < 1 {
		t.Fatalf("MaxConcurrent 必须 >= 1")
	}
	if len(got["a-normal"].Models) != 2 || got["a-normal"].Models[0] != "deepseek-v4.1-flash" {
		t.Fatalf("Models 未从目录回调注入: %v", got["a-normal"].Models)
	}
	if got["a-normal"].Realm != RealmCN || got["c-missing"].Realm != RealmIntl {
		t.Fatalf("Realm 映射错误")
	}
}

// TestPoolCandidatesConcurrentRead 并发读取候选快照，验证无数据竞争。
func TestPoolCandidatesConcurrentRead(t *testing.T) {
	pool := newTestPool(t, testAccount("u1", RealmCN), testAccount("u2", RealmIntl))
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if got := pool.Candidates(now); len(got) != 2 {
					t.Errorf("候选数 = %d, 期望 2", len(got))
					return
				}
			}
		}()
	}
	wg.Wait()
}
