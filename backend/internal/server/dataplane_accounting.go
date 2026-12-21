package server

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/usage"
)

// usageTotals 为_extract_usage() 归一化后的六个记账字段。
type usageTotals struct {
	Prompt     int
	Completion int
	Reasoning  int
	Cached     int
	Total      int
	Credit     float64
}

// usageFloat 把 JSON 里的数值读成 float64。
func usageFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		var f float64
		if json.Unmarshal([]byte(strings.TrimSpace(n)), &f) == nil {
			return f
		}
	}
	return 0
}

// bestCachedTokens 按当前规范_best_cached_tokens：按优先级取第一个正值。
func bestCachedTokens(m map[string]any) int {
	if pd, ok := m["prompt_tokens_details"].(map[string]any); ok {
		if n := intFrom(pd["cached_tokens"]); n > 0 {
			return n
		}
	}
	for _, key := range []string{"prompt_cache_hit_tokens", "cache_read_input_tokens", "cached_tokens"} {
		if n := intFrom(m[key]); n > 0 {
			return n
		}
	}
	if id, ok := m["input_tokens_details"].(map[string]any); ok {
		if n := intFrom(id["cached_tokens"]); n > 0 {
			return n
		}
	}
	if cd, ok := m["completion_tokens_details"].(map[string]any); ok {
		if n := intFrom(cd["cached_tokens"]); n > 0 {
			return n
		}
	}
	return 0
}

// usageFromMap 解析一个上游 usage 对象；空对象视为「没有 usage」。
func usageFromMap(m map[string]any) (usageTotals, bool) {
	if len(m) == 0 {
		return usageTotals{}, false
	}
	u := usageTotals{
		Prompt:     intFrom(m["prompt_tokens"]),
		Completion: intFrom(m["completion_tokens"]),
		Total:      intFrom(m["total_tokens"]),
		Credit:     usageFloat(m["credit"]),
		Cached:     bestCachedTokens(m),
	}
	if cd, ok := m["completion_tokens_details"].(map[string]any); ok {
		u.Reasoning = intFrom(cd["reasoning_tokens"])
	}
	return u, true
}

// usageRecorder 累积一次推理请求的记账事实，结束时写一行 usage.jsonl。
type usageRecorder struct {
	d      *DataPlane
	record *apiKeyRecord

	realm  string
	model  string
	kind   string
	stream bool
	start  time.Time

	account  *core.Account
	ttft     *float64
	totals   usageTotals
	hasUsage bool
	done     bool
}

// newUsageRecorder 构造记账器。start 应是请求开始处理的时刻。
func (d *DataPlane) newUsageRecorder(record *apiKeyRecord, realm, model string, stream bool, start time.Time) *usageRecorder {
	return &usageRecorder{d: d, record: record, realm: realm, model: model, kind: "chat", stream: stream, start: start}
}

// setAccount 绑定本次响应对应的账号。
func (u *usageRecorder) setAccount(acc *core.Account) {
	if u != nil {
		u.account = acc
	}
}

// observeChunk 在流式转发时喂入一条上游 SSE 的 data。
func (u *usageRecorder) observeChunk(data string) {
	if u == nil {
		return
	}
	if u.ttft == nil {
		ms := float64(time.Since(u.start).Milliseconds())
		if ms < 0 {
			ms = 0
		}
		u.ttft = &ms
	}
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" || trimmed[0] != '{' {
		return
	}
	var m map[string]any
	if json.Unmarshal([]byte(trimmed), &m) != nil {
		return
	}
	if raw, ok := m["usage"].(map[string]any); ok {
		if totals, present := usageFromMap(raw); present {
			u.totals = totals
			u.hasUsage = true
		}
	}
}

// observeBody 在非流式响应里解析 usage。
func (u *usageRecorder) observeBody(payload []byte) {
	if u == nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil {
		return
	}
	if raw, ok := m["usage"].(map[string]any); ok {
		if totals, present := usageFromMap(raw); present {
			u.totals = totals
			u.hasUsage = true
		}
	}
}

// costPolicy 返回 cost_policy 字段值；未知时返回空串（不写字段）。
func (u *usageRecorder) costPolicy() string {
	if u.kind != "chat" {
		return "media"
	}
	switch u.realm {
	case "codearts":
		return "codearts:unpriced"
	case "quwork":
		return "quwork:unpriced"
	case "doubaowork":
		return "doubaowork:unpriced"
	case "trae":
		return "trae:unpriced"
	}
	return ""
}

// persist 把一行写进 usage.jsonl（失败只记 warn，不影响响应）。
func (u *usageRecorder) persist(row map[string]any) {
	if u.d == nil || u.done {
		return
	}
	u.done = true
	// 与 Python 一致：带 credit 的完成行立刻扣减内存余额估算。
	if u.account != nil && u.totals.Credit > 0 && u.d.pool != nil {
		u.d.pool.ConsumeCredit(u.account.UID, u.totals.Credit)
	}
	u.d.usageStore().Record(row)
}

