package netx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// netxTestTransport 取出 Pool 底层的 *http.Transport，用于断言隔离性。
func netxTestTransport(t *testing.T, p *Pool) *http.Transport {
	t.Helper()
	tr, ok := p.HTTPClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("HTTPClient().Transport 类型不是 *http.Transport: %T", p.HTTPClient().Transport)
	}
	return tr
}

// netxTestMustPool 创建 Pool，失败即终止测试。
func netxTestMustPool(t *testing.T, cfg PoolConfig) *Pool {
	t.Helper()
	p, err := NewPool(cfg)
	if err != nil {
		t.Fatalf("NewPool(%+v) 返回错误: %v", cfg, err)
	}
	return p
}

// netxTestWaitIdle 等待连接池统计满足条件（关闭空闲连接是异步落地的）。
func netxTestWaitIdle(t *testing.T, p *Pool, want int) Stats {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s := p.Stats()
		if s.IdleConns == want {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 IdleConns=%d 超时，当前统计: %+v", want, s)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// netxTestSelfSignedCA 生成一张自签 CA 证书的 PEM 与解析结果。
func netxTestSelfSignedCA(t *testing.T) ([]byte, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成测试私钥失败: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "muxpool2api-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"ca.muxpool2api.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("签发测试证书失败: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析测试证书失败: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return pemBytes, cert
}

// TestTransportEgressKeyStable 校验隔离键的归一化、稳定与凭据脱敏。
func TestTransportEgressKeyStable(t *testing.T) {
	base := EgressKey("HTTP://Proxy.Example.COM:8080/", "AABBCC")
	normalized := EgressKey(" http://proxy.example.com:8080 ", "aabbcc")
	if base != normalized {
		t.Fatalf("归一化后应得到同一隔离键:\n a=%q\n b=%q", base, normalized)
	}
	if !strings.Contains(base, "proxy=http://proxy.example.com:8080") {
		t.Fatalf("隔离键缺少归一化代理串: %q", base)
	}
	if !strings.Contains(base, "digest=aabbcc") {
		t.Fatalf("隔离键缺少小写凭证摘要: %q", base)
	}
	if got := EgressKey("", "d1"); got != "proxy=direct;digest=d1" {
		t.Fatalf("直连隔离键不符: %q", got)
	}
	if !strings.Contains(EgressKey("://bad url", "d"), "proxy=invalid#") {
		t.Fatalf("非法代理应退化为脱敏的 invalid 键: %q", EgressKey("://bad url", "d"))
	}
	if EgressKey("http://127.0.0.1:3128", "d1") == EgressKey("http://127.0.0.1:3128", "d2") {
		t.Fatal("不同凭证摘要必须得到不同隔离键")
	}
}

// TestTransportPoolIsolation 校验按凭证摘要隔离连接池与底层 Transport。
func TestTransportPoolIsolation(t *testing.T) {
	cfgA := PoolConfig{AccountUID: "u1", CredentialDigest: "digest-a", Proxy: "http://127.0.0.1:3128"}
	cfgB := cfgA
	cfgB.AccountUID = "u2"
	cfgB.CredentialDigest = "digest-b"

	poolA1 := netxTestMustPool(t, cfgA)
	poolA2 := netxTestMustPool(t, cfgA)
	poolB := netxTestMustPool(t, cfgB)

	// 同一 (proxy, digest) 由调用方（Registry）复用，NewPool 本身每次都是独立实例；
	// 这里校验的是键与实例绑定关系，复用语义在 Registry 测试中覆盖。
	if poolA1.Key() != poolA2.Key() {
		t.Fatalf("相同配置的隔离键应一致: %q vs %q", poolA1.Key(), poolA2.Key())
	}
	if poolA1.Key() == poolB.Key() {
		t.Fatalf("不同凭证摘要的隔离键不应相同: %q", poolA1.Key())
	}
	if netxTestTransport(t, poolA1) == netxTestTransport(t, poolB) {
		t.Fatal("不同账号绝不能共享底层 *http.Transport")
	}
	if poolA1.Stats().Keys != 1 || poolB.Stats().Keys != 1 {
		t.Fatal("单个 Pool 的 Keys 恒为 1")
	}
}

// TestTransportProxyRedaction 校验 Key/Stats/错误信息都不含代理密码明文。
func TestTransportProxyRedaction(t *testing.T) {
	const password = "s3cr3t"
	const proxyRaw = "socks5://alice:s3cr3t@127.0.0.1:1080"

	p := netxTestMustPool(t, PoolConfig{CredentialDigest: "digest-x", Proxy: proxyRaw})
	key := p.Key()
	if strings.Contains(key, password) || strings.Contains(key, "alice") {
		t.Fatalf("Pool.Key() 泄漏代理凭据: %q", key)
	}
	if !strings.Contains(key, "socks5://127.0.0.1:1080") {
		t.Fatalf("Pool.Key() 应保留 scheme 与 host:port: %q", key)
	}
	if strings.Contains(EgressKey(proxyRaw, "digest-x"), password) {
		t.Fatalf("EgressKey 泄漏代理密码: %q", EgressKey(proxyRaw, "digest-x"))
	}

	// 同一代理但密码不同必须分属不同隔离键。
	if EgressKey("socks5://alice:other@127.0.0.1:1080", "d") == EgressKey(proxyRaw, "d") {
		t.Fatal("代理凭据变化必须改变隔离键")
	}

	// 错误路径同样不能回显明文凭据。
	_, err := NewPool(PoolConfig{Proxy: "socks5://alice:s3cr3t@127.0.0.1:70000"})
	if err == nil {
		t.Fatal("端口越界应返回错误")
	}
	if strings.Contains(err.Error(), password) || strings.Contains(err.Error(), "alice") {
		t.Fatalf("错误信息泄漏代理凭据: %v", err)
	}
}

// TestTransportProxyParsing 校验代理串的合法与非法分支。
func TestTransportProxyParsing(t *testing.T) {
	valid := []string{
		"",
		"http://127.0.0.1:8080",
		"https://proxy.example.com:8443",
		"http://alice:s3cr3t@127.0.0.1:8080",
		"socks5://127.0.0.1:1080",
		"socks5h://127.0.0.1:1080",
		"socks5h://alice:s3cr3t@127.0.0.1:1080",
		"127.0.0.1:8888",
		"http://127.0.0.1:8080/",
	}
	for _, raw := range valid {
		p, err := NewPool(PoolConfig{CredentialDigest: "d", Proxy: raw})
		if err != nil {
			t.Fatalf("合法代理 %q 不应报错: %v", raw, err)
		}
		if p.HTTPClient() == nil {
			t.Fatalf("代理 %q 未生成 HTTPClient", raw)
		}
	}

	socks5 := netxTestMustPool(t, PoolConfig{CredentialDigest: "d", Proxy: "socks5://127.0.0.1:1080"})
	if netxTestTransport(t, socks5).Proxy != nil {
		t.Fatal("socks5 不应设置 http.Proxy")
	}
	if netxTestTransport(t, socks5).DialContext == nil {
		t.Fatal("socks5 必须提供自定义 DialContext")
	}
	socks5h := netxTestMustPool(t, PoolConfig{CredentialDigest: "d", Proxy: "socks5h://127.0.0.1:1080"})
	if netxTestTransport(t, socks5h).DialContext == nil {
		t.Fatal("socks5h 必须提供自定义 DialContext")
	}

	invalid := []string{
		"://",
		"ftp://127.0.0.1:21",
		"socks4://127.0.0.1:1080",
		"http://",
		"http://127.0.0.1:70000",
		"http://127.0.0.1:0",
		"http://127.0.0.1:8080/tunnel",
		"http://127.0.0.1:8080/?q=1",
		"http://alice@127.0.0.1:8080",
		"http://:s3cr3t@127.0.0.1:8080",
		"http://alice:s3cr3t@",
		"http://not a url",
	}
	for _, raw := range invalid {
		if p, err := NewPool(PoolConfig{CredentialDigest: "d", Proxy: raw}); err == nil {
			_ = p.Close()
			t.Fatalf("非法代理 %q 应返回错误", raw)
		}
	}
}

// TestTransportProxyAuthorization 用本地假代理验证凭据只注入 Proxy-Authorization。
func TestTransportProxyAuthorization(t *testing.T) {
	var gotAuth, gotURI string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Proxy-Authorization")
		gotURI = r.RequestURI
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("proxied"))
	}))
	defer proxySrv.Close()

	proxyRaw := "http://alice:s3cr3t@" + strings.TrimPrefix(proxySrv.URL, "http://")
	p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d", Proxy: proxyRaw})
	defer func() { _ = p.Close() }()

	resp, err := p.HTTPClient().Get("http://example.invalid/ping")
	if err != nil {
		t.Fatalf("经本地假代理请求失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("代理响应状态异常: %d", resp.StatusCode)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cr3t"))
	if gotAuth != wantAuth {
		t.Fatalf("Proxy-Authorization 不符: got %q want %q", gotAuth, wantAuth)
	}
	if !strings.HasPrefix(gotURI, "http://example.invalid/ping") {
		t.Fatalf("HTTP 代理应收到绝对形式 URI，实际 %q", gotURI)
	}
	if strings.Contains(p.Key(), "s3cr3t") {
		t.Fatalf("Key 泄漏密码: %q", p.Key())
	}
	if p.Stats().CreatedConns != 1 {
		t.Fatalf("应记录 1 条出站连接，实际 %d", p.Stats().CreatedConns)
	}
}

