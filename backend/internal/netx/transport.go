// Package netx 提供按账号严格隔离的出站连接池。
//
// 隔离是本包不可协商的约束：同一个代理出口上的两个账号如果复用同一条
// TCP/TLS 连接，上游就能在一条连接上先后看到两份授权凭据，形成跨账号关联。
// 因此每个 (归一化代理串, 凭据摘要) 组合各自持有一个独立的 http.Transport，
// 绝不共享；代理 URL 里的用户名/密码也必须只以摘要形式进入隔离键，日志与
// Key() 里绝不出现明文。
package netx

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"
)

// 默认连接池参数；按当前规范 的口径对齐。
const (
	// defaultPoolTimeout 是单请求默认超时。
	defaultPoolTimeout = 30 * time.Second
	// defaultDialTimeout 限制单次 TCP 建连耗时，避免长超时流式客户端在死连接上卡死。
	defaultDialTimeout = 15 * time.Second
	// defaultResponseHeaderTimeout 限制等待上游响应头的最长耗时，避免无响应连接拖死整条请求。
	defaultResponseHeaderTimeout = 90 * time.Second
	// defaultMaxIdlePerKey 是每个隔离键默认保留的空闲连接数。
	defaultMaxIdlePerKey = 8
	// defaultIdleTTL 是空闲连接默认存活时间。
	defaultIdleTTL = 90 * time.Second
	// defaultSocksPort 是 SOCKS 代理未写端口时的默认端口。
	defaultSocksPort = "1080"
)

// PoolConfig 描述一个账号级连接池的构造参数。
type PoolConfig struct {
	// AccountUID 是账号 uid，仅用于日志/统计。
	AccountUID string
	// CredentialDigest 是账号凭证摘要（调用方用 sha256 十六进制），参与连接池隔离键。
	CredentialDigest string
	// Proxy 是原始代理 URL；空表示直连。
	Proxy string
	// CABundle 是自定义 CA 文件（PEM），空则回退 MUXPOOL2API_CA_BUNDLE / SSL_CERT_FILE / 系统根证书。
	CABundle string
	// Timeout 是单请求超时，0 视为 30s。
	Timeout time.Duration
	// DisableClientTimeout 为 true 时不设置 http.Client.Timeout，由请求 context 控制生命周期，
	// 适用于长耗时 SSE 流式读取；建连与响应头超时仍由 Transport 兜底。
	DisableClientTimeout bool
	// MaxIdlePerKey 是每隔离键的空闲连接上限，0 视为 8。
	MaxIdlePerKey int
	// IdleTTL 是空闲连接存活时间，0 视为 90s。
	IdleTTL time.Duration
}

// Stats 是连接池的只读统计。
type Stats struct {
	// Keys 是隔离键数量；单个 Pool 恒为 1，Registry 为现存 Pool 数。
	Keys int
	// IdleConns 是当前仍存活、可被 keep-alive 复用的连接数。
	//
	// net/http 不暴露逐连接状态，这里用成功建立的连接数减去已关闭的连接数
	// 近似；请求正在传输时该连接也会被计入，CloseIdleConnections 之后归零。
	IdleConns int
	// CreatedConns 是累计成功建立的出站 TCP 连接数。
	CreatedConns int64
}

// Pool 是按账号严格隔离的连接池。
//
// 一个 Pool 只对应一个 EgressKey：它持有自己的 http.Transport 与 http.Client，
// 不同 Pool 之间不共享任何连接或 TLS 会话。
type Pool struct {
	key       string
	client    *http.Client
	transport *http.Transport

	// created 统计成功建立的连接数；open 统计当前尚未关闭的连接数。
	created atomic.Int64
	open    atomic.Int64

	closeOnce sync.Once
}

// proxyKind 是归一化后的代理类型。
type proxyKind uint8

