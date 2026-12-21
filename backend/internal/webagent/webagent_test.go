package webagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/netx"
)

func newTestAgent(t *testing.T, allow []netip.Prefix, engines ...Engine) *Agent {
	t.Helper()
	reg := netx.NewRegistry()
	t.Cleanup(reg.CloseAll)
	a, err := New(Options{Registry: reg, AllowPrivate: allow, Engines: engines, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func TestIPAllowedRejectsNonPublicAddresses(t *testing.T) {
	g := NewGuard(nil)
	blocked := []string{
		"127.0.0.1", "127.10.20.30", "10.1.2.3", "172.16.5.4", "172.31.255.255",
		"192.168.1.1", "169.254.169.254", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"100.64.0.1", "192.0.2.1", "198.18.0.1", "::1", "fe80::1", "fc00::1",
		"fd00:ec2::254", "ff02::1", "::", "::ffff:127.0.0.1", "::ffff:169.254.169.254",
		"::ffff:10.0.0.1", "::ffff:192.168.1.1", "::ffff:0.0.0.0",
	}
	for _, raw := range blocked {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatalf("bad test address %q: %v", raw, err)
		}
		if g.IPAllowed(addr) {
			t.Errorf("IPAllowed(%s) = true, want false", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		addr := netip.MustParseAddr(raw)
		if !g.IPAllowed(addr) {
			t.Errorf("IPAllowed(%s) = false, want true", raw)
		}
	}
}

func TestValidateURLBlocksSSRFTargets(t *testing.T) {
	g := NewGuard(nil)
	cases := []string{
		"http://127.0.0.1/",
		"http://127.0.0.1:8080/admin",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.5/",
		"http://192.168.0.1/",
		"http://172.16.0.1/",
		"http://[::1]/",
		"http://[fe80::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[::ffff:169.254.169.254]/",
		"http://0.0.0.0/",
		"http://224.0.0.1/",
		"http://[ff02::1]/",
		"http://localhost/",
		"file:///etc/passwd",
		"ftp://example.com/",
		"http://user:pass@example.com/",
	}
	for _, raw := range cases {
		if _, err := g.ValidateURL(context.Background(), raw); err == nil {
			t.Errorf("ValidateURL(%q) succeeded, want blocked", raw)
		} else {
			var be *BlockedError
			if !errors.As(err, &be) {
				t.Errorf("ValidateURL(%q) error type = %T, want *BlockedError", raw, err)
			}
		}
	}
}

func TestCheckRedirectBlocksPrivateHops(t *testing.T) {
	g := NewGuard(nil)
	via := []*http.Request{httptest.NewRequest(http.MethodGet, "http://example.com/", nil)}
	for _, target := range []string{
		"http://127.0.0.1/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.1.2.3/",
		"http://[::1]/",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		err := g.CheckRedirect(req, via)
		if err == nil {
			t.Errorf("CheckRedirect(%q) = nil, want blocked", target)
			continue
		}
		var be *BlockedError
		if !errors.As(err, &be) || !be.Redirect {
			t.Errorf("CheckRedirect(%q) err = %v, want *BlockedError{Redirect:true}", target, err)
		}
	}
}

func TestFetchRejectsLoopbackWithoutAllowlist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "should never be reached")
	}))
	defer srv.Close()
	a := newTestAgent(t, nil)
	got := a.Fetch(context.Background(), srv.URL, 0)
	if !strings.HasPrefix(got, "Error:") {
		t.Fatalf("Fetch(loopback) = %q, want Error", got)
	}
	if !strings.Contains(got, "non-public") {
		t.Fatalf("Fetch(loopback) error = %q, want non-public address reason", got)
	}
}

