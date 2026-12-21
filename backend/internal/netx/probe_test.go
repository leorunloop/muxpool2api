package netx

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newProxyStub 启动一个最小的 HTTP 正向代理桩：对绝对 URI 请求直接应答，
// 不访问外网。响应码与响应体由参数决定。
func newProxyStub(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func serverPort(t *testing.T, server *httptest.Server) (string, int) {
	t.Helper()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("解析测试服务器地址失败: %v", err)
	}
	host, portText, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("拆分测试服务器地址失败: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("解析测试服务器端口失败: %v", err)
	}
	return host, port
}

func withExitProbeURL(t *testing.T, endpoint string) {
	t.Helper()
	previous := exitProbeURL
	exitProbeURL = endpoint
	t.Cleanup(func() { exitProbeURL = previous })
}

func withGeoLookupBase(t *testing.T, endpoint string) {
	t.Helper()
	previous := geoLookupBase
	geoLookupBase = endpoint
	t.Cleanup(func() { geoLookupBase = previous })
}

func TestProbeExitThroughProxy(t *testing.T) {
	proxy := newProxyStub(t, http.StatusOK, "203.0.113.50\n")
	withExitProbeURL(t, "http://probe.invalid/ip")
	exitIP, errText := ProbeExit(proxy.URL, 2*time.Second)
	if errText != "" || exitIP != "203.0.113.50" {
		t.Fatalf("代理探测结果错误: ip=%q err=%q", exitIP, errText)
	}
}

func TestProbeExitErrorsDoNotLeakCredentials(t *testing.T) {
	if _, errText := ProbeExit("   ", time.Second); errText != "empty proxy url" {
		t.Fatalf("空代理错误文本错误: %q", errText)
	}
	withExitProbeURL(t, "http://probe.invalid/ip")
	_, errText := ProbeExit("http://alice:s3cret@127.0.0.1:1", 300*time.Millisecond)
	if errText == "" {
		t.Fatal("连接到关闭端口应返回错误文本")
	}
	for _, secret := range []string{"s3cret", "alice"} {
		if strings.Contains(errText, secret) {
			t.Fatalf("错误文本泄漏凭据 %q: %q", secret, errText)
		}
	}

	sanitized := sanitizeProbeError(
		`Get "http://alice:s3cret@127.0.0.1:1": proxyconnect tcp: dial tcp alice:s3cret failed`,
		"http://alice:s3cret@127.0.0.1:1",
	)
	for _, secret := range []string{"s3cret", "alice"} {
		if strings.Contains(sanitized, secret) {
			t.Fatalf("脱敏后仍含凭据 %q: %q", secret, sanitized)
		}
	}
	if got := sanitizeProbeError(strings.Repeat("x", 300), ""); len([]rune(got)) != 160 {
		t.Fatalf("错误文本未截断到 160 字符: %d", len([]rune(got)))
	}
}

func TestProbeIntelSuccessFields(t *testing.T) {
	intelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/203.0.113.50") {
			t.Errorf("intel 路径错误: %s", r.URL.Path)
		}
		query := r.URL.Query()
		for _, field := range []string{"status", "country", "countryCode", "isp", "as", "proxy", "hosting"} {
			if !strings.Contains(query.Get("fields"), field) {
				t.Errorf("fields 缺少 %s: %q", field, query.Get("fields"))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","country":"Japan","countryCode":"jp","isp":"Example ISP","as":"AS64500 Example","hosting":false}`))
	}))
	t.Cleanup(intelServer.Close)
	withGeoLookupBase(t, intelServer.URL+"/")
	proxy := newProxyStub(t, http.StatusOK, "203.0.113.50")
	withExitProbeURL(t, "http://probe.invalid/ip")

	result := ProbeIntel(proxy.URL, 2*time.Second)
	if !result.OK || result.ExitIP != "203.0.113.50" || result.Error != "" {
		t.Fatalf("探测失败: %+v", result)
	}
	if !result.IntelOK || result.Country != "Japan" || result.CountryCode != "JP" ||
		result.IPType != "residential" || result.ISP != "Example ISP" || result.ASN != "AS64500 Example" {
		t.Fatalf("地理字段错误: %+v", result)
	}
	if result.LatencyMS < 0 {
		t.Fatalf("latency_ms 不应为负: %d", result.LatencyMS)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("序列化结果失败: %v", err)
	}
	for _, key := range []string{"ok", "exit_ip", "latency_ms", "error", "intel_ok", "country", "country_code", "ip_type", "isp", "asn"} {
		if !strings.Contains(string(encoded), `"`+key+`"`) {
			t.Fatalf("结果缺少字段 %s: %s", key, encoded)
		}
	}
}