// TestTransportRegistryConcurrent 校验同一隔离键在并发下只创建一个实例。
func TestTransportRegistryConcurrent(t *testing.T) {
	reg := NewRegistry()
	cfg := PoolConfig{AccountUID: "u", CredentialDigest: "digest-c", Proxy: "http://127.0.0.1:3128"}

	const workers = 50
	pools := make([]*Pool, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			pools[idx], errs[idx] = reg.Pool(cfg)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("第 %d 个 goroutine 创建 Pool 失败: %v", i, errs[i])
		}
		if pools[i] != pools[0] {
			t.Fatalf("第 %d 个 goroutine 拿到了不同实例", i)
		}
	}
	if reg.Stats().Keys != 1 {
		t.Fatalf("并发后应只有一个隔离键，实际 %+v", reg.Stats())
	}
	if reg.Stats().CreatedConns != 0 {
		t.Fatalf("仅创建 Pool 不应建立连接: %+v", reg.Stats())
	}
}

// TestTransportRegistryDropAndCloseAll 校验 Drop 重建与 CloseAll 归零。
func TestTransportRegistryDropAndCloseAll(t *testing.T) {
	reg := NewRegistry()
	cfg := PoolConfig{AccountUID: "u", CredentialDigest: "digest-d", Proxy: "http://127.0.0.1:3128"}

	first, err := reg.Pool(cfg)
	if err != nil {
		t.Fatalf("首次 Pool 失败: %v", err)
	}
	reg.Drop(first.Key())
	second, err := reg.Pool(cfg)
	if err != nil {
		t.Fatalf("Drop 后重建 Pool 失败: %v", err)
	}
	if first == second {
		t.Fatal("Drop 之后应得到新实例")
	}
	if first.Key() != second.Key() {
		t.Fatal("同一配置的隔离键应保持一致")
	}

	cfgOther := cfg
	cfgOther.CredentialDigest = "digest-e"
	if _, err := reg.Pool(cfgOther); err != nil {
		t.Fatalf("第二个账号 Pool 失败: %v", err)
	}
	if got := reg.Stats().Keys; got != 2 {
		t.Fatalf("应有两个隔离键，实际 %d", got)
	}

	// Drop 不存在的键是安全的。
	reg.Drop("proxy=direct;digest=missing")

	reg.CloseAll()
	if got := reg.Stats(); got != (Stats{}) {
		t.Fatalf("CloseAll 后统计应归零，实际 %+v", got)
	}
	if _, err := reg.Pool(cfg); err != nil {
		t.Fatalf("CloseAll 后仍应能重新创建: %v", err)
	}
	if got := reg.Stats().Keys; got != 1 {
		t.Fatalf("重建后应只有一个键，实际 %d", got)
	}
	reg.CloseAll()
}

