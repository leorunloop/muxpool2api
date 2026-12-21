// Package media 是 WorkBuddy 生图 / 生视频的 Go 原生实现：协议层（认目录、
// 拼请求、解响应、判错误）、出站层（netx 按账号隔离的 Transport）与任务表
// （异步轮询、产物下载、签名令牌、持久化）。
//
// 本包按当前规范 对齐：
//   - 目录条目、请求体、信封与错误分类逐条照搬，保证同一个上游两侧行为一致；
//   - tasks.json 的字段名、状态取值与五种内部状态（queued/running/completed/
//     failed/rejected/lost，外加 cancelled）与 Python 双向兼容；
//   - MUXPOOL2API_MEDIA_DIR 环境变量、签名令牌格式（exp.hex(hmac)[:32]）一致。
package media

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------- 标签

// 目录里标记能力的 tag。
const (
	TagTextToImage  = "text-to-image"
	TagImageToImage = "image-to-image"
	TagTextToVideo  = "text-to-video"
	TagImageToVideo = "image-to-video"
)

// MediaTags 是本模块认作媒体模型的全部标签。
var MediaTags = []string{TagTextToImage, TagImageToImage, TagTextToVideo, TagImageToVideo}

// ---------------------------------------------------------------- 上限与默认值

const (
	// ImageMaxPixels 是生图总像素上限。
	ImageMaxPixels = 4 * 1024 * 1024
	// MaxInputImageBytes 是输入图（解码后）体积上限。
	MaxInputImageBytes = 8 * 1024 * 1024
	// DefaultImageSize 是 OpenAI Images 的默认尺寸。
	DefaultImageSize = "1024x1024"
	// DefaultVideoSeconds 是视频默认时长（秒）。
	DefaultVideoSeconds = 5
	// DefaultVideoAspectRatio 是视频默认比例（仅文生视频）。
	DefaultVideoAspectRatio = "16:9"
	// PromptLimitDefault 是 prompt 长度上限的兜底值。
	PromptLimitDefault = 2500
	// CostImageEstimate 是生图成本预估（积分，只用于预算闸）。
	CostImageEstimate = 6.0
	// CostVideoPerSecondCeiling 是视频每秒成本上界（积分）。
	CostVideoPerSecondCeiling = 26.0
	// SignTTLSeconds 是下载令牌默认有效期（秒）。
	SignTTLSeconds = 3600
)

// VideoAspectRatios 是模型未声明 aspectRatios 时的兜底集合。
var VideoAspectRatios = []string{"16:9", "9:16", "1:1"}

// ResolutionLadder 是目录分辨率档位 → 短边像素。
var ResolutionLadder = map[string]int{
	"480P": 480, "720P": 720, "768P": 768, "1080P": 1080,
	"2K": 1440, "1440P": 1440, "4K": 2160,
}

// ---------------------------------------------------------------- 错误

// Error 是媒体链路的错误，带稳定 code。
type Error struct {
	Code    string
	Message string
	Status  int
	Detail  string
}

// Error 实现 error 接口。
func (e *Error) Error() string { return e.Message }

func newError(code, message string) *Error { return &Error{Code: code, Message: message} }

// 错误 code 常量。
const (
	CodeInvalidArgs  = "INVALID_ARGS"
	CodeNoMediaModel = "NO_MEDIA_MODEL"
	CodeNoRoute      = "NO_ROUTE"
	CodeAuth         = "AUTH"
	CodeNoCredit     = "NO_CREDIT"
	CodeRateLimit    = "RATE_LIMIT"
	CodeRejected     = "REJECTED"
	CodeUpstream     = "UPSTREAM"
	CodeEmptyResult  = "EMPTY_RESULT"
	CodeQueueFull    = "QUEUE_FULL"
)

// ---------------------------------------------------------------- 小工具

func asString(v any) string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	return ""
}

func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func asIntVal(v any) (int, bool) {
	f, ok := asNumber(v)
	if !ok {
		return 0, false
	}
	return int(f), true
}

