package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// 定价刷新路由用到的文件与常量。
const (
	// PricingSnapshotFile 是刷新路由原子写入的运行期快照（usage/pricing-snapshot.json）。
	PricingSnapshotFile = "pricing-snapshot.json"
	// PricingOverridesFile 是面板手填映射（与 Python 的 usage/pricing-overrides.json 同名同格式）。
	PricingOverridesFile = "pricing-overrides.json"
	// PricingPoliciesFile / PricingTimelineFile 为的价目策略表与时间线；Go 尚未移植策略表。
	PricingPoliciesFile = "pricing-policies.jsonl"
	PricingTimelineFile = "pricing-timeline.jsonl"

	// PricingSourceURLEnv 可覆盖 OpenRouter 价目源（测试/自建镜像用）。
	PricingSourceURLEnv = "MUXPOOL2API_PRICING_SOURCE_URL"
	// DefaultPricingSourceURL 是 OpenRouter 的模型列表。
	DefaultPricingSourceURL = "https://openrouter.ai/api/v1/models"

	// PricingUSDCNY 与 Python 快照 meta.usd_cny 一致。
	PricingUSDCNY = 7.10

	pricingFetchTimeout = 45 * time.Second
	pricingMaxBody      = 32 << 20
	pricingUserAgent    = "muxpool2api-pricing/1.0"
	pricingLogLimit     = 40
)

// PricingSourceURL 返回这次刷新要打的价目源。
func PricingSourceURL() string {
	if v := strings.TrimSpace(os.Getenv(PricingSourceURLEnv)); v != "" {
		return v
	}
	return DefaultPricingSourceURL
}

const pricingNote = "单价均为「每百万 token」的美元价，取自 OpenRouter 公布的模型级价" +
	"（OpenRouter 定义为该模型 top provider 的价，多 provider 模型" +
	"通常接近最低档；它是参考价，不等于 WorkBuddy 官方价或结算价）；" +
	"按 usd_cny 折算成人民币；按条件定价的模型（输入长度阈值或 UTC " +
	"时段）另带 bands，按每条请求的输入长度与时间取档。OpenRouter 的" +
	"缓存写入价与音频价，本地 usage 日志没有对应的 token 数，未计入。"

// pricingOverrides 逐条移植 Python OVERRIDES（hub 名字 → OpenRouter id）。
var pricingOverrides = map[string]string{
	"hy4-preview-f":        "tencent/hy4-preview",
	"hy4-preview-dev":      "tencent/hy4-preview",
	"hy4-preview-x":        "tencent/hy4-preview",
	"hy3-x":                "tencent/hy3",
	"kimi-k3-1":            "moonshotai/kimi-k3",
	"kimi-k2.7":            "moonshotai/kimi-k2.7-code",
	"glm-5.0-turbo":        "z-ai/glm-5-turbo",
	"deepseek-v3-1":        "deepseek/deepseek-chat-v3.1",
	"deepseek-v3-1-volc":   "deepseek/deepseek-chat-v3.1",
	"deepseek-v3-2-volc":   "deepseek/deepseek-v3.2",
	"deepseek-v3-0324":     "deepseek/deepseek-chat-v3-0324",
	"hunyuan-2.0-instruct": "tencent/hunyuan-a13b-instruct",
	"hunyuan-chat":         "tencent/hunyuan-a13b-instruct",
}

// pricingVariantSuffixes 为VARIANT_SUFFIXES：只对 enabled 的后缀做剥离继承。
var pricingVariantSuffixes = []struct {
	suffix  string
	enabled bool
}{
	{"-lkeap", true},
	{"-taiji", true},
	{"-volc", true},
	{"-sg", true},
	{"-f", false},
	{"-dev", false},
	{"-x", false},
}

// pricingAliasModels 是虚拟别名（非真实模型），未定价但不计入缺口。
var pricingAliasModels = map[string]bool{
	"default-model":  true,
	"fast-model":     true,
	"balanced-model": true,
	"primary-model":  true,
	"deep-model":     true,
	"auto":           true,
}

var pricingWeekdayKeys = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}

// normalizeModelName 按当前规范normalize：小写、去掉所有非字母数字。
func normalizeModelName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// orLeaf 取 OpenRouter id 的最后一段（vendor/model → model）。
func orLeaf(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		return id[i+1:]
	}
	return id
}

type orIndex map[string][]string

