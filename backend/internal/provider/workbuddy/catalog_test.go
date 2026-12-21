package workbuddy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/netx"
)

// catalogFake 是一个可控的假上游：可以改状态码、响应体、延迟，并记录命中。
type catalogFake struct {
	server *httptest.Server

	mu     sync.Mutex
	status int
	body   string
	delay  time.Duration

	hits atomic.Int64

	recMu  sync.Mutex
	paths  []string
	header http.Header
}

func newCatalogFake(t *testing.T, body string) *catalogFake {
	t.Helper()
	f := &catalogFake{status: http.StatusOK, body: body}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.server = server
	return f
}

// base 返回假上游的地址，测试里当作 realm 的 chat_upstream 传入。
func (f *catalogFake) base() string {
	return f.server.URL
}

func (f *catalogFake) serve(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	f.recMu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	if f.header == nil {
		f.header = r.Header.Clone()
	}
	f.recMu.Unlock()

	f.mu.Lock()
	status, body, delay := f.status, f.body, f.delay
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (f *catalogFake) set(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
	f.body = body
}

func (f *catalogFake) setDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delay = d
}

func (f *catalogFake) lastPath() string {
	f.recMu.Lock()
	defer f.recMu.Unlock()
	if len(f.paths) == 0 {
		return ""
	}
	return f.paths[len(f.paths)-1]
}

func (f *catalogFake) firstHeader() http.Header {
	f.recMu.Lock()
	defer f.recMu.Unlock()
	return f.header
}

