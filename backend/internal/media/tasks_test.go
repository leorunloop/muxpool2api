package media

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

type fakePollClient struct {
	mu          sync.Mutex
	polls       int
	statuses    []*VideoOutcome
	pollErr     *Error
	downloadErr *Error
	downloads   int
}

func (f *fakePollClient) PollVideoTask(ctx context.Context, acc *core.Account, taskID string) (*VideoOutcome, *Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	if f.pollErr != nil {
		return nil, f.pollErr
	}
	if len(f.statuses) == 0 {
		return &VideoOutcome{Status: "in_progress", Videos: []string{}}, nil
	}
	idx := f.polls - 1
	if idx >= len(f.statuses) {
		idx = len(f.statuses) - 1
	}
	return f.statuses[idx], nil
}

func (f *fakePollClient) DownloadVideo(ctx context.Context, acc *core.Account, url, destDir string, index int) (string, *Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.downloadErr != nil {
		return "", f.downloadErr
	}
	f.downloads++
	path := filepath.Join(destDir, "video-test-"+url[len(url)-1:]+".mp4")
	if err := os.WriteFile(path, []byte("mp4:"+url), 0o600); err != nil {
		return "", &Error{Code: CodeUpstream, Message: err.Error()}
	}
	return path, nil
}

func testResolver() func(string) *core.Account {
	return func(uid string) *core.Account {
		if uid == "" {
			return nil
		}
		return &core.Account{UID: uid, Realm: "intl", AccessToken: "tok-" + uid, Enabled: true}
	}
}

