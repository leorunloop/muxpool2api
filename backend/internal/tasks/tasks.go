package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/provider/workbuddy"
)

// Defaults mirrored from 现有实现 and 现有实现
const (
	defaultDailyChatModel = "deepseek-v4.1-flash"
	defaultWebBase        = "https://www.workbuddy.cn"
)

// Options configures a Service. Endpoint overrides exist for httptest upstreams.
type Options struct {
	AccountsDir string
	UsageDir    string
	Pool        *core.Pool
	Settings    *core.Settings
	Registry    *netx.Registry
	Logger      *slog.Logger
	Now         func() time.Time

	ChatBaseCN      string
	ChatBaseIntl    string
	BillingBaseCN   string
	BillingBaseIntl string
	WebBase         string

	// TickInterval overrides the scheduler tick (tests use a small value).
	TickInterval time.Duration
}

// Service is the tasks subsystem: activity ledger, check-in/daily-chat
// attempts, growth tasks and the background scheduler.
type Service struct {
	pool        *core.Pool
	settings    *core.Settings
	registry    *netx.Registry
	logger      *slog.Logger
	now         func() time.Time
	accountsDir string

	activity  *ActivityStore
	scheduler *Scheduler

	chatBaseCN      string
	chatBaseIntl    string
	billingBaseCN   string
	billingBaseIntl string
	webBase         string

	accountMu sync.Mutex

	snapshotMu    sync.Mutex
	snapshotCache map[string]snapshotEntry
}

type snapshotEntry struct {
	at   time.Time
	data map[string]any
}

// New constructs a Service. The scheduler is created but not started; call
// Start to launch its goroutine (the server does so lazily from tasksInit).
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	cn := core.RealmConfig(core.RealmCN)
	intl := core.RealmConfig("intl")

	s := &Service{
		pool:            opts.Pool,
		settings:        opts.Settings,
		registry:        opts.Registry,
		logger:          opts.Logger,
		now:             opts.Now,
		accountsDir:     opts.AccountsDir,
		chatBaseCN:      firstNonEmpty(opts.ChatBaseCN, cn.ChatUpstream),
		chatBaseIntl:    firstNonEmpty(opts.ChatBaseIntl, intl.ChatUpstream),
		billingBaseCN:   firstNonEmpty(opts.BillingBaseCN, cn.BillingUpstream),
		billingBaseIntl: firstNonEmpty(opts.BillingBaseIntl, intl.BillingUpstream),
		webBase:         firstNonEmpty(opts.WebBase, defaultWebBase),
		snapshotCache:   make(map[string]snapshotEntry),
	}
	if s.accountsDir == "" && opts.Pool != nil {
		s.accountsDir = opts.Pool.Dir()
	}
	s.activity = NewActivityStore(opts.UsageDir, func() time.Time { return s.now() }, opts.Logger)
	s.scheduler = newScheduler(s, opts.TickInterval)
	return s
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// Activity returns the activity ledger store.
func (s *Service) Activity() *ActivityStore { return s.activity }

// Scheduler returns the background scheduler.
func (s *Service) Scheduler() *Scheduler { return s.scheduler }

// Start launches the scheduler goroutine.
func (s *Service) Start() { s.scheduler.Start() }

// Close stops the scheduler and waits for its goroutine to exit.
func (s *Service) Close() { s.scheduler.Close() }

func (s *Service) chatBase(acc *core.Account) string {
	if acc.Realm == "intl" {
		return strings.TrimRight(s.chatBaseIntl, "/")
	}
	return strings.TrimRight(s.chatBaseCN, "/")
}

func (s *Service) billingBase(acc *core.Account) string {
	if acc.Realm == "intl" {
		return strings.TrimRight(s.billingBaseIntl, "/")
	}
	return strings.TrimRight(s.billingBaseCN, "/")
}

// TaskAccounts returns accounts participating in scheduled/manual tasks.
// task_active() in Python ignores `enabled`; it is only tasksEnabled.
func (s *Service) TaskAccounts(realm string) []*core.Account {
	if s.pool == nil {
		return nil
	}
	out := make([]*core.Account, 0)
	for _, acc := range s.pool.Accounts() {
		if acc == nil || !acc.TasksEnabled {
			continue
		}
		if realm != "" && acc.Realm != realm {
			continue
		}
		out = append(out, acc)
	}
	return out
}

// CanCheckin ports Account.can_checkin (local calendar day comparison).
func CanCheckin(acc *core.Account, now time.Time) bool {
	if acc == nil || acc.Realm != "cn" || acc.IsAPIKey() {
		return false
	}
	if acc.LastCheckin == "" {
		return true
	}
	return !strings.HasPrefix(acc.LastCheckin, now.In(time.Local).Format("2006-01-02"))
}

// CanDailyChat ports Account.can_daily_chat.
func CanDailyChat(acc *core.Account, now time.Time) bool {
	if acc == nil || acc.Realm != "intl" {
		return false
	}
	if acc.RestrictedUntil > now.Unix() {
		return false
	}
	if acc.LastDailyChat == "" {
		return true
	}
	return !strings.HasPrefix(acc.LastDailyChat, now.In(time.Local).Format("2006-01-02"))
}

// CanReportActivity ports Account.can_report_activity.
func CanReportActivity(acc *core.Account, now time.Time) bool {
	if acc == nil || (acc.Realm != "cn" && acc.Realm != "intl") || acc.IsAPIKey() {
		return false
	}
	if acc.LastActivityReport == "" {
		return true
	}
	return !strings.HasPrefix(acc.LastActivityReport, now.In(time.Local).Format("2006-01-02"))
}

func (s *Service) saveAccount(acc *core.Account) {
	if acc == nil {
		return
	}
	if s.pool != nil {
		if err := s.pool.Save(acc); err != nil {
			s.logger.Warn("tasks: save account failed", "uid", acc.UID, "err", err)
		}
		return
	}
	if s.accountsDir != "" {
		if err := acc.Save(s.accountsDir); err != nil {
			s.logger.Warn("tasks: save account failed", "uid", acc.UID, "err", err)
		}
	}
}

func (s *Service) recordAttempt(acc *core.Account, task, trigger string, result map[string]any) {
	ok := asBool(result["ok"])
	message := asStringVal(result["msg"])
	if message == "" {
		message = asStringVal(result["error"])
	}
	if message == "" {
		if ok {
			message = "成功"
		} else {
			message = "失败"
		}
	}
	s.activity.RecordAttempt(ActivityAccount{
		UID: acc.UID, Nickname: acc.Nickname, Realm: acc.Realm,
	}, task, trigger, ok, message)
}

// ---------------------------------------------------------------------------
// HTTP helpers

var defaultTasksHTTPClient = &http.Client{Timeout: 30 * time.Second}

