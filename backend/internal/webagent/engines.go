package webagent

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// defaultEngines 返回默认搜索引擎链（顺序即回退顺序，与 Python 一致）。
func defaultEngines() []Engine {
	return []Engine{
		{Name: "duckduckgo", Search: searchDuckDuckGo},
		{Name: "bing", Search: searchBing},
		{Name: "wikipedia", Search: searchWikipedia},
		{Name: "stackoverflow", Search: searchStackOverflow},
		{Name: "googlenews", Search: searchGoogleNews},
	}
}

func engineGet(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,application/xml;q=0.9,*/*;q=0.5")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBytes))
}

var (
	ddgAnchorRE   = regexp.MustCompile(`(?is)<a\b([^>]*)>(.*?)</a>`)
	ddgSnippetRE  = regexp.MustCompile(`(?is)<(?:a|div|td)\b[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</(?:a|div|td)>`)
	hrefRE        = regexp.MustCompile(`(?i)\bhref\s*=\s*"([^"]*)"`)
	bingBlockRE   = regexp.MustCompile(`(?is)<li\b[^>]*class="[^"]*b_algo[^"]*"[^>]*>(.*?)</li>`)
	bingHeadingRE = regexp.MustCompile(`(?is)<h2\b[^>]*>\s*<a\b[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	bingSnippetRE = regexp.MustCompile(`(?is)<p\b[^>]*>(.*?)</p>`)
)

func stripInlineTags(s string) string {
	s = anyTagRE.ReplaceAllString(s, " ")
	return collapseWhitespace(html.UnescapeString(s))
}

func searchDuckDuckGo(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
	endpoint := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	body, err := engineGet(ctx, client, endpoint, 2<<20)
	if err != nil {
		return nil, err
	}
	page := string(body)
	snippets := ddgSnippetRE.FindAllStringSubmatch(page, -1)
	var out []Result
	for _, m := range ddgAnchorRE.FindAllStringSubmatch(page, -1) {
		attrs, inner := m[1], m[2]
		if !strings.Contains(attrs, "result__a") {
			continue
		}
		hm := hrefRE.FindStringSubmatch(attrs)
		if hm == nil {
			continue
		}
		link := decodeDDGLink(html.UnescapeString(hm[1]))
		title := stripInlineTags(inner)
		if link == "" || title == "" {
			continue
		}
		snippet := ""
		if idx := len(out); idx < len(snippets) {
			snippet = stripInlineTags(snippets[idx][1])
		}
		out = append(out, Result{Title: title, URL: link, Snippet: snippet})
		if len(out) >= n {
			break
		}
	}
	return out, nil
}

func decodeDDGLink(href string) string {
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	if strings.Contains(u.Host, "duckduckgo.com") && strings.HasPrefix(u.Path, "/l/") {
		if target := u.Query().Get("uddg"); target != "" {
			return target
		}
	}
	return href
}

func searchBing(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
	endpoint := fmt.Sprintf("https://www.bing.com/search?q=%s&count=%d&setlang=en", url.QueryEscape(query), n)
	body, err := engineGet(ctx, client, endpoint, 2<<20)
	if err != nil {
		return nil, err
	}
	var out []Result
	for _, block := range bingBlockRE.FindAllStringSubmatch(string(body), -1) {
		hm := bingHeadingRE.FindStringSubmatch(block[1])
		if hm == nil {
			continue
		}
		link := html.UnescapeString(hm[1])
		title := stripInlineTags(hm[2])
		snippet := ""
		if sm := bingSnippetRE.FindStringSubmatch(block[1]); sm != nil {
			snippet = stripInlineTags(sm[1])
		}
		if link == "" || title == "" {
			continue
		}
		out = append(out, Result{Title: title, URL: link, Snippet: snippet})
		if len(out) >= n {
			break
		}
	}
	return out, nil
}

func searchWikipedia(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
	endpoint := fmt.Sprintf("https://en.wikipedia.org/w/api.php?action=query&list=search&format=json&utf8=1&srlimit=%d&srsearch=%s", n, url.QueryEscape(query))
	body, err := engineGet(ctx, client, endpoint, 2<<20)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(payload.Query.Search))
	for _, item := range payload.Query.Search {
		if item.Title == "" {
			continue
		}
		link := "https://en.wikipedia.org/wiki/" + url.PathEscape(strings.ReplaceAll(item.Title, " ", "_"))
		out = append(out, Result{Title: item.Title, URL: link, Snippet: stripInlineTags(item.Snippet)})
	}
	return out, nil
}

func searchStackOverflow(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
	endpoint := fmt.Sprintf("https://api.stackexchange.com/2.3/search/advanced?order=desc&sort=relevance&site=stackoverflow&pagesize=%d&q=%s", n, url.QueryEscape(query))
	body, err := engineGet(ctx, client, endpoint, 2<<20)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Excerpt string `json:"excerpt"`
			Body    string `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.Link == "" {
			continue
		}
		snippet := item.Excerpt
		if snippet == "" {
			snippet = item.Body
		}
		out = append(out, Result{Title: stripInlineTags(item.Title), URL: item.Link, Snippet: stripInlineTags(snippet)})
		if len(out) >= n {
			break
		}
	}
	return out, nil
}

func searchGoogleNews(ctx context.Context, client *http.Client, query string, n int) ([]Result, error) {
	endpoint := "https://news.google.com/rss/search?q=" + url.QueryEscape(query) + "&hl=en-US&gl=US&ceid=US:en"
	body, err := engineGet(ctx, client, endpoint, 2<<20)
	if err != nil {
		return nil, err
	}
	var feed struct {
		Channel struct {
			Items []struct {
				Title       string `xml:"title"`
				Link        string `xml:"link"`
				Description string `xml:"description"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(feed.Channel.Items))
	for _, item := range feed.Channel.Items {
		if item.Link == "" {
			continue
		}
		out = append(out, Result{Title: collapseWhitespace(item.Title), URL: item.Link, Snippet: stripInlineTags(item.Description)})
		if len(out) >= n {
			break
		}
	}
	return out, nil
}