// indexOpenRouter 按当前规范index_openrouter：跳过 ":batch"/":free" 变体，按归一化叶名分组。
func indexOpenRouter(orModels map[string]map[string]any) orIndex {
	byNorm := make(orIndex, len(orModels))
	for mid := range orModels {
		if strings.Contains(mid, ":") {
			continue
		}
		leaf := normalizeModelName(orLeaf(mid))
		byNorm[leaf] = append(byNorm[leaf], mid)
	}
	for k := range byNorm {
		sort.Strings(byNorm[k])
	}
	return byNorm
}

func modelNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, false
		}
		f, err := parseFloat(s)
		return f, err == nil
	default:
		return 0, false
	}
}

// perMillion 把「每 token 美元」转成「每百万 token 美元」，保留 6 位小数。
func perMillion(value any) any {
	f, ok := modelNumber(value)
	if !ok {
		return nil
	}
	return math.Round(f*1e6*1e6) / 1e6
}

// ratesFrom 取 OpenRouter pricing 对象的三档百万 token 价。
func ratesFrom(item map[string]any) map[string]any {
	return map[string]any{
		"input_cache_hit":  perMillion(item["input_cache_read"]),
		"input_cache_miss": perMillion(item["prompt"]),
		"output":           perMillion(item["completion"]),
	}
}

// bandsFromOverrides 把 OpenRouter 的 overrides 数组转成条件档位。
func bandsFromOverrides(entry map[string]any) []PriceBand {
	raw, ok := entry["overrides"].([]any)
	if !ok {
		return nil
	}
	var out []PriceBand
	for _, item := range raw {
		fields, ok := item.(map[string]any)
		if !ok {
			continue
		}
		band := PriceBand{Flat: ratesFrom(fields)}
		if threshold, exists := fields["min_prompt_tokens"]; exists && threshold != nil {
			if v, ok := modelNumber(threshold); ok {
				t := math.Trunc(v)
				band.MinPromptTokens = &t
				out = append(out, band)
				continue
			}
		}
		hasUTC := false
		for k := range fields {
			if strings.HasPrefix(k, "utc_") {
				hasUTC = true
				break
			}
		}
		if !hasUTC {
			continue
		}
		// Go 的 PriceBand.Days 是周一下标 0..6（见 bandApplies），因此这里把
		// Python 快照里的 "mon".."sun" 归一化到同样的数字下标。
		if days, ok := fields["utc_days"].([]any); ok {
			for _, d := range days {
				for i, name := range pricingWeekdayKeys {
					if strings.ToLower(fmt.Sprint(d)) == name {
						band.Days = append(band.Days, float64(i))
					}
				}
			}
		}
		start := 0.0
		if v, ok := modelNumber(fields["utc_start"]); ok {
			start = math.Trunc(v)
		}
		end := 2400.0
		if v, ok := modelNumber(fields["utc_end"]); ok && v != 0 {
			end = math.Trunc(v)
		}
		band.Start = &start
		band.End = &end
		out = append(out, band)
	}
	return out
}

// variantBases 返回剥掉已启用后缀后的候选基名（按表内顺序）。
func variantBases(model string) []string {
	name := strings.TrimSpace(model)
	var out []string
	for _, rule := range pricingVariantSuffixes {
		if !rule.enabled || !strings.HasSuffix(name, rule.suffix) {
			continue
		}
		base := strings.TrimSpace(strings.TrimSuffix(name, rule.suffix))
		if base != "" {
			out = append(out, base)
		}
	}
	return out
}

// resolveOnce 按当前规范_resolve_once：运行期覆盖 → 源码覆盖表 → 归一化全等唯一。
func resolveOnce(model string, orModels map[string]map[string]any, byNorm orIndex, runtimeOverrides map[string]string) (string, bool) {
	for _, table := range []map[string]string{runtimeOverrides, pricingOverrides} {
		if ref := strings.TrimSpace(table[model]); ref != "" {
			if _, ok := orModels[ref]; ok {
				return ref, true
			}
		}
	}
	cands := byNorm[normalizeModelName(orLeaf(model))]
	if len(cands) == 1 {
		return cands[0], false
	}
	return "", false
}

// resolvePricingRef 按当前规范resolve，返回 (or_id, viaOverride, inheritedFrom)。
func resolvePricingRef(model string, orModels map[string]map[string]any, byNorm orIndex, runtimeOverrides map[string]string, variantInherit bool) (string, bool, string) {
	ref, via := resolveOnce(model, orModels, byNorm, runtimeOverrides)
	if ref != "" {
		return ref, via, ""
	}
	if !variantInherit {
		return "", false, ""
	}
	for _, base := range variantBases(model) {
		if bRef, bVia := resolveOnce(base, orModels, byNorm, runtimeOverrides); bRef != "" {
			return bRef, bVia, base
		}
	}
	return "", false, ""
}

