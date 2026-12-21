package codearts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"muxpool2api/backend/internal/netx"
)

// writeTestAccount 在 accountsDir/codearts 下写一份与 Python 同格式的账号文件，
// 并在 settings.json 的 codearts 段打开出口。
func writeTestAccount(t *testing.T, dir, uid string) {
	t.Helper()
	if _, err := SaveConfig(dir, map[string]any{"enabled": true, "timeout_seconds": 5.0}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	folder := AccountsPath(dir)
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	doc := map[string]any{
		"user_id":            uid,
		"user_name":          "昵称-" + uid,
		"cloud_dragon_token": "ct-" + uid,
		"access_key_id":      "AK" + uid,
		"secret_access_key":  "SK" + uid,
		"security_token":     "ST" + uid,
		"expiration":         time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"refresh_token":      "rt-" + uid,
		"client_id":          ClientID,
		"dpop_private_key":   "",
		"updated_at":         time.Now().Unix(),
	}
	if err := atomicWriteJSON(filepath.Join(folder, authFilename(uid)), doc); err != nil {
		t.Fatalf("写账号: %v", err)
	}
}

func newTestService(t *testing.T, upstream string) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	svc := For(dir, netx.NewRegistry())
	svc.EP = Endpoints{
		SnapHost:    upstream,
		SnapManager: upstream,
		PortalHost:  upstream,
		STSHost:     upstream,
		BenefitHost: upstream,
	}
	svc.Now = time.Now
	t.Cleanup(svc.ResetCaches)
	return svc, dir
}

// TestConfigRoundTripAndMasked 验证 settings.json "codearts" 段读写与 masked 视图。
func TestConfigRoundTripAndMasked(t *testing.T) {
	dir := t.TempDir()
	cfg, err := SaveConfig(dir, map[string]any{"enabled": true, "max_concurrent": 3})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if !cfg.Enabled || cfg.MaxConcurrent != 3 {
		t.Fatalf("SaveConfig 返回值 = %+v", cfg)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json")) //nolint:gosec // 测试用固定文件名
	if err != nil {
		t.Fatalf("读 settings.json: %v", err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("settings.json 非法: %v", err)
	}
	section, ok := top["codearts"].(map[string]any)
	if !ok {
		t.Fatalf("settings.json 缺少 codearts 段: %s", raw)
	}
	if section["enabled"] != true {
		t.Fatalf("codearts.enabled = %v", section["enabled"])
	}
	if _, ok := section["timeout_seconds"]; !ok {
		t.Fatalf("codearts 段缺少 timeout_seconds: %v", section)
	}
	got := LoadConfig(dir)
	if !got.Enabled || got.MaxConcurrent != 3 || got.TimeoutSeconds != 30 {
		t.Fatalf("LoadConfig = %+v", got)
	}
	view := MaskedConfig(dir)
	if view["configured"] != true || view["enabled"] != true {
		t.Fatalf("MaskedConfig = %v", view)
	}
	if _, has := view["accounts"]; !has {
		t.Fatalf("MaskedConfig 缺少 accounts: %v", view)
	}
	if !ConfiguredConfig(got) {
		t.Fatal("ConfiguredConfig 应为 true")
	}
	// 未知键被忽略，不写进 settings。
	cfg2, err := SaveConfig(dir, map[string]any{"enabled": false, "bogus": "x"})
	if err != nil {
		t.Fatalf("SaveConfig 2: %v", err)
	}
	if cfg2.Enabled {
		t.Fatal("enabled 应为 false")
	}
}

// TestBuildChatBodyAllowList 验证请求体白名单、developer→system、内容展平与默认值。
func TestBuildChatBodyAllowList(t *testing.T) {
	payload := map[string]any{
		"model": "GLM-5.2",
		"messages": []any{
			map[string]any{"role": "developer", "content": "be brief"},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "hello"},
				map[string]any{"type": "text", "text": " world"},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "see"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.invalid/a.png"}},
			}},
		},
		"stream":     true,
		"store":      true,
		"metadata":   map[string]any{"a": 1},
		"max_tokens": 64,
	}
	body, err := BuildChatBody(payload, "sess-1")
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	if _, ok := body["store"]; ok {
		t.Fatalf("store 不应透传给上游: %v", body)
	}
	if _, ok := body["metadata"]; ok {
		t.Fatalf("metadata 不应透传给上游: %v", body)
	}
	msgs, _ := body["messages"].([]map[string]any)
	if len(msgs) != 3 {
		t.Fatalf("messages 数量 = %d", len(msgs))
	}
	if _, ok := msgs[2]["content"].([]any); !ok {
		t.Fatalf("带图片的 content 应保持 parts 数组，得到 %#v", msgs[2]["content"])
	}
	if msgs[0]["role"] != "system" {
		t.Fatalf("developer 应改成 system，得到 %v", msgs[0]["role"])
	}
	if content, ok := msgs[1]["content"].(string); !ok || !strings.Contains(content, "hello") {
		t.Fatalf("多模态 content 应被展平为字符串，得到 %#v", msgs[1]["content"])
	}
	if body["stream"] != true {
		t.Fatalf("stream 应保留 true")
	}
	if _, ok := body["model"]; !ok {
		t.Fatal("缺少 model")
	}
}

