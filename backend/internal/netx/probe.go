package netx

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 代理探测相关常量；与 Python 现有实现 的口径对齐。
const (
	// DefaultProbeTimeout 是单次出口探测的默认超时。
	DefaultProbeTimeout = 12 * time.Second

	// ProxyDiscoverHostEnv 覆盖代理发现宿主。
	ProxyDiscoverHostEnv = "MUXPOOL2API_PROXY_DISCOVER_HOST"
	// ProxyDiscoverPortsEnv 覆盖代理发现端口（"17901-17910" 或单端口）。
	ProxyDiscoverPortsEnv = "MUXPOOL2API_PROXY_DISCOVER_PORTS"

	// discoverConcurrency 是发现探测的并发上限。
	discoverConcurrency = 10
	// intelLookupTimeout 是地理信息查询的超时。
	intelLookupTimeout = 5 * time.Second
	// probeBodyLimit 限制出口 IP 响应体大小。
	probeBodyLimit = 64 << 10
)

const (
	defaultDiscoverHost = "127.0.0.1"
	defaultDiscoverLow  = 17901
	defaultDiscoverHigh = 17910
)

// 测试可替换的端点；生产值固定，测试用例借此避免访问外网。
var (
	exitProbeURL  = "https://api.ipify.org"
	geoLookupBase = "http://ip-api.com/json/"
)

