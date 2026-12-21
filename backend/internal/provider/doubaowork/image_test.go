package doubaowork

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeTestGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeTestWebPVP8(w, h uint16) []byte {
	payload := make([]byte, 10)
	payload[0] = 0x00 // keyframe bit = 0
	payload[3] = 0x9d
	payload[4] = 0x01
	payload[5] = 0x2a
	binary.LittleEndian.PutUint16(payload[6:8], w)
	binary.LittleEndian.PutUint16(payload[8:10], h)
	return wrapWebPChunk("VP8 ", payload)
}

func makeTestWebPVP8L(w, h uint32) []byte {
	payload := make([]byte, 5)
	payload[0] = 0x2f
	packed := (w - 1) | ((h - 1) << 14)
	binary.LittleEndian.PutUint32(payload[1:5], packed)
	return wrapWebPChunk("VP8L", payload)
}

func makeTestWebPVP8X(w, h uint32) []byte {
	payload := make([]byte, 10)
	wm1 := w - 1
	hm1 := h - 1
	payload[4] = byte(wm1 & 0xff)
	payload[5] = byte((wm1 >> 8) & 0xff)
	payload[6] = byte((wm1 >> 16) & 0xff)
	payload[7] = byte(hm1 & 0xff)
	payload[8] = byte((hm1 >> 8) & 0xff)
	payload[9] = byte((hm1 >> 16) & 0xff)
	return wrapWebPChunk("VP8X", payload)
}

func wrapWebPChunk(fourCC string, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	plen := uint32(len(payload)) //nolint:gosec // test helper with small WebP header
	_ = binary.Write(&buf, binary.LittleEndian, 4+8+plen)
	buf.WriteString("WEBP")
	buf.WriteString(fourCC)
	_ = binary.Write(&buf, binary.LittleEndian, plen)
	buf.Write(payload)
	return buf.Bytes()
}

func TestSignImageXRequest(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://imagex.bytedanceapi.com/?Action=ApplyImageUpload&Version=2018-08-01&ServiceId=svc1&NeedFallback=true&UploadNum=1&FileSize=123&FileExtension=.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 6, 30, 0, 0, time.UTC)
	signImageXRequest(req, nil, "AKIDTEST", "SECRETTEST", "STSTOKEN", now)

	if got := req.Header.Get("X-Amz-Date"); got != "20261218T063000Z" {
		t.Fatalf("X-Amz-Date = %q", got)
	}
	if got := req.Header.Get("X-Amz-Security-Token"); got != "STSTOKEN" {
		t.Fatalf("X-Amz-Security-Token = %q", got)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/20261218/cn-north-1/imagex/aws4_request, ") {
		t.Fatalf("Authorization Credential/Scope 异常: %s", auth)
	}
	if !strings.Contains(auth, "SignedHeaders=x-amz-date;x-amz-security-token, ") {
		t.Fatalf("SignedHeaders 不应包含 host: %s", auth)
	}
	if strings.Contains(auth, "SignedHeaders=host") || strings.Contains(auth, ";host") {
		t.Fatalf("SignedHeaders 严禁包含 host: %s", auth)
	}
	sigIdx := strings.Index(auth, "Signature=")
	if sigIdx < 0 || len(auth[sigIdx+len("Signature="):]) != 64 {
		t.Fatalf("Signature 长度应为 64 位 hex: %s", auth)
	}
}

