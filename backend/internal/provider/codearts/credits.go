package codearts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func creditMetricFromSlice(metrics []any, metricName string) map[string]any {
	for _, raw := range metrics {
		item, ok := raw.(map[string]any)
		if !ok || item == nil {
			continue
		}
		if str(item["name"]) != metricName {
			continue
		}
		return map[string]any{
			"amount":   asFloat(item["package_credit_amount"]),
			"used":     asFloat(item["package_credit_used"]),
			"remain":   asFloat(item["package_credit_remain"]),
			"expiring": asFloat(item["package_credit_expiring_amount"]),
		}
	}
	return nil
}

func creditMetricFromMap(metrics map[string]any, name string) map[string]any {
	prefix := "package_" + name
	return map[string]any{
		"amount":   asFloat(metrics[prefix+"_credit_amount"]),
		"used":     asFloat(metrics[prefix+"_credit_used"]),
		"remain":   asFloat(metrics[prefix+"_credit_remain"]),
		"expiring": asFloat(metrics[prefix+"_credit_expiring_amount"]),
	}
}

// FetchAccountInfo 拉取套餐、积分与模型信息。
func (s *Service) FetchAccountInfo(acct *Account, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	rawURL := s.EP.SnapManager + EPPackageInfo
	headers := map[string]string{"Content-Type": "application/json"}
	signed, err := s.signedHeaders(acct, http.MethodGet, rawURL, headers, nil)
	if err != nil {
		return nil, err
	}
	// Python 在签名之后再补这两个头。
	signed["Agent-Type"] = "PromptCenter"
	signed["X-Language"] = "zh-cn"
	data, err := s.jsonHTTP(http.MethodGet, rawURL, signed, nil, timeout, acct.UID, acct.Proxy, acct.Auth.str("cloud_dragon_token"))
	if err != nil {
		return nil, err
	}
	pkg, _ := data["package"].(map[string]any)
	if pkg == nil {
		pkg = data
	}
	info := map[string]any{
		"is_credit_package": asBool(pkg["is_credit_package"]),
		"is_token_package":  asBool(pkg["is_token_package"]),
		"spec_code":         str(pkg["spec_code"]),
		"package_name":      firstNonEmpty(str(pkg["package_name_cn"]), str(pkg["package_name_en"]), str(pkg["package_name"])),
		"package_status":    firstNonEmpty(str(pkg["status"]), str(pkg["package_status"])),
		"start_date":        str(data["start_date"]),
		"end_date":          str(data["end_date"]),
		"fetched_at":        float64(s.now().UnixNano()) / 1e9,
	}
	credits := map[string]any{"unit": "credit"}
	if metricsList, ok := data["metrics"].([]any); ok {
		metricKeys := []struct {
			key  string
			name string
		}{
			{"total", "usageTotalPackageCredit"},
			{"basic", "usageBasicPackageCredit"},
			{"on_demand", "usageOnDemandPackageCredit"},
			{"bonus", "usageBonusPackageCredit"},
		}
		for _, mk := range metricKeys {
			if parsed := creditMetricFromSlice(metricsList, mk.name); parsed != nil {
				credits[mk.key] = parsed
			}
		}
	} else {
		metricsMap, _ := data["metrics"].(map[string]any)
		if metricsMap == nil {
			metricsMap = data
		}
		for _, name := range []string{"total", "basic", "on_demand", "bonus"} {
			credits[name] = creditMetricFromMap(metricsMap, name)
		}
	}
	info["credits"] = credits
	modelMetrics, _ := data["model_metrics"].([]any)
	models := make([]any, 0, len(modelMetrics))
	for _, raw := range modelMetrics {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		enabled := true
		if v, ok := item["enable"].(bool); ok {
			enabled = v
		}
		mid := firstNonEmpty(str(item["id"]), str(item["model_id"]))
		name := firstNonEmpty(str(item["model_name"]), str(item["name"]), mid)
		models = append(models, map[string]any{
			"id":          mid,
			"name":        name,
			"description": firstNonEmpty(str(item["model_desc"]), str(item["description"])),
			"type":        firstNonEmpty(str(item["model_type"]), str(item["type"])),
			"enabled":     enabled,
			"status":      str(item["status"]),
			"luxury":      asBool(item["is_luxury"]),
		})
	}
	info["models"] = models
	s.mu.Lock()
	acct.Info = info
	acct.InfoFetchedAt = float64(s.now().UnixNano()) / 1e9
	changed := s.reconcileCreditsStateLocked(acct, info)
	s.mu.Unlock()
	if changed {
		s.InvalidateOverview()
	}
	return info, nil
}

