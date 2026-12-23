package main

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// renderMarkdown formats agent responses for the terminal: preserves paragraph
// spacing, renders fenced code blocks with indentation intact, headings,
// bullet/numbered lists, inline `code`, and **bold** spans.
func renderMarkdown(raw string, width int) []string {
	if width < 20 {
		width = 20
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}

	barStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#334155"))
	codeLangStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Italic(true)
	codeLineStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#93C5FD"))
	hStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true)
	h3Style := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true)
	bulletStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true)
	plainStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0"))

	lines := strings.Split(raw, "\n")
	var out []string
	inCode := false
	prevBlank := true

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				inCode = true
				lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				if lang != "" {
					out = append(out, barStyle.Render("┌─ ")+codeLangStyle.Render(lang))
				} else {
					out = append(out, barStyle.Render("┌─"))
				}
				prevBlank = false
			} else {
				inCode = false
				out = append(out, barStyle.Render("└─"))
				prevBlank = false
			}
			continue
		}

		if inCode {
			codeTxt := strings.ReplaceAll(line, "\t", "  ")
			codeTxt = truncateStr(codeTxt, max(16, width-3))
			out = append(out, barStyle.Render("│ ")+codeLineStyle.Render(codeTxt))
			prevBlank = false
			continue
		}

		if trimmed == "" {
			if !prevBlank {
				out = append(out, "")
				prevBlank = true
			}
			continue
		}
		prevBlank = false

		// Headings (#, ##, ###)
		if strings.HasPrefix(trimmed, "### ") {
			txt := strings.TrimPrefix(trimmed, "### ")
			for _, wl := range wrapPlainLines(txt, width) {
				out = append(out, h3Style.Render(wl))
			}
			continue
		}
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "# ") {
			txt := strings.TrimLeft(trimmed, "# ")
			for _, wl := range wrapPlainLines(txt, width) {
				out = append(out, hStyle.Render(wl))
			}
			continue
		}

		// Bullet lists (- , * , • )
		indentLen := len(line) - len(strings.TrimLeft(line, " "))
		indent := strings.Repeat(" ", min(indentLen, 4))
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "• ") {
			body := strings.TrimSpace(trimmed[2:])
			if strings.HasPrefix(trimmed, "• ") {
				body = strings.TrimSpace(strings.TrimPrefix(trimmed, "• "))
			}
			wrapped := wrapStyledMarkdown(body, max(16, width-len(indent)-2), plainStyle)
			for idx, wl := range wrapped {
				if idx == 0 {
					out = append(out, indent+bulletStyle.Render("• ")+wl)
				} else {
					out = append(out, indent+"  "+wl)
				}
			}
			continue
		}

		// Numbered lists (1. , 2. , ...)
		if numPrefix, body, ok := splitNumberedList(trimmed); ok {
			pad := strings.Repeat(" ", len(numPrefix))
			wrapped := wrapStyledMarkdown(body, max(16, width-len(indent)-len(numPrefix)), plainStyle)
			for idx, wl := range wrapped {
				if idx == 0 {
					out = append(out, indent+bulletStyle.Render(numPrefix)+wl)
				} else {
					out = append(out, indent+pad+wl)
				}
			}
			continue
		}

		// Regular paragraph line (merge consecutive non-blank prose lines? keep line wraps clean)
		wrapped := wrapStyledMarkdown(trimmed, width, plainStyle)
		out = append(out, wrapped...)
	}

	if inCode {
		out = append(out, barStyle.Render("└─"))
	}
	return out
}

func splitNumberedList(s string) (prefix, body string, ok bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i > 3 || i+1 >= len(s) || s[i] != '.' || s[i+1] != ' ' {
		return "", "", false
	}
	return s[:i+2], strings.TrimSpace(s[i+2:]), true
}

func wrapPlainLines(s string, width int) []string {
	if width < 10 {
		return []string{s}
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return nil
	}
	var out []string
	cur := words[0]
	for _, w := range words[1:] {
		if len([]rune(cur))+1+len([]rune(w)) <= width {
			cur += " " + w
		} else {
			out = append(out, cur)
			cur = w
		}
	}
	out = append(out, cur)
	return out
}

type mdSpan struct {
	text string
	kind int // 0=plain, 1=code, 2=bold, 3=italic
}

