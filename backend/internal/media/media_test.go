package media

import (
	"strings"
	"testing"
)

func TestCheckSizeAndImageBodies(t *testing.T) {
	if got, err := CheckSize(nil); err != nil || got != "1024x1024" {
		t.Fatalf("默认尺寸应为 1024x1024，得到 %q err=%v", got, err)
	}
	if got, err := CheckSize("1536x1024"); err != nil || got != "1536x1024" {
		t.Fatalf("1536x1024 应通过，得到 %q err=%v", got, err)
	}
	if _, err := CheckSize("2560x2560"); err == nil || err.Code != CodeInvalidArgs {
		t.Fatalf("超过总像素上限应报 INVALID_ARGS，得到 %v", err)
	}
	if _, err := CheckSize("abc"); err == nil || err.Code != CodeInvalidArgs {
		t.Fatalf("非法尺寸应报 INVALID_ARGS，得到 %v", err)
	}
	if _, err := CheckSize("10x10"); err == nil {
		t.Fatalf("小于 16 像素应拒绝")
	}

	hunyuan, err := BuildImageBody("hunyuan-image-alpha", "a cat", "1024x1024", 1)
	if err != nil {
		t.Fatalf("hunyuan 生图体失败: %v", err)
	}
	if hunyuan["n"] != 1 {
		t.Fatalf("hunyuan 应带 n=1: %v", hunyuan)
	}
	if _, has := hunyuan["response_format"]; has {
		t.Fatalf("hunyuan 不应带 response_format: %v", hunyuan)
	}
	gemini, err := BuildImageBody("gemini-image", "a cat", "1024x1024", 1)
	if err != nil {
		t.Fatalf("gemini 生图体失败: %v", err)
	}
	if _, has := gemini["n"]; has {
		t.Fatalf("gemini 不应带 n: %v", gemini)
	}
	other, err := BuildImageBody("kling-image", "a cat", "auto", 1)
	if err != nil || other["response_format"] != "b64_json" {
		t.Fatalf("其它模型应带 response_format=b64_json: %v err=%v", other, err)
	}
	if _, err := BuildImageBody("hunyuan-image-alpha", "a cat", "1024x1024", 2); err == nil {
		t.Fatalf("n=2 应被拒绝")
	}
	if _, err := BuildImageBody("hunyuan-image-alpha", "  ", "1024x1024", 1); err == nil {
		t.Fatalf("空 prompt 应被拒绝")
	}

	dataURL := "data:image/png;base64,iVBORw0KGgo="
	edit, err := BuildEditBody("hunyuan-image-alpha-edit", "改图", "1024x1024", []string{dataURL})
	if err != nil {
		t.Fatalf("改图体失败: %v", err)
	}
	images, ok := edit["image"].([]any)
	if !ok || len(images) != 1 || images[0] != dataURL {
		t.Fatalf("改图体 image 应为 data URL 数组: %v", edit["image"])
	}
	if _, err := BuildEditBody("hunyuan-image-alpha-edit", "改图", "1024x1024", []string{"http://x/y.png"}); err == nil {
		t.Fatalf("非 data URL 的改图输入应被拒绝")
	}
	if _, err := BuildEditBody("hunyuan-image-alpha-edit", "改图", "1024x1024", nil); err == nil {
		t.Fatalf("没有输入图的改图应被拒绝")
	}
}

func TestMediaModelsAndPick(t *testing.T) {
	payload := map[string]any{
		"code": 0,
		"data": map[string]any{"models": []any{
			map[string]any{"id": "chat-only", "tags": []any{"craft"}},
			map[string]any{"id": "hunyuan-image-alpha", "name": "混元生图", "tags": []any{"text-to-image"}},
			map[string]any{"id": "kling-video-v3", "tags": []any{"text-to-video", "image-to-video"},
				"videoGeneration": map[string]any{
					"resolutions": []any{"720P", "1080P"}, "defaultSeconds": float64(5),
					"minSeconds": float64(4), "maxSeconds": float64(15),
					"supportsFirstFrame": true, "unknownField": "drop-me",
				}},
			map[string]any{"id": "hunyuan-image-alpha", "tags": []any{"text-to-image"}},
		}},
	}
	models := MediaModels(payload)
	if len(models) != 2 {
		t.Fatalf("应去重并只保留媒体模型，得到 %d 个: %+v", len(models), models)
	}
	if models[1].ID != "kling-video-v3" || models[1].VideoGeneration == nil {
		t.Fatalf("视频模型应带 videoGeneration: %+v", models[1])
	}
	if _, has := models[1].VideoGeneration["unknownField"]; has {
		t.Fatalf("videoGeneration 应只保留已知字段: %v", models[1].VideoGeneration)
	}
	if models[0].Name != "混元生图" {
		t.Fatalf("name 应保留: %+v", models[0])
	}

	picked, err := PickModel(models, "", TagTextToImage)
	if err != nil || picked.ID != "hunyuan-image-alpha" {
		t.Fatalf("未点名应取组内第一个: %v err=%v", picked, err)
	}
	if _, err := PickModel(models, "kling-video-v3", TagTextToImage); err == nil || err.Code != CodeNoMediaModel {
		t.Fatalf("点名不在组内应报 NO_MEDIA_MODEL: %v", err)
	}
	if _, err := PickModel(models, "", TagImageToImage); err == nil {
		t.Fatalf("空组应报 NO_MEDIA_MODEL")
	}
	if _, err := PickModel(models, "nope", TagTextToVideo); err == nil || !strings.Contains(err.Message, "kling-video-v3") {
		t.Fatalf("错误信息应列出可用模型: %v", err)
	}
}

