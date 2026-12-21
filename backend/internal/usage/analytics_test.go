package usage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// analyticsFixtureDir 是开发机上的对拍夹具目录；仓库里不带这些文件。
const analyticsFixtureDir = "/tmp/muxpool2api-dev-data/m3-analytics"

type analyticsFixtureScenario struct {
	Name  string   `json:"name"`
	Realm *string  `json:"realm"`
	Since *float64 `json:"since"`
	Until *float64 `json:"until"`
}

type analyticsFixtureManifest struct {
	Now       float64                    `json:"now"`
	Scenarios []analyticsFixtureScenario `json:"scenarios"`
}

func analyticsReadFixtureRows(t *testing.T) []Row {
	t.Helper()
	fh, err := os.Open(filepath.Join(analyticsFixtureDir, "usage", "usage.jsonl"))
	if err != nil {
		t.Skipf("analytics fixture missing: %v", err)
	}
	defer func() { _ = fh.Close() }()
	var rows []Row
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		r, err := ParseRow([]byte(line))
		if err != nil {
			t.Fatalf("ParseRow: %v", err)
		}
		rows = append(rows, *r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan fixture: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("empty analytics fixture")
	}
	return rows
}

func analyticsTestPricing(t *testing.T, accountsDir string) *Pricing {
	t.Helper()
	pricePath, err := filepath.Abs(filepath.Join("..", "..", "..", "pricing", "pricing.json"))
	if err != nil {
		t.Fatalf("pricing path: %v", err)
	}
	if _, err := os.Stat(pricePath); err != nil {
		t.Skipf("pricing.json missing: %v", err)
	}
	t.Setenv("MUXPOOL2API_PRICING_FILE", pricePath)
	return NewPricing(analyticsFixtureDir, accountsDir)
}

func analyticsReadExpected(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(analyticsFixtureDir, name)) //nolint:gosec // 固定本机夹具路径
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", name, err)
	}
	return out
}

func analyticsNormalize(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json.Unmarshal round trip: %v", err)
	}
	return out
}

func analyticsNear(got, want float64) bool {
	if got == want {
		return true
	}
	if math.IsNaN(got) || math.IsNaN(want) || math.IsInf(got, 0) || math.IsInf(want, 0) {
		return false
	}
	return math.Abs(got-want) <= 1e-9*math.Max(1, math.Abs(want))
}

// analyticsCompareJSON 递归比较两个 JSON 值：数字允许 1e-9 相对误差，
// 其余类型（字符串、布尔、null、键名、数组长度）必须完全一致。
//
// 例外：所有 "credit" 叶子都不比较。expected_*.json 是旧 Python 口径的产物，
// 那里「上游没回 credit」的行一律记 0；而 M5 之后按用户要求改成「上游没算就
// 本地按价目表估算」，两边必然不等。这条口径由 credit_estimate_test.go 里的
// TestEstimateCredit* / TestRowCreditRules / TestFoldSnapshotEstimatesCredit
// 覆盖，本对拍继续严格校验 requests/tokens/cost/keys 等未变维度。
func analyticsCompareJSON(t *testing.T, name string, got, want any) {
	t.Helper()
	var problems []string
	var walk func(path string, g, w any)
	walk = func(path string, g, w any) {
		if len(problems) >= 30 {
			return
		}
		switch wv := w.(type) {
		case map[string]any:
			gm, ok := g.(map[string]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: want object, got %T", path, g))
				return
			}
			var keys []string
			for k := range wv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if k == "credit" {
					continue
				}
				gchild, ok := gm[k]
				if !ok {
					problems = append(problems, fmt.Sprintf("%s.%s: missing", path, k))
					continue
				}
				walk(path+"."+k, gchild, wv[k])
			}
			for k := range gm {
				if k == "credit" {
					continue
				}
				if _, ok := wv[k]; !ok {
					problems = append(problems, fmt.Sprintf("%s.%s: unexpected", path, k))
				}
			}
		case []any:
			ga, ok := g.([]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: want array, got %T", path, g))
				return
			}
			if len(ga) != len(wv) {
				problems = append(problems, fmt.Sprintf("%s: length got %d want %d", path, len(ga), len(wv)))
			}
			for i := 0; i < len(ga) && i < len(wv); i++ {
				walk(fmt.Sprintf("%s[%d]", path, i), ga[i], wv[i])
			}
		case float64:
			gf, ok := g.(float64)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: want number %v, got %T %v", path, wv, g, g))
				return
			}
			if !analyticsNear(gf, wv) {
				problems = append(problems, fmt.Sprintf("%s: got %v want %v", path, gf, wv))
			}
		default:
			if !reflect.DeepEqual(g, w) {
				problems = append(problems, fmt.Sprintf("%s: got %#v want %#v", path, g, w))
			}
		}
	}
	walk("$", got, want)
	if len(problems) > 0 {
		t.Errorf("%s: %d mismatch(es):\n%s", name, len(problems), strings.Join(problems, "\n"))
	}
}

