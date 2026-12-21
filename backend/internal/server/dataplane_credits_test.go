package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

const creditsTestRoot = "/tmp/muxpool2api-dev-data" //nolint:gosec // G101: 测试数据根目录，不是凭据

// newCreditsTestPlane 只在 /tmp/muxpool2api-dev-data/m3-* 下创建测试数据。
func newCreditsTestPlane(t *testing.T, upstream string, docs ...string) (*DataPlane, string) {
	t.Helper()
	if err := os.MkdirAll(creditsTestRoot, 0o750); err != nil {
		t.Fatalf("创建测试根目录失败: %v", err)
	}
	dir, err := os.MkdirTemp(creditsTestRoot, "m3-credits-")
	if err != nil {
		t.Fatalf("创建测试临时目录失败: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	accountsDir := filepath.Join(dir, "accounts")
	usageDir := filepath.Join(dir, "usage")
	for _, path := range []string{accountsDir, usageDir} {
		if err := os.MkdirAll(path, 0o750); err != nil {
			t.Fatalf("创建目录 %s 失败: %v", path, err)
		}
	}
	for i, raw := range docs {
		path := filepath.Join(accountsDir, fmt.Sprintf("acc%d.json", i))
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatalf("写入账号失败: %v", err)
		}
	}
	cfg := &config.Config{AccountsDir: accountsDir, UsageDir: usageDir}
	pool := core.NewPool(accountsDir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{}))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), core.OpenSettings(accountsDir), core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	dp.upstreamOverride = upstream
	t.Cleanup(dp.Close)
	t.Setenv("MUXPOOL2API_CREDITS_SWEEP_GAP_MS", "0")
	token := dp.sessions.Create()
	if token == "" {
		t.Fatal("创建面板会话失败")
	}
	return dp, token
}

func creditsTestAccountDoc(uid, token string, credits any, group string) string {
	doc := map[string]any{
		"uid": uid, "nickname": "nick-" + uid, "realm": "intl",
		"accessToken": token, "enabled": true, "product": "workbuddy",
	}
	if credits != nil {
		doc["credits"] = credits
	}
	if group != "" {
		doc["group"] = group
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func creditsTestCall(t *testing.T, dp *DataPlane, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("%s %s 未被数据面接管", method, path)
	}
	return rec
}

func creditsTestMustStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("状态码 = %d, 期望 %d, body=%s", rec.Code, want, rec.Body.String())
	}
}

func creditsTestDecode(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("解析响应 JSON 失败: %v, body=%s", err, rec.Body.String())
	}
}

// creditsMockUpstream 模拟积分与配额探针上游，记录账号与 Authorization 的对应关系。
type creditsMockUpstream struct {
	server *httptest.Server
	mu     sync.Mutex
	auth   map[string]string
	hits   map[string]int
	total  int
}