func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func stringList(v any) []string {
	items, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			out := make([]string, 0, len(ss))
			for _, s := range ss {
				if strings.TrimSpace(s) != "" {
					out = append(out, s)
				}
			}
			return out
		}
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s := asString(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func mapValue(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

// ---------------------------------------------------------------- 目录

// ModelsFromPayload 从 /v3/config 响应里取出 models 数组（不投影、不筛选）。
func ModelsFromPayload(payload any) []any {
	root, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	if data, ok := root["data"].(map[string]any); ok {
		if models, ok := data["models"].([]any); ok {
			return models
		}
	}
	if models, ok := root["models"].([]any); ok {
		return models
	}
	return nil
}

// Model 是投影后的媒体模型条目。
type Model struct {
	ID              string
	Name            string
	Tags            []string
	VideoGeneration map[string]any
}

// HasTag 报告模型是否带某个 tag。
func (m Model) HasTag(tag string) bool {
	for _, t := range m.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// PublicMap 返回 /v1/media/models 的模型条目形状。
func (m Model) PublicMap() map[string]any {
	out := map[string]any{"id": m.ID, "name": m.Name, "tags": m.Tags}
	if m.VideoGeneration != nil {
		out["videoGeneration"] = m.VideoGeneration
	}
	return out
}

// ReadVideoGeneration 把目录条目上的 videoGeneration 读成已知字段；缺省不写键。
func ReadVideoGeneration(raw any) map[string]any {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	config := map[string]any{}
	if rs := stringList(m["resolutions"]); len(rs) > 0 {
		config["resolutions"] = rs
	}
	for _, key := range []string{"defaultResolution", "defaultAspectRatio", "audioMode"} {
		if s := asString(m[key]); s != "" {
			config[key] = s
		}
	}
	for _, key := range []string{"defaultSeconds", "minSeconds", "maxSeconds", "maxPromptLength",
		"maxReferenceImages", "maxReferenceVideos", "maxReferenceAudios", "maxReferenceMaterials"} {
		if n, ok := asIntVal(m[key]); ok {
			config[key] = n
		}
	}
	for _, key := range []string{"allowMixedReferenceMaterials", "framesExclusiveWithReferenceMaterials",
		"supportsFirstFrame", "supportsFirstLastFrame", "lastFrameRequiresFirstFrame",
		"referenceAudioRequiresVisualMaterial"} {
		if b, ok := asBool(m[key]); ok {
			config[key] = b
		}
	}
	if rs := stringList(m["aspectRatios"]); len(rs) > 0 {
		config["aspectRatios"] = rs
	}
	if b, ok := asBool(m["defaultEnableAudio"]); ok {
		config["defaultEnableAudio"] = b
	}
	if len(config) == 0 {
		return nil
	}
	return config
}

// MediaModels 从 /v3/config 响应里挑出媒体模型（按 tag 过滤、按 id 去重）。
func MediaModels(payload any, tags ...string) []Model {
	wanted := MediaTags
	if len(tags) > 0 {
		wanted = tags
	}
	entries := ModelsFromPayload(payload)
	out := make([]Model, 0, len(entries))
	seen := map[string]bool{}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id := asString(entry["id"])
		if id == "" || seen[id] {
			continue
		}
		entryTags := stringList(entry["tags"])
		if len(entryTags) == 0 {
			continue
		}
		matched := false
		for _, t := range entryTags {
			for _, w := range wanted {
				if t == w {
					matched = true
				}
			}
		}
		if !matched {
			continue
		}
		seen[id] = true
		name := asString(entry["name"])
		if name == "" {
			name = id
		}
		m := Model{ID: id, Name: name, Tags: entryTags}
		if gen := ReadVideoGeneration(entry["videoGeneration"]); gen != nil {
			m.VideoGeneration = gen
		}
		out = append(out, m)
	}
	return out
}

func tagLabel(tag string) string {
	switch tag {
	case TagTextToImage:
		return "文生图"
	case TagImageToImage:
		return "图生图"
	case TagTextToVideo:
		return "文生视频"
	case TagImageToVideo:
		return "图生视频"
	}
	return tag
}

// PickModel 按能力标签选一个模型：点名的必须在组里，否则取组内第一个。
func PickModel(models []Model, requested any, tag string) (*Model, *Error) {
	var group []*Model
	for i := range models {
		if models[i].HasTag(tag) {
			group = append(group, &models[i])
		}
	}
	req := asString(requested)
	if req != "" {
		for _, m := range group {
			if m.ID == req {
				return m, nil
			}
		}
		known := make([]string, 0, len(group))
		for _, m := range group {
			known = append(known, m.ID)
		}
		joined := strings.Join(known, "、")
		if joined == "" {
			joined = "（空）"
		}
		return nil, newError(CodeNoMediaModel,
			fmt.Sprintf("目录里没有%s模型「%s」。可用：%s", tagLabel(tag), req, joined))
	}
	if len(group) == 0 {
		return nil, newError(CodeNoMediaModel,
			fmt.Sprintf("该区账号的产品配置里没有任何带 %s 标签的模型（%s）。", tag, tagLabel(tag)))
	}
	return group[0], nil
}

// ---------------------------------------------------------------- 生图参数

var sizePattern = regexp.MustCompile(`^(\d{2,5})\s*[xX×*]\s*(\d{2,5})$`)

// ParseSize 把尺寸字符串解析成宽高。
func ParseSize(size any) (int, int, *Error) {
	text := asString(size)
	if text == "" || strings.EqualFold(strings.TrimSpace(text), "auto") {
		text = DefaultImageSize
	}
	m := sizePattern.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return 0, 0, newError(CodeInvalidArgs,
			fmt.Sprintf("size 要写成「宽x高」，如 1024x1024、1536x1024、1024x1536（给定 %v）", size))
	}
	w, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	if w < 16 || h < 16 {
		return 0, 0, newError(CodeInvalidArgs, fmt.Sprintf("size 的宽高都得大于 16 像素（给定 %s）", text))
	}
	return w, h, nil
}

// CheckSize 校验并规范化尺寸，返回 "宽x高"。
func CheckSize(size any) (string, *Error) {
	w, h, err := ParseSize(size)
	if err != nil {
		return "", err
	}
	pixels := w * h
	if pixels > ImageMaxPixels {
		return "", newError(CodeInvalidArgs, fmt.Sprintf(
			"size %dx%d = %.2f MP 超过上限 %.2f MP。上限是按总像素算的。",
			w, h, float64(pixels)/1e6, float64(ImageMaxPixels)/1e6))
	}
	return fmt.Sprintf("%dx%d", w, h), nil
}

// BuildImageBody 拼文生图请求体（照官方 CLI 的前缀分支）。
func BuildImageBody(modelID, prompt string, size any, count int) (map[string]any, *Error) {
	prompt = asString(prompt)
	if prompt == "" {
		return nil, newError(CodeInvalidArgs, "prompt 必填，且必须是非空字符串")
	}
	modelID = asString(modelID)
	if modelID == "" {
		return nil, newError(CodeInvalidArgs, "model 必填")
	}
	if count != 1 {
		return nil, newError(CodeInvalidArgs,
			"本网关一次生成一张图（n 只能为 1）。要更多请多次调用——每张都真实扣积分，不做不可控的批量支出。")
	}
	normSize, err := CheckSize(size)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"model": modelID, "prompt": prompt, "size": normSize}
	if strings.HasPrefix(modelID, "hunyuan-") {
		body["n"] = 1
		return body, nil
	}
	if strings.HasPrefix(modelID, "gemini-") {
		return body, nil
	}
	body["response_format"] = "b64_json"
	return body, nil
}