// TestTransportPoolStatsAndHTTP 校验 keep-alive 复用、空闲连接关闭与 Close 幂等。
func TestTransportPoolStatsAndHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	p := netxTestMustPool(t, PoolConfig{CredentialDigest: "digest-h", Timeout: 5 * time.Second})
	defer func() { _ = p.Close() }()

	doGet := func() string {
		resp, err := p.HTTPClient().Get(srv.URL)
		if err != nil {
			t.Fatalf("GET %s 失败: %v", srv.URL, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("读取响应体失败: %v", err)
		}
		return string(body)
	}

	if body := doGet(); body != "ok" {
		t.Fatalf("响应体不符: %q", body)
	}
	netxTestWaitIdle(t, p, 1)
	if got := p.Stats().CreatedConns; got != 1 {
		t.Fatalf("首个请求应建立 1 条连接，实际 %d", got)
	}

	// 第二个请求复用 keep-alive 连接，不应新增连接。
	_ = doGet()
	if got := p.Stats().CreatedConns; got != 1 {
		t.Fatalf("复用连接时不应新增连接，实际 %d", got)
	}

	p.CloseIdleConnections()
	netxTestWaitIdle(t, p, 0)

	_ = doGet()
	netxTestWaitIdle(t, p, 1)
	if got := p.Stats().CreatedConns; got != 2 {
		t.Fatalf("关闭空闲连接后应新建连接，实际 %d", got)
	}

	if err := p.Close(); err != nil {
		t.Fatalf("Close 返回错误: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close 应可重复调用: %v", err)
	}
}

