package webagent

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var (
	markdownLinkRE = regexp.MustCompile(`\[([^\]\n]{1,200})\]\((https?://[^)\s]+)\)`)
	bareURLRE      = regexp.MustCompile(`https?://[^\s<>()\[\]]+`)
)

type citation struct {
	URL        string
	Title      string
	Start, End int
}

// BuildCitations 在最终回答文本里查找来自工具结果（sources）的 URL，并返回
// Responses API 的 url_citation annotation 列表。start_index/end_index 是
// 字符（rune）偏移，与 Python 的 str 索引一致。
func BuildCitations(text string, sources []Source) []map[string]any {
	if text == "" || len(sources) == 0 {
		return nil
	}
	byURL := make(map[string]string, len(sources)*2)
	for _, s := range sources {
		if s.URL == "" {
			continue
		}
		title := s.Title
		if title == "" {
			title = s.URL
		}
		byURL[s.URL] = title
		byURL[strings.TrimRight(s.URL, "/")] = title
	}
	var out []citation
	seen := map[string]bool{}
	mdSpans := [][2]int{}

	for _, idx := range markdownLinkRE.FindAllStringSubmatchIndex(text, -1) {
		label := text[idx[2]:idx[3]]
		url := text[idx[4]:idx[5]]
		title, ok := byURL[url]
		if !ok {
			title, ok = byURL[strings.TrimRight(url, "/")]
		}
		if !ok {
			continue
		}
		if title == "" {
			title = label
		}
		start := utf8.RuneCountInString(text[:idx[0]])
		end := utf8.RuneCountInString(text[:idx[1]])
		mdSpans = append(mdSpans, [2]int{idx[0], idx[1]})
		key := url + "\x00" + itoa(start) + "\x00" + itoa(end)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, citation{URL: url, Title: title, Start: start, End: end})
	}

	for _, loc := range bareURLRE.FindAllStringIndex(text, -1) {
		byteStart, byteEnd := loc[0], loc[1]
		inside := false
		for _, span := range mdSpans {
			if byteStart >= span[0] && byteEnd <= span[1] {
				inside = true
				break
			}
		}
		if inside {
			continue
		}
		raw := text[byteStart:byteEnd]
		trimmed := strings.TrimRight(raw, ".,;:!?")
		if trimmed == "" {
			continue
		}
		byteEnd = byteStart + len(trimmed)
		title, ok := byURL[trimmed]
		if !ok {
			title, ok = byURL[strings.TrimRight(trimmed, "/")]
		}
		if !ok {
			continue
		}
		if title == "" {
			title = trimmed
		}
		start := utf8.RuneCountInString(text[:byteStart])
		end := utf8.RuneCountInString(text[:byteEnd])
		key := trimmed + "\x00" + itoa(start) + "\x00" + itoa(end)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, citation{URL: trimmed, Title: title, Start: start, End: end})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].End < out[j].End
	})
	annotations := make([]map[string]any, 0, len(out))
	for _, c := range out {
		annotations = append(annotations, map[string]any{
			"type":        "url_citation",
			"url":         c.URL,
			"title":       c.Title,
			"start_index": c.Start,
			"end_index":   c.End,
		})
	}
	return annotations
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// AnnotateMessageItem 给一个 Responses message output item 的 output_text
// 部分补上 url_citation annotations。
func AnnotateMessageItem(item map[string]any, sources []Source) {
	if item == nil || asString(item["type"]) != "message" {
		return
	}
	parts, _ := item["content"].([]any)
	for _, rawPart := range parts {
		part, ok := rawPart.(map[string]any)
		if !ok || asString(part["type"]) != "output_text" {
			continue
		}
		anns := BuildCitations(asString(part["text"]), sources)
		if anns == nil {
			part["annotations"] = []any{}
			continue
		}
		list := make([]any, 0, len(anns))
		for _, ann := range anns {
			list = append(list, ann)
		}
		part["annotations"] = list
	}
}

// ApplyCitations 给非流式 Responses 响应里的 output_text 部分补上 annotations。
func ApplyCitations(resp map[string]any, sources []Source) {
	if resp == nil || len(sources) == 0 {
		return
	}
	items, _ := resp["output"].([]any)
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		AnnotateMessageItem(item, sources)
	}
}