const (
	// proxyKindDirect 表示直连。
	proxyKindDirect proxyKind = iota
	// proxyKindHTTP 表示明文 HTTP 代理。
	proxyKindHTTP
	// proxyKindHTTPTLS 表示 TLS 加密的 HTTPS 代理。
	proxyKindHTTPTLS
	// proxyKindSOCKS5 表示 SOCKS5 代理，目标域名在本地解析。
	proxyKindSOCKS5
	// proxyKindSOCKS5H 表示 SOCKS5 代理，目标域名交给代理解析。
	proxyKindSOCKS5H
)

// proxySpec 是代理串归一化后的结果。
//
// key 是进入 EgressKey 的脱敏形式：只保留 scheme://host:port，凭据只留摘要。
type proxySpec struct {
	kind   proxyKind
	scheme string
	host   string
	port   string
	user   *url.Userinfo
	key    string
}

// NewPool 按配置创建一个独立的连接池。
//
// 代理串非法、端口越界或 CA 文件不可用时返回明确错误；错误信息保证不含
// 代理密码明文。
func NewPool(cfg PoolConfig) (*Pool, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultPoolTimeout
	}
	maxIdle := cfg.MaxIdlePerKey
	if maxIdle <= 0 {
		maxIdle = defaultMaxIdlePerKey
	}
	idleTTL := cfg.IdleTTL
	if idleTTL <= 0 {
		idleTTL = defaultIdleTTL
	}

	spec, err := parseProxy(cfg.Proxy)
	if err != nil {
		return nil, err
	}
	roots, err := loadRootCAs(cfg.CABundle)
	if err != nil {
		return nil, err
	}

	dialTimeout := defaultDialTimeout
	if !cfg.DisableClientTimeout && timeout < dialTimeout {
		dialTimeout = timeout
	}
	headerTimeout := defaultResponseHeaderTimeout
	if !cfg.DisableClientTimeout && timeout < headerTimeout {
		headerTimeout = timeout
	}

	transport := &http.Transport{
		MaxIdleConns:          maxIdle,
		MaxIdleConnsPerHost:   maxIdle,
		IdleConnTimeout:       idleTTL,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		ExpectContinueTimeout: time.Second,
		ForceAttemptHTTP2:     true,
	}
	if roots != nil {
		transport.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
		}
	}

	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
		Control:   controlNoDelay,
	}

	p := &Pool{
		key:       EgressKey(cfg.Proxy, cfg.CredentialDigest),
		transport: transport,
	}

	switch spec.kind {
	case proxyKindDirect:
		transport.DialContext = p.instrumentDial(dialer.DialContext)
	case proxyKindHTTP, proxyKindHTTPTLS:
		// 凭据放在 URL 里交给 net/http：Transport 会自动为本请求或 CONNECT
		// 隧道注入 Proxy-Authorization，且不会把它转发给源站。
		transport.Proxy = http.ProxyURL(spec.transportURL())
		transport.DialContext = p.instrumentDial(dialer.DialContext)
	case proxyKindSOCKS5, proxyKindSOCKS5H:
		auth := spec.proxyAuth()
		socksDialer, socksErr := proxy.SOCKS5("tcp", net.JoinHostPort(spec.host, spec.port), auth, dialer)
		if socksErr != nil {
			return nil, fmt.Errorf("创建 SOCKS5 代理失败: %w", socksErr)
		}
		outbound := proxy.Dialer(socksDialer)
		if spec.kind == proxyKindSOCKS5 {
			// socks5:// 按约定在本地解析域名；socks5h:// 则把域名原样交给代理。
			outbound = &localDNSSOCKS5{inner: socksDialer}
		}
		transport.DialContext = p.instrumentDial(proxyDialContext(outbound))
	default:
		return nil, fmt.Errorf("不支持的代理类型: %d", spec.kind)
	}

	clientTimeout := timeout
	if cfg.DisableClientTimeout {
		clientTimeout = 0
	}
	p.client = &http.Client{
		Transport: transport,
		Timeout:   clientTimeout,
	}
	return p, nil
}

// HTTPClient 返回该账号专属的 HTTP 客户端。
//
// 返回的客户端与底层 http.Transport 归 Pool 所有，调用方不要替换 Transport，
// 也不要跨 Pool 复用同一个客户端。
func (p *Pool) HTTPClient() *http.Client {
	return p.client
}

