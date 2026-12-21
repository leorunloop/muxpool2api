package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// accountingRows 读 usage.jsonl 的所有行。
func accountingRows(t *testing.T, dp *DataPlane) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(dp.usageLedgerPath())
	if err != nil {
		t.Fatalf("读取用量账本失败: %v", err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("解析用量行失败: %v (%s)", err, line)
		}
		rows = append(rows, m)
	}
	return rows
}

// TestChatAccountingStreamCompleted 验证流式 chat 结束时写下一行 completed 记账。
func TestChatAccountingStreamCompleted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"total_tokens\":14,\"prompt_tokens_details\":{\"cached_tokens\":3}}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", true)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("路由未接管")
	}
	rows := accountingRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("应有 1 行记账，实际 %d", len(rows))
	}
	row := rows[0]
	if row["outcome"] != "completed" || row["model"] != "hy4-preview" || row["stream"] != true {
		t.Fatalf("记账行字段不对: %v", row)
	}
	if row["prompt_tokens"].(float64) != 10 || row["completion_tokens"].(float64) != 4 || row["cached_tokens"].(float64) != 3 {
		t.Fatalf("usage 字段不对: %v", row)
	}
	if row["account"] != "u1" || row["realm"] != "intl" {
		t.Fatalf("account/realm 不对: %v", row)
	}
	if _, ok := row["ttft_ms"]; !ok {
		t.Fatalf("缺少 ttft_ms: %v", row)
	}
}

// TestChatAccountingNonStream 验证非流式响应解析 usage 并写 completed 行。
func TestChatAccountingNonStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("路由未接管")
	}
	rows := accountingRows(t, dp)
	if len(rows) != 1 || rows[0]["outcome"] != "completed" || rows[0]["total_tokens"].(float64) != 7 {
		t.Fatalf("记账行不对: %v", rows)
	}
	if _, ok := rows[0]["usage_missing"]; ok {
		t.Fatalf("不应标记 usage_missing: %v", rows[0])
	}
}

// TestChatAccountingUsageMissing 验证上游不返回 usage 时写 usage_missing。
func TestChatAccountingUsageMissing(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("路由未接管")
	}
	rows := accountingRows(t, dp)
	if len(rows) != 1 || rows[0]["usage_missing"] != true {
		t.Fatalf("应标记 usage_missing: %v", rows)
	}
}

// TestChatAccountingFailure 验证上游 403 时写 record_error 行。
func TestChatAccountingFailure(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":11140,"message":"restricted"}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("路由未接管")
	}
	rows := accountingRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("应有 1 行记账，实际 %d", len(rows))
	}
	if rows[0]["error"] != true || rows[0]["status"].(float64) != 403 || rows[0]["outcome"] != "failed" {
		t.Fatalf("失败行不对: %v", rows[0])
	}
	if !strings.Contains(rows[0]["message"].(string), "restricted") {
		t.Fatalf("失败行缺少 message: %v", rows[0])
	}
}
