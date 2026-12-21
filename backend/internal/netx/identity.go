package netx

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 三套出站身份的产品名。
const (
	// ProductWorkBuddy 是 WorkBuddy 独立桌面客户端身份。
	ProductWorkBuddy = "workbuddy"
	// ProductVSCode 是官方 VSCode 扩展身份。
	ProductVSCode = "vscode"
	// ProductCLI 是官方 CodeBuddy CLI 身份。
	ProductCLI = "cli"
)

// CNChatBaseDefault 是国内版对话上游的默认 base；可被环境变量
// MUXPOOL2API_CN_CHAT_UPSTREAM 覆盖（覆盖只挪「往哪发」，不挪 X-Domain 兜底值）。
const CNChatBaseDefault = "https://copilot.tencent.com"

// 以下默认版本号与 现有实现 的 _VERSION_DEFAULTS 一致。
const (
	identityDesktopVersionIntl  = "5.8.4"
	identityDesktopVersionCN    = "5.8.3"
	identityDesktopCLIVersion   = "2.161.0"
	identityVSCodeProductVer    = "4.12.39997873"
	identityVSCodeIDEVersion    = "1.119.0"
	identityCLIDefaultVersion   = "2.168.2"
	identitySDKDefaultVersion   = "6.25.0"
	identityNodeDefaultVersion  = "v22.21.1"
	identityVSCodeEnvID         = "production"
	identityCLIAgentRuntime     = "other"
	identityRequestEncodingGzip = "gzip"
	identityCLICacheRetention   = "long"
)

// identityVersionDefaults 是核对过的默认版本表，键名与 Python 的
// _VERSION_DEFAULTS 完全一致（settings.identity_versions 的键也用这一组）。
var identityVersionDefaults = map[string]string{
	"desktop_intl":   identityDesktopVersionIntl,
	"desktop_cn":     identityDesktopVersionCN,
	"desktop_cli":    identityDesktopCLIVersion,
	"vscode_product": identityVSCodeProductVer,
	"vscode_ide":     identityVSCodeIDEVersion,
	"cli":            identityCLIDefaultVersion,
	"sdk":            identitySDKDefaultVersion,
	"node":           identityNodeDefaultVersion,
}

// IdentityVersionDefaults 返回内置身份版本默认值的浅拷贝，供设置面板展示占位默认值。
func IdentityVersionDefaults() map[string]string {
	out := make(map[string]string, len(identityVersionDefaults))
	for k, v := range identityVersionDefaults {
		out[k] = v
	}
	return out
}

// identityCLIBodyDropFields 是 CLI 身份下必须从 chat 请求体顶层剔除的字段
// （实现 CLI_BODY_DROP_FIELDS）。
var identityCLIBodyDropFields = []string{"metadata", "conversation_id", "previous_response_id"}

// Identity 描述一次出站请求的身份（产品族 + realm + 账号）。
type Identity struct {
	Product    string            // workbuddy | vscode | cli
	Realm      string            // intl | cn
	UID        string            // 账号 uid；空时 X-User-Id 用 anonymous
	Token      string            // OAuth 访问令牌或静态 API Key（ck_/pt_ 前缀）
	SessionKey string            // 会话键，用于 CLI 派生 conversation id
	Versions   map[string]string // settings.identity_versions 覆盖
	Model      string            // 可选：VSCode 身份的 X-Model-ID；其它身份忽略
}

// Turn 描述一轮对话内的请求 ID 家族。
//
// 推荐用法：在一轮 user send 开始时准备一次 Turn，重试循环里复用：
//
//	turn := Turn{RootRequestID: NewTurnRequestID()}
//	for attempt := 0; attempt < n; attempt++ {
//		h := ident.Headers(turn) // RequestID / MessageID 留空则每个请求新生成
//		...
//	}
//
// 留空字段由 Headers 按身份补齐；非空字段以调用方给的值为准。
// RootRequestID 只对桌面端 / CLI 生效（X-Conversation-Request-ID 与
// X-Root-Request-ID 同值，跨重试复用）；VSCode 的 X-Conversation-Request-ID
// 与 X-Request-ID 是同一个每请求 requestId，由 RequestID（留空则新生成）决定。
type Turn struct {
	ConversationID string // 每轮稳定；空时 CLI 按 (UID, SessionKey) 派生，桌面端/VSCode 新生成
	RootRequestID  string // 每轮 user send 复用（跨重试）；空时本次调用新生成
	RequestID      string // 每请求新生成；空时按身份取默认值
	MessageID      string // 每请求新生成；空时本次调用新生成
}

