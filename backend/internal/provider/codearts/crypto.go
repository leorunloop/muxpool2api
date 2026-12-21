// Package codearts 是华为云 CodeArts（盘古助手/码道）通道的 Go 原生实现：
// 账号池、OAuth（PKCE + DPoP）、模型目录、积分/签到/保活，以及聊天 SSE 转发。
//
// 磁盘格式按当前规范 逐字段兼容：settings.json 的 "codearts"
// 段、accounts/codearts/codearts-<uid>.json 与同目录的 state.json。
package codearts

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"sort"
	"strings"
	"time"
)

// P-256 曲线参数（与 现有实现 一致）。
var (
	p256N, _ = new(big.Int).SetString("ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551", 16)
)

// B64URL 是去掉 "=" 的 base64url 编码。
func B64URL(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

// B64URLDecode 是宽松的 base64url 解码（自动补 "="）。
func B64URLDecode(text string) ([]byte, error) {
	text = strings.TrimRight(text, "=")
	return base64.RawURLEncoding.DecodeString(text)
}

func b64urlBigInt(v *big.Int) string {
	buf := make([]byte, 32)
	v.FillBytes(buf)
	return B64URL(buf)
}

// GenerateKeypair 生成 P-256 私钥，返回 (d, x, y)。
func GenerateKeypair() (d, x, y *big.Int, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	rawD, err := priv.Bytes()
	if err != nil {
		return nil, nil, nil, err
	}
	rawPub, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, nil, nil, err
	}
	return new(big.Int).SetBytes(rawD), new(big.Int).SetBytes(rawPub[1:33]), new(big.Int).SetBytes(rawPub[33:65]), nil
}

// scalarBytes 把 P-256 标量补零为 32 字节大端。
func scalarBytes(v *big.Int) []byte {
	out := make([]byte, 32)
	v.FillBytes(out)
	return out
}

// pointBytes 把 P-256 公钥坐标编码为 SEC1 非压缩点（0x04||X||Y）。
func pointBytes(x, y *big.Int) []byte {
	out := make([]byte, 65)
	out[0] = 4
	x.FillBytes(out[1:33])
	y.FillBytes(out[33:65])
	return out
}

// JWKFromKeypair 生成可持久化的私有 JWK（字段与 Python 一致）。
func JWKFromKeypair(d, x, y *big.Int) map[string]any {
	return map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   b64urlBigInt(x),
		"y":   b64urlBigInt(y),
		"d":   b64urlBigInt(d),
	}
}

// PublicJWK 去掉私有分量。
func PublicJWK(jwk map[string]any) map[string]any {
	return map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   jwk["x"],
		"y":   jwk["y"],
	}
}

// KeypairFromJWK 从持久化 JWK 恢复 (d,x,y)，校验公私钥一致。
func KeypairFromJWK(jwk map[string]any) (d, x, y *big.Int, err error) {
	if jwk == nil || fmt.Sprint(jwk["kty"]) != "EC" || fmt.Sprint(jwk["crv"]) != "P-256" {
		return nil, nil, nil, errors.New("invalid DPoP JWK curve")
	}
	decode := func(key string) (*big.Int, error) {
		raw, ok := jwk[key].(string)
		if !ok || raw == "" {
			return nil, fmt.Errorf("missing %s", key)
		}
		buf, derr := B64URLDecode(raw)
		if derr != nil {
			return nil, derr
		}
		return new(big.Int).SetBytes(buf), nil
	}
	if d, err = decode("d"); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid DPoP JWK fields: %w", err)
	}
	if x, err = decode("x"); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid DPoP JWK fields: %w", err)
	}
	if y, err = decode("y"); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid DPoP JWK fields: %w", err)
	}
	if d.Sign() <= 0 || d.Cmp(p256N) >= 0 {
		return nil, nil, nil, errors.New("invalid DPoP JWK private scalar")
	}
	curve := elliptic.P256()
	if x.Sign() < 0 || x.Cmp(curve.Params().P) >= 0 || y.Sign() < 0 || y.Cmp(curve.Params().P) >= 0 {
		return nil, nil, nil, errors.New("invalid DPoP JWK public point")
	}
	priv, perr := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalarBytes(d))
	if perr != nil {
		return nil, nil, nil, errors.New("DPoP JWK public/private key mismatch")
	}
	pubRaw, perr := priv.PublicKey.Bytes()
	if perr != nil || len(pubRaw) != 65 {
		return nil, nil, nil, errors.New("DPoP JWK public/private key mismatch")
	}
	if new(big.Int).SetBytes(pubRaw[1:33]).Cmp(x) != 0 || new(big.Int).SetBytes(pubRaw[33:65]).Cmp(y) != 0 {
		return nil, nil, nil, errors.New("DPoP JWK public/private key mismatch")
	}
	return d, x, y, nil
}