// OrModels 是 OpenRouter 的 /api/v1/models 原始 models[].pricing 映射。
type OrModels map[string]map[string]any

var pricingHTTPClient = &http.Client{Timeout: pricingFetchTimeout}

// fetchOpenRouterRaw 真正发一次 HTTP GET 并解析。
func fetchOpenRouterRaw(ctx context.Context, url string) (OrModels, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("构造价目请求失败: %w", err)
	}
	req.Header.Set("User-Agent", pricingUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := pricingHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取 OpenRouter 价目失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("拉取 OpenRouter 价目失败: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, pricingMaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("读取 OpenRouter 价目失败: %w", err)
	}
	if len(body) > pricingMaxBody {
		return nil, errors.New("OpenRouter 价目响应过大")
	}
	var payload struct {
		Data []struct {
			ID      string         `json:"id"`
			Pricing map[string]any `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("解析 OpenRouter 价目失败: %w", err)
	}
	out := make(OrModels, len(payload.Data))
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if m.Pricing == nil {
			m.Pricing = map[string]any{}
		}
		out[id] = m.Pricing
	}
	return out, nil
}

// pricingFetchGroup 让并发的取价共用一次上游请求（同一 URL）。
var pricingFetchGroup singleflight.Group

// FetchOpenRouter 拉取 OpenRouter 价目；并发调用按 URL 用 singleflight 合并。
//
// 共享的那次请求有自己的 45s 超时，不随某个调用方的取消而连坐；调用方自己的
// ctx 到期时只是它本人不再等待。
func FetchOpenRouter(ctx context.Context, url string) (OrModels, error) {
	ch := pricingFetchGroup.DoChan(url, func() (any, error) {
		fctx, cancel := context.WithTimeout(context.Background(), pricingFetchTimeout)
		defer cancel()
		return fetchOpenRouterRaw(fctx, url)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		models, _ := res.Val.(OrModels)
		return models, nil
	}
}

// BuildPriceSnapshot 按当前规范build_snapshot：解析候选 hub 模型并产出快照。
func BuildPriceSnapshot(orModels OrModels, candidates []string, runtimeOverrides map[string]string, variantInherit bool, now time.Time, sourceURL string) *PriceDoc {
	byNorm := indexOpenRouter(orModels)
	doc := &PriceDoc{
		Meta: map[string]any{
			"generated_at":  now.Format("2006-01-02T15:04:05"),
			"base_currency": "CNY",
			"usd_cny":       PricingUSDCNY,
			"sources":       map[string]any{"openrouter": sourceURL},
			"note":          pricingNote,
		},
		Models: make(map[string]*PriceEntry),
	}
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		hubID := strings.TrimSpace(candidate)
		if hubID == "" || seen[hubID] {
			continue
		}
		seen[hubID] = true
		ref, viaOverride, inherited := resolvePricingRef(hubID, orModels, byNorm, runtimeOverrides, variantInherit)
		if ref == "" {
			continue
		}
		entry := &PriceEntry{
			Display:  hubID,
			Source:   "openrouter",
			Currency: "USD",
			Unit:     1_000_000,
			ORID:     ref,
			Flat:     ratesFrom(orModels[ref]),
		}
		if bands := bandsFromOverrides(orModels[ref]); len(bands) > 0 {
			entry.Bands = bands
		}
		if inherited != "" {
			entry.Via = "variant"
			entry.InheritedFrom = inherited
		} else if viaOverride {
			entry.Via = "override"
			entry.OverrideFrom = hubID
		}
		doc.Models[hubID] = entry
	}
	return doc
}

// WriteFileAtomic 同目录临时文件 + Sync + Rename，保证读者只会看到完整文件。
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pricing-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// WritePriceSnapshot 以 JSON（2 空格缩进、不转义 HTML）原子写入快照文件。
func WritePriceSnapshot(path string, doc *PriceDoc) error {
	payload, err := marshalNoEscape(doc, "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(payload, '\n'))
}

// marshalNoEscape 与 Python json.dump(ensure_ascii=False) 的可见输出一致。
func marshalNoEscape(v any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent("", indent)
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// SavePricingOverride 写入/删除一条面板手填映射（orID 为空即删除），返回最新映射。
// 文件格式与 Python 的 usage/pricing-overrides.json 相同：{"hub-model": "vendor/model"}。
func SavePricingOverride(dataDir, model, orID string) (map[string]string, error) {
	path := filepath.Join(dataDir, PricingOverridesFile)
	overrides := map[string]string{}
	if raw, err := os.ReadFile(path); err == nil { //nolint:gosec // 数据目录由配置决定
		var m map[string]string
		if json.Unmarshal(raw, &m) == nil {
			for k, v := range m {
				k, v = strings.TrimSpace(k), strings.TrimSpace(v)
				if k != "" && v != "" {
					overrides[k] = v
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	model = strings.TrimSpace(model)
	orID = strings.TrimSpace(orID)
	if model == "" {
		return nil, errors.New("model is required")
	}
	if orID == "" {
		delete(overrides, model)
	} else {
		overrides[model] = orID
	}
	payload, err := marshalNoEscape(overrides, "  ")
	if err != nil {
		return nil, err
	}
	if err := WriteFileAtomic(path, payload); err != nil {
		return nil, err
	}
	return overrides, nil
}

// PricingGap 是一条未定价模型（按当前规范gap_items 的 item）。
type PricingGap struct {
	Model      string   `json:"model"`
	Reason     string   `json:"reason"`
	Candidates []string `json:"candidates,omitempty"`
}

// PricingGaps 从当前快照 + 候选 hub 模型算未定价清单与汇总。
//
// 候选即 hub 模型目录；快照里没有的候选就是未定价。候选建议只来自快照里
// 已有的 OpenRouter id（Go 尚未把上次的 OpenRouter 全量索引留在内存），仅
// 作建议，绝不自动采用。
func PricingGaps(doc *PriceDoc, candidates []string, variantInherit bool) ([]PricingGap, map[string]any) {
	gaps := []PricingGap{}
	aliases, missing, unmatched := 0, 0, 0
	orIDs := make(map[string]map[string]any)
	if doc != nil {
		for _, e := range doc.Models {
			if e != nil && e.ORID != "" {
				orIDs[e.ORID] = nil
			}
		}
	}
	seen := map[string]bool{}
	for _, c := range candidates {
		id := strings.TrimSpace(c)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if doc != nil && doc.Models[id] != nil {
			continue
		}
		gap := PricingGap{Model: id}
		switch {
		case pricingAliasModels[id]:
			gap.Reason = "alias"
			aliases++
		case len(variantBases(id)) > 0:
			gap.Reason = "variant_unmatched"
			unmatched++
			gap.Candidates = suggestMatches(id, orIDs)
		default:
			gap.Reason = "or_missing"
			missing++
			gap.Candidates = suggestMatches(id, orIDs)
		}
		gaps = append(gaps, gap)
	}
	summary := map[string]any{
		"total":             missing + unmatched,
		"or_missing":        missing,
		"variant_unmatched": unmatched,
		"aliases":           aliases,
		"variants_enabled":  variantInherit,
	}
	return gaps, summary
}

// suggestMatches 给出相似 OpenRouter id 的 top 3 建议（归一化包含优先）。
func suggestMatches(hubID string, orModels map[string]map[string]any) []string {
	target := normalizeModelName(hubID)
	if len(target) < 3 || len(orModels) == 0 {
		return []string{}
	}
	type scored struct {
		score float64
		id    string
	}
	hits := make([]scored, 0, 4)
	for id := range orModels {
		if strings.Contains(id, ":") {
			continue
		}
		leaf := normalizeModelName(orLeaf(id))
		if leaf == "" {
			continue
		}
		var score float64
		if strings.Contains(leaf, target) || strings.Contains(target, leaf) {
			short, long := len(leaf), len(target)
			if short > long {
				short, long = long, short
			}
			score = 0.75 + 0.25*float64(short)/float64(long)
		} else {
			score = diceSimilarity(target, leaf)
		}
		if score >= 0.6 {
			hits = append(hits, scored{score: score, id: id})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score == hits[j].score {
			return hits[i].id < hits[j].id
		}
		return hits[i].score > hits[j].score
	})
	out := make([]string, 0, 3)
	for i := 0; i < len(hits) && i < 3; i++ {
		out = append(out, hits[i].id)
	}
	return out
}

// diceSimilarity 是 difflib.SequenceMatcher.ratio 的轻量近似（字符 bigram Dice）。
func diceSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if len(a) < 2 || len(b) < 2 {
		if a == b {
			return 1
		}
		return 0
	}
	counts := make(map[string]int, len(a))
	for i := 0; i+1 < len(a); i++ {
		counts[a[i:i+2]]++
	}
	overlap := 0
	for i := 0; i+1 < len(b); i++ {
		pair := b[i : i+2]
		if counts[pair] > 0 {
			counts[pair]--
			overlap++
		}
	}
	return 2 * float64(overlap) / float64(len(a)-1+len(b)-1)
}

// PricingRefreshState 是进程内某个数据目录上的刷新状态（不落盘）。
type PricingRefreshState struct {
	mu         sync.Mutex
	running    int
	lastRun    float64
	lastError  string
	lastModels int
	lastExtra  int
	logs       []string
	liveOR     map[string]struct{}
}

// rememberLiveOR 记下最近一次成功抓取的 OpenRouter 全量索引（只存内存）。
// /pricing/mapping 用它判断手填的 or_id 是否在快照里见过，按当前规范
// live_index()。
func (s *PricingRefreshState) rememberLiveOR(orModels OrModels) {
	next := make(map[string]struct{}, len(orModels))
	for id := range orModels {
		next[id] = struct{}{}
	}
	s.mu.Lock()
	s.liveOR = next
	s.mu.Unlock()
}

// KnownORID 报告 id 是否在最近一次成功取回的 OpenRouter 索引里。
func KnownORID(dataDir, id string) bool {
	s := StateFor(dataDir)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.liveOR[id]
	return ok
}

var pricingStates sync.Map // dataDir -> *PricingRefreshState

// StateFor 取某数据目录的刷新状态。
func StateFor(dataDir string) *PricingRefreshState {
	if v, ok := pricingStates.Load(dataDir); ok {
		return v.(*PricingRefreshState)
	}
	actual, _ := pricingStates.LoadOrStore(dataDir, &PricingRefreshState{})
	return actual.(*PricingRefreshState)
}

func (s *PricingRefreshState) log(msg string, now time.Time) {
	line := "[" + now.Format("2006-01-02 15:04:05") + "] " + msg
	s.logs = append(s.logs, line)
	if len(s.logs) > pricingLogLimit {
		s.logs = s.logs[len(s.logs)-pricingLogLimit:]
	}
}

// Status 返回状态快照（供 /pricing 状态字段使用）。
type PricingRefreshStatus struct {
	Running    int
	LastRun    float64
	LastError  string
	LastModels int
	LastExtra  int
	Logs       []string
}

// Status 读刷新状态。
func (s *PricingRefreshState) Status() PricingRefreshStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	logs := append([]string(nil), s.logs...)
	return PricingRefreshStatus{
		Running:    s.running,
		LastRun:    s.lastRun,
		LastError:  s.lastError,
		LastModels: s.lastModels,
		LastExtra:  s.lastExtra,
		Logs:       logs,
	}
}

// RefreshResult 是一次刷新尝试的结果。
type RefreshResult struct {
	OK       bool
	Count    int
	Models   int
	Message  string
	Snapshot *PriceDoc
}

// RefreshPricing 拉取 OpenRouter 价目、构建并原子写入快照文件。
//
// 网络/解析/写盘失败都表现为 OK=false 与 Message，并保留旧快照不动。
func RefreshPricing(ctx context.Context, dataDir string, candidates []string, runtimeOverrides map[string]string, variantInherit bool, now time.Time) RefreshResult {
	source := PricingSourceURL()
	state := StateFor(dataDir)
	state.mu.Lock()
	state.running++
	state.mu.Unlock()

	res := RefreshResult{}
	defer func() {
		finished := now
		state.mu.Lock()
		state.running--
		state.lastRun = float64(finished.Unix())
		state.lastError = ""
		if res.OK {
			state.lastModels = res.Models
			state.lastExtra = 0
			state.log(fmt.Sprintf("已刷新价目表：%d 个模型有价", res.Models), finished)
		} else {
			state.lastError = res.Message
			state.log("刷新失败："+res.Message, finished)
		}
		state.mu.Unlock()
	}()

	orModels, err := FetchOpenRouter(ctx, source)
	if err != nil {
		res.Message = err.Error()
		return res
	}
	state.rememberLiveOR(orModels)
	doc := BuildPriceSnapshot(orModels, candidates, runtimeOverrides, variantInherit, now, source)
	path := filepath.Join(dataDir, PricingSnapshotFile)
	if err := WritePriceSnapshot(path, doc); err != nil {
		res.Message = err.Error()
		return res
	}
	res.OK = true
	res.Models = len(doc.Models)
	res.Count = len(orModels)
	res.Snapshot = doc
	res.Message = fmt.Sprintf("已刷新价目表，共 %d 个模型有价", res.Models)
	return res
}
