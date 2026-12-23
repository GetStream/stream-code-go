package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func (m *cliModel) View() string {
	w := max(72, m.width)
	h := max(20, m.height)

	header := m.renderHeader(w)
	footer := m.renderComposer(w)
	availH := max(6, h-lipgloss.Height(header)-lipgloss.Height(footer)-1)

	allLines := m.renderTranscript(w - 2)
	maxScroll := max(0, len(allLines)-availH)
	offset := min(m.scrollOffset, maxScroll)

	var bodyLines []string
	if len(allLines) > availH {
		end := len(allLines) - offset
		start := max(0, end-availH)
		bodyLines = append([]string(nil), allLines[start:end]...)
	} else {
		bodyLines = append([]string(nil), allLines...)
	}
	for len(bodyLines) < availH {
		bodyLines = append(bodyLines, "")
	}

	// Overlay approval prompt, pickers, or autocomplete ABOVE the fixed input bar
	// without shifting the input area or scrolling existing content.
	var overlay string
	if m.pendingApproval != nil {
		overlay = m.renderApprovalPrompt(min(w-2, 114))
	} else if m.pickerOpen {
		overlay = m.renderPicker()
	} else if m.modePickerOpen {
		overlay = m.renderModePicker()
	} else if sug := m.matchingSuggestions(); len(sug) > 0 {
		overlay = m.renderAutocomplete(sug, min(w-2, 114))
	}
	if overlay != "" {
		ovLines := strings.Split(overlay, "\n")
		if len(ovLines) >= availH {
			bodyLines = ovLines[len(ovLines)-availH:]
		} else {
			start := availH - len(ovLines)
			copy(bodyLines[start:], ovLines)
		}
	}

	body := strings.Join(bodyLines, "\n")
	return lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
}

func (m *cliModel) renderHeader(w int) string {
	cur := modelByID(m.model)
	streamSky := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true)
	accent := lipgloss.NewStyle().Foreground(tc(cur.Color)).Bold(true)
	white := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(tc("#94A3B8"))
	sep := lipgloss.NewStyle().Foreground(tc("#334155")).Render("│")

	sid := "connecting..."
	if m.sessionID != "" {
		short := m.sessionID
		if len(short) > 8 {
			short = short[:8]
		}
		sid = short + " · live"
	}

	leftW := 54
	padLeft := func(s string) string {
		gap := max(1, leftW-lipgloss.Width(s))
		return s + strings.Repeat(" ", gap)
	}

	curMode := modeByID(m.mode)
	modeCmd := lipgloss.NewStyle().Foreground(tc("#C084FC")).Bold(true).Render("/mode")
	modeVal := lipgloss.NewStyle().Foreground(tc(curMode.Color)).Bold(true).Render(curMode.Short)
	appCmd := lipgloss.NewStyle().Foreground(tc("#F59E0B")).Bold(true).Render("/approval")
	appVal := dim.Render(" ask edits")
	if m.approval == approvalAuto {
		appCmd = lipgloss.NewStyle().Foreground(tc("#34D399")).Bold(true).Render("/approval")
		appVal = lipgloss.NewStyle().Foreground(tc("#34D399")).Render(" auto-accept")
	}

	dirLabel := middleTruncatePath(m.workDir, 33)
	dirView := lipgloss.NewStyle().Foreground(tc("#E2E8F0")).Render(dirLabel)
	if m.sandbox {
		dirLabel = middleTruncatePath(m.workDir, 24)
		dirView = lipgloss.NewStyle().Foreground(tc("#E2E8F0")).Render(dirLabel) +
			lipgloss.NewStyle().Foreground(tc("#FBBF24")).Render(" (sandbox)")
	}

	boat := renderStreamBoatLogo()
	row1 := padLeft(boat[0]+"  "+white.Render("Stream Code v0.1")+dim.Render(" · ")+streamSky.Render("getstream.io")) +
		sep + " " + accent.Render("/model") + dim.Render("   Opus 5.6 · GPT-6.3 · DeepSeek · Gemma 4 (+3)")
	row2 := padLeft(boat[1]+"  "+accent.Render(cur.Label)+dim.Render(" · "+sid)) +
		sep + " " + modeCmd + "    " + modeVal + dim.Render(" · ") + appCmd + appVal
	row3 := padLeft(boat[2]+"  "+dim.Render("dir ")+dirView) +
		sep + " " + lipgloss.NewStyle().Foreground(tc("#F4A261")).Bold(true).Render("/skills") +
		dim.Render(fmt.Sprintf("  %d · ", len(m.skills))) +
		lipgloss.NewStyle().Foreground(tc("#22C55E")).Bold(true).Render("/mcp") +
		dim.Render(fmt.Sprintf(" %d · ", len(m.connectors))) +
		lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render("/context") +
		dim.Render(" · /help")

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tc("#1769FF")).
		Padding(0, 1).
		Width(min(w-2, 114)).
		Render(strings.Join([]string{row1, row2, row3}, "\n"))

	return box
}

