package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/media"
)

// mediaMaxPayloadBytes 是媒体请求体上限（不小于通用上限）。改图输入图是 data URL。
const mediaMaxPayloadBytes = 24 * 1024 * 1024

// mediaRotateMax 是一次媒体调用最多换几个账号。
const mediaRotateMax = 3

// isMediaPath 报告路径是否属于媒体路由（供 handlesPath 接线用）。
func isMediaPath(path string) bool {
	switch path {
	case "/v1/images/generations", "/images/generations",
		"/v1/images/edits", "/images/edits",
		"/v1/videos", "/videos",
		"/v1/media/models", "/media/models",
		"/v1/media/tasks":
		return true
	}
	return strings.HasPrefix(path, "/v1/videos/")
}

// ---------------------------------------------------------------- 配置

type mediaConfig struct {
	Enabled            bool
	Realm              string
	Identity           string
	ImageMaxPerMinute  int
	VideoMaxSeconds    int
	DailyCreditsPerKey int
	VideoConcurrency   int
}

func defaultMediaConfig() mediaConfig {
	return mediaConfig{
		Enabled: false, Realm: "cn", Identity: "desktop",
		ImageMaxPerMinute: 6, VideoMaxSeconds: 15, DailyCreditsPerKey: 0, VideoConcurrency: 3,
	}
}

// mediaConfig 读取 settings.media（带默认值与范围回落），按当前规范media_config。
func (d *DataPlane) mediaConfig() mediaConfig {
	cfg := defaultMediaConfig()
	if d.settings != nil {
		if data, err := d.settings.Load(); err == nil {
			if raw, ok := data["media"]; ok {
				var stored map[string]any
				if json.Unmarshal(raw, &stored) == nil {
					if b, ok := stored["enabled"].(bool); ok {
						cfg.Enabled = b
					}
					if s, ok := stored["realm"].(string); ok && (s == "cn" || s == "intl") {
						cfg.Realm = s
					}
					if s, ok := stored["identity"].(string); ok && (s == "desktop" || s == "cli") {
						cfg.Identity = s
					}
					if n, ok := mediaIntInRange(stored["image_max_per_minute"], 1, 60); ok {
						cfg.ImageMaxPerMinute = n
					}
					if n, ok := mediaIntInRange(stored["video_max_seconds"], 1, 60); ok {
						cfg.VideoMaxSeconds = n
					}
					if n, ok := mediaIntInRange(stored["daily_credits_per_key"], 0, 100000); ok {
						cfg.DailyCreditsPerKey = n
					}
					if n, ok := mediaIntInRange(stored["video_concurrency"], 1, 8); ok {
						cfg.VideoConcurrency = n
					}
				}
			}
		}
	}
	if strings.TrimSpace(os.Getenv("MUXPOOL2API_MEDIA_ENABLED")) == "1" {
		cfg.Enabled = true
	}
	return cfg
}

func mediaIntInRange(v any, low, high int) (int, bool) {
	f, ok := v.(float64)
	if !ok {
		return 0, false
	}
	n := int(f)
	if float64(n) != f || n < low || n > high {
		return 0, false
	}
	return n, true
}

// ---------------------------------------------------------------- 状态

// mediaStates 按 DataPlane 隔离媒体状态（任务表、目录缓存、限流桶）。
var mediaStates sync.Map

type mediaState struct {
	d      *DataPlane
	store  *media.Store
	client *media.Client

	catalogMu sync.Mutex
	catalogs  map[string]any

	slots chan struct{}

	rateMu sync.Mutex
	rate   map[string]int // key + "|" + minuteBucket → 次数

	spendMu sync.Mutex
	spend   map[string]mediaSpend
}

type mediaSpend struct {
	day    string
	amount float64
}