// NormalizeProduct 把各种写法收敛成 workbuddy、vscode 或 cli；空/未知值回落为桌面端。
func NormalizeProduct(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "workbuddy", "wb", "desktop":
		return ProductWorkBuddy
	case "vscode", "vsc", "ide":
		return ProductVSCode
	case "cli", "codebuddy":
		return ProductCLI
	default:
		return ProductWorkBuddy
	}
}

// identityRealm 把 realm 收敛成 "cn" 或 "intl"（与 Python 一致只把 cn 当国内站，
// 这里对大小写与首尾空白略宽容，其余一律 intl）。
func identityRealm(realm string) string {
	if strings.EqualFold(strings.TrimSpace(realm), "cn") {
		return "cn"
	}
	return "intl"
}

// identityCNChatBase 读 MUXPOOL2API_CN_CHAT_UPSTREAM：合法 http(s) 基址生效，其余回落默认。
// 第二个返回值是被忽略的原始值（与 Python 的 CN_CHAT_BASE_IGNORED 同义）。
func identityCNChatBase() (string, string) {
	raw := strings.TrimSpace(os.Getenv("MUXPOOL2API_CN_CHAT_UPSTREAM"))
	if raw == "" {
		return CNChatBaseDefault, ""
	}
	base := strings.TrimRight(raw, "/")
	scheme, host, ok := strings.Cut(base, "://")
	if !ok || host == "" || (scheme != "http" && scheme != "https") {
		return CNChatBaseDefault, raw
	}
	return base, ""
}

// Endpoint 返回该身份 chat 请求的 base URL。
//
// intl 三个产品都走 https://www.workbuddy.ai；cn 的 vscode 走
// https://www.workbuddy.cn，桌面端 / CLI 走 CN_CHAT_BASE（默认
// https://copilot.tencent.com，可被 MUXPOOL2API_CN_CHAT_UPSTREAM 覆盖）。
// error 仅为将来配置校验预留，当前总是 nil。
func Endpoint(realm, product string) (string, error) {
	if identityRealm(realm) == "cn" {
		if NormalizeProduct(product) == ProductVSCode {
			return "https://www.workbuddy.cn", nil
		}
		base, _ := identityCNChatBase()
		return base, nil
	}
	return "https://www.workbuddy.ai", nil
}

// DomainForRealm 返回 X-Domain 的兜底值（预设桌面端）：cn 是 copilot.tencent.com，
// intl 是 www.workbuddy.ai。MUXPOOL2API_CN_CHAT_UPSTREAM 不改变它。
func DomainForRealm(realm string) string {
	if identityRealm(realm) == "cn" {
		return "copilot.tencent.com"
	}
	return "www.workbuddy.ai"
}

// identityDomain 返回某身份 X-Domain 的兜底值（cn 的 vscode 是 www.workbuddy.cn）。
func identityDomain(realm, product string) string {
	if identityRealm(realm) == "cn" {
		if NormalizeProduct(product) == ProductVSCode {
			return "www.workbuddy.cn"
		}
		return "copilot.tencent.com"
	}
	return "www.workbuddy.ai"
}

// NewIdentity 构造一个身份；overrides 会被拷贝，调用方后续改 map 不影响它。
func NewIdentity(product, realm, uid, token, sessionKey string, overrides map[string]string) Identity {
	return Identity{
		Product:    NormalizeProduct(product),
		Realm:      identityRealm(realm),
		UID:        uid,
		Token:      token,
		SessionKey: sessionKey,
		Versions:   identityCloneVersions(overrides),
	}
}

