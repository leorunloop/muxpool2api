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
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/usage"
)

// pricingTestCall 通过 DataPlane.Route 发一条面板请求。
func pricingTestCall(t *testing.T, dp *DataPlane, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	// 定价 / 目录控制面与 /accounts* 同级，走数据面前提是合法面板会话。
	req.Header.Set(panelTokenHeader, dp.sessions.Create())
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("%s %s 未被数据面接管", method, path)
	}
	return rec
}

// pricingTestWriteSettings 在临时 accounts 目录落一份 settings.json。
func pricingTestWriteSettings(t *testing.T, dp *DataPlane, raw string) {
	t.Helper()
	path := filepath.Join(dp.cfg.AccountsDir, "settings.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("写 settings.json 失败: %v", err)
	}
}

func TestIsPricingPath(t *testing.T) {
	for _, p := range []string{"/pricing", "/pricing/refresh", "/pricing/mapping", "/catalog/refresh"} {
		if !isPricingPath(p) {
			t.Errorf("isPricingPath(%q) = false, 期望 true", p)
		}
	}
	for _, p := range []string{"/pricing/", "/pricing/other", "/catalog", "/catalog/refresh/x", "/usage"} {
		if isPricingPath(p) {
			t.Errorf("isPricingPath(%q) = true, 期望 false", p)
		}
	}
}

func TestPricingStatusShape(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused")
	t.Setenv("MUXPOOL2API_PRICING_FILE", filepath.Join(t.TempDir(), "absent.json"))
	pricingTestWriteSettings(t, dp, `{"pricing_enabled":true,"pricing_refresh_minutes":7,"pricing_variant_inherit":false}`)

	rec := pricingTestCall(t, dp, http.MethodGet, "/pricing", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pricing 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET /pricing 返回非 JSON: %v", err)
	}
	for _, key := range []string{"interval_minutes", "enabled", "master_enabled", "running", "last_run", "last_error",
		"last_models", "last_extra", "policies", "models", "current", "gaps", "gap_summary", "variant_inherit",
		"overrides_file", "policies_file", "timeline", "logs"} {
		if _, ok := got[key]; !ok {
			t.Errorf("GET /pricing 缺少字段 %q", key)
		}
	}
	if got["interval_minutes"] != float64(7) {
		t.Errorf("interval_minutes = %v, 期望 7", got["interval_minutes"])
	}
	if got["enabled"] != true || got["master_enabled"] != true {
		t.Errorf("enabled/master_enabled = %v/%v, 期望 true", got["enabled"], got["master_enabled"])
	}
	if got["variant_inherit"] != false {
		t.Errorf("variant_inherit = %v, 期望 false", got["variant_inherit"])
	}
	if got["models"] != float64(0) {
		t.Errorf("空快照 models = %v, 期望 0", got["models"])
	}
	if _, ok := got["gaps"].([]any); !ok {
		t.Errorf("gaps 应为数组, got %T", got["gaps"])
	}
	if !strings.HasSuffix(fmt.Sprint(got["overrides_file"]), usage.PricingOverridesFile) {
		t.Errorf("overrides_file = %v", got["overrides_file"])
	}
}

func TestPricingRefreshDisabled(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused")
	pricingTestWriteSettings(t, dp, `{"pricing_enabled":false}`)
	rec := pricingTestCall(t, dp, http.MethodPost, "/pricing/refresh", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", rec.Code)
	}
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != false || got["msg"] != "价估算已关闭，请先启用" {
		t.Fatalf("关闭时刷新响应 = %v", got)
	}
}