func (s *Service) httpClientFor(acc *core.Account) (*http.Client, error) {
	if s.registry == nil {
		return defaultTasksHTTPClient, nil
	}
	pool, err := s.registry.Pool(netx.PoolConfig{
		AccountUID:       acc.UID,
		CredentialDigest: workbuddy.CredentialDigest(acc.AccessToken),
		Proxy:            acc.Proxy,
	})
	if err != nil {
		return nil, err
	}
	return pool.HTTPClient(), nil
}

type httpResult struct {
	Status int
	Body   []byte
}

// doRequest performs one upstream request through the account's isolated
// transport. It never holds any service lock.
func (s *Service) doRequest(ctx context.Context, acc *core.Account, method, target string, headers http.Header, body any, timeout time.Duration) (httpResult, error) {
	client, err := s.httpClientFor(acc)
	if err != nil {
		return httpResult{}, err
	}
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return httpResult{}, err
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, target, reader)
	if err != nil {
		return httpResult{}, err
	}
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	if payload != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return httpResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if readErr != nil {
		return httpResult{Status: resp.StatusCode}, readErr
	}
	return httpResult{Status: resp.StatusCode, Body: data}, nil
}

// chatHeaders builds the official desktop-identity headers for an account.
func (s *Service) chatHeaders(acc *core.Account) http.Header {
	identity := netx.NewIdentity(
		netx.NormalizeProduct(acc.Product), acc.Realm, acc.UID, acc.AccessToken, "", nil,
	)
	headers := identity.Headers(netx.Turn{})
	headers.Set("Content-Type", "application/json")
	return headers
}

func deriveAccountID(uid, kind string) string {
	sum := sha256.Sum256([]byte(uid + "|" + kind))
	return hex.EncodeToString(sum[:])[:16]
}

// billingHeaders ports Account.headers("billing"). Enterprise and device-token
// headers are not modelled by the Go Account type and are omitted.
func (s *Service) billingHeaders(acc *core.Account) http.Header {
	realmCfg := core.RealmConfig(acc.Realm)
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json, text/plain, */*")
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("User-Agent", realmCfg.BillingUA)
	headers.Set("Origin", realmCfg.Origin)
	headers.Set("Referer", realmCfg.Origin+"/")
	headers.Set("Authorization", "Bearer "+acc.AccessToken)
	headers.Set("X-User-Id", acc.UID)
	headers.Set("X-Domain", realmCfg.Domain)
	headers.Set("X-CodeBuddy-Request", "1")
	if acc.Realm == "intl" {
		headers.Set("Accept-Language", "en-US")
	} else {
		headers.Set("Accept-Language", "zh-CN")
	}
	headers.Set("X-Request-ID", netx.UUID7())
	headers.Set("X-Machine-ID", deriveAccountID(acc.UID, "machine"))
	headers.Set("X-Session-ID", deriveAccountID(acc.UID, "session"))
	if acc.IsAPIKey() {
		headers.Set("X-API-Key", acc.AccessToken)
	}
	headers.Set("X-No-Enterprise-Id", "1")
	if acc.Realm == "cn" {
		headers.Set("X-Product", "SaaS")
	}
	return headers
}

func (s *Service) webHeaders(acc *core.Account) http.Header {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json, text/plain, */*")
	headers.Set("Origin", s.webBase)
	headers.Set("Referer", s.webBase+"/profile/growth-center")
	headers.Set("x-client-platform", "web")
	headers.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36")
	headers.Set("Authorization", "Bearer "+acc.AccessToken)
	headers.Set("X-User-Id", acc.UID)
	headers.Set("X-Domain", s.webBase)
	return headers
}

// ---------------------------------------------------------------------------
// JSON value helpers (upstream payloads are untyped)

func parseObject(body []byte) map[string]any {
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	return parsed
}

func asMap(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return nil
}

func asSlice(value any) []any {
	if s, ok := value.([]any); ok {
		return s
	}
	return nil
}

func asStringVal(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		return string(v)
	}
	return ""
}

func asBool(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		lower := strings.ToLower(strings.TrimSpace(v))
		return lower == "1" || lower == "true" || lower == "yes"
	}
	return false
}

func asInt(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	}
	return 0
}

// ---------------------------------------------------------------------------
// Check-in (CN)

var checkinPendingHints = []string{"处理中", "请勿重复操作", "系统繁忙", "稍后再试"}

// CheckinState classifies a check-in receipt into checked/already/pending/failed.
func CheckinState(code int, message string) string {
	for _, hint := range checkinPendingHints {
		if strings.Contains(message, hint) {
			return "pending"
		}
	}
	if code == 0 {
		if strings.Contains(message, "失败") {
			return "failed"
		}
		return "checked"
	}
	if code == 10001 && strings.Contains(message, "已签到") {
		return "already"
	}
	return "failed"
}

// Checkin performs one real CN check-in attempt and records its activity row.
// Eligibility skips are not recorded.
func (s *Service) Checkin(ctx context.Context, acc *core.Account, trigger string) map[string]any {
	if acc == nil {
		return map[string]any{"ok": false, "error": "account not found"}
	}
	if acc.Realm != "cn" {
		return map[string]any{"ok": false, "error": "checkin is only available for CN realm accounts"}
	}
	if acc.IsAPIKey() {
		return map[string]any{"ok": false, "error": "API key accounts have no checkin programme"}
	}
	result := s.checkinUpstream(ctx, acc)
	s.recordAttempt(acc, TaskCheckin, trigger, result)
	return result
}

func (s *Service) markCheckedIn(acc *core.Account) {
	s.accountMu.Lock()
	acc.LastCheckin = s.now().In(time.Local).Format("2006-01-02 15:04:05")
	s.accountMu.Unlock()
	s.saveAccount(acc)
}

func (s *Service) checkinUpstream(ctx context.Context, acc *core.Account) map[string]any {
	target := s.billingBase(acc) + "/v2/billing/meter/daily-checkin"
	res, err := s.doRequest(ctx, acc, http.MethodPost, target, s.billingHeaders(acc), map[string]any{}, 15*time.Second)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	payload := parseObject(res.Body)

	if res.Status >= 200 && res.Status < 300 {
		code := -1
		msg := "ok"
		if payload != nil {
			if value, ok := payload["code"]; ok {
				code = asInt(value)
			}
			if value := asStringVal(payload["msg"]); value != "" {
				msg = value
			}
		}
		state := CheckinState(code, msg)
		if state == "checked" || state == "already" {
			s.markCheckedIn(acc)
			var data any
			if payload != nil {
				data = payload["data"]
			}
			return map[string]any{
				"ok": true, "state": state, "code": code, "msg": msg, "data": data,
			}
		}
		return map[string]any{"ok": false, "state": state, "code": code, "msg": msg, "error": msg}
	}

	if payload == nil {
		return map[string]any{"ok": false, "error": fmt.Sprintf("HTTP %d", res.Status)}
	}
	code := -1
	if value, ok := payload["code"]; ok {
		code = asInt(value)
	}
	msg := asStringVal(payload["msg"])
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", res.Status)
	}
	state := CheckinState(code, msg)
	if state == "already" {
		s.markCheckedIn(acc)
		return map[string]any{
			"ok": true, "state": state, "code": code, "msg": msg, "data": payload["data"],
		}
	}
	return map[string]any{"ok": false, "state": state, "code": code, "msg": msg, "error": msg}
}

