package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// writeUsageLedger 往 dp 的用量目录写一份小账本。
func writeUsageLedger(t *testing.T, dp *DataPlane, rows ...string) {
	t.Helper()
	if err := os.MkdirAll(dp.usageDir(), 0o700); err != nil {
		t.Fatalf("mkdir usage dir: %v", err)
	}
	body := strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(dp.usageLedgerPath(), []byte(body), 0o600); err != nil {
		t.Fatalf("write usage ledger: %v", err)
	}
}

// usageHandlerCall 走 DataPlane.Route 调一个用量路由。
func usageHandlerCall(t *testing.T, dp *DataPlane, method, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 %s", target)
	}
	return rec
}

// TestUsageStatsHandlers 验证 recent/perf/remaining/balance-summary 四条路由接通。
func TestUsageStatsHandlers(t *testing.T) {
	dp := newTestPlane(t, "", testAccount("u1", "tok1"))
	writeUsageLedger(t, dp,
		`{"at":1797291000,"model":"hy4-preview","stream":true,"outcome":"completed","kind":"chat","elapsed_ms":333,"ttft_ms":100,"gen_ms":233,"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"account":"u1","realm":"intl","key":"k1"}`,
		`{"at":1797291060,"model":"hy4-preview","stream":false,"outcome":"completed","kind":"chat","elapsed_ms":200,"prompt_tokens":8,"completion_tokens":2,"total_tokens":10,"account":"u1","realm":"intl","key":"k1"}`)

	cases := []struct {
		target string
		want   string
	}{
		{"/usage/recent?limit=1", `"total_pages"`},
		{"/usage/perf?sample=10", `"sampled"`},
		{"/usage/remaining", `"rows"`},
		{"/v1/balance-summary", `"accounts_enabled"`},
	}
	for _, c := range cases {
		rec := usageHandlerCall(t, dp, http.MethodGet, c.target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 状态码 = %d: %s", c.target, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), c.want) {
			t.Fatalf("%s 响应缺少 %s: %s", c.target, c.want, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s 不是 JSON: %v", c.target, err)
		}
		if len(payload) == 0 {
			t.Fatalf("%s 返回空对象", c.target)
		}
	}
}

// TestUsageSnapshotETag304 验证 ETag 命中返回 304。
func TestUsageSnapshotETag304(t *testing.T) {
	dp := newTestPlane(t, "", testAccount("u1", "tok1"))
	writeUsageLedger(t, dp,
		`{"at":1797291000,"model":"hy4-preview","stream":false,"outcome":"completed","kind":"chat","prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"account":"u1","realm":"intl","key":"k1"}`)

	first := usageHandlerCall(t, dp, http.MethodGet, "/usage", nil)
	if first.Code != http.StatusOK {
		t.Fatalf("首次 /usage 状态码 = %d", first.Code)
	}
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("/usage 应带 ETag")
	}
	got := usageHandlerCall(t, dp, http.MethodGet, "/usage", map[string]string{"If-None-Match": tag})
	if got.Code != http.StatusNotModified {
		t.Fatalf("ETag 命中应 304，实际 %d", got.Code)
	}
}