// TestOpenChatStreamFromFakeUpstream 验证 OpenChat 的选号、请求头与 SSE 归一。
func TestOpenChatStreamFromFakeUpstream(t *testing.T) {
	var gotAuth, gotChatID, gotSessionID, gotPath string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPChat {
			http.NotFound(w, r)
			return
		}
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotChatID = r.Header.Get("Chat-Id")
		gotSessionID = r.Header.Get("Session-Id")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"GLM-5.2\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"你好\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"GLM-5.2\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"，世界\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	svc, _ := newTestService(t, upstream.URL)
	body := map[string]any{
		"model":    "GLM-5.2",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}
	res, err := svc.OpenChat(context.Background(), body, "sess-1", nil)
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer res.Stream.Close()
	if res.Account == nil || res.Account.UID != "u1" {
		t.Fatalf("选号结果 = %+v", res.Account)
	}
	if gotPath != EPChat {
		t.Fatalf("上游路径 = %q", gotPath)
	}
	if !strings.Contains(gotAuth, "SDK-HMAC-SHA256") {
		t.Fatalf("缺少华为云签名头: %q", gotAuth)
	}
	if gotChatID == "" || gotSessionID == "" {
		t.Fatalf("缺少 Chat-Id/Session-Id: %q / %q", gotChatID, gotSessionID)
	}
	if gotBody["stream"] != true || gotBody["chat_id"] != gotChatID {
		t.Fatalf("上游请求体 = %v", gotBody)
	}
	var texts []string
	var sawUsage bool
	for {
		chunk, err := res.Stream.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("Next: %v", err)
		}
		if chunk == "[DONE]" {
			break
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(chunk), &parsed); err != nil {
			t.Fatalf("chunk 不是 JSON: %s", chunk)
		}
		if parsed["object"] != "chat.completion.chunk" {
			t.Fatalf("chunk object = %v", parsed["object"])
		}
		if _, ok := parsed["usage"]; ok {
			sawUsage = true
		}
		choices, _ := parsed["choices"].([]any)
		if len(choices) > 0 {
			choice := choices[0].(map[string]any)
			if delta, ok := choice["delta"].(map[string]any); ok {
				if v, ok := delta["content"].(string); ok {
					texts = append(texts, v)
				}
			}
		}
	}
	if joined := strings.Join(texts, ""); joined != "你好，世界" {
		t.Fatalf("拼接内容 = %q", joined)
	}
	if !sawUsage {
		t.Fatal("应收到带 usage 的收尾 chunk")
	}
}