// renderStreamBoatLogo draws a solid monochrome Stream boat silhouette in 3 terminal lines
// using exact #38BDF8 (matching getstream.io) with zero gradient or jagged gaps.
func renderStreamBoatLogo() [3]string {
	style := lipgloss.NewStyle().Foreground(tc("#38BDF8"))
	lines := [3]string{
		"    ▄█▄    ",
		"▜█▄█████▄█▛",
		" ▝███████▘ ",
	}
	return [3]string{
		style.Render(lines[0]),
		style.Render(lines[1]),
		style.Render(lines[2]),
	}
}

func (m *cliModel) renderTranscript(w int) []string {
	var lines []string
	dim := lipgloss.NewStyle().Foreground(tc("#64748B"))

	if len(m.blocks) == 0 && !m.pickerOpen && !m.modePickerOpen {
		scope := "live workspace (edits ask for approval)"
		if m.sandbox {
			scope = "isolated temp sandbox (source untouched)"
		}
		lines = append(lines, "")
		lines = append(lines, "  "+lipgloss.NewStyle().Foreground(tc("#CBD5E1")).Render("Working dir: ")+lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render(m.workDir)+dim.Render(" · "+scope))
		lines = append(lines, dim.Render("  Modes: Agent · Ask (read-only) · Plan (read-only) · Multitask. Press Shift+Tab or /mode to switch."))
		lines = append(lines, dim.Render("  Type / for skills & commands, @ to reference files, Tab to autocomplete, /help for shortcuts."))
		return lines
	}

	for _, b := range m.blocks {
		lines = append(lines, "")
		switch b.Kind {
		case blockUser:
			promptIcon := lipgloss.NewStyle().Foreground(tc("#E07A5F")).Bold(true).Render("❯ ")
			wrapped := m.renderHighlightedLines(b.Text, max(36, w-5), true)
			for idx, wl := range wrapped {
				if idx == 0 {
					lines = append(lines, " "+promptIcon+wl)
				} else {
					lines = append(lines, "   "+wl)
				}
			}

		case blockTool:
			dot := lipgloss.NewStyle().Foreground(tc("#94A3B8")).Render("⏺ ")
			lines = append(lines, " "+dot+lipgloss.NewStyle().Foreground(tc("#CBD5E1")).Render(b.Text))

		case blockBatch:
			orch := modelByID(b.Model)
			dot := lipgloss.NewStyle().Foreground(tc(orch.Color)).Bold(true).Render("⏺ ")
			title := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true).Render("Orchestrator") +
				dim.Render(fmt.Sprintf(" (%s) · spawning %d parallel subagents across providers", orch.Label, len(b.Subagents)))
			lines = append(lines, " "+dot+title)

			for i, s := range b.Subagents {
				branch := "├─ "
				cont := "│  "
				if i == len(b.Subagents)-1 {
					branch = "└─ "
					cont = "   "
				}
				meta := modelByID(s.Model)
				var statusGlyph string
				if !s.Done {
					statusGlyph = lipgloss.NewStyle().Foreground(tc(meta.Color)).Bold(true).Render(spinner[m.frame])
				} else if s.OK {
					statusGlyph = lipgloss.NewStyle().Foreground(tc("#22C55E")).Bold(true).Render("✓")
				} else {
					statusGlyph = lipgloss.NewStyle().Foreground(tc("#EF4444")).Bold(true).Render("✗")
				}

				roleTag := lipgloss.NewStyle().Bold(true).Foreground(tc("#F8FAFC")).Render(fmt.Sprintf("%-10s", "["+s.Role+"]"))
				modelTag := lipgloss.NewStyle().Bold(true).Foreground(tc(meta.Color)).Render(fmt.Sprintf("%-15s", meta.Label))
				durStr := dim.Render(fmt.Sprintf("%.1fs", s.Elapsed.Seconds()))

				var detail string
				if s.Done {
					var badges []string
					if s.TestStatus != "" {
						col := "#22C55E"
						if s.TestStatus != "PASS" {
							col = "#EF4444"
						}
						badges = append(badges, lipgloss.NewStyle().Bold(true).Foreground(tc(col)).Render("go test -race "+s.TestStatus))
					}
					if s.Diff != "" {
						badges = append(badges, lipgloss.NewStyle().Foreground(tc("#93C5FD")).Render(s.Diff))
					}
					if len(badges) > 0 {
						detail = strings.Join(badges, dim.Render(" · "))
					} else if s.OK {
						detail = lipgloss.NewStyle().Foreground(tc("#86EFAC")).Render("done")
					} else {
						detail = lipgloss.NewStyle().Foreground(tc("#F87171")).Render("stopped")
					}
				} else {
					detail = lipgloss.NewStyle().Foreground(tc("#CBD5E1")).Render(s.Step)
				}

				lines = append(lines, fmt.Sprintf("   %s%s %s %s %s  %s", dim.Render(branch), statusGlyph, roleTag, modelTag, detail, durStr))
				if s.Done && s.Summary != "" {
					sumText := truncateStr(s.Summary, max(36, w-12))
					lines = append(lines, fmt.Sprintf("   %s  %s", dim.Render(cont), dim.Render("↳ "+sumText)))
				}
			}

		case blockAnswer:
			meta := modelByID(b.Model)
			dot := lipgloss.NewStyle().Foreground(tc(meta.Color)).Bold(true).Render("⏺ ")
			head := lipgloss.NewStyle().Foreground(tc(meta.Color)).Bold(true).Render(meta.Label)
			if b.Duration > 0 {
				head += dim.Render(fmt.Sprintf(" · %.1fs", b.Duration.Seconds()))
			} else if m.busyElapsed > 0 {
				head += dim.Render(fmt.Sprintf(" · streaming... %.1fs", m.busyElapsed.Seconds()))
			} else {
				head += dim.Render(" · streaming...")
			}
			lines = append(lines, " "+dot+head)
			for _, ml := range renderMarkdown(b.Text, max(40, w-6)) {
				lines = append(lines, "   "+ml)
			}

		case blockSwap:
			from := modelByID(b.FromModel)
			to := modelByID(b.Model)
			sid := m.sessionID
			if len(sid) > 8 {
				sid = sid[:8]
			}
			line := fmt.Sprintf(" ⇄ Switched model: %s → %s  %s",
				lipgloss.NewStyle().Foreground(tc(from.Color)).Render(from.Label),
				lipgloss.NewStyle().Bold(true).Foreground(tc(to.Color)).Render(to.Label),
				dim.Render(fmt.Sprintf("(same session %s · %.1fs)", sid, b.Duration.Seconds())),
			)
			lines = append(lines, line)

		case blockMode:
			opt := modeByID(b.Mode)
			tag := lipgloss.NewStyle().Foreground(tc(opt.Color)).Bold(true).Render(opt.Short)
			lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(opt.Desc+" ("+b.Text+")")))

		case blockApproval:
			if b.Approval == approvalAuto {
				tag := lipgloss.NewStyle().Foreground(tc("#34D399")).Bold(true).Render("✓ Auto-accept")
				lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(b.Text)))
			} else if b.OK {
				tag := lipgloss.NewStyle().Foreground(tc("#FBBF24")).Bold(true).Render("✓ Approved")
				lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(b.Text)))
			} else {
				tag := lipgloss.NewStyle().Foreground(tc("#F87171")).Bold(true).Render("▲ Manual edits")
				lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(b.Text)))
			}

		case blockDiff:
			lines = append(lines, " "+lipgloss.NewStyle().Foreground(tc("#60A5FA")).Bold(true).Render("⏺ Diff"))
			for _, dl := range strings.Split(b.Text, "\n") {
				trimmed := truncateStr(dl, max(40, w-6))
				switch {
				case strings.HasPrefix(dl, "+ "):
					lines = append(lines, "   "+lipgloss.NewStyle().Foreground(tc("#4ADE80")).Render(trimmed))
				case strings.HasPrefix(dl, "- "):
					lines = append(lines, "   "+lipgloss.NewStyle().Foreground(tc("#F87171")).Render(trimmed))
				case strings.HasPrefix(dl, "--- "):
					lines = append(lines, "   "+lipgloss.NewStyle().Foreground(tc("#CBD5E1")).Bold(true).Render(trimmed))
				default:
					lines = append(lines, "   "+dim.Render(trimmed))
				}
			}

		case blockTest:
			if b.OK {
				badge := lipgloss.NewStyle().Bold(true).Foreground(tc("#22C55E")).Render("✓ go test -race -count=1 ./... PASS")
				lines = append(lines, fmt.Sprintf(" %s  %s", badge, dim.Render(fmt.Sprintf("(%.1fs)", b.Duration.Seconds()))))
			} else {
				badge := lipgloss.NewStyle().Bold(true).Foreground(tc("#EF4444")).Render("✗ go test -race -count=1 ./... " + b.Text)
				lines = append(lines, fmt.Sprintf(" %s  %s", badge, dim.Render(fmt.Sprintf("(%.1fs)", b.Duration.Seconds()))))
			}

		case blockSkills:
			head := lipgloss.NewStyle().Foreground(tc("#F4A261")).Bold(true).Render("⏺ Skills") +
				dim.Render(fmt.Sprintf(" (%d loaded)", len(b.Skills)))
			lines = append(lines, " "+head)
			for _, sk := range b.Skills {
				name := styleForInputToken(tokSkill, false).Render(fmt.Sprintf("%-25s", "/"+sk.Name))
				desc := dim.Render(truncateStr(sk.Description, max(30, w-34)))
				lines = append(lines, fmt.Sprintf("   %s %s", name, desc))
			}
			lines = append(lines, "   "+dim.Render("Add any *.md skill to skills/ and Stream Agents syncs it automatically."))

		case blockAgents:
			head := lipgloss.NewStyle().Foreground(tc("#C084FC")).Bold(true).Render("⏺ Subagents") +
				dim.Render(" (used in Multitask mode via spawn_subagents)")
			lines = append(lines, " "+head)
			genName := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-18s", "general"))
			lines = append(lines, "   • "+genName+dim.Render("Built-in general-purpose worker (runs on any routed model, read-only or write)"))
			for _, ca := range b.CustomAgents {
				cName := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render(fmt.Sprintf("%-18s", ca.Name))
				desc := ca.Description
				if desc == "" {
					desc = "custom subagent"
				}
				if ca.DefaultModel != "" {
					desc += " · " + ca.DefaultModel
				}
				lines = append(lines, "   • "+cName+dim.Render(truncateStr(desc, max(30, w-28))))
			}
			lines = append(lines, "   "+dim.Render("Drop optional *.md files into agent/agents/ with frontmatter (name, description, model, read_only)."))

		case blockHelp:
			sky := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true)
			white := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true)
			lines = append(lines, " "+sky.Render("⏺ Shortcuts & Commands"))
			rows := [][2]string{
				{"Tab", "Autocomplete /commands, /skills, args (/mode, /model) & @files"},
				{"Shift+Tab", "Cycle mode (Agent · Ask · Plan · Multitask)"},
				{"↑ / ↓", "Navigate prompt history (or move in autocomplete menu)"},
				{"←/→ · Ctrl+A/E/W/U", "Move cursor, jump start/end, delete word, clear line"},
				{"PgUp / PgDn", "Scroll transcript (Shift+↑/↓ for 2 lines, Esc/End to jump live)"},
				{"Esc", "Cancel active generation/subagents, or dismiss menu / clear input"},
				{"/model · /mode · /approval", "Hot-swap model, switch mode, toggle edit/command approvals"},
				{"/context · /skills · /agents · /mcp", "Inspect context usage, skills, subagents & MCP connectors"},
				{"/diff · /test · /clear · /theme · /quit", "Workspace diff, go test -race, fresh session, theme, exit"},
			}
			for _, row := range rows {
				lines = append(lines, fmt.Sprintf("   %s  %s", white.Render(fmt.Sprintf("%-34s", row[0])), dim.Render(row[1])))
			}

		case blockMCP:
			head := lipgloss.NewStyle().Foreground(tc("#22C55E")).Bold(true).Render("⏺ MCP & OAuth Connectors") +
				dim.Render(fmt.Sprintf(" (%d available)", len(b.Connectors)))
			lines = append(lines, " "+head)
			shown := b.Connectors
			if len(shown) > 6 {
				shown = shown[:6]
			}
			for _, c := range shown {
				kindCol := "#60A5FA"
				if c.Kind == "mcp" {
					kindCol = "#22C55E"
				}
				badge := lipgloss.NewStyle().Foreground(tc(kindCol)).Bold(true).Render(fmt.Sprintf("%-6s", "["+strings.ToUpper(c.Kind)+"]"))
				name := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-18s", c.Name))
				idStr := dim.Render(fmt.Sprintf("%-16s", c.ID))
				authStr := lipgloss.NewStyle().Foreground(tc("#CBD5E1")).Render(c.Auth)
				lines = append(lines, fmt.Sprintf("   %s %s %s %s", badge, name, idStr, authStr))
			}
			if len(b.Connectors) > len(shown) {
				more := fmt.Sprintf("... +%d more · bind built-in or custom MCP servers in agent.yaml (OAuth + write approvals)", len(b.Connectors)-len(shown))
				lines = append(lines, "   "+dim.Render(truncateStr(more, max(40, w-6))))
			}

		case blockContext:
			lines = append(lines, m.renderContextBlock(b.Context, w)...)

		case blockNotice:
			lines = append(lines, " "+lipgloss.NewStyle().Foreground(tc("#94A3B8")).Render("↺ "+b.Text))

		case blockError:
			lines = append(lines, " "+lipgloss.NewStyle().Foreground(tc("#EF4444")).Bold(true).Render("✗ Error: "+b.Text))
		}
	}

	if m.busy && m.pendingApproval == nil && m.activeAns == nil && (len(m.blocks) == 0 || m.blocks[len(m.blocks)-1].Kind != blockBatch) {
		cur := modelByID(m.model)
		spin := lipgloss.NewStyle().Foreground(tc(cur.Color)).Bold(true).Render(spinner[m.frame])
		label := m.busyText
		if label == "" {
			switch m.mode {
			case modeMultitask:
				label = cur.Label + " orchestrating..."
			case modePlan:
				label = cur.Label + " planning (read-only)..."
			case modeAsk:
				label = cur.Label + " inspecting (read-only)..."
			default:
				label = cur.Label + " working..."
			}
		}
		elapsed := lipgloss.NewStyle().Foreground(tc("#94A3B8")).Render(fmt.Sprintf("%.1fs", m.busyElapsed.Seconds()))
		lines = append(lines, "", " "+spin+" "+dim.Render(label)+"  "+elapsed+"  "+dim.Render("(Esc to cancel)"))
	}
	if m.swapping {
		spin := lipgloss.NewStyle().Foreground(tc("#FACC15")).Bold(true).Render(spinner[m.frame])
		lines = append(lines, "", " "+spin+" "+lipgloss.NewStyle().Foreground(tc("#FACC15")).Render("Switching model..."))
	}

	return lines
}

