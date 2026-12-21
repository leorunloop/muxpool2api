package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pricingTestServer 模拟 OpenRouter 的 /api/v1/models 响应。
func pricingTestServer(t *testing.T, hits *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			atomic.AddInt32(hits, 1)
		}
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"deepseek/deepseek-r1","pricing":{"prompt":"0.00000055","completion":"0.00000219","input_cache_read":"0.00000014"}},
			{"id":"vendor/other","pricing":{"prompt":"0.000001","completion":"0.000002"}}
		]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestFetchOpenRouterSingleflight 并发调用共用一次上游请求。
func TestFetchOpenRouterSingleflight(t *testing.T) {
	var hits int32
	srv := pricingTestServer(t, &hits)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := FetchOpenRouter(ctx, srv.URL)
			if err != nil {
				errs <- err
				return
			}
			if len(got) != 2 {
				errs <- fmt.Errorf("模型数 = %d, 期望 2", len(got))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("FetchOpenRouter: %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("上游被请求 %d 次, 期望 singleflight 合并为 1 次", n)
	}
}

// TestFetchOpenRouterError 上游非 200 返回错误。
func TestFetchOpenRouterError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	if _, err := FetchOpenRouter(context.Background(), srv.URL); err == nil {
		t.Fatal("期望 HTTP 502 报错")
	}
}

// TestBuildPriceSnapshotAndGaps 检查覆盖表/变体继承/缺口分类。
func TestBuildPriceSnapshotAndGaps(t *testing.T) {
	or := OrModels{
		"deepseek/deepseek-r1": {"prompt": "0.00000055", "completion": "0.00000219"},
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	doc := BuildPriceSnapshot(or, []string{"deepseek-r1", "deepseek-r1-volc", "hy4-preview-f", "mystery"}, nil, true, now, "http://example.invalid/models")
	if doc.Models["deepseek-r1"] == nil {
		t.Fatal("deepseek-r1 应直接命中")
	}
	if got := doc.Models["deepseek-r1"].Via; got != "" {
		t.Fatalf("直接命中 via = %q", got)
	}
	v := doc.Models["deepseek-r1-volc"]
	if v == nil || v.Via != "variant" || v.InheritedFrom != "deepseek-r1" || v.ORID != "deepseek/deepseek-r1" {
		t.Fatalf("变体继承错误: %+v", v)
	}
	if doc.Models["mystery"] != nil {
		t.Fatal("无法匹配的模型不应进快照")
	}
	// 内置覆盖表：hy4-preview-f → tencent/hy4-preview（fake 里没有该 id，不应命中）。
	if doc.Models["hy4-preview-f"] != nil {
		t.Fatal("覆盖表命中的 id 不在上游索引时不应写入")
	}
	gaps, summary := PricingGaps(doc, []string{"deepseek-r1", "deepseek-r1-volc", "auto", "mystery"}, true)
	if len(gaps) != 2 {
		t.Fatalf("缺口数 = %d: %+v", len(gaps), gaps)
	}
	if gaps[0].Reason != "alias" || gaps[0].Model != "auto" {
		t.Fatalf("别名缺口 = %+v", gaps[0])
	}
	if gaps[1].Model != "mystery" || gaps[1].Reason != "or_missing" {
		t.Fatalf("缺价缺口 = %+v", gaps[1])
	}
	if summary["total"] != float64(1) && summary["total"] != 1 {
		t.Fatalf("gap summary total = %v", summary["total"])
	}
	if summary["aliases"] != 1 {
		t.Fatalf("gap summary aliases = %v", summary["aliases"])
	}
}

// TestWritePriceSnapshotAtomic 原子写入后可读、无残留临时文件。
func TestWritePriceSnapshotAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, PricingSnapshotFile)
	doc := &PriceDoc{Meta: map[string]any{"usd_cny": 7.1}, Models: map[string]*PriceEntry{
		"m": {Display: "m", ORID: "vendor/m", Flat: map[string]any{"output": 1.0}},
	}}
	if err := WritePriceSnapshot(path, doc); err != nil {
		t.Fatalf("写入快照失败: %v", err)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // t.TempDir 下的快照文件
	if err != nil {
		t.Fatalf("读快照失败: %v", err)
	}
	var back PriceDoc
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("快照不是合法 JSON: %v", err)
	}
	if back.Models["m"] == nil || back.Models["m"].ORID != "vendor/m" {
		t.Fatalf("快照模型字段丢失: %+v", back.Models["m"])
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
}

