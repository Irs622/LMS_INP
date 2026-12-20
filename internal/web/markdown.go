package web

import (
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/a-h/templ"
)

// SafeMarkdown renders untrusted Markdown text safely as HTML without allowing raw HTML or unsafe link schemes.
func SafeMarkdown(src string) templ.Component {
	return templ.Raw(RenderSafeMarkdownHTML(src))
}

// RenderSafeMarkdownHTML converts Markdown subset into strictly sanitized HTML wrapped in <div class="md-content">.
func RenderSafeMarkdownHTML(src string) string {
	normalized := strings.ReplaceAll(src, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	if strings.TrimSpace(normalized) == "" {
		return ""
	}

	lines := strings.Split(normalized, "\n")
	var out strings.Builder
	out.WriteString(`<div class="md-content">`)

	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if trimmed == "" {
			i++
			continue
		}

		// Fenced code block ```
		if strings.HasPrefix(trimmed, "```") {
			i++
			var codeLines []string
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
				codeLines = append(codeLines, lines[i])
				i++
			}
			if i < len(lines) {
				i++
			}
			out.WriteString("<pre><code>")
			out.WriteString(html.EscapeString(strings.Join(codeLines, "\n")))
			out.WriteString("</code></pre>")
			continue
		}

		// Horizontal rule --- or ***
		if isHorizontalRule(trimmed) {
			out.WriteString("<hr/>")
			i++
			continue
		}

		// Headings # .. ####
		if level, headingText, ok := parseHeading(trimmed); ok {
			fmt.Fprintf(&out, "<h%d>%s</h%d>", level, renderInlineMarkdownDepth(headingText, 0), level)
			i++
			continue
		}

		// Blockquote >
		if strings.HasPrefix(trimmed, "> ") || trimmed == ">" {
			var quoteLines []string
			for i < len(lines) {
				qt := strings.TrimSpace(lines[i])
				if qt == ">" {
					quoteLines = append(quoteLines, "")
					i++
					continue
				}
				if strings.HasPrefix(qt, "> ") {
					quoteLines = append(quoteLines, strings.TrimSpace(strings.TrimPrefix(qt, "> ")))
					i++
					continue
				}
				break
			}
			out.WriteString("<blockquote><p>")
			out.WriteString(renderInlineLines(quoteLines))
			out.WriteString("</p></blockquote>")
			continue
		}

		// Unordered list (- item or * item)
		if _, ok := parseUnorderedItem(trimmed); ok {
			out.WriteString("<ul>")
			for i < len(lines) {
				it, okItem := parseUnorderedItem(strings.TrimSpace(lines[i]))
				if !okItem {
					break
				}
				out.WriteString("<li>")
				out.WriteString(renderInlineMarkdownDepth(it, 0))
				out.WriteString("</li>")
				i++
			}
			out.WriteString("</ul>")
			continue
		}

		// Ordered list (1. item)
		if _, ok := parseOrderedItem(trimmed); ok {
			out.WriteString("<ol>")
			for i < len(lines) {
				it, okItem := parseOrderedItem(strings.TrimSpace(lines[i]))
				if !okItem {
					break
				}
				out.WriteString("<li>")
				out.WriteString(renderInlineMarkdownDepth(it, 0))
				out.WriteString("</li>")
				i++
			}
			out.WriteString("</ol>")
			continue
		}

		// Paragraph: join consecutive plain lines with <br/>
		var paraLines []string
		for i < len(lines) {
			cur := strings.TrimSpace(lines[i])
			if cur == "" || isBlockStart(cur) {
				break
			}
			paraLines = append(paraLines, cur)
			i++
		}
		if len(paraLines) > 0 {
			out.WriteString("<p>")
			out.WriteString(renderInlineLines(paraLines))
			out.WriteString("</p>")
		}
	}

	out.WriteString("</div>")
	return out.String()
}

func isBlockStart(trimmed string) bool {
	if strings.HasPrefix(trimmed, "```") || isHorizontalRule(trimmed) {
		return true
	}
	if _, _, ok := parseHeading(trimmed); ok {
		return true
	}
	if strings.HasPrefix(trimmed, "> ") || trimmed == ">" {
		return true
	}
	if _, ok := parseUnorderedItem(trimmed); ok {
		return true
	}
	if _, ok := parseOrderedItem(trimmed); ok {
		return true
	}
	return false
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func parseHeading(trimmed string) (int, string, bool) {
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level < 1 || level > 4 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	text := strings.TrimSpace(trimmed[level+1:])
	if text == "" {
		return 0, "", false
	}
	return level, text, true
}

func parseUnorderedItem(trimmed string) (string, bool) {
	if strings.HasPrefix(trimmed, "- ") {
		return strings.TrimSpace(trimmed[2:]), true
	}
	if strings.HasPrefix(trimmed, "* ") {
		return strings.TrimSpace(trimmed[2:]), true
	}
	return "", false
}

func parseOrderedItem(trimmed string) (string, bool) {
	dot := strings.IndexByte(trimmed, '.')
	if dot <= 0 || dot+1 >= len(trimmed) || trimmed[dot+1] != ' ' {
		return "", false
	}
	for i := 0; i < dot; i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return "", false
		}
	}
	return strings.TrimSpace(trimmed[dot+2:]), true
}