// TestTransportCABundle 校验自定义 CA 追加进系统根池，以及各类失败分支。
func TestTransportCABundle(t *testing.T) {
	pemBytes, cert := netxTestSelfSignedCA(t)
	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatalf("写入测试 CA 失败: %v", err)
	}

	t.Run("追加到系统根池", func(t *testing.T) {
		p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d", CABundle: caPath})
		tr := netxTestTransport(t, p)
		if tr.TLSClientConfig == nil || tr.TLSClientConfig.RootCAs == nil {
			t.Fatal("配置 CA 后应设置 RootCAs")
		}
		if tr.TLSClientConfig.MinVersion == 0 {
			t.Fatal("应设置最低 TLS 版本")
		}
		if _, err := cert.Verify(x509.VerifyOptions{
			Roots:     tr.TLSClientConfig.RootCAs,
			DNSName:   "ca.muxpool2api.test",
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Fatalf("自定义 CA 未被加入根池: %v", err)
		}
	})

	t.Run("环境变量 MUXPOOL2API_CA_BUNDLE", func(t *testing.T) {
		t.Setenv("MUXPOOL2API_CA_BUNDLE", caPath)
		t.Setenv("SSL_CERT_FILE", "")
		p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d"})
		if netxTestTransport(t, p).TLSClientConfig == nil {
			t.Fatal("MUXPOOL2API_CA_BUNDLE 应生效")
		}
	})

	t.Run("显式参数优先于环境变量", func(t *testing.T) {
		t.Setenv("MUXPOOL2API_CA_BUNDLE", filepath.Join(dir, "missing-ca.pem"))
		p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d", CABundle: caPath})
		if netxTestTransport(t, p).TLSClientConfig == nil {
			t.Fatal("显式 CABundle 应优先且生效")
		}
	})

	t.Run("环境变量 SSL_CERT_FILE", func(t *testing.T) {
		t.Setenv("MUXPOOL2API_CA_BUNDLE", "")
		t.Setenv("SSL_CERT_FILE", caPath)
		p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d"})
		if netxTestTransport(t, p).TLSClientConfig == nil {
			t.Fatal("SSL_CERT_FILE 应生效")
		}
	})

	t.Run("缺失的 SSL_CERT_FILE 静默回退", func(t *testing.T) {
		t.Setenv("MUXPOOL2API_CA_BUNDLE", "")
		t.Setenv("SSL_CERT_FILE", filepath.Join(dir, "nope.pem"))
		p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d"})
		if tr := netxTestTransport(t, p); tr.TLSClientConfig != nil {
			t.Fatal("SSL_CERT_FILE 缺失时应回退系统根池（不设置 RootCAs）")
		}
	})

	t.Run("缺失的显式 CA 返回错误", func(t *testing.T) {
		_, err := NewPool(PoolConfig{CredentialDigest: "d", CABundle: filepath.Join(dir, "missing.pem")})
		if err == nil || !strings.Contains(err.Error(), "读取 CA 证书") {
			t.Fatalf("缺失 CA 应返回明确错误，实际 %v", err)
		}
	})

	t.Run("缺失的 MUXPOOL2API_CA_BUNDLE 返回错误", func(t *testing.T) {
		t.Setenv("MUXPOOL2API_CA_BUNDLE", filepath.Join(dir, "missing-env.pem"))
		t.Setenv("SSL_CERT_FILE", "")
		_, err := NewPool(PoolConfig{CredentialDigest: "d"})
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("MUXPOOL2API_CA_BUNDLE 缺失应返回含 os.ErrNotExist 的错误，实际 %v", err)
		}
	})

	t.Run("非法 PEM 返回错误", func(t *testing.T) {
		badPath := filepath.Join(dir, "bad.pem")
		if err := os.WriteFile(badPath, []byte("not a certificate"), 0o600); err != nil {
			t.Fatalf("写入非法 PEM 失败: %v", err)
		}
		_, err := NewPool(PoolConfig{CredentialDigest: "d", CABundle: badPath})
		if err == nil || !strings.Contains(err.Error(), "没有可用的 PEM 证书") {
			t.Fatalf("非法 PEM 应返回明确错误，实际 %v", err)
		}
	})
}

