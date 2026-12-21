package quwork

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// qrTestUpstream 模拟 QuWork 上游与微信扫码服务，按序返回 408 → 404 → 405。
type qrTestUpstream struct {
	server   *httptest.Server
	polls    atomic.Int32
	exchCode atomic.Value // string
	exchHit  atomic.Int32
	keyHit   atomic.Int32
	badExch  atomic.Bool
}

func newQRTestUpstream(t *testing.T) *qrTestUpstream {
	t.Helper()
	up := &qrTestUpstream{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/oauth/wechat/url", func(w http.ResponseWriter, r *http.Request) {
		writeJSONBody(w, map[string]any{
			"success": true,
			"data": map[string]any{ //nolint:gosec // G101: 单测夹具中的假数据
				"url": up.server.URL + "/connect/qrconnect?appid=wx-test&redirect_uri=" +
					"https%3A%2F%2Fllm.example%2Foauth%2Fwechat&response_type=code&scope=snsapi_login&state=state-1",
			},
		})
	})
	mux.HandleFunc("/connect/qrconnect", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><script>var u="https://open.weixin.qq.com/connect/qrcode/uuidABCDEF123456";</script></html>`))
	})
	mux.HandleFunc("/l/qrconnect", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("uuid"); got != "uuidABCDEF123456" {
			t.Errorf("长轮询 uuid 不符: %q", got)
		}
		w.Header().Set("Content-Type", "text/javascript")
		switch up.polls.Add(1) {
		case 1:
			_, _ = w.Write([]byte("window.wx_errcode=408;window.wx_code='';"))
		case 2:
			_, _ = w.Write([]byte("window.wx_errcode=404;window.wx_code='';"))
		default:
			up.exchCode.Store("wx-code-1")
			_, _ = w.Write([]byte("window.wx_errcode=405;window.wx_code='wx-code-1';"))
		}
	})
	mux.HandleFunc("/api/oauth/web-wechat", func(w http.ResponseWriter, r *http.Request) {
		up.exchHit.Add(1)
		if r.URL.Query().Get("state") != "state-1" {
			t.Errorf("交换接口 state 不符: %q", r.URL.Query().Get("state"))
		}
		if up.badExch.Load() {
			writeJSONBody(w, map[string]any{"success": false, "message": "该微信尚未绑定账号"})
			return
		}
		writeJSONBody(w, map[string]any{
			"success": true,
			"data": map[string]any{ //nolint:gosec // G101: 单测夹具中的假数据
				"user":  map[string]any{"id": 9001, "display_name": "扫码测试号"},
				"token": "jwt-token-1", //nolint:gosec // G101: 单测夹具中的假 token
			},
		})
	})
	mux.HandleFunc("/api/token/", func(w http.ResponseWriter, r *http.Request) {
		up.keyHit.Add(1)
		writeJSONBody(w, map[string]any{
			"success": true,
			"data": []any{
				map[string]any{"key": "sk-disabled", "status": 2},
				map[string]any{"key": "sk-enabled", "status": 1},
			},
		})
	})
	up.server = httptest.NewServer(mux)
	t.Cleanup(up.server.Close)

	prevHosts, prevPoll, prevQrBase, prevLoop := qrAPIHostOverride, wxLongPollBase, wxQrcodeBase, qrAllowLoopback
	qrAPIHostOverride = []string{up.server.URL}
	wxLongPollBase = up.server.URL + "/l/qrconnect"
	wxQrcodeBase = up.server.URL + "/connect/qrcode/"
	qrAllowLoopback = true
	t.Setenv("MUXPOOL2API_QUWORK_ACCOUNT_HOST", up.server.URL)
	t.Cleanup(func() {
		qrAPIHostOverride = prevHosts
		wxLongPollBase = prevPoll
		wxQrcodeBase = prevQrBase
		qrAllowLoopback = prevLoop
	})
	return up
}

func writeJSONBody(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newQRService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	svc := New(dir, nil)
	t.Cleanup(func() {
		svc.qrMu.Lock()
		svc.qrSessions = nil
		svc.qrMu.Unlock()
	})
	return svc
}

// TestQRStartReturnsImageAndState 验证申请二维码返回可渲染图片、state 与有效会话。
func TestQRStartReturnsImageAndState(t *testing.T) {
	up := newQRTestUpstream(t)
	svc := newQRService(t)

	out, err := svc.QRStart(context.Background(), "")
	if err != nil {
		t.Fatalf("QRStart 失败: %v", err)
	}
	if out["id"] != "uuidABCDEF123456" {
		t.Fatalf("会话 id 应为微信 uuid，实际 %v", out["id"])
	}
	if got, _ := out["image"].(string); !strings.HasSuffix(got, "/connect/qrcode/uuidABCDEF123456") {
		t.Fatalf("二维码图片地址不符: %q", got)
	}
	if !strings.Contains(derefString(out["qrcode_url"]), "state=state-1") {
		t.Fatalf("应回带 qrconnect 链接: %v", out["qrcode_url"])
	}
	if out["status"] != "waiting" {
		t.Fatalf("初始状态应为 waiting，实际 %v", out["status"])
	}

	// 复用：再次申请应命中缓存而不是重新申请上游。
	again, err := svc.QRStart(context.Background(), "")
	if err != nil {
		t.Fatalf("二次 QRStart 失败: %v", err)
	}
	if again["id"] != out["id"] {
		t.Fatalf("有效期内应复用同一会话，实际 %v vs %v", again["id"], out["id"])
	}
	if up.exchHit.Load() != 0 {
		t.Fatalf("未扫码时不应触发登录态交换")
	}
}

// TestQRPollWaitingScannedConfirmed 验证 408 → 404 → 405 全链路与入池结果。
func TestQRPollWaitingScannedConfirmed(t *testing.T) {
	up := newQRTestUpstream(t)
	svc := newQRService(t)

	start, err := svc.QRStart(context.Background(), "")
	if err != nil {
		t.Fatalf("QRStart 失败: %v", err)
	}
	id := derefString(start["id"])

	steps := []string{"waiting", "scanned", "confirmed"}
	for i, want := range steps {
		out, perr := svc.QRPoll(context.Background(), id)
		if perr != nil {
			t.Fatalf("第 %d 次 QRPoll 失败: %v", i+1, perr)
		}
		if out["status"] != want {
			t.Fatalf("第 %d 次轮询状态应为 %s，实际 %v（%v）", i+1, want, out["status"], out["message"])
		}
		if want == "confirmed" {
			if out["ok"] != true {
				t.Fatalf("确认后 ok 应为 true: %v", out)
			}
			acct, _ := out["account"].(map[string]any)
			if acct == nil {
				t.Fatalf("确认后应回带入池账号: %v", out)
			}
			if acct["api_key_masked"] == "" || acct["api_key_masked"] == nil {
				t.Fatalf("应回带 API Key 掩码，实际 %v", acct["api_key_masked"])
			}
			if acct["has_access_token"] != true {
				t.Fatalf("应保存登录态 token，实际 %v", acct["has_access_token"])
			}
			if acct["nickname"] != "扫码测试号" {
				t.Fatalf("昵称应来自扫码用户，实际 %v", acct["nickname"])
			}
			if acct["source"] != "qrcode" {
				t.Fatalf("来源应为 qrcode，实际 %v", acct["source"])
			}
		}
	}
	if up.exchHit.Load() != 1 {
		t.Fatalf("应仅交换一次登录态，实际 %d", up.exchHit.Load())
	}
	if up.keyHit.Load() == 0 {
		t.Fatalf("应读取一次 API Key 列表")
	}
	svc.mu.Lock()
	stored := make([]*Account, 0, len(svc.byUID))
	for _, a := range svc.byUID {
		stored = append(stored, a)
	}
	svc.mu.Unlock()
	if len(stored) != 1 {
		t.Fatalf("账号池应有 1 个账号，实际 %d", len(stored))
	}
	if stored[0].APIKey != "sk-enabled" {
		t.Fatalf("应选用启用状态的 API Key，实际 %q", stored[0].APIKey)
	}
	if stored[0].Source != "qrcode" || stored[0].AccessToken != "jwt-token-1" {
		t.Fatalf("账号来源/登录态不符: %q / %q", stored[0].Source, stored[0].AccessToken)
	}
}

// TestQRPollExchangeFailureMarksFailed 验证上游拒绝绑定时状态置 failed 且不入池。
func TestQRPollExchangeFailureMarksFailed(t *testing.T) {
	up := newQRTestUpstream(t)
	up.badExch.Store(true)
	svc := newQRService(t)

	start, err := svc.QRStart(context.Background(), "")
	if err != nil {
		t.Fatalf("QRStart 失败: %v", err)
	}
	id := derefString(start["id"])
	var last map[string]any
	for i := 0; i < 3; i++ {
		last, err = svc.QRPoll(context.Background(), id)
		if err != nil {
			t.Fatalf("QRPoll 失败: %v", err)
		}
	}
	if last["status"] != "failed" {
		t.Fatalf("交换失败应标记 failed，实际 %v", last["status"])
	}
	if len(svc.List()) != 0 {
		t.Fatalf("失败时不应入池")
	}
}

// TestQRPollExpiredAndCancel 验证过期与取消两条分支。
func TestQRPollExpiredAndCancel(t *testing.T) {
	_ = newQRTestUpstream(t)
	svc := newQRService(t)

	out, err := svc.QRPoll(context.Background(), "not-exist")
	if err != nil {
		t.Fatalf("未知会话不应报错: %v", err)
	}
	if out["status"] != "expired" {
		t.Fatalf("未知会话应返回 expired，实际 %v", out["status"])
	}

	// 过期分支：把会话有效期改到过去。
	start, err := svc.QRStart(context.Background(), "")
	if err != nil {
		t.Fatalf("QRStart 失败: %v", err)
	}
	id := derefString(start["id"])
	svc.qrMu.Lock()
	svc.qrSessions[id].expireAt = svc.qrSessions[id].expireAt.Add(-qrSessionTTL - time.Second)
	svc.qrMu.Unlock()
	out, err = svc.QRPoll(context.Background(), id)
	if err != nil {
		t.Fatalf("过期轮询失败: %v", err)
	}
	if out["status"] != "expired" {
		t.Fatalf("超时应返回 expired，实际 %v", out["status"])
	}

	// 取消分支：会话应被移除。
	start2, err := svc.QRStart(context.Background(), "")
	if err != nil {
		t.Fatalf("QRStart 失败: %v", err)
	}
	id2 := derefString(start2["id"])
	if res := svc.QRCancel(id2); res["status"] != "cancelled" {
		t.Fatalf("取消应返回 cancelled: %v", res)
	}
	svc.qrMu.Lock()
	_, still := svc.qrSessions[id2]
	svc.qrMu.Unlock()
	if still {
		t.Fatalf("取消后会话应被清除")
	}
}

// TestQrPickAPIKey 覆盖列表/对象/顶层多种响应形态。
func TestQrPickAPIKey(t *testing.T) {
	cases := []struct {
		name string
		data map[string]any
		want string
	}{
		{"数组形式", map[string]any{"data": []any{map[string]any{"key": "sk-a", "status": 1}}}, "sk-a"},
		{"items 形式", map[string]any{"data": map[string]any{"items": []any{map[string]any{"key": "sk-b"}}}}, "sk-b"},
		{"顶层 key", map[string]any{"key": "sk-c"}, "sk-c"},
		{"全部停用取兜底", map[string]any{"data": []any{map[string]any{"key": "sk-d", "status": 2}}}, "sk-d"},
		{"空列表", map[string]any{"data": []any{}}, ""},
	}
	for _, c := range cases {
		if got := qrPickAPIKey(c.data, nil); got != c.want {
			t.Fatalf("%s: 期望 %q 实际 %q", c.name, c.want, got)
		}
	}
	if got := qrPickAPIKey(nil, errors.New("x")); got != "" {
		t.Fatalf("带错误时应返回空，实际 %q", got)
	}
}

func derefString(v any) string {
	s, _ := v.(string)
	return s
}
