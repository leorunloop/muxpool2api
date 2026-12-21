// Package usage 实现用量账本、聚合、成本估算与额度同步（M3）。
//
// 账本文件 usage.jsonl 按当前规范 / 现有实现 共用，
// 因此这里所有字段名都沿用 Python 侧的拼写。
package usage

import (
	"encoding/json"
	"math"
	"strings"
)

// Row 是 usage.jsonl 的一行，也是聚合与对拍的最小输入单位。
type Row struct {
	At           float64 `json:"at"`
	ISO          string  `json:"iso,omitempty"`
	Model        string  `json:"model,omitempty"`
	Stream       bool    `json:"stream,omitempty"`
	Outcome      string  `json:"outcome,omitempty"`
	Kind         string  `json:"kind,omitempty"`
	ElapsedMS    float64 `json:"elapsed_ms,omitempty"`
	TTFTMS       float64 `json:"ttft_ms,omitempty"`
	GenMS        float64 `json:"gen_ms,omitempty"`
	PromptTokens int     `json:"prompt_tokens,omitempty"`
	CompTokens   int     `json:"completion_tokens,omitempty"`
	ReasonTokens int     `json:"reasoning_tokens,omitempty"`
	CachedTokens int     `json:"cached_tokens,omitempty"`
	TotalTokens  int     `json:"total_tokens,omitempty"`
	Credit       float64 `json:"credit,omitempty"`
	// CreditSource 是 credit 的来源："upstream" 为上游回报，"estimated" 为本地按
	// 定价表估算（上游没回 credit 时）。空值表示旧记录 / 未估算。
	CreditSource string  `json:"credit_source,omitempty"`
	TokensPerSec float64 `json:"tokens_per_sec,omitempty"`
	CacheHitPct  float64 `json:"cache_hit_pct,omitempty"`

	Account    string `json:"account,omitempty"`
	Realm      string `json:"realm,omitempty"`
	Key        string `json:"key,omitempty"`
	CostPolicy string `json:"cost_policy,omitempty"`

	Error   bool   `json:"error,omitempty"`
	Status  int    `json:"status,omitempty"`
	Message string `json:"message,omitempty"`

	// KeyPresent 记录原始 JSON 是否带过 "key" 字段：分析页据此区分
	// 「启用密钥之前的旧记录」与「没配密钥的匿名记录」。
	KeyPresent bool `json:"-"`
}

// rowOutcome 返回行的终态，语义按当前规范 row_outcome():
// 没写 outcome 的老行按 error 字段回推。
func (r *Row) rowOutcome() string {
	if r.Outcome != "" {
		return r.Outcome
	}
	if r.Error {
		return "failed"
	}
	return "completed"
}

// rowAlias 避免 ParseRow 里的匿名嵌入与 Row 自身的标签冲突。
type rowAlias Row

// ParseRow 解析一行 JSON。
//
// 一次 Unmarshal 同时拿到密钥是否存在：Key 用 json.RawMessage 承接（同层
// 字段优先于嵌入的 Row.Key），省掉早先「再解一遍 map」的 2 倍开销。
func ParseRow(line []byte) (*Row, error) {
	var aux struct {
		rowAlias
		Key json.RawMessage `json:"key"`
	}
	if err := json.Unmarshal(line, &aux); err != nil {
		return nil, err
	}
	r := Row(aux.rowAlias)
	if aux.Key != nil {
		r.KeyPresent = true
		var s string
		if json.Unmarshal(aux.Key, &s) == nil {
			r.Key = s
		}
	}
	return &r, nil
}

// rawMap 把一行还原成 map（供 /usage/recent 的逐行明细用）。
func rawMap(line []byte) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		return nil
	}
	return m
}

// asFloat 把 JSON 里的数值（float64/json.Number/string）转成 float64。
func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		f, err := parseFloat(n)
		if err == nil {
			return f
		}
	}
	return 0
}

func parseFloat(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	var f float64
	err := json.Unmarshal([]byte(s), &f)
	return f, err
}

// roundTo 与 Python round(x, n) 对齐到固定小数位。
func roundTo(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	p := math.Pow10(digits)
	return math.Round(v*p) / p
}

// boolOf 读 map 里的真值。
func boolOf(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case float64:
		return b != 0
	case string:
		return b == "1" || strings.EqualFold(b, "true")
	}
	return false
}
