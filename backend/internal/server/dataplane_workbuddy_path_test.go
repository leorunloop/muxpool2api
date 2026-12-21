package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestChatHitsWorkbuddyChatPath 验证主通道 chat 打到 base + /v2/chat/completions，
// 而不是上游根路径。国内版根路径会被腾讯网关回 404 {"error_msg":"404 Route Not Found"}。
func TestChatHitsWorkbuddyChatPath(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	// 国内版 base 可被 MUXPOOL2API_CN_CHAT_UPSTREAM 覆盖；这样既走真实解析路径又能指向假上游。
	t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", upstream.URL)

	acc := `{"uid":"u1","nickname":"n","realm":"cn","accessToken":"tok","enabled":true,"product":"workbuddy","refreshToken":""}`
	dp := newTestPlane(t, "", acc)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=cn", strings.NewReader(chatPayload("hy4-preview", true)))
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v2/chat/completions" {
		t.Fatalf("上游路径 = %q, want /v2/chat/completions", gotPath)
	}
}
