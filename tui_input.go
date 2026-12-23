package main

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
)

func (m *cliModel) handleUnknownCSI(raw string) bool {
	if !strings.HasPrefix(raw, "?CSI[") || !strings.HasSuffix(raw, "]?") {
		return false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(raw, "?CSI["), "]?")
	fields := strings.Fields(inner)
	seq := make([]byte, 0, len(fields))
	for _, f := range fields {
		var b int
		if _, err := fmt.Sscanf(f, "%d", &b); err == nil && b >= 0 && b <= 255 {
			seq = append(seq, byte(b))
		}
	}
	s := string(seq)
	switch s {
	case "127;9u", "127;10u", "8;9u", "8;10u": // Cmd+Backspace (CSI-u / Kitty)
		m.clearBeforeCursor()
		return true
	case "127;3u", "8;3u": // Option+Backspace (CSI-u / Kitty)
		m.deleteWordBefore()
		return true
	case "1;9D": // Cmd+Left
		m.cursor = 0
		m.blinkTick = 0
		return true
	case "1;9C": // Cmd+Right
		m.cursor = len([]rune(m.input))
		m.blinkTick = 0
		return true
	}
	return false
}

func (m *cliModel) onInputEdited() {
	m.acIdx = 0
	m.acDismissed = false
	m.blinkTick = 0
	m.histIdx = len(m.history)
}

func (m *cliModel) setInputEnd(s string) {
	m.input = s
	m.cursor = len([]rune(s))
	m.acIdx = 0
	m.blinkTick = 0
}

func (m *cliModel) insertRunes(ins []rune) {
	if len(ins) == 0 {
		return
	}
	r := []rune(m.input)
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor > len(r) {
		m.cursor = len(r)
	}
	next := make([]rune, 0, len(r)+len(ins))
	next = append(next, r[:m.cursor]...)
	next = append(next, ins...)
	next = append(next, r[m.cursor:]...)
	m.input = string(next)
	m.cursor += len(ins)
	m.onInputEdited()
}

func (m *cliModel) deleteBefore() {
	if m.cursor <= 0 {
		return
	}
	r := []rune(m.input)
	if m.cursor > len(r) {
		m.cursor = len(r)
	}
	next := append(r[:m.cursor-1], r[m.cursor:]...)
	m.input = string(next)
	m.cursor--
	m.onInputEdited()
}

func (m *cliModel) deleteAt() {
	r := []rune(m.input)
	if m.cursor < 0 || m.cursor >= len(r) {
		return
	}
	next := append(r[:m.cursor], r[m.cursor+1:]...)
	m.input = string(next)
	m.onInputEdited()
}

func (m *cliModel) clearBeforeCursor() {
	if m.cursor <= 0 {
		return
	}
	r := []rune(m.input)
	pos := min(m.cursor, len(r))
	m.input = string(r[pos:])
	m.cursor = 0
	m.onInputEdited()
}

func (m *cliModel) deleteWordBefore() {
	if m.cursor <= 0 {
		return
	}
	r := []rune(m.input)
	end := min(m.cursor, len(r))
	pos := end
	for pos > 0 && unicode.IsSpace(r[pos-1]) {
		pos--
	}
	for pos > 0 && !unicode.IsSpace(r[pos-1]) {
		pos--
	}
	next := append(r[:pos], r[end:]...)
	m.input = string(next)
	m.cursor = pos
	m.onInputEdited()
}

func (m *cliModel) moveWordLeft() {
	r := []rune(m.input)
	pos := min(m.cursor, len(r))
	for pos > 0 && unicode.IsSpace(r[pos-1]) {
		pos--
	}
	for pos > 0 && !unicode.IsSpace(r[pos-1]) {
		pos--
	}
	m.cursor = pos
}

func (m *cliModel) moveWordRight() {
	r := []rune(m.input)
	pos := min(m.cursor, len(r))
	for pos < len(r) && !unicode.IsSpace(r[pos]) {
		pos++
	}
	for pos < len(r) && unicode.IsSpace(r[pos]) {
		pos++
	}
	m.cursor = pos
}

func (m *cliModel) applySuggestion(s acSuggestion) {
	r := []rune(m.input)
	start := max(0, min(s.ReplaceStart, len(r)))
	end := max(start, min(s.ReplaceEnd, len(r)))
	ins := []rune(s.Insert)
	if s.AppendSpace {
		if end >= len(r) || r[end] != ' ' {
			ins = append(ins, ' ')
		}
	}
	next := make([]rune, 0, len(r)-(end-start)+len(ins))
	next = append(next, r[:start]...)
	next = append(next, ins...)
	next = append(next, r[end:]...)
	m.input = string(next)
	m.cursor = start + len(ins)
	m.acIdx = 0
	m.acDismissed = true
	m.blinkTick = 0
}