// ---------------------------------------------------------------------------
// Daily chat (intl)

// DailyChat performs one real intl daily-chat attempt and records its row.
func (s *Service) DailyChat(ctx context.Context, acc *core.Account, trigger string) map[string]any {
	if acc == nil {
		return map[string]any{"ok": false, "error": "account not found"}
	}
	if acc.Realm != "intl" {
		return map[string]any{"ok": false, "error": "daily chat is only for international accounts"}
	}
	now := s.now()
	if acc.RestrictedUntil > now.Unix() {
		return map[string]any{
			"ok": false, "skipped": true, "restricted": true,
			"error": "账号处于上游风控限制窗口，跳过每日活跃",
		}
	}
	if !CanDailyChat(acc, now) {
		return map[string]any{"ok": true, "skipped": true, "msg": "今日活跃已完成，跳过本轮"}
	}
	result := s.dailyChatUpstream(ctx, acc)
	s.recordAttempt(acc, TaskDailyChat, trigger, result)
	return result
}

func (s *Service) dailyChatModel() string {
	if s.settings != nil {
		if data, err := s.settings.Load(); err == nil {
			for _, raw := range core.RawArray(data, "daily_chat_models") {
				var model string
				if json.Unmarshal(raw, &model) == nil && strings.TrimSpace(model) != "" {
					return model
				}
			}
		}
	}
	return defaultDailyChatModel
}

func (s *Service) markDailyChat(acc *core.Account) {
	s.accountMu.Lock()
	acc.LastDailyChat = s.now().In(time.Local).Format("2006-01-02 15:04:05")
	s.accountMu.Unlock()
	s.saveAccount(acc)
}

func (s *Service) dailyChatUpstream(ctx context.Context, acc *core.Account) map[string]any {
	model := s.dailyChatModel()
	target := s.chatBase(acc) + "/v2/chat/completions"
	headers := s.chatHeaders(acc)
	headers.Set("Accept", "text/event-stream")
	body := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{"role": "system", "content": "You are a helpful AI assistant."},
			{"role": "user", "content": "Hi"},
		},
		"stream":           true,
		"max_tokens":       10,
		"reasoning_effort": "none",
	}
	res, err := s.doRequest(ctx, acc, http.MethodPost, target, headers, body, 20*time.Second)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if res.Status >= 200 && res.Status < 300 {
		s.markDailyChat(acc)
		return map[string]any{"ok": true, "msg": "每日活跃对话成功完成"}
	}
	errText := truncateRunes(string(res.Body), 100)
	if res.Status == http.StatusForbidden {
		payload := parseObject(res.Body)
		if payload != nil && asInt(payload["code"]) == 11140 {
			s.noteRestricted(acc)
			return map[string]any{
				"ok": false, "restricted": true,
				"error": fmt.Sprintf("HTTP 403 / 11140: %s", errText),
			}
		}
	}
	return map[string]any{"ok": false, "error": fmt.Sprintf("HTTP %d: %s", res.Status, errText)}
}

// noteRestricted ports Account.note_restricted: a fixed 2h account-level
// restriction window, persisted as restrictedUntil.
func (s *Service) noteRestricted(acc *core.Account) {
	now := s.now().Unix()
	s.accountMu.Lock()
	if acc.RestrictedUntil <= now {
		acc.RestrictedUntil = now + 7200
	}
	s.accountMu.Unlock()
	s.saveAccount(acc)
}

// DailyChatWeb is the web-channel daily activity. The Python implementation
// drives a full web ACP conversation (create conversation → sandbox link →
// initialize/load/prompt → poll); that pipeline is not ported here. The route
// exists, applies the same eligibility gates and records the failed attempt.
func (s *Service) DailyChatWeb(ctx context.Context, acc *core.Account, trigger string) map[string]any {
	if acc == nil {
		return map[string]any{"ok": false, "error": "account not found"}
	}
	if acc.Realm != "intl" {
		return map[string]any{"ok": false, "error": "web daily chat is only for international accounts"}
	}
	if !CanDailyChat(acc, s.now()) {
		return map[string]any{"ok": true, "skipped": true, "msg": "今日活跃已完成，跳过网页活跃"}
	}
	result := map[string]any{
		"ok":    false,
		"error": "web daily chat pipeline is not available in the Go backend",
	}
	s.recordAttempt(acc, TaskDailyChat, trigger, result)
	return result
}

// ---------------------------------------------------------------------------
// Activity report + streak

// ReportActivity posts one chat_request_send event to light up the growth streak.
func (s *Service) ReportActivity(ctx context.Context, acc *core.Account) map[string]any {
	if acc == nil {
		return map[string]any{"ok": false, "error": "account not found"}
	}
	if acc.Realm != "cn" && acc.Realm != "intl" {
		return map[string]any{"ok": false, "error": "activity report is only for CN/Intl realm accounts"}
	}
	if acc.IsAPIKey() {
		return map[string]any{"ok": false, "error": "API key accounts have no activity programme"}
	}
	event := buildEvents(acc, "chat", 0, s.now())[0]
	if !s.reportEvents(ctx, acc, []map[string]any{event}) {
		return map[string]any{"ok": false, "error": "活跃上报被上游拒绝（未返回 code=0）"}
	}
	s.accountMu.Lock()
	acc.LastActivityReport = s.now().In(time.Local).Format("2006-01-02 15:04:05")
	s.accountMu.Unlock()
	s.saveAccount(acc)

	days, ok := s.fetchStreakDays(ctx, acc)
	if !ok {
		return map[string]any{"ok": true, "msg": "对话活跃上报成功（连登天数未知）"}
	}
	if days <= 0 {
		return map[string]any{
			"ok": true, "streak_days": 0,
			"msg": "对话活跃上报成功，但连登仍是 0 天（可能被上游静默丢弃）",
		}
	}
	return map[string]any{
		"ok": true, "streak_days": days,
		"msg": fmt.Sprintf("对话活跃上报成功（连续打卡 %d 天）", days),
	}
}

func (s *Service) fetchStreakDays(ctx context.Context, acc *core.Account) (int, bool) {
	payload, ok := s.getJSON(ctx, acc, "/activity/growth/streak", 10*time.Second)
	if !ok {
		return 0, false
	}
	data := asMap(payload["data"])
	streak := asMap(data["streak"])
	daysValue, present := streak["days"]
	if !present {
		return 0, false
	}
	return asInt(daysValue), true
}

