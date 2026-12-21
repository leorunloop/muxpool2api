package server

import (
	"net/http"
	"testing"
)

// TestBalanceSummaryReflectsCreditsRefresh 验证手动 POST /accounts/credits
// 刷新积分后 /v1/balance-summary 立即返回最新余额。
//
// 这条路由此前走 serveUsageCached：它的缓存键只含账本 size/mtime 与定价戳，
// 刷新积分只写 accounts/*.json，账本没变 → 第二次 GET 命中旧缓存，继续报旧余额。
// 修复后直接 writeJSONCached（ETag/304 仍在），积分刷新后立刻可见。
func TestBalanceSummaryReflectsCreditsRefresh(t *testing.T) {
	mock := newCreditsMockUpstream(t)
	credits := map[string]any{"remain": 4.0, "used": 1.0, "size": 5.0}
	dp, token := newCreditsTestPlane(t, mock.server.URL,
		creditsTestAccountDoc("u1", "t1", credits, ""))

	getBalance := func() map[string]any {
		t.Helper()
		rec := creditsTestCall(t, dp, token, http.MethodGet, "/v1/balance-summary", "")
		creditsTestMustStatus(t, rec, http.StatusOK)
		var out map[string]any
		creditsTestDecode(t, rec, &out)
		return out
	}

	before := getBalance()
	if before["balance"] != 4.0 {
		t.Fatalf("刷新前 balance = %v，期望 4.0（%v）", before["balance"], before)
	}

	// 第一次 GET 已把 4.0 写进响应缓存；POST 刷新积分不应让缓存继续命中旧值。
	rec := creditsTestCall(t, dp, token, http.MethodPost, "/accounts/credits", "")
	creditsTestMustStatus(t, rec, http.StatusOK)

	after := getBalance()
	if after["balance"] == before["balance"] {
		t.Fatalf("POST /accounts/credits 后 /v1/balance-summary 仍返回旧余额 %v（命中陈旧缓存）", after["balance"])
	}
	if after["balance"] == nil {
		t.Fatalf("刷新后 balance 不应为空: %v", after)
	}
}
