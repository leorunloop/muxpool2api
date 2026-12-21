package server

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// newCreditRecorderTestPlane 造一个只关心记账的 DataPlane：账号目录为空、
// 用量目录是 t.TempDir()，定价表指向仓库里的 pricing/pricing.json。
func newCreditRecorderTestPlane(t *testing.T) *DataPlane {
	t.Helper()
	pricePath, err := filepath.Abs(filepath.Join("..", "..", "..", "pricing", "pricing.json"))
	if err != nil {
		t.Fatalf("pricing path: %v", err)
	}
	if _, err := os.Stat(pricePath); err != nil {
		t.Skipf("pricing.json missing: %v", err)
	}
	t.Setenv("MUXPOOL2API_PRICING_FILE", pricePath)

	accountsDir := t.TempDir()
	cfg := &config.Config{AccountsDir: accountsDir, UsageDir: t.TempDir()}
	pool := core.NewPool(accountsDir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{}))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), core.OpenSettings(accountsDir),
		core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	t.Cleanup(dp.Close)
	return dp
}

func creditTestRecorder(dp *DataPlane, realm string, totals usageTotals) *usageRecorder {
	return &usageRecorder{
		d:        dp,
		realm:    realm,
		model:    "gpt-5.6-luna",
		kind:     "chat",
		stream:   true,
		start:    time.Now(),
		totals:   totals,
		hasUsage: true,
	}
}

// 上游没回 credit 的完成行：写入时就该带上本地估算值和 credit_source=estimated，
// 这样调用日志、/usage 与聚合都能看出这不是上游真实扣费。
func TestBaseRowEstimatesCreditWhenUpstreamSilent(t *testing.T) {
	dp := newCreditRecorderTestPlane(t)
	u := creditTestRecorder(dp, "intl", usageTotals{Prompt: 1200, Cached: 200, Completion: 800, Total: 2000})
	row := u.baseRow("completed")

	credit, _ := row["credit"].(float64)
	if credit <= 0 {
		t.Fatalf("上游没回 credit 时应写入本地估算值，got %v（row=%v）", row["credit"], row)
	}
	if row["credit_source"] != "estimated" {
		t.Fatalf("credit_source 应为 estimated，got %v", row["credit_source"])
	}
}

// 被标成 :unpriced 的渠道同样要估算（这正是截图里全是 0 的那批渠道）。
func TestBaseRowEstimatesCreditForUnpricedChannels(t *testing.T) {
	dp := newCreditRecorderTestPlane(t)
	u := creditTestRecorder(dp, "codearts", usageTotals{Prompt: 900, Completion: 300, Total: 1200})
	row := u.baseRow("completed")

	if row["cost_policy"] != "codearts:unpriced" {
		t.Fatalf("cost_policy 应保留，got %v", row["cost_policy"])
	}
	credit, _ := row["credit"].(float64)
	if credit <= 0 || row["credit_source"] != "estimated" {
		t.Fatalf("未定价渠道也应估算 credit，got credit=%v source=%v", row["credit"], row["credit_source"])
	}
}

// 上游回了 credit：以上游为准，不估算、不覆盖。
func TestBaseRowKeepsUpstreamCredit(t *testing.T) {
	dp := newCreditRecorderTestPlane(t)
	u := creditTestRecorder(dp, "intl", usageTotals{Prompt: 1000, Completion: 400, Total: 1400, Credit: 1.25})
	row := u.baseRow("completed")

	if credit, _ := row["credit"].(float64); credit != 1.25 {
		t.Fatalf("上游 credit 应原样保留，got %v", row["credit"])
	}
	if row["credit_source"] != "upstream" {
		t.Fatalf("credit_source 应为 upstream，got %v", row["credit_source"])
	}
}

// 失败的请求不估算：没有完成的调用就没有消耗。
func TestBaseRowSkipsEstimateForFailedOutcome(t *testing.T) {
	dp := newCreditRecorderTestPlane(t)
	u := creditTestRecorder(dp, "intl", usageTotals{Prompt: 1000, Completion: 400, Total: 1400})
	row := u.baseRow("failed")

	if credit, _ := row["credit"].(float64); credit != 0 {
		t.Fatalf("failed 行不应估算 credit，got %v", row["credit"])
	}
	if _, has := row["credit_source"]; has {
		t.Fatalf("failed 行不应写 credit_source，got %v", row["credit_source"])
	}
}
