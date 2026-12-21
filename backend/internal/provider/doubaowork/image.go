package doubaowork

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxImageSizeBytes   = 20 * 1024 * 1024
	maxImagesPerTurn    = 6
	maxUploadConcurrent = 3
	imageCacheTTL       = 30 * time.Minute
	imageCacheMaxSize   = 256
	imageFetchTimeout   = 30 * time.Second
	imageStepTimeout    = 30 * time.Second

	upstreamPrepareUploadPath = "/alice/resource/prepare_upload"
	imagexAPIVersion          = "2018-08-01"
	imagexRegion              = "cn-north-1"
	imagexService             = "imagex"
)

// ImageInput 表示从消息内容提取出的原始图片输入。
type ImageInput struct {
	URL    string
	Format string
}

// UploadedImage 表示可用于 /chat/completion content_block 的已上传图片元数据。
type UploadedImage struct {
	Name   string
	URI    string
	Width  int
	Height int
	Format string
}

type cachedUploadedImage struct {
	img UploadedImage
	at  time.Time
}

type prepareUploadCredentials struct {
	ServiceID    string
	UploadHost   string
	AccessKey    string
	SecretKey    string
	SessionToken string
}

type applyImageUploadResult struct {
	StoreURI   string
	Auth       string
	TOSHost    string
	SessionKey string
}

// ---------------------------------------------------------------------------
// 进程内上传去重缓存（TTL 30m，容量 256）
// ---------------------------------------------------------------------------

func (s *Service) getCachedImage(key string, now time.Time) (UploadedImage, bool) {
	s.imgCacheMu.Lock()
	defer s.imgCacheMu.Unlock()
	if s.imgCache == nil {
		return UploadedImage{}, false
	}
	entry, ok := s.imgCache[key]
	if !ok {
		return UploadedImage{}, false
	}
	if now.Sub(entry.at) > imageCacheTTL {
		delete(s.imgCache, key)
		return UploadedImage{}, false
	}
	return entry.img, true
}

func (s *Service) putCachedImage(key string, img UploadedImage, now time.Time) {
	s.imgCacheMu.Lock()
	defer s.imgCacheMu.Unlock()
	if s.imgCache == nil {
		s.imgCache = make(map[string]cachedUploadedImage)
	}
	if len(s.imgCache) >= imageCacheMaxSize {
		for k, v := range s.imgCache {
			if now.Sub(v.at) > imageCacheTTL {
				delete(s.imgCache, k)
			}
		}
		for len(s.imgCache) >= imageCacheMaxSize {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range s.imgCache {
				if oldestKey == "" || v.at.Before(oldestAt) {
					oldestKey = k
					oldestAt = v.at
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.imgCache, oldestKey)
		}
	}
	s.imgCache[key] = cachedUploadedImage{img: img, at: now}
}

// ---------------------------------------------------------------------------
// 图片输入解析、下载与格式/尺寸嗅探
// ---------------------------------------------------------------------------

func normalizeImageFormat(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "png", "image/png":
		return "png"
	case "jpg", "jpeg", "image/jpg", "image/jpeg":
		return "jpeg"
	case "webp", "image/webp":
		return "webp"
	case "gif", "image/gif":
		return "gif"
	default:
		return ""
	}
}

func imageFormatFromPath(raw string) string {
	cleaned := strings.SplitN(strings.SplitN(raw, "?", 2)[0], "~", 2)[0]
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(cleaned)), ".")
	return normalizeImageFormat(ext)
}

func imageNameFor(format string) string {
	if format == "" {
		return "image"
	}
	return "image." + format
}

func isAllowedDataMIME(mime string) bool {
	m := strings.ToLower(strings.TrimSpace(mime))
	if m == "" || m == "application/octet-stream" {
		return true
	}
	return normalizeImageFormat(m) != ""
}