func TestProbeIntelFailureIsSoft(t *testing.T) {
	intelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`not json`))
	}))
	t.Cleanup(intelServer.Close)
	withGeoLookupBase(t, intelServer.URL+"/")
	proxy := newProxyStub(t, http.StatusOK, "203.0.113.51")
	withExitProbeURL(t, "http://probe.invalid/ip")

	started := time.Now()
	result := ProbeIntel(proxy.URL, 2*time.Second)
	elapsed := time.Since(started).Milliseconds()
	if !result.OK || result.Error != "" {
		t.Fatalf("出口探测应成功: %+v", result)
	}
	if result.IntelOK || result.Country != "" || result.CountryCode != "" ||
		result.IPType != "" || result.ISP != "" || result.ASN != "" {
		t.Fatalf("intel 失败应置空字段: %+v", result)
	}
	if result.LatencyMS+40 > elapsed {
		t.Fatalf("latency_ms 似乎计入了 intel 查询: latency=%d elapsed=%d", result.LatencyMS, elapsed)
	}
}

func TestProbeIntelExitFailure(t *testing.T) {
	proxy := newProxyStub(t, http.StatusBadGateway, "bad gateway")
	withExitProbeURL(t, "http://probe.invalid/ip")
	result := ProbeIntel(proxy.URL, 2*time.Second)
	if result.OK || result.ExitIP != "" || result.IntelOK {
		t.Fatalf("失败探测结果错误: %+v", result)
	}
	if result.Error != "http status 502" || result.LatencyMS < 0 {
		t.Fatalf("失败错误文本/耗时错误: %+v", result)
	}
}

func TestDiscoverReachableAndUnreachable(t *testing.T) {
	intelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","country":"Germany","countryCode":"de","isp":"Stub","as":"AS1 Stub","hosting":true}`))
	}))
	t.Cleanup(intelServer.Close)
	withGeoLookupBase(t, intelServer.URL+"/")
	withExitProbeURL(t, "http://probe.invalid/ip")

	good := newProxyStub(t, http.StatusOK, "198.51.100.7")
	host, goodPort := serverPort(t, good)
	bad := newProxyStub(t, http.StatusBadGateway, "down")
	_, badPort := serverPort(t, bad)
	closedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("申请临时端口失败: %v", err)
	}
	_, closedPortText, _ := net.SplitHostPort(closedListener.Addr().String())
	closedPort, _ := strconv.Atoi(closedPortText)
	_ = closedListener.Close()

	candidates := Discover(host, []int{goodPort, badPort, closedPort})
	if len(candidates) != 3 {
		t.Fatalf("候选数量错误: %d", len(candidates))
	}
	first := candidates[0]
	if !first.Reachable || !first.OK || first.ExitIP != "198.51.100.7" ||
		first.URL != "http://"+host+":"+strconv.Itoa(goodPort) {
		t.Fatalf("可达候选错误: %+v", first)
	}
	if !first.IntelOK || first.Country != "Germany" || first.CountryCode != "DE" || first.IPType != "datacenter" {
		t.Fatalf("可达候选地理字段错误: %+v", first)
	}
	second := candidates[1]
	if second.Reachable || second.OK || second.Error != "http status 502" || second.URL == "" {
		t.Fatalf("不可达候选错误: %+v", second)
	}
	third := candidates[2]
	if third.Reachable || third.OK || third.Error == "" {
		t.Fatalf("关闭端口候选错误: %+v", third)
	}
	encoded, err := json.Marshal(second)
	if err != nil {
		t.Fatalf("序列化候选失败: %v", err)
	}
	for _, key := range []string{"url", "reachable", "ok", "exit_ip", "latency_ms", "error"} {
		if !strings.Contains(string(encoded), `"`+key+`"`) {
			t.Fatalf("候选缺少字段 %s: %s", key, encoded)
		}
	}
}

func TestProxyDiscoverEnvironmentAndPortRange(t *testing.T) {
	t.Setenv(ProxyDiscoverHostEnv, "")
	if got := ProxyDiscoverHost(); got != "127.0.0.1" {
		t.Fatalf("默认宿主错误: %q", got)
	}
	t.Setenv(ProxyDiscoverHostEnv, "proxy.internal")
	if got := ProxyDiscoverHost(); got != "proxy.internal" {
		t.Fatalf("环境变量宿主未生效: %q", got)
	}

	t.Setenv(ProxyDiscoverPortsEnv, "")
	defaults := ProxyPortRange()
	if len(defaults) != 10 || defaults[0] != 17901 || defaults[9] != 17910 {
		t.Fatalf("默认端口区间错误: %v", defaults)
	}
	t.Setenv(ProxyDiscoverPortsEnv, "18000-18002")
	span := ProxyPortRange()
	if len(span) != 3 || span[0] != 18000 || span[2] != 18002 {
		t.Fatalf("区间解析错误: %v", span)
	}
	t.Setenv(ProxyDiscoverPortsEnv, "18005")
	single := ProxyPortRange()
	if len(single) != 1 || single[0] != 18005 {
		t.Fatalf("单端口解析错误: %v", single)
	}
	t.Setenv(ProxyDiscoverPortsEnv, "garbage")
	fallback := ProxyPortRange()
	if len(fallback) != 10 || fallback[0] != 17901 {
		t.Fatalf("非法值应回退默认区间: %v", fallback)
	}
	t.Setenv(ProxyDiscoverPortsEnv, "18002-18000")
	if reversed := ProxyPortRange(); len(reversed) != 0 {
		t.Fatalf("反向区间应为空: %v", reversed)
	}
}