func TestInspectAndResolveImageSources(t *testing.T) {
	pngBytes := makeTestPNG(t, 32, 18)
	jpegBytes := makeTestJPEG(t, 24, 16)
	gifBytes := makeTestGIF(t, 12, 9)
	vp8Bytes := makeTestWebPVP8(120, 80)
	vp8lBytes := makeTestWebPVP8L(200, 150)
	vp8xBytes := makeTestWebPVP8X(640, 480)

	cases := []struct {
		name   string
		data   []byte
		format string
		w, h   int
	}{
		{"png", pngBytes, "png", 32, 18},
		{"jpeg", jpegBytes, "jpeg", 24, 16},
		{"gif", gifBytes, "gif", 12, 9},
		{"webp-vp8", vp8Bytes, "webp", 120, 80},
		{"webp-vp8l", vp8lBytes, "webp", 200, 150},
		{"webp-vp8x", vp8xBytes, "webp", 640, 480},
		{"truncated-png-fallback-0x0", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00}, "png", 0, 0},
	}
	for _, tc := range cases {
		f, w, h, ok := inspectImage(tc.data)
		if !ok || f != tc.format || w != tc.w || h != tc.h {
			t.Errorf("%s: got (%q, %d, %d, %v), want (%q, %d, %d, true)", tc.name, f, w, h, ok, tc.format, tc.w, tc.h)
		}
	}

	// data URI 解析
	dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	gotData, reused, err := resolveImageSource(context.Background(), ImageInput{URL: dataURI})
	if err != nil || reused != nil || !bytes.Equal(gotData, pngBytes) {
		t.Fatalf("data URI 解析失败: len=%d reused=%v err=%v", len(gotData), reused, err)
	}

	// tos-cn-i- 直接透传
	_, reused, err = resolveImageSource(context.Background(), ImageInput{URL: "tos-cn-i-abc123/demo.webp"})
	if err != nil || reused == nil || reused.URI != "tos-cn-i-abc123/demo.webp" || reused.Format != "webp" || reused.Name != "demo.webp" {
		t.Fatalf("tos URI 透传异常: reused=%+v err=%v", reused, err)
	}

	// HTTP URL 下载
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Errorf("下载外部图片不应携带账号 Cookie")
		}
		_, _ = w.Write(jpegBytes)
	}))
	t.Cleanup(imgSrv.Close)
	gotHTTP, reused, err := resolveImageSource(context.Background(), ImageInput{URL: imgSrv.URL + "/pic.jpg"})
	if err != nil || reused != nil || !bytes.Equal(gotHTTP, jpegBytes) {
		t.Fatalf("HTTP 下载失败: len=%d err=%v", len(gotHTTP), err)
	}

	// 超 20 MiB 拒绝（data URI & HTTP）
	oversized := bytes.Repeat([]byte("A"), maxImageSizeBytes+10)
	bigDataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(oversized)
	_, _, err = resolveImageSource(context.Background(), ImageInput{URL: bigDataURI})
	var derr *Error
	if !errors.As(err, &derr) || derr.Kind != KindBadRequest || derr.Status != 400 {
		t.Fatalf("超 20MB data URI 应返回 400 bad request, got %#v", err)
	}

	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", maxImageSizeBytes+1))
		_, _ = w.Write([]byte("x"))
	}))
	t.Cleanup(bigSrv.Close)
	_, _, err = resolveImageSource(context.Background(), ImageInput{URL: bigSrv.URL})
	if !errors.As(err, &derr) || derr.Kind != KindBadRequest || derr.Status != 400 {
		t.Fatalf("超 20MB HTTP 图片应返回 400 bad request, got %#v", err)
	}
}

type fakeImageUploadServer struct {
	srv          *httptest.Server
	mu           sync.Mutex
	prepareHits  int
	applyHits    int
	tosHits      int
	commitHits   int
	lastChatBody string
	lastCRC32    string
	lastSigAuth  string
	prepare401   bool
	commitFail   bool
	fallbackPUT  bool
	chatHits     int
}