func mediaSlotCount() int {
	if raw := strings.TrimSpace(os.Getenv("MUXPOOL2API_MEDIA_SLOTS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 4
}

func newMediaState(d *DataPlane) *mediaState {
	cfg := d.mediaConfig()
	client := media.NewClient(d.registry, cfg.Identity, func() map[string]string { return d.identityVersions() })
	if strings.TrimSpace(d.upstreamOverride) != "" {
		if origin, err := originOfURL(d.upstreamOverride); err == nil {
			client.BaseURL = origin
		}
	}
	accountsDir := ""
	if d.cfg != nil {
		accountsDir = d.cfg.AccountsDir
	}
	st := &mediaState{
		d: d, client: client,
		catalogs: map[string]any{},
		rate:     map[string]int{},
		spend:    map[string]mediaSpend{},
	}
	st.slots = make(chan struct{}, mediaSlotCount())
	opts := media.Options{
		OutDir:      media.DefaultOutDir(accountsDir),
		Workers:     cfg.VideoConcurrency,
		Concurrency: cfg.VideoConcurrency,
		Client:      client,
		ResolveAccount: func(uid string) *core.Account {
			if d.pool == nil {
				return nil
			}
			return d.pool.Get(uid)
		},
		OnFinish: func(t *media.Task) { d.mediaRecordVideoUsage(t) },
		Logger:   d.logger,
		Now: func() time.Time {
			if d.now != nil {
				return d.now()
			}
			return time.Now()
		},
	}
	st.store = media.NewStore(opts)
	st.store.SetSubmitter(d.mediaSubmitPendingVideo)
	return st
}

// closeMediaState 停止该数据面的媒体任务表后台调度（供 DataPlane.Close 调用）。
func (d *DataPlane) closeMediaState() {
	if v, ok := mediaStates.Load(d); ok {
		v.(*mediaState).store.Close()
	}
}

// mediaState 懒建该 DataPlane 的媒体状态。
func (d *DataPlane) mediaState() *mediaState {
	if v, ok := mediaStates.Load(d); ok {
		return v.(*mediaState)
	}
	st := newMediaState(d)
	actual, _ := mediaStates.LoadOrStore(d, st)
	return actual.(*mediaState)
}

// ---------------------------------------------------------------- 鉴权与错误

// mediaPanelOK 报告请求是否带有效面板会话。
func (d *DataPlane) mediaPanelOK(r *http.Request) bool {
	return d.sessions != nil && d.sessions.Valid(panelToken(r))
}

// mediaTaskVisible 报告任务对当前调用者是否可见。
func (d *DataPlane) mediaTaskVisible(r *http.Request, record *apiKeyRecord, task *media.Task) bool {
	if task == nil {
		return false
	}
	if d.mediaPanelOK(r) {
		return true
	}
	if record != nil {
		return task.Key == record.ID
	}
	return task.Key == ""
}

// mediaKeyID 返回密钥的 settings id（面板/全局 Key 为空串）。
func mediaKeyID(record *apiKeyRecord) string {
	if record == nil {
		return ""
	}
	return record.ID
}

func (d *DataPlane) writeMediaError(w http.ResponseWriter, err *media.Error) {
	if err == nil {
		return
	}
	status := http.StatusBadGateway
	errType := "server_error"
	switch err.Code {
	case media.CodeInvalidArgs, media.CodeNoMediaModel, media.CodeRejected:
		status, errType = http.StatusBadRequest, "invalid_request_error"
	case media.CodeNoRoute:
		status, errType = http.StatusNotFound, "invalid_request_error"
	case media.CodeNoCredit:
		status, errType = http.StatusPaymentRequired, "insufficient_quota"
	case media.CodeRateLimit, media.CodeQueueFull:
		status, errType = http.StatusTooManyRequests, "rate_limit_error"
	}
	msg := err.Message
	if msg == "" {
		msg = err.Code
	}
	switch err.Code {
	case media.CodeRejected, media.CodeInvalidArgs, media.CodeNoMediaModel:
		msg += "（本次未扣积分，改完参数可立即重试）"
	}
	if d.logger != nil {
		d.logger.Warn("media error", "status", status, "code", err.Code, "message", msg)
	}
	writeError(w, status, msg, errType)
}

// readMediaBody 读取媒体请求体（上限不小于 24MB）。
func (d *DataPlane) readMediaBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	limit := d.maxPayload()
	if limit < mediaMaxPayloadBytes {
		limit = mediaMaxPayloadBytes
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		d.jsonError(w, http.StatusBadRequest, "invalid JSON body")
		return nil, false
	}
	if int64(len(body)) > limit {
		d.jsonError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("payload too large (%d bytes > %d limit)", len(body), limit))
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		d.jsonError(w, http.StatusBadRequest, "invalid JSON body")
		return nil, false
	}
	return payload, true
}

// ---------------------------------------------------------------- 目录

// mediaCatalog 返回该区的媒体模型清单：内存缓存 → 现拉 /v3/config。
func (d *DataPlane) mediaCatalog(ctx context.Context, realm string) ([]media.Model, *media.Error) {
	st := d.mediaState()
	st.catalogMu.Lock()
	raw, ok := st.catalogs[realm]
	st.catalogMu.Unlock()
	if !ok {
		var acc *core.Account
		if d.pool != nil {
			acc = d.pool.Pick(core.PickOptions{Realm: realm})
		}
		if acc == nil {
			return nil, &media.Error{Code: media.CodeNoRoute, Message: "该区没有可用账号，读不到媒体目录"}
		}
		payload, err := st.client.FetchConfig(ctx, acc)
		if err != nil {
			return nil, err
		}
		raw = payload
		st.catalogMu.Lock()
		st.catalogs[realm] = raw
		st.catalogMu.Unlock()
	}
	models := media.MediaModels(raw)
	if len(models) == 0 {
		return nil, &media.Error{Code: media.CodeNoMediaModel, Message: "该区目录里没有任何媒体模型（该账号可能没有生图权限）"}
	}
	return models, nil
}

// ---------------------------------------------------------------- 账号选择