// EnsureAccountInfo 在 60 秒缓存内复用账号信息。
func (s *Service) EnsureAccountInfo(acct *Account, force bool, timeout time.Duration) (map[string]any, error) {
	acct.infoMu.Lock()
	defer acct.infoMu.Unlock()
	s.mu.Lock()
	info := acct.Info
	stamp := acct.InfoFetchedAt
	s.mu.Unlock()
	if info != nil && !force && float64(s.now().UnixNano())/1e9-stamp < 60 {
		return info, nil
	}
	fresh, err := s.FetchAccountInfo(acct, timeout)
	if err != nil {
		if info != nil {
			return info, nil
		}
		return nil, err
	}
	return fresh, nil
}

// RefreshCredits 刷新积分：传 uid 时仅刷新指定账号，否则刷新所有启用账号。
func (s *Service) RefreshCredits(uids ...string) map[string]any {
	s.ensureLoaded()
	targetUID := ""
	if len(uids) > 0 {
		targetUID = strings.TrimSpace(uids[0])
	}
	if targetUID != "" {
		acct := s.GetAccount(targetUID)
		if acct == nil {
			return map[string]any{
				"ok":        false,
				"refreshed": 0,
				"errors":    []string{"account not found"},
				"message":   "账号不存在：" + targetUID,
			}
		}
		if err := s.ensureToken(acct); err != nil {
			msg := truncate(err.Error(), 160)
			return map[string]any{
				"ok":        false,
				"refreshed": 0,
				"errors":    []string{acct.Nickname + ": " + msg},
				"message":   "积分刷新失败：" + msg,
			}
		}
		if _, err := s.EnsureAccountInfo(acct, true, 15*time.Second); err != nil {
			msg := truncate(err.Error(), 160)
			return map[string]any{
				"ok":        false,
				"refreshed": 0,
				"errors":    []string{acct.Nickname + ": " + msg},
				"message":   "积分刷新失败：" + msg,
			}
		}
		s.InvalidateOverview()
		return map[string]any{
			"ok":        true,
			"refreshed": 1,
			"errors":    []string{},
			"message":   "已刷新 " + acct.Nickname + " 的积分",
		}
	}

	accounts := s.Accounts()
	refreshed := 0
	errors := []string{}
	for _, acct := range accounts {
		if acct.Disabled && !isQuotaExhaustedDisabled(acct) {
			continue
		}
		if err := s.ensureToken(acct); err != nil {
			errors = append(errors, acct.Nickname+": "+truncate(err.Error(), 160))
			continue
		}
		if _, err := s.EnsureAccountInfo(acct, true, 15*time.Second); err != nil {
			errors = append(errors, acct.Nickname+": "+truncate(err.Error(), 160))
			continue
		}
		refreshed++
	}
	s.InvalidateOverview()
	if len(errors) > 3 {
		errors = errors[:3]
	}
	return map[string]any{
		"ok":        len(errors) == 0,
		"refreshed": refreshed,
		"errors":    errors,
		"message":   "已刷新 " + itoa(refreshed) + " 个账号的积分",
	}
}

// pickProbeModel 为 CodeArts 最小探活优先选择轻量/免费模型（flash / benefit）。
func pickProbeModel(models []ModelInfo) string {
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id != "" && strings.Contains(strings.ToLower(id), "flash") {
			return id
		}
	}
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id != "" && m.Benefit {
			return id
		}
	}
	for _, m := range models {
		if id := strings.TrimSpace(m.ID); id != "" {
			return id
		}
	}
	return "GLM-5.2"
}

