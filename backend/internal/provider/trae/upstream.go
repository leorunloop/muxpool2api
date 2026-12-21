package trae

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"
)

func mapFrom(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return nil
}

// TokenRefresh 是 ExchangeToken 刷新后的凭据。
type TokenRefresh struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAt        int64
	RefreshExpiresAt int64
	UserJWT          string
}

// RefreshToken 用 refresh_token 换取新的 access_token。
func (c *Client) RefreshToken(ctx context.Context, acct *Account, proxy string, timeout time.Duration) (*TokenRefresh, error) {
	if strings.TrimSpace(acct.RefreshToken) == "" {
		return nil, AuthErrorCode("no_refresh_token", "账号缺少 refresh_token，无法刷新")
	}
	payload := map[string]any{
		"ClientID":     CLIENT_ID,
		"RefreshToken": acct.RefreshToken,
		"ClientSecret": CLIENT_SECRET,
		"UserID":       acct.UID,
	}
	headers := map[string]string{
		"Content-Type":       "application/json",
		"Accept":             "application/json",
		"User-Agent":         USER_AGENT,
		"x-ide-version-code": IDE_VERSION_CODE,
	}
	parsed, err := c.requestJSON(ctx, acct.UID, acct.AccessToken, proxy, http.MethodPost,
		accountURL()+PATH_EXCHANGE, headers, payload, timeout)
	if err != nil {
		return nil, err
	}
	root := mapFrom(parsed)
	if root == nil {
		root = map[string]any{}
	}
	result := mapFrom(root["Result"])
	if result == nil {
		result = root
	}
	token := str(firstNonNil(result, "Token", "token"))
	if token == "" {
		code := str(firstNonNil(root, "Code", "code"))
		if code == "" {
			code = "refresh_failed"
		}
		msg := str(firstNonNil(root, "Message", "message", "msg"))
		if msg == "" {
			msg = "ExchangeToken 未返回 Token"
		}
		return nil, AuthErrorCode(code, msg)
	}
	fresh := &TokenRefresh{AccessToken: token}
	fresh.RefreshToken = str(firstNonNil(result, "RefreshToken", "refresh_token", "refresh"))
	if fresh.RefreshToken == "" {
		fresh.RefreshToken = acct.RefreshToken
	}
	fresh.ExpiresAt = msToEpoch(firstNonNil(result, "TokenExpireAt", "tokenExpireAt"))
	if fresh.ExpiresAt == 0 {
		fresh.ExpiresAt = normalizeExpiresAt(nil, token)
	}
	fresh.RefreshExpiresAt = msToEpoch(firstNonNil(result, "RefreshExpireAt", "refreshExpireAt"))
	fresh.UserJWT = str(firstNonNil(result, "UserJwt", "userJwt"))
	return fresh, nil
}

// FetchUserInfo 用 access_token 取账号 uid / 昵称。
func (c *Client) FetchUserInfo(ctx context.Context, token string, timeout time.Duration) (uid, name string, err error) {
	headers := map[string]string{
		"Content-Type":       "application/json",
		"Accept":             "application/json",
		"x-cloudide-token":   token,
		"X-Cloudide-Token":   token,
		"Authorization":      "Cloud-IDE-JWT " + token,
		"User-Agent":         USER_AGENT,
		"x-ide-version-code": IDE_VERSION_CODE,
	}
	payload := map[string]any{"ReqSource": "IDE", "IDEVersion": APP_VERSION}
	parsed, err := c.requestJSON(ctx, "", token, "", http.MethodPost, accountURL()+PATH_USER_INFO, headers, payload, timeout)
	if err != nil {
		return "", "", err
	}
	root := mapFrom(parsed)
	if root == nil {
		return "", "", nil
	}
	result := mapFrom(root["Result"])
	if result == nil {
		result = root
	}
	uid = str(firstNonNil(result, "UserID", "userId", "user_id", "uid"))
	name = str(firstNonNil(result, "ScreenName", "screenName", "UserName", "userName"))
	return uid, name, nil
}

