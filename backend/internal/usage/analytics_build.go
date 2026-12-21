package usage

import "sort"

// 本文件承担 ComputeAnalytics 的合并与输出整形：按当前规范// _merge_analytics_halves / _build_key_rows / _top_models。

type analyticsMergedAcct struct {
	uid          string
	nickname     string
	realm        string
	domain       string
	window       *analyticsStat
	allTime      *analyticsStat
	windowModels *analyticsModelMap
	allModels    *analyticsModelMap
	fromPool     bool
}

type analyticsMergedModel struct {
	model   string
	window  *analyticsStat
	allTime *analyticsStat
}

type analyticsMergedKey struct {
	key          string
	window       *analyticsStat
	allTime      *analyticsStat
	windowModels *analyticsModelMap
	allModels    *analyticsModelMap
	realms       map[string]int
	lastAt       float64
}

type analyticsMerged struct {
	windowSummary *analyticsStat
	allSummary    *analyticsStat
	accts         []*analyticsMergedAcct
	models        []*analyticsMergedModel
	keys          map[string]*analyticsMergedKey
	keyOrder      []string
}

func analyticsCloneRealms(src map[string]int) map[string]int {
	out := make(map[string]int, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// analyticsMergeHalves 对齐 _merge_analytics_halves：把 all-time 半与窗口半
// 拼成每份输出条目。shared 表示没有窗口（窗口半就是 all-time 半的副本）。
func analyticsMergeHalves(all, win *analyticsMaps, shared bool) *analyticsMerged {
	out := &analyticsMerged{
		windowSummary: analyticsNewStat(),
		allSummary:    all.Summary.clone(),
		keys:          map[string]*analyticsMergedKey{},
	}
	if shared {
		out.windowSummary = all.Summary.clone()
	} else {
		out.windowSummary = win.Summary.clone()
	}

	for _, uid := range all.AcctOrder {
		e := all.Accts[uid]
		var windowStat *analyticsStat
		var windowModels *analyticsModelMap
		if shared {
			windowStat = e.Stat.clone()
			windowModels = e.Models.clone()
		} else if we := win.Accts[uid]; we != nil {
			windowStat = we.Stat.clone()
			windowModels = we.Models.clone()
		} else {
			windowStat = analyticsNewStat()
			windowModels = analyticsNewModelMap()
		}
		out.accts = append(out.accts, &analyticsMergedAcct{
			uid: uid, nickname: uid, realm: e.Realm, domain: "",
			window: windowStat, allTime: e.Stat.clone(),
			windowModels: windowModels, allModels: e.Models.clone(),
		})
	}

	for _, mid := range all.ModelOrder {
		e := all.Models[mid]
		var windowStat *analyticsStat
		if shared {
			windowStat = e.Stat.clone()
		} else if we := win.Models[mid]; we != nil {
			windowStat = we.Stat.clone()
		} else {
			windowStat = analyticsNewStat()
		}
		out.models = append(out.models, &analyticsMergedModel{
			model: mid, window: windowStat, allTime: e.Stat.clone(),
		})
	}

	for _, kid := range all.KeyOrder {
		km := all.Keys[kid]
		var windowStat *analyticsStat
		var windowModels *analyticsModelMap
		if shared {
			windowStat = km.Stat.clone()
			windowModels = km.Models.clone()
		} else if wk := win.Keys[kid]; wk != nil {
			windowStat = wk.Stat.clone()
			windowModels = wk.Models.clone()
		} else {
			windowStat = analyticsNewStat()
			windowModels = analyticsNewModelMap()
		}
		out.keys[kid] = &analyticsMergedKey{
			key: kid, window: windowStat, allTime: km.Stat.clone(),
			windowModels: windowModels, allModels: km.Models.clone(),
			realms: analyticsCloneRealms(km.Realms), lastAt: km.LastAt,
		}
		out.keyOrder = append(out.keyOrder, kid)
	}
	return out
}

type analyticsKeyRow struct {
	key           string
	name          string
	realm         string
	enabled       bool
	source        string
	window        *analyticsStat
	allTime       *analyticsStat
	windowModels  *analyticsModelMap
	allModels     *analyticsModelMap
	realms        map[string]int
	lastAt        float64
	omitModelCost bool
}

func analyticsNewKeyRow(key, name, realm string, enabled bool, source string) *analyticsKeyRow {
	return &analyticsKeyRow{
		key: key, name: name, realm: realm, enabled: enabled, source: source,
		window: analyticsNewStat(), allTime: analyticsNewStat(),
		windowModels: analyticsNewModelMap(), allModels: analyticsNewModelMap(),
		realms: map[string]int{},
	}
}

func (kr *analyticsKeyRow) adopt(km *analyticsMergedKey) {
	kr.window = km.window
	kr.allTime = km.allTime
	kr.windowModels = km.windowModels
	kr.allModels = km.allModels
	kr.realms = km.realms
	kr.lastAt = km.lastAt
}

// analyticsMergeModelsNoCost 对齐 _build_key_rows 里未知 key 的模型合并：
// 目标桶只有 requests/tokens/reasoning 三个字段（不带 cost_cny）。
func analyticsMergeModelsNoCost(dst, src *analyticsModelMap) {
	for _, mid := range src.Order {
		s := src.Entries[mid]
		d := dst.Entries[mid]
		if d == nil {
			d = &analyticsModelStat{}
			dst.Entries[mid] = d
			dst.Order = append(dst.Order, mid)
		}
		d.Requests += s.Requests
		d.Tokens += s.Tokens
		d.Reasoning += s.Reasoning
	}
}

// analyticsTopModels 对齐 _top_models：取前 5 个模型，其余并成「(其他)」。
func analyticsTopModels(m *analyticsModelMap) ([]map[string]any, any) {
	items := make([]string, len(m.Order))
	copy(items, m.Order)
	sort.SliceStable(items, func(i, j int) bool {
		a, b := m.Entries[items[i]], m.Entries[items[j]]
		if a.Tokens != b.Tokens {
			return a.Tokens > b.Tokens
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return items[i] < items[j]
	})
	n := analyticsKeyModelTopN
	if len(items) < n {
		n = len(items)
	}
	head := make([]map[string]any, 0, n)
	for _, mid := range items[:n] {
		s := m.Entries[mid]
		head = append(head, map[string]any{
			"model":     mid,
			"requests":  s.Requests,
			"tokens":    s.Tokens,
			"reasoning": s.Reasoning,
		})
	}
	if len(items) <= n {
		return head, nil
	}
	var requests, tokens, reasoning int
	for _, mid := range items[n:] {
		s := m.Entries[mid]
		requests += s.Requests
		tokens += s.Tokens
		reasoning += s.Reasoning
	}
	other := map[string]any{
		"model":     "(其他)",
		"other":     true,
		"models":    len(items) - n,
		"requests":  requests,
		"tokens":    tokens,
		"reasoning": reasoning,
	}
	return head, other
}

type analyticsKeyRowOut struct {
	row  *analyticsKeyRow
	data map[string]any
}

// analyticsBuildKeyRows 对齐 _build_key_rows：配置的 key、日志里见过的
// key，以及 __before_keys__ / __no_key__ / __unknown_key__ 三个桶。
func analyticsBuildKeyRows(keyMap map[string]*analyticsMergedKey, keyOrder []string,
	realmFilter string, keys []AnalyticsKeyInfo) []map[string]any {
	rows := map[string]*analyticsKeyRow{}
	var order []string
	put := func(kr *analyticsKeyRow) {
		if _, ok := rows[kr.key]; !ok {
			order = append(order, kr.key)
		}
		rows[kr.key] = kr
	}

	for _, k := range keys {
		if k.Key == "" {
			continue
		}
		declared := k.Realm
		// 绑定在另一出口的 key 不可能在本视图里有行。
		if realmFilter != "" && declared != "" && declared != realmFilter {
			continue
		}
		name := k.Name
		if name == "" {
			name = k.Key
		}
		source := k.Source
		if source == "" {
			source = "panel"
		}
		put(analyticsNewKeyRow(k.Key, name, declared, k.Enabled, source))
	}

	// 启动参数里的 key 不在任何设置文件里，只有日志确实用过它才给一行。
	if _, ok := keyMap["launcher"]; ok {
		if _, exists := rows["launcher"]; !exists {
			put(analyticsNewKeyRow("launcher", "启动参数", "", true, "launcher"))
		}
	}

	var unknown *analyticsKeyRow
	for _, kid := range keyOrder {
		km := keyMap[kid]
		switch kid {
		case analyticsKeyBucketBefore:
			r := analyticsNewKeyRow(kid, "(切换前)", "", false, "bucket")
			r.adopt(km)
			put(r)
		case analyticsKeyBucketAnon:
			r := analyticsNewKeyRow(kid, "(无 key)", "", false, "bucket")
			r.adopt(km)
			put(r)
		default:
			if existing, ok := rows[kid]; ok {
				existing.adopt(km)
				continue
			}
			if unknown == nil {
				unknown = analyticsNewKeyRow(analyticsKeyBucketUnknown, "(未知 key)", "", false, "bucket")
				unknown.omitModelCost = true
				put(unknown)
			}
			unknown.window.add(km.window)
			unknown.allTime.add(km.allTime)
			analyticsMergeModelsNoCost(unknown.windowModels, km.windowModels)
			analyticsMergeModelsNoCost(unknown.allModels, km.allModels)
			for rr, count := range km.realms {
				unknown.realms[rr] += count
			}
			if km.lastAt > unknown.lastAt {
				unknown.lastAt = km.lastAt
			}
		}
	}

	out := make([]analyticsKeyRowOut, 0, len(order))
	for _, kid := range order {
		row := rows[kid]
		if row.source == "panel" && !row.enabled &&
			row.window.Requests == 0 && row.window.Errors == 0 {
			continue
		}
		row.window.finalize()
		row.allTime.finalize()
		modelsList, modelsOther := analyticsTopModels(row.windowModels)
		nonEmptyRealms := 0
		for rr := range row.realms {
			if rr != "" {
				nonEmptyRealms++
			}
		}
		includeCost := !row.omitModelCost
		data := map[string]any{
			"key":           row.key,
			"name":          row.name,
			"realm":         row.realm,
			"enabled":       row.enabled,
			"source":        row.source,
			"window":        row.window.toMap(),
			"all_time":      row.allTime.toMap(),
			"window_models": row.windowModels.toAny(includeCost),
			"all_models":    row.allModels.toAny(includeCost),
			"realms":        row.realms,
			"last_at":       row.lastAt,
			"models":        modelsList,
			"models_other":  modelsOther,
			"cross_realm":   nonEmptyRealms > 1,
		}
		out = append(out, analyticsKeyRowOut{row: row, data: data})
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].row, out[j].row
		if a.window.TotalTokens != b.window.TotalTokens {
			return a.window.TotalTokens > b.window.TotalTokens
		}
		if a.allTime.TotalTokens != b.allTime.TotalTokens {
			return a.allTime.TotalTokens > b.allTime.TotalTokens
		}
		return a.name < b.name
	})
	res := make([]map[string]any, 0, len(out))
	for _, r := range out {
		res = append(res, r.data)
	}
	return res
}