func (m *cliModel) renderPicker() string {
	dim := lipgloss.NewStyle().Foreground(tc("#94A3B8"))
	var rows []string
	rows = append(rows, lipgloss.NewStyle().Bold(true).Foreground(tc("#F8FAFC")).Render("Select Active Model (hot-swap same live session)"))
	rows = append(rows, dim.Render("↑/↓ move · Enter swap · Esc cancel"))
	rows = append(rows, "")

	for i, opt := range availableModels {
		cursor := "  "
		if i == m.pickerIdx {
			cursor = lipgloss.NewStyle().Foreground(tc(opt.Color)).Bold(true).Render("▸ ")
		}
		dot := lipgloss.NewStyle().Foreground(tc(opt.Color)).Render("●")
		name := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(i == m.pickerIdx).Render(fmt.Sprintf("%-18s", opt.Label))
		prov := dim.Render(fmt.Sprintf("%-16s", opt.Provider))
		active := ""
		if opt.ID == m.model {
			active = lipgloss.NewStyle().Foreground(tc("#22C55E")).Render(" (active)")
		}
		rows = append(rows, fmt.Sprintf("%s%s %s %s%s", cursor, dot, name, prov, active))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tc("#1769FF")).
		Padding(0, 2).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderModePicker() string {
	dim := lipgloss.NewStyle().Foreground(tc("#94A3B8"))
	var rows []string
	rows = append(rows, lipgloss.NewStyle().Bold(true).Foreground(tc("#F8FAFC")).Render("Select Mode (Shift+Tab cycles anytime)"))
	rows = append(rows, dim.Render("↑/↓ move · Enter select · Esc cancel"))
	rows = append(rows, "")

	for i, opt := range availableModes {
		selected := i == m.modePickerIdx
		cursor := "  "
		if selected {
			cursor = lipgloss.NewStyle().Foreground(tc(opt.Color)).Bold(true).Render("▸ ")
		}
		icon := lipgloss.NewStyle().Foreground(tc(opt.Color)).Bold(selected).Render(opt.Icon)
		labelColor := "#CBD5E1"
		if selected {
			labelColor = "#FFFFFF"
		}
		label := lipgloss.NewStyle().Foreground(tc(labelColor)).Bold(selected).Render(fmt.Sprintf("%-18s", opt.Label))
		descColor := "#64748B"
		if selected {
			descColor = "#CBD5E1"
		}
		desc := lipgloss.NewStyle().Foreground(tc(descColor)).Render(opt.Desc)
		active := ""
		if opt.ID == m.mode {
			active = lipgloss.NewStyle().Foreground(tc("#22C55E")).Render(" (active)")
		}
		rows = append(rows, fmt.Sprintf("%s%s %s  %s%s", cursor, icon, label, desc, active))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tc("#1769FF")).
		Padding(0, 2).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderApprovalPrompt(maxW int) string {
	req := m.pendingApproval
	boxW := min(maxW, 92)
	amber := lipgloss.NewStyle().Foreground(tc("#FBBF24")).Bold(true)
	white := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(tc("#94A3B8"))
	green := lipgloss.NewStyle().Foreground(tc("#34D399")).Bold(true)
	red := lipgloss.NewStyle().Foreground(tc("#F87171")).Bold(true)
	sky := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true)

	rows := []string{
		amber.Render("▲ Approval Required") + dim.Render(" · ") + white.Render(req.Action),
		dim.Render(req.Detail),
	}
	if len(req.Preview) > 0 {
		rows = append(rows, "")
		for _, pl := range req.Preview {
			txt := truncateStr(pl, max(24, boxW-8))
			switch {
			case strings.HasPrefix(pl, "+ "):
				rows = append(rows, "  "+lipgloss.NewStyle().Foreground(tc("#4ADE80")).Render(txt))
			case strings.HasPrefix(pl, "- "):
				rows = append(rows, "  "+lipgloss.NewStyle().Foreground(tc("#F87171")).Render(txt))
			case strings.HasPrefix(pl, "$ "):
				rows = append(rows, "  "+sky.Render(txt))
			default:
				rows = append(rows, "  "+lipgloss.NewStyle().Foreground(tc("#CBD5E1")).Render(txt))
			}
		}
	}
	rows = append(rows, "",
		white.Render("[y]")+dim.Render(" Allow once   ")+
			green.Render("[a]")+dim.Render(" Auto-accept (session)   ")+
			red.Render("[n]")+dim.Render(" Deny"),
	)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tc("#F59E0B")).
		Padding(0, 2).
		Width(boxW).
		Render(strings.Join(rows, "\n"))
}
func (m *cliModel) renderComposer(w int) string {
	cur := modelByID(m.model)
	dim := lipgloss.NewStyle().Foreground(tc("#64748B"))
	ghostStyle := lipgloss.NewStyle().Foreground(tc("#475569"))
	div := lipgloss.NewStyle().Foreground(tc("#334155")).Render(strings.Repeat("─", min(w-2, 114)))

	prompt := lipgloss.NewStyle().Foreground(tc(cur.Color)).Bold(true).Render("❯ ")
	focused := m.ready && !m.busy && !m.swapping && m.pendingApproval == nil && !m.pickerOpen && !m.modePickerOpen
	cursorOn := (m.blinkTick/6)%2 == 0
	cursorInv := lipgloss.NewStyle().Background(tc("#E2E8F0")).Foreground(tc("#0F172A"))

	var inputView string
	if m.input == "" {
		placeholder := "Ask " + cur.Label + " anything, @file, Shift+Tab for modes, or /..."
		if !m.ready {
			placeholder = "Connecting to Stream Agents..."
		} else if m.swapping {
			placeholder = "Swapping model..."
		} else if m.busy {
			placeholder = fmt.Sprintf("Working... %.1fs (Esc to cancel)", m.busyElapsed.Seconds())
		} else {
			switch m.mode {
			case modeMultitask:
				placeholder = "Multitask ready: assign a task for parallel subagents, @file, or /..."
			case modePlan:
				placeholder = "Plan mode (read-only): describe a feature to draft a step-by-step plan..."
			case modeAsk:
				placeholder = "Ask mode (read-only): ask anything about this codebase..."
			}
		}
		if focused && cursorOn {
			r := []rune(placeholder)
			inputView = cursorInv.Render(string(r[0])) + dim.Render(string(r[1:]))
		} else {
			inputView = dim.Render(placeholder)
		}
	} else {
		r := []rune(m.input)
		pos := max(0, min(m.cursor, len(r)))
		kinds := m.classifyInputRunes(r)
		sug := m.matchingSuggestions()
		ghost := m.ghostCompletionSuffix(sug)

		var sb strings.Builder
		for i := 0; i < len(r); i++ {
			if focused && cursorOn && i == pos {
				sb.WriteString(cursorInv.Render(string(r[i])))
			} else {
				sb.WriteString(styleForInputToken(kinds[i], false).Render(string(r[i])))
			}
		}
		if pos == len(r) {
			if ghost != "" {
				gr := []rune(ghost)
				if focused && cursorOn {
					sb.WriteString(cursorInv.Render(string(gr[0])))
					if len(gr) > 1 {
						sb.WriteString(ghostStyle.Render(string(gr[1:])))
					}
				} else {
					sb.WriteString(ghostStyle.Render(ghost))
				}
			} else if focused && cursorOn {
				sb.WriteString(lipgloss.NewStyle().Background(tc("#E2E8F0")).Render(" "))
			} else {
				sb.WriteString(" ")
			}
		}

		// Show a crisp inline badge when the leading token is a recognized skill.
		if kinds[0] == tokSkill {
			sb.WriteString("  " + lipgloss.NewStyle().Foreground(tc("#F4A261")).Render("✦ skill"))
		}
		inputView = sb.String()
	}

	status := m.renderStatusBar(min(w-2, 114))
	return lipgloss.JoinVertical(lipgloss.Left, div, " "+prompt+inputView, div, status)
}