func catalogTestPool(t *testing.T) *netx.Pool {
	t.Helper()
	pool, err := netx.NewPool(netx.PoolConfig{
		AccountUID:       "uid-test",
		CredentialDigest: "digest-test",
		Timeout:          10 * time.Second,
	})
	if err != nil {
		t.Fatalf("netx.NewPool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

func catalogTestIdentity(token string) netx.Identity {
	return netx.NewIdentity(netx.ProductWorkBuddy, "intl", "uid-test", token, "sess-test", nil)
}

func catalogTestTurn() netx.Turn {
	return netx.Turn{
		ConversationID: "conv-1",
		RootRequestID:  "root-1",
		RequestID:      "req-1",
		MessageID:      "msg-1",
	}
}

// decodeCatalogModel 把一条模型 JSON 解成通用 map，便于断言平铺结构。
func decodeCatalogModel(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解码模型 JSON 失败: %v (%s)", err, raw)
	}
	return out
}

const catalogRichBody = `{"object":"list","data":[` +
	`{"id":"claude-sonnet-4.5","object":"model","created":1700000000,"owned_by":"workbuddy",` +
	`"context_length":200000,"capabilities":{"vision":true,"tool_calls":true}},` +
	`{"id":"glm-5.3-flash","owned_by":"workbuddy","max_output_tokens":32000}]}`

// 成功解析：已知字段落位、未知字段进 Extra、请求走 /v1/models 且带身份头。
func TestCatalogFetchParsesModels(t *testing.T) {
	fake := newCatalogFake(t, catalogRichBody)
	c := NewCatalog(time.Minute)
	models, err := c.Fetch(context.Background(), catalogTestPool(t),
		catalogTestIdentity("token-abc"), catalogTestTurn(), fake.base())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("模型数 = %d，期望 2", len(models))
	}
	first := models[0]
	if first.ID != "claude-sonnet-4.5" || first.Object != "model" ||
		first.Created != 1700000000 || first.OwnedBy != "workbuddy" {
		t.Fatalf("首条模型字段不符: %+v", first)
	}
	if _, ok := first.Extra["context_length"]; !ok {
		t.Fatalf("context_length 没有进 Extra: %v", first.Extra)
	}
	for _, known := range []string{"id", "object", "created", "owned_by"} {
		if _, ok := first.Extra[known]; ok {
			t.Fatalf("已知字段 %q 不应留在 Extra", known)
		}
	}
	if fake.hits.Load() != 1 {
		t.Fatalf("上游命中 %d 次，期望 1", fake.hits.Load())
	}
	if path := fake.lastPath(); path != "/v1/models" {
		t.Fatalf("请求路径 = %q，期望 /v1/models", path)
	}
	header := fake.firstHeader()
	if header == nil || header.Get("User-Agent") == "" {
		t.Fatalf("请求没有带身份头: %v", header)
	}
}

// object 缺省补 "model"。
func TestCatalogFetchFillsDefaultObject(t *testing.T) {
	fake := newCatalogFake(t, `{"data":[{"id":"plain-model"}]}`)
	c := NewCatalog(time.Minute)
	models, err := c.Fetch(context.Background(), catalogTestPool(t),
		catalogTestIdentity("tok"), catalogTestTurn(), fake.base())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(models) != 1 || models[0].Object != "model" {
		t.Fatalf("object 缺省未补齐: %+v", models)
	}
	raw, err := json.Marshal(models[0])
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if got := decodeCatalogModel(t, raw)["object"]; got != "model" {
		t.Fatalf("序列化后的 object = %v，期望 model", got)
	}
}

// Response() 输出 {"object":"list","data":[...]}，且 Extra 字段平铺。
func TestCatalogResponseShape(t *testing.T) {
	fake := newCatalogFake(t, catalogRichBody)
	c := NewCatalog(time.Minute)
	if _, err := c.Fetch(context.Background(), catalogTestPool(t),
		catalogTestIdentity("tok"), catalogTestTurn(), fake.base()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	var payload struct {
		Object string           `json:"object"`
		Data   []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(c.Response(), &payload); err != nil {
		t.Fatalf("Response JSON 非法: %v", err)
	}
	if payload.Object != "list" {
		t.Fatalf("object = %q，期望 list", payload.Object)
	}
	if len(payload.Data) != 2 {
		t.Fatalf("data 长度 = %d，期望 2", len(payload.Data))
	}
	item := payload.Data[0]
	if item["id"] != "claude-sonnet-4.5" {
		t.Fatalf("id 不符: %v", item["id"])
	}
	if _, ok := item["Extra"]; ok {
		t.Fatalf("Extra 不应出现在输出里: %v", item)
	}
	if got, ok := item["context_length"]; !ok || got != float64(200000) {
		t.Fatalf("context_length 没有平铺输出: %v", item)
	}
	caps, ok := item["capabilities"].(map[string]any)
	if !ok || caps["vision"] != true {
		t.Fatalf("嵌套对象字段丢失: %v", item["capabilities"])
	}
}

// 未拉取过时 Response() 仍给出结构合法、data 为空数组的清单。
func TestCatalogResponseBeforeFetch(t *testing.T) {
	c := NewCatalog(time.Minute)
	raw := string(c.Response())
	if raw != `{"object":"list","data":[]}` {
		t.Fatalf("空目录响应 = %s", raw)
	}
	if c.Cached() != nil {
		t.Fatalf("未拉取时 Cached 应为 nil")
	}
}

// 非 200 回退缓存，并在错误里带上状态码。
func TestCatalogFetchFallsBackToCacheOnHTTPError(t *testing.T) {
	fake := newCatalogFake(t, catalogRichBody)
	c := NewCatalog(2 * time.Millisecond)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok-xyz")
	if _, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base()); err != nil {
		t.Fatalf("首次 Fetch: %v", err)
	}
	fake.set(http.StatusBadGateway, `{"error":"upstream down"}`)
	time.Sleep(10 * time.Millisecond)
	models, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base())
	if err == nil {
		t.Fatalf("非 200 应返回错误")
	}
	if !strings.Contains(err.Error(), "502") {
		t.Fatalf("错误信息缺少状态码: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("应回退到缓存 2 条，实际 %d 条", len(models))
	}
	if models[0].ID != "claude-sonnet-4.5" {
		t.Fatalf("回退内容不符: %+v", models[0])
	}
	if fake.hits.Load() != 2 {
		t.Fatalf("上游命中 %d 次，期望 2", fake.hits.Load())
	}
}

// TTL 过期后重新拉取，未过期时不再打上游。
func TestCatalogFetchTTLExpiry(t *testing.T) {
	fake := newCatalogFake(t, `{"data":[{"id":"first-model"}]}`)
	c := NewCatalog(40 * time.Millisecond)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok")

	if models, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base()); err != nil || len(models) != 1 {
		t.Fatalf("首次 Fetch: %v / %d", err, len(models))
	}
	if models, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base()); err != nil || models[0].ID != "first-model" {
		t.Fatalf("二次 Fetch 应命中缓存: %v", err)
	}
	if hits := fake.hits.Load(); hits != 1 {
		t.Fatalf("TTL 内命中上游 %d 次，期望 1", hits)
	}

	fake.set(http.StatusOK, `{"data":[{"id":"second-model"}]}`)
	time.Sleep(80 * time.Millisecond)
	if c.Cached() != nil {
		t.Fatalf("TTL 过期后 Cached 应返回 nil")
	}
	models, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base())
	if err != nil {
		t.Fatalf("过期后 Fetch: %v", err)
	}
	if len(models) != 1 || models[0].ID != "second-model" {
		t.Fatalf("过期后应重新拉取，实际 %+v", models)
	}
	if hits := fake.hits.Load(); hits != 2 {
		t.Fatalf("上游命中 %d 次，期望 2", hits)
	}
}