// identityCloneVersions 拷贝覆盖表并做与 Python configure_versions 同样的清洗：
// 只保留已知版本键与 X-Private-Data 覆盖键，值 trim 后非空才生效。
func identityCloneVersions(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	clean := make(map[string]string, len(src))
	for key := range identityVersionDefaults {
		if v := strings.TrimSpace(src[key]); v != "" {
			clean[key] = v
		}
	}
	// X-Private-Data 的覆盖不走版本表，但同样由 settings 的覆盖 map 带进来，
	// 这里必须保留（identityPrivateDataOverride 会再校验 true/false）。
	for key, raw := range src {
		norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(key), "-", "_"))
		if norm != "private_data" && norm != "x_private_data" {
			continue
		}
		if v := strings.TrimSpace(raw); v != "" {
			clean[key] = v
		}
	}
	if len(clean) == 0 {
		return nil
	}
	return clean
}

// identityVersion 取版本值：Identity.Versions 优先，否则默认表。
// 注意 Versions 可能来自调用方直接构造的字面量（没经过 NewIdentity 清洗），
// 这里仍然做一次 trim 并忽略空值。
func identityVersion(overrides map[string]string, key string) string {
	if v := strings.TrimSpace(overrides[key]); v != "" {
		return v
	}
	return identityVersionDefaults[key]
}

// identityDesktopVersion 返回桌面端在该 realm 的版本号。
func identityDesktopVersion(overrides map[string]string, realm string) string {
	if realm == "cn" {
		return identityVersion(overrides, "desktop_cn")
	}
	return identityVersion(overrides, "desktop_intl")
}

// identityDesktopUA 拼出桌面端 UA（各 realm 的 product 段不同）。
func identityDesktopUA(overrides map[string]string, realm string) string {
	app := identityDesktopVersion(overrides, realm)
	cli := identityVersion(overrides, "desktop_cli")
	product := "workbuddy-ai"
	if realm == "cn" {
		product = "WorkBuddy"
	}
	return "WorkBuddy/" + app + " " + product + "/" + app + " CLI/" + cli
}

// identityVSCodeIDEVersionOf 返回宿主 VSCode 版本：覆盖 > MUXPOOL2API_VSCODE_IDE_VERSION > 默认。
func identityVSCodeIDEVersionOf(overrides map[string]string) string {
	if v := strings.TrimSpace(overrides["vscode_ide"]); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("MUXPOOL2API_VSCODE_IDE_VERSION")); v != "" {
		return v
	}
	return identityVSCodeIDEVersion
}

// identityVSCodeUA 拼出 VSCode 扩展 UA：VSCode/<宿主> CodeBuddy/<扩展>。
func identityVSCodeUA(overrides map[string]string) string {
	return "VSCode/" + identityVSCodeIDEVersionOf(overrides) + " CodeBuddy/" +
		identityVersion(overrides, "vscode_product")
}

// identityCLIUA 拼出官方 CLI 的两段 UA。
func identityCLIUA(overrides map[string]string) string {
	ver := identityVersion(overrides, "cli")
	return "CLI/" + ver + " CodeBuddy/" + ver
}

// identityNodeVersionOf 返回 x-stainless-runtime-version：覆盖 > 环境变量 > 默认。
func identityNodeVersionOf(overrides map[string]string) string {
	if v := strings.TrimSpace(overrides["node"]); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("MUXPOOL2API_IDENTITY_NODE_VERSION")); v != "" {
		return v
	}
	return identityNodeDefaultVersion
}

// identityOS 返回 x-stainless-os：MUXPOOL2API_IDENTITY_OS 优先，否则按宿主映射成
// Windows / MacOS / Linux（与 Python 的 _identity_os 一致）。
func identityOS() string {
	if v := strings.TrimSpace(os.Getenv("MUXPOOL2API_IDENTITY_OS")); v != "" {
		return v
	}
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "MacOS"
	case "linux":
		return "Linux"
	default:
		return runtime.GOOS
	}
}

