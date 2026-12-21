package codearts

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// ModelInfo 是单个账号的模型目录条目。
type Model = ModelInfo

type ModelInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ContextWindow  int    `json:"context_window"`
	MaxTokens      int    `json:"max_tokens"`
	Desc           string `json:"desc"`
	Benefit        bool   `json:"benefit"`
	SupportsImages *bool  `json:"supports_images"`
	ModelCategory  string `json:"model_category"`
	Credits        string `json:"credits"`
}

var SeedBenefitModels = []string{"deepseek-v4-flash-0731", "deepseek-v4-pro-0813", "glm-5.3-flash"}

var SeedKnownModels = []string{
	"GLM-5.2", "GLM-5.2-ArkTS-SPARK", "GLM-5.1", "GLM-4.7",
	"OpenPangu-2.0-Pro", "OpenPangu-2.0-Flash",
	"Qwen3-VL-235B", "Qwen3.5-397B-A17B-VL", "Qwen3.6-27B-VL",
}

var SeedModels = append(append([]string{}, SeedKnownModels...), SeedBenefitModels...)

var knownVisionIDs = map[string]bool{
	"qwen3-vl-235b": true, "qwen3.5-397b-a17b-vl": true,
	"qwen3.6-27b-vl": true, "kimi-k2.6-vl": true,
}

