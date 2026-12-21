package trae

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTraeUG 模拟 ug 侧的签到状态/领取接口。
type fakeTraeUG struct {
	checkedIn   atomic.Bool
	claimCodes  []int // 依次返回；用尽后重复最后一条
	claimCalls  int32
	statusCalls int32
}

func (f *fakeTraeUG) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, PATH_CHECKIN_STATE):
			f.statusCalls++
			if f.checkedIn.Load() {
				_, _ = w.Write([]byte(`{"checked_in":true,"credits":50,"did_checked_in":true,"enable":true,"code":0,"message":"success"}`))
				return
			}
			_, _ = w.Write([]byte(`{"checked_in":false,"credits":50,"did_checked_in":false,"enable":true,"code":0,"message":"success"}`))
		case strings.HasSuffix(r.URL.Path, PATH_CHECKIN_CLAIM):
			i := int(atomic.AddInt32(&f.claimCalls, 1)) - 1
			code := f.claimCodes[len(f.claimCodes)-1]
			if i < len(f.claimCodes) {
				code = f.claimCodes[i]
			}
			if code == 0 {
				f.checkedIn.Store(true)
				_, _ = w.Write([]byte(`{"code":0,"message":"success"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":` + str(code) + `,"message":"当前参与用户太多，请稍后再试"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MUXPOOL2API_TRAE_UG_URL", srv.URL)
	old := checkinRetryInterval
	checkinRetryInterval = time.Millisecond
	t.Cleanup(func() { checkinRetryInterval = old })
}

func testAcct() *Account {
	return &Account{UID: "trae-1", Nickname: "Trae 一号", AccessToken: "tok-1"}
}

// TestClaimCheckinAlready 已签到直接返回 already。
func TestClaimCheckinAlready(t *testing.T) {
	f := &fakeTraeUG{}
	f.checkedIn.Store(true)
	f.start(t)
	res, err := NewClient(nil).ClaimCheckin(context.Background(), testAcct(), "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res["already"] != true || res["ok"] != true {
		t.Fatalf("want already, got %v", res)
	}
	if atomic.LoadInt32(&f.claimCalls) != 0 {
		t.Fatalf("已签到时不应调用 claim, got %d", f.claimCalls)
	}
}

// TestClaimCheckinSucceedsAfterQueue 上游先返回 9074 排队、重试后成功。
func TestClaimCheckinSucceedsAfterQueue(t *testing.T) {
	f := &fakeTraeUG{claimCodes: []int{9074, 9074, 0}}
	f.start(t)
	res, err := NewClient(nil).ClaimCheckin(context.Background(), testAcct(), "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res["ok"] != true || res["checked_in"] != true {
		t.Fatalf("want ok after retry, got %v", res)
	}
	if atomic.LoadInt32(&f.claimCalls) != 3 {
		t.Fatalf("want 3 claim calls, got %d", f.claimCalls)
	}
}

// TestClaimCheckinQueueExhausted 重试耗尽后把上游 9074 透出为「排队中」。
func TestClaimCheckinQueueExhausted(t *testing.T) {
	f := &fakeTraeUG{claimCodes: []int{9074}}
	f.start(t)
	res, err := NewClient(nil).ClaimCheckin(context.Background(), testAcct(), "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res["ok"] != false {
		t.Fatalf("want ok=false, got %v", res)
	}
	if res["code"] != 9074 {
		t.Fatalf("want code 9074, got %v", res["code"])
	}
	if !strings.Contains(str(res["message"]), "排队") {
		t.Fatalf("message 应说明排队, got %v", res["message"])
	}
}

// TestClaimCheckinOtherCode 其它错误码立即失败并透出文案。
func TestClaimCheckinOtherCode(t *testing.T) {
	f := &fakeTraeUG{claimCodes: []int{5003}}
	f.start(t)
	res, err := NewClient(nil).ClaimCheckin(context.Background(), testAcct(), "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res["ok"] != false || res["code"] != 5003 {
		t.Fatalf("want fail with 5003, got %v", res)
	}
	if atomic.LoadInt32(&f.claimCalls) != 1 {
		t.Fatalf("非 9074 不应重试, got %d", f.claimCalls)
	}
}

// TestManagerCheckinRefreshesExpiredToken 过期 Token 在全员签到时自动刷新后完成签到。
func TestManagerCheckinRefreshesExpiredToken(t *testing.T) {
	var refreshCalls int32
	var checkedIn atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, PATH_EXCHANGE):
			atomic.AddInt32(&refreshCalls, 1)
			exp := (time.Now().Unix() + 7200) * 1000
			_, _ = w.Write([]byte(`{"Result":{"Token":"fresh-tok","RefreshToken":"ref-2","TokenExpireAt":` + str(exp) + `}}`))
		case strings.HasSuffix(r.URL.Path, PATH_CHECKIN_STATE):
			if r.Header.Get("x-ide-token") != "fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"1001","message":"token expired"}`))
				return
			}
			if checkedIn.Load() {
				_, _ = w.Write([]byte(`{"checked_in":true,"credits":100,"code":0,"message":"success"}`))
				return
			}
			_, _ = w.Write([]byte(`{"checked_in":false,"credits":50,"code":0,"message":"success"}`))
		case strings.HasSuffix(r.URL.Path, PATH_CHECKIN_CLAIM):
			if r.Header.Get("x-ide-token") != "fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"1001","message":"token expired"}`))
				return
			}
			checkedIn.Store(true)
			_, _ = w.Write([]byte(`{"code":0,"message":"success"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MUXPOOL2API_TRAE_ACCOUNT_URL", srv.URL)
	t.Setenv("MUXPOOL2API_TRAE_UG_URL", srv.URL)
	t.Setenv("MUXPOOL2API_TRAE_PAY_URL", srv.URL)

	mgr, err := NewManager(nil, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.Pool().Upsert(&Account{
		UID:          "trae-exp",
		Nickname:     "过期测试号",
		AccessToken:  "expired-tok",
		RefreshToken: "ref-1",
		ExpiresAt:    time.Now().Unix() - 60,
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := mgr.Checkin("")
	if err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&refreshCalls) == 0 {
		t.Fatalf("应触发 RefreshToken 续期")
	}
	results, _ := out["results"].([]map[string]any)
	if len(results) != 1 || results[0]["ok"] != true {
		t.Fatalf("want checkin ok after token refresh, got %v", out)
	}
}

// TestManagerCheckinEmptyTargets 无可签到账号时返回 ok=false 与明确提示。
func TestManagerCheckinEmptyTargets(t *testing.T) {
	mgr, err := NewManager(nil, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.Pool().Upsert(&Account{
		UID:         "trae-notask",
		Nickname:    "关闭任务号",
		AccessToken: "tok-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Pool().SetTasksEnabled("trae-notask", false); err != nil {
		t.Fatal(err)
	}

	out, err := mgr.Checkin("")
	if err != nil {
		t.Fatal(err)
	}
	if out["ok"] != false || strings.TrimSpace(str(out["message"])) == "" {
		t.Fatalf("无可签到账号时应返回 ok=false 与提示, got %v", out)
	}
}
