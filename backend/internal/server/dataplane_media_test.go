package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const mediaTestModelsJSON = `{"code":0,"data":{"models":[
 {"id":"hunyuan-image-alpha","name":"混元生图","tags":["text-to-image"]},
 {"id":"hunyuan-image-alpha-edit","name":"混元改图","tags":["image-to-image"]},
 {"id":"kling-video-v3","name":"Kling","tags":["text-to-video","image-to-video"],
  "videoGeneration":{"resolutions":["720P","1080P"],"defaultResolution":"720P","defaultSeconds":5,
   "minSeconds":4,"maxSeconds":15,"aspectRatios":["16:9","9:16"],"defaultAspectRatio":"16:9"}}
]}}`

func mediaTestKeys() []map[string]any {
	return []map[string]any{
		{"id": "k1", "key": "sk-1", "realm": "intl"},
		{"id": "k2", "key": "sk-2", "realm": "intl"},
	}
}

// newMediaPlane 构造启用媒体能力的测试数据面；BaseURL 指到 srv.URL。
func newMediaPlane(t *testing.T, srv *httptest.Server, mediaSettings map[string]any, keys []map[string]any, accounts ...string) *DataPlane {
	t.Helper()
	t.Setenv("MUXPOOL2API_MEDIA_DIR", t.TempDir())
	dp := newTestPlane(t, srv.URL, accounts...)
	if mediaSettings == nil {
		mediaSettings = map[string]any{}
	}
	mediaSettings["enabled"] = true
	if _, ok := mediaSettings["realm"]; !ok {
		mediaSettings["realm"] = "intl"
	}
	patch := map[string]any{"media": mediaSettings}
	if keys != nil {
		patch["api_keys"] = keys
	}
	if err := dp.settings.Merge(patch); err != nil {
		t.Fatalf("写入媒体设置失败: %v", err)
	}
	st := dp.mediaState()
	st.store.SetPollTiming(5*time.Millisecond, 3*time.Second)
	t.Cleanup(func() { st.store.Close() })
	return dp
}

func mediaCall(dp *DataPlane, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	dp.mediaRoute(rec, req)
	return rec
}

func bearer(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

func readUsageRows(t *testing.T, dp *DataPlane) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dp.cfg.UsageDir, "usage.jsonl"))
	if err != nil {
		t.Fatalf("读取 usage.jsonl 失败: %v", err)
	}
	rows := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("usage 行不是 JSON: %v (%s)", err, line)
		}
		rows = append(rows, row)
	}
	return rows
}

