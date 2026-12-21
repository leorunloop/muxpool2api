package doubaowork

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeCampaign 模拟豆包活动中心的三个接口。
type fakeCampaign struct {
	launchStatus int
	detailBodies []string // 依次返回；用完后重复最后一条
	claimBody    string
	claimStatus  int
	detailCalls  int
	claimCalls   int
	lastQuery    string
}

func (f *fakeCampaign) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.lastQuery = r.URL.RawQuery
		switch {
		case strings.HasSuffix(r.URL.Path, "/alice/user/launch"):
			w.WriteHeader(f.launchStatus)
			_, _ = w.Write([]byte(`{"code":0}`))
		case strings.HasSuffix(r.URL.Path, "/campaign/v3/detail/"):
			idx := f.detailCalls
			if idx >= len(f.detailBodies) {
				idx = len(f.detailBodies) - 1
			}
			f.detailCalls++
			_, _ = w.Write([]byte(f.detailBodies[idx]))
		case strings.HasSuffix(r.URL.Path, "/campaign/item/reward/claim/"):
			f.claimCalls++
			w.WriteHeader(f.claimStatus)
			_, _ = w.Write([]byte(f.claimBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	oldURL, oldInterval := campaignBaseURL, checkinPollInterval
	campaignBaseURL = srv.URL
	checkinPollInterval = time.Millisecond
	t.Cleanup(func() { campaignBaseURL, checkinPollInterval = oldURL, oldInterval })
}

func detailBody(checked bool, days, reward int) string {
	payload := map[string]any{
		"code": 0,
		"data": map[string]any{
			"tasks": []any{
				map[string]any{
					"campaign_code":       "daily_signin",
					"campaign_group_code": "pc_incentive_task_mvp_v3",
					"task_kind":           "daily_signin",
					"task_status":         0,
					"daily_checkin": map[string]any{
						"checked_in_today": checked,
						"continuous_days":  days,
						"total_days":       30,
						"reward":           map[string]any{"reward_amount": reward, "reward_type": "credit"},
					},
				},
			},
		},
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func newTestAccount() *account {
	return &account{UID: "db-1", Name: "豆包一号", Cookie: "sessionid=abc; s_v_web_id=verify_x", DeviceID: "dev-1", WebID: "web-1"}
}

// TestCampaignCheckinAlready 已签到时直接返回 already，不再打领奖接口。
func TestCampaignCheckinAlready(t *testing.T) {
	f := &fakeCampaign{launchStatus: 200, detailBodies: []string{detailBody(true, 7, 50)}, claimStatus: 200}
	f.start(t)
	s := &Service{}
	res := s.doCampaignCheckin(context.Background(), newTestAccount(), 5*time.Second)
	if res["status"] != "already" || res["ok"] != true {
		t.Fatalf("want already/true, got %v", res)
	}
	if f.claimCalls != 0 {
		t.Fatalf("已签到时不应请求领奖接口, got %d calls", f.claimCalls)
	}
	if !strings.Contains(f.lastQuery, "aid=1044603") || !strings.Contains(f.lastQuery, "fp=verify_dev-1") {
		t.Fatalf("缺少客户端指纹参数: %s", f.lastQuery)
	}
	if res["reward"] != "50 积分" {
		t.Fatalf("reward want 50 积分, got %v", res["reward"])
	}
}

// TestCampaignCheckinOK 领奖返回 checked_in 时判定成功。
func TestCampaignCheckinOK(t *testing.T) {
	f := &fakeCampaign{
		launchStatus: 200,
		detailBodies: []string{detailBody(false, 0, 50)},
		claimStatus:  200,
		claimBody:    `{"code":0,"data":{"checked_in":true,"task_status":1}}`,
	}
	f.start(t)
	res := (&Service{}).doCampaignCheckin(context.Background(), newTestAccount(), 5*time.Second)
	if res["status"] != "ok" || res["ok"] != true {
		t.Fatalf("want ok/true, got %v", res)
	}
	if f.claimCalls != 1 {
		t.Fatalf("want 1 claim call, got %d", f.claimCalls)
	}
}

// TestCampaignCheckinPending 领奖只被受理（biz_error）时回读 detail，仍未到账则返回 pending 并带上游文案。
func TestCampaignCheckinPending(t *testing.T) {
	f := &fakeCampaign{
		launchStatus: 200,
		detailBodies: []string{detailBody(false, 0, 50)},
		claimStatus:  200,
		claimBody:    `{"code":0,"data":{"biz_error":{"code":3,"message":"领取结果确认中，请稍后在客户端查看"},"task_status":0}}`,
	}
	f.start(t)
	res := (&Service{}).doCampaignCheckin(context.Background(), newTestAccount(), 5*time.Second)
	if res["status"] != "pending" || res["ok"] != false {
		t.Fatalf("want pending/false, got %v", res)
	}
	if !strings.Contains(str(res["message"]), "领取结果确认中") {
		t.Fatalf("message 应透出上游文案, got %v", res["message"])
	}
	if f.claimCalls != 1 {
		t.Fatalf("want 1 claim call, got %d", f.claimCalls)
	}
	if f.detailCalls < 2 {
		t.Fatalf("应回读 detail 确认, got %d detail calls", f.detailCalls)
	}
}

// TestCampaignCheckinBlocked 上游 710010702 判为需客户端签到。
func TestCampaignCheckinBlocked(t *testing.T) {
	f := &fakeCampaign{
		launchStatus: 200,
		detailBodies: []string{detailBody(false, 0, 50)},
		claimStatus:  200,
		claimBody:    `{"code":710010702,"message":"系统错误"}`, //nolint:gosec // 上游错误码，非凭证
	}
	f.start(t)
	res := (&Service{}).doCampaignCheckin(context.Background(), newTestAccount(), 5*time.Second)
	if res["status"] != "blocked" {
		t.Fatalf("want blocked, got %v", res)
	}
}

// TestCampaignCheckinNoTask 任务清单里没有签到项时返回 no_campaign。
func TestCampaignCheckinNoTask(t *testing.T) {
	f := &fakeCampaign{
		launchStatus: 200,
		detailBodies: []string{`{"code":0,"data":{"tasks":[]}}`},
		claimStatus:  200,
	}
	f.start(t)
	res := (&Service{}).doCampaignCheckin(context.Background(), newTestAccount(), 5*time.Second)
	if res["status"] != "no_campaign" {
		t.Fatalf("want no_campaign, got %v", res)
	}
}

// TestCampaignCheckinLaunchFailure 会话建立失败时不再继续请求。
func TestCampaignCheckinLaunchFailure(t *testing.T) {
	f := &fakeCampaign{launchStatus: 502, detailBodies: []string{detailBody(false, 0, 50)}, claimStatus: 200}
	f.start(t)
	res := (&Service{}).doCampaignCheckin(context.Background(), newTestAccount(), 5*time.Second)
	if res["status"] != "error" {
		t.Fatalf("want error, got %v", res)
	}
	if f.detailCalls != 0 {
		t.Fatalf("launch 失败后不应读 detail, got %d", f.detailCalls)
	}
}

// TestCampaignCheckinWebCookie 网页版 Cookie（aid=497858）直接拒绝。
func TestCampaignCheckinWebCookie(t *testing.T) {
	f := &fakeCampaign{launchStatus: 200, detailBodies: []string{detailBody(false, 0, 50)}, claimStatus: 200}
	f.start(t)
	a := newTestAccount()
	a.LocalAppID = "497858"
	res := (&Service{}).doCampaignCheckin(context.Background(), a, 5*time.Second)
	if res["status"] != "no_campaign" {
		t.Fatalf("want no_campaign for web cookie, got %v", res)
	}
}

// TestCampaignQueryIncludesFingerprint 校验活动中心 query 的关键参数。
func TestCampaignQueryIncludesFingerprint(t *testing.T) {
	q := campaignQuery(&account{DeviceID: "dev-9", WebID: "web-9"})
	want := map[string]string{"aid": "1044603", "device_id": "dev-9", "fp": "verify_dev-9", "web_id": "web-9", "pc_version": "2.33.5"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Fatalf("query[%s] want %q, got %q", k, v, q.Get(k))
		}
	}
}