// identityArch 返回 x-stainless-arch：MUXPOOL2API_IDENTITY_ARCH 优先，否则按宿主映射成
// x64 / arm64 / ia32（与 Python 的 _identity_arch 一致）。
func identityArch() string {
	if v := strings.TrimSpace(os.Getenv("MUXPOOL2API_IDENTITY_ARCH")); v != "" {
		return v
	}
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	case "386":
		return "ia32"
	default:
		return runtime.GOARCH
	}
}

// identityStainlessHeaders 返回官方 OpenAI Node SDK 6.25.0 的 x-stainless-* 头
// （键为小写，与 Python cli_stainless_headers 的 wire 形态一致）。
func identityStainlessHeaders(overrides map[string]string) map[string]string {
	return map[string]string{
		"x-stainless-lang":            "js",
		"x-stainless-package-version": identityVersion(overrides, "sdk"),
		"x-stainless-os":              identityOS(),
		"x-stainless-arch":            identityArch(),
		"x-stainless-runtime":         "node",
		"x-stainless-runtime-version": identityNodeVersionOf(overrides),
		"x-stainless-retry-count":     "0",
		"x-stainless-timeout":         "1200",
	}
}

// identityDesktopChatCompatEnabled 对应当前 Python 的 MUXPOOL2API_DESKTOP_CHAT_COMPAT：
// 只有精确的 "1" 才给桌面端补 SDK 指纹头与父 span。
func identityDesktopChatCompatEnabled() bool {
	return strings.TrimSpace(os.Getenv("MUXPOOL2API_DESKTOP_CHAT_COMPAT")) == "1"
}

// identityPrivateDataOverride 在 Versions 里找 X-Private-Data 的覆盖：
// 接受 "private_data" / "x_private_data" / "X-Private-Data" 等写法，值只认
// true / false（与 Python private_data in ("true", "false") 同义）。
func identityPrivateDataOverride(overrides map[string]string) (string, bool) {
	for key, raw := range overrides {
		norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(key), "-", "_"))
		if norm != "private_data" && norm != "x_private_data" {
			continue
		}
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "true" || val == "false" {
			return val, true
		}
	}
	return "", false
}