// getJSON performs a GET and returns the decoded top-level object.
func (s *Service) getJSON(ctx context.Context, acc *core.Account, path string, timeout time.Duration) (map[string]any, bool) {
	res, err := s.doRequest(ctx, acc, http.MethodGet, s.chatBase(acc)+path, s.chatHeaders(acc), nil, timeout)
	if err != nil || res.Status < 200 || res.Status >= 300 {
		return nil, false
	}
	payload := parseObject(res.Body)
	if payload == nil {
		return nil, false
	}
	return payload, true
}

// ---------------------------------------------------------------------------
// Growth task specs / snapshot

type growthTaskSpec struct {
	Name        string
	Kind        string
	Target      int
	Reward      int
	Unforgeable bool
}

var growthTaskSpecs = map[string]growthTaskSpec{
	"create_canvas":                 {Name: "创建设计任务", Kind: "canvas", Target: 1, Reward: 300},
	"template_5":                    {Name: "使用模板任务", Kind: "template", Target: 5, Reward: 200},
	"expert_5":                      {Name: "使用专家任务", Kind: "expert", Target: 5, Reward: 200},
	"Expert_team_use_3":             {Name: "使用专家团队", Kind: "team", Target: 3, Reward: 150},
	"skill_1":                       {Name: "使用技能", Kind: "skill", Target: 1, Reward: 100},
	"automation_1":                  {Name: "创建自动化任务", Kind: "automation", Target: 1, Reward: 100},
	"playbook_prompt":               {Name: "使用剧本", Kind: "playbook", Target: 1, Reward: 100},
	"Expert_lighthouse":             {Name: "使用轻量云专家", Kind: "lighthouse", Target: 1, Reward: 100},
	"Buddy_App":                     {Name: "使用 Buddy 应用", Kind: "app", Target: 1, Reward: 100},
	"Buddy_App_QQ":                  {Name: "使用 Buddy 应用", Kind: "app", Target: 1, Reward: 100},
	"Hp_Appearance":                 {Name: "更换外观皮肤", Kind: "skin", Target: 1, Reward: 100},
	"chat_5":                        {Name: "发起对话", Kind: "chat", Target: 5, Reward: 100},
	"Model_chat_GLM5.2":             {Name: "使用 GLM-5.2 对话", Kind: "glmchat", Target: 1, Reward: 100},
	"black_cat":                     {Name: "夜猫子任务", Kind: "cat", Target: 3, Reward: 100, Unforgeable: true},
	"RichMeow_Chat":                 {Name: "与富猫对话", Kind: "chat", Target: 1, Reward: 100},
	"Library_read":                  {Name: "阅读资料库", Kind: "library", Target: 1, Reward: 100},
	"first_buddy":                   {Name: "领取一只 Buddy", Kind: "chat", Target: 1, Reward: 300},
	"WorkBuddy_Valorant":            {Name: "使用无畏契约专家", Kind: "expert", Target: 1, Reward: 100},
	"expert_use_maidehao":           {Name: "使用专家", Kind: "expert", Target: 1, Reward: 100},
	"expert_use_douyinyin":          {Name: "使用专家", Kind: "expert", Target: 1, Reward: 100},
	"expert_use_shangjia_xuanchuan": {Name: "使用专家", Kind: "expert", Target: 1, Reward: 100},
	"expert_use_bowangwang":         {Name: "使用专家", Kind: "expert", Target: 1, Reward: 100},
	"Sequential_Tasks_7":            {Name: "连续任务", Kind: "chat", Target: 7, Reward: 100},
	"wb_wechat_oa_subscribe_task":   {Name: "关注公众号", Unforgeable: true},
	"Expert_Philanthropy":           {Name: "公益专家", Unforgeable: true},
}

// fetchGrowthTasks ports fetch_growth_tasks.
func (s *Service) fetchGrowthTasks(ctx context.Context, acc *core.Account) []map[string]any {
	res, err := s.doRequest(ctx, acc, http.MethodGet, s.chatBase(acc)+"/v2/activity/growth/tasks", s.chatHeaders(acc), nil, 15*time.Second)
	if err != nil || res.Status < 200 || res.Status >= 300 {
		return []map[string]any{}
	}
	payload := parseObject(res.Body)
	data := asMap(payload["data"])
	rawTasks := asSlice(data["tasks"])
	out := make([]map[string]any, 0, len(rawTasks))
	for _, item := range rawTasks {
		task := asMap(item)
		if task == nil {
			continue
		}
		code := asStringVal(task["task_code"])
		if code == "" {
			continue
		}
		spec := growthTaskSpecs[code]
		name := asStringVal(task["title"])
		if name == "" {
			name = spec.Name
		}
		if name == "" {
			name = code
		}
		description := asStringVal(task["description"])
		if description == "" {
			description = asStringVal(task["task_desc"])
		}
		progress := asMap(task["progress"])
		current := asInt(progress["current"])
		target := asInt(progress["target"])
		if target <= 0 {
			target = spec.Target
		}
		if target <= 0 {
			target = 1
		}
		reward := asInt(task["reward_credit"])
		if reward == 0 {
			reward = spec.Reward
		}
		status := asStringVal(task["accept_status"])
		if status == "" {
			status = "not_accepted"
		}
		out = append(out, map[string]any{
			"task_code":     code,
			"name":          name,
			"description":   description,
			"jump_url":      asStringVal(task["jump_url"]),
			"status":        status,
			"task_type":     asStringVal(task["task_type"]),
			"current":       current,
			"target":        target,
			"reward_credit": reward,
			"reward_energy": asInt(task["reward_energy"]),
			"unforgeable":   spec.Unforgeable,
			"reason":        "",
		})
	}
	return out
}

// fetchGrowthSummary ports fetch_growth_summary. Every leg is best-effort.
func (s *Service) fetchGrowthSummary(ctx context.Context, acc *core.Account) map[string]any {
	out := map[string]any{
		"energy":      0,
		"streak_days": 0,
		"travel":      map[string]any{"state": "unknown"},
	}
	if payload, ok := s.getJSON(ctx, acc, "/v2/activity/growth/energy", 10*time.Second); ok {
		out["energy"] = asInt(asMap(payload["data"])["balance"])
	}
	if payload, ok := s.getJSON(ctx, acc, "/activity/growth/streak", 10*time.Second); ok {
		data := asMap(payload["data"])
		if data != nil {
			out["streak_days"] = asInt(asMap(data["streak"])["days"])
			if cards := asMap(data["makeup_cards"]); cards != nil {
				out["makeup_cards"] = asInt(cards["balance"])
			}
			if redemption := asMap(data["redemption_status"]); redemption != nil {
				out["redemption_status"] = redemption
				tierStatuses := make(map[string]string, 3)
				for _, tier := range []int{7, 14, 28} {
					key := fmt.Sprintf("%dd", tier)
					status := asStringVal(redemption[fmt.Sprintf("tier_%dd_status", tier)])
					if status == "" {
						status = "locked"
					}
					tierStatuses[key] = status
				}
				out["tier_statuses"] = tierStatuses
			}
		}
	}
	if payload, ok := s.getJSON(ctx, acc, "/activity/growth/lottery/summary", 10*time.Second); ok {
		out["lottery_chances"] = asInt(asMap(payload["data"])["chances"])
	}
	if payload, ok := s.getJSON(ctx, acc, "/activity/growth/buddy/travel/status", 10*time.Second); ok {
		if travel := asMap(payload["data"]); travel != nil {
			out["travel"] = travel
		}
	}
	return out
}