func TestFetchAllowlistedLoopbackStripsHTMLAndPaginates(t *testing.T) {
	long := strings.Repeat("a", 100050)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/long":
			_, _ = io.WriteString(w, long)
		default:
			_, _ = io.WriteString(w, `<html><head><style>.x{display:none}</style></head><body><h1>Hello &amp; welcome</h1><p>First paragraph.</p><script>evil()</script></body></html>`)
		}
	}))
	defer srv.Close()
	a := newTestAgent(t, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	got := a.Fetch(context.Background(), srv.URL, 0)
	if !strings.HasPrefix(got, "URL: "+srv.URL+"\nCharacters: 0-") {
		t.Fatalf("Fetch header = %q", got)
	}
	for _, want := range []string{"Hello & welcome", "First paragraph."} {
		if !strings.Contains(got, want) {
			t.Errorf("Fetch body missing %q: %q", want, got)
		}
	}
	for _, unwanted := range []string{"<h1>", "evil()", "display:none"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("Fetch body still contains %q: %q", unwanted, got)
		}
	}

	first := a.Fetch(context.Background(), srv.URL+"/long", 0)
	if !strings.Contains(first, "[Truncated. Call web_fetch again with startIndex=100000 to continue.]") {
		t.Fatalf("long fetch should be truncated: tail=%q", first[len(first)-120:])
	}
	second := a.Fetch(context.Background(), srv.URL+"/long", 100000)
	if !strings.Contains(second, "Characters: 100000-100050 of 100050") {
		t.Fatalf("continuation header wrong: %q", second[:120])
	}
	if strings.Contains(second, "Truncated") {
		t.Fatalf("continuation should reach the end")
	}
}

func TestFetchRedirectToMetadataBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()
	a := newTestAgent(t, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	got := a.Fetch(context.Background(), srv.URL, 0)
	if !strings.HasPrefix(got, "Error: redirect blocked") {
		t.Fatalf("Fetch(redirect to metadata) = %q, want redirect blocked", got)
	}
	if !strings.Contains(got, "non-public") {
		t.Fatalf("redirect error should mention non-public: %q", got)
	}
}

func TestFetchRedirectToLoopbackBlocked(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	var srv *httptest.Server
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-loopback":
			http.Redirect(w, r, "http://127.0.0.1:1/secret", http.StatusFound)
		case "/ok":
			_, _ = io.WriteString(w, "final ok page")
		default:
			http.Redirect(w, r, srv.URL+"/ok", http.StatusFound)
		}
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	a := newTestAgent(t, []netip.Prefix{netip.MustParsePrefix("::1/128")})
	got := a.Fetch(context.Background(), srv.URL+"/to-loopback", 0)
	if !strings.HasPrefix(got, "Error: redirect blocked") || !strings.Contains(got, "127.0.0.1") {
		t.Fatalf("Fetch(redirect to 127.0.0.1) = %q, want redirect blocked", got)
	}
	ok := a.Fetch(context.Background(), srv.URL+"/redirect-ok", 0)
	if !strings.Contains(ok, "final ok page") {
		t.Fatalf("allowlisted redirect should succeed: %q", ok)
	}
}

func TestSearchFormattingCachingAndSources(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	fake := Engine{Name: "fake", Search: func(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return []Result{
			{Title: "Go docs", URL: "https://go.dev/doc/", Snippet: "The Go language"},
			{Title: "Second", URL: "https://example.org/page", Snippet: "second snippet"},
		}, nil
	}}
	a := newTestAgent(t, nil, fake)
	out := a.Search(context.Background(), "go language", 5)
	for _, want := range []string{
		"Search results for: go language",
		"1. Go docs\n   https://go.dev/doc/\n   The Go language",
		"2. Second\n   https://example.org/page\n   second snippet",
		"Cite the sources you used at the end of your answer.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Search output missing %q:\n%s", want, out)
		}
	}
	a.Search(context.Background(), "go language", 5)
	if calls != 1 {
		t.Errorf("second identical search should hit cache, calls=%d", calls)
	}
	sources := SourcesFromResult(out)
	if len(sources) != 2 || sources[0].URL != "https://go.dev/doc/" || sources[0].Title != "Go docs" {
		t.Fatalf("SourcesFromResult = %+v", sources)
	}
	short := a.Search(context.Background(), "x", 5)
	if !strings.HasPrefix(short, "Error: web_search needs a query of at least 2 characters") {
		t.Fatalf("short query result = %q", short)
	}
}