// BuildEditBody 拼改图请求体：生图那套 + image（data URL 数组）。
func BuildEditBody(modelID, prompt string, size any, images []string) (map[string]any, *Error) {
	dataURLs := make([]string, 0, len(images))
	for _, s := range images {
		if strings.TrimSpace(s) != "" {
			dataURLs = append(dataURLs, s)
		}
	}
	if len(dataURLs) == 0 {
		return nil, newError(CodeInvalidArgs,
			"改图要带 image（data URL）。没有输入图的改图请求是调用方的拼接错误，不是可以重试的上游问题。")
	}
	for _, one := range dataURLs {
		if !strings.HasPrefix(one, "data:image/") {
			return nil, newError(CodeInvalidArgs, "改图的 image 必须已经归一成 data:image/*;base64,... 形式")
		}
	}
	body, err := BuildImageBody(modelID, prompt, size, 1)
	if err != nil {
		return nil, err
	}
	arr := make([]any, len(dataURLs))
	for i, s := range dataURLs {
		arr[i] = s
	}
	body["image"] = arr
	return body, nil
}

// ---------------------------------------------------------------- 视频参数

func coerceSeconds(v any) (int, bool) {
	if _, isBool := v.(bool); isBool {
		return 0, false
	}
	if s, ok := v.(string); ok {
		text := strings.TrimSpace(s)
		if text == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil || f != float64(int(f)) {
			return 0, false
		}
		return int(f), true
	}
	f, ok := asNumber(v)
	if !ok || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// SizeToResolution 把 OpenAI 的 size 映射到目录的档位名（按短边）。
func SizeToResolution(size string, resolutions []string, def string) (string, string) {
	w, h, err := ParseSize(size)
	if err != nil {
		return def, ""
	}
	short := w
	if h < short {
		short = h
	}
	bestName := ""
	bestPixels := 0
	for _, name := range resolutions {
		pixels, ok := ResolutionLadder[strings.ToUpper(name)]
		if !ok || pixels > short {
			continue
		}
		if pixels >= bestPixels {
			bestPixels = pixels
			bestName = name
		}
	}
	if bestName == "" {
		return def, fmt.Sprintf("size %dx%d 低于该模型的最低分辨率档（%s）；改用 %s",
			w, h, strings.Join(resolutions, "、"), def)
	}
	return bestName, ""
}

func aspectRatioFromSize(size string) (string, *Error) {
	w, h, err := ParseSize(size)
	if err != nil {
		return "", err
	}
	if w > h {
		return "16:9", nil
	}
	if w < h {
		return "9:16", nil
	}
	return "1:1", nil
}

// VideoParams 是一次生视频请求校验并回落后的参数。
type VideoParams struct {
	Seconds      int
	Resolution   string
	AspectRatio  string
	EnableAudio  bool
	ImageToVideo bool
	Warnings     []string
	Generation   map[string]any
	References   map[string][]string
}

// ReferenceKinds 是参考素材的类别定义。
var ReferenceKinds = []struct {
	Key    string
	CapKey string
	URLKey string
	Label  string
}{
	{"reference_images", "maxReferenceImages", "image_url", "参考图"},
	{"reference_videos", "maxReferenceVideos", "video_url", "参考视频"},
	{"reference_audios", "maxReferenceAudios", "audio_url", "参考音频"},
}

// ReferenceList 把请求里的参考素材读成 URL 列表（容忍三种写法）。
func ReferenceList(request map[string]any, key string) ([]string, *Error) {
	raw, present := request[key]
	if (!present || raw == nil) && key == "reference_images" {
		raw = request["images"]
	}
	if raw == nil {
		return nil, nil
	}
	if s, ok := raw.(string); ok {
		raw = []any{s}
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, newError(CodeInvalidArgs, fmt.Sprintf("%s 要是数组（给定 %T）", key, raw))
	}
	urlKey := ""
	for _, kind := range ReferenceKinds {
		if kind.Key == key {
			urlKey = kind.URLKey
		}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case string:
			if s := asString(v); s != "" {
				out = append(out, s)
			}
		case map[string]any:
			text := asString(v[urlKey])
			if text == "" {
				text = asString(v["url"])
			}
			if text != "" {
				out = append(out, text)
			}
		}
	}
	return out, nil
}

