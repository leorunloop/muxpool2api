package webagent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// BlockedError 表示一次出站请求因为安全策略（SSRF 防护）被拒绝。
type BlockedError struct {
	Reason   string
	Redirect bool
}

func (e *BlockedError) Error() string { return e.Reason }

// nonPublicPrefixes 列出标准库判断之外仍不可路由/保留的网段。
// 这些地址在 Python 的 ipaddress.is_global 下同样为 False。
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("fec0::/10"),
}

// Guard 是 WebAgent 的 SSRF 防护：URL 校验、逐跳重定向校验以及
// 在真正建连前对解析结果再次校验的自定义 DialContext。
type Guard struct {
	allow    []netip.Prefix // 仅测试用；生产为 nil
	dialer   net.Dialer
	resolver *net.Resolver
}

// NewGuard 创建带 SSRF 防护的守卫。allow 只应在测试中传入
// （例如放行 httptest 的 127.0.0.1）；生产路径必须为 nil。
func NewGuard(allow []netip.Prefix) *Guard {
	return &Guard{
		allow:    append([]netip.Prefix(nil), allow...),
		dialer:   net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second},
		resolver: net.DefaultResolver,
	}
}

// IPAllowed 报告 ip 是否可以作为出站目标。
func (g *Guard) IPAllowed(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.WithZone("").Unmap()
	for _, p := range g.allow {
		if p.Contains(ip) {
			return true
		}
	}
	return publicIP(ip)
}

// publicIP 判断一个已 Unmap 的 IP 是否是公网可路由地址。
// 明确拒绝：loopback、RFC1918/ULA 私网、link-local（IPv4 169.254/16、
// IPv6 fe80::/10）、组播、未指定地址（0.0.0.0、::）以及各类保留网段。
func publicIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() ||
		!ip.IsGlobalUnicast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// ValidateURL 校验 URL 的结构并解析其主机名的全部地址。
// 任一地址不是公网地址（且不在测试允许列表内）都会拒绝。
func (g *Guard) ValidateURL(ctx context.Context, raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return nil, &BlockedError{Reason: "Invalid URL."}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, &BlockedError{Reason: "Only http:// or https:// URLs are supported."}
	}
	if u.User != nil {
		return nil, &BlockedError{Reason: "Credentials in the URL are not allowed."}
	}
	host := u.Hostname()
	if host == "" {
		return nil, &BlockedError{Reason: "Invalid URL."}
	}
	// IP 字面量：直接判断。
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || !g.IPAllowed(ip) {
			return nil, &BlockedError{Reason: fmt.Sprintf("%s resolves to a non-public address (%s).", host, ip)}
		}
		return u, nil
	}
	// 单标签主机（localhost、内网短名）一律拒绝。
	if !strings.Contains(host, ".") {
		return nil, &BlockedError{Reason: "Private, loopback or single-label hosts are not allowed."}
	}
	ips, err := g.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, &BlockedError{Reason: fmt.Sprintf("could not resolve %s (%v).", host, err)}
	}
	if len(ips) == 0 {
		return nil, &BlockedError{Reason: fmt.Sprintf("could not resolve %s (no addresses).", host)}
	}
	for _, item := range ips {
		addr, ok := netip.AddrFromSlice(item.IP)
		if !ok {
			return nil, &BlockedError{Reason: fmt.Sprintf("%s resolves to a non-public address (%s).", host, item.IP)}
		}
		if item.Zone != "" {
			addr = addr.WithZone(item.Zone)
		}
		if !g.IPAllowed(addr) {
			return nil, &BlockedError{Reason: fmt.Sprintf("%s resolves to a non-public address (%s).", host, addr)}
		}
	}
	return u, nil
}

// DialContext 在真正建连之前再次解析并校验目标地址，然后直接对通过校验的
// IP 建连（而不是把主机名交给系统再解析一次），从而防止 DNS rebinding。
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, &BlockedError{Reason: "Invalid URL."}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !g.IPAllowed(ip) {
			return nil, &BlockedError{Reason: fmt.Sprintf("%s resolves to a non-public address (%s).", host, ip)}
		}
		return g.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	ips, err := g.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("could not resolve %s (%w)", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("could not resolve %s (no addresses)", host)
	}
	candidates := make([]netip.Addr, 0, len(ips))
	for _, item := range ips {
		addr, ok := netip.AddrFromSlice(item.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if !g.IPAllowed(addr) {
			return nil, &BlockedError{Reason: fmt.Sprintf("%s resolves to a non-public address (%s).", host, addr)}
		}
		candidates = append(candidates, addr)
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("could not resolve %s (no usable addresses)", host)
	}
	var lastErr error
	for _, ip := range candidates {
		conn, dialErr := g.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no usable addresses")
	}
	return nil, lastErr
}

// CheckRedirect 对每一跳重定向目标都重新做完整 URL 校验。
func (g *Guard) CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return &BlockedError{Reason: "stopped after 10 redirects", Redirect: true}
	}
	if _, err := g.ValidateURL(req.Context(), req.URL.String()); err != nil {
		var be *BlockedError
		if errors.As(err, &be) {
			return &BlockedError{Reason: be.Reason, Redirect: true}
		}
		return &BlockedError{Reason: err.Error(), Redirect: true}
	}
	return nil
}
