package netx

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	identityReDashedV7    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	identityReDashedV4    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	identityReUUID4       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	identityReHex32       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	identityReHex32V7     = regexp.MustCompile(`^[0-9a-f]{12}7[0-9a-f]{3}[89ab][0-9a-f]{15}$`)
	identityReTraceparent = regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`)
	identityReB3Three     = regexp.MustCompile(`^[0-9a-f]{32}-[0-9a-f]{16}-1$`)
	identityReB3Four      = regexp.MustCompile(`^[0-9a-f]{32}-[0-9a-f]{16}-1-[0-9a-f]{16}$`)
)

// identityTestCleanEnv 把会影响身份头值的环境变量固定下来，测试不随宿主与
// 开发者本机环境漂移。
func identityTestCleanEnv(t *testing.T) {
	t.Helper()
	t.Setenv("MUXPOOL2API_IDENTITY_OS", "MacOS")
	t.Setenv("MUXPOOL2API_IDENTITY_ARCH", "arm64")
	t.Setenv("MUXPOOL2API_IDENTITY_NODE_VERSION", "")
	t.Setenv("MUXPOOL2API_VSCODE_IDE_VERSION", "")
	t.Setenv("MUXPOOL2API_DESKTOP_CHAT_COMPAT", "")
	t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", "")
}

func identityTestGunzip(t *testing.T, payload []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip 解压: %v", err)
	}
	if err := zr.Close(); err != nil {
		t.Fatalf("gzip 校验: %v", err)
	}
	return out
}

// identityTestWantHeaders 逐项断言具体头值（不是"非空"），并拒绝空值头。
func identityTestWantHeaders(t *testing.T, h http.Header, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	for k, vals := range h {
		if len(vals) == 0 || vals[0] == "" {
			t.Errorf("头 %s 的值为空: %q", k, vals)
		}
	}
}

func identityTestHeaderAbsent(t *testing.T, h http.Header, names ...string) {
	t.Helper()
	for _, name := range names {
		if vals := h.Values(name); len(vals) != 0 {
			t.Errorf("不应出现头 %s，实际 %q", name, vals)
		}
	}
}

func TestIdentityNormalizeProduct(t *testing.T) {
	cases := map[string]string{
		"workbuddy": "workbuddy",
		"WorkBuddy": "workbuddy",
		" wb ":      "workbuddy",
		"desktop":   "workbuddy",
		"vscode":    "vscode",
		"VSC":       "vscode",
		"ide":       "vscode",
		"cli":       "cli",
		"CodeBuddy": "cli",
		"":          "workbuddy",
		"unknown":   "workbuddy",
	}
	for in, want := range cases {
		if got := NormalizeProduct(in); got != want {
			t.Errorf("NormalizeProduct(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIdentityEndpointMatrix(t *testing.T) {
	identityTestCleanEnv(t)
	cases := []struct {
		realm, product string
		base           string
		domain         string
	}{
		{"intl", "workbuddy", "https://www.workbuddy.ai", "www.workbuddy.ai"},
		{"intl", "vscode", "https://www.workbuddy.ai", "www.workbuddy.ai"},
		{"intl", "cli", "https://www.workbuddy.ai", "www.workbuddy.ai"},
		{"cn", "workbuddy", "https://copilot.tencent.com", "copilot.tencent.com"},
		{"cn", "vscode", "https://www.workbuddy.cn", "www.workbuddy.cn"},
		{"cn", "cli", "https://copilot.tencent.com", "copilot.tencent.com"},
	}
	for _, c := range cases {
		t.Run(c.realm+"_"+c.product, func(t *testing.T) {
			base, err := Endpoint(c.realm, c.product)
			if err != nil {
				t.Fatalf("Endpoint(%q, %q) 返回错误: %v", c.realm, c.product, err)
			}
			if base != c.base {
				t.Errorf("Endpoint(%q, %q) = %q, want %q", c.realm, c.product, base, c.base)
			}
			u, err := url.Parse(base)
			if err != nil {
				t.Fatalf("解析端点 %q 失败: %v", base, err)
			}
			if u.Scheme != "https" || u.Host != c.domain {
				t.Errorf("端点主机 = %q（scheme %q），want host %q / https", u.Host, u.Scheme, c.domain)
			}
			h := NewIdentity(c.product, c.realm, "uid-1", "tok-1", "sess-1", nil).Headers(Turn{})
			if got := h.Get("X-Domain"); got != c.domain {
				t.Errorf("%s/%s X-Domain = %q, want %q", c.realm, c.product, got, c.domain)
			}
		})
	}
	if got := DomainForRealm("intl"); got != "www.workbuddy.ai" {
		t.Errorf("DomainForRealm(intl) = %q", got)
	}
	if got := DomainForRealm("cn"); got != "copilot.tencent.com" {
		t.Errorf("DomainForRealm(cn) = %q", got)
	}
	// 未知 product 与空值都归一成桌面端。
	if got, _ := Endpoint("intl", "wat"); got != "https://www.workbuddy.ai" {
		t.Errorf("未知 product 的端点 = %q", got)
	}
}

func TestIdentityCNUpstreamEnvOverride(t *testing.T) {
	identityTestCleanEnv(t)
	t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", "https://example.test/base/")
	want := "https://example.test/base"
	for _, product := range []string{"workbuddy", "cli"} {
		got, err := Endpoint("cn", product)
		if err != nil || got != want {
			t.Errorf("Endpoint(cn, %s) = %q, %v; want %q", product, got, err, want)
		}
		h := NewIdentity(product, "cn", "uid-1", "tok-1", "sess-1", nil).Headers(Turn{})
		// 覆盖只挪"往哪发"，不挪 X-Domain 的兜底值。
		if d := h.Get("X-Domain"); d != "copilot.tencent.com" {
			t.Errorf("%s cn X-Domain 被环境变量改了: %q", product, d)
		}
	}
	if got := DomainForRealm("cn"); got != "copilot.tencent.com" {
		t.Errorf("DomainForRealm(cn) 被环境变量改了: %q", got)
	}
	if got, _ := Endpoint("cn", "vscode"); got != "https://www.workbuddy.cn" {
		t.Errorf("cn vscode 不应吃 MUXPOOL2API_CN_CHAT_UPSTREAM: %q", got)
	}
	if got, _ := Endpoint("intl", "workbuddy"); got != "https://www.workbuddy.ai" {
		t.Errorf("intl 不应吃 MUXPOOL2API_CN_CHAT_UPSTREAM: %q", got)
	}
	// 合法 http 地址也接受。
	t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", "http://127.0.0.1:8080")
	if got, _ := Endpoint("cn", "workbuddy"); got != "http://127.0.0.1:8080" {
		t.Errorf("http 上游覆盖未生效: %q", got)
	}
	// 非法值忽略并回落默认。
	for _, bad := range []string{"not-a-url", "ftp://example.test", "https://", "://x", "wss://example.test"} {
		t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", bad)
		if got, _ := Endpoint("cn", "cli"); got != CNChatBaseDefault {
			t.Errorf("非法 MUXPOOL2API_CN_CHAT_UPSTREAM=%q 被接受: %q", bad, got)
		}
	}
	t.Setenv("MUXPOOL2API_CN_CHAT_UPSTREAM", "   ")
	if got, _ := Endpoint("cn", "cli"); got != CNChatBaseDefault {
		t.Errorf("空白 MUXPOOL2API_CN_CHAT_UPSTREAM 应回落默认: %q", got)
	}
}

func TestIdentityDefaultsWorkBuddy(t *testing.T) {
	identityTestCleanEnv(t)
	cases := []struct {
		realm, ua, version, domain string
	}{
		{"intl", "WorkBuddy/5.8.4 workbuddy-ai/5.8.4 CLI/2.161.0", "5.8.4", "www.workbuddy.ai"},
		{"cn", "WorkBuddy/5.8.3 WorkBuddy/5.8.3 CLI/2.161.0", "5.8.3", "copilot.tencent.com"},
	}
	for _, c := range cases {
		t.Run(c.realm, func(t *testing.T) {
			id := NewIdentity("workbuddy", c.realm, "uid-1", "tok-1", "sess-1", nil)
			h := id.Headers(Turn{})
			identityTestWantHeaders(t, h, map[string]string{
				"User-Agent":      c.ua,
				"X-IDE-Version":   c.version,
				"X-IDE-Name":      "WorkBuddy",
				"X-IDE-Type":      "WorkBuddy",
				"X-Agent-Intent":  "craft",
				"X-Agent-Purpose": "conversation",
				"X-Agent-Type":    "main",
				"X-Private-Data":  "true",
				"X-Product":       "SaaS",
				"X-Domain":        c.domain,
				"X-User-Id":       "uid-1",
				"Authorization":   "Bearer tok-1",
			})
			identityTestHeaderAbsent(t, h, "X-Env-ID", "X-Product-Version", "X-Agent-Runtime",
				"X-API-Key", "X-Request-Trace-Id", "X-Stainless-Lang", "X-B3-ParentSpanId")
		})
	}
}

func TestIdentityDefaultsVSCode(t *testing.T) {
	identityTestCleanEnv(t)
	cases := []struct {
		realm, domain string
		hasPrivate    bool
	}{
		{"intl", "www.workbuddy.ai", true},
		{"cn", "www.workbuddy.cn", false},
	}
	for _, c := range cases {
		t.Run(c.realm, func(t *testing.T) {
			h := NewIdentity("vscode", c.realm, "uid-1", "tok-1", "sess-1", nil).Headers(Turn{})
			want := map[string]string{
				"User-Agent":        "VSCode/1.119.0 CodeBuddy/4.12.39997873",
				"X-IDE-Version":     "1.119.0",
				"X-Product-Version": "4.12.39997873",
				"X-IDE-Type":        "VSCode",
				"X-IDE-Name":        "VSCode",
				"X-Env-ID":          "production",
				"X-Product":         "SaaS",
				"X-Agent-Intent":    "craft",
				"X-Agent-Type":      "main",
				"X-Domain":          c.domain,
				"X-User-Id":         "uid-1",
				"Authorization":     "Bearer tok-1",
			}
			if c.hasPrivate {
				want["X-Private-Data"] = "true"
			}
			identityTestWantHeaders(t, h, want)
			if !c.hasPrivate {
				identityTestHeaderAbsent(t, h, "X-Private-Data")
			}
			identityTestHeaderAbsent(t, h, "X-Agent-Purpose", "X-Agent-Runtime", "X-Root-Request-ID",
				"traceparent", "X-API-Key", "X-Stainless-Lang", "X-Model-ID")
			if !identityReUUID4.MatchString(h.Get("X-Request-Trace-Id")) {
				t.Errorf("X-Request-Trace-Id 应为带连字符的 UUIDv4: %q", h.Get("X-Request-Trace-Id"))
			}
		})
	}
}

func TestIdentityDefaultsCLI(t *testing.T) {
	identityTestCleanEnv(t)
	cases := []struct{ realm, domain string }{
		{"intl", "www.workbuddy.ai"},
		{"cn", "copilot.tencent.com"},
	}
	for _, c := range cases {
		t.Run(c.realm, func(t *testing.T) {
			h := NewIdentity("cli", c.realm, "uid-1", "tok-1", "sess-1", nil).Headers(Turn{})
			identityTestWantHeaders(t, h, map[string]string{
				"User-Agent":                  "CLI/2.168.2 CodeBuddy/2.168.2",
				"X-IDE-Version":               "2.168.2",
				"X-IDE-Type":                  "CLI",
				"X-IDE-Name":                  "CLI",
				"X-Agent-Intent":              "craft",
				"X-Agent-Purpose":             "conversation",
				"X-Agent-Runtime":             "other",
				"X-Agent-Type":                "main",
				"X-Private-Data":              "false",
				"X-Product":                   "SaaS",
				"X-Domain":                    c.domain,
				"X-User-Id":                   "uid-1",
				"Authorization":               "Bearer tok-1",
				"x-stainless-lang":            "js",
				"x-stainless-package-version": "6.25.0",
				"x-stainless-os":              "MacOS",
				"x-stainless-arch":            "arm64",
				"x-stainless-runtime":         "node",
				"x-stainless-runtime-version": "v22.21.1",
				"x-stainless-retry-count":     "0",
				"x-stainless-timeout":         "1200",
			})
			identityTestHeaderAbsent(t, h, "X-Env-ID", "X-Product-Version", "X-API-Key")
		})
	}
}

func TestIdentityConversationIDForGolden(t *testing.T) {
	// 黄金值由 现有实现 conversation_id_for("uid-1", "sess-1") 算出。
	const golden = "e779d4bf-9878-4922-a719-c4f98d4d216b"
	if got := ConversationIDFor("uid-1", "sess-1"); got != golden {
		t.Fatalf("ConversationIDFor(uid-1, sess-1) = %q, want %q", got, golden)
	}
	if !identityReDashedV4.MatchString(golden) {
		t.Fatalf("黄金值不符合带连字符 UUID（版本位为 4）形态: %q", golden)
	}
	if got := ConversationIDFor("uid-1", "  sess-1\t"); got != golden {
		t.Errorf("session_key 应先 TrimSpace 再派生: %q", got)
	}
	if got := ConversationIDFor("uid-1", "sess-2"); got == golden {
		t.Errorf("不同 session_key 不应派生出同一 id: %q", got)
	}
	if got := ConversationIDFor("uid-2", "sess-1"); got == golden {
		t.Errorf("不同 uid 不应派生出同一 id: %q", got)
	}
	if got := ConversationIDFor("uid-1", ""); got != "" {
		t.Errorf("空 session_key 应返回空串，got %q", got)
	}
	if got := ConversationIDFor("uid-1", "   "); got != "" {
		t.Errorf("空白 session_key 应返回空串，got %q", got)
	}
	if got := ConversationIDFor("", "sess-1"); got == "" || !identityReDashedV4.MatchString(got) {
		t.Errorf("空 uid 也应能稳定派生: %q", got)
	}
	for i := 0; i < 20; i++ {
		got := ConversationIDFor("uid-"+strconv.Itoa(i), "sess-"+strconv.Itoa(i))
		if !identityReDashedV4.MatchString(got) {
			t.Errorf("派生 id 应为带连字符 UUID（版本位 4、变体位 a）: %q", got)
		}
	}
}

func TestIdentityCLIConversationStable(t *testing.T) {
	identityTestCleanEnv(t)
	id := NewIdentity("cli", "intl", "uid-1", "tok-1", "sess-1", nil)
	h1 := id.Headers(Turn{})
	h2 := id.Headers(Turn{})
	const golden = "e779d4bf-9878-4922-a719-c4f98d4d216b"
	if got := h1.Get("X-Conversation-ID"); got != golden {
		t.Errorf("CLI X-Conversation-ID = %q, want %q", got, golden)
	}
	if h2.Get("X-Conversation-ID") != h1.Get("X-Conversation-ID") {
		t.Errorf("同一 (uid, session_key) 的 CLI conversation id 应稳定")
	}
	// 每请求 id 仍然每次新生成。
	if h1.Get("X-Request-ID") == h2.Get("X-Request-ID") {
		t.Errorf("CLI X-Request-ID 应每请求不同")
	}
	if h1.Get("X-Conversation-Message-ID") == h2.Get("X-Conversation-Message-ID") {
		t.Errorf("CLI X-Conversation-Message-ID 应每请求不同")
	}
	if !identityReHex32V7.MatchString(h1.Get("X-Request-ID")) {
		t.Errorf("CLI X-Request-ID 应为 32hex UUIDv7: %q", h1.Get("X-Request-ID"))
	}
	other := NewIdentity("cli", "intl", "uid-1", "tok-1", "sess-2", nil).Headers(Turn{})
	if other.Get("X-Conversation-ID") == golden {
		t.Errorf("换 session_key 后 CLI conversation id 应变化")
	}
	other = NewIdentity("cli", "intl", "uid-2", "tok-1", "sess-1", nil).Headers(Turn{})
	if other.Get("X-Conversation-ID") == golden {
		t.Errorf("换 uid 后 CLI conversation id 应变化")
	}
	// 调用方显式给的 ConversationID 优先。
	if got := id.Headers(Turn{ConversationID: "explicit-conv"}).Get("X-Conversation-ID"); got != "explicit-conv" {
		t.Errorf("显式 ConversationID 未生效: %q", got)
	}
	// 没有 session_key（无法派生）时退回每请求新生成的带连字符 UUIDv7。
	idNoKey := NewIdentity("cli", "intl", "uid-1", "tok-1", "", nil)
	c1 := idNoKey.Headers(Turn{}).Get("X-Conversation-ID")
	c2 := idNoKey.Headers(Turn{}).Get("X-Conversation-ID")
	if c1 == c2 {
		t.Errorf("无 session_key 的 CLI conversation id 不应稳定")
	}
	if !identityReDashedV7.MatchString(c1) || !identityReDashedV7.MatchString(c2) {
		t.Errorf("无 session_key 的 CLI conversation id 应为带连字符 UUIDv7: %q / %q", c1, c2)
	}
}

func TestIdentityDesktopVSCodeConversationFresh(t *testing.T) {
	identityTestCleanEnv(t)
	for _, realm := range []string{"intl", "cn"} {
		id := NewIdentity("workbuddy", realm, "uid-1", "tok-1", "sess-1", nil)
		h1, h2 := id.Headers(Turn{}), id.Headers(Turn{})
		c1, c2 := h1.Get("X-Conversation-ID"), h2.Get("X-Conversation-ID")
		if c1 == c2 {
			t.Errorf("workbuddy/%s 每次调用应生成不同的 X-Conversation-ID", realm)
		}
		for _, c := range []string{c1, c2} {
			if !identityReDashedV7.MatchString(c) {
				t.Errorf("workbuddy/%s X-Conversation-ID 应为带连字符 UUIDv7: %q", realm, c)
			}
		}
		if got := id.Headers(Turn{ConversationID: "fixed-conv"}).Get("X-Conversation-ID"); got != "fixed-conv" {
			t.Errorf("workbuddy/%s 显式 ConversationID 未生效: %q", realm, got)
		}
	}
	for _, realm := range []string{"intl", "cn"} {
		id := NewIdentity("vscode", realm, "uid-1", "tok-1", "sess-1", nil)
		h1, h2 := id.Headers(Turn{}), id.Headers(Turn{})
		c1, c2 := h1.Get("X-Conversation-ID"), h2.Get("X-Conversation-ID")
		if c1 == c2 {
			t.Errorf("vscode/%s 每次调用应生成不同的 X-Conversation-ID", realm)
		}
		for _, c := range []string{c1, c2} {
			if !identityReHex32V7.MatchString(c) {
				t.Errorf("vscode/%s X-Conversation-ID 应为 32hex UUIDv7: %q", realm, c)
			}
		}
		if got := id.Headers(Turn{ConversationID: "fixed-conv"}).Get("X-Conversation-ID"); got != "fixed-conv" {
			t.Errorf("vscode/%s 显式 ConversationID 未生效: %q", realm, got)
		}
	}
}

func TestIdentityTurnRequestIDReuse(t *testing.T) {
	identityTestCleanEnv(t)
	for _, product := range []string{"workbuddy", "cli"} {
		t.Run(product, func(t *testing.T) {
			id := NewIdentity(product, "intl", "uid-1", "tok-1", "sess-1", nil)
			turn := Turn{RootRequestID: "turn-req-1"}
			h1 := id.Headers(turn)
			h2 := id.Headers(turn)
			for i, h := range []http.Header{h1, h2} {
				if got := h.Get("X-Conversation-Request-ID"); got != "turn-req-1" {
					t.Errorf("第 %d 次 X-Conversation-Request-ID = %q, want turn-req-1", i+1, got)
				}
				if got := h.Get("X-Root-Request-ID"); got != "turn-req-1" {
					t.Errorf("第 %d 次 X-Root-Request-ID = %q, want turn-req-1", i+1, got)
				}
				if h.Get("X-Request-ID") != h.Get("X-Conversation-Message-ID") {
					t.Errorf("%s X-Request-ID 应等于 X-Conversation-Message-ID", product)
				}
				if !identityReHex32.MatchString(h.Get("X-Request-ID")) {
					t.Errorf("%s X-Request-ID 应为 32hex: %q", product, h.Get("X-Request-ID"))
				}
			}
			if h1.Get("X-Request-ID") == h2.Get("X-Request-ID") {
				t.Errorf("%s 同一轮内重试也应每次生成新的 X-Request-ID", product)
			}
			// 不给 RootRequestID 时两处仍是同一个新生成的 32hex。
			h3 := id.Headers(Turn{})
			if h3.Get("X-Conversation-Request-ID") != h3.Get("X-Root-Request-ID") {
				t.Errorf("%s 默认 X-Conversation-Request-ID 应等于 X-Root-Request-ID", product)
			}
			if !identityReHex32.MatchString(h3.Get("X-Conversation-Request-ID")) {
				t.Errorf("%s 默认 X-Conversation-Request-ID 应为 32hex: %q", product, h3.Get("X-Conversation-Request-ID"))
			}
		})
	}

	t.Run("vscode", func(t *testing.T) {
		id := NewIdentity("vscode", "intl", "uid-1", "tok-1", "sess-1", nil)
		h1 := id.Headers(Turn{})
		h2 := id.Headers(Turn{})
		// 官方扩展：X-Request-ID 与 X-Conversation-Request-ID 是同一个本轮 requestId。
		if h1.Get("X-Request-ID") != h1.Get("X-Conversation-Request-ID") {
			t.Errorf("vscode X-Request-ID 应等于 X-Conversation-Request-ID: %q vs %q",
				h1.Get("X-Request-ID"), h1.Get("X-Conversation-Request-ID"))
		}
		if !identityReHex32V7.MatchString(h1.Get("X-Request-ID")) {
			t.Errorf("vscode requestId 应为 32hex UUIDv7: %q", h1.Get("X-Request-ID"))
		}
		if h1.Get("X-Request-ID") == h2.Get("X-Request-ID") {
			t.Errorf("vscode requestId 应每请求新生成")
		}
		if h1.Get("X-Conversation-Message-ID") == h1.Get("X-Request-ID") {
			t.Errorf("vscode X-Conversation-Message-ID 应是独立的随机值")
		}
		identityTestHeaderAbsent(t, h1, "X-Root-Request-ID")
		// 显式 RequestID 同时决定这两个头。
		hx := id.Headers(Turn{RequestID: "req-explicit", MessageID: "msg-explicit"})
		if hx.Get("X-Request-ID") != "req-explicit" || hx.Get("X-Conversation-Request-ID") != "req-explicit" ||
			hx.Get("X-Conversation-Message-ID") != "msg-explicit" {
			t.Errorf("vscode 显式 RequestID/MessageID 未生效: %q", hx)
		}
		// RootRequestID 只属于桌面端 / CLI，不改变 vscode 的 requestId。
		hr := id.Headers(Turn{RootRequestID: "turn-root"})
		if hr.Get("X-Request-ID") == "turn-root" || hr.Get("X-Root-Request-ID") != "" {
			t.Errorf("vscode 不应把 RootRequestID 当 X-Request-ID: %q", hr.Get("X-Request-ID"))
		}
	})
}

func TestIdentityStaticAPIKeyHeaders(t *testing.T) {
	identityTestCleanEnv(t)
	for _, product := range []string{"workbuddy", "vscode", "cli"} {
		t.Run(product, func(t *testing.T) {
			for _, tok := range []string{"ck_live_abc123", "pt_live_abc123"} {
				h := NewIdentity(product, "intl", "uid-1", tok, "sess-1", nil).Headers(Turn{})
				if got := h.Get("Authorization"); got != "Bearer "+tok {
					t.Errorf("Authorization = %q, want %q", got, "Bearer "+tok)
				}
				if got := h.Get("X-API-Key"); got != tok {
					t.Errorf("X-API-Key = %q, want %q", got, tok)
				}
				if got := h.Values("X-API-Key"); len(got) != 1 {
					t.Errorf("X-API-Key 应恰好一个值: %q", got)
				}
			}
			// 非 ck_/pt_ 前缀（含大小写不同的）只发 Authorization。
			for _, tok := range []string{"oauth-access-token", "sk_live_abc", "CK_ABC", "PT_ABC", "ck", " pt_x", ""} {
				h := NewIdentity(product, "intl", "uid-1", tok, "sess-1", nil).Headers(Turn{})
				if got := h.Get("Authorization"); got != "Bearer "+tok {
					t.Errorf("token %q: Authorization = %q, want %q", tok, got, "Bearer "+tok)
				}
				identityTestHeaderAbsent(t, h, "X-API-Key")
			}
			// 空 uid 兜底 anonymous。
			h := NewIdentity(product, "intl", "", "tok-1", "", nil).Headers(Turn{})
			if got := h.Get("X-User-Id"); got != "anonymous" {
				t.Errorf("空 uid 的 X-User-Id = %q, want anonymous", got)
			}
		})
	}
}

func TestIdentityVersionOverrides(t *testing.T) {
	identityTestCleanEnv(t)
	ov := map[string]string{
		"desktop_intl":   "9.9.9",
		"desktop_cn":     "8.8.8",
		"desktop_cli":    "7.7.7",
		"vscode_product": "1.2.3",
		"vscode_ide":     "1.234.5",
		"cli":            "3.4.5",
		"sdk":            "9.9.0",
		"node":           "v30.0.0",
	}

	h := NewIdentity("workbuddy", "intl", "uid-1", "tok-1", "", ov).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "WorkBuddy/9.9.9 workbuddy-ai/9.9.9 CLI/7.7.7"; got != want {
		t.Errorf("覆盖后的 workbuddy intl UA = %q, want %q", got, want)
	}
	if got := h.Get("X-IDE-Version"); got != "9.9.9" {
		t.Errorf("覆盖后的 workbuddy intl X-IDE-Version = %q, want 9.9.9", got)
	}

	h = NewIdentity("workbuddy", "cn", "uid-1", "tok-1", "", ov).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "WorkBuddy/8.8.8 WorkBuddy/8.8.8 CLI/7.7.7"; got != want {
		t.Errorf("覆盖后的 workbuddy cn UA = %q, want %q", got, want)
	}
	if got := h.Get("X-IDE-Version"); got != "8.8.8" {
		t.Errorf("覆盖后的 workbuddy cn X-IDE-Version = %q, want 8.8.8", got)
	}

	h = NewIdentity("vscode", "intl", "uid-1", "tok-1", "", ov).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "VSCode/1.234.5 CodeBuddy/1.2.3"; got != want {
		t.Errorf("覆盖后的 vscode UA = %q, want %q", got, want)
	}
	if h.Get("X-IDE-Version") != "1.234.5" || h.Get("X-Product-Version") != "1.2.3" {
		t.Errorf("覆盖后的 vscode 版本头 = %q / %q", h.Get("X-IDE-Version"), h.Get("X-Product-Version"))
	}

	h = NewIdentity("cli", "intl", "uid-1", "tok-1", "", ov).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "CLI/3.4.5 CodeBuddy/3.4.5"; got != want {
		t.Errorf("覆盖后的 CLI UA = %q, want %q", got, want)
	}
	if got := h.Get("X-IDE-Version"); got != "3.4.5" {
		t.Errorf("覆盖后的 CLI X-IDE-Version = %q, want 3.4.5", got)
	}
	if got := h.Get("x-stainless-package-version"); got != "9.9.0" {
		t.Errorf("覆盖后的 x-stainless-package-version = %q, want 9.9.0", got)
	}
	if got := h.Get("x-stainless-runtime-version"); got != "v30.0.0" {
		t.Errorf("覆盖后的 x-stainless-runtime-version = %q, want v30.0.0", got)
	}

	// NewIdentity 拷贝覆盖表：调用方之后改 map 不应影响身份。
	src := map[string]string{"cli": "4.5.6"}
	id := NewIdentity("cli", "intl", "uid-1", "tok-1", "", src)
	src["cli"] = "0.0.0"
	if got := id.Headers(Turn{}).Get("User-Agent"); got != "CLI/4.5.6 CodeBuddy/4.5.6" {
		t.Errorf("Identity.Versions 没有拷贝入参 map: %q", got)
	}

	// 未知键 / 空白值被忽略，未覆盖的键仍用默认表。
	h = NewIdentity("workbuddy", "intl", "uid-1", "tok-1", "",
		map[string]string{"bogus": "1.0", "desktop_intl": "   ", "desktop_cn": ""}).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "WorkBuddy/5.8.4 workbuddy-ai/5.8.4 CLI/2.161.0"; got != want {
		t.Errorf("非法覆盖不应改变默认 UA: %q", got)
	}
	// 直接字面量构造（没走 NewIdentity）时覆盖同样生效。
	h = Identity{Product: "vscode", Realm: "intl", UID: "u", Token: "t",
		Versions: map[string]string{"vscode_product": "5.5.5"}}.Headers(Turn{})
	if got, want := h.Get("User-Agent"), "VSCode/1.119.0 CodeBuddy/5.5.5"; got != want {
		t.Errorf("字面量 Identity.Versions 未生效: %q", got)
	}
}

func TestIdentityEnvVersionFallback(t *testing.T) {
	identityTestCleanEnv(t)
	t.Setenv("MUXPOOL2API_VSCODE_IDE_VERSION", "1.99.0")
	h := NewIdentity("vscode", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "VSCode/1.99.0 CodeBuddy/4.12.39997873"; got != want {
		t.Errorf("MUXPOOL2API_VSCODE_IDE_VERSION 未生效: %q, want %q", got, want)
	}
	h = NewIdentity("vscode", "intl", "uid-1", "tok-1", "", map[string]string{"vscode_ide": "2.0.0"}).Headers(Turn{})
	if got, want := h.Get("User-Agent"), "VSCode/2.0.0 CodeBuddy/4.12.39997873"; got != want {
		t.Errorf("覆盖应优先于 MUXPOOL2API_VSCODE_IDE_VERSION: %q, want %q", got, want)
	}

	t.Setenv("MUXPOOL2API_IDENTITY_NODE_VERSION", "v24.0.0")
	h = NewIdentity("cli", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
	if got := h.Get("x-stainless-runtime-version"); got != "v24.0.0" {
		t.Errorf("MUXPOOL2API_IDENTITY_NODE_VERSION 未生效: %q", got)
	}
	h = NewIdentity("cli", "intl", "uid-1", "tok-1", "", map[string]string{"node": "v25.1.1"}).Headers(Turn{})
	if got := h.Get("x-stainless-runtime-version"); got != "v25.1.1" {
		t.Errorf("node 覆盖应优先于环境变量: %q", got)
	}

	t.Setenv("MUXPOOL2API_IDENTITY_OS", "Windows")
	t.Setenv("MUXPOOL2API_IDENTITY_ARCH", "x64")
	h = NewIdentity("cli", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
	if h.Get("x-stainless-os") != "Windows" || h.Get("x-stainless-arch") != "x64" {
		t.Errorf("MUXPOOL2API_IDENTITY_OS / MUXPOOL2API_IDENTITY_ARCH 未生效: %q / %q",
			h.Get("x-stainless-os"), h.Get("x-stainless-arch"))
	}
}

func TestIdentityPrivateDataOverride(t *testing.T) {
	identityTestCleanEnv(t)

	type key struct{ product, realm string }
	defaults := map[key]string{
		{"workbuddy", "intl"}: "true",
		{"workbuddy", "cn"}:   "true",
		{"vscode", "intl"}:    "true",
		{"vscode", "cn"}:      "", // 国内站默认不发该头
		{"cli", "intl"}:       "false",
		{"cli", "cn"}:         "false",
	}
	for k, want := range defaults {
		h := NewIdentity(k.product, k.realm, "uid-1", "tok-1", "", nil).Headers(Turn{})
		if want == "" {
			if vals := h.Values("X-Private-Data"); len(vals) != 0 {
				t.Errorf("%s/%s 默认不应有 X-Private-Data: %q", k.product, k.realm, vals)
			}
			continue
		}
		if got := h.Get("X-Private-Data"); got != want {
			t.Errorf("%s/%s 默认 X-Private-Data = %q, want %q", k.product, k.realm, got, want)
		}
	}

	for _, product := range []string{"workbuddy", "vscode", "cli"} {
		for _, realm := range []string{"intl", "cn"} {
			for _, v := range []string{"true", "false"} {
				h := NewIdentity(product, realm, "uid-1", "tok-1", "",
					map[string]string{"private_data": v}).Headers(Turn{})
				if got := h.Get("X-Private-Data"); got != v {
					t.Errorf("%s/%s private_data=%q 覆盖失败: got %q", product, realm, v, got)
				}
			}
		}
	}
	// 键名与 Python 参数名 X-Private-Data 等写法都接受。
	for _, k := range []string{"X-Private-Data", "x_private_data", "private-data"} {
		h := NewIdentity("vscode", "cn", "uid-1", "tok-1", "", map[string]string{k: "true"}).Headers(Turn{})
		if got := h.Get("X-Private-Data"); got != "true" {
			t.Errorf("Versions 键 %q 应可覆盖 vscode/cn 的 X-Private-Data: got %q", k, got)
		}
	}
	// 不是 true/false 的值不算覆盖：vscode/cn 仍没有这个头。
	h := NewIdentity("vscode", "cn", "uid-1", "tok-1", "", map[string]string{"private_data": "yes"}).Headers(Turn{})
	if vals := h.Values("X-Private-Data"); len(vals) != 0 {
		t.Errorf("非法 private_data 值不应产生头: %q", vals)
	}
}

func TestIdentityTraceFormatInHeaders(t *testing.T) {
	identityTestCleanEnv(t)
	parseTP := func(t *testing.T, h http.Header) (trace, span string) {
		t.Helper()
		tp := h.Get("traceparent")
		if !identityReTraceparent.MatchString(tp) {
			t.Fatalf("traceparent 格式不对: %q", tp)
		}
		parts := strings.Split(tp, "-")
		return parts[1], parts[2]
	}

	t.Run("workbuddy", func(t *testing.T) {
		h := NewIdentity("workbuddy", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
		trace, span := parseTP(t, h)
		if h.Get("X-Trace-ID") != trace || h.Get("X-B3-TraceId") != trace {
			t.Errorf("X-Trace-ID / X-B3-TraceId 应等于 traceparent 的 traceId")
		}
		if h.Get("X-B3-SpanId") != span {
			t.Errorf("X-B3-SpanId 应等于 traceparent 的 spanId")
		}
		if h.Get("X-B3-Sampled") != "1" {
			t.Errorf("X-B3-Sampled = %q, want 1", h.Get("X-B3-Sampled"))
		}
		if got, want := h.Get("b3"), trace+"-"+span+"-1"; got != want {
			t.Errorf("workbuddy b3 = %q, want %q", got, want)
		}
		if !identityReB3Three.MatchString(h.Get("b3")) {
			t.Errorf("workbuddy b3 不是三段格式: %q", h.Get("b3"))
		}
		identityTestHeaderAbsent(t, h, "X-B3-ParentSpanId")
	})

	t.Run("cli", func(t *testing.T) {
		h := NewIdentity("cli", "intl", "uid-1", "tok-1", "sess-1", nil).Headers(Turn{})
		trace, span := parseTP(t, h)
		parent := h.Get("X-B3-ParentSpanId")
		if !identityReHex32V7.MatchString(trace) || len(span) != 16 || len(parent) != 16 {
			t.Errorf("CLI 链路 id 形态不对: trace=%q span=%q parent=%q", trace, span, parent)
		}
		if got, want := h.Get("b3"), trace+"-"+span+"-1-"+parent; got != want {
			t.Errorf("CLI b3 = %q, want %q", got, want)
		}
		if !identityReB3Four.MatchString(h.Get("b3")) {
			t.Errorf("CLI b3 不是四段格式: %q", h.Get("b3"))
		}
		if h.Get("X-Trace-ID") != trace || h.Get("X-B3-TraceId") != trace || h.Get("X-B3-SpanId") != span {
			t.Errorf("CLI 链路头之间不一致")
		}
		if h.Get("X-B3-Sampled") != "1" {
			t.Errorf("CLI X-B3-Sampled = %q, want 1", h.Get("X-B3-Sampled"))
		}
	})

	t.Run("vscode", func(t *testing.T) {
		h := NewIdentity("vscode", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
		identityTestHeaderAbsent(t, h, "traceparent")
		b3 := h.Get("b3")
		if !identityReB3Four.MatchString(b3) {
			t.Fatalf("vscode b3 应为四段格式: %q", b3)
		}
		parts := strings.Split(b3, "-")
		if parts[2] != "1" {
			t.Errorf("vscode b3 采样位 = %q, want 1", parts[2])
		}
		if h.Get("X-Trace-ID") != parts[0] || h.Get("X-B3-TraceId") != parts[0] {
			t.Errorf("vscode X-Trace-ID / X-B3-TraceId 应等于 b3 的 traceId")
		}
		if h.Get("X-B3-SpanId") != parts[1] {
			t.Errorf("vscode X-B3-SpanId 应等于 b3 的 spanId")
		}
		if h.Get("X-B3-ParentSpanId") != parts[3] {
			t.Errorf("vscode X-B3-ParentSpanId 应等于 b3 的第四段")
		}
		if h.Get("X-B3-Sampled") != "1" {
			t.Errorf("vscode X-B3-Sampled = %q, want 1", h.Get("X-B3-Sampled"))
		}
		// 每次调用都应是新的链路。
		h2 := NewIdentity("vscode", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
		if h2.Get("X-Trace-ID") == h.Get("X-Trace-ID") {
			t.Errorf("vscode 每次调用应生成新的链路 id")
		}
	})
}

func TestIdentityTraceHeaderHelpers(t *testing.T) {
	for _, withParent := range []bool{false, true} {
		name := "with_parent=false"
		if withParent {
			name = "with_parent=true"
		}
		t.Run(name, func(t *testing.T) {
			h := TraceHeaders(withParent)
			wantLen := 6
			if withParent {
				wantLen = 7
			}
			if len(h) != wantLen {
				t.Errorf("TraceHeaders(%v) 应恰好 %d 个键，got %d: %v", withParent, wantLen, len(h), h)
			}
			tp := h["traceparent"]
			if !identityReTraceparent.MatchString(tp) {
				t.Fatalf("traceparent 格式不对: %q", tp)
			}
			parts := strings.Split(tp, "-")
			trace, span := parts[1], parts[2]
			if h["X-Trace-ID"] != trace || h["X-B3-TraceId"] != trace || h["X-B3-SpanId"] != span {
				t.Errorf("TraceHeaders 的 X-Trace-ID/X-B3-* 与 traceparent 不一致: %v", h)
			}
			if h["X-B3-Sampled"] != "1" {
				t.Errorf("X-B3-Sampled = %q, want 1", h["X-B3-Sampled"])
			}
			if withParent {
				parent, ok := h["X-B3-ParentSpanId"]
				if !ok || len(parent) != 16 {
					t.Fatalf("with_parent=true 应有 16hex 的 X-B3-ParentSpanId: %q", parent)
				}
				if h["b3"] != trace+"-"+span+"-1-"+parent {
					t.Errorf("b3 = %q, want %q", h["b3"], trace+"-"+span+"-1-"+parent)
				}
				if !identityReB3Four.MatchString(h["b3"]) {
					t.Errorf("b3 不是四段格式: %q", h["b3"])
				}
			} else {
				if _, ok := h["X-B3-ParentSpanId"]; ok {
					t.Errorf("with_parent=false 不应有 X-B3-ParentSpanId")
				}
				if h["b3"] != trace+"-"+span+"-1" {
					t.Errorf("b3 = %q, want %q", h["b3"], trace+"-"+span+"-1")
				}
				if !identityReB3Three.MatchString(h["b3"]) {
					t.Errorf("b3 不是三段格式: %q", h["b3"])
				}
			}
		})
	}

	// 两次调用应各生成一套新链路。
	a, b := TraceHeaders(false), TraceHeaders(false)
	if a["X-Trace-ID"] == b["X-Trace-ID"] || a["X-B3-SpanId"] == b["X-B3-SpanId"] {
		t.Errorf("TraceHeaders 每次调用应生成新的 trace/span")
	}

	v := VSCodeTraceHeaders()
	if len(v) != 6 {
		t.Errorf("VSCodeTraceHeaders 应恰好 6 个键，got %d: %v", len(v), v)
	}
	if _, ok := v["traceparent"]; ok {
		t.Errorf("VSCodeTraceHeaders 不应带 traceparent")
	}
	parts := strings.Split(v["b3"], "-")
	if len(parts) != 4 || parts[2] != "1" {
		t.Fatalf("vscode b3 应为四段且采样位为 1: %q", v["b3"])
	}
	if v["X-Trace-ID"] != parts[0] || v["X-B3-TraceId"] != parts[0] {
		t.Errorf("vscode X-Trace-ID / X-B3-TraceId 应等于 b3 的 traceId")
	}
	if v["X-B3-SpanId"] != parts[1] {
		t.Errorf("vscode X-B3-SpanId 应等于 b3 的 spanId")
	}
	if v["X-B3-ParentSpanId"] != parts[3] {
		t.Errorf("vscode X-B3-ParentSpanId 应等于 b3 的第四段")
	}
	if v["X-B3-Sampled"] != "1" {
		t.Errorf("vscode X-B3-Sampled = %q, want 1", v["X-B3-Sampled"])
	}
	v2 := VSCodeTraceHeaders()
	if v2["X-Trace-ID"] == v["X-Trace-ID"] {
		t.Errorf("VSCodeTraceHeaders 每次调用应生成新的 trace id")
	}
	if !identityReB3Four.MatchString(v2["b3"]) {
		t.Errorf("vscode b3 不是四段格式: %q", v2["b3"])
	}
}

func TestIdentityVSCodeRequestTraceAndModel(t *testing.T) {
	identityTestCleanEnv(t)
	id := NewIdentity("vscode", "intl", "uid-1", "tok-1", "", nil)
	h1 := id.Headers(Turn{})
	h2 := id.Headers(Turn{})
	for i, h := range []http.Header{h1, h2} {
		if got := h.Get("X-Request-Trace-Id"); !identityReUUID4.MatchString(got) {
			t.Errorf("第 %d 次 X-Request-Trace-Id 应为带连字符的 UUIDv4: %q", i+1, got)
		}
	}
	if h1.Get("X-Request-Trace-Id") == h2.Get("X-Request-Trace-Id") {
		t.Errorf("X-Request-Trace-Id 应每请求新生成")
	}
	identityTestHeaderAbsent(t, h1, "X-Model-ID", "monitor_promptPrepareStartTime", "monitor_httpSendTime")

	// 只有 VSCode 身份 + Model 非空才带 X-Model-ID 和两个毫秒时间戳。
	before := time.Now().UnixMilli()
	idm := id
	idm.Model = "glm-5.2"
	hm := idm.Headers(Turn{})
	after := time.Now().UnixMilli()
	if got := hm.Get("X-Model-ID"); got != "glm-5.2" {
		t.Errorf("vscode X-Model-ID = %q, want glm-5.2", got)
	}
	ts1, err := strconv.ParseInt(hm.Get("monitor_promptPrepareStartTime"), 10, 64)
	if err != nil {
		t.Fatalf("monitor_promptPrepareStartTime 不是毫秒整数: %q", hm.Get("monitor_promptPrepareStartTime"))
	}
	ts2, err := strconv.ParseInt(hm.Get("monitor_httpSendTime"), 10, 64)
	if err != nil {
		t.Fatalf("monitor_httpSendTime 不是毫秒整数: %q", hm.Get("monitor_httpSendTime"))
	}
	if ts1 != ts2 {
		t.Errorf("两个 monitor 时间戳应相等: %d vs %d", ts1, ts2)
	}
	if ts1 < before || ts1 > after {
		t.Errorf("monitor 时间戳 %d 不在本次调用窗口 [%d, %d] 内", ts1, before, after)
	}
	for _, product := range []string{"workbuddy", "cli"} {
		other := NewIdentity(product, "intl", "uid-1", "tok-1", "", nil)
		other.Model = "glm-5.2"
		h := other.Headers(Turn{})
		identityTestHeaderAbsent(t, h, "X-Model-ID", "monitor_promptPrepareStartTime", "monitor_httpSendTime")
	}
}

func TestIdentityDesktopChatCompatEnv(t *testing.T) {
	identityTestCleanEnv(t)
	id := NewIdentity("workbuddy", "intl", "uid-1", "tok-1", "", nil)
	h := id.Headers(Turn{})
	identityTestHeaderAbsent(t, h, "x-stainless-lang", "x-stainless-package-version", "X-B3-ParentSpanId")
	if strings.Count(h.Get("b3"), "-") != 2 {
		t.Errorf("默认桌面端 b3 应为三段: %q", h.Get("b3"))
	}

	t.Setenv("MUXPOOL2API_DESKTOP_CHAT_COMPAT", "1")
	h = id.Headers(Turn{})
	identityTestWantHeaders(t, h, map[string]string{
		"x-stainless-lang":            "js",
		"x-stainless-package-version": "6.25.0",
		"x-stainless-os":              "MacOS",
		"x-stainless-arch":            "arm64",
		"x-stainless-runtime":         "node",
		"x-stainless-runtime-version": "v22.21.1",
		"x-stainless-retry-count":     "0",
	})
	// 桌面端请求超时预算未核实，compat 下也不抄 CLI 的 x-stainless-timeout。
	identityTestHeaderAbsent(t, h, "x-stainless-timeout")
	parent := h.Get("X-B3-ParentSpanId")
	if len(parent) != 16 {
		t.Errorf("compat 桌面端应有 16hex 的 X-B3-ParentSpanId: %q", parent)
	}
	if !strings.HasPrefix(h.Get("b3"), h.Get("X-Trace-ID")+"-"+h.Get("X-B3-SpanId")+"-1-"+parent) {
		t.Errorf("compat 桌面端 b3 应为四段且尾段等于父 span: %q", h.Get("b3"))
	}
	if !identityReTraceparent.MatchString(h.Get("traceparent")) {
		t.Errorf("compat 桌面端 traceparent 格式不对: %q", h.Get("traceparent"))
	}

	// CLI 在非 compat 下也带全部 x-stainless-*（含 timeout）。
	hc := NewIdentity("cli", "intl", "uid-1", "tok-1", "", nil).Headers(Turn{})
	if hc.Get("x-stainless-timeout") != "1200" {
		t.Errorf("CLI x-stainless-timeout = %q, want 1200", hc.Get("x-stainless-timeout"))
	}

	// 只有 strip 后等于 "1" 才开启 compat（与 Python .strip() == "1" 一致）。
	for _, v := range []string{"true", "0", "yes", ""} {
		t.Setenv("MUXPOOL2API_DESKTOP_CHAT_COMPAT", v)
		h = id.Headers(Turn{})
		identityTestHeaderAbsent(t, h, "x-stainless-lang", "X-B3-ParentSpanId")
	}
	t.Setenv("MUXPOOL2API_DESKTOP_CHAT_COMPAT", " 1 ")
	h = id.Headers(Turn{})
	if h.Get("x-stainless-lang") != "js" || h.Get("X-B3-ParentSpanId") == "" {
		t.Errorf("带空白的 \" 1 \" 应等同于 1（Python strip 语义）")
	}
}

func TestIdentityPrepareBodyCLI(t *testing.T) {
	identityTestCleanEnv(t)
	id := NewIdentity("cli", "intl", "uid-1", "tok-1", "sess-1", nil)
	const body = `{
  "model": "glm-5.2",
  "metadata": {"trace": "secret"},
  "conversation_id": "conv-old",
  "previous_response_id": "resp-old",
  "messages": [{"role": "user", "content": "你好 <b>&\"quoted\""}],
  "stream": true,
  "temperature": 0.7,
  "cache_retention": "short",
  "nested": {"a": 1, "b": [1, 2, 3]}
}`
	bodyCopy := []byte(body)
	payload, hdr, err := id.PrepareBody([]byte(body))
	if err != nil {
		t.Fatalf("PrepareBody: %v", err)
	}
	if string([]byte(body)) != string(bodyCopy) {
		t.Errorf("PrepareBody 不应修改调用方的入参")
	}
	if got := hdr.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
	if len(payload) < 18 || payload[0] != 0x1f || payload[1] != 0x8b || payload[2] != 8 {
		t.Fatalf("payload 不是 gzip 字节: % x", payload[:min(len(payload), 8)])
	}
	if got := binary.LittleEndian.Uint32(payload[4:8]); got != 0 {
		t.Errorf("gzip 头 mtime = %d, want 0", got)
	}

	raw := identityTestGunzip(t, payload)
	if bytes.Contains(raw, []byte("\n")) || bytes.Contains(raw, []byte("\r")) {
		t.Errorf("紧凑 JSON 不应有换行: %q", raw)
	}
	if !json.Valid(raw) {
		t.Fatalf("解压后的 payload 不是合法 JSON: %q", raw)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	for _, k := range []string{"metadata", "conversation_id", "previous_response_id"} {
		if _, ok := got[k]; ok {
			t.Errorf("CLI 请求体应剔除 %s，实际还在: %v", k, got[k])
		}
	}
	if got["cache_retention"] != "long" {
		t.Errorf("cache_retention = %v, want long", got["cache_retention"])
	}

	var orig map[string]any
	if err := json.Unmarshal([]byte(body), &orig); err != nil {
		t.Fatalf("原 body 不合法: %v", err)
	}
	if got["model"] != "glm-5.2" {
		t.Errorf("model 被改了: %v", got["model"])
	}
	if got["stream"] != true {
		t.Errorf("stream 被改了: %v", got["stream"])
	}
	if got["temperature"] != 0.7 {
		t.Errorf("temperature 被改了: %v", got["temperature"])
	}
	gotContent := got["messages"].([]any)[0].(map[string]any)["content"].(string)
	wantContent := orig["messages"].([]any)[0].(map[string]any)["content"].(string)
	if gotContent != wantContent {
		t.Errorf("messages 内容被改了: %q, want %q", gotContent, wantContent)
	}
	if gotContent != `你好 <b>&"quoted"` {
		t.Errorf("messages 内容不是原始值: %q", gotContent)
	}
	nested := got["nested"].(map[string]any)
	if nested["a"] != float64(1) || len(nested["b"].([]any)) != 3 {
		t.Errorf("nested 被改了: %v", nested)
	}

	// 紧凑 + 非 ASCII 不转义 + HTML 字符不转义。
	if !bytes.Contains(raw, []byte(`"cache_retention":"long"`)) {
		t.Errorf("紧凑形态缺少 %q: %s", `"cache_retention":"long"`, raw)
	}
	if !bytes.Contains(raw, []byte(`"model":"glm-5.2"`)) {
		t.Errorf("紧凑形态不应有冒号后的空格: %s", raw)
	}
	if !bytes.Contains(raw, []byte("你好")) {
		t.Errorf("非 ASCII 不应被转义: %s", raw)
	}
	if bytes.Contains(raw, []byte(`\u4f60`)) || bytes.Contains(raw, []byte(`\u003c`)) || bytes.Contains(raw, []byte(`\u0026`)) {
		t.Errorf("不应出现 \\u 转义: %s", raw)
	}

	// 同一请求体每次压出同样的字节（mtime=0 的确定性）。
	p2, h2, err := id.PrepareBody([]byte(body))
	if err != nil {
		t.Fatalf("第二次 PrepareBody: %v", err)
	}
	if !bytes.Equal(payload, p2) {
		t.Errorf("同一请求体的 gzip 字节应可复现")
	}
	if h2.Get("Content-Encoding") != "gzip" {
		t.Errorf("第二次 Content-Encoding = %q", h2.Get("Content-Encoding"))
	}

	// 空对象也能处理，并被注入 cache_retention。
	pEmpty, _, err := id.PrepareBody([]byte("{}"))
	if err != nil {
		t.Fatalf("空对象 PrepareBody: %v", err)
	}
	rawEmpty := identityTestGunzip(t, pEmpty)
	if string(rawEmpty) != `{"cache_retention":"long"}` {
		t.Errorf("空对象 CLI payload = %q", rawEmpty)
	}
}

func TestIdentityPrepareBodyNonCLI(t *testing.T) {
	identityTestCleanEnv(t)
	body := []byte(`{"model":"m","metadata":{"a":1},"conversation_id":"c","previous_response_id":"p","cache_retention":"short","messages":[]}`)

	// workbuddy：只做紧凑 JSON，不压缩、不剔除、不注入。
	payload, hdr, err := NewIdentity("workbuddy", "intl", "uid-1", "tok-1", "", nil).PrepareBody(body)
	if err != nil {
		t.Fatalf("workbuddy PrepareBody: %v", err)
	}
	if len(hdr.Values("Content-Encoding")) != 0 {
		t.Errorf("workbuddy 不应带 Content-Encoding: %q", hdr.Values("Content-Encoding"))
	}
	if bytes.Contains(payload, []byte("\n")) || !json.Valid(payload) {
		t.Errorf("workbuddy payload 应是紧凑 JSON: %q", payload)
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("workbuddy payload 不合法: %v", err)
	}
	if m["metadata"] == nil || m["conversation_id"] != "c" || m["previous_response_id"] != "p" {
		t.Errorf("workbuddy 不应剔除字段: %v", m)
	}
	if m["cache_retention"] != "short" {
		t.Errorf("workbuddy 不应改 cache_retention: %v", m["cache_retention"])
	}

	// 未带 cache_retention 的 workbuddy 请求体也不被注入。
	payload, _, err = NewIdentity("workbuddy", "intl", "uid-1", "tok-1", "", nil).PrepareBody([]byte(`{"model":"m"}`))
	if err != nil {
		t.Fatalf("workbuddy PrepareBody: %v", err)
	}
	m = nil
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("workbuddy payload 不合法: %v", err)
	}
	if _, ok := m["cache_retention"]; ok {
		t.Errorf("workbuddy 不应注入 cache_retention: %v", m)
	}

	// vscode：官方 RequestBodyGzip=true → 压缩，但不剔除字段、不注入 cache_retention。
	payload, hdr, err = NewIdentity("vscode", "intl", "uid-1", "tok-1", "", nil).PrepareBody(body)
	if err != nil {
		t.Fatalf("vscode PrepareBody: %v", err)
	}
	if hdr.Get("Content-Encoding") != "gzip" {
		t.Errorf("vscode Content-Encoding = %q, want gzip", hdr.Get("Content-Encoding"))
	}
	raw := identityTestGunzip(t, payload)
	m = nil
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("vscode payload 不合法: %v", err)
	}
	if m["metadata"] == nil || m["conversation_id"] != "c" || m["previous_response_id"] != "p" {
		t.Errorf("vscode 不应剔除字段: %v", m)
	}
	if m["cache_retention"] != "short" {
		t.Errorf("vscode 不应改 cache_retention: %v", m["cache_retention"])
	}
}

func TestIdentityPrepareBodyErrors(t *testing.T) {
	identityTestCleanEnv(t)
	id := NewIdentity("cli", "intl", "uid-1", "tok-1", "", nil)
	bad := []string{
		"",
		"{",
		"[]",
		`"str"`,
		"null",
		"42",
		`{"a":1}{"b":2}`,
		`{"a":1} trailing`,
	}
	for _, b := range bad {
		payload, hdr, err := id.PrepareBody([]byte(b))
		if err == nil {
			t.Errorf("PrepareBody(%q) 应返回错误", b)
			continue
		}
		if payload != nil || hdr != nil {
			t.Errorf("PrepareBody(%q) 出错时应返回 nil payload/header", b)
		}
	}
}

func TestIdentityGzipBody(t *testing.T) {
	data := []byte(`{"a":1,"msg":"你好"}`)
	g1, err := GzipBody(data)
	if err != nil {
		t.Fatalf("GzipBody: %v", err)
	}
	g2, err := GzipBody(data)
	if err != nil {
		t.Fatalf("GzipBody 第二次: %v", err)
	}
	if !bytes.Equal(g1, g2) {
		t.Errorf("GzipBody 对同一输入应产生相同字节（mtime=0）")
	}
	if len(g1) < 18 || g1[0] != 0x1f || g1[1] != 0x8b || g1[2] != 8 {
		t.Fatalf("GzipBody 输出不是 gzip/deflate: % x", g1[:min(len(g1), 8)])
	}
	if got := binary.LittleEndian.Uint32(g1[4:8]); got != 0 {
		t.Errorf("gzip 头 mtime = %d, want 0", got)
	}
	if raw := identityTestGunzip(t, g1); !bytes.Equal(raw, data) {
		t.Errorf("解压结果 = %q, want %q", raw, data)
	}
	// 空输入也可压缩/解压。
	ge, err := GzipBody(nil)
	if err != nil {
		t.Fatalf("GzipBody(nil): %v", err)
	}
	if raw := identityTestGunzip(t, ge); len(raw) != 0 {
		t.Errorf("GzipBody(nil) 解压结果应为空: %q", raw)
	}
}

func TestIdentityUUID7FormatAndMonotonic(t *testing.T) {
	start := time.Now().UnixMilli()
	const n = 2000
	ids := make([]string, n)
	seen := make(map[string]struct{}, n)
	for i := range ids {
		id := UUID7()
		ids[i] = id
		if !identityReDashedV7.MatchString(id) {
			t.Fatalf("UUID7 形态不对（版本位/变体位）: %q", id)
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			t.Fatalf("uuid.Parse(%q): %v", id, err)
		}
		if parsed.Version() != uuid.Version(7) {
			t.Errorf("UUID7 的版本 = %v, want 7", parsed.Version())
		}
		if parsed.Variant() != uuid.RFC4122 {
			t.Errorf("UUID7 的变体 = %v, want RFC4122", parsed.Variant())
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("UUID7 出现重复: %q", id)
		}
		seen[id] = struct{}{}
	}
	end := time.Now().UnixMilli()

	// 字符串字典序即字节序（定长小写 hex）：必须严格递增。
	for i := 1; i < n; i++ {
		if ids[i] <= ids[i-1] {
			t.Fatalf("UUID7 非严格递增: ids[%d]=%s <= ids[%d]=%s", i, ids[i], i-1, ids[i-1])
		}
	}
	// 时间戳段（前 48 位毫秒）非降，且落在本次调用窗口内。
	prev := uint64(0)
	for i, id := range ids {
		hexStr := strings.ReplaceAll(id, "-", "")
		ms, err := strconv.ParseUint(hexStr[:12], 16, 64)
		if err != nil {
			t.Fatalf("解析 UUID7 时间戳失败: %v", err)
		}
		if ms < prev {
			t.Fatalf("UUID7 时间戳段回退: ids[%d] ms=%d < prev=%d", i, ms, prev)
		}
		if ms < uint64(start)-1 || ms > uint64(end)+1 {
			t.Errorf("UUID7 时间戳 %d 不在调用窗口 [%d, %d] 内", ms, start, end)
		}
		prev = ms
	}
}

func TestIdentityNewMessageIDs(t *testing.T) {
	seen := make(map[string]struct{}, 500)
	for i := 0; i < 500; i++ {
		id := NewMessageID()
		if len(id) != 32 || !identityReHex32V7.MatchString(id) {
			t.Fatalf("NewMessageID 应为 32hex 的 UUIDv7: %q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("NewMessageID 出现重复: %q", id)
		}
		seen[id] = struct{}{}
	}
	a, b := NewTurnRequestID(), NewTurnRequestID()
	for _, id := range []string{a, b} {
		if !identityReHex32V7.MatchString(id) {
			t.Errorf("NewTurnRequestID 应为 32hex 的 UUIDv7: %q", id)
		}
	}
	if a == b {
		t.Errorf("NewTurnRequestID 每次调用应不同")
	}
}