// ReadReferenceMaterials 校验并整理参考素材，返回 {上游字段名: [url,…]}。
func ReadReferenceMaterials(request map[string]any, generation map[string]any) (map[string][]string, *Error) {
	if generation == nil {
		generation = map[string]any{}
	}
	if request == nil {
		request = map[string]any{}
	}
	found := map[string][]string{}
	for _, kind := range ReferenceKinds {
		items, err := ReferenceList(request, kind.Key)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			continue
		}
		if capVal, ok := asIntVal(generation[kind.CapKey]); ok {
			if len(items) > capVal {
				if capVal == 0 {
					return nil, newError(CodeInvalidArgs,
						fmt.Sprintf("该模型不支持%s（%s = 0）；去掉 %s 再提交", kind.Label, kind.CapKey, kind.Key))
				}
				return nil, newError(CodeInvalidArgs,
					fmt.Sprintf("%s最多 %d 个（给定 %d 个）", kind.Label, capVal, len(items)))
			}
		}
		found[kind.Key] = items
	}
	if len(found) > 0 {
		total := 0
		for _, items := range found {
			total += len(items)
		}
		if capVal, ok := asIntVal(generation["maxReferenceMaterials"]); ok && total > capVal {
			return nil, newError(CodeInvalidArgs,
				fmt.Sprintf("参考素材合计最多 %d 个（给定 %d 个）", capVal, total))
		}
		hasFrame := asString(request["image"]) != "" || asString(request["input_reference"]) != "" ||
			asString(request["last_image"]) != ""
		if excl, _ := asBool(generation["framesExclusiveWithReferenceMaterials"]); hasFrame && excl {
			return nil, newError(CodeInvalidArgs,
				"该模型的首/尾帧与参考素材互斥：要么给首帧（image / input_reference），要么给参考图（reference_images），不要同时给")
		}
		if mixed, _ := asBool(generation["allowMixedReferenceMaterials"]); !mixed && len(found) > 1 {
			return nil, newError(CodeInvalidArgs,
				fmt.Sprintf("该模型不允许混用多类参考素材（同时给了 %d 类）", len(found)))
		}
	}
	return found, nil
}

