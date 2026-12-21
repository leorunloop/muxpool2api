package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestMediaVideoContentRangeRequests 验证 handleMediaVideoContent 通过流式
// http.ServeContent 输出：带 Range 的请求返回 206、正确的字节段与 Content-Range，
// 不带 Range 的请求仍返回完整文件，HEAD 不输出正文。
func TestMediaVideoContentRangeRequests(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUXPOOL2API_MEDIA_DIR", dir)

	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	videoPath := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(videoPath, payload, 0o600); err != nil {
		t.Fatalf("写入视频产物失败: %v", err)
	}
	state, err := json.Marshal(map[string]any{
		"saved_at": 1,
		"tasks": []map[string]any{{
			"id":         "vid_range",
			"status":     "completed",
			"model":      "kling-video-v3",
			"realm":      "intl",
			"key":        "sk-1",
			"videos":     []string{videoPath},
			"created_at": 1,
		}},
	})
	if err != nil {
		t.Fatalf("序列化媒体任务表失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.json"), state, 0o600); err != nil {
		t.Fatalf("写入媒体任务表失败: %v", err)
	}

	dp := newTestPlane(t, "http://127.0.0.1:1", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{
		"media":    map[string]any{"enabled": true, "realm": "intl"},
		"api_keys": mediaTestKeys(),
	}); err != nil {
		t.Fatalf("写入媒体设置失败: %v", err)
	}
	st := dp.mediaState()
	if st.store.Get("vid_range") == nil {
		t.Fatal("任务表未载入预置的 vid_range 任务")
	}
	contentURL := "/v1/videos/vid_range/content?i=0&t=" + url.QueryEscape(st.store.Sign("vid_range", 0, 600))

	cases := []struct {
		name        string
		rangeHeader string
		wantStatus  int
		wantBody    string
		wantRange   string
		wantLength  string
	}{
		{
			name:       "full",
			wantStatus: http.StatusOK,
			wantBody:   string(payload),
			wantLength: strconv.Itoa(len(payload)),
		},
		{
			name:        "range middle",
			rangeHeader: "bytes=10-19",
			wantStatus:  http.StatusPartialContent,
			wantBody:    string(payload[10:20]),
			wantRange:   "bytes 10-19/36",
			wantLength:  "10",
		},
		{
			name:        "range open ended",
			rangeHeader: "bytes=30-",
			wantStatus:  http.StatusPartialContent,
			wantBody:    string(payload[30:]),
			wantRange:   "bytes 30-35/36",
			wantLength:  "6",
		},
		{
			name:        "range suffix",
			rangeHeader: "bytes=-4",
			wantStatus:  http.StatusPartialContent,
			wantBody:    string(payload[32:]),
			wantRange:   "bytes 32-35/36",
			wantLength:  "4",
		},
		{
			name:        "range unsatisfiable",
			rangeHeader: "bytes=99-100",
			wantStatus:  http.StatusRequestedRangeNotSatisfiable,
			wantRange:   "bytes */36",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, contentURL, nil)
			if tc.rangeHeader != "" {
				req.Header.Set("Range", tc.rangeHeader)
			}
			rec := httptest.NewRecorder()
			if !dp.mediaRoute(rec, req) {
				t.Fatal("媒体路由未接管 content 请求")
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("状态码 = %d，期望 %d；body=%q", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Fatalf("响应字节 = %q，期望 %q", rec.Body.String(), tc.wantBody)
			}
			if got := rec.Header().Get("Content-Range"); got != tc.wantRange {
				t.Fatalf("Content-Range = %q，期望 %q", got, tc.wantRange)
			}
			if tc.wantStatus == http.StatusOK || tc.wantStatus == http.StatusPartialContent {
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "video/mp4") {
					t.Fatalf("Content-Type = %q，期望 video/mp4", ct)
				}
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Fatalf("Cache-Control = %q，期望 no-store", cc)
				}
				if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, ".mp4") {
					t.Fatalf("Content-Disposition = %q", cd)
				}
			}
			if tc.wantLength != "" && rec.Header().Get("Content-Length") != tc.wantLength {
				t.Fatalf("Content-Length = %q，期望 %q", rec.Header().Get("Content-Length"), tc.wantLength)
			}
			if tc.wantStatus == http.StatusPartialContent && rec.Header().Get("Accept-Ranges") != "bytes" {
				t.Fatalf("206 响应应带 Accept-Ranges: bytes，得到 %q", rec.Header().Get("Accept-Ranges"))
			}
		})
	}

	headReq := httptest.NewRequest(http.MethodHead, contentURL, nil)
	headRec := httptest.NewRecorder()
	if !dp.mediaRoute(headRec, headReq) {
		t.Fatal("媒体路由未接管 content HEAD 请求")
	}
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD 状态码 = %d，期望 200", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Fatalf("HEAD 不应输出正文，实际 %d 字节", headRec.Body.Len())
	}
	if got := headRec.Header().Get("Content-Length"); got != strconv.Itoa(len(payload)) {
		t.Fatalf("HEAD Content-Length = %q，期望 %d", got, len(payload))
	}
}