// redactAccountSecrets 从诊断错误信息中脱敏当前账号凭据。
func redactAccountSecrets(text string, acct *Account) string {
	if text == "" || acct == nil {
		return text
	}
	_, sk, st := acct.Credential()
	for _, secret := range []string{st, sk, acct.Auth.str("refresh_token"), acct.Auth.str("cloud_dragon_token")} {
		if len(secret) >= 6 {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}

func formatProbeLatency(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	return fmt.Sprintf("%dms", ms)
}

// TestAccount 对指定 CodeArts 账号发起最小流式会话测试（不写用量、失败不自动停用）。
func (s *Service) TestAccount(ctx context.Context, uid, model string) (map[string]any, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	s.ensureLoaded()
	acct := s.GetAccount(uid)
	if acct == nil {
		return nil, false
	}
	targetModel := strings.TrimSpace(model)
	if targetModel == "" {
		targetModel = "GLM-5.2"
	}
	fail := func(reason string) map[string]any {
		latency := time.Since(start).Milliseconds()
		reason = truncate(strings.TrimSpace(redactAccountSecrets(reason, acct)), 260)
		if reason == "" {
			reason = "对话测试失败"
		}
		return map[string]any{
			"ok":         false,
			"uid":        uid,
			"model":      targetModel,
			"latency_ms": latency,
			"reply":      "",
			"error":      reason,
			"message":    fmt.Sprintf("对话测试失败（%s · %s）：%s", formatProbeLatency(latency), targetModel, reason),
		}
	}
	if err := s.ensureTokenReadOnly(acct); err != nil {
		return fail(err.Error()), true
	}
	models := s.EnsureModels(acct, false, 8*time.Second)
	if strings.TrimSpace(model) == "" && len(models) > 0 {
		targetModel = pickProbeModel(models)
	}
	body, err := BuildChatBody(map[string]any{
		"model":       targetModel,
		"messages":    []any{map[string]any{"role": "user", "content": "请只回复OK"}},
		"max_tokens":  16,
		"temperature": 0,
		"stream":      true,
	}, "")
	if err != nil {
		return fail(err.Error()), true
	}
	tctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	s.mu.Lock()
	acct.ActiveConcurrent++
	s.mu.Unlock()
	stream, usedModel, err := s.clientChat(tctx, acct, body, "")
	if err != nil && IsAuthError(err) {
		if rerr := s.forceRefreshToken(acct); rerr == nil {
			stream, usedModel, err = s.clientChat(tctx, acct, body, "")
		}
	}
	if usedModel != "" {
		targetModel = usedModel
	}
	if err != nil {
		s.Release(acct)
		return fail(err.Error()), true
	}
	defer stream.Close()

	var contentBuf, reasonBuf strings.Builder
	for {
		chunk, nerr := stream.Next()
		if nerr != nil {
			if errors.Is(nerr, io.EOF) {
				break
			}
			return fail(nerr.Error()), true
		}
		if strings.TrimSpace(chunk) == "[DONE]" {
			break
		}
		var obj map[string]any
		if json.Unmarshal([]byte(chunk), &obj) != nil || obj == nil {
			continue
		}
		if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
			if ch, ok := choices[0].(map[string]any); ok {
				if delta, ok := ch["delta"].(map[string]any); ok {
					if piece := str(delta["content"]); piece != "" {
						contentBuf.WriteString(piece)
					}
					if piece := str(delta["reasoning_content"]); piece != "" {
						reasonBuf.WriteString(piece)
					}
				}
			}
		}
	}
	reply := strings.TrimSpace(contentBuf.String())
	if reply == "" {
		reply = strings.TrimSpace(reasonBuf.String())
	}
	if reply == "" {
		return fail("模型返回空回复"), true
	}
	reply = strings.ReplaceAll(strings.ReplaceAll(reply, "\r", " "), "\n", " ")
	preview := truncate(strings.TrimSpace(reply), 40)

	s.NoteSuccess(acct)
	creditHint := ""
	var remainCredits float64
	if info, ierr := s.FetchAccountInfo(acct, 8*time.Second); ierr == nil {
		credits, _ := info["credits"].(map[string]any)
		total, _ := credits["total"].(map[string]any)
		remainCredits = asFloat(total["remain"])
		creditHint = fmt.Sprintf(" · 剩余积分 %.2f", remainCredits)
	}
	latency := time.Since(start).Milliseconds()
	return map[string]any{
		"ok":         true,
		"uid":        uid,
		"model":      targetModel,
		"latency_ms": latency,
		"reply":      preview,
		"error":      "",
		"models":     len(models),
		"credits":    remainCredits,
		"message":    fmt.Sprintf("对话测试通过（%s · %s · 回复: %s%s）", formatProbeLatency(latency), targetModel, preview, creditHint),
	}, true
}

// Keepalive 给即将过期的账号续期。
func (s *Service) Keepalive() map[string]any {
	s.ensureLoaded()
	accounts := s.Accounts()
	checked, refreshed := 0, 0
	for _, acct := range accounts {
		if acct.Disabled && !isQuotaExhaustedDisabled(acct) {
			continue
		}
		checked++
		now := s.now()
		if acct.ExpiringSoon(now, RefreshSkew) || acct.Expired(now) {
			if err := s.ensureToken(acct); err == nil {
				refreshed++
			}
		}
	}
	return map[string]any{
		"ok":        true,
		"refreshed": refreshed,
		"message":   "已检查 " + itoa(checked) + " 个账号，续期 " + itoa(refreshed) + " 个",
	}
}

// JSON 辅助：把任意结构转成 map。
func toMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

var _ = strings.TrimSpace
