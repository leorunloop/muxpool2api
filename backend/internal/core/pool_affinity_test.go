package core

import (
	"testing"
	"time"
)

func TestPickForSessionL1L2L3PackFirstAndDemote(t *testing.T) {
	dir := t.TempDir()
	pool := NewPool(dir)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	pool.SetClock(func() time.Time { return now })
	pool.Affinity().SetClock(func() time.Time { return now })

	for _, uid := range []string{"u1", "u2", "u3"} {
		acc := &Account{
			UID:         uid,
			Realm:       RealmCN,
			Enabled:     true,
			AccessToken: "tok-" + uid,
		}
		if err := pool.Add(acc); err != nil {
			t.Fatalf("add %s: %v", uid, err)
		}
	}

	// 1. 首轮会话 s1（携带前缀 pfx-code）从冷池选出第一个账号，并绑定 L1/L2/L3。
	first := pool.PickForSession("s1", PickOptions{
		Realm:      RealmCN,
		Model:      "deepseek-v4.1-flash",
		PrefixKey:  "pfx-code",
		PreferWarm: true,
	})
	if first == nil {
		t.Fatal("expected initial pick")
	}

	// 2. 新会话 s2 携带相同前缀 pfx-code，命中 L2 前缀亲和，复用同一热号。
	second := pool.PickForSession("s2", PickOptions{
		Realm:      RealmCN,
		Model:      "deepseek-v4.1-flash",
		PrefixKey:  "pfx-code",
		PreferWarm: true,
	})
	if second == nil || second.UID != first.UID {
		t.Fatalf("L2 prefix affinity failed: got %v, want %s", second, first.UID)
	}

	// 3. 新会话 s3 无前缀（PrefixKey=""），但开启 PreferWarm，命中 L3 热号聚焦，继续复用同一热号。
	third := pool.PickForSession("s3", PickOptions{
		Realm:      RealmCN,
		Model:      "deepseek-v4.1-flash",
		PreferWarm: true,
	})
	if third == nil || third.UID != first.UID {
		t.Fatalf("L3 pack-first warm affinity failed: got %v, want %s", third, first.UID)
	}

	// 4. 模拟该热号失败：DemoteSession 同步降级 L1/L2/L3，后续请求平滑切到下一个健康账号。
	pool.DemoteSession("s1", "pfx-code", RealmCN, "deepseek-v4.1-flash", first.UID)
	next := pool.PickForSession("s4", PickOptions{
		Realm:      RealmCN,
		Model:      "deepseek-v4.1-flash",
		PrefixKey:  "pfx-code",
		PreferWarm: true,
		Exclude:    map[string]bool{first.UID: true},
	})
	if next == nil || next.UID == first.UID {
		t.Fatalf("failover after demote should pick another healthy account, got %v", next)
	}

	// 5. Demote + 新热号上岗后，新会话 s5（不带 Exclude）应直接落在新热号上，不再回头打故障号。
	after := pool.PickForSession("s5", PickOptions{
		Realm:      RealmCN,
		Model:      "deepseek-v4.1-flash",
		PrefixKey:  "pfx-code",
		PreferWarm: true,
	})
	if after == nil || after.UID != next.UID {
		t.Fatalf("new warm slot should stick to %s, got %v", next.UID, after)
	}
}
