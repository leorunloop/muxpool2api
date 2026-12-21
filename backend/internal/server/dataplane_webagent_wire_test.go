package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestResponsesWebAgentReachableThroughRoute 验证 responsesCore 已接入 responsesWebAgent：
// local_web_tools 打开且请求声明 web_search 时，走网关自己的多轮工具闭环，
// 上游收到的 chat.tools 已换成网关的函数定义。
func TestResponsesWebAgentReachableThroughRoute(t *testing.T) {
	useFakeWebSearch(t)
	var sawWebTool atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "web_search") {
			sawWebTool.Store(true)
		}
		_, _ = w.Write([]byte(`{"id":"cmpl-1","choices":[{"message":{"role":"assistant","content":"final answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"local_web_tools": true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	payload := `{"model":"hy4-preview","input":"what is go","tools":[{"type":"web_search"}],"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("路由未接管 /v1/responses")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !sawWebTool.Load() {
		t.Fatal("responsesCore 未接入 responsesWebAgent：上游 chat.tools 中没有网关 web_search 定义")
	}
}