// 并发 Fetch 只打一次上游。
func TestCatalogFetchConcurrentSingleFlight(t *testing.T) {
	fake := newCatalogFake(t, catalogRichBody)
	fake.setDelay(120 * time.Millisecond)
	c := NewCatalog(time.Minute)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok")
	base := fake.base()

	const callers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([][]Model, callers)
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = c.Fetch(context.Background(), pool, ident, catalogTestTurn(), base)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("第 %d 个调用失败: %v", i, errs[i])
		}
		if len(results[i]) != 2 {
			t.Fatalf("第 %d 个调用拿到 %d 条，期望 2", i, len(results[i]))
		}
	}
	if hits := fake.hits.Load(); hits != 1 {
		t.Fatalf("并发下上游命中 %d 次，期望 1", hits)
	}
}

// 错误信息里绝不能出现 token。
func TestCatalogErrorDoesNotLeakToken(t *testing.T) {
	const token = "ck_super_secret_token_value"
	fake := newCatalogFake(t, `{"error":"invalid credential `+token+`"}`)
	fake.set(http.StatusUnauthorized, `{"error":"invalid credential `+token+`"}`)
	c := NewCatalog(time.Minute)
	_, err := c.Fetch(context.Background(), catalogTestPool(t), catalogTestIdentity(token), catalogTestTurn(), fake.base())
	if err == nil {
		t.Fatalf("401 应返回错误")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("错误信息泄露 token: %v", err)
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("错误信息缺少状态码: %v", err)
	}
	if !strings.Contains(err.Error(), catalogRedacted) {
		t.Fatalf("错误信息未标注脱敏: %v", err)
	}
}

// base 分键隔离：不同上游的缓存与命中互不干扰。
func TestCatalogBaseIsolation(t *testing.T) {
	first := newCatalogFake(t, `{"data":[{"id":"model-one"}]}`)
	second := newCatalogFake(t, `{"data":[{"id":"model-two"}]}`)
	c := NewCatalog(time.Minute)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok")

	one, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), first.base())
	if err != nil || one[0].ID != "model-one" {
		t.Fatalf("拉取第一个上游: %v / %+v", err, one)
	}
	two, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), second.base())
	if err != nil || two[0].ID != "model-two" {
		t.Fatalf("拉取第二个上游: %v / %+v", err, two)
	}
	// 回到第一个 base 应命中它自己的缓存，而不是覆盖后的清单。
	again, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), first.base())
	if err != nil || again[0].ID != "model-one" {
		t.Fatalf("第一个上游缓存被污染: %v / %+v", err, again)
	}
	if hits := first.hits.Load(); hits != 1 {
		t.Fatalf("第一个上游命中 %d 次，期望 1", hits)
	}
	if hits := second.hits.Load(); hits != 1 {
		t.Fatalf("第二个上游命中 %d 次，期望 1", hits)
	}
	if cached := c.Cached(); len(cached) != 1 || cached[0].ID != "model-one" {
		t.Fatalf("Cached 应反映最近一次成功拉取: %+v", cached)
	}
}

// MarshalJSON 把 Extra 平铺，不出现嵌套 extra。
func TestCatalogMarshalJSONFlattensExtra(t *testing.T) {
	model := Model{
		ID:      "m1",
		Created: 1700000001,
		OwnedBy: "workbuddy",
		Extra: map[string]json.RawMessage{
			"context_length": json.RawMessage(`200000`),
			"architecture":   json.RawMessage(`{"modality":"text->text"}`),
		},
	}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	out := decodeCatalogModel(t, raw)
	if _, ok := out["Extra"]; ok {
		t.Fatalf("出现了嵌套 Extra: %s", raw)
	}
	if out["id"] != "m1" || out["object"] != "model" || out["owned_by"] != "workbuddy" {
		t.Fatalf("已知字段不符: %s", raw)
	}
	if out["created"] != float64(1700000001) {
		t.Fatalf("created 不符: %s", raw)
	}
	if out["context_length"] != float64(200000) {
		t.Fatalf("context_length 未平铺: %s", raw)
	}
	arch, ok := out["architecture"].(map[string]any)
	if !ok || arch["modality"] != "text->text" {
		t.Fatalf("嵌套字段丢失: %s", raw)
	}
	// 同一份输出里键不重复：id 只出现一次。
	if count := strings.Count(string(raw), `"id"`); count != 1 {
		t.Fatalf("id 键出现 %d 次: %s", count, raw)
	}
}