func newCreditsMockUpstream(t *testing.T) *creditsMockUpstream {
	t.Helper()
	mock := &creditsMockUpstream{auth: map[string]string{}, hits: map[string]int{}}
	mock.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mock.mu.Lock()
		uid := r.Header.Get("X-User-Id")
		mock.auth[uid] = r.Header.Get("Authorization")
		mock.hits[uid]++
		mock.total++
		mock.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/get-user-resource") {
			_, _ = io.WriteString(w, `{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"mock","CycleCapacitySize":100,"CycleCapacityRemain":70,"CycleCapacityUsed":30}]}}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
	}))
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *creditsMockUpstream) snapshot() (map[string]string, map[string]int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	auth := make(map[string]string, len(m.auth))
	for k, v := range m.auth {
		auth[k] = v
	}
	hits := make(map[string]int, len(m.hits))
	for k, v := range m.hits {
		hits[k] = v
	}
	return auth, hits, m.total
}

func TestCreditsPathSet(t *testing.T) {
	for _, path := range []string{
		"/accounts/credits", "/accounts/credits/fetch", "/accounts/credits/detail",
		"/accounts/credits/grants", "/quota-scan/run",
	} {
		if !isCreditsPath(path) {
			t.Errorf("isCreditsPath(%q) = false, 期望 true", path)
		}
	}
	for _, path := range []string{"/accounts/credits/", "/accounts/credits/other", "/quota-scan", "/quota-scan/run/x", "/accounts"} {
		if isCreditsPath(path) {
			t.Errorf("isCreditsPath(%q) = true, 期望 false", path)
		}
	}
}

func TestCreditsRoutePanelAuthAndMethods(t *testing.T) {
	dp, token := newCreditsTestPlane(t, "", creditsTestAccountDoc("u1", "t1", nil, ""))

	valid := []struct{ method, path string }{
		{http.MethodGet, "/accounts/credits"}, {http.MethodPost, "/accounts/credits"},
		{http.MethodPost, "/accounts/credits/fetch"}, {http.MethodGet, "/accounts/credits/detail"},
		{http.MethodPost, "/accounts/credits/detail"}, {http.MethodGet, "/accounts/credits/grants"},
		{http.MethodPost, "/quota-scan/run"},
	}
	for _, tc := range valid {
		rec := creditsTestCall(t, dp, "", tc.method, tc.path, "")
		creditsTestMustStatus(t, rec, http.StatusUnauthorized)
		if !strings.Contains(rec.Body.String(), "panel password required") {
			t.Errorf("%s %s 未在鉴权处拒绝: %s", tc.method, tc.path, rec.Body.String())
		}
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/accounts/credits"}, {http.MethodDelete, "/accounts/credits"},
		{http.MethodGet, "/accounts/credits/fetch"}, {http.MethodPost, "/accounts/credits/grants"},
		{http.MethodGet, "/quota-scan/run"},
	} {
		rec := creditsTestCall(t, dp, token, tc.method, tc.path, "")
		creditsTestMustStatus(t, rec, http.StatusNotFound)
		var got struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		creditsTestDecode(t, rec, &got)
		if got.Error.Type != "invalid_request_error" || got.Error.Message != "not found" {
			t.Errorf("%s %s 错误体 = %+v", tc.method, tc.path, got.Error)
		}
	}
}

func TestCreditsGetAllSweepsSavesAndIsolatesAccounts(t *testing.T) {
	mock := newCreditsMockUpstream(t)
	dp, token := newCreditsTestPlane(t, mock.server.URL,
		creditsTestAccountDoc("u1", "token-one", nil, "alpha"),
		creditsTestAccountDoc("u2", "token-two", nil, "beta"))
	rec := creditsTestCall(t, dp, token, http.MethodGet, "/accounts/credits", "")
	creditsTestMustStatus(t, rec, http.StatusOK)
	var got struct {
		Accounts []map[string]any `json:"accounts"`
		Busy     bool             `json:"busy"`
	}
	creditsTestDecode(t, rec, &got)
	if got.Busy || len(got.Accounts) != 2 {
		t.Fatalf("GET /accounts/credits = busy:%v accounts:%d", got.Busy, len(got.Accounts))
	}
	for _, view := range got.Accounts {
		credits, _ := view["credits"].(map[string]any)
		if credits == nil {
			t.Errorf("账号视图缺少 credits 字典: %v", view)
		}
		if _, ok := view["tier"]; !ok {
			t.Errorf("账号视图缺少 tier: %v", view)
		}
	}
	auth, hits, _ := mock.snapshot()
	if auth["u1"] != "Bearer token-one" || auth["u2"] != "Bearer token-two" {
		t.Fatalf("账号上游鉴权串台: %v", auth)
	}
	if hits["u1"] == 0 || hits["u2"] == 0 {
		t.Fatalf("不是每个账号都执行了积分刷新: %v", hits)
	}

	reloaded := core.NewPool(dp.cfg.AccountsDir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重新加载账号池失败: %v", err)
	}
	if len(reloaded.Accounts()) != 2 {
		t.Fatalf("重载账号数 = %d", len(reloaded.Accounts()))
	}
	for _, account := range reloaded.Accounts() {
		if _, ok := account.Credits.(map[string]any); !ok {
			t.Errorf("账号 %s 的刷新积分未原子落盘: %T", account.UID, account.Credits)
		}
	}
	accounts := dp.pool.Accounts()
	opts1 := dp.creditsFetchOptions(accounts[0])
	opts2 := dp.creditsFetchOptions(accounts[1])
	if opts1.Client == nil || opts2.Client == nil || opts1.Client == opts2.Client {
		t.Fatal("不同账号必须使用各自 netx 连接池的 HTTP 客户端")
	}
	// 同一 uid 换了凭据也必须是不同客户端（credential digest 参与池键）。
	raw, err := json.Marshal(accounts[0].ToMap())
	if err != nil {
		t.Fatalf("编码账号失败: %v", err)
	}
	clone, err := core.AccountFromJSON(raw)
	if err != nil {
		t.Fatalf("复制账号失败: %v", err)
	}
	clone.AccessToken = "token-one-rotated"
	if optsClone := dp.creditsFetchOptions(clone); optsClone.Client == opts1.Client {
		t.Fatal("同 uid 更换凭据后仍复用了旧客户端")
	}
}

func TestCreditsDetailRefreshAndFallbackSemantics(t *testing.T) {
	mock := newCreditsMockUpstream(t)
	credits := map[string]any{"remain": 4.0, "used": 1.0, "size": 5.0,
		"packages": []any{map[string]any{"name": "seed"}}}
	dp, token := newCreditsTestPlane(t, mock.server.URL, creditsTestAccountDoc("u1", "t1", credits, ""))

	type detail struct {
		OK      bool           `json:"ok"`
		UID     string         `json:"uid"`
		Error   string         `json:"error"`
		Credits map[string]any `json:"credits"`
	}
	call := func(method, path, body string) detail {
		t.Helper()
		rec := creditsTestCall(t, dp, token, method, path, body)
		creditsTestMustStatus(t, rec, http.StatusOK)
		var got detail
		creditsTestDecode(t, rec, &got)
		return got
	}

	got := call(http.MethodGet, "/accounts/credits/detail?uid=u1", "")
	if !got.OK || got.UID != "u1" || got.Credits == nil {
		t.Fatalf("GET detail 未返回缓存积分: %+v", got)
	}
	if _, _, total := mock.snapshot(); total != 0 {
		t.Fatalf("无 refresh 的 detail 不应访问上游, 请求数=%d", total)
	}
	got = call(http.MethodGet, "/accounts/credits/detail?uid=missing", "")
	if !got.OK || got.UID != "u1" {
		t.Fatalf("GET detail 的账号不存在时应回退到首个账号: %+v", got)
	}
	got = call(http.MethodGet, "/accounts/credits/detail?uid=u1&refresh=TRUE", "")
	if !got.OK {
		t.Fatalf("refresh 只有小写 1/true/yes 才生效: %+v", got)
	}
	if _, _, total := mock.snapshot(); total != 0 {
		t.Fatalf("refresh=TRUE 不应触发 fetch, 请求数=%d", total)
	}
	got = call(http.MethodGet, "/accounts/credits/detail?uid=u1&refresh=yes", "")
	if !got.OK {
		t.Fatalf("refresh=yes 后 detail 失败: %+v", got)
	}
	_, _, afterGetRefresh := mock.snapshot()
	if afterGetRefresh == 0 {
		t.Fatal("refresh=yes 应访问上游")
	}

	got = call(http.MethodPost, "/accounts/credits/detail", `{"uid":"missing"}`)
	if got.OK || got.Error != "未找到指定账号" {
		t.Fatalf("POST detail 对不存在 uid 不应回退首个账号: %+v", got)
	}
	got = call(http.MethodPost, "/accounts/credits/detail", `{"uid":"u1","refresh":false}`)
	if !got.OK {
		t.Fatalf("POST detail refresh=false 读取缓存失败: %+v", got)
	}
	_, _, beforeDefault := mock.snapshot()
	got = call(http.MethodPost, "/accounts/credits/detail", `{"uid":"u1"}`)
	if !got.OK {
		t.Fatalf("POST detail 默认应刷新: %+v", got)
	}
	_, _, afterDefault := mock.snapshot()
	if afterDefault <= beforeDefault {
		t.Fatal("POST detail 未指定 refresh 时默认必须为 true")
	}
}

func TestCreditsFetchValidationSelectionAndBusy(t *testing.T) {
	mock := newCreditsMockUpstream(t)
	dp, token := newCreditsTestPlane(t, mock.server.URL,
		creditsTestAccountDoc("u1", "t1", nil, "alpha"),
		creditsTestAccountDoc("u2", "t2", nil, "beta"),
		creditsTestAccountDoc("u3", "t3", nil, "alpha"))

	rec := creditsTestCall(t, dp, token, http.MethodPost, "/accounts/credits/fetch", `{"uids":"u1"}`)
	creditsTestMustStatus(t, rec, http.StatusBadRequest)

	type fetchBody struct {
		Results  []map[string]any `json:"results"`
		Accounts []map[string]any `json:"accounts"`
		Busy     bool             `json:"busy"`
	}
	fetch := func(body string) fetchBody {
		t.Helper()
		rec := creditsTestCall(t, dp, token, http.MethodPost, "/accounts/credits/fetch", body)
		creditsTestMustStatus(t, rec, http.StatusOK)
		var got fetchBody
		creditsTestDecode(t, rec, &got)
		return got
	}

	got := fetch(`{"uids":[]}`)
	if len(got.Results) != 0 || len(got.Accounts) != 3 {
		t.Fatalf("uids=[] 应选择空集: %+v", got)
	}
	if _, _, total := mock.snapshot(); total != 0 {
		t.Fatalf("uids=[] 不应访问上游, 请求数=%d", total)
	}
	got = fetch(`{"uid":"u1"}`)
	if len(got.Results) != 1 || got.Results[0]["uid"] != "u1" {
		t.Fatalf("单账号 fetch 结果不对: %+v", got.Results)
	}
	_, hits, beforeBusy := mock.snapshot()
	if hits["u1"] == 0 || hits["u2"] != 0 || hits["u3"] != 0 {
		t.Fatalf("uid 选择没有隔离: %v", hits)
	}

	previous := creditsSweepRunning.Swap(true)
	got = fetch(`{"uids":["u1","u3"]}`)
	creditsSweepRunning.Store(previous)
	if !got.Busy || len(got.Results) != 0 || len(got.Accounts) != 3 {
		t.Fatalf("busy 时多账号 sweep 应跳过: %+v", got)
	}
	if _, _, afterBusy := mock.snapshot(); afterBusy != beforeBusy {
		t.Fatalf("busy 时不应访问上游: before=%d after=%d", beforeBusy, afterBusy)
	}

	got = fetch(`{"group":"alpha"}`)
	if len(got.Results) != 2 {
		t.Fatalf("group=alpha 应筛出 2 个账号: %+v", got.Results)
	}
	uids := []string{fmt.Sprint(got.Results[0]["uid"]), fmt.Sprint(got.Results[1]["uid"])}
	sort.Strings(uids)
	if strings.Join(uids, ",") != "u1,u3" {
		t.Fatalf("group=alpha 结果 = %v", uids)
	}
}

func TestQuotaScanRunRouteWritesStateAtomically(t *testing.T) {
	mock := newCreditsMockUpstream(t)
	dp, token := newCreditsTestPlane(t, mock.server.URL, creditsTestAccountDoc("u1", "t1", nil, ""))
	if err := os.WriteFile(filepath.Join(dp.cfg.AccountsDir, "settings.json"), []byte(`{"quota_scan_models":["m1"]}`), 0o600); err != nil {
		t.Fatalf("写 settings.json 失败: %v", err)
	}
	now := time.Unix(1_760_000_000, 0)
	dp.now = func() time.Time { return now }

	rec := creditsTestCall(t, dp, token, http.MethodPost, "/quota-scan/run", "")
	creditsTestMustStatus(t, rec, http.StatusOK)
	var got struct {
		OK   bool   `json:"ok"`
		Sent int    `json:"sent"`
		Msg  string `json:"msg"`
	}
	creditsTestDecode(t, rec, &got)
	if !got.OK || got.Sent != 1 || got.Msg == "" {
		t.Fatalf("POST /quota-scan/run 响应 = %+v", got)
	}
	_, hits, _ := mock.snapshot()
	if hits["u1"] != 1 {
		t.Fatalf("配额探针请求数 = %d, 期望 1 (%v)", hits["u1"], hits)
	}

	raw, err := os.ReadFile(filepath.Join(dp.cfg.AccountsDir, "quota_scan.json"))
	if err != nil {
		t.Fatalf("读取 quota_scan.json 失败: %v", err)
	}
	var state struct {
		Version       int              `json:"version"`
		IntervalHours float64          `json:"interval_hours"`
		Scans         []map[string]any `json:"scans"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("解析 quota_scan.json 失败: %v", err)
	}
	if state.Version != 1 || state.IntervalHours != 6 || len(state.Scans) != 1 {
		t.Fatalf("quota_scan.json 形态不对: %s", raw)
	}
	if state.Scans[0]["uid"] != "u1" || state.Scans[0]["model"] != "m1" || state.Scans[0]["last_result"] != "ok" {
		t.Fatalf("quota_scan.json 扫描行不对: %v", state.Scans[0])
	}
	if state.Scans[0]["last_scan"] != float64(now.Unix()) {
		t.Fatalf("quota_scan.json last_scan = %v", state.Scans[0]["last_scan"])
	}
	entries, err := os.ReadDir(dp.cfg.AccountsDir)
	if err != nil {
		t.Fatalf("读取 accounts 目录失败: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pricing-") {
			t.Errorf("原子写临时文件未清理: %s", entry.Name())
		}
	}
}
