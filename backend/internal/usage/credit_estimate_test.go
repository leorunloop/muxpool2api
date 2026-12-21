package usage

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

// sampleUsagePricedModel 是 pricing.json 里必然有价的一档模型：USD 计价，
// 输入/输出单价都非零，用来验证「上游没回 credit 时按价目表折算」。
const sampleUsagePricedModel = "gpt-5.6-luna"

func creditTestPricing(t *testing.T) *Pricing {
	t.Helper()
	pricePath, err := filepath.Abs(filepath.Join("..", "..", "..", "pricing", "pricing.json"))
	if err != nil {
		t.Fatalf("pricing path: %v", err)
	}
	if _, err := os.Stat(pricePath); err != nil {
		t.Skipf("pricing.json missing: %v", err)
	}
	t.Setenv("MUXPOOL2API_PRICING_FILE", pricePath)
	// 定价表只从 MUXPOOL2API_PRICING_FILE 读；账号目录用来读 markup 覆盖，空目录即可。
	return NewPricing(t.TempDir(), t.TempDir())
}

func creditTestRow() *Row {
	return &Row{
		At:           1797400000,
		Model:        sampleUsagePricedModel,
		Kind:         "chat",
		Realm:        "intl",
		PromptTokens: 1000,
		CachedTokens: 200,
		CompTokens:   500,
	}
}

// 上游回过 credit 就以上游为准：既不估算，也不受价目表影响。
func TestEstimateCreditPrefersUpstream(t *testing.T) {
	p := creditTestPricing(t)
	r := creditTestRow()
	r.Credit = 3.5
	got, ok := p.EstimateCredit(r)
	if !ok || got != 3.5 {
		t.Fatalf("EstimateCredit = (%v, %v), want (3.5, true)", got, ok)
	}
}

// 核心回归：cost_policy 只是「上游不按积分计价」的标记，不代表没有单价；
// 估算必须忽略它，并按各渠道官方换算率（quwork 100、trae 40、codearts/doubaowork 20）折算。
func TestEstimateCreditIgnoresCostPolicyAndUsesRealmRate(t *testing.T) {
	p := creditTestPricing(t)
	base := creditTestRow()
	base.Realm = "codearts"
	base.CostPolicy = ""
	cost := p.CostForRow(base, false)
	if !cost.Known || cost.CNY <= 0 {
		t.Fatalf("基准模型应命中定价表，cost=%+v", cost)
	}

	cases := []struct {
		realm  string
		policy string
		rate   float64
	}{
		{"codearts", "codearts:unpriced", 20.0},
		{"doubaowork", "doubaowork:unpriced", 20.0},
		{"trae", "trae:unpriced", 40.0},
		{"quwork", "quwork:unpriced", 100.0},
	}
	for _, tc := range cases {
		r := creditTestRow()
		r.Realm = tc.realm
		r.CostPolicy = tc.policy
		got, ok := p.EstimateCredit(r)
		want := cost.CNY * tc.rate
		if !ok || math.Abs(got-want) > 1e-9 {
			t.Fatalf("realm=%s policy=%s: got=(%v,%v), want %v", tc.realm, tc.policy, got, ok, want)
		}
	}
}

// 估算不逐行四舍五入：小额行不能被抹成 0。
func TestEstimateCreditKeepsSubCentPrecision(t *testing.T) {
	p := creditTestPricing(t)
	r := creditTestRow()
	r.PromptTokens = 1
	r.CachedTokens = 0
	r.CompTokens = 0
	got, ok := p.EstimateCredit(r)
	if !ok || got <= 0 {
		t.Fatalf("单 token 也应有正的估算值：got=(%v,%v)", got, ok)
	}
	if math.Round(got*100)/100 != 0 {
		t.Fatalf("用例本身应小于 0.01 积分，got=%v", got)
	}
}

// 价目表里没有的模型：有 Token 时走保底 Token 换算；0 Token 时返回 (0, false)。
func TestEstimateCreditUnknownModelTokenFallback(t *testing.T) {
	p := creditTestPricing(t)
	r := creditTestRow()
	r.Model = "no-such-model-xyz"
	r.Realm = "quwork"
	got, ok := p.EstimateCredit(r)
	// uncached=800, cached=200, out=500 -> (800*1 + 200*0.2 + 500*4)/1e6 * 100 = 0.284
	want := (800.0*1.0 + 200.0*0.2 + 500.0*4.0) / 1_000_000.0 * 100.0
	if !ok || math.Abs(got-want) > 1e-9 {
		t.Fatalf("未知模型有 Token 应走保底换算：got=(%v,%v), want %v", got, ok, want)
	}

	empty := creditTestRow()
	empty.Model = "no-such-model-xyz"
	empty.PromptTokens = 0
	empty.CachedTokens = 0
	empty.CompTokens = 0
	empty.TotalTokens = 0
	if got, ok := p.EstimateCredit(empty); ok || got != 0 {
		t.Fatalf("未知模型且 0 Token 应 ok=false，got=(%v,%v)", got, ok)
	}
}

