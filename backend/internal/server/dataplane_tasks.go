package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/tasks"
)

// ---------------------------------------------------------------------------
// Service lifecycle
// ---------------------------------------------------------------------------

var (
	tasksSvcMu sync.Mutex
	tasksSvcs  = map[*DataPlane]*tasks.Service{}
)

// tasksService returns the tasks Service for this DataPlane, lazily creating
// and starting its scheduler on first use.
func (d *DataPlane) tasksService() *tasks.Service {
	tasksSvcMu.Lock()
	defer tasksSvcMu.Unlock()
	if svc := tasksSvcs[d]; svc != nil {
		return svc
	}
	accountsDir, usageDir := "", ""
	if d.cfg != nil {
		accountsDir = d.cfg.AccountsDir
		usageDir = d.cfg.UsageDir
	}
	nowFunc := d.now
	if nowFunc == nil {
		nowFunc = time.Now
	}
	svc := tasks.New(tasks.Options{
		AccountsDir: accountsDir,
		UsageDir:    usageDir,
		Pool:        d.pool,
		Settings:    d.settings,
		Registry:    d.registry,
		Logger:      d.logger,
		Now:         nowFunc,
	})
	svc.Start()
	tasksSvcs[d] = svc
	return svc
}

// tasksInit eagerly starts this DataPlane's scheduler. Optional: the service
// and its scheduler are also started lazily by the first tasks route call.
func tasksInit(d *DataPlane) *tasks.Service {
	if d == nil {
		return nil
	}
	return d.tasksService()
}

// tasksClose stops the scheduler goroutine and releases the service. The
// lead calls this from DataPlane.Close.
func tasksClose(d *DataPlane) {
	tasksSvcMu.Lock()
	svc := tasksSvcs[d]
	delete(tasksSvcs, d)
	tasksSvcMu.Unlock()
	if svc != nil {
		svc.Close()
	}
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

// tasksRoute handles the tasks/activity/scheduler/account-activity routes.
// It reports true whenever the path belongs to this module (including 401,
// 404 and wrong-method responses).
func (d *DataPlane) tasksRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	known := path == "/tasks" || strings.HasPrefix(path, "/tasks/") ||
		path == "/scheduler" || strings.HasPrefix(path, "/scheduler/") ||
		path == "/activity/history" ||
		path == "/accounts/checkin" ||
		path == "/accounts/daily-chat" ||
		path == "/accounts/daily-chat-web"
	if !known {
		return false
	}

	// Gateway already enforces panel auth for these prefixes; double-check so a
	// direct call (tests / alternate wiring) cannot bypass it.
	if d.sessions != nil && !d.sessions.Valid(panelToken(r)) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return true
	}

	switch path {
	case "/activity/history":
		if r.Method != http.MethodGet {
			tasksNotFound(w)
			return true
		}
		d.handleActivityHistory(w, r)
	case "/tasks":
		if r.Method != http.MethodGet {
			tasksNotFound(w)
			return true
		}
		d.handleTasksGet(w, r)
	case "/scheduler":
		if r.Method != http.MethodGet {
			tasksNotFound(w)
			return true
		}
		writeJSON(w, http.StatusOK, d.tasksService().Scheduler().Status())
	case "/tasks/run":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleTasksRun(w, r)
	case "/tasks/claim":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleTasksClaim(w, r)
	case "/tasks/travel":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleTasksTravel(w, r)
	case "/tasks/streak-bonus":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleTasksStreakBonus(w, r)
	case "/scheduler/trigger":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		// Python 的 do_POST 会先解析所有管理路由的 JSON 体，格式坏了给 400。
		if _, ok := readTasksPayload(w, r); !ok {
			return true
		}
		writeJSON(w, http.StatusOK, d.tasksService().Scheduler().TriggerNow())
	case "/scheduler/toggle":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		if _, ok := readTasksPayload(w, r); !ok {
			return true
		}
		writeJSON(w, http.StatusOK, d.tasksService().Scheduler().Toggle())
	case "/accounts/checkin":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleAccountsCheckin(w, r)
	case "/accounts/daily-chat":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleAccountsDailyChat(w, r)
	case "/accounts/daily-chat-web":
		if r.Method != http.MethodPost {
			tasksNotFound(w)
			return true
		}
		d.handleAccountsDailyChatWeb(w, r)
	default:
		tasksNotFound(w)
	}
	return true
}

func tasksNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
}

// ---------------------------------------------------------------------------
// Payload helpers

// readTasksPayload decodes an optional JSON object body. It returns ok=false
// after writing a 400 response when the body is malformed.
func readTasksPayload(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	payload := map[string]any{}
	if r.Body == nil || r.ContentLength == 0 {
		return payload, true
	}
	if err := decodeJSON(r, &payload); err != nil {
		if errors.Is(err, io.EOF) {
			return payload, true
		}
		writeError(w, http.StatusBadRequest, "expected a JSON object", "invalid_request_error")
		return nil, false
	}
	if payload == nil {
		payload = map[string]any{}
	}
	return payload, true
}

func payloadString(payload map[string]any, key string) string {
	value, ok := payload[key]
	if !ok || value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	}
	return ""
}

func payloadBool(payload map[string]any, key string, fallback bool) bool {
	value, ok := payload[key]
	if !ok {
		return fallback
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v != "" && v != "false" && v != "0"
	case json.Number:
		return v.String() != "0"
	}
	return fallback
}

// payloadUIDs reads the optional `uids` array. present is true when the key
// exists (an empty array means "no accounts", not "all accounts").
func payloadUIDs(payload map[string]any) (uids []string, present bool) {
	value, ok := payload["uids"]
	if !ok {
		return nil, false
	}
	items, ok := value.([]any)
	if !ok {
		return nil, true
	}
	uids = make([]string, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case string:
			if v != "" {
				uids = append(uids, v)
			}
		case json.Number:
			uids = append(uids, v.String())
		}
	}
	return uids, true
}

func tasksNickname(acc *core.Account) string {
	nickname := strings.TrimSpace(acc.Nickname)
	if nickname == "" {
		nickname = accountsFirstRunes(acc.UID, 8)
	}
	return nickname
}

// tasksAccountViews mirrors Python account_views() for the `accounts` field of
// the check-in/daily-chat responses.
func (d *DataPlane) tasksAccountViews() []map[string]any {
	views := make([]map[string]any, 0)
	if d.pool == nil {
		return views
	}
	for _, acc := range d.pool.Accounts() {
		views = append(views, d.accountPublicView(acc))
	}
	return views
}

func withResultIdentity(acc *core.Account, result map[string]any) map[string]any {
	entry := make(map[string]any, len(result)+2)
	for key, value := range result {
		entry[key] = value
	}
	entry["uid"] = acc.UID
	entry["nickname"] = acc.Nickname
	return entry
}

// ---------------------------------------------------------------------------
// GET /activity/history

func (d *DataPlane) handleActivityHistory(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page, err := d.tasksService().Activity().Query(tasks.ActivityQuery{
		Range:  query.Get("range"),
		UID:    query.Get("uid"),
		Task:   query.Get("task"),
		Result: query.Get("result"),
		Limit:  query.Get("limit"),
	})
	if err != nil {
		if errors.Is(err, tasks.ErrInvalidActivityQuery) {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error(), "server_error")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// ---------------------------------------------------------------------------
// GET /tasks

func (d *DataPlane) handleTasksGet(w http.ResponseWriter, r *http.Request) {
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"tasks": []any{}, "summary": map[string]any{}, "accounts": []any{},
			"msg": "未找到参与任务的国内版账号",
		})
		return
	}
	svc := d.tasksService()
	cnAccounts := svc.TaskAccounts("cn")
	if len(cnAccounts) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"tasks": []any{}, "summary": map[string]any{}, "accounts": []any{},
			"msg": "未找到参与任务的国内版账号",
		})
		return
	}

	var target *core.Account
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	if uid != "" && uid != "all" {
		if acc := d.pool.Get(uid); acc != nil && acc.Realm == "cn" {
			target = acc
		}
	}
	if target == nil {
		target = cnAccounts[0]
	}

	taskList, summary := svc.GrowthSnapshot(r.Context(), target)
	accounts := make([]map[string]any, 0, len(cnAccounts))
	for _, acc := range cnAccounts {
		accounts = append(accounts, map[string]any{
			"uid": acc.UID, "nickname": tasksNickname(acc),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tasks":    taskList,
		"summary":  summary,
		"account":  d.accountPublicView(target),
		"accounts": accounts,
	})
}

