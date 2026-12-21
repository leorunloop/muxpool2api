package doubaowork

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestCheckinPendingCooldown 验证「上游已受理但未结算」在冷却期内直接复用缓存，
// 不会对上游反复发起领奖请求。
func TestCheckinPendingCooldown(t *testing.T) {
	f := &fakeCampaign{
		launchStatus: 200,
		detailBodies: []string{detailBody(false, 0, 200)},
		claimStatus:  200,
		claimBody:    `{"code":0,"data":{"biz_error":{"code":3,"message":"领取结果确认中，请稍后重试"},"task_status":0}}`,
	}
	f.start(t)

	oldCooldown := checkinPendingCooldown
	checkinPendingCooldown = 10 * time.Minute
	t.Cleanup(func() { checkinPendingCooldown = oldCooldown })

	s := New(t.TempDir(), nil)
	a := newTestAccount()
	s.mu.Lock()
	s.acnts[a.UID] = a
	s.order = append(s.order, a.UID)
	s.mu.Unlock()

	first, err := s.Checkin(context.Background(), a.UID)
	if err != nil {
		t.Fatalf("first checkin: %v", err)
	}
	if first["status"] != "pending" {
		t.Fatalf("want pending, got %v", first)
	}
	msg := str(first["message"])
	if !strings.Contains(msg, "领取结果确认中") || !strings.Contains(msg, "200") {
		t.Fatalf("pending 文案应带上游原因与预计额度, got %q", msg)
	}
	if f.claimCalls != 1 {
		t.Fatalf("want 1 claim call, got %d", f.claimCalls)
	}

	second, err := s.Checkin(context.Background(), a.UID)
	if err != nil {
		t.Fatalf("second checkin: %v", err)
	}
	if second["cached"] != true {
		t.Fatalf("冷却期内应命中缓存, got %v", second)
	}
	if f.claimCalls != 1 {
		t.Fatalf("冷却期内不应再次请求领奖接口, got %d", f.claimCalls)
	}
}

// TestCheckinSkipsManuallyDisabledAndEmptyTargets 验证全员签到跳过手动停用与无 Cookie 账号。
func TestCheckinSkipsManuallyDisabledAndEmptyTargets(t *testing.T) {
	s := New(t.TempDir(), nil)
	disabled := newTestAccount()
	disabled.UID = "dw-disabled"
	disabled.Disabled = true
	disabled.DisabledReason = "手动停用"

	noCookie := newTestAccount()
	noCookie.UID = "dw-nocookie"
	noCookie.Cookie = ""

	s.mu.Lock()
	s.acnts[disabled.UID] = disabled
	s.acnts[noCookie.UID] = noCookie
	s.order = append(s.order, disabled.UID, noCookie.UID)
	s.mu.Unlock()

	out, err := s.Checkin(context.Background(), "")
	if err != nil {
		t.Fatalf("checkin: %v", err)
	}
	if out["ok"] != false {
		t.Fatalf("无可签到账号时应返回 ok=false, got %v", out)
	}
	if str(out["message"]) == "" {
		t.Fatalf("应返回明确提示文案, got %v", out)
	}
}