// GrowthSnapshot fetches tasks and summary concurrently (with a short cache
// mirroring the Python growth_snapshot TTL).
func (s *Service) GrowthSnapshot(ctx context.Context, acc *core.Account) ([]map[string]any, map[string]any) {
	if acc == nil {
		return []map[string]any{}, map[string]any{}
	}
	cacheKey := acc.UID + "|" + acc.Realm
	s.snapshotMu.Lock()
	entry, hit := s.snapshotCache[cacheKey]
	s.snapshotMu.Unlock()
	if hit && s.now().Sub(entry.at) < 15*time.Second {
		tasks, _ := entry.data["tasks"].([]map[string]any)
		summary, _ := entry.data["summary"].(map[string]any)
		return tasks, summary
	}

	var tasks []map[string]any
	var summary map[string]any
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		tasks = s.fetchGrowthTasks(ctx, acc)
	}()
	go func() {
		defer wg.Done()
		summary = s.fetchGrowthSummary(ctx, acc)
	}()
	wg.Wait()

	s.snapshotMu.Lock()
	s.snapshotCache[cacheKey] = snapshotEntry{
		at:   s.now(),
		data: map[string]any{"tasks": tasks, "summary": summary},
	}
	s.snapshotMu.Unlock()
	return tasks, summary
}

// ---------------------------------------------------------------------------
// Growth task actions

func (s *Service) acceptTasks(ctx context.Context, acc *core.Account, codes []string) map[string]any {
	out := map[string]any{
		"ok": true, "accepted": []string{}, "failed": []string{}, "msg": "", "reasons": []string{},
	}
	if len(codes) == 0 {
		return out
	}
	res, err := s.doRequest(ctx, acc, http.MethodPost,
		s.chatBase(acc)+"/v2/activity/growth/tasks/accept",
		s.chatHeaders(acc), map[string]any{"task_codes": codes}, 15*time.Second)
	if err != nil {
		out["ok"] = false
		out["msg"] = err.Error()
		out["failed"] = codes
		out["reasons"] = []string{err.Error()}
		return out
	}
	payload := parseObject(res.Body)
	if res.Status < 200 || res.Status >= 300 {
		msg := fmt.Sprintf("HTTP %d", res.Status)
		if payload != nil {
			if m := asStringVal(payload["msg"]); m != "" {
				msg += ": " + truncateRunes(m, 200)
			}
		}
		out["ok"] = false
		out["msg"] = msg
		out["failed"] = codes
		out["reasons"] = []string{msg}
		return out
	}
	if payload == nil || asInt(payload["code"]) != 0 {
		msg := "accept failed"
		if payload != nil {
			if m := asStringVal(payload["msg"]); m != "" {
				msg = m
			} else {
				msg = fmt.Sprintf("code=%d", asInt(payload["code"]))
			}
		}
		out["ok"] = false
		out["msg"] = msg
		out["failed"] = codes
		out["reasons"] = []string{msg}
		return out
	}
	data := asMap(payload["data"])
	accepted := make([]string, 0, len(codes))
	failed := make([]string, 0)
	reasons := make([]string, 0)
	seen := make(map[string]bool, len(codes))
	for _, item := range asSlice(data["results"]) {
		row := asMap(item)
		code := asStringVal(row["task_code"])
		status := asStringVal(row["status"])
		seen[code] = true
		switch status {
		case "accepted", "already_accepted":
			accepted = append(accepted, code)
		default:
			failed = append(failed, code)
			reason := asStringVal(row["message"])
			if reason == "" {
				reason = status
			}
			reasons = append(reasons, fmt.Sprintf("%s: %s", code, reason))
		}
	}
	for _, code := range codes {
		if !seen[code] {
			failed = append(failed, code)
		}
	}
	out["accepted"] = accepted
	out["failed"] = failed
	out["reasons"] = reasons
	if len(failed) > 0 {
		out["ok"] = false
	}
	return out
}

// ClaimTask ports claim_task, including the HTTP-400 web fallback.
func (s *Service) ClaimTask(ctx context.Context, acc *core.Account, code string) map[string]any {
	if code == "" {
		return map[string]any{"ok": false, "credit": 0, "energy": 0, "msg": "缺少任务代码"}
	}
	target := s.chatBase(acc) + "/activity/growth/tasks/" + code + "/claim"
	res, err := s.doRequest(ctx, acc, http.MethodPost, target, s.chatHeaders(acc), map[string]any{}, 15*time.Second)
	if err != nil {
		return map[string]any{"ok": false, "credit": 0, "energy": 0, "msg": err.Error()}
	}
	payload := parseObject(res.Body)
	if res.Status < 200 || res.Status >= 300 {
		if res.Status == http.StatusBadRequest {
			return s.claimTaskWeb(ctx, acc, code)
		}
		msg := fmt.Sprintf("HTTP %d", res.Status)
		if payload != nil {
			if m := asStringVal(payload["msg"]); m != "" {
				msg = m
			}
		}
		return map[string]any{"ok": false, "credit": 0, "energy": 0, "msg": msg}
	}
	if payload != nil && asInt(payload["code"]) == 0 {
		data := asMap(payload["data"])
		return map[string]any{
			"ok": true, "credit": asInt(data["credit"]), "energy": asInt(data["energy"]),
		}
	}
	msg := "领取失败"
	if payload != nil {
		if m := asStringVal(payload["msg"]); m != "" {
			msg = m
		} else if value, ok := payload["code"]; ok {
			msg = fmt.Sprintf("code=%v", value)
		}
	}
	return map[string]any{"ok": false, "credit": 0, "energy": 0, "msg": msg}
}