// ---------------------------------------------------------------------------
// POST /tasks/run

func (d *DataPlane) handleTasksRun(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "账号池不可用"})
		return
	}
	svc := d.tasksService()
	uid := strings.TrimSpace(payloadString(payload, "uid"))

	var targets []*core.Account
	if uid != "" && uid != "all" {
		target := d.pool.Get(uid)
		if target == nil || target.Realm != "cn" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到指定的国内版账号"})
			return
		}
		targets = []*core.Account{target}
	} else {
		targets = svc.TaskAccounts("cn")
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到参与任务的国内版账号"})
		return
	}

	claim := payloadBool(payload, "claim", true)
	combined := make([]string, 0, len(targets)*8)
	totalCredit := 0
	for i, acc := range targets {
		nick := tasksNickname(acc)
		combined = append(combined, "====== 正在为账号 ["+nick+" ("+acc.UID+")] 执行全自动成长任务 ("+
			strconv.Itoa(i+1)+"/"+strconv.Itoa(len(targets))+") ======")
		result := svc.RunGrowthTasks(r.Context(), acc, claim)
		totalCredit += intFromAny(result["earned_credit"])
		if logs, ok := result["logs"].([]string); ok {
			for _, line := range logs {
				combined = append(combined, "  "+line)
			}
		}
	}
	combined = append(combined, "====== 全部 "+strconv.Itoa(len(targets))+
		" 个账号任务执行完毕，累计新增积分: +"+strconv.Itoa(totalCredit)+" ======")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"credit_added":   totalCredit,
		"logs":           combined,
		"accounts_count": len(targets),
	})
}

func intFromAny(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	}
	return 0
}

// ---------------------------------------------------------------------------
// POST /tasks/claim

func (d *DataPlane) handleTasksClaim(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "账号池不可用"})
		return
	}
	uid := strings.TrimSpace(payloadString(payload, "uid"))
	code := strings.TrimSpace(payloadString(payload, "code"))
	if uid == "" || uid == "all" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "请先选择一个国内版账号"})
		return
	}
	if code == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "缺少任务代码"})
		return
	}
	target := d.pool.Get(uid)
	if target == nil || target.Realm != "cn" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到指定的国内版账号"})
		return
	}
	result := d.tasksService().ClaimTask(r.Context(), target, code)
	success := result["ok"] == true
	message := ""
	if value, ok := result["msg"].(string); ok {
		message = value
	}
	if message == "" {
		if success {
			message = "领取成功"
		} else {
			message = "领取失败"
		}
	}
	credit := 0
	if value, ok := result["credit"]; ok {
		credit = intFromAny(value)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": success, "msg": message, "credit": credit,
	})
}

// ---------------------------------------------------------------------------
// POST /tasks/travel

func (d *DataPlane) handleTasksTravel(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "账号池不可用"})
		return
	}
	svc := d.tasksService()
	uid := strings.TrimSpace(payloadString(payload, "uid"))

	var targets []*core.Account
	if uid != "" && uid != "all" {
		target := d.pool.Get(uid)
		if target == nil || target.Realm != "cn" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到指定的国内版账号"})
			return
		}
		targets = []*core.Account{target}
	} else {
		targets = svc.TaskAccounts("cn")
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到参与任务的国内版账号"})
		return
	}

	results := make([]map[string]any, 0, len(targets))
	lines := make([]string, 0, len(targets))
	for _, acc := range targets {
		nick := tasksNickname(acc)
		res := svc.DoCatTravel(r.Context(), acc)
		credit := intFromAny(res["credit"])
		msg, _ := res["msg"].(string)
		results = append(results, map[string]any{
			"uid": acc.UID, "nickname": nick,
			"action": res["action"], "msg": msg, "reward_credit": credit,
		})
		lines = append(lines, nick+": "+msg)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "results": results, "msg": strings.Join(lines, "\n"),
		"accounts_count": len(targets),
	})
}