func (m *cliModel) renderStatusBar(maxW int) string {
	dim := lipgloss.NewStyle().Foreground(tc("#64748B"))
	sep := lipgloss.NewStyle().Foreground(tc("#334155")).Render("│")

	curMode := modeByID(m.mode)
	modeTag := lipgloss.NewStyle().Foreground(tc(curMode.Color)).Bold(true).Render(curMode.Short)
	appTag := lipgloss.NewStyle().Foreground(tc("#FBBF24")).Bold(true).Render("▲ Ask edits")
	if m.approval == approvalAuto {
		appTag = lipgloss.NewStyle().Foreground(tc("#34D399")).Bold(true).Render("✓ Auto-accept")
	}

	// Show live running subagents under the input bar.
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].Kind == blockBatch {
			var running []string
			for _, s := range m.blocks[i].Subagents {
				if !s.Done {
					meta := modelByID(s.Model)
					running = append(running, lipgloss.NewStyle().Foreground(tc(meta.Color)).Render(s.Role+" ("+meta.Label+")"))
				}
			}
			if len(running) > 0 {
				compactTag := lipgloss.NewStyle().Foreground(tc("#C084FC")).Bold(true).Render("✦ Multitask")
				spin := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render(spinner[m.frame])
				return fmt.Sprintf(" %s  %s  %s %s %s  %s",
					compactTag, sep, spin,
					lipgloss.NewStyle().Foreground(tc("#E2E8F0")).Bold(true).Render(fmt.Sprintf("%d running:", len(running))),
					strings.Join(running, dim.Render(" · ")),
					dim.Render("Esc cancel"),
				)
			}
			break
		}
	}

	badges := " " + modeTag + dim.Render("  ·  ") + appTag + "  " + sep + "  "
	if m.scrollOffset > 0 {
		return badges + lipgloss.NewStyle().Foreground(tc("#38BDF8")).Render(fmt.Sprintf("↑ scrolled +%d lines", m.scrollOffset)) + dim.Render(" · PgUp/PgDn scroll · Esc live")
	}
	if m.pendingApproval != nil {
		return badges + dim.Render("y allow once · a auto-accept · n deny")
	}
	if m.pickerOpen {
		return badges + dim.Render("↑/↓ move · Enter hot-swap model · Esc cancel")
	}
	if m.modePickerOpen {
		return badges + dim.Render("↑/↓ move · Enter switch mode · Esc cancel")
	}
	if m.busy {
		return badges + dim.Render("Esc cancel turn · PgUp/PgDn scroll · Ctrl+C quit")
	}
	if len(m.matchingSuggestions()) > 0 {
		return badges + dim.Render("↑/↓ select · Tab autocomplete · Enter run · Esc dismiss")
	}
	return badges + dim.Render("Shift+Tab: mode · @file · Tab: complete · /model · /context · /clear · /help")
}