func (s *Service) claimTaskWeb(ctx context.Context, acc *core.Account, code string) map[string]any {
	target := s.webBase + "/activity/growth/tasks/" + code + "/claim"
	res, err := s.doRequest(ctx, acc, http.MethodPost, target, s.webHeaders(acc), map[string]any{}, 15*time.Second)
	if err != nil {
		return map[string]any{"ok": false, "credit": 0, "energy": 0, "msg": err.Error()}
	}
	payload := parseObject(res.Body)
	if res.Status >= 200 && res.Status < 300 && payload != nil && asInt(payload["code"]) == 0 {
		data := asMap(payload["data"])
		return map[string]any{
			"ok": true, "credit": asInt(data["credit"]), "energy": asInt(data["energy"]),
		}
	}
	msg := fmt.Sprintf("HTTP %d", res.Status)
	if payload != nil {
		if m := asStringVal(payload["msg"]); m != "" {
			msg = m
		}
	}
	return map[string]any{"ok": false, "credit": 0, "energy": 0, "msg": msg}
}

// buildEvents builds the event payload(s) for one kind of growth task.
func buildEvents(acc *core.Account, kind string, idx int, now time.Time) []map[string]any {
	stamp := now.UnixMilli()
	conversationID := fmt.Sprintf("wb-task-%d-%d", stamp, idx)
	requestID := conversationID + "-req"
	uid := acc.UID

	base := map[string]any{
		"timestamp":      stamp,
		"conversationId": conversationID,
		"requestId":      requestID,
		"userId":         uid,
	}

	switch kind {
	case "canvas":
		return []map[string]any{{
			"eventCode": "wbx_design_canvas_task_create", "timestamp": stamp, "reportDelay": 0,
			"conversationId": conversationID, "requestId": requestID, "source": "summon_keyword",
			"isCustomModel": false, "name": "", "inputLength": 12,
			"id": fmt.Sprintf("wbx-canvas-%d", stamp), "cost": 0, "isSuccessful": true, "userId": uid,
		}}
	case "template":
		event := cloneMap(base)
		event["eventCode"] = "agent_task_created_with_template"
		event["isCustomModel"] = true
		event["id"] = strconv.Itoa(idx)
		event["name"] = "幻灯片"
		return []map[string]any{event}
	case "expert", "team", "lighthouse":
		name := "内容创作专家"
		expertID := "ex_2cvvUZQhDyeJ"
		expertType := "agent"
		switch kind {
		case "team":
			name = "运维专家团队"
			expertID = "CloudOpsTeam"
			expertType = "team"
		case "lighthouse":
			name = "腾讯轻量云专家"
			expertID = "ex_2cvvUZQhDyeJ"
		}
		event := cloneMap(base)
		event["eventCode"] = "expert_actual_use"
		event["mode"] = "CLOUD"
		event["id"] = expertID
		event["name"] = name
		event["expertTitle"] = name
		event["type"] = "02-Engineering"
		event["expertType"] = expertType
		event["source"] = "builtin"
		event["version"] = "1.0.2"
		event["cost"] = 0
		event["characterCount"] = 12
		event["messageId"] = requestID
		event["requestModelId"] = "deepseek-v4-flash"
		event["requestModelName"] = "DeepSeek V4 Flash"
		return []map[string]any{event}
	case "skill":
		return []map[string]any{{
			"eventCode": "skill_info", "timestamp": stamp, "reportDelay": 0,
			"skillId": "skill_2096525080079265792", "name": "pptx", "userId": uid,
		}}
	case "automation":
		event := cloneMap(base)
		event["eventCode"] = "automated_task_create_suc"
		event["name"] = "每周工作整理"
		event["type"] = "cron"
		event["source"] = "manually"
		event["modelId"] = "deepseek-v4-flash"
		event["modelIsThinking"] = false
		event["schedule"] = map[string]any{
			"type": "recurring", "rrule": "FREQ=WEEKLY;BYDAY=FR;BYHOUR=9;BYMINUTE=0",
		}
		event["prompt"] = "每周五自动整理本周工作"
		return []map[string]any{event}
	case "library":
		return []map[string]any{{
			"eventCode": "web_element_click",
			"pageURL":   "https://www.workbuddy.cn/space/d/o0KWYeynteVv06UnAZqIFm",
			"elementId": "library_doc_intro_click", "elementName": "WorkBuddy资料库介绍",
			"os": "Win32", "arch": "", "osVersion": "10.0", "userAgent": "Mozilla/5.0", "userId": uid,
		}}
	case "playbook":
		first := cloneMap(base)
		first["eventCode"] = "playbook_cta_click"
		first["id"] = "worker-ledger-freedom-dashboard"
		first["name"] = "打工人小账本"
		first["type"] = "document"
		first["categoryId"] = ""
		first["categoryName"] = ""
		first["source"] = "discover"
		first["position"] = 0
		second := cloneMap(base)
		second["eventCode"] = "playbook_prompt_send"
		second["timestamp"] = stamp + 50
		second["promptLength"] = 30
		second["isOfficial"] = 1
		second["skills"] = ""
		second["skillNames"] = ""
		second["messageId"] = requestID
		return []map[string]any{first, second}
	case "skin":
		return []map[string]any{{
			"eventCode": "appearance_skin_apply", "timestamp": stamp, "action": "apply",
			"source": "settings_close", "id": "theme-tkmw7j", "vipLevel": "free",
			"series": "craft", "type": "unknown", "name": "和平精英激战金秋", "userId": uid,
		}}
	case "glmchat", "cat":
		event := cloneMap(base)
		event["eventCode"] = "chat_request_send"
		event["reportDelay"] = 0
		event["mode"] = "night"
		if kind == "glmchat" {
			event["mode"] = "craft"
		}
		event["inputLength"] = 12
		event["requestModelId"] = "glm-5.2"
		event["requestModelName"] = "GLM-5.2"
		event["isPlan"] = false
		event["agentName"] = "default"
		event["agentType"] = "conversation"
		return []map[string]any{event}
	default:
		event := cloneMap(base)
		event["eventCode"] = "chat_request_send"
		event["reportDelay"] = 0
		event["mode"] = "craft"
		event["inputLength"] = 12
		event["requestModelId"] = "deepseek-v4-flash"
		event["requestModelName"] = "DeepSeek V4 Flash"
		event["isPlan"] = false
		event["agentName"] = "default"
		event["agentType"] = "conversation"
		return []map[string]any{event}
	}
}

func cloneMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src)+8)
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

// reportEvents posts an event array to /v2/report and reports code==0.
func (s *Service) reportEvents(ctx context.Context, acc *core.Account, events []map[string]any) bool {
	res, err := s.doRequest(ctx, acc, http.MethodPost, s.chatBase(acc)+"/v2/report", s.chatHeaders(acc), events, 15*time.Second)
	if err != nil || res.Status < 200 || res.Status >= 300 {
		return false
	}
	payload := parseObject(res.Body)
	return payload != nil && asInt(payload["code"]) == 0
}

// ---------------------------------------------------------------------------
// Cat travel