func tokenBoundsAt(r []rune, cursor int) (start, end int) {
	cursor = max(0, min(cursor, len(r)))
	start = cursor
	for start > 0 && !unicode.IsSpace(r[start-1]) {
		start--
	}
	end = cursor
	for end < len(r) && !unicode.IsSpace(r[end]) {
		end++
	}
	return start, end
}

func (m *cliModel) matchingSuggestions() []acSuggestion {
	if m.acDismissed || m.pickerOpen || m.modePickerOpen || m.pendingApproval != nil || m.busy || m.swapping || m.input == "" {
		return nil
	}
	r := []rune(m.input)
	cur := max(0, min(m.cursor, len(r)))
	tokStart, tokEnd := tokenBoundsAt(r, cur)
	tok := string(r[tokStart:tokEnd])

	// 1. @file autocomplete anywhere in input.
	if strings.HasPrefix(tok, "@") {
		q := strings.ToLower(strings.TrimPrefix(tok, "@"))
		var prefix, contains []acSuggestion
		for _, f := range m.files {
			low := strings.ToLower(f)
			sug := acSuggestion{
				Display:      "@" + f,
				Insert:       "@" + f,
				Tag:          "file",
				Desc:         "workspace file",
				ReplaceStart: tokStart,
				ReplaceEnd:   tokEnd,
				AppendSpace:  true,
			}
			if q == "" || strings.HasPrefix(low, q) {
				prefix = append(prefix, sug)
			} else if strings.Contains(low, q) {
				contains = append(contains, sug)
			}
		}
		out := append(prefix, contains...)
		if len(out) > 8 {
			out = out[:8]
		}
		return out
	}

	// 2. Argument autocomplete for /mode <...>, /model <...>, /approval <...>.
	if strings.HasPrefix(m.input, "/") && tokStart > 0 {
		firstCmd := strings.ToLower(strings.Fields(m.input)[0])
		argQ := strings.ToLower(tok)
		var out []acSuggestion
		switch firstCmd {
		case "/mode":
			for _, opt := range availableModes {
				id := string(opt.ID)
				if argQ == "" || strings.HasPrefix(id, argQ) || strings.Contains(strings.ToLower(opt.Label), argQ) {
					out = append(out, acSuggestion{
						Display:      id,
						Insert:       id,
						Tag:          "mode",
						Desc:         opt.Desc,
						ReplaceStart: tokStart,
						ReplaceEnd:   tokEnd,
					})
				}
			}
		case "/model":
			for _, opt := range availableModels {
				lowID := strings.ToLower(opt.ID)
				lowLbl := strings.ToLower(opt.Label)
				if argQ == "" || strings.Contains(lowID, argQ) || strings.Contains(lowLbl, argQ) {
					out = append(out, acSuggestion{
						Display:      opt.Label,
						Insert:       opt.ID,
						Tag:          "model",
						Desc:         opt.ID + " · " + opt.Provider,
						ReplaceStart: tokStart,
						ReplaceEnd:   tokEnd,
					})
				}
			}
		case "/approval":
			for _, pair := range [][2]string{
				{"manual", "Ask [y]/[a]/[n] before file edits or shell commands"},
				{"auto", "Auto-accept edits and commands for this session"},
			} {
				if argQ == "" || strings.HasPrefix(pair[0], argQ) {
					out = append(out, acSuggestion{
						Display:      pair[0],
						Insert:       pair[0],
						Tag:          "mode",
						Desc:         pair[1],
						ReplaceStart: tokStart,
						ReplaceEnd:   tokEnd,
					})
				}
			}
		case "/theme":
			for _, pair := range [][2]string{
				{"light", "High-contrast colors for light terminal backgrounds"},
				{"dark", "Colors tuned for dark terminal backgrounds"},
			} {
				if argQ == "" || strings.HasPrefix(pair[0], argQ) {
					out = append(out, acSuggestion{
						Display:      pair[0],
						Insert:       pair[0],
						Tag:          "cmd",
						Desc:         pair[1],
						ReplaceStart: tokStart,
						ReplaceEnd:   tokEnd,
					})
				}
			}
		}
		return out
	}

	// 3. Leading /command and /skill autocomplete.
	if tokStart != 0 || !strings.HasPrefix(tok, "/") {
		return nil
	}
	q := strings.ToLower(tok)
	appDesc := "Switch to auto-accept edits (currently asking before writes)"
	if m.approval == approvalAuto {
		appDesc = "Switch to manual edit approvals (currently auto-accepting)"
	}
	all := []acSuggestion{
		{Display: "/model", Insert: "/model", Tag: "cmd", Desc: "Hot-swap (Opus 5.6 · GPT-6.3 · DeepSeek V4.1 · Kimi · Gemma 4)"},
		{Display: "/mode", Insert: "/mode", Tag: "mode", Desc: "Choose mode: Agent · Ask (ro) · Plan (ro) · Multitask (Shift+Tab)"},
		{Display: "/approval", Insert: "/approval", Tag: "mode", Desc: appDesc},
		{Display: "/context", Insert: "/context", Tag: "cmd", Desc: "Inspect live context window, prompt tokens & models used"},
		{Display: "/skills", Insert: "/skills", Tag: "cmd", Desc: "List synced markdown skills (agent/orchestrator/skills/)"},
		{Display: "/agents", Insert: "/agents", Tag: "cmd", Desc: "List built-in general worker & custom agent/agents/*.md"},
		{Display: "/mcp", Insert: "/mcp", Tag: "cmd", Desc: "List available MCP & OAuth connectors"},
		{Display: "/diff", Insert: "/diff", Tag: "cmd", Desc: "Show colorized diff of workspace changes"},
		{Display: "/test", Insert: "/test", Tag: "cmd", Desc: "Run go test -race -count=1 ./... live"},
		{Display: "/clear", Insert: "/clear", Tag: "cmd", Desc: "Clear transcript and start a fresh Stream Agents session"},
		{Display: "/theme", Insert: "/theme", Tag: "cmd", Desc: "Switch color theme: light or dark (auto-detected on startup)"},
		{Display: "/help", Insert: "/help", Tag: "cmd", Desc: "Show commands, modes, and keyboard shortcuts"},
		{Display: "/quit", Insert: "/quit", Tag: "cmd", Desc: "Close session and exit Stream Code"},
	}
	for _, sk := range m.skills {
		all = append(all, acSuggestion{
			Display:     "/" + sk.Name,
			Insert:      "/" + sk.Name,
			Tag:         "skill",
			Desc:        sk.Description,
			AppendSpace: true,
		})
	}
	var exact, prefix, rest []acSuggestion
	trimmedQ := strings.TrimPrefix(q, "/")
	for _, s := range all {
		s.ReplaceStart = tokStart
		s.ReplaceEnd = tokEnd
		low := strings.ToLower(s.Insert)
		if low == q {
			exact = append(exact, s)
		} else if strings.HasPrefix(low, q) {
			prefix = append(prefix, s)
		} else if trimmedQ != "" && strings.Contains(low, trimmedQ) {
			rest = append(rest, s)
		}
	}
	out := append(append(exact, prefix...), rest...)
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

func (m *cliModel) recordHistory(text string) {
	if text == "" {
		return
	}
	if len(m.history) == 0 || m.history[len(m.history)-1] != text {
		m.history = append(m.history, text)
		if len(m.history) > 100 {
			m.history = m.history[len(m.history)-100:]
		}
	}
	m.histIdx = len(m.history)
	m.histDraft = ""
}

var slashCommandKinds = map[string]inputTokenKind{
	"/model":        tokCommand,
	"/context":      tokCommand,
	"/skills":       tokCommand,
	"/mcp":          tokCommand,
	"/agents":       tokCommand,
	"/diff":         tokCommand,
	"/test":         tokCommand,
	"/clear":        tokCommand,
	"/new":          tokCommand,
	"/theme":        tokCommand,
	"/help":         tokCommand,
	"/quit":         tokCommand,
	"/exit":         tokCommand,
	"/mode":         tokModeCmd,
	"/agent":        tokModeCmd,
	"/ask":          tokModeCmd,
	"/plan":         tokModeCmd,
	"/multitask":    tokModeCmd,
	"/orchestrator": tokModeCmd,
	"/approval":     tokModeCmd,
}

// classifyInputRunes tags each rune of text so recognized /skills, /commands,
// and @file mentions render with distinct highlights in both the input bar
// and sent transcript messages.
func (m *cliModel) classifyInputRunes(r []rune) []inputTokenKind {
	kinds := make([]inputTokenKind, len(r))
	if len(r) == 0 {
		return kinds
	}
	skillSet := make(map[string]struct{}, len(m.skills))
	for _, sk := range m.skills {
		skillSet[strings.ToLower("/"+sk.Name)] = struct{}{}
	}
	fileSet := make(map[string]struct{}, len(m.files))
	for _, f := range m.files {
		fileSet[strings.ToLower("@"+f)] = struct{}{}
	}

	// Scan whitespace-delimited tokens.
	i := 0
	tokIdx := 0
	for i < len(r) {
		for i < len(r) && unicode.IsSpace(r[i]) {
			i++
		}
		if i >= len(r) {
			break
		}
		start := i
		for i < len(r) && !unicode.IsSpace(r[i]) {
			i++
		}
		tok := strings.ToLower(string(r[start:i]))
		var k inputTokenKind
		if tokIdx == 0 && strings.HasPrefix(tok, "/") {
			if _, ok := skillSet[tok]; ok {
				k = tokSkill
			} else if ck, ok := slashCommandKinds[tok]; ok {
				k = ck
			}
		} else if strings.HasPrefix(tok, "@") {
			if _, ok := fileSet[tok]; ok {
				k = tokFile
			}
		}
		if k != tokPlain {
			for j := start; j < i; j++ {
				kinds[j] = k
			}
		}
		tokIdx++
	}
	return kinds
}

func styleForInputToken(k inputTokenKind, boldPlain bool) lipgloss.Style {
	switch k {
	case tokSkill:
		return lipgloss.NewStyle().Foreground(tc("#F4A261")).Bold(true)
	case tokCommand:
		return lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true)
	case tokModeCmd:
		return lipgloss.NewStyle().Foreground(tc("#C084FC")).Bold(true)
	case tokFile:
		return lipgloss.NewStyle().Foreground(tc("#7DD3FC")).Bold(true)
	default:
		st := lipgloss.NewStyle().Foreground(tc("#F8FAFC"))
		if boldPlain {
			st = st.Bold(true)
		}
		return st
	}
}