// CloseIdleConnections 关闭当前所有空闲连接，但不影响后续请求新建连接。
func (p *Pool) CloseIdleConnections() {
	p.transport.CloseIdleConnections()
}

// Close 释放池内的空闲连接。可重复调用；已经返回的 HTTPClient 仍可继续发请求。
func (p *Pool) Close() error {
	p.closeOnce.Do(func() {
		p.transport.CloseIdleConnections()
	})
	return nil
}

// Stats 返回连接池的只读统计快照。
func (p *Pool) Stats() Stats {
	idle := p.open.Load()
	if idle < 0 {
		idle = 0
	}
	return Stats{
		Keys:         1,
		IdleConns:    int(idle),
		CreatedConns: p.created.Load(),
	}
}

// Key 返回该连接池的隔离键；键中不含代理密码明文。
func (p *Pool) Key() string {
	return p.key
}

// Registry 按 (proxyRaw, credentialDigest) 复用 Pool；不同账号绝不共享 Pool。
//
// Registry 并发安全；同一个键只会有一个 Pool 实例。首次创建时使用的
// Timeout / MaxIdlePerKey / IdleTTL 生效，后续同键配置不再改变已有 Pool。
type Registry struct {
	mu    sync.Mutex
	pools map[string]*Pool
}

// NewRegistry 创建一个空 Registry。
func NewRegistry() *Registry {
	return &Registry{pools: make(map[string]*Pool)}
}

// Pool 返回该配置对应的连接池；相同隔离键复用同一实例，不同账号各自独立。
func (r *Registry) Pool(cfg PoolConfig) (*Pool, error) {
	key := poolKey(cfg)
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing := r.pools[key]; existing != nil {
		return existing, nil
	}
	p, err := NewPool(cfg)
	if err != nil {
		return nil, err
	}
	if r.pools == nil {
		r.pools = make(map[string]*Pool)
	}
	r.pools[key] = p
	return p, nil
}

// poolKey 在 (代理, 凭据摘要) 之外再带上单请求超时：同一账号的「10s 额度
// 查询」与「10min 流式对话」必须使用各自的 http.Client，否则先创建的短超时
// 会被后创建的长请求继承，表现为上游稍慢就 Client.Timeout。
func poolKey(cfg PoolConfig) string {
	if cfg.DisableClientTimeout {
		return EgressKey(cfg.Proxy, cfg.CredentialDigest) + ";timeout=stream"
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultPoolTimeout
	}
	return EgressKey(cfg.Proxy, cfg.CredentialDigest) + ";timeout=" + timeout.String()
}

// Drop 关闭并移除指定隔离键对应的连接池（含该键下按超时细分的所有实例）；
// 键不存在时什么都不做。
func (r *Registry) Drop(key string) {
	r.mu.Lock()
	matches := make([]*Pool, 0, 1)
	for k, p := range r.pools {
		if k == key || strings.HasPrefix(k, key+";timeout=") {
			matches = append(matches, p)
			delete(r.pools, k)
		}
	}
	r.mu.Unlock()
	for _, p := range matches {
		_ = p.Close()
	}
}

// CloseAll 关闭并移除全部连接池。
func (r *Registry) CloseAll() {
	r.mu.Lock()
	pools := make([]*Pool, 0, len(r.pools))
	for _, p := range r.pools {
		pools = append(pools, p)
	}
	r.pools = make(map[string]*Pool)
	r.mu.Unlock()
	for _, p := range pools {
		_ = p.Close()
	}
}

// Stats 聚合所有现存连接池的统计；CloseAll 之后归零。
func (r *Registry) Stats() Stats {
	r.mu.Lock()
	pools := make([]*Pool, 0, len(r.pools))
	for _, p := range r.pools {
		pools = append(pools, p)
	}
	r.mu.Unlock()

	var total Stats
	for _, p := range pools {
		s := p.Stats()
		total.Keys += s.Keys
		total.IdleConns += s.IdleConns
		total.CreatedConns += s.CreatedConns
	}
	return total
}