// ResolveVideoParams 校验并回落一次生视频请求的参数。
func ResolveVideoParams(request map[string]any, generation map[string]any) (*VideoParams, *Error) {
	if generation == nil {
		generation = map[string]any{}
	}
	if request == nil {
		request = map[string]any{}
	}
	prompt := ""
	if s, ok := request["prompt"].(string); ok {
		prompt = s
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, newError(CodeInvalidArgs, "prompt 必填，且必须是非空字符串")
	}
	limit := PromptLimitDefault
	if n, ok := asIntVal(generation["maxPromptLength"]); ok && n != 0 {
		limit = n
	}
	if utf8.RuneCountInString(prompt) > limit {
		return nil, newError(CodeInvalidArgs, fmt.Sprintf("prompt 不能超过 %d 字符（该模型的 maxPromptLength）", limit))
	}
	if negative, ok := request["negative_prompt"].(string); ok && utf8.RuneCountInString(negative) > limit {
		return nil, newError(CodeInvalidArgs, fmt.Sprintf("negative_prompt 不能超过 %d 字符（该模型的 maxPromptLength）", limit))
	}

	warnings := []string{}
	hasImage := asString(request["image"]) != "" || asString(request["input_reference"]) != ""
	references, err := ReadReferenceMaterials(request, generation)
	if err != nil {
		return nil, err
	}
	if len(references["reference_images"]) > 0 {
		hasImage = true
	}
	imageToVideo := hasImage

	rawSeconds, secondsPresent := request["seconds"]
	seconds := 0
	haveSeconds := false
	if secondsPresent && rawSeconds != nil {
		v, ok := coerceSeconds(rawSeconds)
		if !ok {
			return nil, newError(CodeInvalidArgs,
				fmt.Sprintf("seconds 要写成秒数（如 5 或 \"5\"），给定 %v", rawSeconds))
		}
		seconds = v
		haveSeconds = true
	}
	if !haveSeconds {
		if n, ok := asIntVal(generation["defaultSeconds"]); ok && n != 0 {
			seconds = n
		} else {
			seconds = DefaultVideoSeconds
		}
	}
	low, lowOK := asIntVal(generation["minSeconds"])
	high, highOK := asIntVal(generation["maxSeconds"])
	if lowOK && highOK && (seconds < low || seconds > high) {
		return nil, newError(CodeInvalidArgs, fmt.Sprintf("时长必须在 %d 到 %d 秒之间（给定 %d）", low, high, seconds))
	}

	resolutions := stringList(generation["resolutions"])
	defaultResolution := asString(generation["defaultResolution"])
	askedResolution := asString(request["resolution"])
	askedSize := asString(request["size"])
	resolution := defaultResolution
	if askedResolution != "" {
		if len(resolutions) > 0 {
			hit := ""
			for _, r := range resolutions {
				if r == askedResolution {
					hit = r
					break
				}
			}
			if hit == "" {
				for _, r := range resolutions {
					if strings.EqualFold(r, askedResolution) {
						hit = r
						break
					}
				}
			}
			if hit == "" {
				warnings = append(warnings, fmt.Sprintf("resolution %s 不被该模型支持（可选 %s）；改用 %s",
					askedResolution, strings.Join(resolutions, "、"), defaultResolution))
				resolution = defaultResolution
			} else {
				resolution = hit
			}
		} else {
			resolution = askedResolution
		}
	} else if askedSize != "" {
		res, warning := SizeToResolution(askedSize, resolutions, defaultResolution)
		resolution = res
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}

	aspectRatio := ""
	if !imageToVideo {
		allowed := stringList(generation["aspectRatios"])
		if len(allowed) == 0 {
			allowed = append([]string(nil), VideoAspectRatios...)
		}
		asked := asString(request["aspect_ratio"])
		if asked == "" {
			if askedSize != "" {
				a, aerr := aspectRatioFromSize(askedSize)
				if aerr != nil {
					return nil, aerr
				}
				asked = a
			} else {
				asked = asString(generation["defaultAspectRatio"])
				if asked == "" {
					asked = DefaultVideoAspectRatio
				}
			}
		}
		hit := ""
		for _, a := range allowed {
			if a == asked {
				hit = a
				break
			}
		}
		if hit == "" {
			for _, a := range allowed {
				if strings.EqualFold(a, asked) {
					hit = a
					break
				}
			}
		}
		if hit == "" {
			fallback := asString(generation["defaultAspectRatio"])
			if fallback == "" {
				fallback = DefaultVideoAspectRatio
			}
			warnings = append(warnings, fmt.Sprintf("aspect_ratio %s 不在该模型的可选集合（%s）；改用 %s",
				asked, strings.Join(allowed, "、"), fallback))
			hit = fallback
		}
		aspectRatio = hit
	}

	enableAudio := true
	if b, ok := asBool(request["enable_audio"]); ok {
		enableAudio = b
	} else if b, ok := asBool(generation["defaultEnableAudio"]); ok {
		enableAudio = b
	}
	if !enableAudio && asString(generation["audioMode"]) == "always-on" {
		warnings = append(warnings, "该模型音频常开（audioMode=always-on），enable_audio=false 可能被忽略")
		enableAudio = true
	}

	return &VideoParams{
		Seconds: seconds, Resolution: resolution, AspectRatio: aspectRatio,
		EnableAudio: enableAudio, ImageToVideo: imageToVideo, Warnings: warnings,
		Generation: generation, References: references,
	}, nil
}

// BuildVideoBody 拼提交视频任务的请求体。
func BuildVideoBody(modelID string, request map[string]any, params *VideoParams) (map[string]any, *Error) {
	modelID = asString(modelID)
	if modelID == "" {
		return nil, newError(CodeInvalidArgs, "model 必填")
	}
	if request == nil {
		request = map[string]any{}
	}
	if params == nil {
		return nil, newError(CodeInvalidArgs, "缺少视频参数")
	}
	prompt, _ := request["prompt"].(string)
	negative, _ := request["negative_prompt"].(string)
	body := map[string]any{
		"prompt":          prompt,
		"model":           modelID,
		"seconds":         params.Seconds,
		"negative_prompt": negative,
		"watermark":       false,
	}
	image := asString(request["image"])
	if image == "" {
		image = asString(request["input_reference"])
	}
	if image != "" {
		body["image_url"] = image
	}
	if last := asString(request["last_image"]); last != "" {
		body["last_image_url"] = last
	}
	refs := params.References
	if refs == nil {
		refs, _ = ReadReferenceMaterials(request, params.Generation)
	}
	inner := map[string]string{
		"reference_images": "image_url",
		"reference_videos": "video_url",
		"reference_audios": "audio_url",
	}
	for key, items := range refs {
		urlKey := inner[key]
		if urlKey == "" {
			continue
		}
		arr := make([]any, 0, len(items))
		for _, url := range items {
			arr = append(arr, map[string]any{urlKey: url})
		}
		body[key] = arr
	}
	extra := map[string]any{"resolution": nil, "enable_audio": params.EnableAudio}
	if params.Resolution != "" {
		extra["resolution"] = params.Resolution
	}
	if !params.ImageToVideo {
		if params.AspectRatio != "" {
			extra["aspect_ratio"] = params.AspectRatio
		} else {
			extra["aspect_ratio"] = nil
		}
	}
	body["extra_parameters"] = extra
	return body, nil
}