func newFakeImageUploadServer(t *testing.T) *fakeImageUploadServer {
	t.Helper()
	f := &fakeImageUploadServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/passport/account/info/v2/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"user_id_str":"123456","name":"测试"}}`)
		case strings.HasPrefix(r.URL.Path, "/chat/") && r.URL.Path == "/chat/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"web_id":"7123456789"}`)
		case r.URL.Path == "/alice/resource/prepare_upload":
			f.mu.Lock()
			f.prepareHits++
			is401 := f.prepare401
			f.mu.Unlock()
			if is401 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"code":401,"message":"unauthorized"}`)
				return
			}
			if r.Header.Get("Agw-Js-Conv") != "str" {
				t.Errorf("prepare_upload Agw-Js-Conv = %q, want str", r.Header.Get("Agw-Js-Conv"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"code": 0,
				"data": {
					"service_id": "svc_test",
					"upload_host": "imagex.bytedanceapi.com",
					"upload_auth_token": {
						"access_key": "AK_TEST",
						"secret_key": "SK_TEST",
						"session_token": "STS_TEST"
					}
				}
			}`)
		case r.URL.Path == "/top/v1":
			action := r.URL.Query().Get("Action")
			f.mu.Lock()
			f.lastSigAuth = r.Header.Get("Authorization")
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch action {
			case "ApplyImageUpload":
				f.mu.Lock()
				f.applyHits++
				f.mu.Unlock()
				tosHost := strings.TrimPrefix(f.srv.URL, "http://")
				_, _ = fmt.Fprintf(w, `{
					"ResponseMetadata": {},
					"Result": {
						"UploadAddress": {
							"SessionKey": "sess_key_1",
							"UploadHosts": [%q],
							"StoreInfos": [{"StoreUri": "tos-cn-i-mock/img1.png", "Auth": "tos-auth-token"}]
						}
					}
				}`, tosHost)
			case "CommitImageUpload":
				f.mu.Lock()
				f.commitHits++
				fail := f.commitFail
				f.mu.Unlock()
				if fail {
					_, _ = io.WriteString(w, `{"ResponseMetadata":{"Error":{"Code":"CommitFailed","Message":"bad session"}}}`)
					return
				}
				_, _ = io.WriteString(w, `{
					"ResponseMetadata": {},
					"Result": {
						"Results": [{"Uri": "tos-cn-i-mock/img1.png", "ImageWidth": 40, "ImageHeight": 25, "ImageFormat": "png"}]
					}
				}`)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case strings.HasPrefix(r.URL.Path, "/upload/v1/"):
			f.mu.Lock()
			fb := f.fallbackPUT
			f.mu.Unlock()
			if fb {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			f.mu.Lock()
			f.tosHits++
			f.lastCRC32 = r.Header.Get("Content-CRC32")
			f.mu.Unlock()
			wantCRC := fmt.Sprintf("%08x", crc32.ChecksumIEEE(body))
			if r.Header.Get("Content-CRC32") != wantCRC {
				t.Errorf("Content-CRC32 = %q, want %q", r.Header.Get("Content-CRC32"), wantCRC)
			}
			if r.Header.Get("Authorization") != "tos-auth-token" {
				t.Errorf("TOS Authorization = %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":2000,"message":"Success"}`)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/tos-cn-i-mock/"):
			f.mu.Lock()
			f.tosHits++
			f.lastCRC32 = r.Header.Get("Content-CRC32")
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"success":0}`)
		case r.URL.Path == "/chat/completion":
			f.mu.Lock()
			f.chatHits++
			f.lastChatBody = string(body)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: CHUNK_DELTA\ndata: {\"text\":\"这是一张图\"}\n\nevent: SSE_REPLY_END\ndata: {\"end_type\":1,\"msg_finish_attr\":{\"brief\":\"\"}}\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_ORIGIN", f.srv.URL)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_CHAT_URL", f.srv.URL+"/chat/completion")
	return f
}

func TestUploadPipelineCacheAndPutFallback(t *testing.T) {
	f := newFakeImageUploadServer(t)
	svc := newTestService(t)
	uid := res0UID(svc)
	a := svc.Get(uid)

	pngBytes := makeTestPNG(t, 40, 25)
	dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	// 第一次上传走完整 4 步
	imgs, err := svc.uploadImages(context.Background(), a, []ImageInput{{URL: dataURI}})
	if err != nil {
		t.Fatalf("uploadImages 失败: %v", err)
	}
	if len(imgs) != 1 || imgs[0].URI != "tos-cn-i-mock/img1.png" || imgs[0].Width != 40 || imgs[0].Height != 25 || imgs[0].Format != "png" {
		t.Fatalf("上传结果异常: %+v", imgs)
	}
	if f.prepareHits != 1 || f.applyHits != 1 || f.tosHits != 1 || f.commitHits != 1 {
		t.Fatalf("四步调用次数异常: prepare=%d apply=%d tos=%d commit=%d", f.prepareHits, f.applyHits, f.tosHits, f.commitHits)
	}
	if !strings.Contains(f.lastSigAuth, "SignedHeaders=x-amz-date;x-amz-security-token") || !strings.Contains(f.lastSigAuth, "cn-north-1/imagex/aws4_request") {
		t.Fatalf("SigV4 Authorization 异常: %s", f.lastSigAuth)
	}

	// 同账号同图第二次上传命中缓存，不打上游
	imgs2, err := svc.uploadImages(context.Background(), a, []ImageInput{{URL: dataURI}})
	if err != nil || imgs2[0].URI != imgs[0].URI {
		t.Fatalf("二次上传命中缓存失败: %+v err=%v", imgs2, err)
	}
	if f.prepareHits != 1 || f.applyHits != 1 || f.tosHits != 1 || f.commitHits != 1 {
		t.Fatalf("命中缓存不应再次请求上游: prepare=%d apply=%d tos=%d commit=%d", f.prepareHits, f.applyHits, f.tosHits, f.commitHits)
	}

	// 验证 TOS POST 405 回退 PUT + success==0
	f.fallbackPUT = true
	jpegBytes := makeTestJPEG(t, 16, 16)
	jpegURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegBytes)
	imgs3, err := svc.uploadImages(context.Background(), a, []ImageInput{{URL: jpegURI}})
	if err != nil || len(imgs3) != 1 {
		t.Fatalf("TOS PUT 回退应成功: %+v err=%v", imgs3, err)
	}
	if f.tosHits != 2 {
		t.Fatalf("TOS 应累计命中 2 次，实际 %d", f.tosHits)
	}

	// 验证 prepare_upload 401 映射为 KindAuth
	f.prepare401 = true
	gifBytes := makeTestGIF(t, 8, 8)
	gifURI := "data:image/gif;base64," + base64.StdEncoding.EncodeToString(gifBytes)
	_, err = svc.uploadImages(context.Background(), a, []ImageInput{{URL: gifURI}})
	var derr *Error
	if !errors.As(err, &derr) || derr.Kind != KindAuth {
		t.Fatalf("prepare_upload 401 应映射为 KindAuth, got %#v", err)
	}
}