var reasoningEfforts = map[string][]string{
	"deepseek-v4.1-flash":      {"none", "low", "medium", "high", "xhigh", "max"},
	"deepseek-v4.1-flash-1017": {"none", "low", "medium", "high", "xhigh", "max"},
	"glm-5.2":                  {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"glm-5.2-sft-harmony":      {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"glm-5.3":                  {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"glm-5.3-flash":            {"low", "high", "max"},
}

func knownVision(mid string) bool { return knownVisionIDs[strings.ToLower(strings.TrimSpace(mid))] }

func seedModelInfo(mid string) ModelInfo {
	benefit := false
	for _, b := range SeedBenefitModels {
		if strings.EqualFold(b, mid) {
			benefit = true
		}
	}
	vi := knownVision(mid)
	return ModelInfo{ID: mid, Name: mid, Benefit: benefit, SupportsImages: &vi}
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		return atoi(n)
	}
	return 0
}

func atoi(s string) int {
	n := 0
	neg := false
	for i, c := range s {
		if i == 0 && c == '-' {
			neg = true
			continue
		}
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		return -n
	}
	return n
}

func boolPtr(v any) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

// mergeModels 按小写 id 合并多路目录。
func mergeModels(sets [][]ModelInfo) []ModelInfo {
	merged := map[string]*ModelInfo{}
	order := []string{}
	for _, items := range sets {
		for _, item := range items {
			mid := strings.TrimSpace(item.ID)
			if mid == "" {
				continue
			}
			key := strings.ToLower(mid)
			cur, ok := merged[key]
			if !ok {
				copyItem := item
				copyItem.ID = mid
				if copyItem.Name == "" {
					copyItem.Name = mid
				}
				merged[key] = &copyItem
				order = append(order, key)
				continue
			}
			if cur.ContextWindow == 0 {
				cur.ContextWindow = item.ContextWindow
			}
			if cur.MaxTokens == 0 {
				cur.MaxTokens = item.MaxTokens
			}
			if item.Benefit {
				cur.Benefit = true
			}
			if cur.Desc == "" {
				cur.Desc = item.Desc
			}
			if item.SupportsImages != nil && *item.SupportsImages {
				cur.SupportsImages = item.SupportsImages
			} else if item.SupportsImages != nil && cur.SupportsImages == nil {
				cur.SupportsImages = item.SupportsImages
			}
			if cur.ModelCategory == "" {
				cur.ModelCategory = item.ModelCategory
			}
			if cur.Credits == "" {
				cur.Credits = item.Credits
			}
		}
	}
	out := make([]ModelInfo, 0, len(order))
	for _, key := range order {
		out = append(out, *merged[key])
	}
	return out
}

func (s *Service) signedGetAgent(acct *Account, rawURL string, timeout time.Duration) (map[string]any, error) {
	return s.SignedGet(acct, rawURL, nil, timeout, "PromptCenter")
}

func (s *Service) fetchAgentModels(acct *Account, timeout time.Duration) ([]ModelInfo, error) {
	rawURL := s.EP.SnapHost + EPAgentList + "?offset=0&limit=100&is_primary_agent=true"
	listing, err := s.signedGetAgent(acct, rawURL, timeout)
	if err != nil {
		return nil, err
	}
	agents, _ := listing["agents"].([]any)
	agentID := ""
	for _, raw := range agents {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		alias, _ := item["alias"].(map[string]any)
		if str(item["agent_name"]) == "CodeAgent" && str(alias["alias_zh_cn"]) == "智能体" && asBool(item["show_in_ide"]) {
			agentID = str(item["agent_id"])
			break
		}
	}
	if agentID == "" {
		for _, raw := range agents {
			item, _ := raw.(map[string]any)
			if item != nil && asBool(item["is_primary_agent"]) {
				agentID = str(item["agent_id"])
				break
			}
		}
	}
	if agentID == "" && len(agents) > 0 {
		if item, _ := agents[0].(map[string]any); item != nil {
			agentID = str(item["agent_id"])
		}
	}
	if agentID == "" {
		return nil, nil
	}
	detail, err := s.signedGetAgent(acct, s.EP.SnapHost+EPAgentDetail+"?agent_id="+agentID, timeout)
	if err != nil {
		return nil, err
	}
	gpts, _ := detail["gpts"].(map[string]any)
	models, _ := gpts["models"].([]any)
	out := []ModelInfo{}
	for _, raw := range models {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		params, _ := item["model_parameters"].(map[string]any)
		mid := str(item["model_name"])
		if mid == "" {
			mid = str(item["model_id"])
		}
		if mid == "" {
			mid = str(item["model_alias"])
		}
		if mid == "" && params != nil {
			mid = str(params["model_id"])
		}
		if mid == "" {
			continue
		}
		cat := ""
		if params != nil {
			cat = str(params["model_category"])
		}
		if cat == "" {
			cat = str(item["model_category"])
		}
		var supports any
		if params != nil {
			supports = params["supports_images"]
		}
		if supports == nil {
			supports = item["supports_images"]
		}
		info := ModelInfo{ID: mid, Name: mid, ModelCategory: cat, SupportsImages: boolPtr(supports)}
		if params != nil {
			info.ContextWindow = asInt(params["context_window"])
			info.MaxTokens = asInt(params["max_tokens"])
			info.Desc = str(params["model_desc"])
		}
		out = append(out, info)
	}
	return out, nil
}

func (s *Service) fetchBuiltinModels(acct *Account, timeout time.Duration) ([]ModelInfo, error) {
	data, err := s.signedGetAgent(acct, s.EP.SnapHost+EPModelBuiltin, timeout)
	if err != nil {
		return nil, err
	}
	items, _ := data["builtinModels"].([]any)
	out := []ModelInfo{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		mid := str(item["model_id"])
		if mid == "" {
			mid = str(item["model_name"])
		}
		if mid == "" {
			continue
		}
		out = append(out, ModelInfo{
			ID:             mid,
			Name:           mid,
			ContextWindow:  asInt(item["context_window"]),
			MaxTokens:      asInt(item["max_tokens"]),
			Desc:           str(item["model_desc"]),
			SupportsImages: boolPtr(item["supports_images"]),
			ModelCategory:  str(item["model_category"]),
			Credits:        creditLabel(item["credit"]),
		})
	}
	return out, nil
}

func creditLabel(raw any) string {
	rows, _ := raw.([]any)
	for _, r := range rows {
		row, _ := r.(map[string]any)
		if row == nil {
			continue
		}
		slot := str(row["time_slot_id"])
		if slot != "" && slot != "default" {
			continue
		}
		text := strings.ToLower(strings.TrimSpace(str(row["ratio_display"])))
		if !strings.HasSuffix(text, "x") {
			continue
		}
		body := text[:len(text)-1]
		if body == "" {
			continue
		}
		if _, err := json.Number(body).Float64(); err != nil {
			continue
		}
		return "x" + body
	}
	return ""
}

func (s *Service) fetchBenefitModels(acct *Account, timeout time.Duration, autoClaim bool) ([]ModelInfo, error) {
	if autoClaim {
		_, _ = s.SignedPost(acct, s.EP.BenefitHost+EPBenefitClaim, map[string]any{}, nil, timeout, "")
	}
	data, err := s.SignedGet(acct, s.EP.BenefitHost+EPBenefitCfg, nil, timeout, "")
	if err != nil {
		return nil, err
	}
	result, _ := data["result"].(map[string]any)
	items, _ := result["models"].([]any)
	out := []ModelInfo{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		mid := str(item["model_id"])
		if mid == "" {
			mid = str(item["model_name"])
		}
		if mid == "" {
			continue
		}
		name := str(item["model_name"])
		if name == "" {
			name = mid
		}
		out = append(out, ModelInfo{
			ID:             mid,
			Name:           name,
			ContextWindow:  asInt(item["context_window"]),
			MaxTokens:      asInt(item["max_tokens"]),
			Desc:           str(item["model_desc"]),
			Benefit:        true,
			SupportsImages: boolPtr(item["supports_images"]),
			ModelCategory:  str(item["model_category"]),
		})
	}
	return out, nil
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

// FetchModels 三路并行发现并写入账号目录。
func (s *Service) FetchModels(acct *Account, timeout time.Duration, autoClaim bool) []ModelInfo {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	sets := [][]ModelInfo{}
	run := func(fn func() ([]ModelInfo, error)) {
		defer wg.Done()
		items, err := fn()
		if err == nil && len(items) > 0 {
			mu.Lock()
			sets = append(sets, items)
			mu.Unlock()
		}
	}
	wg.Add(3)
	go run(func() ([]ModelInfo, error) { return s.fetchAgentModels(acct, timeout) })
	go run(func() ([]ModelInfo, error) { return s.fetchBuiltinModels(acct, timeout) })
	go run(func() ([]ModelInfo, error) { return s.fetchBenefitModels(acct, timeout, autoClaim) })
	wg.Wait()
	merged := mergeModels(sets)
	if len(merged) == 0 {
		s.mu.Lock()
		if len(acct.Models) > 0 {
			old := acct.Models
			s.mu.Unlock()
			return old
		}
		s.mu.Unlock()
		seeds := make([]ModelInfo, 0, len(SeedModels))
		for _, mid := range SeedModels {
			seeds = append(seeds, seedModelInfo(mid))
		}
		merged = seeds
	}
	s.mu.Lock()
	acct.Models = merged
	acct.ModelBenefit = map[string]bool{}
	for _, m := range merged {
		acct.ModelBenefit[strings.ToLower(m.ID)] = m.Benefit
	}
	acct.ModelsFetchedAt = float64(s.now().UnixNano()) / 1e9
	s.mu.Unlock()
	return merged
}

// EnsureModels 在 TTL 内复用目录，否则重新发现。
func (s *Service) EnsureModels(acct *Account, force bool, timeout time.Duration) []ModelInfo {
	cfg := LoadConfig(s.AccountsDir)
	ttl := cfg.ModelsTTLSeconds
	if ttl <= 0 {
		ttl = 300
	}
	if ttl > 3600 {
		ttl = 3600
	}
	acct.modelsMu.Lock()
	defer acct.modelsMu.Unlock()
	s.mu.Lock()
	age := float64(s.now().UnixNano())/1e9 - acct.ModelsFetchedAt
	hasModels := len(acct.Models) > 0
	s.mu.Unlock()
	if hasModels && !force && age < ttl {
		return acct.Models
	}
	items := s.FetchModels(acct, timeout, cfg.BenefitAutoClaim)
	return items
}

// InvalidateModels 清空所有账号的模型目录缓存。
func (s *Service) InvalidateModels() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, acct := range s.accounts {
		acct.Models = nil
		acct.ModelBenefit = nil
		acct.ModelsFetchedAt = 0
	}
	s.saveStateLocked()
}

// ModelEntries 返回 /v1/models 的条目（所有账号并集 + 种子）。
func (s *Service) ModelEntries() []map[string]any {
	return s.modelEntries(true)
}

// CachedModelEntries 只读各账号已缓存的模型列表，不刷新 token、不访问上游；
// 尚未缓存任何账号目录时与 ModelEntries 一样回落到内置种子。
func (s *Service) CachedModelEntries() []map[string]any {
	return s.modelEntries(false)
}

func (s *Service) modelEntries(fetch bool) []map[string]any {
	s.ensureLoaded()
	accounts := s.Accounts()
	sets := [][]ModelInfo{}
	for _, acct := range accounts {
		if fetch {
			_ = s.ensureToken(acct)
			_ = s.EnsureModels(acct, false, 8*time.Second)
		}
		s.mu.Lock()
		models := append([]ModelInfo(nil), acct.Models...)
		s.mu.Unlock()
		if len(models) > 0 {
			sets = append(sets, models)
		}
	}
	merged := mergeModels(sets)
	if len(merged) == 0 {
		seeds := make([]ModelInfo, 0, len(SeedModels))
		for _, mid := range SeedModels {
			seeds = append(seeds, seedModelInfo(mid))
		}
		merged = mergeModels([][]ModelInfo{seeds})
	}
	now := s.now().Unix()
	out := make([]map[string]any, 0, len(merged))
	for _, item := range merged {
		entry := map[string]any{
			"id":       item.ID,
			"object":   "model",
			"created":  now,
			"owned_by": "codearts",
			"provider": "codearts",
			"name":     firstNonEmpty(item.Name, item.ID),
		}
		ctx := item.ContextWindow
		outTokens := item.MaxTokens
		if ctx > 0 {
			entry["context_window"] = ctx
			entry["context_length"] = ctx
			entry["max_input_tokens"] = ctx
		}
		if outTokens > 0 {
			entry["max_tokens"] = outTokens
			entry["max_output_tokens"] = outTokens
			entry["max_completion_tokens"] = outTokens
			entry["max_output"] = outTokens
		}
		if item.Benefit {
			entry["benefit"] = true
		}
		if item.Credits != "" {
			entry["credits"] = item.Credits
		}
		vision := knownVision(item.ID)
		if item.SupportsImages != nil {
			vision = *item.SupportsImages
		}
		inputs := []string{"text"}
		if vision {
			inputs = append(inputs, "image")
		}
		entry["capabilities"] = map[string]any{"vision": vision, "tool_calls": true}
		entry["supports_vision"] = vision
		entry["supports_images"] = vision
		entry["supports_tool_calls"] = true
		entry["vision"] = vision
		entry["multimodal"] = vision
		entry["abilities"] = map[string]any{"vision": vision, "functionCall": true, "function_call": true}
		entry["input_modalities"] = inputs
		entry["output_modalities"] = []string{"text"}
		entry["modalities"] = map[string]any{"input": inputs, "output": []string{"text"}}
		entry["architecture"] = map[string]any{
			"input_modalities":  inputs,
			"output_modalities": []string{"text"},
			"modality":          strings.Join(inputs, "+") + "->text",
		}
		if item.Desc != "" {
			entry["description"] = item.Desc
		}
		if item.ModelCategory != "" {
			entry["category"] = item.ModelCategory
		}
		if efforts, ok := reasoningEfforts[strings.ToLower(item.ID)]; ok {
			entry["reasoning_efforts"] = efforts
			entry["supports_reasoning"] = true
			capabilities, _ := entry["capabilities"].(map[string]any)
			capabilities["reasoning"] = true
		}
		if strings.ToLower(item.ID) == "glm-5.3-flash" {
			entry["reasoning_can_disable"] = false
			entry["always_reasoning"] = true
		}
		out = append(out, entry)
	}
	return out
}

// ModelsMeta 返回目录元信息。
func (s *Service) ModelsMeta() map[string]any {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	var maxStamp float64
	for _, acct := range s.accounts {
		if acct.ModelsFetchedAt > maxStamp {
			maxStamp = acct.ModelsFetchedAt
		}
	}
	var fetched any
	if maxStamp > 0 {
		fetched = int64(maxStamp)
	}
	return map[string]any{
		"source":     "codearts",
		"fetched_at": fetched,
		"stale":      false,
		"accounts":   len(s.accounts),
	}
}

// RefreshModels 强制刷新所有账号目录。
func (s *Service) RefreshModels() map[string]any {
	s.ensureLoaded()
	accounts := s.Accounts()
	for _, acct := range accounts {
		_ = s.ensureToken(acct)
		_ = s.EnsureModels(acct, true, 20*time.Second)
	}
	entries := s.ModelEntries()
	return map[string]any{
		"ok":      true,
		"models":  len(entries),
		"catalog": s.ModelsMeta(),
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ = sort.Strings
