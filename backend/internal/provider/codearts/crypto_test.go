package codearts

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
)

// TestPKCEPairMatchesS256 验证 PKCE verifier 长度与 challenge = BASE64URL(SHA256(verifier))。
func TestPKCEPair(t *testing.T) {
	verifier, challenge := PKCEPair()
	if n := len(verifier); n < 43 || n > 128 {
		t.Fatalf("verifier 长度 = %d，不在 RFC 7636 范围", n)
	}
	sum := sha256.Sum256([]byte(verifier))
	if want := B64URL(sum[:]); challenge != want {
		t.Fatalf("challenge = %q，want %q", challenge, want)
	}
	if strings.ContainsAny(challenge, "+/=") {
		t.Fatalf("challenge 不是无填充 base64url: %q", challenge)
	}
}

// TestDPoPProofVerifies 验证 DPoP proof 的头、载荷与 ES256 签名。
func TestDPoPProofVerifies(t *testing.T) {
	d, x, y, err := GenerateKeypair()
	if err != nil {
		t.Fatalf("GenerateKeypair: %v", err)
	}
	jwk := JWKFromKeypair(d, x, y)
	htu := "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens"
	proof, err := DPoPProof(jwk, htu)
	if err != nil {
		t.Fatalf("DPoPProof: %v", err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof 不是三段 JWT: %q", proof)
	}
	headerRaw, err := B64URLDecode(parts[0])
	if err != nil {
		t.Fatalf("解 header: %v", err)
	}
	var header map[string]any
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		t.Fatalf("header JSON: %v", err)
	}
	if header["alg"] != "ES256" || header["typ"] != "dpop+jwt" {
		t.Fatalf("header = %v", header)
	}
	if _, ok := header["jwk"].(map[string]any); !ok {
		t.Fatalf("header 缺少 jwk: %v", header)
	}
	payloadRaw, err := B64URLDecode(parts[1])
	if err != nil {
		t.Fatalf("解 payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadRaw, &claims); err != nil {
		t.Fatalf("claims JSON: %v", err)
	}
	if claims["htu"] != htu || claims["htm"] != "POST" {
		t.Fatalf("claims htu/htm = %v/%v", claims["htu"], claims["htm"])
	}
	if _, ok := claims["jti"]; !ok {
		t.Fatalf("claims 缺少 jti: %v", claims)
	}
	sig, err := B64URLDecode(parts[2])
	if err != nil {
		t.Fatalf("解签名: %v", err)
	}
	message := []byte(parts[0] + "." + parts[1])
	if !VerifyES256(x, y, message, sig) {
		t.Fatal("DPoP proof 签名验签失败")
	}
}

// TestSignRequestMatchesPythonVector 用 Python crypto.sign_request 生成的已知向量
// 对照 Go 实现的规范化与签名结果。
func TestSignRequestMatchesPythonVector(t *testing.T) {
	headers := map[string]string{
		"Content-Type": "application/json",
		"X-Language":   "zh-cn",
	}
	got, err := SignRequest("GET",
		"https://snap-access.cn-north-4.myhuaweicloud.com/v1/model/builtin?b=2&a=1",
		headers, []byte(`{"x":1}`), "AK", "SK", "TOKEN", "20261215T000000Z")
	if err != nil {
		t.Fatalf("SignRequest: %v", err)
	}
	const wantAuth = "SDK-HMAC-SHA256 Access=AK, SignedHeaders=content-type;host;x-language;x-sdk-content-sha256;x-sdk-date;x-security-token, Signature=9e9a67d5263fd042d1c393d1366fb4c9c724632ff66fcfc7955e4ababab5ac5b"
	if got["Authorization"] != wantAuth {
		t.Fatalf("Authorization = %q\nwant %q", got["Authorization"], wantAuth)
	}
	if got["X-Sdk-Content-Sha256"] != "5041bf1f713df204784353e82f6a4a535931cb64f1f4b4a5aeaffcb720918b22" {
		t.Fatalf("X-Sdk-Content-Sha256 = %q", got["X-Sdk-Content-Sha256"])
	}
	if got["X-Sdk-Date"] != "20261215T000000Z" {
		t.Fatalf("X-Sdk-Date = %q", got["X-Sdk-Date"])
	}
	if got["Host"] != "snap-access.cn-north-4.myhuaweicloud.com" {
		t.Fatalf("Host = %q", got["Host"])
	}
	if got["X-Security-Token"] != "TOKEN" {
		t.Fatalf("X-Security-Token = %q", got["X-Security-Token"])
	}
	// 输入 map 不应被原地修改。
	if _, ok := headers["Authorization"]; ok {
		t.Fatal("SignRequest 修改了入参 headers")
	}
}

// TestJWKRoundTrip 验证私有 JWK 往返恢复同一密钥对。
func TestJWKRoundTrip(t *testing.T) {
	d, x, y, err := GenerateKeypair()
	if err != nil {
		t.Fatalf("GenerateKeypair: %v", err)
	}
	jwk := JWKFromKeypair(d, x, y)
	raw, err := json.Marshal(jwk)
	if err != nil {
		t.Fatalf("marshal JWK: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal JWK: %v", err)
	}
	d2, x2, y2, err := KeypairFromJWK(back)
	if err != nil {
		t.Fatalf("KeypairFromJWK: %v", err)
	}
	if d2.Cmp(d) != 0 || x2.Cmp(x) != 0 || y2.Cmp(y) != 0 {
		t.Fatal("JWK 往返后密钥不一致")
	}
	pub := PublicJWK(jwk)
	if _, ok := pub["d"]; ok {
		t.Fatal("PublicJWK 泄露了私钥 d")
	}
	if pub["kty"] != "EC" || pub["crv"] != "P-256" {
		t.Fatalf("PublicJWK = %v", pub)
	}
}

// TestB64URLDecodeTolerant 验证 base64url 解码容忍缺失的 "="。
func TestB64URLDecodeTolerant(t *testing.T) {
	raw := []byte("hello-codearts")
	enc := B64URL(raw)
	got, err := B64URLDecode(enc + "==")
	if err != nil || string(got) != string(raw) {
		t.Fatalf("B64URLDecode = %q, %v", got, err)
	}
}
