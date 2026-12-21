package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestCodeArtsAdminMutatingRoutesRequirePost 验证 /codearts 下的变更路由不接受
// GET/PUT/DELETE：方法不符按未知路由返回 404，且不产生任何上游调用或账号变更。
func TestCodeArtsAdminMutatingRoutesRequirePost(t *testing.T) {
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	dp, svc := newCodeArtsTestPlane(t, upstream.URL)

	routes := []struct {
		path string
		body string
	}{
		{"/codearts/test", ""},
		{"/codearts/keepalive", ""},
		{"/codearts/models/refresh", ""},
		{"/codearts/credits/refresh", ""},
		{"/codearts/accounts/oauth/start", ""},
		{"/codearts/accounts/oauth/poll", `{"session_id":"sid-1"}`},
		{"/codearts/accounts/oauth/callback", `{"session_id":"sid-1","callback_url":"https://example.test/cb"}`},
		{"/codearts/accounts/checkin", `{"uid":"ca-u1"}`},
		{"/codearts/accounts/proxy", `{"uid":"ca-u1","slot_id":"slot-1"}`},
		{"/codearts/accounts/note", `{"uid":"ca-u1","note":"get-must-not-write"}`},
		{"/codearts/accounts/tasks", `{"uid":"ca-u1","enabled":false}`},
		{"/codearts/accounts/test", `{"uid":"ca-u1"}`},
		{"/codearts/accounts/enable", `{"uid":"ca-u1"}`},
		{"/codearts/accounts/disable", `{"uid":"ca-u1"}`},
		{"/codearts/accounts/delete", `{"uid":"ca-u1"}`},
		{"/codearts/accounts/clear-cooldown", `{"uid":"ca-u1"}`},
	}
	for _, route := range routes {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(method, route.path, strings.NewReader(route.body))
			rec := httptest.NewRecorder()
			if !dp.codeartsAdminRoute(rec, req) {
				t.Fatalf("%s %s 应由 codeartsAdminRoute 接管", method, route.path)
			}
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s 应返回 404，实际 %d, body=%s", method, route.path, rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Fatalf("%s %s 404 应返回 JSON，Content-Type=%q", method, route.path, ct)
			}
		}
	}

	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("被拒绝的变更请求不应触达上游，实际 %d 次", got)
	}
	accounts := svc.Accounts()
	if len(accounts) != 1 || accounts[0].UID != "ca-u1" {
		t.Fatalf("账号不应被删除：%+v", accounts)
	}
	if accounts[0].Disabled {
		t.Fatal("账号不应被禁用")
	}
	if accounts[0].ProxySlot != "" {
		t.Fatalf("账号 proxy 槽位不应被改写，实际 %q", accounts[0].ProxySlot)
	}
}

// TestCodeArtsNonStreamProtocolsRecordUsage 验证 CodeArts 的 Responses（含 compact）
// 与 Messages 非流式路径都会把聚合响应交给观察器，usage.jsonl 不再产出 usage_missing。
func TestCodeArtsNonStreamProtocolsRecordUsage(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()

	cases := []struct {
		name string
		path string
		body string
	}{
		{
			name: "responses",
			path: "/v1/responses",
			body: `{"model":"GLM-5.2","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
		},
		{
			name: "responses_compact",
			path: "/v1/responses/compact",
			body: `{"model":"GLM-5.2","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
		},
		{
			name: "messages",
			path: "/v1/messages",
			body: `{"model":"GLM-5.2","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dp, _ := newCodeArtsTestPlane(t, upstream.URL)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			if !dp.codeartsDataPlane(rec, req, nil) {
				t.Fatalf("%s 应由 codeartsDataPlane 接管", tc.path)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("响应不是 JSON: %v, body=%s", err, rec.Body.String())
			}

			rows := accountingRows(t, dp)
			if len(rows) != 1 {
				t.Fatalf("应有 1 行 usage 记账，实际 %d", len(rows))
			}
			row := rows[0]
			if missing, ok := row["usage_missing"]; ok {
				t.Fatalf("usage 行不应带 usage_missing，实际 %v（整行 %v）", missing, row)
			}
			if row["realm"] != "codearts" || row["account"] != "ca-u1" || row["outcome"] != "completed" {
				t.Fatalf("记账行 = %v", row)
			}
			if row["stream"] != false {
				t.Fatalf("stream = %v", row["stream"])
			}
			if row["prompt_tokens"].(float64) != 7 || row["completion_tokens"].(float64) != 3 || row["total_tokens"].(float64) != 10 {
				t.Fatalf("记账 token = %v / %v / %v", row["prompt_tokens"], row["completion_tokens"], row["total_tokens"])
			}
		})
	}
}

// TestCodeArtsCloseReleasesService 验证 Close 会删除 codeartsSvcs 中该 DataPlane 的条目。
func TestCodeArtsCloseReleasesService(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()
	dp, svc := newCodeArtsTestPlane(t, upstream.URL)

	codeartsSvcMu.Lock()
	got := codeartsSvcs[dp]
	codeartsSvcMu.Unlock()
	if got != svc {
		t.Fatalf("Close 前 codeartsSvcs 应持有该 Service，实际 %p", got)
	}

	dp.Close()

	codeartsSvcMu.Lock()
	_, still := codeartsSvcs[dp]
	codeartsSvcMu.Unlock()
	if still {
		t.Fatal("Close 后 codeartsSvcs 仍持有该 DataPlane 的 Service")
	}
}
