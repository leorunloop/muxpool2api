package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// 出站路径与超时，与 Python 现有实现 一致。
const (
	ConfigPath           = "/v3/config"
	ImageGenerationsPath = "/v2/images/generations"
	ImageEditsPath       = "/v2/images/edits"
	VideoGenerationsPath = "/v2/videos/generations"
	VideoTasksPath       = "/v2/videos/tasks"

	imageTimeoutSeconds       = 180
	videoSubmitTimeoutSeconds = 60
	videoPollRequestTimeout   = 60
	videoPollTimeoutSeconds   = 600
	videoPollIntervalSeconds  = 5
	videoDownloadTimeout      = 120
	configTimeoutSeconds      = 15
	inputImageTimeoutSeconds  = 30
)

// Client 是媒体链路的出站层：按账号隔离的 netx Transport 发请求、下载产物。
type Client struct {
	registry *netx.Registry
	identity string
	versions func() map[string]string

	// BaseURL 覆盖上游 origin（测试 / 自建网关）。空则按账号 realm+product 解析。
	BaseURL string
	// PollInterval / PollTimeout 是轮询节奏与整体上限。
	PollInterval time.Duration
	PollTimeout  time.Duration
}

// NewClient 构造出站客户端。identity 为 "desktop"（默认）或 "cli"。
func NewClient(registry *netx.Registry, identity string, versions func() map[string]string) *Client {
	if registry == nil {
		registry = netx.NewRegistry()
	}
	return &Client{
		registry:     registry,
		identity:     identity,
		versions:     versions,
		PollInterval: videoPollIntervalSeconds * time.Second,
		PollTimeout:  videoPollTimeoutSeconds * time.Second,
	}
}

func credentialDigest(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])[:16]
}

func (c *Client) endpoint(acc *core.Account) string {
	if base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"); base != "" {
		return base
	}
	product := netx.ProductWorkBuddy
	realm := "intl"
	if acc != nil {
		if strings.TrimSpace(acc.Product) != "" {
			product = netx.NormalizeProduct(acc.Product)
		}
		if strings.TrimSpace(acc.Realm) != "" {
			realm = acc.Realm
		}
	}
	base, _ := netx.Endpoint(realm, product)
	return strings.TrimRight(base, "/")
}