// SignES256 返回 JOSE raw r||s（低 S）签名。
func SignES256(d *big.Int, message []byte) ([]byte, error) {
	if d == nil || d.Sign() <= 0 || d.Cmp(p256N) >= 0 {
		return nil, errors.New("invalid P-256 private scalar")
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalarBytes(d))
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(message)
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return nil, err
	}
	// 低 S 归一化（JOSE 习惯，按当前规范一致）。
	half := new(big.Int).Rsh(p256N, 1)
	if s.Cmp(half) > 0 {
		s = new(big.Int).Sub(p256N, s)
	}
	out := make([]byte, 64)
	r.FillBytes(out[:32])
	s.FillBytes(out[32:])
	return out, nil
}

// VerifyES256 验证 JOSE raw r||s 签名。
func VerifyES256(x, y *big.Int, message, signature []byte) bool {
	if len(signature) != 64 {
		return false
	}
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if r.Sign() <= 0 || r.Cmp(p256N) >= 0 || s.Sign() <= 0 || s.Cmp(p256N) >= 0 {
		return false
	}
	if x == nil || y == nil || x.Sign() < 0 || y.Sign() < 0 || x.BitLen() > 256 || y.BitLen() > 256 {
		return false
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pointBytes(x, y))
	if err != nil {
		return false
	}
	digest := sha256.Sum256(message)
	return ecdsa.Verify(pub, digest[:], r, s)
}

// DPoPProof 生成 DPoP JWT（htm=POST，htu=token 端点）。
func DPoPProof(jwk map[string]any, htu string) (string, error) {
	d, _, _, err := KeypairFromJWK(jwk)
	if err != nil {
		return "", err
	}
	header := map[string]any{
		"alg": "ES256",
		"typ": "dpop+jwt",
		"jwk": PublicJWK(jwk),
	}
	payload := map[string]any{
		"htm": "POST",
		"htu": htu,
		"iat": time.Now().Unix(),
		"jti": RandomHex(16),
	}
	headRaw, err := json.Marshal(header) // Go 的 map 序列化按 key 排序，与 Python sort_keys 一致
	if err != nil {
		return "", err
	}
	bodyRaw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	signingInput := B64URL(headRaw) + "." + B64URL(bodyRaw)
	sig, err := SignES256(d, []byte(signingInput))
	if err != nil {
		return "", err
	}
	return signingInput + "." + B64URL(sig), nil
}

// PKCEPair 返回 (code_verifier, code_challenge)。
func PKCEPair() (string, string) {
	buf := make([]byte, 64)
	_, _ = rand.Read(buf)
	verifier := B64URL(buf)
	challenge := sha256.Sum256([]byte(verifier))
	return verifier, B64URL(challenge[:])
}

// RandomHex 返回 n 字节随机数的十六进制。
func RandomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// randomTokenHex 返回 n 字节随机数的十六进制（别名，方便阅读）。
func randomTokenHex(n int) string { return RandomHex(n) }

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// quoteComponent 按当前规范urllib.parse.quote(safe="")。
func quoteComponent(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func canonicalURI(path string) string {
	if path == "" {
		path = "/"
	}
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		segments[i] = quoteComponent(seg)
	}
	out := strings.Join(segments, "/")
	if !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}

func canonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}
	type pair struct{ k, v string }
	var pairs []pair
	for _, item := range strings.Split(raw, "&") {
		if item == "" {
			continue
		}
		k, v, _ := strings.Cut(item, "=")
		dk, err1 := url.QueryUnescape(k)
		if err1 != nil {
			dk = k
		}
		dv, err2 := url.QueryUnescape(v)
		if err2 != nil {
			dv = v
		}
		pairs = append(pairs, pair{dk, dv})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, quoteComponent(p.k)+"="+quoteComponent(p.v))
	}
	return strings.Join(parts, "&")
}

// SignRequest 给请求头加华为云 SDK-HMAC-SHA256 签名，返回新的 headers map。
func SignRequest(method, rawURL string, headers map[string]string, body []byte,
	accessKey, secretKey, securityToken, xDate string) (map[string]string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(headers)+5)
	for k, v := range headers {
		out[k] = v
	}
	date := xDate
	if date == "" {
		date = time.Now().UTC().Format("20060102T150405Z")
	}
	out["X-Sdk-Date"] = date
	out["Host"] = parsed.Host
	if securityToken != "" {
		out["X-Security-Token"] = securityToken
	}
	payloadHash := sha256Hex(body)
	out["X-Sdk-Content-Sha256"] = payloadHash

	lower := make(map[string]string, len(out))
	for k, v := range out {
		lower[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	signedKeys := make([]string, 0, len(lower))
	for k := range lower {
		signedKeys = append(signedKeys, k)
	}
	sort.Strings(signedKeys)
	var canonicalHeaders strings.Builder
	for _, k := range signedKeys {
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(lower[k])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(signedKeys, ";")
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		canonicalURI(parsed.Path),
		canonicalQuery(parsed.RawQuery),
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{
		"SDK-HMAC-SHA256",
		date,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")
	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))
	out["Authorization"] = "SDK-HMAC-SHA256 Access=" + accessKey +
		", SignedHeaders=" + signedHeaders + ", Signature=" + signature
	return out, nil
}
