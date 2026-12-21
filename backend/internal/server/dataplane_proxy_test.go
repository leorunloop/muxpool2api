package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

func proxyRequest(t *testing.T, dp *DataPlane, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 %s %s（状态 %d）", method, path, rec.Code)
	}
	return rec
}

func decodeObjectBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v body=%s", err, rec.Body.String())
	}
	return decoded
}

func assertErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, message, errType string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("状态码 = %d, want %d, body=%s", rec.Code, status, rec.Body.String())
	}
	decoded := decodeObjectBody(t, rec)
	detail, ok := decoded["error"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 error 对象: %s", rec.Body.String())
	}
	if detail["message"] != message || detail["type"] != errType {
		t.Fatalf("错误响应 = %v, want message=%q type=%q", detail, message, errType)
	}
	if detail["code"] != float64(status) {
		t.Fatalf("error.code = %v, want %d", detail["code"], status)
	}
}

func withProxyHooks(
	t *testing.T,
	probe func(string, time.Duration) netx.Result,
	discover func(string, []int) []netx.Candidate,
) {
	t.Helper()
	oldProbe := proxyProbeIntel
	oldDiscover := proxyDiscover
	if probe != nil {
		proxyProbeIntel = probe
	}
	if discover != nil {
		proxyDiscover = discover
	}
	t.Cleanup(func() {
		proxyProbeIntel = oldProbe
		proxyDiscover = oldDiscover
	})
}

func proxyAccountJSON(uid, slot string) string {
	return fmt.Sprintf(
		`{"uid":%q,"nickname":%q,"realm":"intl","accessToken":"tok","enabled":true,"product":"workbuddy","refreshToken":"","proxySlot":%q,"proxy":"http://old:1"}`,
		uid, "nick-"+uid, slot,
	)
}

func TestProxyRoutesRequirePanelAuth(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/proxy/slots", ""},
		{http.MethodPost, "/proxy/slots/save", `{"slots":[]}`},
		{http.MethodPost, "/proxy/slots/test", `{"id":"slot-1"}`},
		{http.MethodPost, "/proxy/discover", `{}`},
	}
	for _, tc := range cases {
		rec := proxyRequest(t, dp, tc.method, tc.path, "", tc.body)
		assertErrorResponse(t, rec, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		recWrong := proxyRequest(t, dp, tc.method, tc.path, "wrong-token", tc.body)
		assertErrorResponse(t, recWrong, http.StatusUnauthorized, "panel password required", "invalid_request_error")
	}
}

func TestProxySlotsEmptyView(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	rec := proxyRequest(t, dp, http.MethodGet, "/proxy/slots", dp.sessions.Create(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	decoded := decodeObjectBody(t, rec)
	slots, ok := decoded["slots"].([]any)
	if !ok || len(slots) != 0 {
		t.Fatalf("空视图应为 slots:[]: %s", rec.Body.String())
	}
}

func TestProxySlotsSaveRejectsNonList(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	token := dp.sessions.Create()
	for _, body := range []string{
		`{"slots":"not-a-list"}`,
		`{"slots":{"0":{"url":"http://127.0.0.1:1"}}}`,
		`{"slots":null}`,
		`{}`,
	} {
		rec := proxyRequest(t, dp, http.MethodPost, "/proxy/slots/save", token, body)
		assertErrorResponse(t, rec, http.StatusBadRequest, "slots must be a list", "invalid_request_error")
	}
	if slots := core.ProxySlots(dp.pool.Dir()); len(slots) != 0 {
		t.Fatalf("非法 save 不应写入槽: %+v", slots)
	}
}

func TestProxySlotsSaveAppliesBindingsAndLogsUnbound(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1",
		proxyAccountJSON("u1", "slot-1"),
		proxyAccountJSON("u2", "slot-removed"),
	)
	var logs bytes.Buffer
	dp.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	token := dp.sessions.Create()
	slotURL := "http://" + "alice" + ":" + "s3cret" + "@127.0.0.1:9200"
	body := fmt.Sprintf(`{"slots":[
		{"url":%q,"name":"Edge","country_code":"jp","ip_type":"residential","zone":"ap-east"},
		{"url":"http://127.0.0.1:9201"}
	]}`, slotURL)
	rec := proxyRequest(t, dp, http.MethodPost, "/proxy/slots/save", token, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	decoded := decodeObjectBody(t, rec)
	slots, _ := decoded["slots"].([]any)
	if len(slots) != 2 {
		t.Fatalf("返回槽数量错误: %s", rec.Body.String())
	}
	first := slots[0].(map[string]any)
	if first["id"] != "slot-1" || first["name"] != "Edge" || first["label"] != "Edge" ||
		first["bound"] != float64(1) || first["country_code"] != "JP" || first["ip_type"] != "residential" ||
		first["zone"] != "ap-east" {
		t.Fatalf("保存后的视图字段错误: %v", first)
	}
	second := slots[1].(map[string]any)
	if second["id"] != "slot-2" || second["bound"] != float64(0) || second["label"] != "slot-2" {
		t.Fatalf("第二个槽视图错误: %v", second)
	}

	if got := dp.pool.Get("u1").Proxy; got != slotURL {
		t.Fatalf("u1 未应用槽 URL: %q", got)
	}
	if got := dp.pool.Get("u1").ProxySlot; got != "slot-1" {
		t.Fatalf("u1 绑定不应改变: %q", got)
	}
	u2 := dp.pool.Get("u2")
	if u2.ProxySlot != "" || u2.Proxy != "" {
		t.Fatalf("u2 应被解绑: proxySlot=%q proxy=%q", u2.ProxySlot, u2.Proxy)
	}
	if !strings.Contains(logs.String(), "unbound 1 account(s)") {
		t.Fatalf("日志缺少 unbound 计数: %s", logs.String())
	}
	for _, secret := range []string{"s3cret", "alice"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("日志泄漏代理凭据 %q: %s", secret, logs.String())
		}
	}

	reloaded := core.NewPool(dp.pool.Dir())
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重载账号池失败: %v", err)
	}
	if reloaded.Get("u1").Proxy != slotURL || reloaded.Get("u2").ProxySlot != "" || reloaded.Get("u2").Proxy != "" {
		t.Fatalf("绑定结果未落盘: u1=%+v u2=%+v", reloaded.Get("u1"), reloaded.Get("u2"))
	}
	persisted := core.ProxySlots(dp.pool.Dir())
	if len(persisted) != 2 || persisted[0].URL != slotURL || len(persisted[0].Extra) != 1 {
		t.Fatalf("槽未正确持久化: %+v", persisted)
	}
}

