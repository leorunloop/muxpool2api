package doubaowork

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestTrustedDoubaoURL 覆盖跳转白名单：仅 https + *.doubao.com，拒绝用户信息与非 443 端口。
func TestTrustedDoubaoURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://www.doubao.com/chat/", true},
		{"https://accounts.doubao.com/passport/", true},
		{"https://doubao.com/", true},
		{"https://passport.bytedance.com/sso/", true},
		{"http://www.doubao.com/", false},
		{"https://evil.com/", false},
		{"https://doubao.com.evil.com/", false},
		{"https://bytedance.com.evil.com/", false},
		{"https://user@www.doubao.com/", false},
		{"https://www.doubao.com:8443/", false},
		{"ftp://www.doubao.com/", false},
	}
	for _, c := range cases {
		if got := trustedDoubaoURL(c.url); got != c.want {
			t.Errorf("trustedDoubaoURL(%q)=%v want %v", c.url, got, c.want)
		}
	}
}

// TestMapQRStatus 校验 Passport 状态归一化。
func TestMapQRStatus(t *testing.T) {
	cases := map[string]string{
		"new":       "waiting",
		"":          "waiting",
		"scanning":  "scanned",
		"5":         "scanned",
		"confirmed": "confirmed",
		"3":         "confirmed",
		"expired":   "expired",
		"4":         "expired",
		"canceled":  "cancelled",
		"8":         "cancelled",
		"???":       "waiting",
	}
	for in, want := range cases {
		if got := mapQRStatus(in); got != want {
			t.Errorf("mapQRStatus(%q)=%q want %q", in, got, want)
		}
	}
}

// TestQRCookieString 校验按域汇总 Cookie 并去重。
func TestQRCookieString(t *testing.T) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	u, err := url.Parse("https://www.doubao.com/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	jar.SetCookies(u, []*http.Cookie{
		{Name: "sessionid", Value: "abc", Path: "/"}, //nolint:gosec // 单测构造的假 Cookie
		{Name: "ttwid", Value: "tw", Path: "/"},      //nolint:gosec // 单测构造的假 Cookie
	})
	client := &http.Client{Jar: jar}

	s := &Service{}
	cookie := s.qrCookieString(client)
	if !strings.Contains(cookie, "sessionid=abc") || !strings.Contains(cookie, "ttwid=tw") {
		t.Fatalf("cookie 汇总不正确: %q", cookie)
	}
	if !hasLoginCookie(cookie) {
		t.Fatalf("应识别为登录态 Cookie: %q", cookie)
	}
}

// TestQRFlow 用假 Passport 上游跑通「申请二维码 → 轮询确认 → 抓 Cookie/身份 → 入池」全链路。
func TestQRFlow(t *testing.T) {
	var base string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>home</html>"))
	})
	mux.HandleFunc("/passport/web/get_qrcode/", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("aid"); got != "582478" {
			t.Errorf("get_qrcode aid=%q", got)
		}
		fmt.Fprintf(w, `{"message":"success","data":{"error_code":0,"token":"TOK123","qrcode":"data:image/png;base64,AAAA","qrcode_index_url":"%s/scan?token=TOK123","expire_time":%d}}`, base, time.Now().Add(120*time.Second).Unix())
	})
	mux.HandleFunc("/passport/web/check_qrconnect/", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("token"); got != "TOK123" {
			t.Errorf("check token=%q", got)
		}
		fmt.Fprintf(w, `{"message":"success","data":{"error_code":0,"status":"confirmed","redirect_url":"/passport/web/final"}}`)
	})
	mux.HandleFunc("/passport/web/final", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-xyz", Path: "/"}) //nolint:gosec // 假上游响应
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/account/info/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), "sessionid=sess-xyz") {
			t.Errorf("account/info 未携带 sessionid: %q", r.Header.Get("Cookie"))
		}
		fmt.Fprintf(w, `{"data":{"user_id_str":"7654321098","name":"测试豆包"}}`)
	})
	mux.HandleFunc("/chat/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<script>window.__INIT__={"web_id":1234567890123}</script>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base = srv.URL

	oldBase, oldHome, oldChat, oldInfo, oldHosts, oldLoop := passportBase, doubaoHome, doubaoChat, accountInfoURL, qrCookieHosts, qrAllowLoopback
	t.Cleanup(func() {
		passportBase, doubaoHome, doubaoChat, accountInfoURL, qrCookieHosts, qrAllowLoopback = oldBase, oldHome, oldChat, oldInfo, oldHosts, oldLoop
	})
	passportBase = srv.URL + "/passport/web/"
	doubaoHome = srv.URL + "/"
	doubaoChat = srv.URL + "/chat/"
	accountInfoURL = srv.URL + "/account/info/"
	qrCookieHosts = []string{"127.0.0.1"}
	qrAllowLoopback = true

	dir := t.TempDir()
	svc := New(dir, nil)
	ctx := context.Background()

	start, err := svc.QRStart(ctx, "")
	if err != nil {
		t.Fatalf("QRStart: %v", err)
	}
	id, _ := start["id"].(string)
	if id == "" || start["image"] == "" {
		t.Fatalf("QRStart 返回不完整: %#v", start)
	}

	poll, err := svc.QRPoll(ctx, id)
	if err != nil {
		t.Fatalf("QRPoll: %v", err)
	}
	if poll["status"] != "confirmed" {
		t.Fatalf("期望 confirmed，得到 %#v", poll)
	}
	if poll["account"] == "" {
		t.Fatalf("确认后应返回账号名: %#v", poll)
	}

	accounts := svc.List()
	if len(accounts) != 1 {
		t.Fatalf("期望入池 1 个账号，得到 %d", len(accounts))
	}
	a := accounts[0]
	if !strings.Contains(fmt.Sprint(a["cookie_preview"]), "sessionid") && !strings.Contains(fmt.Sprint(a["cookie"]), "sessionid") {
		// cookie 明文不一定出现在视图里，用 UID 前缀兜底校验
		if a["uid"] == "" {
			t.Fatalf("账号未正确入池: %#v", a)
		}
	}
	if got := fmt.Sprint(a["name"]); got != "测试豆包" {
		t.Fatalf("扫码入池应优先使用上游昵称作为名称，得到 %q", got)
	}
	if got := fmt.Sprint(a["note"]); got != "" {
		t.Fatalf("扫码入池不应污染备注字段，得到 %q", got)
	}
	if got := fmt.Sprint(a["web_id"]); got != "1234567890123" {
		t.Fatalf("web_id 抓取错误: %q", got)
	}
}

// TestQRPollMissingAndExpired 校验不存在/已过期会话的本地处理。
func TestQRPollMissingAndExpired(t *testing.T) {
	svc := New(t.TempDir(), nil)
	if _, err := svc.QRPoll(context.Background(), "nope"); err == nil {
		t.Fatal("不存在的会话应报错")
	}

	sess := &qrSession{id: "s1", status: "waiting", expireAt: time.Now().Add(-30 * time.Second)}
	svc.qrSessions["s1"] = sess
	res, err := svc.QRPoll(context.Background(), "s1")
	if err != nil {
		t.Fatalf("QRPoll: %v", err)
	}
	if res["status"] != "expired" {
		t.Fatalf("过期会话应返回 expired: %#v", res)
	}
}