var proxyUserinfoPattern = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s]+@`)

// Result 是一次代理探测的结果；字段名与 Python probe_proxy_intel 一致。
type Result struct {
	OK          bool   `json:"ok"`
	ExitIP      string `json:"exit_ip"`
	LatencyMS   int64  `json:"latency_ms"`
	Error       string `json:"error"`
	IntelOK     bool   `json:"intel_ok"`
	Country     string `json:"country"`
	CountryCode string `json:"country_code"`
	IPType      string `json:"ip_type"`
	ISP         string `json:"isp"`
	ASN         string `json:"asn"`
}

// ToMap 把结果展开成响应对象，便于上层追加 id/slot/name 等字段。
func (r Result) ToMap() map[string]any {
	return map[string]any{
		"ok":           r.OK,
		"exit_ip":      r.ExitIP,
		"latency_ms":   r.LatencyMS,
		"error":        r.Error,
		"intel_ok":     r.IntelOK,
		"country":      r.Country,
		"country_code": r.CountryCode,
		"ip_type":      r.IPType,
		"isp":          r.ISP,
		"asn":          r.ASN,
	}
}

// Candidate 是代理发现的一个候选项。
type Candidate struct {
	Result
	URL       string `json:"url"`
	Reachable bool   `json:"reachable"`
}

// ProbeExit 经 proxyURL 请求 api.ipify.org，返回出口 IP 与错误文本。
//
// 错误文本会做凭据脱敏并截断到 160 个字符，绝不会包含代理密码。
func ProbeExit(proxyURL string, timeout time.Duration) (exitIP, errText string) {
	if strings.TrimSpace(proxyURL) == "" {
		return "", "empty proxy url"
	}
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	pool, err := NewPool(PoolConfig{Proxy: proxyURL, Timeout: timeout})
	if err != nil {
		return "", sanitizeProbeError(err.Error(), proxyURL)
	}
	defer func() { _ = pool.Close() }()

	request, err := http.NewRequest(http.MethodGet, exitProbeURL, nil)
	if err != nil {
		return "", sanitizeProbeError(err.Error(), proxyURL)
	}
	response, err := pool.HTTPClient().Do(request)
	if err != nil {
		return "", sanitizeProbeError(err.Error(), proxyURL)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", sanitizeProbeError(fmt.Sprintf("http status %d", response.StatusCode), proxyURL)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, probeBodyLimit))
	if err != nil {
		return "", sanitizeProbeError(err.Error(), proxyURL)
	}
	return strings.TrimSpace(string(body)), ""
}

// ProbeIntel 探测代理出口及其地理属性。
//
// latency_ms 只统计代理探测本身；地理查询是独立的第三方调用，失败时
// intel_ok=false、各字段为空，但不会把整个探测判为失败。
func ProbeIntel(proxyURL string, timeout time.Duration) Result {
	started := time.Now()
	exitIP, errText := ProbeExit(proxyURL, timeout)
	latency := time.Since(started).Milliseconds()
	result := Result{
		OK:        errText == "",
		ExitIP:    exitIP,
		LatencyMS: latency,
		Error:     errText,
	}
	if exitIP == "" {
		return result
	}
	intel := lookupIntel(exitIP)
	result.Country = intel.Country
	result.CountryCode = intel.CountryCode
	result.IPType = intel.IPType
	result.ISP = intel.ISP
	result.ASN = intel.ASN
	result.IntelOK = intel.known()
	return result
}

// intel 是地理查询的结果；空字段表示未知。
type intel struct {
	Country     string
	CountryCode string
	IPType      string
	ISP         string
	ASN         string
}

func (i intel) known() bool {
	return i.Country != "" || i.CountryCode != "" || i.IPType != "" || i.ISP != "" || i.ASN != ""
}

type intelPayload struct {
	Status      string `json:"status"`
	Country     string `json:"country"`
	CountryCode string `json:"countryCode"`
	ISP         string `json:"isp"`
	AS          string `json:"as"`
	Hosting     *bool  `json:"hosting"`
}

// lookupIntel 直接查询 ip-api.com；任何失败都返回空结果而不是错误。
func lookupIntel(ip string) intel {
	address := strings.TrimSpace(ip)
	if address == "" {
		return intel{}
	}
	endpoint := geoLookupBase + url.PathEscape(address) +
		"?fields=status,country,countryCode,isp,as,proxy,hosting"
	request, err := http.NewRequest(http.MethodGet, endpoint, nil) //nolint:gosec // 端点固定，仅 IP 由受控探测结果拼接
	if err != nil {
		return intel{}
	}
	request.Header.Set("User-Agent", "muxpool2api-proxy")
	client := &http.Client{Timeout: intelLookupTimeout}
	response, err := client.Do(request)
	if err != nil {
		return intel{}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return intel{}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, probeBodyLimit))
	if err != nil {
		return intel{}
	}
	var payload intelPayload
	if err := json.Unmarshal(body, &payload); err != nil || payload.Status != "success" {
		return intel{}
	}
	result := intel{
		Country:     strings.TrimSpace(payload.Country),
		CountryCode: strings.ToUpper(strings.TrimSpace(payload.CountryCode)),
		ISP:         strings.TrimSpace(payload.ISP),
		ASN:         strings.TrimSpace(payload.AS),
	}
	if payload.Hosting != nil {
		if *payload.Hosting {
			result.IPType = "datacenter"
		} else {
			result.IPType = "residential"
		}
	}
	return result
}

// Discover 并发探测 host 上的一组端口；host 为空用环境变量/默认宿主，
// ports 为空用环境变量/默认 17901-17910。结果顺序与输入端口顺序一致。
func Discover(host string, ports []int) []Candidate {
	if strings.TrimSpace(host) == "" {
		host = ProxyDiscoverHost()
	}
	if len(ports) == 0 {
		ports = ProxyPortRange()
	}
	candidates := make([]Candidate, len(ports))
	semaphore := make(chan struct{}, discoverConcurrency)
	var wait sync.WaitGroup
	for index, port := range ports {
		wait.Add(1)
		go func(index, port int) {
			defer wait.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			proxyURL := fmt.Sprintf("http://%s:%d", host, port)
			probe := ProbeIntel(proxyURL, DefaultProbeTimeout)
			candidates[index] = Candidate{Result: probe, URL: proxyURL, Reachable: probe.OK}
		}(index, port)
	}
	wait.Wait()
	return candidates
}

// ProxyDiscoverHost 返回发现宿主：MUXPOOL2API_PROXY_DISCOVER_HOST 或 127.0.0.1。
func ProxyDiscoverHost() string {
	if host := strings.TrimSpace(os.Getenv(ProxyDiscoverHostEnv)); host != "" {
		return host
	}
	return defaultDiscoverHost
}

// ProxyPortRange 解析 MUXPOOL2API_PROXY_DISCOVER_PORTS：
// "17901-17910" 为闭区间，单个数字为一个端口，其余情况回退默认区间。
func ProxyPortRange() []int {
	raw := strings.TrimSpace(os.Getenv(ProxyDiscoverPortsEnv))
	if raw == "" {
		raw = fmt.Sprintf("%d-%d", defaultDiscoverLow, defaultDiscoverHigh)
	}
	if lowText, highText, found := strings.Cut(raw, "-"); found {
		lowText = strings.TrimSpace(lowText)
		highText = strings.TrimSpace(highText)
		if isDigits(lowText) && isDigits(highText) {
			low, _ := strconv.Atoi(lowText)
			high, _ := strconv.Atoi(highText)
			if low > high {
				return []int{}
			}
			ports := make([]int, 0, high-low+1)
			for port := low; port <= high; port++ {
				ports = append(ports, port)
			}
			return ports
		}
	}
	if isDigits(raw) {
		port, _ := strconv.Atoi(raw)
		return []int{port}
	}
	ports := make([]int, 0, defaultDiscoverHigh-defaultDiscoverLow+1)
	for port := defaultDiscoverLow; port <= defaultDiscoverHigh; port++ {
		ports = append(ports, port)
	}
	return ports
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// sanitizeProbeError 去掉错误文本中的代理凭据并截断到 160 个字符。
func sanitizeProbeError(text, proxyURL string) string {
	if proxyURL != "" {
		text = strings.ReplaceAll(text, proxyURL, "***")
	}
	if spec, err := parseProxy(proxyURL); err == nil && spec.user != nil {
		if password, ok := spec.user.Password(); ok && password != "" {
			text = strings.ReplaceAll(text, password, "***")
		}
		if username := spec.user.Username(); username != "" {
			text = strings.ReplaceAll(text, username, "***")
		}
	}
	text = proxyUserinfoPattern.ReplaceAllString(text, "${1}***:***@")
	runes := []rune(text)
	if len(runes) > 160 {
		text = string(runes[:160])
	}
	return text
}