func TestSearchFallsBackAndReportsAllFailures(t *testing.T) {
	bad := Engine{Name: "bad", Search: func(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
		return nil, fmt.Errorf("boom")
	}}
	empty := Engine{Name: "empty", Search: func(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
		return nil, nil
	}}
	a := newTestAgent(t, nil, bad, empty)
	out := a.Search(context.Background(), "some query", 3)
	if !strings.HasPrefix(out, "Error: web search is temporarily unavailable.") {
		t.Fatalf("Search all-fail = %q", out)
	}
	if !strings.Contains(out, "bad: boom") || !strings.Contains(out, "empty: no results") {
		t.Fatalf("Search all-fail should list both engines: %q", out)
	}
}

func TestBuildCitations(t *testing.T) {
	sources := []Source{{Title: "Go docs", URL: "https://go.dev/doc/"}}
	text := "Read [Go docs](https://go.dev/doc/) or https://go.dev/doc/ now. Unknown https://example.com/ here."
	anns := BuildCitations(text, sources)
	if len(anns) != 2 {
		t.Fatalf("BuildCitations returned %d annotations: %+v", len(anns), anns)
	}
	runes := []rune(text)
	for _, ann := range anns {
		if ann["type"] != "url_citation" || ann["url"] != "https://go.dev/doc/" || ann["title"] != "Go docs" {
			t.Errorf("annotation fields = %+v", ann)
		}
		start, _ := ann["start_index"].(int)
		end, _ := ann["end_index"].(int)
		span := string(runes[start:end])
		if !strings.Contains(span, "https://go.dev/doc/") {
			t.Errorf("annotation span %q does not cover the URL", span)
		}
	}
	// 中文文本下索引必须是 rune 偏移（与 Python str 索引一致）。
	zh := "请看 [Go 文档](https://go.dev/doc/) 了解。"
	zanns := BuildCitations(zh, sources)
	if len(zanns) != 1 {
		t.Fatalf("Chinese citation count = %d", len(zanns))
	}
	zr := []rune(zh)
	if got := string(zr[zanns[0]["start_index"].(int):zanns[0]["end_index"].(int)]); got != "[Go 文档](https://go.dev/doc/)" {
		t.Fatalf("Chinese citation span = %q", got)
	}
}

func TestSumUsage(t *testing.T) {
	a := map[string]any{
		"prompt_tokens": float64(10), "completion_tokens": float64(2), "total_tokens": float64(12),
		"prompt_tokens_details": map[string]any{"cached_tokens": float64(4)},
	}
	b := map[string]any{
		"prompt_tokens": float64(20), "completion_tokens": float64(5), "total_tokens": float64(25),
		"prompt_tokens_details": map[string]any{"cached_tokens": float64(6)},
	}
	sum := SumUsage(a, b)
	if sum["prompt_tokens"] != float64(30) || sum["completion_tokens"] != float64(7) || sum["total_tokens"] != float64(37) {
		t.Fatalf("SumUsage top-level = %+v", sum)
	}
	details, _ := sum["prompt_tokens_details"].(map[string]any)
	if details["cached_tokens"] != float64(10) {
		t.Fatalf("SumUsage nested = %+v", details)
	}
	if a["prompt_tokens"] != float64(10) {
		t.Fatalf("SumUsage mutated its input")
	}
}