func (d *DataPlane) mediaPickAccount(record *apiKeyRecord, realm, modelID string, excluded map[string]bool) (*core.Account, *media.Error) {
	if d.pool == nil {
		return nil, &media.Error{Code: media.CodeUpstream, Message: "没有可用账号跑这次媒体请求"}
	}
	if excluded == nil {
		excluded = map[string]bool{}
	}
	if d.gov != nil && d.gov.RestrictionHeld() {
		wait := d.gov.RestrictionHoldRemaining()
		if wait > 0 {
			return nil, &media.Error{Code: media.CodeRateLimit,
				Message: fmt.Sprintf("上游账号级限制生效中（整池暂停），%d 秒后再试", int(wait.Seconds())+1)}
		}
	}
	var allowed map[string]bool
	if record != nil && len(record.Accounts) > 0 {
		allowed = make(map[string]bool, len(record.Accounts))
		for _, uid := range record.Accounts {
			allowed[uid] = true
		}
	}
	for i := 0; i < 4; i++ {
		acc := d.pool.Pick(core.PickOptions{Realm: realm, Model: modelID, Exclude: excluded, Allowed: allowed})
		if acc == nil {
			break
		}
		if d.gov != nil && !d.gov.Allow(acc, modelID) {
			excluded[acc.UID] = true
			continue
		}
		return acc, nil
	}
	return nil, &media.Error{Code: media.CodeUpstream, Message: "没有可用账号跑这次媒体请求"}
}

func (d *DataPlane) mediaNoteFailure(acc *core.Account, err *media.Error, modelID string) {
	if acc == nil || err == nil || d.gov == nil {
		return
	}
	switch err.Code {
	case media.CodeRejected, media.CodeInvalidArgs, media.CodeNoMediaModel:
		return
	}
	class := core.FailureTransient
	switch err.Code {
	case media.CodeRateLimit:
		class = core.FailureRateLimited
	case media.CodeAuth:
		class = core.FailureAuth
	}
	d.gov.OnFailure(acc, modelID, class)
}

func (d *DataPlane) mediaNoteSuccess(acc *core.Account, modelID string) {
	if acc != nil && d.gov != nil {
		d.gov.OnSuccess(acc, modelID)
	}
}

func mediaRetryable(code string) bool {
	switch code {
	case media.CodeAuth, media.CodeRateLimit, media.CodeNoCredit, media.CodeUpstream:
		return true
	}
	return false
}

// ---------------------------------------------------------------- 限流 / 预算

// mediaRateAllow 每 Key 每分钟的生图次数闸（固定分钟桶，与 Python 一致）。
func (st *mediaState) mediaRateAllow(key string, perMinute int, now time.Time) (bool, int) {
	if perMinute <= 0 {
		return true, 0
	}
	bucket := now.Unix() / 60
	slot := fmt.Sprintf("%s|%d", key, bucket)
	st.rateMu.Lock()
	defer st.rateMu.Unlock()
	for existing := range st.rate {
		parts := strings.Split(existing, "|")
		if len(parts) != 2 {
			delete(st.rate, existing)
			continue
		}
		if b, err := strconv.ParseInt(parts[1], 10, 64); err != nil || b != bucket {
			delete(st.rate, existing)
		}
	}
	if st.rate[slot] >= perMinute {
		wait := 60 - int(now.Unix()%60)
		if wait < 1 {
			wait = 1
		}
		return false, wait
	}
	st.rate[slot]++
	return true, 0
}

func (st *mediaState) mediaSpendToday(key string, now time.Time) float64 {
	st.spendMu.Lock()
	defer st.spendMu.Unlock()
	day := now.Format("2006-01-02")
	entry := st.spend[key]
	if entry.day != day {
		return 0
	}
	return entry.amount
}

func (st *mediaState) mediaSpendAdd(key string, credit float64, now time.Time) {
	if key == "" || credit <= 0 {
		return
	}
	st.spendMu.Lock()
	defer st.spendMu.Unlock()
	day := now.Format("2006-01-02")
	entry := st.spend[key]
	if entry.day != day {
		entry = mediaSpend{day: day}
	}
	entry.amount += credit
	st.spend[key] = entry
}

func (st *mediaState) mediaSpendAllow(key string, cost float64, limit int, now time.Time) (bool, string) {
	if limit <= 0 {
		return true, ""
	}
	spent := st.mediaSpendToday(key, now)
	if spent+cost > float64(limit) {
		return false, fmt.Sprintf("本 Key 今日媒体花费已达 %.2f / %d 积分上限（本次预估 %g）", spent, limit, cost)
	}
	return true, ""
}