func TestBuildChatBodyVisionAndOpenChatEndToEnd(t *testing.T) {
	// 1. 声明 supports_vision / SupportsVision = true
	for _, e := range ModelEntries(DefaultConfig()) {
		if e["supports_vision"] != true {
			t.Fatalf("模型 %v 应声明 supports_vision=true", e["id"])
		}
	}
	svc := newTestService(t)
	cands := svc.Candidates(time.Now())
	if len(cands) == 0 || !cands[0].SupportsVision {
		t.Fatalf("Candidates().SupportsVision 应为 true: %+v", cands)
	}

	// 2. BuildChatBody：纯图片消息 + 历史图片保留 [图片] 占位 + 本轮文本不插 [图片]
	cfg := DefaultConfig()
	pureImgPayload := map[string]any{
		"model": "doubao-2.1-pro",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "tos-cn-i-hist/old.png"}},
				},
			},
			map[string]any{"role": "assistant", "content": "收到"},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_image", "image_url": "tos-cn-i-cur/new.png"},
				},
			},
		},
	}
	prep := Prepare(pureImgPayload, cfg)
	raw, _, err := BuildChatBody(pureImgPayload, prep.Model, buildBodyOptions{
		Config:  cfg,
		Flatten: true,
		Effort:  prep.Effort,
		Images: []UploadedImage{{
			Name: "new.png", URI: "tos-cn-i-cur/new.png", Width: 100, Height: 80, Format: "png",
		}},
	})
	if err != nil {
		t.Fatalf("纯图片 BuildChatBody 不应失败: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	msgs := parsed["messages"].([]any)
	cblocks := msgs[0].(map[string]any)["content_block"].([]any)
	if len(cblocks) != 2 {
		t.Fatalf("content_block 应包含 10052 与 10000 两个块，实际 %d", len(cblocks))
	}
	b0 := cblocks[0].(map[string]any)
	if int(b0["block_type"].(float64)) != 10052 {
		t.Fatalf("第一个块应为 block_type=10052, got %v", b0["block_type"])
	}
	att := b0["content"].(map[string]any)["attachment_block"].(map[string]any)["attachments"].([]any)[0].(map[string]any)
	imgMeta := att["image"].(map[string]any)
	imgOri := imgMeta["image_ori"].(map[string]any)
	if imgMeta["uri"] != "tos-cn-i-cur/new.png" || imgMeta["name"] != "new.png" ||
		int(imgOri["width"].(float64)) != 100 || int(imgOri["height"].(float64)) != 80 || imgOri["format"] != "png" {
		t.Fatalf("10052 image 元数据异常: %+v", att)
	}
	if int(att["type"].(float64)) != 1 || int(att["progress"].(float64)) != 100 || int(att["upload_status"].(float64)) != 1 || int(att["review_state"].(float64)) != 1 {
		t.Fatalf("10052 attachment 状态字段异常: %+v", att)
	}
	b1 := cblocks[1].(map[string]any)
	if int(b1["block_type"].(float64)) != 10000 {
		t.Fatalf("第二个块应为 block_type=10000, got %v", b1["block_type"])
	}
	textStr := b1["content"].(map[string]any)["text_block"].(map[string]any)["text"].(string)
	if !strings.Contains(textStr, "用户：[图片]") {
		t.Fatalf("历史消息图片应保留 [图片] 占位: %s", textStr)
	}

	// 3. 端到端 OpenChat + prompt_tokens 验证 + 有文字时不插 [图片]
	f := newFakeImageUploadServer(t)
	svc2 := newTestService(t)
	bigPNG := makeTestPNG(t, 64, 64)
	bigDataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(bigPNG)
	chatPayload := map[string]any{
		"model":          "doubao-2.1-pro",
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "描述图片"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": bigDataURI}},
				},
			},
		},
	}
	res, err := svc2.OpenChat(context.Background(), ChatRequest{
		Payload:  chatPayload,
		Prepared: Prepare(chatPayload, svc2.Config()),
	})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	chunks := collectStream(t, res.Stream)
	_ = res.Stream.Close()

	if !strings.Contains(f.lastChatBody, `"block_type":10052`) || !strings.Contains(f.lastChatBody, `"tos-cn-i-mock/img1.png"`) {
		t.Fatalf("上游 /chat/completion 请求未携带 10052 附件块: %s", f.lastChatBody)
	}
	if strings.Contains(f.lastChatBody, "[图片]") {
		t.Fatalf("本轮包含文本时不应额外插入 [图片] 占位: %s", f.lastChatBody)
	}

	var promptTokens int
	for _, c := range chunks {
		if u, ok := c["usage"].(map[string]any); ok {
			promptTokens = int(u["prompt_tokens"].(float64))
		}
	}
	// "描述图片" 4 runes -> 3 tokens + 768 = 771，绝不应把 base64 原文算进去
	if promptTokens < 768 || promptTokens > 800 {
		t.Fatalf("prompt_tokens 估算异常（应约为 771，不含 base64 长度），实际 %d", promptTokens)
	}

	// 4. 上传失败时禁止静默丢弃图片继续对话
	f.commitFail = true
	jpegURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(makeTestJPEG(t, 10, 10))
	failPayload := map[string]any{
		"model": "doubao-2.1-pro",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "看看"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": jpegURI}},
				},
			},
		},
	}
	prevChatHits := f.chatHits
	_, err = svc2.OpenChat(context.Background(), ChatRequest{
		Payload:  failPayload,
		Prepared: Prepare(failPayload, svc2.Config()),
	})
	if err == nil {
		t.Fatal("图片上传失败时 OpenChat 必须返回错误，禁止静默发纯文本")
	}
	if f.chatHits != prevChatHits {
		t.Fatalf("上传失败不应继续打 /chat/completion（hits %d -> %d）", prevChatHits, f.chatHits)
	}
}

