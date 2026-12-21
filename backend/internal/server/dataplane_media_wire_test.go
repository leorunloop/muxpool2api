package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestMediaRouteReachableThroughDataPlaneRoute 验证 mediaRoute 已经接进 DataPlane.Route
// 与 handlesPath：媒体路径在 realm 闸门之前被接管，不会因为 active realm 不是
// WorkBuddy 而回退 Python（media realm 取自 settings.media.realm）。
func TestMediaRouteReachableThroughDataPlaneRoute(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/config" {
			_, _ = w.Write([]byte(mediaTestModelsJSON))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dp := newMediaPlane(t, srv, nil, mediaTestKeys(), testAccount("u1", "tok1"))

	if !dp.handlesPath("/v1/media/models") || !dp.handlesPath("/v1/videos/v1") {
		t.Fatal("handlesPath 应接管媒体路径")
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/media/models", nil)
	req.Header.Set("Authorization", "Bearer sk-1")
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("DataPlane.Route 未接管 /v1/media/models（会回退 Python）")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/media/models 经 Route 应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}

	// /v1/media/tasks 面板会话同样经 Route 可达。
	req = httptest.NewRequest(http.MethodGet, "/v1/media/tasks", nil)
	req.Header.Set(panelTokenHeader, dp.sessions.Create())
	rec = httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatal("DataPlane.Route 未接管 /v1/media/tasks")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/media/tasks 经 Route 应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
}