func (st *mediaState) acquireSlot() bool {
	select {
	case st.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (st *mediaState) releaseSlot() { <-st.slots }

// ---------------------------------------------------------------- 路由入口

// mediaRoute 处理全部媒体路径；返回 false 表示不是媒体请求。
//
// 接线方式（由 lead 在共享文件中完成）：
//   - handlesPath 开头：if isMediaPath(path) { return true }
//   - dispatch 开头：if d.mediaRoute(w, r) { return }
func (d *DataPlane) mediaRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch path {
	case "/v1/images/generations", "/images/generations":
		if r.Method != http.MethodPost {
			d.jsonError(w, http.StatusNotFound, "not found")
			return true
		}
		d.handleMediaImage(w, r, false)
		return true
	case "/v1/images/edits", "/images/edits":
		if r.Method != http.MethodPost {
			d.jsonError(w, http.StatusNotFound, "not found")
			return true
		}
		d.handleMediaImage(w, r, true)
		return true
	case "/v1/videos", "/videos":
		if r.Method != http.MethodPost {
			d.jsonError(w, http.StatusNotFound, "not found")
			return true
		}
		d.handleMediaVideoSubmit(w, r)
		return true
	case "/v1/media/models", "/media/models":
		d.handleMediaModels(w, r)
		return true
	case "/v1/media/tasks":
		d.handleMediaTasks(w, r)
		return true
	}
	if strings.HasPrefix(path, "/v1/videos/") {
		d.handleMediaVideoRoute(w, r)
		return true
	}
	return false
}

// ---------------------------------------------------------------- 生图 / 改图

func (d *DataPlane) handleMediaImage(w http.ResponseWriter, r *http.Request, edit bool) {
	start := time.Now()
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	payload, ok := d.readMediaBody(w, r)
	if !ok {
		return
	}
	cfg := d.mediaConfig()
	if !cfg.Enabled {
		d.writeMediaError(w, &media.Error{Code: media.CodeNoRoute, Message: "not found"})
		return
	}
	realm, merr := d.mediaRealm(record, cfg)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	prompt, _ := payload["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		d.writeMediaError(w, &media.Error{Code: media.CodeInvalidArgs, Message: "prompt 必填，且必须是非空字符串"})
		return
	}
	models, merr := d.mediaCatalog(r.Context(), realm)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	tag := media.TagTextToImage
	if edit {
		tag = media.TagImageToImage
	}
	model, merr := media.PickModel(models, payload["model"], tag)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	size, merr := media.CheckSize(payload["size"])
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	count := 1
	if rawCount, present := payload["n"]; present && rawCount != nil && rawCount != "" {
		switch v := rawCount.(type) {
		case float64:
			count = int(v)
		case string:
			n, cerr := strconv.Atoi(strings.TrimSpace(v))
			if cerr != nil {
				d.writeMediaError(w, &media.Error{Code: media.CodeInvalidArgs, Message: "n 必须是整数 1"})
				return
			}
			count = n
		default:
			d.writeMediaError(w, &media.Error{Code: media.CodeInvalidArgs, Message: "n 必须是整数 1"})
			return
		}
	}
	var body map[string]any
	mode := "generate"
	if edit {
		images, ierr := d.mediaImages(r.Context(), payload)
		if ierr != nil {
			d.writeMediaError(w, ierr)
			return
		}
		if len(images) == 0 {
			d.writeMediaError(w, &media.Error{Code: media.CodeInvalidArgs, Message: "改图要带 image"})
			return
		}
		body, merr = media.BuildEditBody(model.ID, prompt, size, images)
		mode = "edit"
	} else {
		body, merr = media.BuildImageBody(model.ID, prompt, size, count)
	}
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	wanted := "url"
	if s, ok := payload["response_format"].(string); ok && strings.TrimSpace(s) != "" {
		wanted = s
	}
	if wanted != "url" && wanted != "b64_json" {
		d.writeMediaError(w, &media.Error{Code: media.CodeInvalidArgs,
			Message: fmt.Sprintf("response_format 只能是 url 或 b64_json（给定 %q）", wanted)})
		return
	}

	st := d.mediaState()
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	if allowed, wait := st.mediaRateAllow(mediaKeyID(record), cfg.ImageMaxPerMinute, now); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		writeError(w, http.StatusTooManyRequests,
			fmt.Sprintf("媒体请求太频繁：每 Key 每分钟的生图上限已用尽，请 %d 秒后再试", wait), "rate_limit_error")
		return
	}
	costHint := media.CostImageEstimate
	if okSpend, why := st.mediaSpendAllow(mediaKeyID(record), costHint, cfg.DailyCreditsPerKey, now); !okSpend {
		d.writeMediaError(w, &media.Error{Code: media.CodeNoCredit, Message: why})
		return
	}
	if !st.acquireSlot() {
		d.jsonError(w, http.StatusServiceUnavailable,
			fmt.Sprintf("media slots busy (%d in flight); retry shortly", cap(st.slots)))
		return
	}
	defer st.releaseSlot()

	excluded := map[string]bool{}
	for tried := 0; tried < mediaRotateMax; tried++ {
		acc, perr := d.mediaPickAccount(record, realm, model.ID, excluded)
		if perr != nil {
			d.writeMediaError(w, perr)
			return
		}
		var outcome *media.ImageOutcome
		var ierr *media.Error
		if edit {
			outcome, ierr = st.client.EditImage(r.Context(), acc, body)
		} else {
			outcome, ierr = st.client.GenerateImage(r.Context(), acc, body)
		}
		if ierr != nil {
			d.mediaNoteFailure(acc, ierr, model.ID)
			if mediaRetryable(ierr.Code) && tried+1 < mediaRotateMax {
				excluded[acc.UID] = true
				continue
			}
			d.writeMediaError(w, ierr)
			return
		}
		d.mediaNoteSuccess(acc, model.ID)
		d.mediaRecordImageUsage(record, realm, model.ID, acc, outcome.Credit, start)
		if outcome.Credit != nil {
			st.mediaSpendAdd(mediaKeyID(record), *outcome.Credit, now)
		}
		resp := d.mediaImageBody(r.Context(), acc, outcome, model.ID, mode, wanted)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	d.jsonError(w, http.StatusBadGateway, "media request failed on every account")
}

// mediaImages 把客户端给的输入图归一成 data URL 数组。
func (d *DataPlane) mediaImages(ctx context.Context, payload map[string]any) ([]string, *media.Error) {
	raw, present := payload["image"]
	if !present || raw == nil {
		return nil, nil
	}
	var values []any
	switch v := raw.(type) {
	case []any:
		values = v
	default:
		values = []any{raw}
	}
	st := d.mediaState()
	out := make([]string, 0, len(values))
	for _, value := range values {
		resolved, err := st.client.ResolveInputImage(ctx, value)
		if err != nil {
			return nil, err
		}
		out = append(out, resolved)
	}
	return out, nil
}

func (d *DataPlane) mediaImageBody(ctx context.Context, acc *core.Account, outcome *media.ImageOutcome, modelID, mode, wanted string) map[string]any {
	item := map[string]any{}
	if outcome.URL != nil {
		item["url"] = *outcome.URL
	}
	if outcome.B64 != nil {
		item["b64_json"] = *outcome.B64
	}
	if outcome.RevisedPrompt != nil {
		item["revised_prompt"] = *outcome.RevisedPrompt
	}
	degraded := ""
	if wanted == "b64_json" && outcome.URL != nil {
		st := d.mediaState()
		raw, err := st.client.FetchBytes(ctx, acc, *outcome.URL)
		if err == nil {
			item["b64_json"] = base64.StdEncoding.EncodeToString(raw)
			delete(item, "url")
		} else {
			degraded = fmt.Sprintf("（要 b64_json 但转码失败，已退回 url：%s）", err.Message)
		}
	}
	created := time.Now().Unix()
	if outcome.Created != nil {
		created = *outcome.Created
	}
	body := map[string]any{
		"created": created,
		"model":   modelID,
		"mode":    mode,
		"data":    []any{item},
	}
	if outcome.Credit != nil {
		body["credit"] = *outcome.Credit
	}
	if _, ok := item["url"]; ok {
		body["hint"] = "COS 签名 URL 约 24 小时失效；要长期保留请及时下载。" + degraded
	} else if degraded != "" {
		body["hint"] = degraded
	}
	return body
}

// ---------------------------------------------------------------- 生视频

func (d *DataPlane) mediaRealm(record *apiKeyRecord, cfg mediaConfig) (string, *media.Error) {
	if record != nil && strings.TrimSpace(record.Realm) != "" {
		bound := strings.ToLower(strings.TrimSpace(record.Realm))
		if bound != cfg.Realm {
			return "", &media.Error{Code: media.CodeInvalidArgs,
				Message: fmt.Sprintf("本 Key 绑定在 %s 出口，而媒体能力配置在 %s 出口；请换对应出口的 Key，或在设置页把媒体出口改成 %s",
					bound, cfg.Realm, bound)}
		}
		return bound, nil
	}
	return cfg.Realm, nil
}

func mediaText(v any) string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	return ""
}

func cloneStringMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (d *DataPlane) handleMediaVideoSubmit(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	payload, ok := d.readMediaBody(w, r)
	if !ok {
		return
	}
	cfg := d.mediaConfig()
	if !cfg.Enabled {
		d.writeMediaError(w, &media.Error{Code: media.CodeNoRoute, Message: "not found"})
		return
	}
	st := d.mediaState()
	if st.store.PendingCount() >= st.store.MaxPending() {
		d.writeMediaError(w, &media.Error{Code: media.CodeQueueFull,
			Message: fmt.Sprintf("生视频队列已满（%d 条在排队）；等一会儿再试，或先减少并发", st.store.PendingCount())})
		return
	}
	realm, merr := d.mediaRealm(record, cfg)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	models, merr := d.mediaCatalog(r.Context(), realm)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	refImages, rerr := media.ReferenceList(payload, "reference_images")
	if rerr != nil {
		d.writeMediaError(w, rerr)
		return
	}
	wantsImage := mediaText(payload["image"]) != "" || mediaText(payload["input_reference"]) != "" || len(refImages) > 0
	tag := media.TagTextToVideo
	if wantsImage {
		tag = media.TagImageToVideo
	}
	model, merr := media.PickModel(models, payload["model"], tag)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	generation := model.VideoGeneration
	if generation == nil {
		generation = map[string]any{}
	}
	if _, rerr := media.ReadReferenceMaterials(payload, generation); rerr != nil {
		d.writeMediaError(w, rerr)
		return
	}
	request := cloneStringMap(payload)
	if rawImage := mediaText(payload["image"]); rawImage != "" {
		resolved, ierr := st.client.ResolveInputImage(r.Context(), rawImage)
		if ierr != nil {
			d.writeMediaError(w, ierr)
			return
		}
		request["image"] = resolved
	} else if rawImage := mediaText(payload["input_reference"]); rawImage != "" {
		resolved, ierr := st.client.ResolveInputImage(r.Context(), rawImage)
		if ierr != nil {
			d.writeMediaError(w, ierr)
			return
		}
		request["image"] = resolved
	}
	if len(refImages) > 0 {
		resolved := make([]any, 0, len(refImages))
		for _, item := range refImages {
			value, ierr := st.client.ResolveInputImage(r.Context(), item)
			if ierr != nil {
				d.writeMediaError(w, ierr)
				return
			}
			resolved = append(resolved, value)
		}
		request["reference_images"] = resolved
	}
	for _, kind := range []string{"reference_videos", "reference_audios"} {
		items, ierr := media.ReferenceList(payload, kind)
		if ierr != nil {
			d.writeMediaError(w, ierr)
			return
		}
		if len(items) == 0 {
			continue
		}
		label := "参考视频"
		if kind == "reference_audios" {
			label = "参考音频"
		}
		for _, item := range items {
			if media.IsDataURL(item) {
				if e := media.AssertDataURLSize(item, media.MaxInputImageBytes, label); e != nil {
					d.writeMediaError(w, e)
					return
				}
				continue
			}
			if e := st.client.AssertPublicURL(r.Context(), item, label); e != nil {
				d.writeMediaError(w, e)
				return
			}
		}
		arr := make([]any, len(items))
		for i, item := range items {
			arr[i] = item
		}
		request[kind] = arr
	}
	params, merr := media.ResolveVideoParams(request, generation)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	if cfg.VideoMaxSeconds > 0 && params.Seconds > cfg.VideoMaxSeconds {
		d.writeMediaError(w, &media.Error{Code: media.CodeInvalidArgs,
			Message: fmt.Sprintf("本网关的媒体设置把视频时长限制在 %d 秒以内（给定 %d 秒）", cfg.VideoMaxSeconds, params.Seconds)})
		return
	}
	videoBody, merr := media.BuildVideoBody(model.ID, request, params)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}

	// 并发闸：已在跑的任务达到上限时先排队（不提交上游、不扣费）。
	if st.store.ActiveCount() >= st.store.Concurrency() {
		task := st.store.CreatePending(model.ID, params, videoBody, realm, mediaKeyID(record))
		pub := d.mediaTaskPublic(task)
		pub["queue_position"] = st.store.QueuePosition(task.ID)
		pub["hint"] = fmt.Sprintf("已进入队列，未提交上游、未扣积分；轮询 GET /v1/videos/%s 查看进度", task.ID)
		writeJSON(w, http.StatusAccepted, pub)
		return
	}
	if !st.acquireSlot() {
		d.jsonError(w, http.StatusServiceUnavailable,
			fmt.Sprintf("media slots busy (%d in flight); retry shortly", cap(st.slots)))
		return
	}
	defer st.releaseSlot()

	busy := st.store.BusyAccounts()
	var acc *core.Account
	if len(busy) > 0 {
		if picked, perr := d.mediaPickAccount(record, realm, model.ID, busy); perr == nil {
			acc = picked
		}
	}
	if acc == nil {
		picked, perr := d.mediaPickAccount(record, realm, model.ID, map[string]bool{})
		if perr != nil {
			d.writeMediaError(w, perr)
			return
		}
		acc = picked
	}
	upstreamID, serr := st.client.SubmitVideo(r.Context(), acc, videoBody)
	if serr != nil {
		d.mediaNoteFailure(acc, serr, model.ID)
		d.writeMediaError(w, serr)
		return
	}
	d.mediaNoteSuccess(acc, model.ID)
	task := st.store.Create(model.ID, params, acc.UID, videoBody, upstreamID, realm, mediaKeyID(record), "")
	public := d.mediaTaskPublic(task)
	wait := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("wait")))
	if wait == "" {
		if s, ok := payload["wait"].(string); ok {
			wait = strings.ToLower(strings.TrimSpace(s))
		}
	}
	if wait == "1" || wait == "true" || wait == "yes" {
		done := st.store.Wait(r.Context(), task.ID, 600*time.Second)
		if done != nil {
			public = d.mediaTaskPublic(done)
		}
	}
	writeJSON(w, http.StatusAccepted, public)
}