// pricingFakeOpenRouter 是测试用 OpenRouter 价目上游。
func pricingFakeOpenRouter(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek/deepseek-r1","pricing":{"prompt":"0.00000055","completion":"0.00000219","input_cache_read":"0.00000014"}}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestPricingRefreshWritesSnapshot(t *testing.T) {
	srv, _ := pricingFakeOpenRouter(t)
	t.Setenv(usage.PricingSourceURLEnv, srv.URL)
	dp := newTestPlane(t, "http://127.0.0.1:1/unused")
	t.Setenv("MUXPOOL2API_PRICING_FILE", filepath.Join(t.TempDir(), "absent.json"))
	pricingTestWriteSettings(t, dp, `{"pricing_enabled":true}`)

	rec := pricingTestCall(t, dp, http.MethodPost, "/pricing/refresh", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应非 JSON: %v", err)
	}
	if got["ok"] != true || got["msg"] != "已开始抓取，稍候刷新查看结果" {
		t.Fatalf("刷新响应 = %v", got)
	}

	// 后台取价完成后快照文件才出现；等它落盘并让状态安静下来。
	snapshot := filepath.Join(dp.cfg.UsageDir, usage.PricingSnapshotFile)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(snapshot); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("后台取价未写出 pricing-snapshot.json")
		}
		time.Sleep(10 * time.Millisecond)
	}
	settlePricingRefresh(t, dp.cfg.UsageDir)

	raw, err := os.ReadFile(snapshot) //nolint:gosec // 测试临时目录里的快照文件。
	if err != nil {
		t.Fatalf("快照文件未写入: %v", err)
	}
	var doc usage.PriceDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("快照不是合法 JSON: %v", err)
	}
	if entry := doc.Models["deepseek-r1"]; entry == nil || entry.ORID != "deepseek/deepseek-r1" || entry.Unit != 1_000_000 {
		t.Fatalf("快照条目 = %+v", entry)
	}

	// GET /pricing 应反映刚写入的快照。
	rec = pricingTestCall(t, dp, http.MethodGet, "/pricing", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET /pricing 解析失败: %v", err)
	}
	if got["models"] != float64(1) {
		t.Fatalf("GET /pricing models = %v, 期望 1", got["models"])
	}
	current, _ := got["current"].(map[string]any)
	if current["deepseek-r1"] == nil {
		t.Fatalf("current 缺少 deepseek-r1: %v", got["current"])
	}
}