// Extra 里非法 JSON 必须报错而不是输出坏 JSON。
func TestCatalogMarshalJSONRejectsInvalidExtra(t *testing.T) {
	model := Model{ID: "m1", Extra: map[string]json.RawMessage{"bad": json.RawMessage(`{`)}}
	if _, err := json.Marshal(model); err == nil {
		t.Fatalf("非法 Extra 应返回错误")
	}
}

// 空 data：成功、返回空清单，Response 里 data 是空数组而不是 null。
func TestCatalogFetchEmptyData(t *testing.T) {
	fake := newCatalogFake(t, `{"object":"list","data":[]}`)
	c := NewCatalog(time.Minute)
	models, err := c.Fetch(context.Background(), catalogTestPool(t),
		catalogTestIdentity("tok"), catalogTestTurn(), fake.base())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("空 data 应得到 0 条，实际 %d 条", len(models))
	}
	if cached := c.Cached(); cached == nil || len(cached) != 0 {
		t.Fatalf("空清单也应被缓存: %v", cached)
	}
	if got := string(c.Response()); got != `{"object":"list","data":[]}` {
		t.Fatalf("空清单响应 = %s", got)
	}
}

// 非法 JSON：返回错误且不污染缓存。
func TestCatalogFetchInvalidJSON(t *testing.T) {
	fake := newCatalogFake(t, `not-json`)
	c := NewCatalog(time.Minute)
	models, err := c.Fetch(context.Background(), catalogTestPool(t),
		catalogTestIdentity("tok"), catalogTestTurn(), fake.base())
	if err == nil {
		t.Fatalf("非法 JSON 应返回错误")
	}
	if !strings.Contains(err.Error(), "解析模型目录失败") {
		t.Fatalf("错误信息不明确: %v", err)
	}
	if models != nil {
		t.Fatalf("失败时无缓存应返回 nil，实际 %+v", models)
	}
	if c.Cached() != nil {
		t.Fatalf("失败不应写入缓存")
	}
}

// 缺少 data 数组（只有 object 或 data 为 null）也要报错。
func TestCatalogFetchMissingData(t *testing.T) {
	for _, body := range []string{`{"object":"list"}`, `{"object":"list","data":null}`} {
		fake := newCatalogFake(t, body)
		c := NewCatalog(time.Minute)
		if _, err := c.Fetch(context.Background(), catalogTestPool(t),
			catalogTestIdentity("tok"), catalogTestTurn(), fake.base()); err == nil {
			t.Fatalf("缺少 data 应报错: %s", body)
		}
	}
}

// 条目结构非法（非对象 / 缺 id）时报错。
func TestCatalogFetchRejectsBadEntry(t *testing.T) {
	for _, body := range []string{`{"data":["text"]}`, `{"data":[{"object":"model"}]}`} {
		fake := newCatalogFake(t, body)
		c := NewCatalog(time.Minute)
		if _, err := c.Fetch(context.Background(), catalogTestPool(t),
			catalogTestIdentity("tok"), catalogTestTurn(), fake.base()); err == nil {
			t.Fatalf("非法条目应报错: %s", body)
		}
	}
}

// Invalidate 清空缓存，之后必须重新打上游。
func TestCatalogInvalidate(t *testing.T) {
	fake := newCatalogFake(t, `{"data":[{"id":"m1"}]}`)
	c := NewCatalog(time.Minute)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok")
	if _, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if c.Cached() == nil {
		t.Fatalf("Fetch 后应有缓存")
	}
	c.Invalidate()
	if c.Cached() != nil {
		t.Fatalf("Invalidate 后 Cached 应为 nil")
	}
	if got := string(c.Response()); got != `{"object":"list","data":[]}` {
		t.Fatalf("Invalidate 后 Response = %s", got)
	}
	if _, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base()); err != nil {
		t.Fatalf("再次 Fetch: %v", err)
	}
	if hits := fake.hits.Load(); hits != 2 {
		t.Fatalf("Invalidate 后应重新打上游，命中 %d 次", hits)
	}
}

