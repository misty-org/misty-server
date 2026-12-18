package api

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"strings"
)

var (
	mdInlineCodePattern = regexp.MustCompile("`([^`\n]+)`")
	mdLinkPattern       = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\s]+)\)`)
	mdBoldPattern       = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	mdItalicPattern     = regexp.MustCompile(`\*([^*\n]+)\*`)
)

func renderPublishedMarkdownHTML(title string, raw []byte) []byte {
	var body bytes.Buffer
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	inCode := false
	inList := false
	inQuote := false
	var para []string

	flushPara := func() {
		if len(para) == 0 {
			return
		}
		body.WriteString("<p>")
		body.WriteString(renderMarkdownInline(strings.Join(para, " ")))
		body.WriteString("</p>\n")
		para = para[:0]
	}
	closeBlocks := func() {
		flushPara()
		if inList {
			body.WriteString("</ul>\n")
			inList = false
		}
		if inQuote {
			body.WriteString("</blockquote>\n")
			inQuote = false
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			closeBlocks()
			if !inCode {
				body.WriteString("<pre><code>")
				inCode = true
			} else {
				body.WriteString("</code></pre>\n")
				inCode = false
			}
			continue
		}
		if inCode {
			body.WriteString(html.EscapeString(line))
			body.WriteByte('\n')
			continue
		}
		if trimmed == "" {
			closeBlocks()
			continue
		}
		if trimmed == "---" || trimmed == "***" || trimmed == "___" {
			closeBlocks()
			body.WriteString("<hr>\n")
			continue
		}
		if level, heading, ok := parseMarkdownHeading(trimmed); ok {
			closeBlocks()
			fmt.Fprintf(&body, "<h%d>%s</h%d>\n", level, renderMarkdownInline(heading), level)
			continue
		}
		if strings.HasPrefix(trimmed, "> ") || trimmed == ">" {
			flushPara()
			if inList {
				body.WriteString("</ul>\n")
				inList = false
			}
			if !inQuote {
				body.WriteString("<blockquote>")
				inQuote = true
			} else {
				body.WriteString("<br>")
			}
			body.WriteString(renderMarkdownInline(strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))))
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			flushPara()
			if inQuote {
				body.WriteString("</blockquote>\n")
				inQuote = false
			}
			if !inList {
				body.WriteString("<ul>\n")
				inList = true
			}
			body.WriteString("<li>")
			body.WriteString(renderMarkdownInline(strings.TrimSpace(trimmed[2:])))
			body.WriteString("</li>\n")
			continue
		}
		if inList {
			body.WriteString("</ul>\n")
			inList = false
		}
		if inQuote {
			body.WriteString("</blockquote>\n")
			inQuote = false
		}
		para = append(para, trimmed)
	}
	if inCode {
		body.WriteString("</code></pre>\n")
	}
	closeBlocks()

	var doc bytes.Buffer
	doc.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	doc.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	doc.WriteString("<title>")
	doc.WriteString(html.EscapeString(title))
	doc.WriteString("</title>\n<style>")
	doc.WriteString("body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;line-height:1.6;max-width:48rem;margin:2rem auto;padding:0 1.25rem;color:#111827;background:#fff}")
	doc.WriteString("pre{background:#f3f4f6;padding:1rem;border-radius:8px;overflow:auto}code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.9em}")
	doc.WriteString("blockquote{margin:1rem 0;padding:.25rem 1rem;border-left:3px solid #d1d5db;color:#4b5563}a{color:#2563eb}")
	doc.WriteString("hr{border:0;border-top:1px solid #e5e7eb;margin:1.5rem 0}")
	doc.WriteString("</style>\n</head>\n<body>\n<main>\n")
	doc.Write(body.Bytes())
	doc.WriteString("</main>\n</body>\n</html>\n")
	return doc.Bytes()
}

func parseMarkdownHeading(line string) (int, string, bool) {
	level := 0
	for level < len(line) && level < 6 && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	return level, strings.TrimSpace(line[level+1:]), true
}

func renderMarkdownInline(text string) string {
	escaped := html.EscapeString(text)
	// Protect inline code spans first so link/emphasis regexes never touch code content.
	var placeholders []string
	escaped = mdInlineCodePattern.ReplaceAllStringFunc(escaped, func(match string) string {
		parts := mdInlineCodePattern.FindStringSubmatch(match)
		idx := len(placeholders)
		placeholders = append(placeholders, "<code>"+parts[1]+"</code>")
		return fmt.Sprintf("\x00CODE%d\x00", idx)
	})
	escaped = mdLinkPattern.ReplaceAllStringFunc(escaped, func(match string) string {
		parts := mdLinkPattern.FindStringSubmatch(match)
		label, target := parts[1], parts[2]
		lower := strings.ToLower(target)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
			return match
		}
		return `<a href="` + target + `" rel="noopener noreferrer">` + label + `</a>`
	})
	escaped = mdBoldPattern.ReplaceAllString(escaped, "<strong>$1</strong>")
	escaped = mdItalicPattern.ReplaceAllString(escaped, "<em>$1</em>")
	for i, code := range placeholders {
		escaped = strings.ReplaceAll(escaped, fmt.Sprintf("\x00CODE%d\x00", i), code)
	}
	return escaped
}