func renderInlineLines(lines []string) string {
	rendered := make([]string, 0, len(lines))
	for _, l := range lines {
		rendered = append(rendered, renderInlineMarkdownDepth(l, 0))
	}
	return strings.Join(rendered, "<br/>")
}

const maxInlineMarkdownDepth = 16

func renderInlineMarkdown(s string) string { return renderInlineMarkdownDepth(s, 0) }

func renderInlineMarkdownDepth(s string, depth int) string {
	if depth > maxInlineMarkdownDepth {
		return html.EscapeString(s)
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		// Inline code `...`
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				codeText := s[i+1 : i+1+end]
				b.WriteString("<code>")
				b.WriteString(html.EscapeString(codeText))
				b.WriteString("</code>")
				i += end + 2
				continue
			}
		}

		// Link [label](url)
		if s[i] == '[' {
			if label, rawURL, consumed, ok := parseMarkdownLink(s[i:]); ok {
				if safeURL, valid := sanitizeMarkdownURL(rawURL); valid {
					b.WriteString(`<a href="`)
					b.WriteString(html.EscapeString(safeURL))
					b.WriteString(`" target="_blank" rel="noopener noreferrer">`)
					b.WriteString(renderInlineMarkdownDepth(label, depth+1))
					b.WriteString("</a>")
					i += consumed
					continue
				}
				// Unsafe link scheme: render escaped plain text without clickable link
				b.WriteString(html.EscapeString(s[i : i+consumed]))
				i += consumed
				continue
			}
		}

		// Bold **...**
		if strings.HasPrefix(s[i:], "**") {
			if end := strings.Index(s[i+2:], "**"); end > 0 {
				b.WriteString("<strong>")
				b.WriteString(renderInlineMarkdownDepth(s[i+2:i+2+end], depth+1))
				b.WriteString("</strong>")
				i += end + 4
				continue
			}
		}

		// Italic *...*
		if s[i] == '*' && !strings.HasPrefix(s[i:], "**") {
			if end := findClosingSingleAsterisk(s[i+1:]); end > 0 {
				b.WriteString("<em>")
				b.WriteString(renderInlineMarkdownDepth(s[i+1:i+1+end], depth+1))
				b.WriteString("</em>")
				i += end + 2
				continue
			}
		}

		// Plain byte (escaped)
		nextSpecial := i + 1
		for nextSpecial < len(s) {
			ch := s[nextSpecial]
			if ch == '`' || ch == '[' || ch == '*' {
				break
			}
			nextSpecial++
		}
		b.WriteString(html.EscapeString(s[i:nextSpecial]))
		i = nextSpecial
	}
	return b.String()
}

func findClosingSingleAsterisk(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '*' {
			if i+1 < len(s) && s[i+1] == '*' {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

func parseMarkdownLink(s string) (label, rawURL string, consumed int, ok bool) {
	if len(s) < 5 || s[0] != '[' {
		return "", "", 0, false
	}
	labelWindow := s[1:]
	if len(labelWindow) > 512 {
		labelWindow = labelWindow[:512]
	}
	closeBracket := strings.IndexByte(labelWindow, ']')
	if closeBracket <= 0 {
		return "", "", 0, false
	}
	label = s[1 : 1+closeBracket]
	afterBracket := 1 + closeBracket + 1
	if afterBracket >= len(s) || s[afterBracket] != '(' {
		return "", "", 0, false
	}
	urlWindow := s[afterBracket+1:]
	if len(urlWindow) > 2048 {
		urlWindow = urlWindow[:2048]
	}
	closeParen := strings.IndexByte(urlWindow, ')')
	if closeParen <= 0 {
		return "", "", 0, false
	}
	rawURL = strings.TrimSpace(s[afterBracket+1 : afterBracket+1+closeParen])
	if rawURL == "" {
		return "", "", 0, false
	}
	return label, rawURL, afterBracket + 1 + closeParen + 1, true
}

func sanitizeMarkdownURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return "", false
	}
	return u.String(), true
}