func TestResolveVideoParamsAndBuildBody(t *testing.T) {
	generation := map[string]any{
		"resolutions":       []any{"720P", "1080P"},
		"defaultResolution": "720P",
		"minSeconds":        float64(4),
		"maxSeconds":        float64(15),
		"defaultSeconds":    float64(5),
		"aspectRatios":      []any{"16:9", "9:16"},
	}
	request := map[string]any{"prompt": "一只猫", "seconds": "6", "size": "1280x720"}
	params, err := ResolveVideoParams(request, generation)
	if err != nil {
		t.Fatalf("解析视频参数失败: %v", err)
	}
	if params.Seconds != 6 || params.Resolution != "720P" || params.AspectRatio != "16:9" {
		t.Fatalf("参数回落不符: %+v", params)
	}
	if !params.EnableAudio || params.ImageToVideo {
		t.Fatalf("默认 enable_audio=true / 文生视频: %+v", params)
	}
	body, err := BuildVideoBody("kling-video-v3", request, params)
	if err != nil {
		t.Fatalf("拼视频体失败: %v", err)
	}
	if body["watermark"] != false {
		t.Fatalf("watermark 必须固定 false: %v", body["watermark"])
	}
	extra, _ := body["extra_parameters"].(map[string]any)
	if extra["resolution"] != "720P" || extra["aspect_ratio"] != "16:9" {
		t.Fatalf("extra_parameters 不符: %v", extra)
	}

	// 秒数越界
	if _, err := ResolveVideoParams(map[string]any{"prompt": "x", "seconds": float64(1)}, generation); err == nil || err.Code != CodeInvalidArgs {
		t.Fatalf("秒数越界应报 INVALID_ARGS: %v", err)
	}
	// 图生视频：不带 aspect_ratio
	imgReq := map[string]any{"prompt": "动起来", "image": "data:image/png;base64,iVBORw0KGgo="}
	imgParams, err := ResolveVideoParams(imgReq, generation)
	if err != nil || !imgParams.ImageToVideo || imgParams.AspectRatio != "" {
		t.Fatalf("图生视频参数不符: %+v err=%v", imgParams, err)
	}
	imgBody, err := BuildVideoBody("kling-video-v3", imgReq, imgParams)
	if err != nil {
		t.Fatalf("图生视频体失败: %v", err)
	}
	imgExtra, _ := imgBody["extra_parameters"].(map[string]any)
	if _, has := imgExtra["aspect_ratio"]; has {
		t.Fatalf("图生视频不应带 aspect_ratio: %v", imgExtra)
	}
	if imgBody["image_url"] != imgReq["image"] {
		t.Fatalf("图生视频应带 image_url: %v", imgBody)
	}

	// 参考素材上限与互斥
	gen2 := map[string]any{"maxReferenceImages": float64(1), "framesExclusiveWithReferenceMaterials": true}
	if _, err := ReadReferenceMaterials(map[string]any{
		"reference_images": []any{"a", "b"},
	}, gen2); err == nil || err.Code != CodeInvalidArgs {
		t.Fatalf("超数量应报 INVALID_ARGS: %v", err)
	}
	if _, err := ReadReferenceMaterials(map[string]any{
		"reference_images": []any{"a"}, "image": "data:image/png;base64,xx",
	}, gen2); err == nil {
		t.Fatalf("首帧与参考素材互斥应报错")
	}
	// reference_images 的三种写法
	refs, err := ReferenceList(map[string]any{
		"reference_images": []any{"u1", map[string]any{"image_url": "u2"}, map[string]any{"url": "u3"}, 3},
	}, "reference_images")
	if err != nil || len(refs) != 3 {
		t.Fatalf("reference_images 解析不符: %v err=%v", refs, err)
	}
}

