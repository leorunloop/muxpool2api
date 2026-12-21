package workbuddy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// newAccount 构造测试账号。
func newAccount(uid, token string) *core.Account {
	return &core.Account{UID: uid, Realm: "intl", AccessToken: token, Enabled: true, Product: "workbuddy"}
}

// TestCredentialDigest 验证摘要稳定且不泄漏原文。
func TestCredentialDigest(t *testing.T) {
	a := CredentialDigest("token-abc")
	b := CredentialDigest(" token-abc ")
	if a != b {
		t.Fatalf("去空白后摘要应一致: %q vs %q", a, b)
	}
	if len(a) != 16 {
		t.Fatalf("摘要长度 = %d", len(a))
	}
	if strings.Contains(a, "token") {
		t.Fatalf("摘要泄漏原文: %q", a)
	}
	if CredentialDigest("x") == CredentialDigest("y") {
		t.Fatalf("不同凭据摘要不应相同")
	}
}

// TestDoSendsIdentityHeaders 验证请求头与请求体形态。
func TestDoSendsIdentityHeaders(t *testing.T) {
	var got http.Header
	var body string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	reg := netx.NewRegistry()
	client := NewClient(reg)
	acc := newAccount("u1", "plain-token")
	ident := netx.NewIdentity(netx.ProductWorkBuddy, "intl", "u1", acc.AccessToken, "sess", nil)

	resp, err := client.Do(context.Background(), Request{
		Account:  acc,
		Identity: ident,
		Body:     []byte(`{"model":"hy4-preview","messages":[]}`),
		Timeout:  5 * time.Second,
		BaseURL:  upstream.URL + "/chat",
	})
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if got.Get("Authorization") != "Bearer plain-token" {
		t.Fatalf("Authorization = %q", got.Get("Authorization"))
	}
	if got.Get("X-IDE-Name") == "" {
		t.Fatalf("缺少身份头 X-IDE-Name")
	}
	if !strings.Contains(body, "hy4-preview") {
		t.Fatalf("请求体未透传: %s", body)
	}
}

// TestStaticKeySendsBothHeaders 验证静态 API Key 双头。
func TestStaticKeySendsBothHeaders(t *testing.T) {
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()

	client := NewClient(netx.NewRegistry())
	acc := newAccount("u1", "ck_live_key")
	ident := netx.NewIdentity(netx.ProductWorkBuddy, "cn", "u1", acc.AccessToken, "", nil)

	resp, err := client.Do(context.Background(), Request{
		Account:  acc,
		Identity: ident,
		Body:     []byte(`{"model":"m","messages":[]}`),
		BaseURL:  upstream.URL + "/chat",
	})
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got.Get("Authorization") != "Bearer ck_live_key" {
		t.Fatalf("Authorization = %q", got.Get("Authorization"))
	}
	if got.Get("X-API-Key") != "ck_live_key" {
		t.Fatalf("X-API-Key = %q", got.Get("X-API-Key"))
	}
}

// TestAccountsUseSeparatePools 验证按账号彻底隔离连接池。
func TestAccountsUseSeparatePools(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()

	reg := netx.NewRegistry()
	client := NewClient(reg)
	for _, acc := range []*core.Account{newAccount("u1", "t1"), newAccount("u2", "t2")} {
		ident := netx.NewIdentity(netx.ProductWorkBuddy, "intl", acc.UID, acc.AccessToken, "", nil)
		resp, err := client.Do(context.Background(), Request{Account: acc, Identity: ident, Body: []byte(`{}`), BaseURL: upstream.URL + "/chat"})
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		_ = resp.Body.Close()
	}
	stats := reg.Stats()
	if stats.Keys != 2 {
		t.Fatalf("应有两个独立连接池，实际 %d: %+v", stats.Keys, stats)
	}
}

// TestReadErrorTruncates 验证错误体读取上限。
func TestReadErrorTruncates(t *testing.T) {
	big := strings.Repeat("x", 2048)
	got := ReadError(strings.NewReader(big))
	if len(got) > 600 {
		t.Fatalf("错误体未截断，长度 = %d", len(got))
	}
	if strings.TrimSpace(ReadError(strings.NewReader(""))) != "" {
		t.Fatalf("空体应返回空串")
	}
}

// TestDoAppendsChatPath 验证解析出的上游 base 会自动补上 /v2/chat/completions。
// 之前只 POST 到 base 根路径，上游会返回 404 Route Not Found。
func TestDoAppendsChatPath(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()

	// 国内版 base 可被 MUXPOOL2API_CN_CHAT_UPSTREAM 覆盖，正好用来指向本地假上游。
	t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", upstream.URL+"/")

	acc := newAccount("u1", "tok")
	acc.Realm = "cn"
	ident := netx.NewIdentity(netx.ProductWorkBuddy, "cn", "u1", acc.AccessToken, "", nil)

	client := NewClient(netx.NewRegistry())
	resp, err := client.Do(context.Background(), Request{
		Account:  acc,
		Identity: ident,
		Body:     []byte(`{"model":"m","messages":[]}`),
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if gotPath != ChatPath {
		t.Fatalf("上游路径 = %q, want %q", gotPath, ChatPath)
	}
}

// TestDoStreamKeepsContextAliveUntilBodyClose 验证 Client.Do 带 Timeout 时，
// 返回响应后不会提前 cancel context 导致流式 Body 读取报 context canceled。
func TestDoStreamKeepsContextAliveUntilBodyClose(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"O\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(30 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"K\"}}]}\n\ndata: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	client := NewClient(netx.NewRegistry())
	acc := newAccount("u-stream", "tok-stream")
	ident := netx.NewIdentity(netx.ProductWorkBuddy, "cn", "u-stream", acc.AccessToken, "", nil)
	resp, err := client.Do(context.Background(), Request{
		Account:  acc,
		Identity: ident,
		Body:     []byte(`{"model":"deepseek-v4.1-flash","messages":[],"stream":true}`),
		Timeout:  2 * time.Second,
		BaseURL:  upstream.URL + "/chat",
	})
	if err != nil {
		t.Fatalf("Do 失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取流式响应体失败（不应出现 context canceled）: %v", err)
	}
	if !strings.Contains(string(raw), `"K"`) || !strings.Contains(string(raw), "[DONE]") {
		t.Fatalf("流式响应未完整读完: %s", string(raw))
	}
}