// FetchModelList 拉取上游实时模型目录（原始条目）。
func (c *Client) FetchModelList(ctx context.Context, acct *Account, proxy string, timeout time.Duration) ([]map[string]any, error) {
	headers, err := authHeaders(acct)
	if err != nil {
		return nil, err
	}
	parsed, err := c.requestJSON(ctx, acct.UID, acct.AccessToken, proxy, http.MethodPost,
		coreURL()+PATH_MODEL_LIST, headers, map[string]any{"type": "chat"}, timeout)
	if err != nil {
		return nil, err
	}
	raw := parsed
	if root := mapFrom(parsed); root != nil {
		if v, ok := root["model_configs"]; ok && v != nil {
			raw = v
		} else if v, ok := root["models"]; ok && v != nil {
			raw = v
		}
	}
	list, _ := raw.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// FetchEntitlement 同时拉取 ent_usage 与 pay_status；错误收集在 errors 列表中而不抛出。
func (c *Client) FetchEntitlement(ctx context.Context, acct *Account, proxy string, timeout time.Duration) map[string]any {
	out := map[string]any{"ent_usage": map[string]any{}, "pay_status": map[string]any{}, "errors": []string{}}
	headers, err := authHeaders(acct)
	if err != nil {
		out["errors"] = []string{err.Error()}
		return out
	}
	errs := []string{}
	for _, item := range []struct{ key, path string }{
		{"ent_usage", PATH_ENT_USAGE_V2},
		{"pay_status", PATH_PAY_STATUS},
	} {
		parsed, err := c.requestJSON(ctx, acct.UID, acct.AccessToken, proxy, http.MethodPost,
			payURL()+item.path, headers, map[string]any{}, timeout)
		if err != nil {
			errs = append(errs, item.key+": "+err.Error())
			continue
		}
		if m := mapFrom(parsed); m != nil {
			out[item.key] = m
		}
	}
	out["errors"] = errs
	return out
}

// ParseEntitlementQuota 把 ent_usage 响应解析为额度信息（与 Python parse_entitlement_quota 对齐）。
func ParseEntitlementQuota(entData map[string]any) map[string]any {
	ent := entData
	if ent == nil {
		ent = map[string]any{}
	}
	usage := mapFrom(ent["ent_usage"])
	if usage == nil {
		usage = map[string]any{}
	}
	packs, _ := usage["user_entitlement_pack_list"].([]any)
	pack := map[string]any{}
	if len(packs) > 0 {
		if m, ok := packs[0].(map[string]any); ok {
			pack = m
		}
	}
	plan := ""
	for _, item := range packs {
		im, ok := item.(map[string]any)
		if !ok {
			continue
		}
		base := mapFrom(im["entitlement_base_info"])
		if base == nil {
			base = map[string]any{}
		}
		pExtra := mapFrom(base["product_extra"])
		_, hasSub := pExtra["subscription_extra"]
		if (base["product_type"] != nil && floatOr(base["product_type"], -1) == 0) || hasSub {
			if cand := strings.TrimSpace(str(im["display_desc"])); cand != "" {
				plan = cand
				break
			}
		}
	}
	if plan == "" {
		plan = strings.TrimSpace(str(pack["display_desc"]))
	}
	summary := mapFrom(usage["usage_summary"])
	if summary == nil {
		summary = map[string]any{}
	}
	quota := mapFrom(pack["quota"])
	if quota == nil {
		quota = map[string]any{}
	}
	usedObj := mapFrom(pack["usage"])
	if usedObj == nil {
		usedObj = map[string]any{}
	}
	var limit, consumed float64
	if summary["total_amount"] != nil {
		limit = floatOr(summary["total_amount"], 0)
		consumed = floatOr(summary["consumed_amount"], 0)
	} else {
		limit = floatOr(quota["advanced_model_request_limit"], 0)
		consumed = floatOr(usedObj["advanced_model_request_usage"], 0)
	}
	remain := round2(maxFloat(0, limit-consumed))

	now := float64(time.Now().Unix())
	active := make([]map[string]any, 0)
	for _, item := range packs {
		im, ok := item.(map[string]any)
		if !ok {
			continue
		}
		base := mapFrom(im["entitlement_base_info"])
		if base == nil {
			base = map[string]any{}
		}
		qObj := mapFrom(base["quota"])
		if qObj == nil {
			qObj = mapFrom(im["quota"])
		}
		if qObj == nil {
			qObj = map[string]any{}
		}
		uObj := mapFrom(im["usage"])
		if uObj == nil {
			uObj = map[string]any{}
		}
		rawLimit := qObj["credits_limit"]
		if rawLimit == nil {
			rawLimit = qObj["advanced_model_request_limit"]
		}
		pLimit := floatOr(rawLimit, 0)
		if pLimit <= 0 {
			continue
		}
		rawUsed := uObj["credits_amount"]
		if rawUsed == nil {
			rawUsed = uObj["advanced_model_request_usage"]
		}
		pUsed := floatOr(rawUsed, 0)
		pRemain := round2(maxFloat(0, pLimit-pUsed))
		if pRemain <= 0 {
			continue
		}
		rawExp := im["expire_time"]
		if rawExp == nil {
			rawExp = base["end_time"]
		}
		expTS := normalizeExpiresAt(rawExp, "")
		if expTS <= 0 || float64(expTS) <= now {
			continue
		}
		pName := strings.TrimSpace(str(im["display_desc"]))
		if pName == "" {
			pName = strings.TrimSpace(str(im["group_name"]))
		}
		if pName == "" {
			pName = "积分包"
		}
		active = append(active, map[string]any{
			"name": pName, "limit": round2(pLimit), "remain": pRemain, "expire_at": expTS,
		})
	}
	sortPacks(active)
	var earliest any
	var quotaExpireAt int64
	if len(active) > 0 {
		earliest = active[0]
		quotaExpireAt = int64(floatOr(active[0]["expire_at"], 0))
	}
	return map[string]any{
		"plan":              plan,
		"limit":             round2(limit),
		"used":              round2(consumed),
		"remain":            remain,
		"quota_expire_at":   quotaExpireAt,
		"earliest_expiring": earliest,
		"packs":             active,
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func sortPacks(packs []map[string]any) {
	for i := 1; i < len(packs); i++ {
		for j := i; j > 0; j-- {
			a := floatOr(packs[j-1]["expire_at"], 0)
			b := floatOr(packs[j]["expire_at"], 0)
			if a <= b {
				break
			}
			packs[j-1], packs[j] = packs[j], packs[j-1]
		}
	}
}

// CheckinStatus 查询今日签到状态。
func (c *Client) CheckinStatus(ctx context.Context, acct *Account, proxy string, timeout time.Duration) (map[string]any, error) {
	headers, err := authHeaders(acct)
	if err != nil {
		return nil, err
	}
	parsed, err := c.requestJSON(ctx, acct.UID, acct.AccessToken, proxy, http.MethodPost,
		ugURL()+PATH_CHECKIN_STATE, headers, map[string]any{"req_source": 1}, timeout)
	if err != nil {
		return nil, err
	}
	if m := mapFrom(parsed); m != nil {
		return m, nil
	}
	return map[string]any{}, nil
}

// checkinRetryAttempts/checkinRetryInterval 控制上游 9074「当前参与用户太多」时的退避重试。
// 采用线性递增退避（1x, 2x, 3x, 4x），默认 3s 基准下 5 次尝试累计等待 30s，
// 显著提高高峰期穿过排队限流的成功率；测试中覆盖 checkinRetryInterval=1ms 仍瞬间完成。
var (
	checkinRetryAttempts = 5
	checkinRetryInterval = 3 * time.Second
)

// ClaimCheckin 执行签到；已签到返回 already=true。
// 上游用 code=9074 表示排队/限流，此时会逐步退避重试；仍未成功则把上游 code 与 message
// 原样透出，避免面板只显示笼统的「签到未确认到账」。
func (c *Client) ClaimCheckin(ctx context.Context, acct *Account, proxy string, timeout time.Duration) (map[string]any, error) {
	before, err := c.CheckinStatus(ctx, acct, proxy, timeout)
	if err != nil {
		return nil, err
	}
	if v, ok := before["checked_in"].(bool); ok && v {
		credits := intOr(before["credits"], 0)
		return map[string]any{
			"ok": true, "checked_in": true, "already": true,
			"credits": credits, "earned_credit": 0,
			"message": "今日已签到（积分 " + str(credits) + "）",
		}, nil
	}
	headers, err := authHeaders(acct)
	if err != nil {
		return nil, err
	}

	var (
		claimed   bool
		claimCode int
		claimMsg  string
	)
	for attempt := 1; attempt <= checkinRetryAttempts; attempt++ {
		parsed, err := c.requestJSON(ctx, acct.UID, acct.AccessToken, proxy, http.MethodPost,
			ugURL()+PATH_CHECKIN_CLAIM, headers, map[string]any{"req_source": 1}, timeout)
		if err != nil {
			return nil, err
		}
		m := mapFrom(parsed)
		claimCode = intOr(m["code"], 0)
		claimMsg = strings.TrimSpace(str(m["message"]))
		if claimCode == 0 {
			claimed = true
			break
		}
		// 9074 = 参与用户太多（排队），可逐步退避重试；其它错误码立即透出。
		if claimCode != 9074 || attempt == checkinRetryAttempts {
			break
		}
		wait := checkinRetryInterval * time.Duration(attempt)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}

	after, err := c.CheckinStatus(ctx, acct, proxy, timeout)
	if err != nil {
		return nil, err
	}
	beforeCredits := intOr(before["credits"], 0)
	afterCredits := intOr(after["credits"], 0)
	earned := afterCredits - beforeCredits
	if earned < 0 {
		earned = 0
	}
	checked, _ := after["checked_in"].(bool)

	out := map[string]any{
		"ok": checked, "checked_in": checked, "already": false,
		"credits": afterCredits, "earned_credit": earned,
	}
	switch {
	case checked:
		out["message"] = "签到成功 +" + str(earned) + " 积分（当前 " + str(afterCredits) + "）"
	case !claimed:
		out["code"] = claimCode
		msg := claimMsg
		if msg == "" {
			msg = "未知错误"
		}
		if claimCode == 9074 {
			out["message"] = "签到排队中（上游 9074：" + msg + "）"
		} else {
			out["message"] = msg
		}
	default:
		out["message"] = "签到已提交，但上游尚未确认到账，请稍后刷新"
	}
	return out, nil
}

// OpenChat 打开 Trae llm_raw_chat 的 SSE 响应（调用方负责关闭 Body）。
func (c *Client) OpenChat(ctx context.Context, acct *Account, proxy string, body map[string]any) (*http.Response, error) {
	headers, err := authHeaders(acct)
	if err != nil {
		return nil, err
	}
	headers["Accept"] = "text/event-stream"
	resp, err := c.do(ctx, acct.UID, acct.AccessToken, proxy, http.MethodPost, coreURL()+PATH_CHAT, headers, body)
	if err != nil {
		return nil, Unavailable("无法连接 Trae 推理服务：%s", err.Error())
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyMax))
		_ = resp.Body.Close()
		return nil, mapHTTPError(resp.StatusCode, raw)
	}
	return resp, nil
}