func TestUploadConcurrencyLimitAndMaxImages(t *testing.T) {
	var mu sync.Mutex
	inFlight := 0
	maxSeen := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/alice/resource/prepare_upload":
			_, _ = io.WriteString(w, `{"code":0,"data":{"service_id":"svc","upload_host":"imagex.bytedanceapi.com","upload_auth_token":{"access_key":"AK","secret_key":"SK","session_token":"STS"}}}`)
		case "/top/v1":
			switch r.URL.Query().Get("Action") {
			case "ApplyImageUpload":
				tosHost := strings.TrimPrefix(srv.URL, "http://")
				resp := map[string]any{
					"Result": map[string]any{
						"UploadAddress": map[string]any{
							"SessionKey":  "sk",
							"UploadHosts": []string{tosHost},
							"StoreInfos":  []map[string]any{{"StoreUri": "tos-cn-i-c/ok.png", "Auth": "a"}},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
			case "CommitImageUpload":
				_, _ = io.WriteString(w, `{"Result":{"Results":[{"Uri":"tos-cn-i-c/ok.png","ImageWidth":10,"ImageHeight":10,"ImageFormat":"png"}]}}`)
			}
		case "/upload/v1/tos-cn-i-c/ok.png":
			mu.Lock()
			inFlight++
			if inFlight > maxSeen {
				maxSeen = inFlight
			}
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			inFlight--
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":2000}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_ORIGIN", srv.URL)

	svc := newTestService(t)
	a := svc.Get(res0UID(svc))

	// 超过 6 张返回 400 bad request
	tooMany := make([]ImageInput, maxImagesPerTurn+1)
	for i := range tooMany {
		tooMany[i] = ImageInput{URL: fmt.Sprintf("tos-cn-i-x/%d.png", i)}
	}
	_, err := svc.uploadImages(context.Background(), a, tooMany)
	var derr *Error
	if !errors.As(err, &derr) || derr.Kind != KindBadRequest || derr.Status != 400 {
		t.Fatalf("超 6 张应返回 400, got %#v", err)
	}

	// 5 张不同图片并发上传，并发度 <= 3
	inputs := make([]ImageInput, 5)
	for i := 0; i < 5; i++ {
		pngBytes := makeTestPNG(t, 10+i, 10)
		inputs[i] = ImageInput{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)}
	}
	got, err := svc.uploadImages(context.Background(), a, inputs)
	if err != nil {
		t.Fatalf("并发上传失败: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("返回数量 = %d, 期望 5", len(got))
	}
	if maxSeen > maxUploadConcurrent {
		t.Fatalf("并发上传数 %d 超过上限 %d", maxSeen, maxUploadConcurrent)
	}

	// 缓存容量上限 256 与 TTL 淘汰
	base := time.Now()
	for i := 0; i < imageCacheMaxSize+10; i++ {
		svc.putCachedImage(fmt.Sprintf("k-%d", i), UploadedImage{URI: fmt.Sprintf("tos-cn-i-%d", i)}, base.Add(time.Duration(i)*time.Second))
	}
	svc.imgCacheMu.Lock()
	cacheLen := len(svc.imgCache)
	svc.imgCacheMu.Unlock()
	if cacheLen > imageCacheMaxSize {
		t.Fatalf("缓存长度 %d 超过上限 %d", cacheLen, imageCacheMaxSize)
	}
	if _, hit := svc.getCachedImage(fmt.Sprintf("k-%d", imageCacheMaxSize+9), base.Add(imageCacheTTL+20*time.Minute)); hit {
		t.Fatal("过期缓存条目不应命中")
	}
}