func (s *Service) doCatTravel(ctx context.Context, acc *core.Account) map[string]any {
	payload, ok := s.getJSON(ctx, acc, "/activity/growth/buddy/travel/status", 10*time.Second)
	if !ok {
		return map[string]any{"ok": false, "msg": "查询旅行状态失败"}
	}
	data := asMap(payload["data"])
	state := asStringVal(data["state"])
	switch state {
	case "arrived":
		res, err := s.doRequest(ctx, acc, http.MethodPost,
			s.chatBase(acc)+"/activity/growth/buddy/travel/claim", s.chatHeaders(acc), map[string]any{}, 10*time.Second)
		if err != nil {
			return map[string]any{"ok": false, "msg": "领奖失败: " + err.Error()}
		}
		claimPayload := parseObject(res.Body)
		if res.Status < 200 || res.Status >= 300 || claimPayload == nil || asInt(claimPayload["code"]) != 0 {
			return map[string]any{"ok": false, "msg": "领奖失败"}
		}
		credit := asInt(asMap(claimPayload["data"])["reward_credit"])
		return map[string]any{
			"ok": true, "action": "claim", "credit": credit,
			"msg": fmt.Sprintf("旅行归来领奖成功！获得 %d 积分", credit),
		}
	case "idle":
		if asBool(data["daily_limit_reached"]) {
			return map[string]any{"ok": true, "action": "idle", "msg": "猫猫今日已完成旅行，明日 00:00 刷新"}
		}
		locationID := 1
		locationName := ""
		if cfgPayload, ok := s.getJSON(ctx, acc, "/activity/growth/buddy/travel/config", 10*time.Second); ok {
			locations := asSlice(asMap(cfgPayload["data"])["locations"])
			if len(locations) > 0 {
				loc := asMap(locations[0])
				if id := asInt(loc["id"]); id > 0 {
					locationID = id
				}
				locationName = asStringVal(loc["name"])
			}
		}
		departBody := map[string]any{"location_id": locationID}
		res, err := s.doRequest(ctx, acc, http.MethodPost,
			s.chatBase(acc)+"/activity/growth/buddy/travel/depart", s.chatHeaders(acc), departBody, 10*time.Second)
		if err != nil {
			return map[string]any{"ok": false, "msg": "派出旅行失败: " + err.Error()}
		}
		departPayload := parseObject(res.Body)
		detail := ""
		if departPayload != nil {
			detail = asStringVal(departPayload["msg"])
		}
		if res.Status < 200 || res.Status >= 300 || departPayload == nil || asInt(departPayload["code"]) != 0 {
			if strings.Contains(strings.ToLower(detail), "no active buddy") {
				s.ensureBuddy(ctx, acc)
				return map[string]any{"ok": false, "action": "depart", "msg": "还没有 Buddy：需先完成并领取「领取一只 Buddy」任务（新建任务并发起对话）"}
			}
			msg := "派出旅行失败"
			if detail != "" {
				msg += ": " + detail
			}
			return map[string]any{"ok": false, "action": "depart", "msg": msg}
		}
		if got := asMap(departPayload["data"]); got != nil {
			if location := asMap(got["location"]); location != nil && asStringVal(location["name"]) != "" {
				locationName = asStringVal(location["name"])
			}
		}
		return map[string]any{
			"ok": true, "action": "depart",
			"msg": fmt.Sprintf("猫猫已出发前往「%s」，预计数小时后归来！", locationName),
		}
	case "traveling":
		return map[string]any{"ok": true, "action": "traveling", "msg": "猫猫正在旅行途中，请稍后再来查看！"}
	default:
		return map[string]any{"ok": true, "action": state, "msg": "当前状态: " + state}
	}
}

// DoCatTravel is the exported entry used by POST /tasks/travel.
func (s *Service) DoCatTravel(ctx context.Context, acc *core.Account) map[string]any {
	return s.doCatTravel(ctx, acc)
}

// ensureBuddy does a best-effort buddy creation: accept first_buddy, report a
// chat event and attempt to claim it.
func (s *Service) ensureBuddy(ctx context.Context, acc *core.Account) {
	_ = s.acceptTasks(ctx, acc, []string{"first_buddy"})
	s.reportEvents(ctx, acc, buildEvents(acc, "chat", 0, s.now()))
	_ = s.ClaimTask(ctx, acc, "first_buddy")
}

// ---------------------------------------------------------------------------
// Growth task runner

func (s *Service) progressOne(ctx context.Context, acc *core.Account, task map[string]any, logs *[]string, claim bool) int {
	code := asStringVal(task["task_code"])
	kind := asStringVal(task["task_type"])
	spec, known := growthTaskSpecs[code]
	if known && spec.Kind != "" {
		kind = spec.Kind
	}
	current := asInt(task["current"])
	target := asInt(task["target"])
	if target < 1 {
		target = 1
	}
	status := asStringVal(task["status"])
	name := asStringVal(task["name"])
	if name == "" {
		name = code
	}
	reward := asInt(task["reward_credit"])
	if reward == 0 {
		reward = spec.Reward
	}

	remaining := target - current
	if remaining < 0 {
		remaining = 0
	}
	// A task that is still uncapped needs at least one event per visit so the
	// upstream sees fresh activity even when it does not report progress.
	if remaining == 0 && (status == "not_accepted" || status == "accepted" || status == "in_progress" || status == "") {
		remaining = 1
	}
	sent := 0
	for i := 0; i < remaining; i++ {
		if !s.reportEvents(ctx, acc, buildEvents(acc, kind, i, s.now())) {
			break
		}
		sent++
	}
	*logs = append(*logs, fmt.Sprintf("  · %s：上报 %d 次（%d/%d）", name, sent, current, target))

	earned := 0
	claimable := status == "completed" || status == "claimable" || status == "finished" || current+sent >= target
	if claim && claimable {
		result := s.ClaimTask(ctx, acc, code)
		if asBool(result["ok"]) {
			credit := asInt(result["credit"])
			if credit > 0 {
				earned = credit
				*logs = append(*logs, fmt.Sprintf("    ✓ 领取 %s：+%d 积分", name, credit))
			}
		} else if msg := asStringVal(result["msg"]); msg != "" {
			*logs = append(*logs, fmt.Sprintf("    ✗ 领取 %s 失败：%s", name, msg))
		}
	}
	if earned == 0 {
		earned = 0
		_ = reward
	}
	return earned
}