// mediaSubmitPendingVideo 是排队任务的提交器：选号 + 调上游。
func (d *DataPlane) mediaSubmitPendingVideo(ctx context.Context, task *media.Task, body map[string]any) (*media.SubmitResult, error) {
	if task == nil {
		return nil, &media.Error{Code: media.CodeUpstream, Message: "缺少任务"}
	}
	var record *apiKeyRecord
	if task.Key != "" {
		record = d.mediaRecordByID(task.Key)
	}
	st := d.mediaState()
	busy := st.store.BusyAccounts()
	var acc *core.Account
	if len(busy) > 0 {
		if picked, perr := d.mediaPickAccount(record, task.Realm, task.Model, busy); perr == nil {
			acc = picked
		}
	}
	if acc == nil {
		picked, perr := d.mediaPickAccount(record, task.Realm, task.Model, map[string]bool{})
		if perr != nil {
			return nil, perr
		}
		acc = picked
	}
	upstreamID, serr := st.client.SubmitVideo(ctx, acc, body)
	if serr != nil {
		d.mediaNoteFailure(acc, serr, task.Model)
		return nil, serr
	}
	d.mediaNoteSuccess(acc, task.Model)
	return &media.SubmitResult{UpstreamID: upstreamID, Account: acc.UID}, nil
}