func analyticsLoadKeys(t *testing.T) []AnalyticsKeyInfo {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(analyticsFixtureDir, "accounts-keys", "settings.json"))
	if err != nil {
		t.Skipf("keys fixture missing: %v", err)
	}
	var settings struct {
		APIKeys []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Realm   string `json:"realm"`
			Enabled *bool  `json:"enabled"`
		} `json:"api_keys"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	out := make([]AnalyticsKeyInfo, 0, len(settings.APIKeys))
	for _, k := range settings.APIKeys {
		enabled := true
		if k.Enabled != nil {
			enabled = *k.Enabled
		}
		out = append(out, AnalyticsKeyInfo{Key: k.ID, Name: k.Name, Realm: k.Realm, Enabled: enabled, Source: "panel"})
	}
	return out
}

func analyticsFixtureAccounts() []AnalyticsAccountInfo {
	return []AnalyticsAccountInfo{
		{UID: "acctA", Nickname: "甲账号", Realm: "intl", Domain: "intl.example"},
		{UID: "acctB", Nickname: "乙账号", Realm: "cn", Domain: "cn.example"},
		{UID: "ghost", Nickname: "幽灵账号", Realm: "cn", Domain: "ghost.example"},
	}
}

func TestAnalyticsMatchesPythonFixtures(t *testing.T) {
	rows := analyticsReadFixtureRows(t)
	rawManifest, err := os.ReadFile(filepath.Join(analyticsFixtureDir, "manifest.json"))
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	var manifest analyticsFixtureManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	accountsDir := filepath.Join(analyticsFixtureDir, "accounts")
	pricing := analyticsTestPricing(t, accountsDir)

	for _, sc := range manifest.Scenarios {
		t.Run(strings.TrimSuffix(sc.Name, ".json"), func(t *testing.T) {
			opts := AnalyticsOptions{Now: manifest.Now, Since: sc.Since, Until: sc.Until}
			if sc.Realm != nil {
				opts.Realm = *sc.Realm
			}
			got := analyticsNormalize(t, ComputeAnalytics(rows, opts, pricing, nil, nil))
			want := analyticsReadExpected(t, sc.Name)
			analyticsCompareJSON(t, sc.Name, got, want)
		})
	}

	t.Run("keys", func(t *testing.T) {
		keysPricing := analyticsTestPricing(t, filepath.Join(analyticsFixtureDir, "accounts-keys"))
		keys := analyticsLoadKeys(t)
		cases := []struct{ name, realm string }{
			{"expected_keys_all.json", ""},
			{"expected_keys_intl.json", "intl"},
			{"expected_keys_cn.json", "cn"},
		}
		for _, c := range cases {
			got := analyticsNormalize(t, ComputeAnalytics(rows,
				AnalyticsOptions{Realm: c.realm, Now: manifest.Now}, keysPricing, nil, keys))
			analyticsCompareJSON(t, c.name, got, analyticsReadExpected(t, c.name))
		}
	})

	t.Run("accounts", func(t *testing.T) {
		accounts := analyticsFixtureAccounts()
		cases := []struct{ name, realm string }{
			{"expected_accounts_all.json", ""},
			{"expected_accounts_intl.json", "intl"},
			{"expected_accounts_cn.json", "cn"},
		}
		for _, c := range cases {
			got := analyticsNormalize(t, ComputeAnalytics(rows,
				AnalyticsOptions{Realm: c.realm, Now: manifest.Now}, pricing, accounts, nil))
			analyticsCompareJSON(t, c.name, got, analyticsReadExpected(t, c.name))
		}
	})
}

func TestAnalyticsEmptyInput(t *testing.T) {
	pricing := analyticsTestPricing(t, filepath.Join(analyticsFixtureDir, "accounts"))
	got := ComputeAnalytics(nil, AnalyticsOptions{Now: 1797400000}, pricing, nil, nil)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if obj["realm"] != "all" {
		t.Errorf("realm = %v", obj["realm"])
	}
	for _, k := range []string{"window", "usd_cny", "summary", "accounts", "models", "keys"} {
		if _, ok := obj[k]; !ok {
			t.Errorf("missing key %q", k)
		}
	}
	for _, k := range []string{"accounts", "models", "keys"} {
		arr, ok := obj[k].([]any)
		if !ok || len(arr) != 0 {
			t.Errorf("%s = %#v, want empty array", k, obj[k])
		}
	}
	win := obj["window"].(map[string]any)
	if win["since"] != nil || win["until"] != nil {
		t.Errorf("window = %#v, want null bounds", win)
	}
}

// TestAnalyticsScratchFixture 用开发机上更早的那份 30 行随机 fixture 对拍。
func TestAnalyticsScratchFixture(t *testing.T) {
	dir := "/tmp/muxpool2api-dev-data/m3-scratch"
	expectedPath := filepath.Join(analyticsFixtureDir, "expected_scratch.json")
	raw, err := os.ReadFile(expectedPath) //nolint:gosec // 固定本机夹具路径
	if err != nil {
		t.Skipf("scratch expected missing: %v", err)
	}
	fh, err := os.Open(filepath.Join(dir, "usage", "usage.jsonl"))
	if err != nil {
		t.Skipf("scratch fixture missing: %v", err)
	}
	defer func() { _ = fh.Close() }()
	var rows []Row
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		r, err := ParseRow([]byte(line))
		if err != nil {
			t.Fatalf("ParseRow: %v", err)
		}
		rows = append(rows, *r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("unmarshal expected: %v", err)
	}
	pricing := analyticsTestPricing(t, filepath.Join(dir, "accounts"))
	got := analyticsNormalize(t, ComputeAnalytics(rows, AnalyticsOptions{Now: 1797400000}, pricing, nil, nil))
	analyticsCompareJSON(t, "expected_scratch.json", got, want)
}

func TestAnalyticsRealmFallbackEdges(t *testing.T) {
	t.Setenv("MUXPOOL2API_PROXY_DEFAULT_REALM", "cn")
	if got := analyticsRowRealm(&Row{}, nil, analyticsCurrentRealm()); got != "intl" {
		t.Errorf("empty row realm = %q, want intl", got)
	}
	if got := analyticsRowRealm(&Row{Model: "mystery-model"}, nil, "cn"); got != "cn" {
		t.Errorf("unknown model realm = %q, want current realm cn", got)
	}
	if got := analyticsRowRealm(&Row{Model: "gpt-6-astra"}, nil, "cn"); got != "intl" {
		t.Errorf("gpt model realm = %q, want intl", got)
	}
	if got := analyticsRowRealm(&Row{Model: "minimax-m3"}, nil, "intl"); got != "cn" {
		t.Errorf("minimax model realm = %q, want cn", got)
	}
}