// ---------------------------------------------------------------- 响应解析

func envelope(payload any, what string) (map[string]any, *Error) {
	root, ok := payload.(map[string]any)
	if !ok {
		return nil, newError(CodeUpstream, fmt.Sprintf("上游返回的不是 JSON 对象（%s）", what))
	}
	if code, ok := asIntVal(root["code"]); ok && code != 0 {
		message := asString(root["msg"])
		if message == "" {
			message = "unknown error"
		}
		requestID := asString(root["request_id"])
		suffix := ""
		if requestID != "" {
			suffix = fmt.Sprintf("（request_id %s）", requestID)
		}
		return nil, newError(CodeUpstream, fmt.Sprintf("%s失败（code %d）: %s%s", what, code, message, suffix))
	}
	if data, ok := root["data"].(map[string]any); ok {
		return data, nil
	}
	return map[string]any{}, nil
}

// ImageOutcome 是生图/改图的解析结果。
type ImageOutcome struct {
	URL           *string
	B64           *string
	Credit        *float64
	Created       *int64
	RevisedPrompt *string
}

// ParseImageResponse 解析生图/改图响应。
func ParseImageResponse(payload any) (*ImageOutcome, *Error) {
	data, err := envelope(payload, "生图")
	if err != nil {
		return nil, err
	}
	var first map[string]any
	if items, ok := data["data"].([]any); ok && len(items) > 0 {
		first, _ = items[0].(map[string]any)
	}
	if first == nil {
		first = map[string]any{}
	}
	url := asString(first["url"])
	b64 := asString(first["b64_json"])
	if url == "" && b64 == "" {
		return nil, newError(CodeEmptyResult, "上游返回成功，但 data.data 里既没有 url 也没有 b64_json")
	}
	out := &ImageOutcome{}
	if url != "" {
		out.URL = &url
	}
	if b64 != "" {
		out.B64 = &b64
	}
	if usage, ok := data["usage"].(map[string]any); ok {
		if c, ok := asNumber(usage["credit"]); ok {
			out.Credit = &c
		}
	}
	if c, ok := asIntVal(data["created"]); ok {
		v := int64(c)
		out.Created = &v
	}
	if revised := asString(first["revised_prompt"]); revised != "" {
		out.RevisedPrompt = &revised
	}
	return out, nil
}

// ParseVideoSubmission 解析提交响应：只要 data.id。
func ParseVideoSubmission(payload any) (string, *Error) {
	data, err := envelope(payload, "提交生视频任务")
	if err != nil {
		return "", err
	}
	taskID := asString(data["id"])
	if taskID == "" {
		return "", newError(CodeEmptyResult, "上游没返回 task id，无法进入轮询")
	}
	return taskID, nil
}

// VideoOutcome 是轮询响应的解析结果。
type VideoOutcome struct {
	Status    string
	Videos    []string
	Credit    *float64
	Error     string
	ErrorCode string
}

// ParseTaskError 从轮询响应的 data 里读出失败原因（message, code）。
func ParseTaskError(data map[string]any) (string, string) {
	raw := data["error"]
	if m, ok := raw.(map[string]any); ok {
		message := asString(m["message"])
		if message == "" {
			message = asString(m["msg"])
		}
		if message == "" {
			message = asString(m["error_message"])
		}
		if message == "" {
			message = asString(m["detail"])
		}
		code := asString(m["code"])
		if code == "" {
			code = asString(m["error_code"])
		}
		if code == "" {
			code = asString(m["type"])
		}
		if message == "" && code != "" {
			message = fmt.Sprintf("上游错误码 %s（未给说明）", code)
		}
		if message == "" {
			if encoded, err := json.Marshal(m); err == nil {
				message = truncateRunes(string(encoded), 400)
			}
		}
		return message, code
	}
	message := asString(raw)
	if message == "" {
		message = asString(data["error_message"])
	}
	return message, ""
}

// ParseVideoTask 解析轮询响应：{status, videos, credit}。
func ParseVideoTask(payload any) (*VideoOutcome, *Error) {
	data, err := envelope(payload, "轮询生视频任务")
	if err != nil {
		return nil, err
	}
	status := strings.ToLower(asString(data["status"]))
	if status == "" {
		status = "unknown"
	}
	out := &VideoOutcome{Status: status, Videos: []string{}}
	if status == "completed" {
		if items, ok := data["data"].([]any); ok {
			for _, item := range items {
				if m, ok := item.(map[string]any); ok {
					if url := asString(m["url"]); url != "" {
						out.Videos = append(out.Videos, url)
					}
				}
			}
		}
	}
	if usage, ok := data["usage"].(map[string]any); ok {
		if c, ok := asNumber(usage["credit"]); ok {
			out.Credit = &c
		}
	}
	if message, code := ParseTaskError(data); message != "" {
		out.Error = message
		out.ErrorCode = code
	}
	return out, nil
}