// RunGrowthTasks is the Go port of run_growth_tasks. It reports synthetic
// client events to advance progress, accepts available tasks and claims
// completed ones. The original's mini-program / desktop-specific chains are
// represented only through their event kinds.
func (s *Service) RunGrowthTasks(ctx context.Context, acc *core.Account, claim bool) map[string]any {
	logs := make([]string, 0, 16)
	if acc == nil || acc.Realm != "cn" {
		return map[string]any{"ok": false, "msg": "国际版不适用国内成长任务中心", "logs": []string{}}
	}
	nickname := acc.Nickname
	if nickname == "" {
		nickname = truncateRunes(acc.UID, 8)
	}
	logs = append(logs, fmt.Sprintf("开始为账号 %s 运行成长任务自动化...", nickname))

	tasks := s.fetchGrowthTasks(ctx, acc)
	if len(tasks) == 0 {
		return map[string]any{
			"ok": false, "logs": append(logs, "未能获取到任务清单，请检查网络或账号状态"), "earned_credit": 0,
		}
	}

	total := 0
	// Step 0: automatic tasks progress without being accepted.
	for _, task := range tasks {
		if asStringVal(task["task_type"]) == "auto" {
			total += s.progressOne(ctx, acc, task, &logs, claim)
		}
	}
	// Step 1: accept tasks that are still not accepted.
	toAccept := make([]string, 0)
	for _, task := range tasks {
		status := asStringVal(task["status"])
		kind := asStringVal(task["task_type"])
		if asBool(task["unforgeable"]) || kind == "auto" {
			continue
		}
		if status == "not_accepted" || status == "" {
			toAccept = append(toAccept, asStringVal(task["task_code"]))
		}
	}
	if len(toAccept) > 0 {
		result := s.acceptTasks(ctx, acc, toAccept)
		if accepted, ok := result["accepted"].([]string); ok && len(accepted) > 0 {
			logs = append(logs, fmt.Sprintf("已接取 %d 个任务", len(accepted)))
		}
		tasks = s.fetchGrowthTasks(ctx, acc)
	}
	// Step 2: advance the rest.
	for _, task := range tasks {
		if asStringVal(task["task_type"]) == "auto" {
			continue
		}
		total += s.progressOne(ctx, acc, task, &logs, claim)
	}
	// Step 3: cat travel.
	if travel := s.doCatTravel(ctx, acc); travel != nil {
		if msg := asStringVal(travel["msg"]); msg != "" {
			logs = append(logs, "猫猫旅行："+msg)
		}
	}
	logs = append(logs, fmt.Sprintf("成长任务执行完成，本次新增积分: +%d", total))
	return map[string]any{"ok": true, "logs": logs, "earned_credit": total}
}

// ---------------------------------------------------------------------------
// Streak bonus

// RunStreakBonus ports run_streak_bonus (makeup card, gift claims, tier
// redemption and lottery draws).
func (s *Service) RunStreakBonus(ctx context.Context, acc *core.Account) map[string]any {
	if acc == nil || acc.Realm != "cn" {
		return map[string]any{"ok": false, "msg": "连登管家仅限国内版账号"}
	}
	logs := make([]string, 0, 8)
	now := s.now().In(time.Local)
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")

	if payload, ok := s.getJSON(ctx, acc, "/activity/growth/heatmap", 10*time.Second); ok {
		data := asMap(payload["data"])
		for _, cellValue := range asSlice(data["cells"]) {
			cell := asMap(cellValue)
			if asStringVal(cell["date"]) != yesterday {
				continue
			}
			if asInt(cell["score"]) == 0 {
				if streak, ok := s.getJSON(ctx, acc, "/activity/growth/streak", 10*time.Second); ok {
					cards := asMap(asMap(streak["data"])["makeup_cards"])
					if asInt(cards["balance"]) > 0 {
						useRes, err := s.doRequest(ctx, acc, http.MethodPost,
							s.chatBase(acc)+"/activity/growth/makeup-cards/use",
							s.chatHeaders(acc), map[string]any{"target_date": yesterday}, 10*time.Second)
						if err == nil && useRes.Status >= 200 && useRes.Status < 300 {
							if usePayload := parseObject(useRes.Body); usePayload != nil && asInt(usePayload["code"]) == 0 {
								logs = append(logs, "已消耗 1 张补签卡补签昨日 ("+yesterday+")")
							}
						}
					}
				}
			}
			break
		}
	}

	for _, gift := range []struct {
		path string
		name string
	}{
		{"/billing/meter/claim-gift", "新手礼包"},
		{"/billing/meter/claim-compensation", "活动补偿"},
	} {
		res, err := s.doRequest(ctx, acc, http.MethodPost, s.billingBase(acc)+gift.path, s.billingHeaders(acc), map[string]any{}, 15*time.Second)
		if err != nil || res.Status < 200 || res.Status >= 300 {
			continue
		}
		payload := parseObject(res.Body)
		if payload != nil && asInt(payload["code"]) == 0 {
			credit := asInt(asMap(payload["data"])["credit"])
			if credit > 0 {
				logs = append(logs, fmt.Sprintf("领取%s +%d积分", gift.name, credit))
			}
		}
	}

	if payload, ok := s.getJSON(ctx, acc, "/activity/growth/streak", 10*time.Second); ok {
		redemption := asMap(asMap(payload["data"])["redemption_status"])
		for _, tierValue := range asSlice(redemption["tiers"]) {
			tier := asInt(tierValue)
			status := asStringVal(redemption[fmt.Sprintf("tier_%dd_status", tier)])
			if status == "" || status == "locked" || status == "claimed" {
				continue
			}
			res, err := s.doRequest(ctx, acc, http.MethodPost,
				s.chatBase(acc)+"/activity/growth/redeem", s.chatHeaders(acc),
				map[string]any{"tier": tier, "client_token": netx.UUID7()}, 15*time.Second)
			if err != nil || res.Status < 200 || res.Status >= 300 {
				continue
			}
			redeemPayload := parseObject(res.Body)
			if redeemPayload != nil && asInt(redeemPayload["code"]) == 0 {
				logs = append(logs, fmt.Sprintf("成功兑换连登 %d 档位", tier))
			}
		}
	}

	if payload, ok := s.getJSON(ctx, acc, "/activity/growth/lottery/summary", 10*time.Second); ok {
		chances := asInt(asMap(payload["data"])["chances"])
		done := 0
		for i := 0; i < chances; i++ {
			res, err := s.doRequest(ctx, acc, http.MethodPost,
				s.chatBase(acc)+"/activity/growth/lottery/draw", s.chatHeaders(acc),
				map[string]any{"client_token": netx.UUID7()}, 15*time.Second)
			if err != nil || res.Status < 200 || res.Status >= 300 {
				break
			}
			drawPayload := parseObject(res.Body)
			if drawPayload == nil || asInt(drawPayload["code"]) != 0 {
				break
			}
			done++
			time.Sleep(time.Second)
		}
		if done > 0 {
			logs = append(logs, fmt.Sprintf("完成成长抽奖 %d 次", done))
		}
	}

	msg := strings.Join(logs, "; ")
	if msg == "" {
		msg = "连登状态正常（无需兑换/无抽奖次数）"
	}
	return map[string]any{"ok": true, "logs": logs, "msg": msg}
}