// Headers 构造这一轮出站请求的身份标头。
//
// 三个产品族的头族严格对齐 现有实现 的 build_identity_headers：
//
//   - workbuddy：桌面端头族（X-IDE-* / X-Agent-* / X-Product / X-Domain），
//     X-Request-ID = X-Conversation-Message-ID，X-Conversation-Request-ID =
//     X-Root-Request-ID，链路头为 traceparent + 三段 b3。
//   - vscode：扩展头族（X-Env-ID=production / X-Product-Version / X-IDE-Version），
//     X-Request-ID = X-Conversation-Request-ID（每请求新生成，无 X-Root-Request-ID），
//     只有 B3 链路头（四段，无 traceparent），cn 默认不发 X-Private-Data。
//   - cli：CLI 头族 + x-stainless-*，X-Request-ID = X-Conversation-Message-ID，
//     X-Conversation-Request-ID = X-Root-Request-ID，traceparent + 四段 b3。
//
// 静态 API Key（ck_ / pt_ 开头）会同时发 Authorization 与 X-API-Key。
// Identity.Versions 里的 private_data 键可覆盖 X-Private-Data。
func (i Identity) Headers(turn Turn) http.Header {
	product := NormalizeProduct(i.Product)
	realm := identityRealm(i.Realm)
	overrides := i.Versions

	conv := strings.TrimSpace(turn.ConversationID)
	if conv == "" {
		if product == ProductCLI {
			conv = ConversationIDFor(i.UID, i.SessionKey)
		}
		if conv == "" {
			if product == ProductVSCode {
				conv = NewMessageID()
			} else {
				conv = UUID7()
			}
		}
	}

	rootID := strings.TrimSpace(turn.RootRequestID)
	if rootID == "" {
		rootID = NewTurnRequestID()
	}
	msgID := strings.TrimSpace(turn.MessageID)
	reqID := strings.TrimSpace(turn.RequestID)

	// 官方 VSCode 扩展的 X-Request-ID 与 X-Conversation-Request-ID 是同一个
	// 本轮 requestId（留空时每请求新生成，RootRequestID 对它不生效）；
	// 桌面端 / CLI 则是 X-Request-ID = X-Conversation-Message-ID、
	// X-Conversation-Request-ID = X-Root-Request-ID = rootID。
	var convReqID string
	if product == ProductVSCode {
		if reqID == "" {
			reqID = NewMessageID()
		}
		convReqID = reqID
		if msgID == "" {
			msgID = NewMessageID()
		}
	} else {
		if msgID == "" {
			if reqID != "" {
				msgID = reqID
			} else {
				msgID = NewMessageID()
			}
		}
		if reqID == "" {
			reqID = msgID
		}
		convReqID = rootID
	}

	uid := i.UID
	if uid == "" {
		uid = "anonymous"
	}

	h := make(http.Header)
	switch product {
	case ProductVSCode:
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Type", "main")
		h.Set("X-IDE-Type", "VSCode")
		h.Set("X-IDE-Name", "VSCode")
		h.Set("X-IDE-Version", identityVSCodeIDEVersionOf(overrides))
		h.Set("X-Product-Version", identityVersion(overrides, "vscode_product"))
		h.Set("X-Env-ID", identityVSCodeEnvID)
		h.Set("X-Product", "SaaS")
		h.Set("X-Domain", identityDomain(realm, product))
		h.Set("User-Agent", identityVSCodeUA(overrides))
		h.Set("X-User-Id", uid)
		h.Set("Authorization", "Bearer "+i.Token)
		h.Set("X-Request-Trace-Id", uuid.NewString())
		h.Set("X-Conversation-ID", conv)
		h.Set("X-Conversation-Request-ID", convReqID)
		h.Set("X-Conversation-Message-ID", msgID)
		h.Set("X-Request-ID", reqID)
		if i.Model != "" {
			nowMS := fmt.Sprintf("%d", time.Now().UnixMilli())
			h.Set("X-Model-ID", i.Model)
			h.Set("monitor_promptPrepareStartTime", nowMS)
			h.Set("monitor_httpSendTime", nowMS)
		}
		// 官方按 endpoint 判断：只有国际站默认发 X-Private-Data，国内站不发。
		if realm != "cn" {
			h.Set("X-Private-Data", "true")
		}
		for k, v := range VSCodeTraceHeaders() {
			h.Set(k, v)
		}
	case ProductCLI:
		ver := identityVersion(overrides, "cli")
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Purpose", "conversation")
		h.Set("X-Agent-Runtime", identityCLIAgentRuntime)
		h.Set("X-Agent-Type", "main")
		h.Set("X-IDE-Type", "CLI")
		h.Set("X-IDE-Name", "CLI")
		h.Set("X-IDE-Version", ver)
		h.Set("X-Product", "SaaS")
		h.Set("X-Domain", identityDomain(realm, product))
		h.Set("User-Agent", identityCLIUA(overrides))
		h.Set("X-User-Id", uid)
		h.Set("Authorization", "Bearer "+i.Token)
		h.Set("X-Conversation-ID", conv)
		h.Set("X-Conversation-Request-ID", convReqID)
		h.Set("X-Root-Request-ID", rootID)
		h.Set("X-Conversation-Message-ID", msgID)
		h.Set("X-Request-ID", reqID)
		// 没有企业号信息时按个人号默认值 false。
		h.Set("X-Private-Data", "false")
		for k, v := range identityStainlessHeaders(overrides) {
			h.Set(k, v)
		}
		for k, v := range TraceHeaders(true) {
			h.Set(k, v)
		}
	default: // ProductWorkBuddy
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Purpose", "conversation")
		h.Set("X-Agent-Type", "main")
		h.Set("X-IDE-Name", "WorkBuddy")
		h.Set("X-IDE-Type", "WorkBuddy")
		h.Set("X-IDE-Version", identityDesktopVersion(overrides, realm))
		h.Set("X-Private-Data", "true")
		h.Set("X-Product", "SaaS")
		h.Set("X-Domain", identityDomain(realm, product))
		h.Set("User-Agent", identityDesktopUA(overrides, realm))
		h.Set("X-User-Id", uid)
		h.Set("Authorization", "Bearer "+i.Token)
		h.Set("X-Conversation-ID", conv)
		h.Set("X-Conversation-Request-ID", convReqID)
		h.Set("X-Root-Request-ID", rootID)
		h.Set("X-Conversation-Message-ID", msgID)
		h.Set("X-Request-ID", reqID)
		compat := identityDesktopChatCompatEnabled()
		for k, v := range TraceHeaders(compat) {
			h.Set(k, v)
		}
		if compat {
			// 桌面端 compat profile：补 SDK 指纹头，但不抄 CLI 的请求超时预算。
			for k, v := range identityStainlessHeaders(overrides) {
				if k == "x-stainless-timeout" {
					continue
				}
				h.Set(k, v)
			}
		}
	}

	// 静态 API Key（ck_ / pt_）：官方 CLI 两个头都发；只发 Authorization 时
	// /v3/config 的模型清单会静默少几条。
	if strings.HasPrefix(i.Token, "ck_") || strings.HasPrefix(i.Token, "pt_") {
		h.Set("X-API-Key", i.Token)
	}

	// Identity.Versions 里带 private_data 键时覆盖 X-Private-Data（含 VSCode CN
	// 默认不发该头的情形）。
	if pd, ok := identityPrivateDataOverride(overrides); ok {
		h.Set("X-Private-Data", pd)
	}
	return h
}