// resolveImageSource 解析 data URI / HTTP(S) URL / tos-cn-i-... URI。
// 若为已上传的 tos-cn-i- URI，reused 非 nil 且无需上传。
func resolveImageSource(ctx context.Context, in ImageInput) (data []byte, reused *UploadedImage, err error) {
	raw := strings.TrimSpace(in.URL)
	if raw == "" {
		return nil, nil, errBadRequestMsg("图片地址不能为空")
	}

	if strings.HasPrefix(raw, "tos-cn-i-") {
		format := firstNonEmpty(normalizeImageFormat(in.Format), imageFormatFromPath(raw))
		name := ""
		if seg := path.Base(strings.SplitN(raw, "?", 2)[0]); seg != "" && seg != "." && seg != "/" && seg != raw && strings.Contains(seg, ".") {
			name = seg
		}
		if name == "" {
			name = imageNameFor(format)
		}
		return nil, &UploadedImage{
			Name:   name,
			URI:    raw,
			Format: format,
		}, nil
	}

	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:") {
		meta, payload, ok := strings.Cut(raw[5:], ",")
		if !ok {
			return nil, nil, errBadRequestMsg("无效的 data URI 图片格式")
		}
		parts := strings.Split(meta, ";")
		mimeType := strings.TrimSpace(parts[0])
		if !isAllowedDataMIME(mimeType) {
			return nil, nil, errBadRequest("不支持的图片 MIME 类型：%s", mimeType)
		}
		hasBase64 := false
		for _, p := range parts[1:] {
			if strings.EqualFold(strings.TrimSpace(p), "base64") {
				hasBase64 = true
				break
			}
		}
		if !hasBase64 {
			return nil, nil, errBadRequestMsg("data URI 图片仅支持 base64 编码")
		}
		cleaned := strings.NewReplacer("\r", "", "\n", "", " ", "").Replace(payload)
		if base64.StdEncoding.DecodedLen(len(cleaned)) > maxImageSizeBytes+3 {
			return nil, nil, errBadRequest("图片大小超过 %d MiB 上限", maxImageSizeBytes>>20)
		}
		decoded, derr := base64.StdEncoding.DecodeString(cleaned)
		if derr != nil {
			decoded, derr = base64.RawStdEncoding.DecodeString(cleaned)
		}
		if derr != nil {
			return nil, nil, errBadRequest("base64 图片解码失败：%v", derr)
		}
		if len(decoded) == 0 {
			return nil, nil, errBadRequestMsg("图片内容不能为空")
		}
		if len(decoded) > maxImageSizeBytes {
			return nil, nil, errBadRequest("图片大小超过 %d MiB 上限", maxImageSizeBytes>>20)
		}
		return decoded, nil, nil
	}

	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		fctx, cancel := context.WithTimeout(ctx, imageFetchTimeout)
		defer cancel()
		req, rerr := http.NewRequestWithContext(fctx, http.MethodGet, raw, nil)
		if rerr != nil {
			return nil, nil, errBadRequest("无效的图片 URL：%v", rerr)
		}
		req.Header.Set("User-Agent", upstreamUserAgent)
		client := &http.Client{Timeout: imageFetchTimeout}
		resp, derr := client.Do(req)
		if derr != nil {
			return nil, nil, errBadRequest("下载图片失败：%v", derr)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, nil, errBadRequest("下载图片失败（HTTP %d）", resp.StatusCode)
		}
		if resp.ContentLength > maxImageSizeBytes {
			return nil, nil, errBadRequest("图片大小超过 %d MiB 上限", maxImageSizeBytes>>20)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxImageSizeBytes+1))
		if rerr != nil {
			return nil, nil, errBadRequest("读取图片内容失败：%v", rerr)
		}
		if len(body) > maxImageSizeBytes {
			return nil, nil, errBadRequest("图片大小超过 %d MiB 上限", maxImageSizeBytes>>20)
		}
		if len(body) == 0 {
			return nil, nil, errBadRequestMsg("下载的图片内容为空")
		}
		return body, nil, nil
	}

	return nil, nil, errBadRequest("不支持的图片地址格式：%s", truncateRunes(raw, 60))
}

// inspectImage 识别图片真实格式（png/jpeg/webp/gif）与宽高。
// 若魔数已确认格式但帧头损坏无法解出宽高，回退 0x0 而不阻断上传。
func inspectImage(data []byte) (format string, width, height int, ok bool) {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		format = "png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		format = "jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		format = "gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		w, h := parseWebPDimensions(data)
		return "webp", w, h, true
	}

	if format != "" {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			return format, cfg.Width, cfg.Height, true
		}
		return format, 0, 0, true
	}

	if cfg, decFmt, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if nf := normalizeImageFormat(decFmt); nf != "" {
			return nf, cfg.Width, cfg.Height, true
		}
	}
	return "", 0, 0, false
}