func TestPricingMappingValidationAndPersist(t *testing.T) {
	srv, _ := pricingFakeOpenRouter(t)
	t.Setenv(usage.PricingSourceURLEnv, srv.URL)
	dp := newTestPlane(t, "http://127.0.0.1:1/unused")
	t.Setenv("MUXPOOL2API_PRICING_FILE", filepath.Join(t.TempDir(), "absent.json"))
	pricingTestWriteSettings(t, dp, `{"pricing_enabled":true}`)

	rec := pricingTestCall(t, dp, http.MethodPost, "/pricing/mapping", `{"model":"m","or_id":"not an id"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 or_id 状态码 = %d, 期望 400", rec.Code)
	}
	rec = pricingTestCall(t, dp, http.MethodPost, "/pricing/mapping", `{"model":"","or_id":"deepseek/deepseek-r1"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空 model 状态码 = %d, 期望 400", rec.Code)
	}

	// deepseek-v3 是内置候选；把它手填映射到 fake 上游里的 deepseek/deepseek-r1。
	rec = pricingTestCall(t, dp, http.MethodPost, "/pricing/mapping", `{"model":"deepseek-v3","or_id":"deepseek/deepseek-r1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("保存映射状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("映射响应非 JSON: %v", err)
	}
	if got["ok"] != true || got["model"] != "deepseek-v3" || got["or_id"] != "deepseek/deepseek-r1" || got["known"] != false {
		t.Fatalf("映射响应 = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(dp.cfg.UsageDir, usage.PricingOverridesFile))
	if err != nil {
		t.Fatalf("pricing-overrides.json 未写入: %v", err)
	}
	var overrides map[string]string
	if err := json.Unmarshal(raw, &overrides); err != nil || overrides["deepseek-v3"] != "deepseek/deepseek-r1" {
		t.Fatalf("映射文件 = %s (err=%v)", raw, err)
	}

	// 映射后的后台取价会让快照出现该模型（via=override）。
	deadline := time.Now().Add(3 * time.Second)
	for {
		doc := dp.usagePricing().Load()
		if e := doc.Models["deepseek-v3"]; e != nil && e.ORID == "deepseek/deepseek-r1" {
			if e.Via != "override" {
				t.Fatalf("override 条目 via = %q", e.Via)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("映射后后台取价未把 deepseek-v3 写入快照")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 删除映射。
	rec = pricingTestCall(t, dp, http.MethodPost, "/pricing/mapping", `{"model":"deepseek-v3","or_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("删除映射状态码 = %d", rec.Code)
	}
	raw, _ = os.ReadFile(filepath.Join(dp.cfg.UsageDir, usage.PricingOverridesFile))
	var after map[string]string
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatalf("删除后映射文件损坏: %v", err)
	}
	if _, ok := after["deepseek-v3"]; ok {
		t.Fatal("删除后仍存在 deepseek-v3 映射")
	}
	// 等后台取价收尾，避免 TempDir 清理与 goroutine 竞争。
	settlePricingRefresh(t, dp.cfg.UsageDir)
}

// settlePricingRefresh 等该目录的刷新 goroutine 安静下来。
func settlePricingRefresh(t *testing.T, dataDir string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	idle := 0
	for time.Now().Before(deadline) {
		if usage.StateFor(dataDir).Status().Running == 0 {
			idle++
			if idle >= 4 {
				return
			}
		} else {
			idle = 0
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("后台取价迟迟未结束")
}

func TestCatalogRefresh(t *testing.T) {
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			atomic.AddInt32(&hits, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"fresh-model-a"},{"id":"fresh-model-b"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	cur := time.Now()
	dp.now = func() time.Time { return cur }

	rec := pricingTestCall(t, dp, http.MethodPost, "/catalog/refresh", `{"realm":"intl"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应非 JSON: %v", err)
	}
	if got["ok"] != true || got["realm"] != "intl" || got["source"] != "remote" || got["count"] != float64(2) {
		t.Fatalf("catalog refresh 响应 = %v", got)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("上游 /v1/models 请求数 = %d, 期望 1", atomic.LoadInt32(&hits))
	}

	// 30 秒冷却内再次刷新被拒绝。
	rec = pricingTestCall(t, dp, http.MethodPost, "/catalog/refresh", `{"realm":"intl"}`)
	got = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != false || got["cooldown"] != true {
		t.Fatalf("冷却内刷新响应 = %v", got)
	}
	if ra, _ := got["retry_after"].(float64); ra <= 0 || ra > 30 {
		t.Fatalf("retry_after = %v", got["retry_after"])
	}

	// 冷却结束后可以再次刷新。
	cur = cur.Add(31 * time.Second)
	rec = pricingTestCall(t, dp, http.MethodPost, "/catalog/refresh", `{"realm":"intl"}`)
	got = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != true {
		t.Fatalf("冷却后刷新响应 = %v", got)
	}
	if atomic.LoadInt32(&hits) != 2 {
		t.Fatalf("上游 /v1/models 请求数 = %d, 期望 2", atomic.LoadInt32(&hits))
	}

	// 非法 realm。
	rec = pricingTestCall(t, dp, http.MethodPost, "/catalog/refresh", `{"realm":"eu"}`)
	got = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != false || got["realm"] != nil || got["msg"] != "realm 必须是 intl 或 cn" {
		t.Fatalf("非法 realm 响应 = %v", got)
	}
}

func TestPricingRouteRejectsWrongMethod(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused")
	t.Setenv("MUXPOOL2API_PRICING_FILE", filepath.Join(t.TempDir(), "absent.json"))
	rec := pricingTestCall(t, dp, http.MethodPost, "/pricing", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /pricing 状态码 = %d, 期望 404", rec.Code)
	}
	rec = pricingTestCall(t, dp, http.MethodGet, "/pricing/refresh", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /pricing/refresh 状态码 = %d, 期望 404", rec.Code)
	}
}