// DescribeMediaFailure 把一次非 2xx 响应翻成带 code 的 Error。
func DescribeMediaFailure(status int, text, phase string) *Error {
	detail := strings.TrimSpace(text)
	message := detail
	if strings.HasPrefix(detail, "{") {
		var parsed map[string]any
		if json.Unmarshal([]byte(detail), &parsed) == nil {
			if msg := asString(parsed["msg"]); msg != "" {
				if code, ok := parsed["code"]; ok && code != nil {
					message = fmt.Sprintf("code %v: %s", code, msg)
				} else {
					message = msg
				}
			}
		}
	}
	detail = truncateRunes(detail, 2000)
	message = truncateRunes(message, 400)
	mk := func(code, msg string) *Error {
		return &Error{Code: code, Message: msg, Status: status, Detail: detail}
	}
	switch {
	case status == 401 || status == 403:
		return mk(CodeAuth, fmt.Sprintf("凭据被上游拒绝（HTTP %d）：%s", status, message))
	case status == 402:
		return mk(CodeNoCredit, fmt.Sprintf("积分不足（HTTP 402）：%s", message))
	case status == 429:
		return mk(CodeRateLimit, fmt.Sprintf("触发上游限流（HTTP 429）：%s", message))
	case status == 404:
		return mk(CodeNoRoute, fmt.Sprintf("该区没有这条媒体路由（HTTP 404）：%s", message))
	case phase == "submit" && status >= 400 && status < 500:
		return mk(CodeRejected, fmt.Sprintf("上游拒绝了参数（未扣积分）：%s", message))
	}
	return mk(CodeUpstream, fmt.Sprintf("上游失败（HTTP %d）：%s", status, message))
}

// ---------------------------------------------------------------- 输入图

var dataURLPattern = regexp.MustCompile(`(?s)^data:([^;,]+);base64,(.+)$`)

// ClassifyImageInput 判定输入图形态，返回 (kind, normalized)。
func ClassifyImageInput(value any) (string, string, *Error) {
	text := ""
	if s, ok := value.(string); ok {
		text = strings.TrimSpace(s)
	}
	if text == "" {
		return "", "", newError(CodeInvalidArgs, "image 是空字符串")
	}
	lowered := strings.ToLower(text)
	if strings.HasPrefix(lowered, "data:") {
		m := dataURLPattern.FindStringSubmatch(text)
		if m == nil {
			return "", "", newError(CodeInvalidArgs, "image 看起来是 data URL，但格式不对（需要 data:image/*;base64,...）")
		}
		mime := strings.ToLower(m[1])
		if !strings.HasPrefix(mime, "image/") {
			return "", "", newError(CodeInvalidArgs, fmt.Sprintf("data URL 的媒体类型必须是 image/*，给定 %s", mime))
		}
		if strings.TrimSpace(m[2]) == "" {
			return "", "", newError(CodeInvalidArgs, "data URL 里的 base64 是空的")
		}
		return "data_url", text, nil
	}
	if strings.HasPrefix(lowered, "http://") || strings.HasPrefix(lowered, "https://") {
		return "url", text, nil
	}
	if strings.HasPrefix(lowered, "file://") {
		return "", "", newError(CodeInvalidArgs,
			"本网关不接受 file:// 输入（会把服务器本地文件发给上游）。请把图片读成 data:image/*;base64,... 再传。")
	}
	return "", "", newError(CodeInvalidArgs,
		"image 只接受 data:image/*;base64,... 或公网 http(s) URL。本地路径与 file:// 一律拒绝——那会让网关读取并把服务器上的文件发给上游。")
}

// DecodedBase64Length 返回 data URL 里 base64 段的解码后字节数。
func DecodedBase64Length(text string) int {
	m := dataURLPattern.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	body := strings.TrimSpace(m[2])
	padding := strings.Count(body, "=")
	n := len(body)*3/4 - padding
	if n < 0 {
		return 0
	}
	return n
}

// IsDataURL 报告 text 是否内联 data URL。
func IsDataURL(text string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "data:")
}

// SplitDataURL 把 data URL 拆成 (bytes, 建议文件名)。
func SplitDataURL(text string) ([]byte, string, *Error) {
	if !IsDataURL(text) {
		return nil, "", newError(CodeInvalidArgs, "不是 data URL")
	}
	header, payload, found := strings.Cut(strings.TrimSpace(text), ",")
	if !found {
		return nil, "", newError(CodeInvalidArgs, "data URL 解不出内容")
	}
	mime := ""
	if strings.HasPrefix(strings.ToLower(header), "data:") {
		rest := header[5:]
		if idx := strings.Index(rest, ";"); idx >= 0 {
			rest = rest[:idx]
		}
		mime = strings.ToLower(strings.TrimSpace(rest))
	}
	data, err := decodeBase64Loose(payload)
	if err != nil {
		return nil, "", newError(CodeInvalidArgs, "data URL 解不出内容："+err.Error())
	}
	if len(data) == 0 {
		return nil, "", newError(CodeInvalidArgs, "data URL 解不出内容")
	}
	ext := map[string]string{
		"video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm",
		"audio/mpeg": ".mp3", "audio/mp4": ".m4a", "audio/wav": ".wav",
		"audio/x-wav": ".wav", "audio/aac": ".aac", "image/png": ".png",
		"image/jpeg": ".jpg", "image/webp": ".webp",
	}[mime]
	if ext == "" {
		ext = ".bin"
	}
	return data, "upload" + ext, nil
}