// parseWebPDimensions 轻量解析 WebP VP8/VP8L/VP8X 帧头尺寸；失败返回 0, 0。
func parseWebPDimensions(data []byte) (int, int) {
	if len(data) < 20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0
	}
	pos := 12
	for pos+8 <= len(data) {
		fourCC := string(data[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		payloadStart := pos + 8
		if chunkSize < 0 || payloadStart > len(data) {
			return 0, 0
		}
		payload := data[payloadStart:]
		if chunkSize < len(payload) {
			payload = payload[:chunkSize]
		}
		switch fourCC {
		case "VP8 ":
			if len(payload) >= 10 && (payload[0]&1) == 0 && payload[3] == 0x9d && payload[4] == 0x01 && payload[5] == 0x2a {
				w := int(binary.LittleEndian.Uint16(payload[6:8])) & 0x3fff
				h := int(binary.LittleEndian.Uint16(payload[8:10])) & 0x3fff
				return w, h
			}
			return 0, 0
		case "VP8L":
			if len(payload) >= 5 && payload[0] == 0x2f {
				b := binary.LittleEndian.Uint32(payload[1:5])
				w := int(b&0x3fff) + 1
				h := int((b>>14)&0x3fff) + 1
				return w, h
			}
			return 0, 0
		case "VP8X":
			if len(payload) >= 10 {
				w := (int(payload[4]) | int(payload[5])<<8 | int(payload[6])<<16) + 1
				h := (int(payload[7]) | int(payload[8])<<8 | int(payload[9])<<16) + 1
				return w, h
			}
			return 0, 0
		}
		step := chunkSize
		if step%2 == 1 {
			step++
		}
		pos = payloadStart + step
	}
	return 0, 0
}

// ---------------------------------------------------------------------------
// AWS Signature V4（ImageX 协议：SignedHeaders=x-amz-date;x-amz-security-token）
// ---------------------------------------------------------------------------

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256Bytes(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func awsURIEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		isUnreserved := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~'
		if isUnreserved {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalQueryString(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		ek := awsURIEscape(k)
		for _, v := range vals {
			parts = append(parts, ek+"="+awsURIEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

// signImageXRequest 使用 AWS4-HMAC-SHA256 为 ImageX 请求签名。
// 按 ImageX 协议要求，SignedHeaders 仅包含 x-amz-date;x-amz-security-token（不含 host）。
func signImageXRequest(req *http.Request, body []byte, accessKey, secretKey, sessionToken string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := amzDate[:8]
	scope := dateStamp + "/" + imagexRegion + "/" + imagexService + "/aws4_request"

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQuery := canonicalQueryString(req.URL.Query())
	token := strings.TrimSpace(sessionToken)
	canonicalHeaders := "x-amz-date:" + amzDate + "\n" +
		"x-amz-security-token:" + token + "\n"
	const signedHeaders = "x-amz-date;x-amz-security-token"

	payloadHash := sha256HexBytes(body)
	canonicalReq := req.Method + "\n" +
		canonicalURI + "\n" +
		canonicalQuery + "\n" +
		canonicalHeaders + "\n" +
		signedHeaders + "\n" +
		payloadHash

	stringToSign := "AWS4-HMAC-SHA256\n" +
		amzDate + "\n" +
		scope + "\n" +
		sha256Hex(canonicalReq)

	kDate := hmacSHA256Bytes([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256Bytes(kDate, imagexRegion)
	kService := hmacSHA256Bytes(kRegion, imagexService)
	kSigning := hmacSHA256Bytes(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256Bytes(kSigning, stringToSign))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, signature)

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Security-Token", token)
	req.Header.Set("Authorization", auth)
}

// ---------------------------------------------------------------------------
// 四步上传链路
// ---------------------------------------------------------------------------

func isLocalTestHost(hostOrURL string) bool {
	s := strings.TrimSpace(hostOrURL)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return true
	}
	h := s
	if parsedHost, _, err := net.SplitHostPort(s); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func imagexBaseURL(uploadHost string) string {
	host := strings.TrimSpace(uploadHost)
	originOverride := strings.TrimSpace(os.Getenv("MUXPOOL2API_DOUBAOWORK_ORIGIN"))
	if isLocalTestHost(host) {
		if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
			return strings.TrimRight(host, "/") + "/"
		}
		return "http://" + strings.TrimRight(host, "/") + "/"
	}
	if originOverride != "" || host == "" {
		return upstreamOrigin() + "/top/v1"
	}
	return "https://" + strings.TrimRight(host, "/") + "/"
}

func tosBaseURL(tosHost string) string {
	host := strings.TrimSpace(tosHost)
	if host == "" {
		if originOverride := strings.TrimSpace(os.Getenv("MUXPOOL2API_DOUBAOWORK_ORIGIN")); originOverride != "" {
			return strings.TrimRight(originOverride, "/")
		}
		return ""
	}
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		return strings.TrimRight(host, "/")
	}
	if isLocalTestHost(host) {
		return "http://" + strings.TrimRight(host, "/")
	}
	return "https://" + strings.TrimRight(host, "/")
}

// uploadImages 并发上传当前轮次的全部图片（并发度 <= 3），保持原顺序返回。
func (s *Service) uploadImages(ctx context.Context, a *account, inputs []ImageInput) ([]UploadedImage, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > maxImagesPerTurn {
		return nil, errBadRequest("单轮最多支持 %d 张图片（当前 %d 张）", maxImagesPerTurn, len(inputs))
	}
	if len(inputs) == 1 {
		img, err := s.uploadSingleImage(ctx, a, inputs[0])
		if err != nil {
			return nil, err
		}
		return []UploadedImage{img}, nil
	}

	out := make([]UploadedImage, len(inputs))
	errs := make([]error, len(inputs))
	sem := make(chan struct{}, maxUploadConcurrent)
	var wg sync.WaitGroup
	uctx, cancel := context.WithCancel(ctx)
	defer cancel()

	for i, in := range inputs {
		wg.Add(1)
		go func(idx int, item ImageInput) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-uctx.Done():
				errs[idx] = uctx.Err()
				return
			}
			defer func() { <-sem }()
			img, err := s.uploadSingleImage(uctx, a, item)
			if err != nil {
				errs[idx] = err
				cancel()
				return
			}
			out[idx] = img
		}(i, in)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) uploadSingleImage(ctx context.Context, a *account, in ImageInput) (UploadedImage, error) {
	data, reused, err := resolveImageSource(ctx, in)
	if err != nil {
		return UploadedImage{}, err
	}
	if reused != nil {
		return *reused, nil
	}

	format, width, height, ok := inspectImage(data)
	if !ok {
		return UploadedImage{}, errBadRequestMsg("不支持或损坏的图片格式（仅支持 png/jpeg/webp/gif）")
	}

	cacheKey := a.UID + "|" + sha256HexBytes(data)
	if cached, hit := s.getCachedImage(cacheKey, time.Now()); hit {
		return cached, nil
	}

	creds, err := s.stepPrepareUpload(ctx, a)
	if err != nil {
		return UploadedImage{}, err
	}
	applied, err := s.stepApplyImageUpload(ctx, a, creds, len(data), format)
	if err != nil {
		return UploadedImage{}, err
	}
	if err := s.stepUploadTOS(ctx, a, applied, data); err != nil {
		return UploadedImage{}, err
	}
	committed, err := s.stepCommitImageUpload(ctx, a, creds, applied.SessionKey)
	if err != nil {
		return UploadedImage{}, err
	}

	finalFormat := firstNonEmpty(committed.Format, format)
	finalWidth := width
	if committed.Width > 0 {
		finalWidth = committed.Width
	}
	finalHeight := height
	if committed.Height > 0 {
		finalHeight = committed.Height
	}
	finalURI := firstNonEmpty(committed.URI, applied.StoreURI)

	res := UploadedImage{
		Name:   imageNameFor(finalFormat),
		URI:    finalURI,
		Width:  finalWidth,
		Height: finalHeight,
		Format: finalFormat,
	}
	s.putCachedImage(cacheKey, res, time.Now())
	return res, nil
}

func (s *Service) stepPrepareUpload(ctx context.Context, a *account) (*prepareUploadCredentials, error) {
	endpoint, err := buildChatURL(upstreamOrigin()+upstreamPrepareUploadPath, a)
	if err != nil {
		return nil, errBadRequest("构造 prepare_upload 地址失败：%v", err)
	}
	cctx, cancel := context.WithTimeout(ctx, imageStepTimeout)
	defer cancel()

	body := `{"tenant_id":"5","scene_id":"5","resource_type":2}`
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return nil, errBadRequest("构造 prepare_upload 请求失败：%v", err)
	}
	for k, v := range s.accountHeaders(a) {
		req.Header.Set(k, v)
	}
	req.Header.Set("agw-js-conv", "str")

	client, err := s.clientFor(a)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errUnavailable("请求 prepare_upload 失败：%v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, errAuth("豆包工作 Cookie 失效（prepare_upload）", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errUpstream(fmt.Sprintf("prepare_upload HTTP %d: %s", resp.StatusCode, truncateRunes(strings.TrimSpace(string(raw)), 200)), resp.StatusCode, "")
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, errUpstream("prepare_upload 响应解析失败："+err.Error(), http.StatusBadGateway, "")
	}
	if codeVal, exists := payload["code"]; exists && codeVal != nil {
		if code := int(rawFloat(codeVal)); code != 0 {
			msg := firstNonEmpty(str(payload["message"]), str(payload["msg"]))
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				return nil, errAuth(fmt.Sprintf("prepare_upload 鉴权失败（code=%d）%s", code, msg), code)
			}
			return nil, errUpstream(fmt.Sprintf("prepare_upload 失败（code=%d）%s", code, msg), resp.StatusCode, "")
		}
	}

	dataMap, _ := payload["data"].(map[string]any)
	pickStr := func(key string) string {
		if dataMap != nil {
			if v := strings.TrimSpace(str(dataMap[key])); v != "" {
				return v
			}
		}
		return strings.TrimSpace(str(payload[key]))
	}
	var tokenMap map[string]any
	if dataMap != nil {
		tokenMap, _ = dataMap["upload_auth_token"].(map[string]any)
	}
	if tokenMap == nil {
		tokenMap, _ = payload["upload_auth_token"].(map[string]any)
	}

	creds := &prepareUploadCredentials{
		ServiceID:  pickStr("service_id"),
		UploadHost: pickStr("upload_host"),
	}
	if tokenMap != nil {
		creds.AccessKey = strings.TrimSpace(firstNonEmpty(str(tokenMap["access_key"]), str(tokenMap["AccessKeyID"])))
		creds.SecretKey = strings.TrimSpace(firstNonEmpty(str(tokenMap["secret_key"]), str(tokenMap["SecretAccessKey"])))
		creds.SessionToken = strings.TrimSpace(firstNonEmpty(str(tokenMap["session_token"]), str(tokenMap["SessionToken"])))
	}
	if creds.ServiceID == "" || creds.AccessKey == "" || creds.SecretKey == "" || creds.SessionToken == "" {
		return nil, errUpstream("prepare_upload 响应缺少上传凭证", http.StatusBadGateway, "")
	}
	return creds, nil
}

func (s *Service) stepApplyImageUpload(ctx context.Context, a *account, creds *prepareUploadCredentials, fileSize int, format string) (*applyImageUploadResult, error) {
	u, err := url.Parse(imagexBaseURL(creds.UploadHost))
	if err != nil {
		return nil, errBadRequest("构造 ApplyImageUpload 地址失败：%v", err)
	}
	q := u.Query()
	q.Set("Action", "ApplyImageUpload")
	q.Set("Version", imagexAPIVersion)
	q.Set("ServiceId", creds.ServiceID)
	q.Set("NeedFallback", "true")
	q.Set("UploadNum", "1")
	q.Set("FileSize", strconv.Itoa(fileSize))
	q.Set("FileExtension", "."+format)
	u.RawQuery = q.Encode()

	cctx, cancel := context.WithTimeout(ctx, imageStepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errBadRequest("构造 ApplyImageUpload 请求失败：%v", err)
	}
	req.Header.Set("User-Agent", upstreamUserAgent)
	signImageXRequest(req, nil, creds.AccessKey, creds.SecretKey, creds.SessionToken, time.Now())

	client, err := s.clientFor(a)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errUnavailable("请求 ApplyImageUpload 失败：%v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != http.StatusOK {
		return nil, errUpstream(fmt.Sprintf("ApplyImageUpload HTTP %d: %s", resp.StatusCode, truncateRunes(strings.TrimSpace(string(raw)), 200)), resp.StatusCode, "")
	}

	var parsed struct {
		ResponseMetadata struct {
			Error *struct {
				Code    string `json:"Code"`
				Message string `json:"Message"`
			} `json:"Error"`
		} `json:"ResponseMetadata"`
		Result struct {
			UploadAddress struct {
				SessionKey  string   `json:"SessionKey"`
				UploadHosts []string `json:"UploadHosts"`
				StoreInfos  []struct {
					StoreURI string `json:"StoreUri"`
					Auth     string `json:"Auth"`
				} `json:"StoreInfos"`
			} `json:"UploadAddress"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, errUpstream("ApplyImageUpload 响应解析失败："+err.Error(), http.StatusBadGateway, "")
	}
	if parsed.ResponseMetadata.Error != nil {
		return nil, errUpstream(fmt.Sprintf("ApplyImageUpload 失败：%s %s", parsed.ResponseMetadata.Error.Code, parsed.ResponseMetadata.Error.Message), http.StatusBadGateway, parsed.ResponseMetadata.Error.Code)
	}
	addr := parsed.Result.UploadAddress
	if len(addr.StoreInfos) == 0 || len(addr.UploadHosts) == 0 || addr.SessionKey == "" {
		return nil, errUpstream("ApplyImageUpload 响应缺少上传地址或 StoreInfos", http.StatusBadGateway, "")
	}
	si := addr.StoreInfos[0]
	if si.StoreURI == "" || si.Auth == "" {
		return nil, errUpstream("ApplyImageUpload StoreInfos 缺少 StoreUri 或 Auth", http.StatusBadGateway, "")
	}
	return &applyImageUploadResult{
		StoreURI:   si.StoreURI,
		Auth:       si.Auth,
		TOSHost:    addr.UploadHosts[0],
		SessionKey: addr.SessionKey,
	}, nil
}

func (s *Service) stepUploadTOS(ctx context.Context, a *account, applied *applyImageUploadResult, data []byte) error {
	base := tosBaseURL(applied.TOSHost)
	if base == "" {
		return errUpstream("TOS 上传地址为空", http.StatusBadGateway, "")
	}
	uriPath := strings.TrimLeft(applied.StoreURI, "/")
	crc32Hex := fmt.Sprintf("%08x", crc32.ChecksumIEEE(data))

	client, err := s.clientFor(a)
	if err != nil {
		return err
	}

	doUpload := func(method, target string) (int, []byte, error) {
		cctx, cancel := context.WithTimeout(ctx, imageStepTimeout)
		defer cancel()
		req, rerr := http.NewRequestWithContext(cctx, method, target, bytes.NewReader(data))
		if rerr != nil {
			return 0, nil, errBadRequest("构造 TOS 上传请求失败：%v", rerr)
		}
		req.Header.Set("Authorization", applied.Auth)
		req.Header.Set("Content-CRC32", crc32Hex)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("User-Agent", upstreamUserAgent)
		resp, derr := client.Do(req)
		if derr != nil {
			return 0, nil, errUnavailable("TOS 上传失败：%v", derr)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, raw, nil
	}

	status, raw, err := doUpload(http.MethodPost, base+"/upload/v1/"+uriPath)
	if err != nil {
		return err
	}
	usedPut := false
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		usedPut = true
		status, raw, err = doUpload(http.MethodPut, base+"/"+uriPath)
		if err != nil {
			return err
		}
	}
	if status < 200 || status >= 300 {
		return errUpstream(fmt.Sprintf("TOS 上传 HTTP %d: %s", status, truncateRunes(strings.TrimSpace(string(raw)), 200)), status, "")
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if usedPut {
			return nil
		}
		return errUpstream("TOS 上传返回空响应体", http.StatusBadGateway, "")
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return errUpstream("TOS 上传响应解析失败："+err.Error(), http.StatusBadGateway, "")
	}
	if obj["error"] != nil {
		return errUpstream(fmt.Sprintf("TOS 上传失败：%s", truncateRunes(string(trimmed), 200)), http.StatusBadGateway, "")
	}
	codeVal, hasCode := obj["code"]
	successVal, hasSuccess := obj["success"]
	if hasCode && codeVal != nil && int(rawFloat(codeVal)) != 2000 {
		return errUpstream(fmt.Sprintf("TOS 上传失败（code=%v）：%s", codeVal, firstNonEmpty(str(obj["message"]), string(trimmed))), http.StatusBadGateway, "")
	}
	if hasSuccess && successVal != nil && int(rawFloat(successVal)) != 0 {
		return errUpstream(fmt.Sprintf("TOS 上传失败（success=%v）：%s", successVal, string(trimmed)), http.StatusBadGateway, "")
	}
	if (!hasCode || codeVal == nil) && (!hasSuccess || successVal == nil) {
		return errUpstream("TOS 上传响应缺少成功状态码", http.StatusBadGateway, "")
	}
	return nil
}

func (s *Service) stepCommitImageUpload(ctx context.Context, a *account, creds *prepareUploadCredentials, sessionKey string) (UploadedImage, error) {
	u, err := url.Parse(imagexBaseURL(creds.UploadHost))
	if err != nil {
		return UploadedImage{}, errBadRequest("构造 CommitImageUpload 地址失败：%v", err)
	}
	q := u.Query()
	q.Set("Action", "CommitImageUpload")
	q.Set("Version", imagexAPIVersion)
	q.Set("ServiceId", creds.ServiceID)
	u.RawQuery = q.Encode()

	bodyBytes, err := json.Marshal(map[string]string{"SessionKey": sessionKey})
	if err != nil {
		return UploadedImage{}, err
	}

	cctx, cancel := context.WithTimeout(ctx, imageStepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, u.String(), bytes.NewReader(bodyBytes))
	if err != nil {
		return UploadedImage{}, errBadRequest("构造 CommitImageUpload 请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", upstreamUserAgent)
	signImageXRequest(req, bodyBytes, creds.AccessKey, creds.SecretKey, creds.SessionToken, time.Now())

	client, err := s.clientFor(a)
	if err != nil {
		return UploadedImage{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return UploadedImage{}, errUnavailable("请求 CommitImageUpload 失败：%v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != http.StatusOK {
		return UploadedImage{}, errUpstream(fmt.Sprintf("CommitImageUpload HTTP %d: %s", resp.StatusCode, truncateRunes(strings.TrimSpace(string(raw)), 200)), resp.StatusCode, "")
	}

	var parsed struct {
		ResponseMetadata struct {
			Error *struct {
				Code    string `json:"Code"`
				Message string `json:"Message"`
			} `json:"Error"`
		} `json:"ResponseMetadata"`
		Result struct {
			Results []struct {
				URI         string `json:"Uri"`
				ImageWidth  int    `json:"ImageWidth"`
				ImageHeight int    `json:"ImageHeight"`
				ImageFormat string `json:"ImageFormat"`
			} `json:"Results"`
			PluginResult []struct {
				ImageURI    string `json:"ImageUri"`
				ImageWidth  int    `json:"ImageWidth"`
				ImageHeight int    `json:"ImageHeight"`
				ImageFormat string `json:"ImageFormat"`
			} `json:"PluginResult"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return UploadedImage{}, errUpstream("CommitImageUpload 响应解析失败："+err.Error(), http.StatusBadGateway, "")
	}
	if parsed.ResponseMetadata.Error != nil {
		return UploadedImage{}, errUpstream(fmt.Sprintf("CommitImageUpload 失败：%s %s", parsed.ResponseMetadata.Error.Code, parsed.ResponseMetadata.Error.Message), http.StatusBadGateway, parsed.ResponseMetadata.Error.Code)
	}

	var res UploadedImage
	if len(parsed.Result.Results) > 0 {
		r := parsed.Result.Results[0]
		res.URI = strings.TrimSpace(r.URI)
		res.Width = r.ImageWidth
		res.Height = r.ImageHeight
		res.Format = normalizeImageFormat(r.ImageFormat)
	}
	if len(parsed.Result.PluginResult) > 0 {
		pr := parsed.Result.PluginResult[0]
		if res.URI == "" {
			res.URI = strings.TrimSpace(pr.ImageURI)
		}
		if res.Width <= 0 {
			res.Width = pr.ImageWidth
		}
		if res.Height <= 0 {
			res.Height = pr.ImageHeight
		}
		if res.Format == "" {
			res.Format = normalizeImageFormat(pr.ImageFormat)
		}
	}
	return res, nil
}