// TestOpenChatPinnedAllowed 验证 allowed 集合会把选号限定在指定账号。
func TestOpenChatPinnedAllowed(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPChat {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	writeTestAccount(t, dir, "u2")
	svc := For(dir, netx.NewRegistry())
	svc.EP = Endpoints{SnapHost: upstream.URL, SnapManager: upstream.URL, PortalHost: upstream.URL, STSHost: upstream.URL, BenefitHost: upstream.URL}
	t.Cleanup(svc.ResetCaches)

	body := map[string]any{"model": "GLM-5.2", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	res, err := svc.OpenChat(context.Background(), body, "", map[string]bool{"u2": true})
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer res.Stream.Close()
	if res.Account.UID != "u2" {
		t.Fatalf("allowed 未生效，选中 %q", res.Account.UID)
	}
}

// TestAccountsDiskCompat 验证账号文件名与字段读写按当前规范。
func TestAccountsDiskCompat(t *testing.T) {
	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	path := filepath.Join(AccountsPath(dir), "codearts-u1.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("账号文件名应为 codearts-<uid>.json: %v", err)
	}
	svc := For(dir, netx.NewRegistry())
	auths := svc.LoadAuths()
	if len(auths) != 1 {
		t.Fatalf("LoadAuths = %d", len(auths))
	}
	if auths[0].str("user_id") != "u1" || auths[0].str("access_key_id") != "AKu1" {
		t.Fatalf("auth 字段 = %v", auths[0])
	}
}

// TestOAuthStartUsesPortalPathAndMatchingPort 验证授权地址包含 /portal/authorize，
// 且当主网关端口 < 10000 时临时回调端口 >= 10000 并与 auth_url 中的 port 参数一致。
func TestOAuthStartUsesPortalPathAndMatchingPort(t *testing.T) {
	svc := For(t.TempDir(), netx.NewRegistry())
	res, err := svc.OAuthStart(8790)
	if err != nil {
		t.Fatalf("OAuthStart: %v", err)
	}
	sid := str(res["session_id"])
	if sess := svc.findSession(sid); sess != nil {
		defer sess.closeListener()
	}
	authURL := str(res["auth_url"])
	if !strings.HasPrefix(authURL, "https://codearts.huaweicloud.com/portal/authorize?") {
		t.Fatalf("auth_url 缺少 /portal/authorize: %q", authURL)
	}
	cbPort, _ := res["callback_port"].(int)
	if cbPort < 10000 {
		t.Fatalf("callback_port 应 >= 10000，实际 %d", cbPort)
	}
	if !strings.Contains(authURL, "port="+itoa(cbPort)) {
		t.Fatalf("auth_url 中的 port 参数与实际回调端口 %d 不一致: %q", cbPort, authURL)
	}

	// 模拟轮询先一步完成后，延迟关闭期间浏览器回调仍应收到 200 成功页而不是 ERR_CONNECTION_REFUSED。
	sess := svc.findSession(sid)
	sess.Status = "done"
	sess.closeListenerLater(15 * time.Second)
	resp, err := http.Get("http://127.0.0.1:" + itoa(cbPort) + RedirectPath)
	if err != nil {
		t.Fatalf("延迟关闭期间回调请求失败: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "登录成功") {
		t.Fatalf("期望 200 成功页，实际 status=%d body=%q", resp.StatusCode, string(body))
	}
}

// TestFetchAccountInfoParsesMetricsArrayAndPackage 验证华为云真实响应结构：
// package 为嵌套对象，metrics 为数组且按 usageTotalPackageCredit 等名称匹配。
func TestFetchAccountInfoParsesMetricsArrayAndPackage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPPackageInfo {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"package": {
				"is_credit_package": true,
				"spec_code": "free",
				"package_name_cn": "个人免费版",
				"status": "ACTIVE"
			},
			"start_date": "2026-12-01",
			"end_date": "2026-12-31",
			"metrics": [
				{
					"name": "usageTotalPackageCredit",
					"package_credit_amount": 4000,
					"package_credit_used": 150.5,
					"package_credit_remain": 3849.5,
					"package_credit_expiring_amount": 50
				}
			]
		}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	svc := For(dir, netx.NewRegistry())
	svc.EP.SnapManager = srv.URL
	acct := svc.GetAccount("u1")
	if acct == nil {
		t.Fatal("测试账号未加载")
	}
	info, err := svc.FetchAccountInfo(acct, 5*time.Second)
	if err != nil {
		t.Fatalf("FetchAccountInfo: %v", err)
	}
	if str(info["package_name"]) != "个人免费版" {
		t.Fatalf("package_name = %q，期望 个人免费版", str(info["package_name"]))
	}
	credits, _ := info["credits"].(map[string]any)
	total, _ := credits["total"].(map[string]any)
	if asFloat(total["amount"]) != 4000 || asFloat(total["remain"]) != 3849.5 || asFloat(total["used"]) != 150.5 {
		t.Fatalf("credits.total 解析错误: %#v", total)
	}
}

// TestOpenChatResolvesDeepSeekFlashToDatedModel 验证客户端传裸名 deepseek-v4.1-flash 时，
// CodeArts 会自动解析到账号目录里最新的带日期变体（如 deepseek-v4.1-flash-1017 或福利模型 deepseek-v4-flash-0731）。
func TestOpenChatResolvesDeepSeekFlashToDatedModel(t *testing.T) {
	cases := []struct {
		name        string
		catalog     []ModelInfo
		wantModel   string
		wantBenefit bool
	}{
		{
			name: "dated-4.1-flash",
			catalog: []ModelInfo{
				{ID: "GLM-5.2", Name: "GLM-5.2"},
				{ID: "deepseek-v4.1-flash-1017", Name: "deepseek-v4.1-flash-1017"},
			},
			wantModel:   "deepseek-v4.1-flash-1017",
			wantBenefit: false,
		},
		{
			name: "fallback-benefit-v4-flash",
			catalog: []ModelInfo{
				{ID: "GLM-5.2", Name: "GLM-5.2"},
				{ID: "deepseek-v4-flash-0731", Name: "deepseek-v4-flash-0731", Benefit: true},
			},
			wantModel:   "deepseek-v4-flash-0731",
			wantBenefit: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotModel, gotMaasType string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != EPChat {
					http.NotFound(w, r)
					return
				}
				gotMaasType = r.Header.Get("maas_type")
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				gotModel = str(req["model"])
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
			}))
			defer upstream.Close()

			svc, _ := newTestService(t, upstream.URL)
			acct := svc.GetAccount("u1")
			acct.Models = tc.catalog
			acct.ModelBenefit = map[string]bool{}
			for _, m := range tc.catalog {
				acct.ModelBenefit[strings.ToLower(m.ID)] = m.Benefit
			}
			acct.ModelsFetchedAt = float64(time.Now().Unix())

			body := map[string]any{
				"model":    "deepseek-v4.1-flash",
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}
			res, err := svc.OpenChat(context.Background(), body, "", nil)
			if err != nil {
				t.Fatalf("OpenChat: %v", err)
			}
			defer res.Stream.Close()
			if gotModel != tc.wantModel || res.Model != tc.wantModel {
				t.Fatalf("上游模型 = %q (res.Model=%q)，期望 %q", gotModel, res.Model, tc.wantModel)
			}
			if tc.wantBenefit && gotMaasType != "benefit" {
				t.Fatalf("福利模型应携带 maas_type=benefit，实际 %q", gotMaasType)
			}
			if !tc.wantBenefit && gotMaasType != "" {
				t.Fatalf("非福利模型不应携带 maas_type，实际 %q", gotMaasType)
			}
		})
	}
}