// PrepareBody 按身份准备 chat 请求体：
//
//   - 统一把 JSON 重新序列化成紧凑形态（无多余空白，非 ASCII 不转义，等价于
//     Node 的 JSON.stringify）。
//   - CLI：剔除 metadata / conversation_id / previous_response_id，注入
//     cache_retention="long"，然后 gzip（mtime=0），返回 Content-Encoding: gzip。
//   - VSCode：只做紧凑 JSON + gzip（官方 RequestBodyGzip=true，但不剔除字段、
//     不注入 cache_retention）。
//   - workbuddy：只做紧凑 JSON，不压缩。
//
// 返回的 header 只含需要补到请求上的头（目前只有 Content-Encoding）。
func (i Identity) PrepareBody(body []byte) (payload []byte, header http.Header, err error) {
	product := NormalizeProduct(i.Product)

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, nil, fmt.Errorf("netx: 请求体不是合法的 JSON 对象: %w", err)
	}
	if obj == nil {
		return nil, nil, errors.New("netx: 请求体必须是 JSON 对象")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("netx: 请求体在 JSON 对象之后还有多余内容")
	}

	if product == ProductCLI {
		for _, k := range identityCLIBodyDropFields {
			delete(obj, k)
		}
		obj["cache_retention"] = identityCLICacheRetention
	}

	compact, err := identityEncodeCompactJSON(obj)
	if err != nil {
		return nil, nil, err
	}

	header = make(http.Header)
	if product == ProductCLI || product == ProductVSCode {
		payload, err = GzipBody(compact)
		if err != nil {
			return nil, nil, err
		}
		header.Set("Content-Encoding", identityRequestEncodingGzip)
		return payload, header, nil
	}
	return compact, header, nil
}

// identityEncodeCompactJSON 输出无空白、不转义 HTML / 非 ASCII 的紧凑 JSON。
func identityEncodeCompactJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// Encoder 总会追加一个换行；紧凑形态不需要它。
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// UUID7 生成 RFC 9562 UUIDv7（带连字符）：48 位毫秒时间戳打头、版本 7、
// 变体 10。google/uuid 的 NewV7 在同毫秒内用 12 位序列保证严格递增。
func UUID7() string {
	id, err := uuid.NewV7()
	if err != nil {
		// crypto/rand 失败才会到这里；退回 v4 也比返回空串好。
		return uuid.NewString()
	}
	return id.String()
}