// mediaRecordByID 按 settings id 找回密钥记录。
func (d *DataPlane) mediaRecordByID(id string) *apiKeyRecord {
	if id == "" {
		return nil
	}
	for _, rec := range d.keyRecords() {
		if rec.ID == id {
			copyRec := rec
			return &copyRec
		}
	}
	return nil
}

// mediaTaskPublic 任务行 → 对外形状（含签名下载地址）。
func (d *DataPlane) mediaTaskPublic(task *media.Task) map[string]any {
	if task == nil {
		return map[string]any{}
	}
	url := ""
	if len(task.Videos) > 0 {
		token := d.mediaState().store.Sign(task.ID, 0, media.SignTTLSeconds)
		url = fmt.Sprintf("/v1/videos/%s/content?i=0&t=%s", task.ID, token)
	}
	return media.PublicTask(task, url)
}

// ---------------------------------------------------------------- GET /v1/videos/...

func (d *DataPlane) handleMediaVideoRoute(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/videos/"), "/")
	if rest == "" {
		d.jsonError(w, http.StatusNotFound, "not found")
		return
	}
	if strings.HasSuffix(rest, "/content") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			d.jsonError(w, http.StatusNotFound, "not found")
			return
		}
		taskID := strings.TrimSuffix(rest, "/content")
		d.handleMediaVideoContent(w, r, taskID)
		return
	}
	if strings.HasSuffix(rest, "/cancel") {
		if r.Method != http.MethodPost {
			d.jsonError(w, http.StatusNotFound, "not found")
			return
		}
		taskID := strings.TrimSuffix(rest, "/cancel")
		d.handleMediaVideoCancel(w, r, taskID)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.jsonError(w, http.StatusNotFound, "not found")
		return
	}
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	taskID := strings.SplitN(rest, "/", 2)[0]
	task := d.mediaState().store.Get(taskID)
	if !d.mediaTaskVisible(r, record, task) {
		d.jsonError(w, http.StatusNotFound, "no such task: "+taskID)
		return
	}
	writeJSON(w, http.StatusOK, d.mediaTaskPublic(task))
}

func (d *DataPlane) handleMediaVideoContent(w http.ResponseWriter, r *http.Request, taskID string) {
	st := d.mediaState()
	index := 0
	if raw := r.URL.Query().Get("i"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			index = n
		}
	}
	token := r.URL.Query().Get("t")
	if !st.store.Verify(taskID, index, token) {
		record, ok := d.authorizeAPI(w, r)
		if !ok {
			return
		}
		if !d.mediaTaskVisible(r, record, st.store.Get(taskID)) {
			d.jsonError(w, http.StatusNotFound, "no content for this task")
			return
		}
	}
	path, ok := st.store.ContentPath(taskID, index)
	if !ok {
		d.jsonError(w, http.StatusNotFound, "no content for this task (yet)")
		return
	}
	file, err := os.Open(path) //nolint:gosec // path 来自任务表记录的产物路径
	if err != nil {
		d.jsonError(w, http.StatusInternalServerError, "cannot read artifact: "+err.Error())
		return
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		d.jsonError(w, http.StatusInternalServerError, "cannot read artifact: "+err.Error())
		return
	}
	safe := media.SafeToken(taskID)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-%d.mp4\"", safe, index))
	w.Header().Set("Cache-Control", "no-store")
	// ServeContent 以流式方式输出文件并处理 Range / If-Range / HEAD / Content-Length。
	http.ServeContent(w, r, fmt.Sprintf("%s-%d.mp4", safe, index), info.ModTime(), file)
}