// TestOpenChatModelPermissionErrorDoesNotCooldownAccount 验证上游返回「无权调用该模型」时，
// 返回 400 且绝不把健康账号打进冷却或停用。
func TestOpenChatModelPermissionErrorDoesNotCooldownAccount(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPChat {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"error_code\":\"403\",\"error_msg\":\"您当前无权调用该模型，请联系企业管理员开通。\"}\n\n")
	}))
	defer upstream.Close()

	svc, _ := newTestService(t, upstream.URL)
	acct := svc.GetAccount("u1")
	acct.Models = []ModelInfo{{ID: "deepseek-v4.1-flash-1017", Name: "deepseek-v4.1-flash-1017"}}
	acct.ModelsFetchedAt = float64(time.Now().Unix())

	body := map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	_, err := svc.OpenChat(context.Background(), body, "", nil)
	if err == nil {
		t.Fatal("期望返回错误")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindBadRequest || ce.Status != 400 {
		t.Fatalf("期望 400 BadRequest，实际 %v", err)
	}
	if acct.Disabled || acct.CoolUntil > 0 || acct.ErrCount != 0 {
		t.Fatalf("无权限错误不应惩罚账号: disabled=%v cool=%v errCount=%d", acct.Disabled, acct.CoolUntil, acct.ErrCount)
	}
}

