// Package webagent 实现网关本地的 web_search / web_fetch 工具执行器，
// 以及多轮 tool_call 续写闭环所需的辅助函数。
//
// 它为侧 现有实现 的 Go 移植：工具定义、参数/结果 JSON 契约、
// SSRF 防护与 citation 构造都保持一致。
package webagent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"
	"muxpool2api/backend/internal/netx"
)

const (
	// SearchToolName 是网关注入的联网搜索工具名。
	SearchToolName = "web_search"
	// FetchToolName 是网关注入的网页抓取工具名。
	FetchToolName = "web_fetch"

	defaultNumResults = 5
	maxNumResults     = 10
	maxRoundsDefault  = 3
	maxRoundsCap      = 8

	searchTimeout   = 25 * time.Second
	searchCacheTTL  = 600 * time.Second
	fetchTimeout    = 30 * time.Second
	fetchMaxBytes   = 4 << 20
	fetchMaxChars   = 100000
	defaultPoolName = "webagent"
	// EgressDigest 是 WebAgent 专用出口连接池的隔离摘要。
	// 它固定不变，使所有请求复用同一个连接池，同时与账号池隔离。
	EgressDigest = "webagent-egress-v1"
)

// Engine 是一个可插拔的搜索后端。Name 用于错误信息；Search 返回原始结果。
type Engine struct {
	Name   string
	Search func(ctx context.Context, client *http.Client, query string, n int) ([]Result, error)
}

// Result 是单条搜索结果。
type Result struct {
	Title   string
	URL     string
	Snippet string
}

// Options 构造 Agent 的参数。
type Options struct {
	// Registry 是网关的出站连接池注册表。WebAgent 会在其中申请一个
	// 独立隔离键的连接池，并在其 Transport 上安装 SSRF-safe DialContext。
	Registry *netx.Registry
	// Timeout 是单次出站请求超时，0 视为 20s。
	Timeout time.Duration
	// AllowPrivate 只用于测试：放行指定私有网段（例如 httptest 的 127.0.0.1）。
	// 生产路径必须保持 nil。
	AllowPrivate []netip.Prefix
	// Engines 覆盖默认搜索引擎链（测试用）。
	Engines []Engine
	// MaxRounds 覆盖最大续写轮数（默认取 MUXPOOL2API_MAX_WEB_ROUNDS，上限 8）。
	MaxRounds int
}

// Agent 是一次请求范围内的 WebAgent 执行器。
type Agent struct {
	guard     *Guard
	client    *http.Client
	timeout   time.Duration
	engines   []Engine
	maxRounds int

	cacheMu sync.Mutex
	cache   map[string]searchCacheEntry
	group   singleflight.Group
}

type searchCacheEntry struct {
	text    string
	expires time.Time
}

// MaxRounds 返回最大工具续写轮数：环境变量 MUXPOOL2API_MAX_WEB_ROUNDS，默认 3，上限 8。
func MaxRounds() int {
	raw := strings.TrimSpace(os.Getenv("MUXPOOL2API_MAX_WEB_ROUNDS"))
	if raw == "" {
		return maxRoundsDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return maxRoundsDefault
	}
	if n > maxRoundsCap {
		return maxRoundsCap
	}
	return n
}