func TestParseResponsesAndErrors(t *testing.T) {
	img, err := ParseImageResponse(map[string]any{
		"code": float64(0),
		"data": map[string]any{
			"data":    []any{map[string]any{"url": "https://cos/x.png", "revised_prompt": "rev"}},
			"usage":   map[string]any{"credit": float64(5.71)},
			"created": float64(1700000000),
		},
	})
	if err != nil || img.URL == nil || *img.URL != "https://cos/x.png" || img.Credit == nil || *img.Credit != 5.71 {
		t.Fatalf("生图响应解析不符: %+v err=%v", img, err)
	}
	if _, err := ParseImageResponse(map[string]any{"code": float64(40001), "msg": "bad"}); err == nil || err.Code != CodeUpstream {
		t.Fatalf("code!=0 应报 UPSTREAM: %v", err)
	}
	if _, err := ParseImageResponse(map[string]any{"code": float64(0), "data": map[string]any{"data": []any{}}}); err == nil || err.Code != CodeEmptyResult {
		t.Fatalf("没有产物应报 EMPTY_RESULT: %v", err)
	}
	if id, err := ParseVideoSubmission(map[string]any{"data": map[string]any{"id": "up-1"}}); err != nil || id != "up-1" {
		t.Fatalf("提交响应解析失败: %q %v", id, err)
	}
	outcome, err := ParseVideoTask(map[string]any{"data": map[string]any{
		"status": "completed",
		"data":   []any{map[string]any{"url": "https://cos/v.mp4"}},
		"usage":  map[string]any{"credit": float64(57.14)},
	}})
	if err != nil || outcome.Status != "completed" || len(outcome.Videos) != 1 || outcome.Credit == nil || *outcome.Credit != 57.14 {
		t.Fatalf("轮询响应解析不符: %+v err=%v", outcome, err)
	}
	failed, err := ParseVideoTask(map[string]any{"data": map[string]any{
		"status": "failed",
		"error":  map[string]any{"code": "2013", "message": "media url unreachable"},
	}})
	if err != nil || failed.Error != "media url unreachable" || failed.ErrorCode != "2013" {
		t.Fatalf("失败原因应保留 dict 形态: %+v err=%v", failed, err)
	}

	if e := DescribeMediaFailure(400, `{"code":1,"msg":"bad args"}`, "submit"); e.Code != CodeRejected {
		t.Fatalf("submit 阶段 4xx 应为 REJECTED: %+v", e)
	}
	if e := DescribeMediaFailure(400, `{"msg":"bad"}`, "image"); e.Code != CodeUpstream {
		t.Fatalf("生图阶段 400 应为 UPSTREAM: %+v", e)
	}
	if e := DescribeMediaFailure(402, "no credit", "submit"); e.Code != CodeNoCredit {
		t.Fatalf("402 应为 NO_CREDIT: %+v", e)
	}
	if e := DescribeMediaFailure(429, "slow", "poll"); e.Code != CodeRateLimit {
		t.Fatalf("429 应为 RATE_LIMIT: %+v", e)
	}

	if StatusOut("waiting") != "queued" || StatusOut("running") != "in_progress" || StatusOut("cancelled") != "failed" {
		t.Fatalf("状态映射不符")
	}
	if ErrorCodeFor("rejected") != "invalid_request" || ErrorCodeFor("cancelled") != "cancelled" || ErrorCodeFor("completed") != "" {
		t.Fatalf("错误码映射不符")
	}
	secs := 5
	task := &Task{ID: "vid_1", Status: "completed", Model: "kling", CreatedAt: 10, Seconds: &secs, Videos: []string{"/tmp/a.mp4"}}
	pub := PublicTask(task, "/v1/videos/vid_1/content?i=0&t=x")
	if pub["status"] != "completed" || pub["seconds"] != "5" || pub["url"] != "/v1/videos/vid_1/content?i=0&t=x" {
		t.Fatalf("public_task 不符: %v", pub)
	}
}

func TestInputImageClassification(t *testing.T) {
	kind, text, err := ClassifyImageInput("data:image/png;base64,iVBORw0KGgo=")
	if err != nil || kind != "data_url" || text == "" {
		t.Fatalf("data URL 应通过: %v %v", kind, err)
	}
	if n := DecodedBase64Length("data:image/png;base64,iVBORw0KGgo="); n <= 0 {
		t.Fatalf("解码后长度应 > 0，得到 %d", n)
	}
	if kind, _, err := ClassifyImageInput("https://example.com/a.png"); err != nil || kind != "url" {
		t.Fatalf("https 应识别为 url: %v %v", kind, err)
	}
	for _, bad := range []any{"/etc/passwd", "file:///etc/passwd", "data:text/plain;base64,aGk=", "data:image/png;base64,"} {
		if _, _, err := ClassifyImageInput(bad); err == nil || err.Code != CodeInvalidArgs {
			t.Fatalf("%v 应被拒绝: %v", bad, err)
		}
	}
	if err := AssertDataURLSize("data:image/png;base64,iVBORw0KGgo=", 4, "参考图"); err == nil {
		t.Fatalf("超过上限应报错")
	}
	data, name, err := SplitDataURL("data:video/mp4;base64,AAAA")
	if err != nil || len(data) == 0 || name != "upload.mp4" {
		t.Fatalf("SplitDataURL 不符: %v %q %v", len(data), name, err)
	}
}
