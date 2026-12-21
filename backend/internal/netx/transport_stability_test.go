package netx

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestNewPoolDisableClientTimeout(t *testing.T) {
	reg := NewRegistry()
	defer reg.CloseAll()

	cfg := PoolConfig{
		AccountUID:           "acc-stream",
		CredentialDigest:     "cred-stream",
		DisableClientTimeout: true,
	}
	p, err := reg.Pool(cfg)
	if err != nil {
		t.Fatalf("Pool(stream) failed: %v", err)
	}
	if p.HTTPClient().Timeout != 0 {
		t.Fatalf("expected streaming HTTPClient.Timeout == 0, got %v", p.HTTPClient().Timeout)
	}
	tr, ok := p.HTTPClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", p.HTTPClient().Transport)
	}
	if tr.ResponseHeaderTimeout != defaultResponseHeaderTimeout {
		t.Fatalf("expected ResponseHeaderTimeout %v, got %v", defaultResponseHeaderTimeout, tr.ResponseHeaderTimeout)
	}
	if key := poolKey(cfg); !strings.HasSuffix(key, ";timeout=stream") {
		t.Fatalf("expected stream pool key suffix, got %q", key)
	}

	reg.Drop(EgressKey("", "cred-stream"))
	p2, err := reg.Pool(cfg)
	if err != nil {
		t.Fatalf("Pool(stream) after Drop failed: %v", err)
	}
	if p2 == p {
		t.Fatalf("expected Drop to evict stream pool instance")
	}
}

func TestNewPoolBoundedHeaderTimeout(t *testing.T) {
	longPool, err := NewPool(PoolConfig{
		AccountUID: "acc-long",
		Timeout:    30 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewPool(long) failed: %v", err)
	}
	defer longPool.Close()

	if longPool.HTTPClient().Timeout != 30*time.Minute {
		t.Fatalf("expected client timeout 30m, got %v", longPool.HTTPClient().Timeout)
	}
	tr, ok := longPool.HTTPClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", longPool.HTTPClient().Transport)
	}
	if tr.ResponseHeaderTimeout != defaultResponseHeaderTimeout {
		t.Fatalf("expected capped ResponseHeaderTimeout %v, got %v", defaultResponseHeaderTimeout, tr.ResponseHeaderTimeout)
	}

	shortPool, err := NewPool(PoolConfig{
		AccountUID: "acc-short",
		Timeout:    5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewPool(short) failed: %v", err)
	}
	defer shortPool.Close()

	shortTr := shortPool.HTTPClient().Transport.(*http.Transport)
	if shortTr.ResponseHeaderTimeout != 5*time.Second {
		t.Fatalf("expected short ResponseHeaderTimeout 5s, got %v", shortTr.ResponseHeaderTimeout)
	}
}