// enterpriseID 从账号文件（Python 写出的 enterpriseId 扩展字段）读取企业标识。
func enterpriseID(acc *core.Account) string {
	if acc == nil {
		return ""
	}
	path := acc.Path()
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path) //nolint:gosec // path 是账号池加载时记录的本机账号文件路径
	if err != nil {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	if s, ok := payload["enterpriseId"].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// headers 构造媒体端点的出站标头：账号 chat 身份 + 三个媒体端点特有的头。
func (c *Client) headers(acc *core.Account) http.Header {
	var overrides map[string]string
	if c.versions != nil {
		overrides = c.versions()
	}
	product := netx.ProductWorkBuddy
	if strings.EqualFold(strings.TrimSpace(c.identity), "cli") {
		product = netx.ProductCLI
	}
	realm, uid, token := "", "", ""
	if acc != nil {
		realm, uid, token = acc.Realm, acc.UID, acc.AccessToken
	}
	ident := netx.NewIdentity(product, realm, uid, token, "", overrides)
	h := ident.Headers(netx.Turn{RootRequestID: netx.NewTurnRequestID()})
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("X-Requested-With", "XMLHttpRequest")
	if acc != nil {
		if ent := enterpriseID(acc); ent != "" {
			h.Set("X-Enterprise-Id", ent)
			h.Set("X-Tenant-Id", ent)
		} else {
			h.Set("X-No-Enterprise-Id", "1")
		}
		if acc.Realm == "cn" {
			h.Set("X-Product", "SaaS")
		}
		if acc.IsAPIKey() {
			h.Set("X-API-Key", acc.AccessToken)
		}
	}
	return h
}

// poolFor 取账号隔离的 Transport；每次请求复制一份带独立超时的 http.Client。
func (c *Client) poolFor(acc *core.Account, timeout time.Duration) (*netx.Pool, *Error) {
	cfg := netx.PoolConfig{}
	if acc != nil {
		cfg.AccountUID = acc.UID
		cfg.CredentialDigest = credentialDigest(acc.AccessToken)
		cfg.Proxy = acc.Proxy
	}
	pool, err := c.registry.Pool(cfg)
	if err != nil {
		return nil, &Error{Code: CodeUpstream, Message: fmt.Sprintf("获取账号连接池失败: %v", err)}
	}
	return pool, nil
}

func (c *Client) httpClient(pool *netx.Pool, timeout time.Duration, noRedirect bool) *http.Client {
	base := pool.HTTPClient()
	hc := *base
	if timeout > 0 {
		hc.Timeout = timeout
	}
	if noRedirect {
		hc.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return &hc
}

func (c *Client) doJSON(ctx context.Context, acc *core.Account, method, path string, body any, timeout time.Duration, phase string) (any, *Error) {
	pool, perr := c.poolFor(acc, timeout)
	if perr != nil {
		return nil, perr
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, newError(CodeInvalidArgs, "序列化媒体请求失败："+err.Error())
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(acc)+path, reader)
	if err != nil {
		return nil, newError(CodeUpstream, "构造媒体请求失败："+err.Error())
	}
	for name, values := range c.headers(acc) {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	hc := c.httpClient(pool, timeout, false)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, &Error{Code: CodeUpstream, Message: fmt.Sprintf("媒体请求失败：%v", err), Detail: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if rerr != nil {
		return nil, newError(CodeUpstream, fmt.Sprintf("读取上游响应失败：%v", rerr))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, DescribeMediaFailure(resp.StatusCode, string(raw), phase)
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		if phase == "config" {
			return nil, newError(CodeUpstream, "产品配置不是 JSON")
		}
		return nil, newError(CodeUpstream, "上游返回的不是 JSON："+truncateRunes(string(raw), 200))
	}
	return payload, nil
}

// FetchConfig 读 /v3/config 的原始 payload（含媒体 tags）。
func (c *Client) FetchConfig(ctx context.Context, acc *core.Account) (any, *Error) {
	payload, err := c.doJSON(ctx, acc, http.MethodGet, ConfigPath, nil, configTimeoutSeconds*time.Second, "config")
	if err != nil {
		if err.Code == CodeUpstream && strings.Contains(err.Message, "媒体请求失败") {
			return nil, newError(CodeUpstream, strings.Replace(err.Message, "媒体请求失败", "读取产品配置失败", 1))
		}
		return nil, err
	}
	return payload, nil
}

// GenerateImage 调文生图。
func (c *Client) GenerateImage(ctx context.Context, acc *core.Account, body map[string]any) (*ImageOutcome, *Error) {
	payload, err := c.doJSON(ctx, acc, http.MethodPost, ImageGenerationsPath, body, imageTimeoutSeconds*time.Second, "image")
	if err != nil {
		return nil, err
	}
	return ParseImageResponse(payload)
}

// EditImage 调改图（图生图）。
func (c *Client) EditImage(ctx context.Context, acc *core.Account, body map[string]any) (*ImageOutcome, *Error) {
	payload, err := c.doJSON(ctx, acc, http.MethodPost, ImageEditsPath, body, imageTimeoutSeconds*time.Second, "image")
	if err != nil {
		return nil, err
	}
	return ParseImageResponse(payload)
}

// SubmitVideo 提交生视频任务，返回上游 task id。
func (c *Client) SubmitVideo(ctx context.Context, acc *core.Account, body map[string]any) (string, *Error) {
	payload, err := c.doJSON(ctx, acc, http.MethodPost, VideoGenerationsPath, body, videoSubmitTimeoutSeconds*time.Second, "submit")
	if err != nil {
		return "", err
	}
	return ParseVideoSubmission(payload)
}

// PollVideoTask 轮询一次生视频任务。
func (c *Client) PollVideoTask(ctx context.Context, acc *core.Account, taskID string) (*VideoOutcome, *Error) {
	payload, err := c.doJSON(ctx, acc, http.MethodPost, VideoTasksPath,
		map[string]any{"task_id": taskID}, videoPollRequestTimeout*time.Second, "poll")
	if err != nil {
		return nil, err
	}
	return ParseVideoTask(payload)
}

// WaitVideoTask 轮询到终态。
func (c *Client) WaitVideoTask(ctx context.Context, acc *core.Account, taskID string) (*VideoOutcome, *Error) {
	started := time.Now()
	interval := c.PollInterval
	if interval <= 0 {
		interval = videoPollIntervalSeconds * time.Second
	}
	timeout := c.PollTimeout
	if timeout <= 0 {
		timeout = videoPollTimeoutSeconds * time.Second
	}
	for {
		if time.Since(started) > timeout {
			return nil, newError(CodeUpstream, fmt.Sprintf("轮询超过 %d 秒仍未完成（task %s）", int(timeout.Seconds()), taskID))
		}
		outcome, err := c.PollVideoTask(ctx, acc, taskID)
		if err != nil {
			return nil, err
		}
		if outcome.Status == "completed" && len(outcome.Videos) > 0 {
			return outcome, nil
		}
		if outcome.Status == "failed" {
			reason := outcome.Error
			if reason == "" {
				reason = "上游没有给出原因"
			}
			return nil, newError(CodeUpstream, "生视频任务失败："+reason)
		}
		select {
		case <-ctx.Done():
			return nil, &Error{Code: CodeUpstream, Message: "轮询已取消：" + ctx.Err().Error()}
		case <-time.After(interval):
		}
	}
}

// FetchBytes 把一个公网地址的字节取回来（b64_json 转码用）。
func (c *Client) FetchBytes(ctx context.Context, acc *core.Account, rawURL string) ([]byte, *Error) {
	pool, perr := c.poolFor(acc, imageTimeoutSeconds*time.Second)
	if perr != nil {
		return nil, perr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, newError(CodeUpstream, "构造下载请求失败："+err.Error())
	}
	hc := c.httpClient(pool, imageTimeoutSeconds*time.Second, false)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, newError(CodeUpstream, fmt.Sprintf("读取产物失败：%v", err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &Error{Code: CodeUpstream, Message: fmt.Sprintf("读取产物失败（HTTP %d）：%s", resp.StatusCode, rawURL), Status: resp.StatusCode}
	}
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if rerr != nil {
		return nil, newError(CodeUpstream, fmt.Sprintf("读取产物失败：%v", rerr))
	}
	if len(data) == 0 {
		return nil, newError(CodeEmptyResult, "产物是空的："+rawURL)
	}
	return data, nil
}

// DownloadVideo 把一条产物 URL 落成 mp4，返回绝对路径。
func (c *Client) DownloadVideo(ctx context.Context, acc *core.Account, rawURL, destDir string, index int) (string, *Error) {
	pool, perr := c.poolFor(acc, videoDownloadTimeout*time.Second)
	if perr != nil {
		return "", perr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", newError(CodeUpstream, "构造下载请求失败："+err.Error())
	}
	hc := c.httpClient(pool, videoDownloadTimeout*time.Second, false)
	resp, err := hc.Do(req)
	if err != nil {
		return "", newError(CodeUpstream, fmt.Sprintf("下载产物失败：%v", err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &Error{Code: CodeUpstream, Message: fmt.Sprintf("下载产物失败（HTTP %d）：%s", resp.StatusCode, rawURL), Status: resp.StatusCode}
	}
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if rerr != nil {
		return "", newError(CodeUpstream, fmt.Sprintf("下载产物失败：%v", rerr))
	}
	if len(data) == 0 {
		return "", newError(CodeEmptyResult, "下载到的产物是空的："+rawURL)
	}
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return "", newError(CodeUpstream, "创建产物目录失败："+err.Error())
	}
	name := fmt.Sprintf("video-%s-%d.mp4", time.Now().Format("20060102-150405"), index)
	path := filepath.Join(destDir, name)
	if err := writeFileAtomic(path, data, 0o644); err != nil {
		return "", newError(CodeUpstream, "写入产物失败："+err.Error())
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path, nil
	}
	return abs, nil
}

// ---------------------------------------------------------------- 输入图

// decodeBase64Loose 忽略非字母表字符（按当前规范base64.b64decode(validate=False)）。
func decodeBase64Loose(text string) ([]byte, error) {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '+', r == '/', r == '=':
			return r
		}
		return -1
	}, text)
	if strings.Contains(clean, "=") {
		if data, err := base64.StdEncoding.DecodeString(clean); err == nil {
			return data, nil
		}
	}
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(clean, "="))
	if err != nil {
		return base64.StdEncoding.DecodeString(clean)
	}
	return data, nil
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// 额外的保留段：0/8、CGNAT 100.64/10、198.18/15 基准测试、240/4。
	extra := []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4"}
	for _, cidr := range extra {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil && network.Contains(ip) {
			return false
		}
	}
	return true
}

// assertPublicURL 校验 URL 是公网 http(s) 地址（防 SSRF）。
func (c *Client) assertPublicURL(ctx context.Context, rawURL, label string) *Error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s URL 不合法：%s", label, rawURL))
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return newError(CodeInvalidArgs, fmt.Sprintf(
			"%s URL 只支持 http/https（给定 %s）：本网关不接受本地文件或 data URL，请先把素材放到公网 http(s) 地址",
			label, parsed.Scheme))
	}
	host := parsed.Hostname()
	if host == "" {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s URL 没有主机名：%s", label, rawURL))
	}
	infos, lerr := net.DefaultResolver.LookupIPAddr(ctx, host)
	if lerr != nil {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s URL 解析失败（%s）：%v", label, host, lerr))
	}
	if len(infos) == 0 {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s URL 解析不到地址：%s", label, host))
	}
	for _, info := range infos {
		if !isPublicIP(info.IP) {
			return newError(CodeInvalidArgs, fmt.Sprintf("%s URL 指向非公网地址 %s，已拒绝（防 SSRF）：%s", label, info.IP.String(), rawURL))
		}
	}
	return nil
}