// RowCredit：上游真实值原样保留；历史 estimated 与零 credit 聊天行按新公式重算；
// 非聊天/失败/中断行不估算。
func TestRowCreditRules(t *testing.T) {
	p := creditTestPricing(t).NewSession()

	upstream := creditTestRow()
	upstream.Credit = 2
	upstream.CreditSource = "upstream"
	if got := RowCredit(upstream, p); got != 2 {
		t.Fatalf("上游 credit 应原样返回，got %v", got)
	}

	// 历史写入的 estimated 旧值应按当前公式重算，避免新旧口径混杂。
	estimated := creditTestRow()
	estimated.Realm = "quwork"
	estimated.Credit = 0.0001
	estimated.CreditSource = "estimated"
	wantEst, _ := p.EstimateCredit(estimated)
	if got := RowCredit(estimated, p); math.Abs(got-wantEst) > 1e-9 {
		t.Fatalf("历史 estimated 行应按当前公式重算，got %v want %v", got, wantEst)
	}

	chat := creditTestRow()
	if got := RowCredit(chat, p); got <= 0 {
		t.Fatalf("零 credit 的聊天行应估算出正数，got %v", got)
	}

	media := creditTestRow()
	media.Kind = "image"
	if got := RowCredit(media, p); got != 0 {
		t.Fatalf("非聊天行不估算，got %v", got)
	}

	failed := creditTestRow()
	failed.Outcome = "failed"
	if got := RowCredit(failed, p); got != 0 {
		t.Fatalf("失败行不估算，got %v", got)
	}

	aborted := creditTestRow()
	aborted.Outcome = "upstream_aborted"
	if got := RowCredit(aborted, p); got != 0 {
		t.Fatalf("上游中断行不估算，got %v", got)
	}

	if got := RowCredit(nil, p); got != 0 {
		t.Fatalf("nil 行应返回 0，got %v", got)
	}
	if got := RowCredit(chat, nil); got != 0 {
		t.Fatalf("nil 定价会话应返回 0（不 panic），got %v", got)
	}
}

// 跨入口一致性：Snapshot、Analytics、Timeseries、Recent 明细加总必须严格一致。
func TestCreditTotalsConsistentAcrossAllViews(t *testing.T) {
	p := creditTestPricing(t)

	up := *creditTestRow()
	up.Account = "a1"
	up.Realm = "cn"
	up.Credit = 2
	up.CreditSource = "upstream"

	qw := *creditTestRow()
	qw.Account = "a2"
	qw.Realm = "quwork"
	qw.CostPolicy = "quwork:unpriced"
	qw.Credit = 0.001 // 模拟历史旧公式写死的 estimated 值
	qw.CreditSource = "estimated"

	tr := *creditTestRow()
	tr.Account = "a3"
	tr.Realm = "trae"
	tr.CostPolicy = "trae:unpriced"
	tr.Model = "no-such-model-xyz" // 未收录模型，走 Token 保底

	rows := []Row{up, qw, tr}

	snap := BuildSnapshot(rows, SnapshotOptions{Realm: "all"}, p)
	snapTotal := asFloat(snap["credit"])

	analytics := ComputeAnalytics(rows, AnalyticsOptions{Realm: "all"}, p, nil, nil)
	summaryMap := analytics["summary"].(map[string]any)["window"].(map[string]any)
	analyticsTotal := asFloat(summaryMap["credit"])

	ts := BuildTimeseries(rows, TimeseriesOptions{
		Realm: "all", Lo: up.At - 60, Hi: up.At + 60, Step: 3600, Pricing: p,
	})
	var tsTotal float64
	for _, b := range ts["series"].([]*seriesBucket) {
		tsTotal += b.Credit
	}

	recent := RecentUsage(rows, 100, 1, p)
	var recentTotal float64
	for _, item := range recent["rows"].([]any) {
		recentTotal += asFloat(item.(map[string]any)["credit"])
	}

	if math.Abs(snapTotal-analyticsTotal) > 1e-6 {
		t.Fatalf("Snapshot(%v) != Analytics(%v)", snapTotal, analyticsTotal)
	}
	if math.Abs(snapTotal-tsTotal) > 1e-6 {
		t.Fatalf("Snapshot(%v) != Timeseries(%v)", snapTotal, tsTotal)
	}
	if math.Abs(snapTotal-recentTotal) > 1e-5 {
		t.Fatalf("Snapshot(%v) != sum(Recent)(%v)", snapTotal, recentTotal)
	}
}