// TestOpenChatMissingModelSkipsUpstreamAndListsAvailable 验证账号目录没有该模型时，
// 直接返回 400 并列出实际可用模型，不打上游也不冷却账号。
func TestOpenChatMissingModelSkipsUpstreamAndListsAvailable(t *testing.T) {
	hitChat := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == EPChat {
			hitChat = true
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	svc, _ := newTestService(t, upstream.URL)
	acct := svc.GetAccount("u1")
	acct.Models = []ModelInfo{{ID: "GLM-5.2", Name: "GLM-5.2"}}
	acct.ModelsFetchedAt = float64(time.Now().Unix())

	body := map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	_, err := svc.OpenChat(context.Background(), body, "", nil)
	if err == nil {
		t.Fatal("期望返回模型缺失错误")
	}
	if hitChat {
		t.Fatal("目录无该模型时不应请求上游聊天接口")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindBadRequest || !strings.Contains(err.Error(), "GLM-5.2") {
		t.Fatalf("期望 400 并包含可用模型 GLM-5.2，实际 %v", err)
	}
	if acct.Disabled || acct.CoolUntil > 0 || acct.ErrCount != 0 {
		t.Fatalf("模型缺失不应惩罚账号: disabled=%v cool=%v errCount=%d", acct.Disabled, acct.CoolUntil, acct.ErrCount)
	}
}

// TestOpenChatQuotaExhaustedRotatesAndAutoDisables 验证账号返回 HTTP 400 积分已耗尽时，
// 会立即将该账号自动停用（带 quota_exhausted 前缀）并自动轮转到池中另一个有积分的账号。
func TestOpenChatQuotaExhaustedRotatesAndAutoDisables(t *testing.T) {
	var hitTokens []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPChat {
			http.NotFound(w, r)
			return
		}
		tok := r.Header.Get("x-auth-token")
		hitTokens = append(hitTokens, tok)
		if tok == "ct-u1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"message":"您的积分已耗尽，请关注活动积分领取活动或者升级套餐。","type":"invalid_request_error","code":400}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	writeTestAccount(t, dir, "u2")
	svc := For(dir, netx.NewRegistry())
	svc.EP = Endpoints{SnapHost: upstream.URL, SnapManager: upstream.URL, PortalHost: upstream.URL, STSHost: upstream.URL, BenefitHost: upstream.URL}
	svc.Now = time.Now
	t.Cleanup(svc.ResetCaches)

	// 先将 u1 绑到当前会话粘性上，确保第一次会先命中 u1。
	svc.bindSession("sess-quota", "u1")
	body := map[string]any{"model": "GLM-5.2", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	res, err := svc.OpenChat(context.Background(), body, "sess-quota", nil)
	if err != nil {
		t.Fatalf("OpenChat 应自动轮转到 u2，实际报错: %v", err)
	}
	defer res.Stream.Close()
	if res.Account == nil || res.Account.UID != "u2" {
		t.Fatalf("期望轮转到 u2，实际选中 %+v", res.Account)
	}
	if len(hitTokens) != 2 || hitTokens[0] != "ct-u1" || hitTokens[1] != "ct-u2" {
		t.Fatalf("期望先请求 u1 再轮转 u2，实际请求序列: %v", hitTokens)
	}
	u1 := svc.GetAccount("u1")
	if u1 == nil || !u1.Disabled || !strings.HasPrefix(u1.DisabledReason, QuotaExhaustedReasonPrefix) {
		t.Fatalf("积分耗尽账号 u1 应自动停用并带 quota_exhausted 前缀: %+v", u1)
	}
}

// TestOpenChatWaitsForBusyHealthyAccountAfterQuotaExhausted 验证当 u1 已耗尽停用、
// u2 正在并发占用超过 250ms 时，OpenChat 不会消耗切号次数而提前误报无账号可用。
func TestOpenChatWaitsForBusyHealthyAccountAfterQuotaExhausted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPChat {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	writeTestAccount(t, dir, "u2")
	svc := For(dir, netx.NewRegistry())
	svc.EP = Endpoints{SnapHost: upstream.URL, SnapManager: upstream.URL, PortalHost: upstream.URL, STSHost: upstream.URL, BenefitHost: upstream.URL}
	svc.Now = time.Now
	t.Cleanup(svc.ResetCaches)

	u1 := svc.GetAccount("u1")
	u2 := svc.GetAccount("u2")
	svc.NoteQuotaExhausted(u1, "可用积分已归 0")
	if !svc.Acquire(u2) {
		t.Fatal("Acquire u2 失败")
	}
	go func() {
		time.Sleep(250 * time.Millisecond)
		svc.Release(u2)
	}()

	body := map[string]any{"model": "GLM-5.2", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	res, err := svc.OpenChat(context.Background(), body, "", nil)
	if err != nil {
		t.Fatalf("OpenChat 应等待 u2 释放并成功，实际报错: %v", err)
	}
	defer res.Stream.Close()
	if res.Account == nil || res.Account.UID != "u2" {
		t.Fatalf("期望选中 u2，实际选中 %+v", res.Account)
	}
}

// TestFetchAccountInfoZeroCreditsAutoDisablesAndRecovers 验证刷新积分归 0 自动停用，
// 后续刷新积分仍覆盖该账号并在积分恢复后自动重新启用，而手动停用的账号不受影响。
func TestFetchAccountInfoZeroCreditsAutoDisablesAndRecovers(t *testing.T) {
	remain := 0.0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EPPackageInfo {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"package": map[string]any{"is_credit_package": true, "package_name_cn": "个人免费版"},
			"metrics": []any{
				map[string]any{
					"name":                  "usageTotalPackageCredit",
					"package_credit_amount": 500.0,
					"package_credit_used":   500.0 - remain,
					"package_credit_remain": remain,
				},
			},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	writeTestAccount(t, dir, "u2")
	svc := For(dir, netx.NewRegistry())
	svc.EP.SnapManager = srv.URL
	svc.Now = time.Now
	t.Cleanup(svc.ResetCaches)

	svc.Disable("u2", "manual disable")

	// 1. 首次刷新：u1 积分归 0 自动停用，手动停用的 u2 被跳过。
	res := svc.RefreshCredits()
	if res["refreshed"] != 1 {
		t.Fatalf("首次刷新计数 = %v，期望 1", res["refreshed"])
	}
	u1 := svc.GetAccount("u1")
	u2 := svc.GetAccount("u2")
	if !u1.Disabled || !strings.HasPrefix(u1.DisabledReason, QuotaExhaustedReasonPrefix) {
		t.Fatalf("u1 积分归 0 后应自动停用: disabled=%v reason=%q", u1.Disabled, u1.DisabledReason)
	}
	if !u2.Disabled || u2.DisabledReason != "manual disable" {
		t.Fatalf("手动停用的 u2 状态不应改变: disabled=%v reason=%q", u2.Disabled, u2.DisabledReason)
	}

	// 2. 积分恢复后再次批量刷新：因 quota_exhausted 自动停用的 u1 仍会被刷新并自动恢复。
	remain = 120.0
	res2 := svc.RefreshCredits()
	if res2["refreshed"] != 1 {
		t.Fatalf("二次刷新应仍覆盖自动停用的 u1，实际 refreshed=%v", res2["refreshed"])
	}
	if u1.Disabled || u1.DisabledReason != "" {
		t.Fatalf("u1 积分恢复后应自动重新启用: disabled=%v reason=%q", u1.Disabled, u1.DisabledReason)
	}
	if !u2.Disabled {
		t.Fatal("手动停用的 u2 不应被自动启用")
	}
}

// TestPickSkipsKnownExhaustedCreditsAccount 验证已知额度余量为 0 的账号会被选号逻辑跳过（含会话粘性），
// 且所有账号均为 0 积分时不会回退选中 0 积分账号。
func TestPickSkipsKnownExhaustedCreditsAccount(t *testing.T) {
	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	writeTestAccount(t, dir, "u2")
	svc := For(dir, netx.NewRegistry())
	svc.Now = time.Now
	t.Cleanup(svc.ResetCaches)

	u1 := svc.GetAccount("u1")
	u1.Info = map[string]any{
		"credits": map[string]any{
			"total": map[string]any{"amount": 500.0, "used": 500.0, "remain": 0.0},
		},
	}
	u2 := svc.GetAccount("u2")
	u2.Info = map[string]any{
		"credits": map[string]any{
			"total": map[string]any{"amount": 500.0, "used": 100.0, "remain": 400.0},
		},
	}
	svc.bindSession("sess-exhausted", "u1")
	picked := svc.Pick("GLM-5.2", "sess-exhausted", nil, nil)
	if picked == nil || picked.UID != "u2" {
		t.Fatalf("期望跳过额度为 0 的 u1 并选中 u2，实际选中 %+v", picked)
	}

	// u2 也归 0 后，不应再回退选中 0 积分账号。
	u2.Info["credits"].(map[string]any)["total"].(map[string]any)["remain"] = 0.0
	if picked := svc.Pick("GLM-5.2", "", nil, nil); picked != nil {
		t.Fatalf("全部账号 0 积分时不应回退选中，实际选中 %+v", picked)
	}
}

// TestTestAccountProbeSuccessAndNoDoubleRelease 验证 CodeArts 最小流式探活：
// 优先选轻量 flash 模型、成功返回回复、Preflight 失败时不双释放并发计数且不误伤账号状态。
func TestTestAccountProbeSuccessAndNoDoubleRelease(t *testing.T) {
	if got := pickProbeModel([]ModelInfo{{ID: "GLM-5.2"}, {ID: "deepseek-v4-flash-0731", Benefit: true}}); got != "deepseek-v4-flash-0731" {
		t.Fatalf("pickProbeModel 应优先选择 flash 模型，实际 %q", got)
	}

	failMode := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case EPChat:
			w.Header().Set("Content-Type", "text/event-stream")
			if failMode {
				_, _ = io.WriteString(w, "data: {\"error_code\":\"5001\",\"error_msg\":\"upstream busy\"}\n\n")
				return
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	svc, _ := newTestService(t, upstream.URL)
	acct := svc.GetAccount("u1")
	acct.Models = []ModelInfo{{ID: "GLM-5.2"}, {ID: "glm-5.3-flash", Benefit: true}}
	acct.ModelsFetchedAt = float64(time.Now().Unix())

	res, found := svc.TestAccount(context.Background(), "u1", "")
	if !found || res["ok"] != true || res["reply"] != "OK" || res["model"] != "glm-5.3-flash" {
		t.Fatalf("成功探活结果不符: found=%v res=%#v", found, res)
	}
	if acct.ActiveConcurrent != 0 {
		t.Fatalf("成功探活后 ActiveConcurrent 应归 0，实际 %d", acct.ActiveConcurrent)
	}

	// 模拟同账号已有 1 个在线并发请求，此时探活 Preflight 失败绝不能双释放把在线计数清零。
	failMode = true
	acct.ActiveConcurrent = 1
	resFail, found := svc.TestAccount(context.Background(), "u1", "")
	if !found || resFail["ok"] != false || !strings.Contains(str(resFail["error"]), "upstream busy") {
		t.Fatalf("失败探活结果不符: found=%v res=%#v", found, resFail)
	}
	if acct.ActiveConcurrent != 1 {
		t.Fatalf("Preflight 失败存在并发双释放：期望 ActiveConcurrent=1，实际 %d", acct.ActiveConcurrent)
	}
	if acct.Disabled || acct.CoolUntil > 0 {
		t.Fatalf("探活失败不应修改账号停用或冷却状态: disabled=%v cool=%v", acct.Disabled, acct.CoolUntil)
	}
}

// TestViewIncludesCreditBreakdownPackages 验证 View 输出的 credits.packages 透出非零分项并跳过零值分项。
func TestViewIncludesCreditBreakdownPackages(t *testing.T) {
	dir := t.TempDir()
	writeTestAccount(t, dir, "u1")
	svc := For(dir, netx.NewRegistry())
	svc.Now = time.Now
	t.Cleanup(svc.ResetCaches)

	acct := svc.GetAccount("u1")
	acct.Info = map[string]any{
		"package_name": "基础版",
		"end_date":     "2027-01-31",
		"credits": map[string]any{
			"total":     map[string]any{"amount": 1100.0, "used": 250.0, "remain": 850.0, "expiring": 50.0},
			"basic":     map[string]any{"amount": 1000.0, "used": 250.0, "remain": 750.0, "expiring": 50.0},
			"on_demand": map[string]any{"amount": 0.0, "used": 0.0, "remain": 0.0, "expiring": 0.0},
			"bonus":     map[string]any{"amount": 100.0, "used": 0.0, "remain": 100.0, "expiring": 0.0},
		},
	}

	view, ok := svc.View("u1")
	if !ok {
		t.Fatal("View 未找到账号")
	}
	credits, _ := view["credits"].(map[string]any)
	pkgs, _ := credits["packages"].([]map[string]any)
	if len(pkgs) != 2 {
		t.Fatalf("期望透出 2 个非零分项（basic + bonus），实际 %#v", credits["packages"])
	}
	if pkgs[0]["code"] != "basic" || pkgs[0]["name"] != "基础套餐积分" || asFloat(pkgs[0]["remain"]) != 750.0 {
		t.Fatalf("第 1 项不符: %#v", pkgs[0])
	}
	if pkgs[1]["code"] != "bonus" || pkgs[1]["name"] != "赠送积分" || asFloat(pkgs[1]["remain"]) != 100.0 {
		t.Fatalf("第 2 项不符: %#v", pkgs[1])
	}
}