// AssertPublicURL 是 assertPublicURL 的导出入口（server 校验参考视频/音频用）。
func (c *Client) AssertPublicURL(ctx context.Context, rawURL, label string) *Error {
	return c.assertPublicURL(ctx, rawURL, label)
}

const inputReadCeiling = MaxInputImageBytes + 1024

func (c *Client) readInputImage(ctx context.Context, rawURL string) ([]byte, string, *Error) {
	if err := c.assertPublicURL(ctx, rawURL, "输入图"); err != nil {
		return nil, "", err
	}
	// 输入图下载沿用 Python 口径：不经账号代理、直连公网；但仍走 netx Registry 的隔离 Transport。
	pool, err := c.registry.Pool(netx.PoolConfig{AccountUID: "media-input"})
	if err != nil {
		return nil, "", newError(CodeInvalidArgs, "获取下载连接池失败："+err.Error())
	}
	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if rerr != nil {
		return nil, "", newError(CodeInvalidArgs, "下载输入图失败："+rerr.Error())
	}
	hc := c.httpClient(pool, inputImageTimeoutSeconds*time.Second, true)
	resp, derr := hc.Do(req)
	if derr != nil {
		return nil, "", newError(CodeInvalidArgs, "下载输入图失败："+derr.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return nil, "", newError(CodeInvalidArgs,
				fmt.Sprintf("输入图 URL 返回重定向（HTTP %d），已拒绝跟随：%s", resp.StatusCode, rawURL))
		}
		return nil, "", newError(CodeInvalidArgs,
			fmt.Sprintf("输入图 URL 返回了重定向或错误（HTTP %d），已拒绝跟随：%s", resp.StatusCode, rawURL))
	}
	if declared := resp.Header.Get("Content-Length"); declared != "" {
		if n, convErr := strconv.Atoi(strings.TrimSpace(declared)); convErr == nil && n > inputReadCeiling {
			return nil, "", newError(CodeInvalidArgs, fmt.Sprintf("输入图 %.1f MB，超过 %.0f MB 上限",
				float64(n)/1048576.0, float64(MaxInputImageBytes)/1048576.0))
		}
	}
	data, rerr2 := io.ReadAll(io.LimitReader(resp.Body, inputReadCeiling+1))
	if rerr2 != nil {
		return nil, "", newError(CodeInvalidArgs, "下载输入图失败："+rerr2.Error())
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// ResolveInputImage 把客户端给的输入图归一成上游唯一接受的 data URL。
func (c *Client) ResolveInputImage(ctx context.Context, value any) (string, *Error) {
	kind, text, err := ClassifyImageInput(value)
	if err != nil {
		return "", err
	}
	if kind == "data_url" {
		if e := AssertInputImageBytes(DecodedBase64Length(text), "输入图（内联 data URL）"); e != nil {
			return "", e
		}
		return text, nil
	}
	data, contentType, derr := c.readInputImage(ctx, text)
	if derr != nil {
		return "", derr
	}
	if e := AssertInputImageBytes(len(data), fmt.Sprintf("输入图（%s）", text)); e != nil {
		return "", e
	}
	mime := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if !strings.HasPrefix(mime, "image/") {
		mime = MimeForURL(text)
		if mime == "" {
			mime = SniffImageMime(data, "image/png")
		}
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// writeFileAtomic 同目录临时文件 + Sync + Rename。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