// TestSavePricingOverride 写入/删除与 Python 的 map 文件格式一致。
func TestSavePricingOverride(t *testing.T) {
	dir := t.TempDir()
	if _, err := SavePricingOverride(dir, "my-model", "deepseek/deepseek-r1"); err != nil {
		t.Fatalf("保存映射失败: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, PricingOverridesFile)) //nolint:gosec // t.TempDir 下的映射文件
	if err != nil {
		t.Fatalf("读取映射文件失败: %v", err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("映射文件不是 object: %v", err)
	}
	if m["my-model"] != "deepseek/deepseek-r1" {
		t.Fatalf("映射内容 = %v", m)
	}
	if _, err := SavePricingOverride(dir, "my-model", ""); err != nil {
		t.Fatalf("删除映射失败: %v", err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, PricingOverridesFile)) //nolint:gosec // t.TempDir 下的映射文件
	m = nil
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("删除后映射文件损坏: %v", err)
	}
	if _, ok := m["my-model"]; ok {
		t.Fatal("删除后仍残留映射")
	}
	if _, err := SavePricingOverride(dir, "  ", "vendor/x"); err == nil {
		t.Fatal("空 model 应报错")
	}
}

// TestRefreshPricingWritesSnapshot 成功刷新并保留旧快照于失败时。
func TestRefreshPricingWritesSnapshot(t *testing.T) {
	var hits int32
	srv := pricingTestServer(t, &hits)
	t.Setenv(PricingSourceURLEnv, srv.URL)
	dir := t.TempDir()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	res := RefreshPricing(context.Background(), dir, []string{"deepseek-r1"}, nil, true, now)
	if !res.OK || res.Models != 1 {
		t.Fatalf("刷新结果 = %+v", res)
	}
	pricing := NewPricing(dir, "")
	doc := pricing.Load()
	if doc.Models["deepseek-r1"] == nil {
		t.Fatal("刷新后 Load 读不到快照")
	}
	st := StateFor(dir).Status()
	if st.LastRun == 0 || st.Running != 0 || st.LastModels != 1 {
		t.Fatalf("刷新状态 = %+v", st)
	}
	if !KnownORID(dir, "deepseek/deepseek-r1") {
		t.Fatal("成功刷新后 live index 应包含 deepseek/deepseek-r1")
	}
	if KnownORID(dir, "vendor/nope") {
		t.Fatal("live index 不应包含不存在的 id")
	}

	// 失败不应破坏已有快照。
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	t.Setenv(PricingSourceURLEnv, bad.URL)
	res = RefreshPricing(context.Background(), dir, []string{"deepseek-r1"}, nil, true, now.Add(time.Minute))
	if res.OK {
		t.Fatal("上游 500 时刷新应失败")
	}
	if pricing.Load().Models["deepseek-r1"] == nil {
		t.Fatal("失败刷新破坏了已有快照")
	}
}

// TestRefreshPricingConcurrentSingleflight 并发刷新只打一次上游。
func TestRefreshPricingConcurrentSingleflight(t *testing.T) {
	var hits int32
	srv := pricingTestServer(t, &hits)
	t.Setenv(PricingSourceURLEnv, srv.URL)
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			RefreshPricing(context.Background(), dir, []string{"deepseek-r1"}, nil, true, time.Now())
		}()
	}
	wg.Wait()
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("并发刷新请求上游 %d 次, 期望 1 次", n)
	}
}