// Cached/Fetch 返回副本：调用方改动不会写回缓存。
func TestCatalogReturnsCopies(t *testing.T) {
	fake := newCatalogFake(t, catalogRichBody)
	c := NewCatalog(time.Minute)
	ident := catalogTestIdentity("tok")
	pool := catalogTestPool(t)
	models, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	models[0].ID = "tampered"
	models[0].Extra["context_length"] = json.RawMessage(`1`)
	again, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base())
	if err != nil {
		t.Fatalf("再次 Fetch: %v", err)
	}
	if again[0].ID != "claude-sonnet-4.5" {
		t.Fatalf("缓存被调用方篡改: %+v", again[0])
	}
	if got := string(again[0].Extra["context_length"]); got != "200000" {
		t.Fatalf("Extra 被调用方篡改: %s", got)
	}
	cached := c.Cached()
	cached[0].ID = "tampered-2"
	if c.Cached()[0].ID != "claude-sonnet-4.5" {
		t.Fatalf("Cached 未返回副本")
	}
}

// base 校验：空值与非法 scheme 直接拒绝，不打上游；结尾斜杠可接受。
func TestCatalogBaseValidation(t *testing.T) {
	c := NewCatalog(time.Minute)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok")
	for _, base := range []string{"", "   ", "ftp://example.com", "example.com"} {
		if _, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), base); err == nil {
			t.Fatalf("非法 base %q 应报错", base)
		}
	}
	fake := newCatalogFake(t, `{"data":[{"id":"m1"}]}`)
	if _, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), fake.base()+"/"); err != nil {
		t.Fatalf("带结尾斜杠的 base 应可用: %v", err)
	}
	if path := fake.lastPath(); path != "/v1/models" {
		t.Fatalf("带结尾斜杠时路径 = %q，期望 /v1/models", path)
	}
}

// 缺少连接池时直接报错。
func TestCatalogFetchWithoutPool(t *testing.T) {
	c := NewCatalog(time.Minute)
	if _, err := c.Fetch(context.Background(), nil, catalogTestIdentity("tok"),
		catalogTestTurn(), "https://example.com"); err == nil {
		t.Fatalf("缺少连接池应报错")
	}
}

// NewCatalog 的 TTL 兜底：0 与负值都落到默认 300 秒。
func TestNewCatalogDefaultTTL(t *testing.T) {
	for _, ttl := range []time.Duration{0, -time.Second} {
		if got := NewCatalog(ttl).ttl; got != catalogDefaultTTL {
			t.Fatalf("TTL = %v，期望 %v", got, catalogDefaultTTL)
		}
	}
	if got := NewCatalog(42 * time.Second).ttl; got != 42*time.Second {
		t.Fatalf("显式 TTL 被改写: %v", got)
	}
}

// 上游取消/超时：等待者在自己 ctx 仍有效时会重试一次拿到结果。
func TestCatalogWaiterRetriesAfterLeaderCancel(t *testing.T) {
	fake := newCatalogFake(t, `{"data":[{"id":"m1"}]}`)
	fake.setDelay(80 * time.Millisecond)
	c := NewCatalog(time.Minute)
	pool := catalogTestPool(t)
	ident := catalogTestIdentity("tok")
	base := fake.base()

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := c.Fetch(leaderCtx, pool, ident, catalogTestTurn(), base)
		leaderErr <- err
	}()
	// 等领航者先把请求发出去（命中计数变化即说明已进入上游）。
	deadline := time.Now().Add(2 * time.Second)
	for fake.hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancelLeader()

	models, err := c.Fetch(context.Background(), pool, ident, catalogTestTurn(), base)
	if err != nil {
		t.Fatalf("等待者重试后仍失败: %v", err)
	}
	if len(models) != 1 || models[0].ID != "m1" {
		t.Fatalf("等待者结果不符: %+v", models)
	}
	if got := <-leaderErr; got == nil {
		t.Fatalf("被取消的领航者应返回错误")
	}
	if hits := fake.hits.Load(); hits > 2 {
		t.Fatalf("上游命中 %d 次，期望不超过 2", hits)
	}
}
