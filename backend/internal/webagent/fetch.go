package webagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
)

const browserUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

// Fetch 抓取一个公开网页并返回可读文本。startIndex 用于分段续读。
func (a *Agent) Fetch(ctx context.Context, rawURL string, startIndex int) string {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return "Error: web_fetch needs a url."
	}
	u, err := a.guard.ValidateURL(ctx, raw)
	if err != nil {
		return "Error: " + err.Error()
	}
	fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "Error: Invalid URL."
	}
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,text/plain;q=0.8,*/*;q=0.5")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := a.client.Do(req)
	if err != nil {
		var be *BlockedError
		if errors.As(err, &be) {
			if be.Redirect {
				return "Error: redirect blocked (" + strings.TrimSuffix(be.Reason, ".") + ")."
			}
			return "Error: " + be.Reason
		}
		if fetchCtx.Err() != nil {
			return fmt.Sprintf("Error: could not fetch %s (timeout).", raw)
		}
		return fmt.Sprintf("Error: could not fetch %s (%v).", raw, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Sprintf("Error: %s answered HTTP %d.", raw, resp.StatusCode)
	}
	contentType := resp.Header.Get("Content-Type")
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if !isTextContentType(mediaType) {
		return fmt.Sprintf("Error: %s is %s, which is not a text page the gateway can read.", raw, mediaType)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, fetchMaxBytes+1))
	if err != nil {
		return fmt.Sprintf("Error: could not fetch %s (%v).", raw, err)
	}
	if len(body) > fetchMaxBytes {
		body = body[:fetchMaxBytes]
	}
	// 只按 UTF-8 解码（不引入额外依赖）；非法字节由 range 循环替换。
	text := string(bytes.ToValidUTF8(body, []byte("\uFFFD")))
	text = stripHTML(text)
	runes := []rune(text)
	total := len(runes)
	if startIndex < 0 {
		startIndex = 0
	}
	if startIndex >= total {
		return fmt.Sprintf("Error: startIndex %d is past the end of the page (%d characters total).", startIndex, total)
	}
	end := startIndex + fetchMaxChars
	if end > total {
		end = total
	}
	var b strings.Builder
	fmt.Fprintf(&b, "URL: %s\nCharacters: %d-%d of %d\n\n", u.String(), startIndex, end, total)
	b.WriteString(string(runes[startIndex:end]))
	if end < total {
		fmt.Fprintf(&b, "\n\n[Truncated. Call web_fetch again with startIndex=%d to continue.]", end)
	}
	return b.String()
}

func isTextContentType(mediaType string) bool {
	if mediaType == "" || strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/xml", "application/xhtml+xml",
		"application/rss+xml", "application/atom+xml", "application/ld+json",
		"application/javascript", "application/x-javascript":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

var (
	scriptBlockRE   = regexp.MustCompile(`(?is)<(script|style|noscript)\b[^>]*>.*?</\s*(?:script|style|noscript)\s*>`)
	brTagRE         = regexp.MustCompile(`(?i)<br\s*/?>`)
	blockEndTagRE   = regexp.MustCompile(`(?i)</(?:p|div|li|tr|h[1-6])\s*>`)
	anyTagRE        = regexp.MustCompile(`(?s)<[^>]*>`)
	inlineSpaceRE   = regexp.MustCompile(`[ \t\f\v]+`)
	multipleNewline = regexp.MustCompile(`\n{3,}`)
)

// stripHTML 把 HTML 变成可读纯文本（与 Python _strip_tags 同步骤）。
func stripHTML(s string) string {
	s = scriptBlockRE.ReplaceAllString(s, " ")
	s = brTagRE.ReplaceAllString(s, "\n")
	s = blockEndTagRE.ReplaceAllString(s, "\n")
	s = anyTagRE.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = inlineSpaceRE.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	s = strings.Join(lines, "\n")
	s = multipleNewline.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