func parseInlineMarkdown(s string) []mdSpan {
	var spans []mdSpan
	r := []rune(s)
	n := len(r)
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			spans = append(spans, mdSpan{text: string(buf), kind: 0})
			buf = buf[:0]
		}
	}

	for i := 0; i < n; {
		if r[i] == '`' {
			end := -1
			for j := i + 1; j < n; j++ {
				if r[j] == '`' {
					end = j
					break
				}
			}
			if end > i+1 {
				flush()
				spans = append(spans, mdSpan{text: string(r[i+1 : end]), kind: 1})
				i = end + 1
				continue
			}
		}
		if r[i] == '*' && i+1 < n && r[i+1] == '*' {
			end := -1
			for j := i + 2; j+1 < n; j++ {
				if r[j] == '*' && r[j+1] == '*' {
					end = j
					break
				}
			}
			if end > i+2 {
				flush()
				inner := parseInlineCodeOnly(string(r[i+2 : end]))
				for _, sp := range inner {
					if sp.kind == 0 {
						sp.kind = 2
					}
					spans = append(spans, sp)
				}
				i = end + 2
				continue
			}
		}
		if r[i] == '*' && (i+1 >= n || r[i+1] != '*') {
			end := -1
			for j := i + 1; j < n; j++ {
				if r[j] == '*' && (j+1 >= n || r[j+1] != '*') {
					end = j
					break
				}
			}
			if end > i+1 && !strings.HasPrefix(string(r[i+1:end]), " ") {
				flush()
				spans = append(spans, mdSpan{text: string(r[i+1 : end]), kind: 3})
				i = end + 1
				continue
			}
		}
		buf = append(buf, r[i])
		i++
	}
	flush()
	return spans
}

func parseInlineCodeOnly(s string) []mdSpan {
	var spans []mdSpan
	r := []rune(s)
	n := len(r)
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			spans = append(spans, mdSpan{text: string(buf), kind: 0})
			buf = buf[:0]
		}
	}
	for i := 0; i < n; {
		if r[i] == '`' {
			end := -1
			for j := i + 1; j < n; j++ {
				if r[j] == '`' {
					end = j
					break
				}
			}
			if end > i+1 {
				flush()
				spans = append(spans, mdSpan{text: string(r[i+1 : end]), kind: 1})
				i = end + 1
				continue
			}
		}
		if r[i] == '*' && (i+1 >= n || r[i+1] != '*') {
			end := -1
			for j := i + 1; j < n; j++ {
				if r[j] == '*' && (j+1 >= n || r[j+1] != '*') {
					end = j
					break
				}
			}
			if end > i+1 && !strings.HasPrefix(string(r[i+1:end]), " ") {
				flush()
				spans = append(spans, mdSpan{text: string(r[i+1 : end]), kind: 3})
				i = end + 1
				continue
			}
		}
		buf = append(buf, r[i])
		i++
	}
	flush()
	return spans
}

func wrapStyledMarkdown(s string, width int, plainStyle lipgloss.Style) []string {
	codeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7DD3FC"))
	boldStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF")).Bold(true)
	italicStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Italic(true)

	spans := parseInlineMarkdown(s)
	type styledWord struct {
		rendered string
		visW     int
		joinPrev bool
	}

	var words []styledWord
	prevEndsOpen := false
	for _, sp := range spans {
		if sp.kind == 1 {
			rtxt := codeStyle.Render(sp.text)
			words = append(words, styledWord{rendered: rtxt, visW: lipgloss.Width(rtxt), joinPrev: prevEndsOpen})
			prevEndsOpen = false
			continue
		}
		style := plainStyle
		if sp.kind == 2 {
			style = boldStyle
		} else if sp.kind == 3 {
			style = italicStyle
		}
		parts := strings.Fields(sp.text)
		leadingSpace := strings.HasPrefix(sp.text, " ")
		for idx, p := range parts {
			join := idx == 0 && !leadingSpace && len(words) > 0 && (isPunctPrefix(p) || prevEndsOpen)
			rtxt := style.Render(p)
			words = append(words, styledWord{rendered: rtxt, visW: lipgloss.Width(rtxt), joinPrev: join})
			prevEndsOpen = false
		}
		if len(parts) > 0 && !strings.HasSuffix(sp.text, " ") {
			last := parts[len(parts)-1]
			if strings.HasSuffix(last, "(") || strings.HasSuffix(last, "[") || strings.HasSuffix(last, "/") {
				prevEndsOpen = true
			}
		}
	}
	if len(words) == 0 {
		return nil
	}

	var out []string
	var cur strings.Builder
	curW := 0
	for _, w := range words {
		if curW == 0 {
			cur.WriteString(w.rendered)
			curW = w.visW
			continue
		}
		sep := " "
		sepW := 1
		if w.joinPrev {
			sep = ""
			sepW = 0
		}
		if curW+sepW+w.visW <= width {
			cur.WriteString(sep)
			cur.WriteString(w.rendered)
			curW += sepW + w.visW
		} else {
			out = append(out, cur.String())
			cur.Reset()
			cur.WriteString(w.rendered)
			curW = w.visW
		}
	}
	if curW > 0 {
		out = append(out, cur.String())
	}
	return out
}

func isPunctPrefix(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '.', ',', ':', ';', '!', '?', ')', ']':
		return true
	}
	return false
}