func (d *DataPlane) handleMediaVideoCancel(w http.ResponseWriter, r *http.Request, taskID string) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	st := d.mediaState()
	task := st.store.Get(taskID)
	if !d.mediaTaskVisible(r, record, task) {
		d.jsonError(w, http.StatusNotFound, "no such task: "+taskID)
		return
	}
	if !st.store.Cancel(taskID) {
		current := ""
		if task != nil {
			current = task.Status
		}
		d.jsonError(w, http.StatusConflict, fmt.Sprintf(
			"只能取消还在排队的任务（当前 %s）。上游没有取消接口，已提交的任务会照常跑完并计费。", current))
		return
	}
	writeJSON(w, http.StatusOK, d.mediaTaskPublic(st.store.Get(taskID)))
}

// ---------------------------------------------------------------- 模型清单 / 任务清单

func (d *DataPlane) handleMediaModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.jsonError(w, http.StatusNotFound, "not found")
		return
	}
	if _, ok := d.authorizeAPI(w, r); !ok {
		return
	}
	cfg := d.mediaConfig()
	realm := strings.TrimSpace(r.URL.Query().Get("realm"))
	if realm == "" {
		realm = cfg.Realm
	}
	if realm != "cn" && realm != "intl" {
		d.jsonError(w, http.StatusBadRequest, "realm must be one of cn, intl")
		return
	}
	tag := r.URL.Query().Get("tag")
	models, merr := d.mediaCatalog(r.Context(), realm)
	if merr != nil {
		d.writeMediaError(w, merr)
		return
	}
	out := make([]map[string]any, 0, len(models))
	for _, m := range models {
		if tag != "" && !m.HasTag(tag) {
			continue
		}
		item := m.PublicMap()
		video := m.HasTag(media.TagTextToVideo) || m.HasTag(media.TagImageToVideo)
		if !video {
			item["creditPerImage"] = media.CostImageEstimate
			item["creditPerImageMeasured"] = false
			out = append(out, item)
			continue
		}
		// 实测单价在 Go 侧尚未学习（Python 有 media_price_per_second 缓存）：
		// 如实返回 null 与上界，不编一个数。
		item["creditPerSecond"] = nil
		item["creditPerSecondCeiling"] = media.CostVideoPerSecondCeiling
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"realm":    realm,
		"enabled":  cfg.Enabled,
		"identity": cfg.Identity,
		"models":   out,
	})
}

func (d *DataPlane) handleMediaTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.jsonError(w, http.StatusNotFound, "not found")
		return
	}
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	st := d.mediaState()
	rows := make([]map[string]any, 0)
	for _, task := range st.store.List(limit) {
		if d.mediaTaskVisible(r, record, task) {
			rows = append(rows, d.mediaTaskPublic(task))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tasks": rows,
		"stats": st.store.Stats(),
	})
}

// ---------------------------------------------------------------- 记账

// mediaRecordImageUsage 写一条 kind=image 的 usage 行。
func (d *DataPlane) mediaRecordImageUsage(record *apiKeyRecord, realm, model string, acc *core.Account, credit *float64, start time.Time) {
	rec := d.newUsageRecorder(record, realm, model, false, start)
	rec.kind = "image"
	rec.setAccount(acc)
	if credit != nil {
		rec.totals = usageTotals{Credit: *credit}
		rec.hasUsage = true
	}
	rec.succeed()
}

// mediaRecordVideoUsage 在视频任务终态（有 credit 时）写一条 kind=video 的 usage 行。
func (d *DataPlane) mediaRecordVideoUsage(task *media.Task) {
	if task == nil || task.Credit == nil {
		return
	}
	record := d.mediaRecordByID(task.Key)
	realm := task.Realm
	if realm == "" {
		realm = "intl"
	}
	var acc *core.Account
	if task.Account != nil && d.pool != nil {
		acc = d.pool.Get(*task.Account)
	}
	rec := d.newUsageRecorder(record, realm, task.Model, false, time.Now())
	rec.kind = "video"
	rec.setAccount(acc)
	rec.totals = usageTotals{Credit: *task.Credit}
	rec.hasUsage = true
	row := rec.baseRow("completed")
	// 视频行没有请求时长：与 Python 一致写 null。
	row["elapsed_ms"] = nil
	delete(row, "ttft_ms")
	delete(row, "gen_ms")
	if task.Seconds != nil {
		row["seconds"] = *task.Seconds
	}
	if task.Resolution != nil {
		row["resolution"] = *task.Resolution
	}
	if task.AspectRatio != nil {
		row["aspect_ratio"] = *task.AspectRatio
	}
	row["image_to_video"] = task.ImageToVideo
	rec.persist(row)
	if task.Credit != nil {
		st := d.mediaState()
		st.mediaSpendAdd(task.Key, *task.Credit, time.Now())
	}
}