// ---------------------------------------------------------------------------
// POST /tasks/streak-bonus

func (d *DataPlane) handleTasksStreakBonus(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "账号池不可用"})
		return
	}
	svc := d.tasksService()
	uid := strings.TrimSpace(payloadString(payload, "uid"))

	var targets []*core.Account
	if uid != "" && uid != "all" {
		target := d.pool.Get(uid)
		if target == nil || target.Realm != "cn" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到指定的国内版账号"})
			return
		}
		targets = []*core.Account{target}
	} else {
		targets = svc.TaskAccounts("cn")
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "未找到参与任务的国内版账号"})
		return
	}

	lines := make([]string, 0, len(targets))
	for _, acc := range targets {
		res := svc.RunStreakBonus(r.Context(), acc)
		message, _ := res["msg"].(string)
		lines = append(lines, tasksNickname(acc)+": "+message)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "msg": strings.Join(lines, "\n")})
}

// ---------------------------------------------------------------------------
// POST /accounts/checkin

func (d *DataPlane) handleAccountsCheckin(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	svc := d.tasksService()
	uid := strings.TrimSpace(payloadString(payload, "uid"))

	var targets []*core.Account
	if d.pool != nil {
		if uid != "" {
			if acc := d.pool.Get(uid); acc != nil {
				targets = []*core.Account{acc}
			}
		} else {
			targets = svc.TaskAccounts("cn")
		}
	}
	results := make([]map[string]any, 0, len(targets))
	for _, acc := range targets {
		res := svc.Checkin(r.Context(), acc, tasks.TriggerManual)
		results = append(results, withResultIdentity(acc, res))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results, "accounts": d.tasksAccountViews(),
	})
}

// ---------------------------------------------------------------------------
// POST /accounts/daily-chat

func (d *DataPlane) handleAccountsDailyChat(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	svc := d.tasksService()
	uid := strings.TrimSpace(payloadString(payload, "uid"))
	uids, hasUIDs := payloadUIDs(payload)

	var targets []*core.Account
	if uid != "" {
		if d.pool != nil {
			if acc := d.pool.Get(uid); acc != nil {
				targets = []*core.Account{acc}
			}
		}
	} else if hasUIDs {
		wanted := make(map[string]bool, len(uids))
		for _, item := range uids {
			wanted[item] = true
		}
		if d.pool != nil {
			for _, acc := range d.pool.Accounts() {
				if acc.Realm == "intl" && acc.TasksEnabled && wanted[acc.UID] {
					targets = append(targets, acc)
				}
			}
		}
	} else {
		targets = svc.TaskAccounts("intl")
	}

	results := make([]map[string]any, 0, len(targets))
	for _, acc := range targets {
		res := svc.DailyChat(r.Context(), acc, tasks.TriggerManual)
		results = append(results, withResultIdentity(acc, res))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results, "accounts": d.tasksAccountViews(),
	})
}

// ---------------------------------------------------------------------------
// POST /accounts/daily-chat-web

func (d *DataPlane) handleAccountsDailyChatWeb(w http.ResponseWriter, r *http.Request) {
	payload, ok := readTasksPayload(w, r)
	if !ok {
		return
	}
	svc := d.tasksService()
	uid := strings.TrimSpace(payloadString(payload, "uid"))

	var targets []*core.Account
	if uid != "" {
		if d.pool != nil {
			if acc := d.pool.Get(uid); acc != nil {
				targets = []*core.Account{acc}
			}
		}
	} else {
		targets = svc.TaskAccounts("intl")
	}

	results := make([]map[string]any, 0, len(targets))
	for _, acc := range targets {
		res := svc.DailyChatWeb(r.Context(), acc, tasks.TriggerManual)
		results = append(results, withResultIdentity(acc, res))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results, "accounts": d.tasksAccountViews(),
	})
}