// EgressKey 返回 (归一化代理串, 凭据摘要) 的稳定隔离键。
//
// 归一化规则：去空白、协议与主机名转小写、补默认端口、忽略末尾 "/"；
// 代理凭据只以 sha256 前 16 位进入键，密码与用户名都不会出现在结果里。
// 非法代理串同样返回一个稳定的脱敏键（原文的摘要），便于统计而不泄密。
func EgressKey(proxyRaw, credentialDigest string) string {
	digest := strings.ToLower(strings.TrimSpace(credentialDigest))
	spec, err := parseProxy(proxyRaw)
	proxyPart := spec.key
	if err != nil {
		proxyPart = "invalid#" + shortDigest(strings.TrimSpace(proxyRaw))
	}
	return "proxy=" + proxyPart + ";digest=" + digest
}

// parseProxy 解析并归一化代理串；空串表示直连。
func parseProxy(raw string) (proxySpec, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return proxySpec{kind: proxyKindDirect, key: "direct"}, nil
	}

	// 兼容 host:port 这种不带协议的写法（Python 侧 _split_proxy 同样接受）。
	normalized := trimmed
	if !strings.Contains(normalized, "://") {
		normalized = "http://" + normalized
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return proxySpec{}, fmt.Errorf("代理 URL 非法: %w", underlyingURLError(err))
	}

	scheme := strings.ToLower(u.Scheme)
	var kind proxyKind
	switch scheme {
	case "http":
		kind = proxyKindHTTP
	case "https":
		kind = proxyKindHTTPTLS
	case "socks5":
		kind = proxyKindSOCKS5
	case "socks5h":
		kind = proxyKindSOCKS5H
	default:
		return proxySpec{}, fmt.Errorf("不支持的代理协议 %q（仅支持 http/https/socks5/socks5h）", scheme)
	}

	if u.Host == "" {
		return proxySpec{}, errors.New("代理 URL 缺少主机名")
	}
	if u.Path != "" && u.Path != "/" {
		return proxySpec{}, errors.New("代理 URL 不应包含路径")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return proxySpec{}, errors.New("代理 URL 不应包含查询串或片段")
	}

	host := strings.ToLower(u.Hostname())
	if host == "" {
		return proxySpec{}, errors.New("代理 URL 缺少主机名")
	}
	port := u.Port()
	if port == "" {
		port = defaultProxyPort(scheme)
	}
	portNum, convErr := strconv.Atoi(port)
	if convErr != nil || portNum < 1 || portNum > 65535 {
		return proxySpec{}, fmt.Errorf("代理端口非法: %q", port)
	}
	port = strconv.Itoa(portNum)

	key := scheme + "://" + net.JoinHostPort(host, port)
	if u.User != nil {
		username := u.User.Username()
		password, hasPassword := u.User.Password()
		if username == "" {
			return proxySpec{}, errors.New("代理 URL 的凭据缺少用户名")
		}
		if !hasPassword {
			return proxySpec{}, errors.New("代理 URL 的凭据缺少密码")
		}
		key += "#auth=" + shortDigest(username+"\x00"+password)
	}

	return proxySpec{
		kind:   kind,
		scheme: scheme,
		host:   host,
		port:   port,
		user:   u.User,
		key:    key,
	}, nil
}

// defaultProxyPort 返回各代理协议的默认端口。
func defaultProxyPort(scheme string) string {
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return defaultSocksPort
	}
}

// transportURL 构造交给 http.ProxyURL 的代理地址（保留凭据用于认证）。
func (s proxySpec) transportURL() *url.URL {
	u := &url.URL{
		Scheme: s.scheme,
		Host:   net.JoinHostPort(s.host, s.port),
	}
	if s.user != nil {
		u.User = s.user
	}
	return u
}

// proxyAuth 返回 SOCKS5 的认证信息；没有凭据时返回 nil。
func (s proxySpec) proxyAuth() *proxy.Auth {
	if s.user == nil {
		return nil
	}
	password, _ := s.user.Password()
	return &proxy.Auth{
		User:     s.user.Username(),
		Password: password,
	}
}