// AssertDataURLSize 是内联素材的体积闸门。
func AssertDataURLSize(text string, limit int, label string) *Error {
	size := DecodedBase64Length(text)
	if size <= 0 {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s的 data URL 解不出内容", label))
	}
	if size > limit {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s %.1f MB，超过 %.0f MB 上限；请压缩后再传，或改用公网 URL",
			label, float64(size)/1048576.0, float64(limit)/1048576.0))
	}
	return nil
}

// AssertInputImageBytes 是体积与空文件闸门。
func AssertInputImageBytes(byteLength int, source string) *Error {
	if byteLength <= 0 {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s是空文件", source))
	}
	if byteLength > MaxInputImageBytes {
		return newError(CodeInvalidArgs, fmt.Sprintf("%s %.1f MB，超过 %.0f MB 上限",
			source, float64(byteLength)/1048576.0, float64(MaxInputImageBytes)/1048576.0))
	}
	return nil
}

// SniffImageMime 按魔数嗅探图片类型。
func SniffImageMime(data []byte, fallback string) string {
	if fallback == "" {
		fallback = "image/png"
	}
	switch {
	case len(data) >= 4 && data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47:
		return "image/png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg"
	case len(data) >= 4 && string(data[:4]) == "GIF8":
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		return "image/bmp"
	}
	return fallback
}

// MimeForURL 按 URL 扩展名猜图片 MIME。
func MimeForURL(rawURL string) string {
	path := rawURL
	if idx := strings.IndexAny(path, "?#"); idx >= 0 {
		path = path[:idx]
	}
	dot := strings.LastIndex(path, ".")
	if dot < 0 {
		return ""
	}
	switch strings.ToLower(path[dot:]) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	}
	return ""
}

// ---------------------------------------------------------------- 状态映射

var statusOutMap = map[string]string{
	"queued":     "queued",
	"waiting":    "queued",
	"submitting": "queued",
	"running":    "in_progress",
	"completed":  "completed",
	"rejected":   "failed",
	"failed":     "failed",
	"lost":       "failed",
	"cancelled":  "failed",
}

// StatusOut 把内部状态映射成 OpenAI Video API 的 status。
func StatusOut(status string) string {
	if v, ok := statusOutMap[strings.ToLower(status)]; ok {
		return v
	}
	return "in_progress"
}

// ErrorCodeFor 返回内部失败态的对外 error.code；不是失败态返回空串。
func ErrorCodeFor(status string) string {
	switch strings.ToLower(status) {
	case "rejected":
		return "invalid_request"
	case "lost":
		return "task_lost"
	case "cancelled":
		return "cancelled"
	case "failed":
		return "upstream_error"
	}
	return ""
}

// PublicTask 把内部任务行变成 OpenAI Video API 形状。
func PublicTask(task *Task, contentURL string) map[string]any {
	if task == nil {
		return map[string]any{}
	}
	out := map[string]any{
		"id":         task.ID,
		"object":     "video",
		"status":     StatusOut(task.Status),
		"model":      task.Model,
		"created_at": task.CreatedAt,
	}
	if task.CompletedAt != nil {
		out["completed_at"] = *task.CompletedAt
	}
	if task.Seconds != nil {
		out["seconds"] = strconv.Itoa(*task.Seconds)
	}
	if task.Resolution != nil {
		out["resolution"] = *task.Resolution
	}
	if task.Credit != nil {
		out["credit"] = *task.Credit
	}
	if code := ErrorCodeFor(task.Status); code != "" {
		out["error"] = map[string]any{"code": code, "message": task.Error}
	}
	if contentURL != "" {
		out["url"] = contentURL
	} else if len(task.Videos) > 0 {
		videos := make([]any, len(task.Videos))
		for i, v := range task.Videos {
			videos[i] = v
		}
		out["videos"] = videos
	}
	return out
}

// SafeToken 把任务 id 清洗成可放进签名消息的短串。
var unsafeTokenPattern = regexp.MustCompile(`[^0-9A-Za-z_-]+`)

// SafeToken 按当前规范_safe_token。
func SafeToken(value string) string {
	out := unsafeTokenPattern.ReplaceAllString(value, "-")
	if len(out) > 48 {
		out = out[:48]
	}
	if out == "" {
		out = "task"
	}
	return out
}

// randomHex 返回 n 字节的十六进制串。
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewTaskID 生成 vid_<16 hex> 形态的任务 id（与 Python secrets.token_hex(8) 一致）。
func NewTaskID() string { return "vid_" + randomHex(8) }

// nowUnix 返回当前 unix 秒。
func nowUnix() int64 { return time.Now().Unix() }