func (m *cliModel) renderAutocomplete(sug []acSuggestion, maxW int) string {
	dim := lipgloss.NewStyle().Foreground(tc("#94A3B8"))
	selIdx := min(m.acIdx, len(sug)-1)
	var rows []string
	for i, s := range sug {
		prefix := "  "
		if i == selIdx {
			prefix = lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render("▸ ")
		}
		cmdColor := "#E2E8F0"
		tagView := lipgloss.NewStyle().Foreground(tc("#60A5FA")).Render("[cmd]  ")
		switch s.Tag {
		case "skill":
			cmdColor = "#F4A261"
			tagView = lipgloss.NewStyle().Foreground(tc("#F4A261")).Bold(true).Render("[skill]")
		case "mode":
			cmdColor = "#C084FC"
			tagView = lipgloss.NewStyle().Foreground(tc("#C084FC")).Bold(true).Render("[mode] ")
		case "model":
			cmdColor = "#34D399"
			tagView = lipgloss.NewStyle().Foreground(tc("#34D399")).Bold(true).Render("[model]")
		case "file":
			cmdColor = "#7DD3FC"
			tagView = lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render("[file] ")
		}
		if i == selIdx {
			cmdColor = "#FFFFFF"
		}
		cmdView := lipgloss.NewStyle().Foreground(tc(cmdColor)).Bold(i == selIdx).Render(fmt.Sprintf("%-24s", truncateStr(s.Display, 24)))
		descView := dim.Render(truncateStr(s.Desc, max(24, maxW-38)))
		rows = append(rows, fmt.Sprintf("%s%s %s  %s", prefix, cmdView, tagView, descView))
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tc("#334155")).
		Padding(0, 1).
		Width(maxW).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderContextBlock(snap *contextSnapshot, w int) []string {
	dim := lipgloss.NewStyle().Foreground(tc("#94A3B8"))
	muted := lipgloss.NewStyle().Foreground(tc("#64748B"))
	white := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true)

	if snap == nil {
		return []string{" " + dim.Render("No context data.")}
	}
	if snap.Err != "" {
		return []string{" " + lipgloss.NewStyle().Foreground(tc("#EF4444")).Bold(true).Render("✗ Context error: "+snap.Err)}
	}

	meta := modelByID(snap.RouterModel)
	accent := lipgloss.NewStyle().Foreground(tc(meta.Color)).Bold(true)
	head := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Bold(true).Render("⏺ Context Usage")

	lines := []string{" " + head}

	win := snap.ContextWindow
	if win <= 0 {
		win = 256_000
	}
	pct := float64(snap.CurrentPrompt) * 100.0 / float64(win)
	if pct > 100 {
		pct = 100
	}

	// Render a clean 36-cell segmented bar showing prompt occupancy vs free context window.
	barW := 36
	filled := int(pct / 100.0 * float64(barW))
	if snap.CurrentPrompt > 0 && filled == 0 {
		filled = 1
	}
	if filled > barW {
		filled = barW
	}
	bar := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Render(strings.Repeat("█", filled)) +
		lipgloss.NewStyle().Foreground(tc("#1E293B")).Render(strings.Repeat("█", barW-filled))

	truncStr := lipgloss.NewStyle().Foreground(tc("#22C55E")).Render("not truncated")
	if snap.ContextTruncated {
		truncStr = lipgloss.NewStyle().Foreground(tc("#FBBF24")).Render("compacted")
	}

	lines = append(lines,
		fmt.Sprintf("   %s  %s %s  %s",
			accent.Render(meta.Label),
			dim.Render("("+snap.RouterModel+")"),
			muted.Render("·"),
			truncStr,
		),
		fmt.Sprintf("   %s  %s / %s %s",
			bar,
			white.Render(fmtTokens(snap.CurrentPrompt)),
			dim.Render(fmtTokens(win)),
			dim.Render(fmt.Sprintf("(%.1f%% window)", pct)),
		),
	)

	if snap.Requests == 0 {
		lines = append(lines, "   "+muted.Render(fmt.Sprintf("No turns sent yet · %d skills · %d tools · %d connectors ready", snap.SkillsCount, snap.ToolsCount, snap.ConnectorsCount)))
		return lines
	}

	// Prompt parts for the active context + cumulative session totals.
	cInst := lipgloss.NewStyle().Foreground(tc("#38BDF8")).Render("■")
	cTools := lipgloss.NewStyle().Foreground(tc("#C084FC")).Render("■")
	cMsgs := lipgloss.NewStyle().Foreground(tc("#34D399")).Render("■")
	cUse := lipgloss.NewStyle().Foreground(tc("#FBBF24")).Render("■")

	lines = append(lines,
		fmt.Sprintf("   %s Instructions & skills (%d): %s   %s Tool defs (%d): %s   %s Messages: %s   %s Tool use: %s",
			cInst, snap.SkillsCount, white.Render(fmtTokens(snap.CurrentInst)),
			cTools, snap.ToolsCount, white.Render(fmtTokens(snap.CurrentToolDefs)),
			cMsgs, white.Render(fmtTokens(snap.CurrentMessages)),
			cUse, white.Render(fmtTokens(snap.CurrentToolUse)),
		),
		fmt.Sprintf("   %s %s in (%s cached) · %s out · %d req · %s",
			dim.Render("Session totals:"),
			white.Render(fmtTokens(snap.TotalInput)),
			dim.Render(fmtTokens(snap.TotalCachedInput)),
			white.Render(fmtTokens(snap.TotalOutput)),
			snap.Requests,
			lipgloss.NewStyle().Foreground(tc("#34D399")).Bold(true).Render(fmtUSD(snap.TotalCostMicros)),
		),
	)

	// Per-model breakdown verified by the router (keep math consistent with session totals).
	var primary []modelUsageRow
	var helperReqs, helperIn, helperOut, helperCost int64
	for _, mr := range snap.Models {
		if mr.IsHelper {
			helperReqs += mr.Requests
			helperIn += mr.InputTokens
			helperOut += mr.OutputTokens
			helperCost += mr.CostMicros
		} else {
			primary = append(primary, mr)
		}
	}
	if len(primary) > 0 || helperReqs > 0 {
		lines = append(lines, "   "+dim.Render("Models used in this session:"))
		for _, mr := range primary {
			mm := modelByID(mr.ID)
			dot := lipgloss.NewStyle().Foreground(tc(mm.Color)).Render("●")
			name := lipgloss.NewStyle().Foreground(tc("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-34s", truncateStr(mr.ID, 34)))
			stats := dim.Render(fmt.Sprintf("%2d req · %6s in · %5s out · %s",
				mr.Requests, fmtTokens(mr.InputTokens), fmtTokens(mr.OutputTokens), fmtUSD(mr.CostMicros)))
			lines = append(lines, fmt.Sprintf("     %s %s %s", dot, name, stats))
		}
		if helperReqs > 0 {
			dot := muted.Render("○")
			name := muted.Render(fmt.Sprintf("%-34s", "internal checks"))
			stats := muted.Render(fmt.Sprintf("%2d req · %6s in · %5s out · %s",
				helperReqs, fmtTokens(helperIn), fmtTokens(helperOut), fmtUSD(helperCost)))
			lines = append(lines, fmt.Sprintf("     %s %s %s", dot, name, stats))
		}
	}

	return lines
}

func fmtTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func fmtUSD(micros int64) string {
	usd := float64(micros) / 1_000_000.0
	if usd < 0.01 {
		return fmt.Sprintf("$%.4f", usd)
	}
	return fmt.Sprintf("$%.3f", usd)
}

func compactOneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func middleTruncatePath(p string, maxLen int) string {
	r := []rune(p)
	if len(r) <= maxLen || maxLen < 10 {
		return p
	}
	prefix := "…/"
	rest := p
	if strings.HasPrefix(p, "~/") {
		prefix = "~/…/"
		rest = strings.TrimPrefix(p, "~/")
	}
	parts := strings.Split(rest, "/")
	tail := ""
	for i := len(parts) - 1; i >= 0; i-- {
		cand := parts[i]
		if tail != "" {
			cand = parts[i] + "/" + tail
		}
		if len([]rune(prefix+cand)) <= maxLen {
			tail = cand
		} else {
			break
		}
	}
	if tail != "" {
		return prefix + tail
	}
	keepTail := max(4, maxLen-len([]rune(prefix)))
	return prefix + string(r[len(r)-keepTail:])
}

func truncateStr(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}