func (m *cliModel) renderHighlightedLines(text string, width int, boldPlain bool) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	if width < 20 {
		width = 20
	}
	skillSet := make(map[string]struct{}, len(m.skills))
	for _, sk := range m.skills {
		skillSet[strings.ToLower("/"+sk.Name)] = struct{}{}
	}
	fileSet := make(map[string]struct{}, len(m.files))
	for _, f := range m.files {
		fileSet[strings.ToLower("@"+f)] = struct{}{}
	}

	var out []string
	var cur strings.Builder
	curW := 0
	for idx, w := range words {
		low := strings.ToLower(w)
		k := tokPlain
		if idx == 0 && strings.HasPrefix(low, "/") {
			if _, ok := skillSet[low]; ok {
				k = tokSkill
			} else if ck, ok := slashCommandKinds[low]; ok {
				k = ck
			}
		} else if strings.HasPrefix(low, "@") {
			if _, ok := fileSet[low]; ok {
				k = tokFile
			}
		}
		rendered := styleForInputToken(k, boldPlain).Render(w)
		visW := lipgloss.Width(rendered)
		if curW == 0 {
			cur.WriteString(rendered)
			curW = visW
		} else if curW+1+visW <= width {
			cur.WriteByte(' ')
			cur.WriteString(rendered)
			curW += 1 + visW
		} else {
			out = append(out, cur.String())
			cur.Reset()
			cur.WriteString(rendered)
			curW = visW
		}
	}
	if curW > 0 {
		out = append(out, cur.String())
	}
	return out
}

// ghostCompletionSuffix returns the remaining inline Tab-completion suffix
// when the cursor is at the end of input and the highlighted suggestion extends it.
func (m *cliModel) ghostCompletionSuffix(sug []acSuggestion) string {
	if len(sug) == 0 {
		return ""
	}
	r := []rune(m.input)
	if m.cursor != len(r) {
		return ""
	}
	chosen := sug[min(m.acIdx, len(sug)-1)]
	if chosen.ReplaceEnd != len(r) {
		return ""
	}
	curTok := string(r[chosen.ReplaceStart:chosen.ReplaceEnd])
	if len(chosen.Insert) <= len(curTok) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(chosen.Insert), strings.ToLower(curTok)) {
		return chosen.Insert[len(curTok):]
	}
	return ""
}
