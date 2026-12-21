package trae

import "testing"

func TestPoolSessionAffinityStickyAndDemote(t *testing.T) {
	pool, err := NewPool(t.TempDir())
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	if _, err := pool.Upsert(&Account{UID: "t1", AccessToken: "tok1"}); err != nil {
		t.Fatalf("Upsert t1: %v", err)
	}
	if _, err := pool.Upsert(&Account{UID: "t2", AccessToken: "tok2"}); err != nil {
		t.Fatalf("Upsert t2: %v", err)
	}

	// 同一会话连续两轮都应命中同一个账号（不再因 LastUsed 轮转）。
	a1 := pool.AcquireForSession("fp:sess-alpha", nil, nil)
	if a1 == nil {
		t.Fatalf("expected account on turn 1")
	}
	pool.release(a1)

	a2 := pool.AcquireForSession("fp:sess-alpha", nil, nil)
	if a2 == nil || a2.UID != a1.UID {
		t.Fatalf("expected sticky account %q on turn 2, got %v", a1.UID, a2)
	}
	pool.release(a2)

	// 失败路径调用 DemoteSession 后，下一轮应切换到另一个账号。
	pool.DemoteSession("fp:sess-alpha", a1.UID)
	a3 := pool.AcquireForSession("fp:sess-alpha", map[string]bool{a1.UID: true}, nil)
	if a3 == nil || a3.UID == a1.UID {
		t.Fatalf("expected failover account different from %q, got %v", a1.UID, a3)
	}
	pool.release(a3)

	// 故障切换成功后，后续轮次粘在新的健康账号上。
	a4 := pool.AcquireForSession("fp:sess-alpha", nil, nil)
	if a4 == nil || a4.UID != a3.UID {
		t.Fatalf("expected sticky account %q after failover, got %v", a3.UID, a4)
	}
	pool.release(a4)
}
