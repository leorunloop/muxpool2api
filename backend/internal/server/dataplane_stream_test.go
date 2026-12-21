package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStreamNoGoroutineLeak 验证 100 路并发 SSE 转发结束后无 goroutine 泄漏。
func TestStreamNoGoroutineLeak(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 5; i++ {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c%d\"}}]}\n\n", i)
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"), testAccount("u2", "tok2"))
	// 预热一次，排除一次性初始化开销。
	warm := httptest.NewRecorder()
	dp.Route(warm, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", true))))
	upstream.CloseClientConnections()
	time.Sleep(200 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", true)))
			dp.Route(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("状态码 = %d", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), "[DONE]") {
				t.Errorf("流未收尾")
			}
		}()
	}
	wg.Wait()
	dp.Close()
	upstream.CloseClientConnections()

	// 给 net/http 关闭连接留一点时间窗口。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline+10 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("goroutine 泄漏：baseline=%d, now=%d", baseline, runtime.NumGoroutine())
}