// New 创建 Agent。必须传入 Registry：出站请求必须走 netx 的隔离 Transport。
func New(opts Options) (*Agent, error) {
	if opts.Registry == nil {
		return nil, errors.New("webagent: netx registry is required")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	pool, err := opts.Registry.Pool(netx.PoolConfig{
		AccountUID:       defaultPoolName,
		CredentialDigest: EgressDigest,
		Timeout:          timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("webagent: create egress pool: %w", err)
	}
	g := NewGuard(opts.AllowPrivate)
	// 复制 client 结构体：CheckRedirect 是 per-Agent 的，不污染其他使用者。
	client := *pool.HTTPClient()
	client.Timeout = timeout
	client.CheckRedirect = g.CheckRedirect
	baseTransport, ok := client.Transport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("webagent: unexpected registry transport %T", client.Transport)
	}
	// 从 Registry 的隔离 Transport 克隆一份再装 SSRF-safe DialContext。
	// 不能直接改原 Transport 的 DialContext：每个请求都会 New 一个 Agent，
	// 并发写同一个 *http.Transport 字段是数据竞争。
	transport := baseTransport.Clone()
	transport.DialContext = g.DialContext
	client.Transport = transport
	engines := opts.Engines
	if len(engines) == 0 {
		engines = defaultEngines()
	}
	rounds := opts.MaxRounds
	if rounds <= 0 {
		rounds = MaxRounds()
	}
	if rounds > maxRoundsCap {
		rounds = maxRoundsCap
	}
	return &Agent{
		guard:     g,
		client:    &client,
		timeout:   timeout,
		engines:   engines,
		maxRounds: rounds,
		cache:     map[string]searchCacheEntry{},
	}, nil
}

// MaxRounds 返回该 Agent 的最大续写轮数。
func (a *Agent) MaxRounds() int { return a.maxRounds }

// Close 释放本 Agent 克隆出的 Transport 的空闲连接。
func (a *Agent) Close() {
	if a != nil && a.client != nil {
		a.client.CloseIdleConnections()
	}
}

// Guard 暴露内部的 SSRF 守卫（测试用）。
func (a *Agent) Guard() *Guard { return a.guard }

// Search 执行 web_search 并返回给模型看的文本结果。
func (a *Agent) Search(ctx context.Context, query string, numResults int) string {
	q := strings.TrimSpace(query)
	if utf8.RuneCountInString(q) < 2 {
		return fmt.Sprintf("Error: web_search needs a query of at least 2 characters; got %q. Pass it as {\"query\": \"...\"}.", q)
	}
	if numResults <= 0 {
		numResults = defaultNumResults
	}
	if numResults > maxNumResults {
		numResults = maxNumResults
	}
	cacheKey := fmt.Sprintf("%s\x00%d", q, numResults)
	a.cacheMu.Lock()
	if entry, ok := a.cache[cacheKey]; ok && time.Now().Before(entry.expires) {
		a.cacheMu.Unlock()
		return entry.text
	}
	a.cacheMu.Unlock()

	v, _, _ := a.group.Do(cacheKey, func() (any, error) {
		return a.searchFresh(ctx, q, numResults), nil
	})
	return v.(string)
}

func (a *Agent) searchFresh(ctx context.Context, q string, numResults int) string {
	searchCtx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	var failures []string
	for _, eng := range a.engines {
		if eng.Search == nil {
			continue
		}
		if searchCtx.Err() != nil {
			failures = append(failures, "timeout")
			break
		}
		results, err := eng.Search(searchCtx, a.client, q, numResults)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", eng.Name, err))
			continue
		}
		results = normalizeResults(results, numResults)
		if len(results) == 0 {
			failures = append(failures, eng.Name+": no results")
			continue
		}
		text := formatSearchResults(q, results, "")
		a.cacheMu.Lock()
		a.cache[fmt.Sprintf("%s\x00%d", q, numResults)] = searchCacheEntry{text: text, expires: time.Now().Add(searchCacheTTL)}
		a.cacheMu.Unlock()
		return text
	}
	if len(failures) == 0 {
		failures = append(failures, "no search backends configured")
	}
	return "Error: web search is temporarily unavailable. Every backend was tried automatically and all failed (" +
		strings.Join(failures, "; ") + "). Do not retry the same query right away; tell the user that web search is temporarily unavailable and continue with what you already know."
}

func normalizeResults(results []Result, n int) []Result {
	out := make([]Result, 0, len(results))
	seen := map[string]bool{}
	for _, r := range results {
		u := strings.TrimSpace(r.URL)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = u
		}
		out = append(out, Result{Title: collapseWhitespace(title), URL: u, Snippet: collapseWhitespace(r.Snippet)})
		if len(out) >= n {
			break
		}
	}
	return out
}

func formatSearchResults(query string, results []Result, note string) string {
	var b strings.Builder
	b.WriteString("Search results for: ")
	b.WriteString(query)
	if note != "" {
		b.WriteString("\n[")
		b.WriteString(note)
		b.WriteString("]")
	}
	b.WriteString("\n\n")
	for i, r := range results {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%d. %s\n   %s", i+1, r.Title, r.URL)
		if r.Snippet != "" {
			fmt.Fprintf(&b, "\n   %s", r.Snippet)
		}
	}
	b.WriteString("\n\nCite the sources you used at the end of your answer.")
	return b.String()
}

// collapseWhitespace 把换行/制表符折叠成单个空格并去除首尾空白。
func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Execute 按工具名执行一次工具调用，返回给模型的文本结果。
func (a *Agent) Execute(ctx context.Context, name, arguments string) string {
	switch name {
	case SearchToolName:
		args := parseArgs(arguments)
		return a.Search(ctx, queryArgs(args), intArg(args, "numResults", "num_results", "n", "limit"))
	case FetchToolName:
		args := parseArgs(arguments)
		return a.Fetch(ctx, urlArg(args), intArg(args, "startIndex", "start_index"))
	default:
		return fmt.Sprintf("Error: %s is not a tool this gateway runs.", name)
	}
}
