package media

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

func TestClientImageVideoRoundTrip(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var lastAuth, lastRequestedWith, lastAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		lastAuth = r.Header.Get("Authorization")
		lastRequestedWith = r.Header.Get("X-Requested-With")
		lastAccept = r.Header.Get("Accept")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v3/config":
			_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"id":"hunyuan-image-alpha","tags":["text-to-image"]}]}}`))
		case "/v2/images/generations", "/v2/images/edits":
			_, _ = w.Write([]byte(`{"code":0,"data":{"data":[{"url":"` + "http://" + r.Host + `/files/x.png"}],"usage":{"credit":5.71},"created":123}}`)) //nolint:gosec // 测试桩
		case "/v2/videos/generations":
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"up-9"}}`))
		case "/v2/videos/tasks":
			if body["task_id"] != "up-9" {
				t.Errorf("轮询应带 task_id=up-9，得到 %v", body["task_id"])
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"status":"completed","data":[{"url":"` + "http://" + r.Host + `/files/v.mp4"}],"usage":{"credit":57.14}}}`)) //nolint:gosec // 测试桩
		case "/files/x.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		case "/files/v.mp4":
			_, _ = w.Write([]byte("MP4DATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(netx.NewRegistry(), "desktop", nil)
	client.BaseURL = srv.URL
	acc := &core.Account{UID: "u1", Realm: "intl", AccessToken: "tok-1", Enabled: true, Product: "workbuddy"}
	ctx := context.Background()

	cfgPayload, err := client.FetchConfig(ctx, acc)
	if err != nil {
		t.Fatalf("FetchConfig 失败: %v", err)
	}
	if models := MediaModels(cfgPayload); len(models) != 1 || models[0].ID != "hunyuan-image-alpha" {
		t.Fatalf("目录解析不符: %+v", models)
	}

	body, _ := BuildImageBody("hunyuan-image-alpha", "cat", "1024x1024", 1)
	outcome, err := client.GenerateImage(ctx, acc, body)
	if err != nil {
		t.Fatalf("GenerateImage 失败: %v", err)
	}
	if outcome.URL == nil || !strings.HasSuffix(*outcome.URL, "/files/x.png") || outcome.Credit == nil || *outcome.Credit != 5.71 {
		t.Fatalf("生图结果不符: %+v", outcome)
	}
	mu.Lock()
	if lastAuth != "Bearer tok-1" || lastRequestedWith != "XMLHttpRequest" || !strings.Contains(lastAccept, "application/json") {
		t.Fatalf("媒体出站头不符: auth=%q xrw=%q accept=%q", lastAuth, lastRequestedWith, lastAccept)
	}
	mu.Unlock()

	if _, err := client.EditImage(ctx, acc, map[string]any{"model": "m", "prompt": "p", "image": []any{"data:image/png;base64,xx"}}); err != nil {
		t.Fatalf("EditImage 失败: %v", err)
	}

	up, err := client.SubmitVideo(ctx, acc, map[string]any{"prompt": "p", "model": "kling"})
	if err != nil || up != "up-9" {
		t.Fatalf("SubmitVideo 不符: %q %v", up, err)
	}
	taskOutcome, err := client.PollVideoTask(ctx, acc, "up-9")
	if err != nil || taskOutcome.Status != "completed" || len(taskOutcome.Videos) != 1 || taskOutcome.Credit == nil || *taskOutcome.Credit != 57.14 {
		t.Fatalf("PollVideoTask 不符: %+v %v", taskOutcome, err)
	}

	raw, err := client.FetchBytes(ctx, acc, srv.URL+"/files/x.png")
	if err != nil || string(raw) != "PNGDATA" {
		t.Fatalf("FetchBytes 不符: %q %v", raw, err)
	}
	path, err := client.DownloadVideo(ctx, acc, srv.URL+"/files/v.mp4", t.TempDir(), 0)
	if err != nil {
		t.Fatalf("DownloadVideo 失败: %v", err)
	}
	downloaded, rerr := os.ReadFile(path) //nolint:gosec // 测试临时目录
	if rerr != nil || string(downloaded) != "MP4DATA" {
		t.Fatalf("下载产物内容不符: %q %v", downloaded, rerr)
	}

	mu.Lock()
	joined := strings.Join(paths, " ")
	mu.Unlock()
	for _, want := range []string{"/v3/config", "/v2/images/generations", "/v2/images/edits", "/v2/videos/generations", "/v2/videos/tasks"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("应调用 %s，实际调用序列: %s", want, joined)
		}
	}
}

func TestClientErrorClassification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":123,"msg":"bad param"}`))
	}))
	defer srv.Close()
	client := NewClient(netx.NewRegistry(), "desktop", nil)
	client.BaseURL = srv.URL
	acc := &core.Account{UID: "u1", Realm: "cn", AccessToken: "tok", Enabled: true}
	ctx := context.Background()

	if _, err := client.GenerateImage(ctx, acc, map[string]any{"prompt": "x"}); err == nil || err.Code != CodeUpstream {
		t.Fatalf("生图 400 应归为 UPSTREAM: %v", err)
	}
	if _, err := client.SubmitVideo(ctx, acc, map[string]any{"prompt": "x"}); err == nil || err.Code != CodeRejected {
		t.Fatalf("提交阶段 400 应归为 REJECTED: %v", err)
	}
}

func TestResolveInputImageDataURL(t *testing.T) {
	client := NewClient(netx.NewRegistry(), "desktop", nil)
	dataURL := "data:image/png;base64,iVBORw0KGgo="
	got, err := client.ResolveInputImage(context.Background(), dataURL)
	if err != nil || got != dataURL {
		t.Fatalf("data URL 应原样通过: %q %v", got, err)
	}
	if _, err := client.ResolveInputImage(context.Background(), "/etc/passwd"); err == nil || err.Code != CodeInvalidArgs {
		t.Fatalf("本地路径应被拒绝: %v", err)
	}
}