// instrumentDial 给一个 dial 函数套上连接计数。
func (p *Pool) instrumentDial(base func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := base(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		p.created.Add(1)
		p.open.Add(1)
		return &poolConn{Conn: conn, pool: p}, nil
	}
}

// proxyDialContext 把 x/net/proxy 的 Dialer 适配成 http.Transport 需要的函数。
func proxyDialContext(d proxy.Dialer) func(context.Context, string, string) (net.Conn, error) {
	if cd, ok := d.(proxy.ContextDialer); ok {
		return cd.DialContext
	}
	return func(_ context.Context, network, addr string) (net.Conn, error) {
		return d.Dial(network, addr)
	}
}

// localDNSSOCKS5 为 socks5:// 实现本地域名解析：先把目标域名解析成 IP，
// 再把 IP 交给 SOCKS5 代理，避免代理侧做 DNS（socks5h:// 才做远程解析）。
type localDNSSOCKS5 struct {
	inner proxy.Dialer
}

// Dial 实现 proxy.Dialer 接口。
func (d *localDNSSOCKS5) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

// DialContext 实现 proxy.ContextDialer 接口。
func (d *localDNSSOCKS5) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if net.ParseIP(host) != nil {
		return d.dialInner(ctx, network, addr)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("解析目标域名 %q 失败: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("目标域名 %q 没有可用地址", host)
	}
	var lastErr error
	for _, item := range addrs {
		conn, dialErr := d.dialInner(ctx, network, net.JoinHostPort(item.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

// dialInner 调用底层 SOCKS5 拨号器，优先使用支持 context 的版本。
func (d *localDNSSOCKS5) dialInner(ctx context.Context, network, addr string) (net.Conn, error) {
	if cd, ok := d.inner.(proxy.ContextDialer); ok {
		return cd.DialContext(ctx, network, addr)
	}
	return d.inner.Dial(network, addr)
}

// poolConn 在底层连接关闭时回退存活连接计数。
type poolConn struct {
	net.Conn
	pool   *Pool
	closed atomic.Bool
}

// Close 关闭底层连接，并只统计一次。
func (c *poolConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.pool.open.Add(-1)
	}
	return c.Conn.Close()
}

// loadRootCAs 加载自定义 CA 并追加到系统根池；没有配置时返回 nil。
func loadRootCAs(explicit string) (*x509.CertPool, error) {
	path, required := caBundlePath(explicit)
	if path == "" {
		return nil, nil
	}
	//nolint:gosec // 路径来自本机配置/环境变量，是运维显式指定的信任锚。
	data, err := os.ReadFile(path)
	if err != nil {
		if !required && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取 CA 证书 %q 失败: %w", path, err)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("加载系统根证书失败: %w", err)
	}
	if roots == nil {
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("CA 证书 %q 中没有可用的 PEM 证书", path)
	}
	return roots, nil
}

// caBundlePath 决定使用哪个 CA 文件。
//
// 优先级：显式 CABundle > MUXPOOL2API_CA_BUNDLE > SSL_CERT_FILE。显式值与
// MUXPOOL2API_CA_BUNDLE 指向不存在的文件视为配置错误；SSL_CERT_FILE 缺失则按
// OpenSSL 的既有行为静默回退到系统根证书。
func caBundlePath(explicit string) (string, bool) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, true
	}
	if path := strings.TrimSpace(os.Getenv("MUXPOOL2API_CA_BUNDLE")); path != "" {
		return path, true
	}
	if path := strings.TrimSpace(os.Getenv("SSL_CERT_FILE")); path != "" {
		info, err := os.Stat(path) //nolint:gosec // 路径来自运维显式配置的 CA 文件
		if err != nil || info.IsDir() {
			return "", false
		}
		return path, true
	}
	return "", false
}

// shortDigest 返回字符串 sha256 的前 16 位十六进制，用于脱敏入键。
func shortDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", sum[:8])
}

// underlyingURLError 剥掉 *url.Error 里携带的原始 URL，避免错误信息泄漏代理密码。
func underlyingURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}