func TestProxySlotTestUnknownID(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	token := dp.sessions.Create()
	for _, body := range []string{`{"id":"slot-404"}`, `{}`, `{"id":"   "}`} {
		rec := proxyRequest(t, dp, http.MethodPost, "/proxy/slots/test", token, body)
		assertErrorResponse(t, rec, http.StatusNotFound, "no such proxy slot", "server_error")
	}
}

func TestProxySlotTestSuccessUpdatesProbeFields(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	token := dp.sessions.Create()
	saved, err := core.SetProxySlots(dp.pool.Dir(), []core.ProxySlot{{
		URL:         "http://127.0.0.1:9300",
		Name:        "Edge",
		Enabled:     true,
		Country:     "Old",
		CountryCode: "ZZ",
		ISP:         "Old ISP",
	}})
	if err != nil || len(saved) != 1 || saved[0].ID != "slot-1" {
		t.Fatalf("预置槽失败: %+v %v", saved, err)
	}
	dp.now = func() time.Time { return time.Unix(1700000000, 0) }
	var gotURL string
	var gotTimeout time.Duration
	withProxyHooks(t, func(proxyURL string, timeout time.Duration) netx.Result {
		gotURL = proxyURL
		gotTimeout = timeout
		return netx.Result{
			OK: true, ExitIP: "203.0.113.9", LatencyMS: 25, IntelOK: true,
			Country: "Japan", CountryCode: "jp", IPType: "residential", ISP: "Example ISP", ASN: "AS64500",
		}
	}, nil)

	rec := proxyRequest(t, dp, http.MethodPost, "/proxy/slots/test", token, `{"id":" slot-1 "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotURL != "http://127.0.0.1:9300" || gotTimeout != netx.DefaultProbeTimeout {
		t.Fatalf("探测调用参数错误: url=%q timeout=%v", gotURL, gotTimeout)
	}
	decoded := decodeObjectBody(t, rec)
	for key, want := range map[string]any{
		"ok": true, "exit_ip": "203.0.113.9", "latency_ms": float64(25), "error": "",
		"intel_ok": true, "country": "Japan", "country_code": "jp", "ip_type": "residential",
		"isp": "Example ISP", "asn": "AS64500", "id": "slot-1", "name": "Edge",
	} {
		if decoded[key] != want {
			t.Fatalf("响应字段 %s = %v, want %v；body=%s", key, decoded[key], want, rec.Body.String())
		}
	}
	slot, _ := decoded["slot"].(map[string]any)
	if slot == nil || slot["id"] != "slot-1" || slot["ip"] != "203.0.113.9" ||
		slot["probed_at"] != float64(1700000000) || slot["country_code"] != "JP" ||
		slot["asn"] != "AS64500" || slot["name"] != "Edge" {
		t.Fatalf("响应 slot 字段错误: %v", decoded["slot"])
	}

	// intel 失败：更新出口 IP/probed_at，但保留已有地理字段。
	dp.now = func() time.Time { return time.Unix(1700000001, 0) }
	withProxyHooks(t, func(string, time.Duration) netx.Result {
		return netx.Result{OK: true, ExitIP: "203.0.113.10", LatencyMS: 9, IntelOK: false}
	}, nil)
	rec = proxyRequest(t, dp, http.MethodPost, "/proxy/slots/test", token, `{"id":"slot-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("第二次状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	decoded = decodeObjectBody(t, rec)
	slot, _ = decoded["slot"].(map[string]any)
	if decoded["ok"] != true || decoded["intel_ok"] != false || slot == nil ||
		slot["ip"] != "203.0.113.10" || slot["probed_at"] != float64(1700000001) {
		t.Fatalf("intel 失败后字段错误: %s", rec.Body.String())
	}
	if slot["country"] != "Japan" || slot["country_code"] != "JP" ||
		slot["isp"] != "Example ISP" || slot["asn"] != "AS64500" {
		t.Fatalf("intel 失败不应清空旧地理字段: %v", slot)
	}

	// 探测失败：200、slot=null、无 name 键，槽保持上一次成功结果。
	withProxyHooks(t, func(string, time.Duration) netx.Result {
		return netx.Result{OK: false, LatencyMS: 8, Error: "proxy unreachable"}
	}, nil)
	rec = proxyRequest(t, dp, http.MethodPost, "/proxy/slots/test", token, `{"id":"slot-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("失败探测状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	decoded = decodeObjectBody(t, rec)
	if decoded["ok"] != false || decoded["error"] != "proxy unreachable" || decoded["latency_ms"] != float64(8) {
		t.Fatalf("失败探测响应错误: %s", rec.Body.String())
	}
	if slotValue, exists := decoded["slot"]; !exists || slotValue != nil {
		t.Fatalf("失败探测 slot 应为 null: %s", rec.Body.String())
	}
	if _, exists := decoded["name"]; exists {
		t.Fatalf("失败探测不应有 name 键: %s", rec.Body.String())
	}
	persisted := core.FindProxySlot(dp.pool.Dir(), "slot-1")
	if persisted == nil || persisted.IP != "203.0.113.10" || persisted.Name != "Edge" {
		t.Fatalf("失败探测不应改写槽: %+v", persisted)
	}
}

func TestProxyDiscoverCandidateShape(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	token := dp.sessions.Create()
	var gotHost string
	var gotPorts []int
	withProxyHooks(t, nil, func(host string, ports []int) []netx.Candidate {
		gotHost = host
		gotPorts = ports
		return []netx.Candidate{
			{
				Result: netx.Result{OK: true, ExitIP: "203.0.113.7", LatencyMS: 15, IntelOK: true,
					Country: "Japan", CountryCode: "JP", IPType: "datacenter", ISP: "Example", ASN: "AS1"},
				URL: "http://127.0.0.1:17901", Reachable: true,
			},
			{
				Result: netx.Result{OK: false, Error: "dial tcp 127.0.0.1:17902: connect: connection refused"},
				URL:    "http://127.0.0.1:17902", Reachable: false,
			},
		}
	})
	rec := proxyRequest(t, dp, http.MethodPost, "/proxy/discover", token, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotHost != "" || gotPorts != nil {
		t.Fatalf("discover 应使用默认宿主与端口: host=%q ports=%v", gotHost, gotPorts)
	}
	decoded := decodeObjectBody(t, rec)
	candidates, _ := decoded["candidates"].([]any)
	if len(candidates) != 2 {
		t.Fatalf("candidates 数量错误: %s", rec.Body.String())
	}
	first := candidates[0].(map[string]any)
	if first["url"] != "http://127.0.0.1:17901" || first["reachable"] != true || first["ok"] != true ||
		first["exit_ip"] != "203.0.113.7" || first["latency_ms"] != float64(15) || first["country"] != "Japan" {
		t.Fatalf("可达候选字段错误: %v", first)
	}
	second := candidates[1].(map[string]any)
	if second["reachable"] != false || second["ok"] != false || !strings.Contains(second["error"].(string), "connection refused") {
		t.Fatalf("不可达候选字段错误: %v", second)
	}
}

func TestProxyDiscoverNilResultsInEmptyArray(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1")
	token := dp.sessions.Create()
	withProxyHooks(t, nil, func(string, []int) []netx.Candidate { return nil })
	rec := proxyRequest(t, dp, http.MethodPost, "/proxy/discover", token, ``)
	if rec.Code != http.StatusOK {
		t.Fatalf("空 body 应可解码: %d %s", rec.Code, rec.Body.String())
	}
	decoded := decodeObjectBody(t, rec)
	candidates, ok := decoded["candidates"].([]any)
	if !ok || len(candidates) != 0 {
		t.Fatalf("nil 候选应输出空数组: %s", rec.Body.String())
	}
}