func TestToolDefsWantsAndInternalCalls(t *testing.T) {
	raw := []any{
		map[string]any{"type": "web_search"},
		map[string]any{"type": "function", "name": "web_fetch"},
		map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}},
	}
	wants := ClientWantsWeb(raw)
	if !wants.Search || !wants.Fetch {
		t.Fatalf("ClientWantsWeb = %+v", wants)
	}
	if w := ClientWantsWeb([]any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}}}); w.Any() {
		t.Fatalf("ClientWantsWeb false positive: %+v", w)
	}
	chatTools := []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "web_search"}},
		map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}},
	}
	installed := InstallToolDefs(chatTools, wants)
	names := map[string]bool{}
	for _, rawTool := range installed {
		names[chatToolName(rawTool)] = true
	}
	if len(installed) != 3 || !names["web_search"] || !names["web_fetch"] || !names["lookup"] {
		t.Fatalf("InstallToolDefs names = %v (len %d)", names, len(installed))
	}
	for _, rawTool := range installed {
		tool := rawTool.(map[string]any)
		if tool["type"] != "function" {
			t.Errorf("installed tool type = %v", tool["type"])
		}
		if fn, ok := tool["function"].(map[string]any); ok && fn["name"] == "web_search" {
			params := fn["parameters"].(map[string]any)
			props := params["properties"].(map[string]any)
			if _, ok := props["query"]; !ok {
				t.Errorf("web_search definition missing query property")
			}
		}
	}

	chat := map[string]any{"choices": []any{map[string]any{"message": map[string]any{
		"role": "assistant",
		"tool_calls": []any{
			map[string]any{"id": "a", "type": "function", "function": map[string]any{"name": "web_search", "arguments": `{"query":"go"}`}},
			map[string]any{"id": "b", "type": "function", "function": map[string]any{"name": "web_fetch", "arguments": ""}},
			map[string]any{"id": "c", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{}`}},
		},
	}}}}
	calls := InternalCallsFromChat(chat)
	if len(calls) != 2 || calls[0].Name != "web_search" || calls[1].Arguments != "{}" {
		t.Fatalf("InternalCallsFromChat = %+v", calls)
	}
	if QueryFromCall(calls[0]) != "go" {
		t.Errorf("QueryFromCall = %q", QueryFromCall(calls[0]))
	}
	if args := parseArgs(`{"url":"https://example.com/a"}`); urlArg(args) != "https://example.com/a" {
		t.Errorf("urlArg = %q", urlArg(args))
	}
	if got := queryArgs(map[string]any{"queries": []any{"a", "b"}}); got != "a or b" {
		t.Errorf("queryArgs list = %q", got)
	}
	if got := (&Agent{}).Execute(context.Background(), "nope", "{}"); !strings.Contains(got, "is not a tool this gateway runs") {
		t.Errorf("Execute unknown = %q", got)
	}
}

func TestMaxRoundsEnv(t *testing.T) {
	t.Setenv("MUXPOOL2API_MAX_WEB_ROUNDS", "")
	if MaxRounds() != 3 {
		t.Fatalf("default MaxRounds = %d, want 3", MaxRounds())
	}
	t.Setenv("MUXPOOL2API_MAX_WEB_ROUNDS", "99")
	if MaxRounds() != 8 {
		t.Fatalf("capped MaxRounds = %d, want 8", MaxRounds())
	}
	t.Setenv("MUXPOOL2API_MAX_WEB_ROUNDS", "5")
	if MaxRounds() != 5 {
		t.Fatalf("MaxRounds = %d, want 5", MaxRounds())
	}
}

// TestConcurrentAgentsShareRegistryWithoutRaces 验证每个请求各自 New Agent
// （共用 Registry 的隔离连接池）时不会并发改写同一 *http.Transport。
func TestConcurrentAgentsShareRegistryWithoutRaces(t *testing.T) {
	reg := netx.NewRegistry()
	t.Cleanup(reg.CloseAll)
	fake := Engine{Name: "fake", Search: func(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
		return []Result{{Title: "t", URL: "https://example.org/", Snippet: "s"}}, nil
	}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a, err := New(Options{Registry: reg, Engines: []Engine{fake}, Timeout: 5 * time.Second})
			if err != nil {
				t.Errorf("New: %v", err)
				return
			}
			defer a.Close()
			if out := a.Search(context.Background(), fmt.Sprintf("query %d", i), 3); !strings.Contains(out, "example.org") {
				t.Errorf("unexpected search output: %q", out)
			}
		}(i)
	}
	wg.Wait()
}

func TestNewRequiresRegistry(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without Registry should fail")
	}
}
