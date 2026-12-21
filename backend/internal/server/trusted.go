package server

import (
	"net/netip"
	"strings"
)

// trustedProxies 是一组可信反向代理地址。
//
// 只有直连来源命中其中的 IP/CIDR 时才允许采信 X-Forwarded-For，
// 这样 --lan 模式下外部客户端无法靠伪造请求头绕过按 IP 的登录限流。
type trustedProxies struct {
	prefixes []netip.Prefix
}

// parseTrustedProxies 解析配置里的条目：既接受单个 IP，也接受 CIDR；
// 非法或空条目直接忽略，避免一条笔误让整个列表失效。
func parseTrustedProxies(entries []string) trustedProxies {
	var set trustedProxies
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if strings.Contains(trimmed, "/") {
			prefix, err := netip.ParsePrefix(trimmed)
			if err != nil {
				continue
			}
			set.prefixes = append(set.prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(trimmed)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		set.prefixes = append(set.prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return set
}

// empty 报告是否没有配置任何可信代理。
func (t trustedProxies) empty() bool { return len(t.prefixes) == 0 }

// contains 报告给定地址是否命中可信代理解析结果。
func (t trustedProxies) contains(address string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range t.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