// TestTransportDefaults 校验连接池默认参数。
func TestTransportDefaults(t *testing.T) {
	t.Setenv("MUXPOOL2API_CA_BUNDLE", "")
	t.Setenv("SSL_CERT_FILE", "")

	p := netxTestMustPool(t, PoolConfig{CredentialDigest: "d"})
	tr := netxTestTransport(t, p)
	if p.HTTPClient().Timeout != 30*time.Second {
		t.Fatalf("默认 Timeout 应为 30s，实际 %s", p.HTTPClient().Timeout)
	}
	if tr.MaxIdleConns != 8 || tr.MaxIdleConnsPerHost != 8 {
		t.Fatalf("默认空闲连接数应为 8，实际 %d/%d", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("默认空闲超时应为 90s，实际 %s", tr.IdleConnTimeout)
	}
	if tr.TLSClientConfig != nil {
		t.Fatal("未配置 CA 时不应覆盖 TLSClientConfig，以便沿用系统根池")
	}

	custom := netxTestMustPool(t, PoolConfig{
		CredentialDigest: "d",
		Timeout:          3 * time.Second,
		MaxIdlePerKey:    2,
		IdleTTL:          10 * time.Second,
	})
	ctr := netxTestTransport(t, custom)
	if custom.HTTPClient().Timeout != 3*time.Second ||
		ctr.MaxIdleConns != 2 || ctr.MaxIdleConnsPerHost != 2 ||
		ctr.IdleConnTimeout != 10*time.Second {
		t.Fatalf("自定义参数未生效: timeout=%s maxIdle=%d idle=%s",
			custom.HTTPClient().Timeout, ctr.MaxIdleConns, ctr.IdleConnTimeout)
	}
}

// TestTransportRegistrySeparatesTimeout 校验同一账号的不同单请求超时不会复用
// 同一个 http.Client（否则短超时会被流式长请求继承）。
func TestTransportRegistrySeparatesTimeout(t *testing.T) {
	reg := NewRegistry()
	base := PoolConfig{AccountUID: "u", CredentialDigest: "digest-t", Proxy: "http://127.0.0.1:3128"}
	short := base
	short.Timeout = 10 * time.Second
	long := base
	long.Timeout = 10 * time.Minute

	p1, err := reg.Pool(short)
	if err != nil {
		t.Fatalf("短超时 Pool: %v", err)
	}
	p2, err := reg.Pool(long)
	if err != nil {
		t.Fatalf("长超时 Pool: %v", err)
	}
	if p1 == p2 {
		t.Fatal("不同单请求超时必须使用不同 Pool")
	}
	if got := reg.Stats().Keys; got != 2 {
		t.Fatalf("应有两个隔离键，实际 %d", got)
	}
	reg.Drop(p1.Key())
	if got := reg.Stats().Keys; got != 0 {
		t.Fatalf("Drop 应移除该账号全部超时实例，实际还剩 %d", got)
	}
}