func waitUsageRow(t *testing.T, dp *DataPlane, kind string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(filepath.Join(dp.cfg.UsageDir, "usage.jsonl"))
		if err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.TrimSpace(line) == "" {
					continue
				}
				var row map[string]any
				if json.Unmarshal([]byte(line), &row) == nil && row["kind"] == kind {
					return row
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等不到 kind=%s 的 usage 行", kind)
	return nil
}

func TestMediaModelsAndTasksAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/config":
			_, _ = w.Write([]byte(mediaTestModelsJSON))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dp := newMediaPlane(t, srv, nil, mediaTestKeys(), testAccount("u1", "tok1"))

	// 未带 Key → 401
	if rec := mediaCall(dp, http.MethodGet, "/v1/media/models", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 Key 访问 /v1/media/models 应 401，得到 %d: %s", rec.Code, rec.Body.String())
	}
	// API Key → 200，带 media 投影与 videoGeneration
	rec := mediaCall(dp, http.MethodGet, "/v1/media/models", "", bearer("sk-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/media/models 应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Realm    string           `json:"realm"`
		Enabled  bool             `json:"enabled"`
		Identity string           `json:"identity"`
		Models   []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析模型清单失败: %v", err)
	}
	if payload.Realm != "intl" || !payload.Enabled || len(payload.Models) != 3 {
		t.Fatalf("模型清单不符: %+v", payload)
	}
	if payload.Models[0]["creditPerImage"] == nil {
		t.Fatalf("生图模型应带 creditPerImage: %v", payload.Models[0])
	}
	if _, ok := payload.Models[2]["videoGeneration"]; !ok {
		t.Fatalf("视频模型应带 videoGeneration: %v", payload.Models[2])
	}
	if payload.Models[2]["creditPerSecondCeiling"] == nil {
		t.Fatalf("视频模型应带 creditPerSecondCeiling: %v", payload.Models[2])
	}
	// tag 过滤
	rec = mediaCall(dp, http.MethodGet, "/v1/media/models?tag=text-to-video", "", bearer("sk-1"))
	var filtered struct {
		Models []map[string]any `json:"models"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &filtered)
	if len(filtered.Models) != 1 || filtered.Models[0]["id"] != "kling-video-v3" {
		t.Fatalf("tag 过滤不符: %v", filtered.Models)
	}
	// 非法 realm
	if rec := mediaCall(dp, http.MethodGet, "/v1/media/models?realm=bad", "", bearer("sk-1")); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 realm 应 400，得到 %d", rec.Code)
	}
	// 别名 /media/models
	if rec := mediaCall(dp, http.MethodGet, "/media/models", "", bearer("sk-1")); rec.Code != http.StatusOK {
		t.Fatalf("/media/models 应 200，得到 %d", rec.Code)
	}

	// /v1/media/tasks：无 Key 401；有 Key 200；面板会话 200
	if rec := mediaCall(dp, http.MethodGet, "/v1/media/tasks", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 Key 访问 /v1/media/tasks 应 401，得到 %d", rec.Code)
	}
	rec = mediaCall(dp, http.MethodGet, "/v1/media/tasks", "", bearer("sk-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/media/tasks 应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var tasksPayload struct {
		Tasks []map[string]any `json:"tasks"`
		Stats map[string]any   `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tasksPayload); err != nil {
		t.Fatalf("解析任务清单失败: %v", err)
	}
	if tasksPayload.Stats == nil || tasksPayload.Stats["total"] == nil {
		t.Fatalf("任务清单应带 stats: %v", tasksPayload.Stats)
	}
	panel := map[string]string{panelTokenHeader: dp.sessions.Create()}
	if rec := mediaCall(dp, http.MethodGet, "/v1/media/tasks", "", panel); rec.Code != http.StatusOK {
		t.Fatalf("面板会话访问 /v1/media/tasks 应 200，得到 %d", rec.Code)
	}
}

func TestMediaImageGenerationAndUsage(t *testing.T) {
	var mu sync.Mutex
	var lastPath string
	var lastBody map[string]any
	var lastAuth, lastRequestedWith string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/config":
			_, _ = w.Write([]byte(mediaTestModelsJSON))
		case "/v2/images/generations", "/v2/images/edits":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			lastPath, lastBody = r.URL.Path, body
			lastAuth = r.Header.Get("Authorization")
			lastRequestedWith = r.Header.Get("X-Requested-With")
			mu.Unlock()
			_, _ = fmt.Fprintf(w, //nolint:gosec // 测试桩
				`{"code":0,"data":{"data":[{"url":"http://%s/files/img.png","revised_prompt":"revised"}],"usage":{"credit":5.71},"created":1700000000}}`,
				r.Host)
		case "/files/img.png":
			_, _ = w.Write([]byte("PNGDATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dp := newMediaPlane(t, srv, nil, mediaTestKeys(), testAccount("u1", "tok1"))

	rec := mediaCall(dp, http.MethodPost, "/v1/images/generations",
		`{"model":"hunyuan-image-alpha","prompt":"一只猫","size":"1024x1024"}`,
		map[string]string{"Authorization": "Bearer sk-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("生图应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Created int64            `json:"created"`
		Model   string           `json:"model"`
		Mode    string           `json:"mode"`
		Credit  *float64         `json:"credit"`
		Hint    string           `json:"hint"`
		Data    []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析生图响应失败: %v", err)
	}
	if body.Model != "hunyuan-image-alpha" || body.Mode != "generate" || body.Created != 1700000000 {
		t.Fatalf("生图响应不符: %+v", body)
	}
	if body.Credit == nil || *body.Credit != 5.71 {
		t.Fatalf("生图响应应带 credit: %+v", body)
	}
	if len(body.Data) != 1 || body.Data[0]["url"] == nil || body.Data[0]["revised_prompt"] != "revised" {
		t.Fatalf("生图 data 不符: %v", body.Data)
	}
	if !strings.Contains(body.Hint, "24 小时") {
		t.Fatalf("应带 URL 有效期提示: %q", body.Hint)
	}
	mu.Lock()
	if lastPath != "/v2/images/generations" || lastAuth != "Bearer tok1" || lastRequestedWith != "XMLHttpRequest" {
		t.Fatalf("上游调用不符: path=%s auth=%s xrw=%s", lastPath, lastAuth, lastRequestedWith)
	}
	if lastBody["prompt"] != "一只猫" || lastBody["model"] != "hunyuan-image-alpha" || lastBody["n"] != float64(1) {
		t.Fatalf("上游请求体不符: %v", lastBody)
	}
	mu.Unlock()

	row := waitUsageRow(t, dp, "image")
	if row["cost_policy"] != "media" || row["credit"] != 5.71 || row["model"] != "hunyuan-image-alpha" ||
		row["account"] != "u1" || row["realm"] != "intl" || row["key"] != "k1" {
		t.Fatalf("image usage 行不符: %v", row)
	}

	// 改图：data URL 输入，应进入 /v2/images/edits 且 body.image 是数组
	editBody := `{"model":"hunyuan-image-alpha-edit","prompt":"改成蓝色","size":"1024x1024","image":"data:image/png;base64,iVBORw0KGgo="}`
	rec = mediaCall(dp, http.MethodPost, "/v1/images/edits", editBody, bearer("sk-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("改图应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if lastPath != "/v2/images/edits" {
		t.Fatalf("改图应调用 /v2/images/edits，得到 %s", lastPath)
	}
	images, ok := lastBody["image"].([]any)
	if !ok || len(images) != 1 || !strings.HasPrefix(images[0].(string), "data:image/png;base64,") {
		t.Fatalf("改图 body.image 应为 data URL 数组: %v", lastBody["image"])
	}
	mu.Unlock()
	if len(readUsageRows(t, dp)) < 2 {
		t.Fatalf("两次生图应写两条 usage")
	}

	// b64_json：网关把 URL 取回转 base64，并去掉 url
	rec = mediaCall(dp, http.MethodPost, "/v1/images/generations",
		`{"model":"hunyuan-image-alpha","prompt":"cat","response_format":"b64_json"}`, bearer("sk-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("b64_json 生图应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var b64 struct {
		Data []map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &b64)
	if len(b64.Data) != 1 || b64.Data[0]["b64_json"] == nil || b64.Data[0]["url"] != nil {
		t.Fatalf("b64_json 响应应只有 b64_json: %v", b64.Data)
	}
}

func TestMediaVideoAsyncPollDownloadAndUsage(t *testing.T) {
	var mu sync.Mutex
	polls := 0
	var submitBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/config":
			_, _ = w.Write([]byte(mediaTestModelsJSON))
		case "/v2/videos/generations":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			submitBody = body
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"up-video-1"}}`))
		case "/v2/videos/tasks":
			mu.Lock()
			polls++
			n := polls
			mu.Unlock()
			if n == 1 {
				_, _ = w.Write([]byte(`{"code":0,"data":{"status":"processing"}}`))
				return
			}
			_, _ = fmt.Fprintf(w, //nolint:gosec // 测试桩
				`{"code":0,"data":{"status":"completed","data":[{"url":"http://%s/files/v.mp4"}],"usage":{"credit":57.14}}}`,
				r.Host)
		case "/files/v.mp4":
			_, _ = w.Write([]byte("MP4DATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dp := newMediaPlane(t, srv, nil, mediaTestKeys(), testAccount("u1", "tok1"))

	rec := mediaCall(dp, http.MethodPost, "/v1/videos",
		`{"model":"kling-video-v3","prompt":"一只猫在跑","seconds":5,"size":"1280x720"}`,
		bearer("sk-1"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("生视频应 202，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Status  string `json:"status"`
		Model   string `json:"model"`
		Seconds string `json:"seconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析提交响应失败: %v", err)
	}
	if !strings.HasPrefix(created.ID, "vid_") || created.Object != "video" || created.Status != "queued" || created.Seconds != "5" {
		t.Fatalf("提交响应不符: %+v", created)
	}
	mu.Lock()
	if submitBody["model"] != "kling-video-v3" || submitBody["seconds"] != float64(5) || submitBody["watermark"] != false {
		t.Fatalf("上游视频提交体不符: %v", submitBody)
	}
	extra, _ := submitBody["extra_parameters"].(map[string]any)
	if extra["resolution"] != "720P" || extra["aspect_ratio"] != "16:9" {
		t.Fatalf("extra_parameters 不符: %v", extra)
	}
	mu.Unlock()

	// 轮询到 completed
	var task map[string]any
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		rec = mediaCall(dp, http.MethodGet, "/v1/videos/"+created.ID, "", bearer("sk-1"))
		if rec.Code != http.StatusOK {
			t.Fatalf("查询任务应 200，得到 %d: %s", rec.Code, rec.Body.String())
		}
		task = map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &task)
		if task["status"] == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if task["status"] != "completed" {
		t.Fatalf("任务应完成: %v", task)
	}
	contentURL, _ := task["url"].(string)
	if !strings.HasPrefix(contentURL, "/v1/videos/"+created.ID+"/content?i=0&t=") {
		t.Fatalf("完成任务应带签名 url: %v", task)
	}
	if task["credit"] != 57.14 {
		t.Fatalf("完成任务应带 credit: %v", task)
	}

	// 签名下载：不带 Authorization 也应成功
	rec = mediaCall(dp, http.MethodGet, contentURL, "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "MP4DATA" {
		t.Fatalf("签名下载应 200 且内容正确，得到 %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("Content-Type 应为 video/mp4，得到 %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, ".mp4") {
		t.Fatalf("Content-Disposition 应带 mp4 文件名，得到 %q", cd)
	}
	// token 失败且无 API Key → 401
	rec = mediaCall(dp, http.MethodGet, "/v1/videos/"+created.ID+"/content?i=0&t=bogus", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("坏 token 且无 Key 应 401，得到 %d: %s", rec.Code, rec.Body.String())
	}
	// token 失败但带正确 API Key → 200（Key 也是一条授权路径）
	rec = mediaCall(dp, http.MethodGet, "/v1/videos/"+created.ID+"/content?i=0&t=bogus", "", bearer("sk-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("坏 token 但带 Key 应 200，得到 %d", rec.Code)
	}
	// 换索引的 token 无效
	rec = mediaCall(dp, http.MethodGet, "/v1/videos/"+created.ID+"/content?i=1&t="+strings.SplitN(strings.SplitN(contentURL, "t=", 2)[1], "&", 2)[0], "", nil)
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusNotFound {
		t.Fatalf("换索引应拒绝，得到 %d", rec.Code)
	}

	// usage：kind=video + cost_policy=media + 媒体参数
	row := waitUsageRow(t, dp, "video")
	if row["cost_policy"] != "media" || row["credit"] != 57.14 || row["model"] != "kling-video-v3" ||
		row["seconds"] != float64(5) || row["resolution"] != "720P" || row["aspect_ratio"] != "16:9" ||
		row["image_to_video"] != false || row["account"] != "u1" || row["key"] != "k1" {
		t.Fatalf("video usage 行不符: %v", row)
	}

	// /v1/media/tasks：k1 可见、k2 不可见、面板可见
	var list struct {
		Tasks []map[string]any `json:"tasks"`
	}
	rec = mediaCall(dp, http.MethodGet, "/v1/media/tasks", "", bearer("sk-2"))
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Tasks) != 0 {
		t.Fatalf("k2 不应看到 k1 的任务: %v", list.Tasks)
	}
	rec = mediaCall(dp, http.MethodGet, "/v1/media/tasks", "", bearer("sk-1"))
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Tasks) != 1 || list.Tasks[0]["id"] != created.ID {
		t.Fatalf("k1 应看到自己的任务: %v", list.Tasks)
	}
	rec = mediaCall(dp, http.MethodGet, "/v1/media/tasks", "", map[string]string{panelTokenHeader: dp.sessions.Create()})
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Tasks) != 1 {
		t.Fatalf("面板应看到全部任务: %v", list.Tasks)
	}
	// 另一个 Key 查任务详情 → 404（不泄露存在性）
	rec = mediaCall(dp, http.MethodGet, "/v1/videos/"+created.ID, "", bearer("sk-2"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("k2 查 k1 的任务应 404，得到 %d", rec.Code)
	}
	// 不存在的任务
	rec = mediaCall(dp, http.MethodGet, "/v1/videos/vid_nope", "", bearer("sk-1"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的任务应 404，得到 %d", rec.Code)
	}
}

func TestMediaVideoQueueCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/config":
			_, _ = w.Write([]byte(mediaTestModelsJSON))
		case "/v2/videos/generations":
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"up-slow"}}`))
		case "/v2/videos/tasks":
			_, _ = w.Write([]byte(`{"code":0,"data":{"status":"processing"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dp := newMediaPlane(t, srv, map[string]any{"video_concurrency": float64(1)}, mediaTestKeys(), testAccount("u1", "tok1"))

	rec := mediaCall(dp, http.MethodPost, "/v1/videos", `{"model":"kling-video-v3","prompt":"first"}`, bearer("sk-1"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("第一条应 202，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var first struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &first)
	st := dp.mediaState()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if task := st.store.Get(first.ID); task != nil && task.Status == "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if task := st.store.Get(first.ID); task == nil || task.Status != "running" {
		t.Fatalf("第一条应进入 running: %+v", task)
	}
	// 并发已满：第二条进入等待队列，立即 202 且未提交上游
	rec = mediaCall(dp, http.MethodPost, "/v1/videos", `{"model":"kling-video-v3","prompt":"second"}`, bearer("sk-1"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("第二条应 202，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var second map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &second)
	if second["status"] != "queued" || second["queue_position"] != float64(1) || second["hint"] == nil {
		t.Fatalf("第二条应排队: %v", second)
	}
	secondID, _ := second["id"].(string)
	if st.store.WaitingCount() != 1 {
		t.Fatalf("应有一条 waiting")
	}
	// 取消 running 的任务 → 409
	rec = mediaCall(dp, http.MethodPost, "/v1/videos/"+first.ID+"/cancel", "", bearer("sk-1"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("取消 running 任务应 409，得到 %d: %s", rec.Code, rec.Body.String())
	}
	// 取消等待中的任务 → 200，对外 failed + error.code=cancelled
	rec = mediaCall(dp, http.MethodPost, "/v1/videos/"+secondID+"/cancel", "", bearer("sk-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("取消 waiting 任务应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var cancelled map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &cancelled)
	if cancelled["status"] != "failed" {
		t.Fatalf("取消后对外 status 应为 failed: %v", cancelled)
	}
	errObj, _ := cancelled["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "cancelled" {
		t.Fatalf("取消后 error.code 应为 cancelled: %v", cancelled)
	}
	if st.store.WaitingCount() != 0 {
		t.Fatalf("取消后队列应空")
	}
	// 再取消一次 → 409
	rec = mediaCall(dp, http.MethodPost, "/v1/videos/"+secondID+"/cancel", "", bearer("sk-1"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("重复取消应 409，得到 %d", rec.Code)
	}
	// 其它 Key 取消 → 404
	rec = mediaCall(dp, http.MethodPost, "/v1/videos/"+first.ID+"/cancel", "", bearer("sk-2"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("越权取消应 404，得到 %d", rec.Code)
	}
}

func TestMediaDisabledReturns404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("MUXPOOL2API_MEDIA_DIR", t.TempDir())
	dp := newTestPlane(t, srv.URL, testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"media": map[string]any{"enabled": false}}); err != nil {
		t.Fatal(err)
	}
	rec := mediaCall(dp, http.MethodPost, "/v1/images/generations", `{"prompt":"x"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("媒体关闭时应 404，得到 %d: %s", rec.Code, rec.Body.String())
	}
	rec = mediaCall(dp, http.MethodPost, "/v1/videos", `{"prompt":"x"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("媒体关闭时视频应 404，得到 %d", rec.Code)
	}
}