// ConversationIDFor 按「账号 + 会话键」稳定派生一个带连字符的 UUID 形态会话 id。
// 没有会话键时返回空串（调用方沿用每请求新生成的默认行为）。
// 派生算法与 Python conversation_id_for 一致：sha256("<uid>|<key>") hex 前 32 位，
// 把第 13 位改成 "4"、第 17 位改成 "a"。
func ConversationIDFor(uid, sessionKey string) string {
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(uid + "|" + key))
	h := []byte(hex.EncodeToString(sum[:])[:32])
	h[12] = '4' // UUID 版本位
	h[16] = 'a' // RFC 4122 变体位
	return string(h[0:8]) + "-" + string(h[8:12]) + "-" + string(h[12:16]) + "-" +
		string(h[16:20]) + "-" + string(h[20:32])
}

// NewMessageID 返回 32 位无连字符 hex 的 UUIDv7（X-Request-ID /
// X-Conversation-Message-ID 等）。
func NewMessageID() string {
	return strings.ReplaceAll(UUID7(), "-", "")
}

// NewTurnRequestID 返回一轮 user send 的 X-Conversation-Request-ID
// （32 位无连字符 hex）；同一轮所有请求/重试复用。
func NewTurnRequestID() string {
	return NewMessageID()
}

// identityRandomHex16 返回 16 位小写 hex（8 字节随机，实现token_hex(8)）。
func identityRandomHex16() string {
	var b [8]byte
	// crypto/rand.Read 在受支持平台上不会失败；失败时读到的零值仍可用。
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// TraceHeaders 返回桌面端 / CLI 的链路头族（traceparent / b3 / X-B3-* /
// X-Trace-ID）。withParent=false 是桌面端 5.8.4 抓包形态（三段 b3，无父 span）；
// withParent=true 是官方 CLI 的子 span 形态（四段 b3 + X-B3-ParentSpanId）。
func TraceHeaders(withParent bool) map[string]string {
	trace := NewMessageID()
	span := identityRandomHex16()
	headers := map[string]string{
		"X-Trace-ID":   trace,
		"traceparent":  "00-" + trace + "-" + span + "-01",
		"b3":           trace + "-" + span + "-1",
		"X-B3-TraceId": trace,
		"X-B3-SpanId":  span,
		"X-B3-Sampled": "1",
	}
	if withParent {
		parent := identityRandomHex16()
		headers["X-B3-ParentSpanId"] = parent
		headers["b3"] = trace + "-" + span + "-1-" + parent
	}
	return headers
}

// VSCodeTraceHeaders 返回官方 VSCode 扩展的 B3 链路头族（四段 b3、父 span、
// 无 traceparent）：X-Trace-ID = X-B3-TraceId = traceId，X-B3-SpanId 随机 16 hex，
// b3 = <traceId>-<spanId>-1-<parentSpanId> 且尾段与 X-B3-ParentSpanId 同源。
func VSCodeTraceHeaders() map[string]string {
	trace := NewMessageID()
	span := identityRandomHex16()
	parent := identityRandomHex16()
	return map[string]string{
		"X-Trace-ID":        trace,
		"b3":                trace + "-" + span + "-1-" + parent,
		"X-B3-TraceId":      trace,
		"X-B3-ParentSpanId": parent,
		"X-B3-SpanId":       span,
		"X-B3-Sampled":      "1",
	}
}

// GzipBody 把已序列化好的请求体 gzip 掉（CLI / VSCode 的 RequestBodyGzip 行为）。
// gzip 头里的 mtime 固定为 0：同一输入每次压出同样的字节（便于对拍/测试）。
func GzipBody(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	zw.ModTime = time.Time{}
	zw.OS = 255 // 与 Python gzip 一致：255 = unknown
	if _, err := zw.Write(b); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