func TestStoreVideoLifecycleAndPersist(t *testing.T) {
	outDir := t.TempDir()
	credit := 57.14
	fc := &fakePollClient{statuses: []*VideoOutcome{
		{Status: "in_progress", Videos: []string{}},
		{Status: "completed", Videos: []string{"https://cos/v1.mp4"}, Credit: &credit},
	}}
	var finished atomic.Int32
	var finishedTask atomic.Value
	store := NewStore(Options{
		OutDir: outDir, Client: fc, ResolveAccount: testResolver(),
		PollInterval: 5 * time.Millisecond, PollTimeout: 3 * time.Second,
		OnFinish: func(task *Task) {
			finished.Add(1)
			finishedTask.Store(task.Clone())
		},
	})
	defer store.Close()

	params := &VideoParams{Seconds: 5, Resolution: "720P", AspectRatio: "16:9", EnableAudio: true, Warnings: []string{"w1"}}
	task := store.Create("kling-video-v3", params, "u1", map[string]any{"prompt": "一只猫在窗台"}, "up-1", "intl", "key-1", "")
	if task.Status != "queued" || task.ID == "" || task.PromptHead != "一只猫在窗台" || task.Seconds == nil || *task.Seconds != 5 {
		t.Fatalf("创建任务字段不符: %+v", task)
	}
	if task.Warnings == nil || len(task.Warnings) != 1 {
		t.Fatalf("warnings 应保留: %+v", task.Warnings)
	}
	done := store.Wait(context.Background(), task.ID, 3*time.Second)
	if done == nil || done.Status != "completed" {
		t.Fatalf("任务应完成，得到 %+v", done)
	}
	if done.Credit == nil || *done.Credit != credit || done.CompletedAt == nil {
		t.Fatalf("完成任务缺 credit/completed_at: %+v", done)
	}
	if len(done.Videos) != 1 || fc.downloads != 1 {
		t.Fatalf("应下载 1 个产物: videos=%v downloads=%d", done.Videos, fc.downloads)
	}
	if _, err := os.Stat(done.Videos[0]); err != nil {
		t.Fatalf("产物文件应存在: %v", err)
	}
	if finished.Load() != 1 {
		t.Fatalf("onFinish 应调用一次，得到 %d", finished.Load())
	}
	got := finishedTask.Load().(*Task)
	if got.Status != "completed" || got.Credit == nil {
		t.Fatalf("回调任务不符: %+v", got)
	}

	// tasks.json 与 Python 同格式：saved_at + tasks 数组 + 已知字段。
	raw, err := os.ReadFile(filepath.Join(outDir, "tasks.json")) //nolint:gosec // 测试临时目录
	if err != nil {
		t.Fatalf("tasks.json 应写出: %v", err)
	}
	var payload struct {
		SavedAt int64   `json:"saved_at"`
		Tasks   []*Task `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("tasks.json 不是合法 JSON: %v", err)
	}
	if payload.SavedAt == 0 || len(payload.Tasks) != 1 || payload.Tasks[0].ID != task.ID ||
		payload.Tasks[0].Status != "completed" || payload.Tasks[0].UpstreamID == nil || *payload.Tasks[0].UpstreamID != "up-1" {
		t.Fatalf("tasks.json 内容不符: %s", raw)
	}
	// 重新打开：已完成任务原样保留。
	reloaded := NewStore(Options{OutDir: outDir, NoWorkers: true})
	rt := reloaded.Get(task.ID)
	if rt == nil || rt.Status != "completed" || rt.Credit == nil || *rt.Credit != credit {
		t.Fatalf("重读任务不符: %+v", rt)
	}
	if path, ok := reloaded.ContentPath(task.ID, 0); !ok || path != done.Videos[0] {
		t.Fatalf("重读后 content path 不符: %q %v", path, ok)
	}
}

func TestStoreReloadMarksInFlight(t *testing.T) {
	outDir := t.TempDir()
	payload := map[string]any{
		"saved_at": 100,
		"tasks": []any{
			map[string]any{"id": "vid_q", "status": "queued", "model": "m"},
			map[string]any{"id": "vid_r", "status": "running", "model": "m"},
			map[string]any{"id": "vid_w", "status": "waiting", "model": "m"},
			map[string]any{"id": "vid_s", "status": "submitting", "model": "m"},
			map[string]any{"id": "vid_c", "status": "completed", "model": "m"},
		},
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(outDir, "tasks.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewStore(Options{OutDir: outDir, NoWorkers: true})
	if got := store.Get("vid_q"); got == nil || got.Status != "lost" {
		t.Fatalf("queued 重启应标 lost: %+v", got)
	}
	if got := store.Get("vid_r"); got == nil || got.Status != "lost" {
		t.Fatalf("running 重启应标 lost: %+v", got)
	}
	if got := store.Get("vid_w"); got == nil || got.Status != "failed" {
		t.Fatalf("waiting 重启应标 failed: %+v", got)
	}
	if got := store.Get("vid_s"); got == nil || got.Status != "failed" {
		t.Fatalf("submitting 重启应标 failed: %+v", got)
	}
	if got := store.Get("vid_c"); got == nil || got.Status != "completed" {
		t.Fatalf("completed 应保持: %+v", got)
	}
}

func TestStorePendingCancel(t *testing.T) {
	outDir := t.TempDir()
	fc := &fakePollClient{statuses: []*VideoOutcome{{Status: "in_progress", Videos: []string{}}}}
	store := NewStore(Options{
		OutDir: outDir, Client: fc, ResolveAccount: testResolver(), Concurrency: 1,
		PollInterval: 10 * time.Millisecond, PollTimeout: 2 * time.Second,
	})
	defer store.Close()
	params := &VideoParams{Seconds: 5, EnableAudio: true}

	first := store.Create("kling-video-v3", params, "u1", map[string]any{"prompt": "first"}, "up-1", "intl", "key-1", "")
	// 等第一条进入 running，占满并发。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := store.Get(first.ID); got != nil && got.Status == "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := store.Get(first.ID); got == nil || got.Status != "running" {
		t.Fatalf("第一条应在 running: %+v", got)
	}
	second := store.CreatePending("kling-video-v3", params, map[string]any{"prompt": "second"}, "intl", "key-1")
	if second.Status != "waiting" {
		t.Fatalf("并发已满应 waiting: %+v", second)
	}
	if pos := store.QueuePosition(second.ID); pos != 1 {
		t.Fatalf("排队位次应为 1，得到 %d", pos)
	}
	if store.WaitingCount() != 1 || store.ActiveCount() != 1 {
		t.Fatalf("计数不符: waiting=%d active=%d", store.WaitingCount(), store.ActiveCount())
	}
	if store.Cancel(first.ID) {
		t.Fatalf("running 任务不应可取消")
	}
	if !store.Cancel(second.ID) {
		t.Fatalf("waiting 任务应可取消")
	}
	got := store.Get(second.ID)
	if got.Status != "cancelled" || got.CompletedAt == nil || got.Error == "" {
		t.Fatalf("取消后的任务不符: %+v", got)
	}
	if store.QueuePosition(second.ID) != 0 || store.WaitingCount() != 0 {
		t.Fatalf("取消后应离开队列")
	}
	if store.Cancel(second.ID) {
		t.Fatalf("已取消的任务不应再次取消")
	}
}

func TestStorePumpSubmitsWaiting(t *testing.T) {
	outDir := t.TempDir()
	credit := 10.0
	fc := &fakePollClient{statuses: []*VideoOutcome{{Status: "completed", Videos: []string{"https://cos/x.mp4"}, Credit: &credit}}}
	var submitted atomic.Int32
	store := NewStore(Options{
		OutDir: outDir, Client: fc, ResolveAccount: testResolver(), Concurrency: 1,
		PollInterval: 5 * time.Millisecond, PollTimeout: 2 * time.Second,
	})
	defer store.Close()
	store.SetSubmitter(func(ctx context.Context, task *Task, body map[string]any) (*SubmitResult, error) {
		submitted.Add(1)
		if task.Status != "submitting" {
			t.Errorf("提交时任务应为 submitting，得到 %s", task.Status)
		}
		if body["prompt"] != "queued prompt" {
			t.Errorf("提交体应带 prompt: %v", body)
		}
		return &SubmitResult{UpstreamID: "up-q", Account: "u2"}, nil
	})
	task := store.CreatePending("kling-video-v3", &VideoParams{Seconds: 5, EnableAudio: true},
		map[string]any{"prompt": "queued prompt"}, "intl", "key-1")
	done := store.Wait(context.Background(), task.ID, 3*time.Second)
	if done == nil || done.Status != "completed" {
		t.Fatalf("排队任务应被自动提交并完成: %+v", done)
	}
	if submitted.Load() != 1 {
		t.Fatalf("submitter 应调用一次，得到 %d", submitted.Load())
	}
	if done.UpstreamID == nil || *done.UpstreamID != "up-q" || done.Account == nil || *done.Account != "u2" {
		t.Fatalf("提交结果未写回任务: %+v", done)
	}
}

func TestStoreSignAndVerify(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	store := NewStore(Options{OutDir: t.TempDir(), NoWorkers: true, Now: func() time.Time { return now }})
	token := store.Sign("vid_abc", 0, 3600)
	if !store.Verify("vid_abc", 0, token) {
		t.Fatalf("刚签发的令牌应通过: %s", token)
	}
	if store.Verify("vid_abc", 1, token) {
		t.Fatalf("换索引应不通过")
	}
	if store.Verify("vid_other", 0, token) {
		t.Fatalf("换任务应不通过")
	}
	if store.Verify("vid_abc", 0, token+"x") || store.Verify("vid_abc", 0, "garbage") || store.Verify("vid_abc", 0, "") {
		t.Fatalf("篡改/垃圾令牌应不通过")
	}
	now = now.Add(3601 * time.Second)
	if store.Verify("vid_abc", 0, token) {
		t.Fatalf("过期令牌应不通过")
	}
}

func TestStoreDownloadFailureKeepsURLs(t *testing.T) {
	outDir := t.TempDir()
	credit := 20.0
	fc := &fakePollClient{
		statuses:    []*VideoOutcome{{Status: "completed", Videos: []string{"https://cos/a.mp4"}, Credit: &credit}},
		downloadErr: &Error{Code: CodeUpstream, Message: "boom"},
	}
	store := NewStore(Options{OutDir: outDir, Client: fc, ResolveAccount: testResolver(), PollInterval: 5 * time.Millisecond, PollTimeout: time.Second})
	defer store.Close()
	task := store.Create("kling", &VideoParams{Seconds: 5, EnableAudio: true}, "u1", map[string]any{"prompt": "p"}, "up-1", "intl", "", "")
	done := store.Wait(context.Background(), task.ID, 2*time.Second)
	if done == nil || done.Status != "failed" {
		t.Fatalf("下载失败应 failed: %+v", done)
	}
	if len(done.Videos) != 1 || done.Videos[0] != "https://cos/a.mp4" {
		t.Fatalf("下载失败应保留上游 URL: %v", done.Videos)
	}
	if done.Error == "" || done.Credit == nil {
		t.Fatalf("应记录错误与 credit: %+v", done)
	}
}