// usageStore 返回该 DataPlane 懒建的 usage.Store 单例：进程内追加共用一把
// 互斥锁与同一个文件句柄配置，不再每行 NewStore 一次。
func (d *DataPlane) usageStore() *usage.Store {
	d.usageStoreOnce.Do(func() {
		d.usageSink = usage.NewStore(d.usageLedgerPath(), d.logger)
	})
	return d.usageSink
}

// baseRow 生成 Python record_usage 的公共字段。
func (u *usageRecorder) baseRow(outcome string) map[string]any {
	now := time.Now()
	wall := float64(now.Sub(u.start).Milliseconds())
	row := map[string]any{
		"at":         float64(now.UnixNano()) / 1e9,
		"iso":        now.Format("2006-01-02T15:04:05"),
		"model":      u.model,
		"stream":     u.stream,
		"outcome":    outcome,
		"kind":       u.kind,
		"elapsed_ms": wall,
	}
	if u.ttft != nil {
		row["ttft_ms"] = *u.ttft
		gen := wall - *u.ttft
		if gen < 0 {
			gen = 0
		}
		row["gen_ms"] = gen
		if gen > 0 {
			row["tokens_per_sec"] = math.Round(float64(u.totals.Completion)/(gen/1000.0)*100) / 100
		}
	}
	if u.hasUsage {
		row["prompt_tokens"] = u.totals.Prompt
		row["completion_tokens"] = u.totals.Completion
		row["reasoning_tokens"] = u.totals.Reasoning
		row["cached_tokens"] = u.totals.Cached
		row["total_tokens"] = u.totals.Total
		row["credit"] = u.totals.Credit
		if u.totals.Prompt > 0 {
			row["cache_hit_pct"] = math.Round(float64(u.totals.Cached)*1000/float64(u.totals.Prompt)) / 10
		}
	} else {
		row["usage_missing"] = true
	}
	if u.account != nil {
		row["account"] = u.account.UID
	}
	realm := u.realm
	if realm == "" && u.account != nil {
		realm = u.account.Realm
	}
	if realm == "" {
		realm = "intl"
	}
	row["realm"] = realm
	key := ""
	if u.record != nil {
		key = u.record.ID
	}
	row["key"] = key
	if policy := u.costPolicy(); policy != "" {
		row["cost_policy"] = policy
	}
	u.fillCredit(row, realm, outcome)
	return row
}

// fillCredit 给「上游没有返回 credit」的 completed 对话行补一个本地估算值。
//
// 上游算了就以上游为准：totals.Credit > 0 时记 credit_source=upstream，直接用它。
// 上游没算（大多数渠道都不回 credit）时才按定价表折算，记 credit_source=estimated，
// 让调用日志、/usage 与聚合口径都能看出这是估算而非上游真实扣费。
//
// 估算是「写入时定稿」的：一旦落盘就带上 credit_source=estimated，之后即使价目表
// 变化也不会回头改写历史（与上游已回 credit 的行同样不可变量）。
func (u *usageRecorder) fillCredit(row map[string]any, realm, outcome string) {
	if u == nil || u.d == nil || u.kind != "chat" || outcome != "completed" {
		return
	}
	if !u.hasUsage {
		return
	}
	if u.totals.Credit > 0 {
		row["credit_source"] = "upstream"
		return
	}
	credit, ok := u.d.usagePricing().EstimateCredit(&usage.Row{
		At:           asFloatOK(row["at"]),
		Model:        u.model,
		Kind:         u.kind,
		Realm:        realm,
		PromptTokens: u.totals.Prompt,
		CompTokens:   u.totals.Completion,
		CachedTokens: u.totals.Cached,
		TotalTokens:  u.totals.Total,
	})
	if !ok || credit <= 0 {
		return
	}
	row["credit"] = math.Round(credit*1e6) / 1e6
	row["credit_source"] = "estimated"
}

// succeed 写一条 completed 行。
func (u *usageRecorder) succeed() {
	if u == nil {
		return
	}
	u.persist(u.baseRow("completed"))
}

// abort 写一条非错误的中止行（client_aborted）。
func (u *usageRecorder) abort(outcome string) {
	if u == nil {
		return
	}
	u.persist(u.baseRow(outcome))
}

// fail 写一条 record_error 形态的失败行。
func (u *usageRecorder) fail(status int, message string) {
	u.failOutcome(status, message, "failed")
}

// failOutcome 与 fail 相同，但指定 outcome（如 upstream_aborted）。
func (u *usageRecorder) failOutcome(status int, message, outcome string) {
	if u == nil || u.done {
		return
	}
	row := u.baseRow(outcome)
	row["error"] = true
	row["status"] = status
	if len(message) > 200 {
		message = message[:200]
	}
	row["message"] = message
	u.persist(row)
}

// asFloatOK 读 row 里的数值字段（目前只有 at）。缺失或类型不符时退化为 0，
// 由调用方决定是否还有意义。
func asFloatOK(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}
