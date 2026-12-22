package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type subagentNode struct {
	Role       string
	Model      string
	Step       string
	Done       bool
	OK         bool
	Summary    string
	Diff       string
	TestStatus string
	StartedAt  time.Time
	Elapsed    time.Duration
}

type blockKind int

const (
	blockUser blockKind = iota
	blockBatch
	blockTool
	blockAnswer
	blockSwap
	blockMode
	blockApproval
	blockDiff
	blockTest
	blockSkills
	blockMCP
	blockError
)

type transcriptBlock struct {
	Kind       blockKind
	BatchID    int
	Model      string
	FromModel  string
	Mode       agentMode
	Approval   approvalPolicy
	Text       string
	OK         bool
	Duration   time.Duration
	Subagents  []*subagentNode
	Skills     []skillInfo
	Connectors []connectorInfo
}

type localTestDoneMsg struct {
	res testResult
}

type mcpLoadedMsg struct {
	query      string
	connectors []connectorInfo
}

type tickMsg time.Time

type slashSuggestion struct {
	Cmd  string
	Tag  string
	Desc string
}

type cliModel struct {
	ctx    context.Context
	engine *runtimeEngine
	events chan uiEvent

	width   int
	height  int
	frame   int
	workDir string

	ready      bool
	busy       bool
	busyText   string
	swapping   bool
	mode       agentMode
	approval   approvalPolicy
	sessionID  string
	model      string
	skills     []skillInfo
	connectors []connectorInfo

	input           string
	acIdx           int
	pickerOpen      bool
	pickerIdx       int
	modePickerOpen  bool
	modePickerIdx   int
	pendingApproval *approvalRequest
	blocks          []*transcriptBlock
	activeAns       *transcriptBlock
	errBanner       string
}

func newCLIModel(ctx context.Context, workDir, startModel string, startMode agentMode, startApproval approvalPolicy, events chan uiEvent) *cliModel {
	return &cliModel{
		ctx:      ctx,
		events:   events,
		width:    120,
		height:   36,
		workDir:  workDir,
		model:    startModel,
		mode:     startMode,
		approval: startApproval,
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(90*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func waitUIEvent(ch <-chan uiEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return ev
	}
}

func (m *cliModel) Init() tea.Cmd {
	return tea.Batch(
		tickCmd(),
		waitUIEvent(m.events),
		func() tea.Msg {
			if err := m.engine.Start(m.ctx); err != nil {
				return uiEvent{Kind: uiError, Err: err.Error()}
			}
			return nil
		},
	)
}

func (m *cliModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tickMsg:
		m.frame = (m.frame + 1) % len(spinner)
		now := time.Time(msg)
		for _, b := range m.blocks {
			if b.Kind == blockBatch {
				for _, s := range b.Subagents {
					if !s.Done {
						s.Elapsed = now.Sub(s.StartedAt)
					}
				}
			}
		}
		return m, tickCmd()

	case localTestDoneMsg:
		m.busy = false
		m.busyText = ""
		m.blocks = append(m.blocks, &transcriptBlock{
			Kind:     blockTest,
			OK:       msg.res.Passed,
			Text:     msg.res.Summary,
			Duration: msg.res.Duration,
		})
		return m, nil

	case mcpLoadedMsg:
		m.busy = false
		m.busyText = ""
		m.blocks = append(m.blocks, &transcriptBlock{
			Kind:       blockMCP,
			Text:       msg.query,
			Connectors: msg.connectors,
		})
		return m, nil

	case uiEvent:
		switch msg.Kind {
		case uiReady:
			m.ready = true
			m.sessionID = msg.SessionID
			m.model = msg.Model
			m.skills = msg.Skills
			m.connectors = msg.Connectors
		case uiOrchestratorTool:
			m.blocks = append(m.blocks, &transcriptBlock{
				Kind:  blockTool,
				Model: m.model,
				Text:  msg.Step,
			})
		case uiSubagentBatch:
			nodes := make([]*subagentNode, len(msg.Tasks))
			now := time.Now()
			for i, t := range msg.Tasks {
				nodes[i] = &subagentNode{
					Role:      t.Role,
					Model:     t.Model,
					Step:      "starting...",
					StartedAt: now,
				}
			}
			m.blocks = append(m.blocks, &transcriptBlock{
				Kind:      blockBatch,
				BatchID:   msg.BatchID,
				Model:     m.model,
				Subagents: nodes,
			})
		case uiSubagentStep:
			if s := m.findSubagent(msg.BatchID, msg.SubIdx); s != nil {
				s.Step = msg.Step
			}
		case uiSubagentDone:
			if s := m.findSubagent(msg.BatchID, msg.SubIdx); s != nil {
				s.Done = true
				s.OK = msg.StatusOK
				s.Summary = compactOneLine(msg.Text)
				s.Diff = msg.Diff
				s.TestStatus = msg.TestStatus
				s.Elapsed = msg.Duration
			}
		case uiAnswerDelta:
			if m.activeAns == nil {
				m.activeAns = &transcriptBlock{Kind: blockAnswer, Model: m.model}
				m.blocks = append(m.blocks, m.activeAns)
			}
			m.activeAns.Text += msg.Text
		case uiAnswerDone:
			if m.activeAns == nil {
				m.activeAns = &transcriptBlock{Kind: blockAnswer, Model: msg.Model}
				m.blocks = append(m.blocks, m.activeAns)
			}
			if strings.TrimSpace(m.activeAns.Text) == "" {
				m.activeAns.Text = msg.Text
			}
			m.activeAns.Duration = msg.Duration
			m.activeAns = nil
			m.busy = false
			m.busyText = ""
		case uiSwapped:
			m.model = msg.Model
			m.swapping = false
			m.blocks = append(m.blocks, &transcriptBlock{
				Kind:      blockSwap,
				FromModel: msg.FromModel,
				Model:     msg.Model,
				Duration:  msg.Duration,
			})
		case uiApprovalReq:
			m.pendingApproval = msg.Approval
		case uiApprovalChanged:
			m.approval = msg.ApprovalMode
		case uiError:
			m.busy = false
			m.busyText = ""
			m.swapping = false
			m.pendingApproval = nil
			m.activeAns = nil
			m.blocks = append(m.blocks, &transcriptBlock{
				Kind: blockError,
				Text: msg.Err,
			})
		}
		return m, waitUIEvent(m.events)

	case tea.KeyMsg:
		if m.pendingApproval != nil {
			return m.handleApprovalKey(msg)
		}
		if m.pickerOpen {
			return m.handlePickerKey(msg)
		}
		if m.modePickerOpen {
			return m.handleModePickerKey(msg)
		}
		sug := m.matchingSuggestions()
		switch msg.Type {
		case tea.KeyCtrlC:
			m.engine.Close()
			return m, tea.Quit
		case tea.KeyShiftTab:
			if m.ready && !m.busy && !m.swapping {
				m.setMode(nextAgentMode(m.mode), "Shift+Tab")
			}
			return m, nil
		case tea.KeyUp:
			if len(sug) > 0 && m.acIdx > 0 {
				m.acIdx--
			}
		case tea.KeyDown:
			if len(sug) > 0 && m.acIdx < len(sug)-1 {
				m.acIdx++
			}
		case tea.KeyTab:
			if len(sug) > 0 {
				idx := min(m.acIdx, len(sug)-1)
				m.input = sug[idx].Cmd
				m.acIdx = 0
			}
		case tea.KeyEsc:
			if strings.HasPrefix(m.input, "/") {
				m.input = ""
				m.acIdx = 0
			}
		case tea.KeyEnter:
			if len(sug) > 0 && m.input != sug[min(m.acIdx, len(sug)-1)].Cmd {
				m.input = sug[min(m.acIdx, len(sug)-1)].Cmd
			}
			m.acIdx = 0
			return m.submitInput()
		case tea.KeyBackspace, tea.KeyDelete:
			r := []rune(m.input)
			if len(r) > 0 {
				m.input = string(r[:len(r)-1])
				m.acIdx = 0
			}
		case tea.KeySpace:
			m.input += " "
			m.acIdx = 0
		case tea.KeyRunes:
			m.input += string(msg.Runes)
			m.acIdx = 0
		}
	}
	return m, nil
}

func (m *cliModel) setMode(next agentMode, source string) {
	m.mode = m.engine.SetMode(next)
	m.blocks = append(m.blocks, &transcriptBlock{
		Kind: blockMode,
		Mode: m.mode,
		Text: source,
	})
}

func (m *cliModel) setApproval(next approvalPolicy, source string) {
	m.approval = m.engine.SetApproval(next)
	m.blocks = append(m.blocks, &transcriptBlock{
		Kind:     blockApproval,
		Approval: m.approval,
		Text:     source,
	})
}

func (m *cliModel) handleApprovalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	req := m.pendingApproval
	switch msg.Type {
	case tea.KeyCtrlC:
		req.Resp <- approveDeny
		m.pendingApproval = nil
		m.engine.Close()
		return m, tea.Quit
	case tea.KeyEnter:
		m.pendingApproval = nil
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockApproval, Approval: approvalManual, OK: true, Text: "Allowed once: " + req.Action})
		req.Resp <- approveOnce
		return m, nil
	case tea.KeyEsc:
		m.pendingApproval = nil
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockApproval, Approval: approvalManual, OK: false, Text: "Denied: " + req.Action})
		req.Resp <- approveDeny
		return m, nil
	case tea.KeyRunes:
		switch strings.ToLower(string(msg.Runes)) {
		case "y":
			m.pendingApproval = nil
			m.blocks = append(m.blocks, &transcriptBlock{Kind: blockApproval, Approval: approvalManual, OK: true, Text: "Allowed once: " + req.Action})
			req.Resp <- approveOnce
		case "a":
			m.pendingApproval = nil
			m.approval = approvalAuto
			m.blocks = append(m.blocks, &transcriptBlock{Kind: blockApproval, Approval: approvalAuto, OK: true, Text: "Auto-accept edits enabled for this session"})
			req.Resp <- approveAuto
		case "n":
			m.pendingApproval = nil
			m.blocks = append(m.blocks, &transcriptBlock{Kind: blockApproval, Approval: approvalManual, OK: false, Text: "Denied: " + req.Action})
			req.Resp <- approveDeny
		}
	}
	return m, nil
}

func (m *cliModel) handleModePickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		m.engine.Close()
		return m, tea.Quit
	case tea.KeyEsc:
		m.modePickerOpen = false
		return m, nil
	case tea.KeyUp:
		if m.modePickerIdx > 0 {
			m.modePickerIdx--
		}
		return m, nil
	case tea.KeyDown:
		if m.modePickerIdx < len(availableModes)-1 {
			m.modePickerIdx++
		}
		return m, nil
	case tea.KeyEnter:
		chosen := availableModes[m.modePickerIdx]
		m.modePickerOpen = false
		if chosen.ID != m.mode {
			m.setMode(chosen.ID, "/mode")
		}
		return m, nil
	case tea.KeyRunes:
		switch string(msg.Runes) {
		case "k":
			if m.modePickerIdx > 0 {
				m.modePickerIdx--
			}
		case "j":
			if m.modePickerIdx < len(availableModes)-1 {
				m.modePickerIdx++
			}
		}
	}
	return m, nil
}

func (m *cliModel) matchingSuggestions() []slashSuggestion {
	if m.pickerOpen || m.modePickerOpen || m.pendingApproval != nil || m.busy || m.swapping || !strings.HasPrefix(m.input, "/") || strings.Contains(m.input, " ") {
		return nil
	}
	q := strings.ToLower(m.input)
	appDesc := "Switch to auto-accept edits (currently asking before writes)"
	if m.approval == approvalAuto {
		appDesc = "Switch to manual edit approvals (currently auto-accepting)"
	}
	all := []slashSuggestion{
		{Cmd: "/model", Tag: "cmd", Desc: "Hot-swap (Opus 5.6 · GPT-6.3 · DeepSeek V4.1 · Kimi · Gemma 4)"},
		{Cmd: "/mode", Tag: "mode", Desc: "Choose mode: Agent · Ask (ro) · Plan (ro) · Multitask (Shift+Tab)"},
		{Cmd: "/approval", Tag: "mode", Desc: appDesc},
		{Cmd: "/skills", Tag: "cmd", Desc: "List synced markdown skills (agent/orchestrator/skills/)"},
		{Cmd: "/mcp", Tag: "cmd", Desc: "List live router MCP & OAuth connectors"},
		{Cmd: "/diff", Tag: "cmd", Desc: "Show colorized diff of workspace changes"},
		{Cmd: "/test", Tag: "cmd", Desc: "Run go test -race -count=1 ./... live"},
	}
	for _, sk := range m.skills {
		all = append(all, slashSuggestion{
			Cmd:  "/" + sk.Name,
			Tag:  "skill",
			Desc: sk.Description,
		})
	}
	var exact, rest []slashSuggestion
	for _, s := range all {
		low := strings.ToLower(s.Cmd)
		if low == q {
			exact = append(exact, s)
		} else if strings.HasPrefix(low, q) || strings.Contains(low, strings.TrimPrefix(q, "/")) {
			rest = append(rest, s)
		}
	}
	out := append(exact, rest...)
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

func (m *cliModel) handlePickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		m.engine.Close()
		return m, tea.Quit
	case tea.KeyEsc:
		m.pickerOpen = false
		return m, nil
	case tea.KeyUp:
		if m.pickerIdx > 0 {
			m.pickerIdx--
		}
		return m, nil
	case tea.KeyDown:
		if m.pickerIdx < len(availableModels)-1 {
			m.pickerIdx++
		}
		return m, nil
	case tea.KeyEnter:
		chosen := availableModels[m.pickerIdx]
		m.pickerOpen = false
		if chosen.ID == m.model {
			return m, nil
		}
		m.swapping = true
		return m, func() tea.Msg {
			if _, err := m.engine.SwapModel(m.ctx, chosen.ID); err != nil {
				return uiEvent{Kind: uiError, Err: "swap failed: " + err.Error()}
			}
			return nil
		}
	case tea.KeyRunes:
		switch string(msg.Runes) {
		case "k":
			if m.pickerIdx > 0 {
				m.pickerIdx--
			}
		case "j":
			if m.pickerIdx < len(availableModels)-1 {
				m.pickerIdx++
			}
		}
	}
	return m, nil
}

func (m *cliModel) submitInput() (tea.Model, tea.Cmd) {
	text := strings.TrimSpace(m.input)
	if text == "" || !m.ready || m.busy || m.swapping {
		return m, nil
	}
	m.input = ""

	if text == "/quit" || text == "/exit" {
		m.engine.Close()
		return m, tea.Quit
	}
	if text == "/mode" {
		m.modePickerOpen = true
		for i, opt := range availableModes {
			if opt.ID == m.mode {
				m.modePickerIdx = i
				break
			}
		}
		return m, nil
	}
	if strings.HasPrefix(text, "/mode ") {
		target := parseAgentMode(strings.TrimPrefix(text, "/mode "))
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
		m.setMode(target, text)
		return m, nil
	}
	if text == "/agent" || text == "/ask" || text == "/plan" || text == "/multitask" || text == "/orchestrator" {
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
		m.setMode(parseAgentMode(strings.TrimPrefix(text, "/")), text)
		return m, nil
	}
	if text == "/approval" || strings.HasPrefix(text, "/approval ") {
		arg := strings.TrimSpace(strings.TrimPrefix(text, "/approval"))
		next := approvalAuto
		if arg == "" {
			if m.approval == approvalAuto {
				next = approvalManual
			}
		} else {
			next = parseApprovalPolicy(arg)
		}
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
		m.setApproval(next, text)
		return m, nil
	}
	if text == "/skills" {
		m.blocks = append(m.blocks,
			&transcriptBlock{Kind: blockUser, Text: "/skills"},
			&transcriptBlock{Kind: blockSkills, Skills: m.engine.Skills()},
		)
		return m, nil
	}
	if text == "/mcp" || strings.HasPrefix(text, "/mcp ") {
		q := strings.TrimSpace(strings.TrimPrefix(text, "/mcp"))
		m.busy = true
		m.busyText = "Querying GET /v1/agents/connectors..."
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
		return m, func() tea.Msg {
			conns := m.engine.ListConnectors(m.ctx, q)
			return mcpLoadedMsg{query: q, connectors: conns}
		}
	}
	if text == "/diff" {
		diffText, _, _ := m.engine.ws.compactDiff(10)
		m.blocks = append(m.blocks,
			&transcriptBlock{Kind: blockUser, Text: "/diff"},
			&transcriptBlock{Kind: blockDiff, Text: diffText},
		)
		return m, nil
	}
	if text == "/test" {
		m.busy = true
		m.busyText = "Running go test -race -count=1 ./..."
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: "/test"})
		return m, func() tea.Msg {
			res := m.engine.ws.runGoTest(m.ctx)
			return localTestDoneMsg{res: res}
		}
	}
	if text == "/model" {
		m.pickerOpen = true
		for i, opt := range availableModels {
			if opt.ID == m.model {
				m.pickerIdx = i
				break
			}
		}
		return m, nil
	}
	if strings.HasPrefix(text, "/model ") {
		target := strings.TrimSpace(strings.TrimPrefix(text, "/model "))
		m.swapping = true
		return m, func() tea.Msg {
			if _, err := m.engine.SwapModel(m.ctx, target); err != nil {
				return uiEvent{Kind: uiError, Err: "swap failed: " + err.Error()}
			}
			return nil
		}
	}
	if strings.HasPrefix(text, "/") {
		fields := strings.Fields(text)
		skillName := strings.TrimPrefix(fields[0], "/")
		for _, sk := range m.skills {
			if sk.Name == skillName {
				m.busy = true
				m.activeAns = nil
				m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
				prompt := fmt.Sprintf("Apply the %s skill (%s) to the workspace. %s", sk.Name, sk.Description, strings.TrimSpace(strings.TrimPrefix(text, fields[0])))
				return m, func() tea.Msg {
					if err := m.engine.SendPrompt(m.ctx, prompt); err != nil {
						return uiEvent{Kind: uiError, Err: err.Error()}
					}
					return nil
				}
			}
		}
	}

	m.busy = true
	m.activeAns = nil
	m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
	return m, func() tea.Msg {
		if err := m.engine.SendPrompt(m.ctx, text); err != nil {
			return uiEvent{Kind: uiError, Err: err.Error()}
		}
		return nil
	}
}

func (m *cliModel) findSubagent(batchID, idx int) *subagentNode {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		b := m.blocks[i]
		if b.Kind == blockBatch && b.BatchID == batchID && idx >= 0 && idx < len(b.Subagents) {
			return b.Subagents[idx]
		}
	}
	return nil
}

func (m *cliModel) View() string {
	w := max(72, m.width)
	h := max(20, m.height)

	header := m.renderHeader(w)
	footer := m.renderComposer(w)
	availH := max(6, h-lipgloss.Height(header)-lipgloss.Height(footer)-1)

	bodyLines := m.renderTranscript(w - 2)
	if len(bodyLines) > availH {
		bodyLines = bodyLines[len(bodyLines)-availH:]
	}
	for len(bodyLines) < availH {
		bodyLines = append(bodyLines, "")
	}

	// Overlay approval prompt, pickers, or slash autocomplete ABOVE the fixed input bar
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
	streamSky := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true)
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(cur.Color)).Bold(true)
	white := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")).Render("│")

	sid := "connecting..."
	if m.sessionID != "" {
		short := m.sessionID
		if len(short) > 8 {
			short = short[:8]
		}
		sid = short + " · live"
	}

	leftW := 49
	padLeft := func(s string) string {
		gap := max(1, leftW-lipgloss.Width(s))
		return s + strings.Repeat(" ", gap)
	}

	curMode := modeByID(m.mode)
	modeCmd := lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Bold(true).Render("/mode")
	modePill := lipgloss.NewStyle().Foreground(lipgloss.Color(curMode.Color)).Background(lipgloss.Color(curMode.Bg)).Bold(true).Render(" " + curMode.Short + " ")
	appCmd := lipgloss.NewStyle().Foreground(lipgloss.Color("#F59E0B")).Bold(true).Render("/approval")
	appVal := dim.Render(" ask edits")
	if m.approval == approvalAuto {
		appCmd = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true).Render("/approval")
		appVal = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Render(" auto-accept")
	}

	boat := renderStreamBoatLogo()
	row1 := padLeft(boat[0]+"  "+white.Render("Stream Code v0.1")+dim.Render(" · ")+streamSky.Render("getstream.io")) +
		sep + " " + accent.Render("/model") + dim.Render("   Opus 5.6 · GPT-6.3 · DeepSeek · Gemma 4 (+3)")
	row2 := padLeft(boat[1]+"  "+accent.Render(cur.Label)+dim.Render(" ("+cur.Provider+")")) +
		sep + " " + modeCmd + "    " + modePill + dim.Render(" · ") + appCmd + appVal
	row3 := padLeft(boat[2]+"  "+dim.Render(m.workDir+" · "+sid)) +
		sep + " " + lipgloss.NewStyle().Foreground(lipgloss.Color("#F4A261")).Bold(true).Render("/skills") +
		dim.Render(fmt.Sprintf("  %d synced · ", len(m.skills))) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Bold(true).Render("/mcp") +
		dim.Render(fmt.Sprintf(" %d connectors · /diff · /test", len(m.connectors)))

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#1769FF")).
		Padding(0, 1).
		Width(min(w-2, 114)).
		Render(strings.Join([]string{row1, row2, row3}, "\n"))

	return box
}

// renderStreamBoatLogo draws a solid monochrome Stream boat silhouette in 3 terminal lines
// using exact #38BDF8 (matching getstream.io) with zero gradient or jagged gaps.
func renderStreamBoatLogo() [3]string {
	style := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8"))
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
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	textStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0"))

	if len(m.blocks) == 0 && !m.pickerOpen && !m.modePickerOpen {
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Modes: Agent · Ask (read-only) · Plan (read-only) · Multitask. Press Shift+Tab or /mode to switch."))
		lines = append(lines, dim.Render("  Edits ask for approval by default (/approval to toggle auto-accept). Type /model to hot-swap anytime."))
		return lines
	}

	for _, b := range m.blocks {
		lines = append(lines, "")
		switch b.Kind {
		case blockUser:
			promptIcon := lipgloss.NewStyle().Foreground(lipgloss.Color("#E07A5F")).Bold(true).Render("❯ ")
			userText := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(b.Text)
			lines = append(lines, " "+promptIcon+userText)

		case blockTool:
			dot := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render("⏺ ")
			lines = append(lines, " "+dot+lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render(b.Text))

		case blockBatch:
			orch := modelByID(b.Model)
			dot := lipgloss.NewStyle().Foreground(lipgloss.Color(orch.Color)).Bold(true).Render("⏺ ")
			title := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render("Orchestrator") +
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
					statusGlyph = lipgloss.NewStyle().Foreground(lipgloss.Color(meta.Color)).Bold(true).Render(spinner[m.frame])
				} else if s.OK {
					statusGlyph = lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Bold(true).Render("✓")
				} else {
					statusGlyph = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444")).Bold(true).Render("✗")
				}

				roleTag := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC")).Render(fmt.Sprintf("[%-8s]", s.Role))
				modelTag := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(meta.Color)).Render(fmt.Sprintf("%-15s", meta.Label))
				durStr := dim.Render(fmt.Sprintf("%.1fs", s.Elapsed.Seconds()))

				detail := s.Step
				if s.Done {
					var badges []string
					if s.TestStatus != "" {
						col := "#22C55E"
						if s.TestStatus != "PASS" {
							col = "#EF4444"
						}
						badges = append(badges, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(col)).Render("go test -race "+s.TestStatus))
					}
					if s.Diff != "" {
						badges = append(badges, lipgloss.NewStyle().Foreground(lipgloss.Color("#93C5FD")).Render(s.Diff))
					}
					if len(badges) > 0 {
						detail = strings.Join(badges, dim.Render(" · "))
					} else {
						detail = lipgloss.NewStyle().Foreground(lipgloss.Color("#86EFAC")).Render("done")
					}
				} else {
					detail = lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render(s.Step)
				}

				lines = append(lines, fmt.Sprintf("   %s%s %s %s %s  %s", dim.Render(branch), statusGlyph, roleTag, modelTag, detail, durStr))
				if s.Done && s.Summary != "" {
					sumText := truncateStr(s.Summary, max(36, w-12))
					lines = append(lines, fmt.Sprintf("   %s  %s", dim.Render(cont), dim.Render("↳ "+sumText)))
				}
			}

		case blockAnswer:
			meta := modelByID(b.Model)
			dot := lipgloss.NewStyle().Foreground(lipgloss.Color(meta.Color)).Bold(true).Render("⏺ ")
			head := lipgloss.NewStyle().Foreground(lipgloss.Color(meta.Color)).Bold(true).Render(meta.Label)
			if b.Duration > 0 {
				head += dim.Render(fmt.Sprintf(" · %.1fs", b.Duration.Seconds()))
			} else {
				head += dim.Render(" · streaming...")
			}
			lines = append(lines, " "+dot+head)
			for _, wl := range wrapText(strings.TrimSpace(b.Text), max(40, w-6)) {
				lines = append(lines, "   "+textStyle.Render(wl))
			}

		case blockSwap:
			from := modelByID(b.FromModel)
			to := modelByID(b.Model)
			sid := m.sessionID
			if len(sid) > 8 {
				sid = sid[:8]
			}
			line := fmt.Sprintf(" ⇄ Hot-swapped model: %s → %s  %s",
				lipgloss.NewStyle().Foreground(lipgloss.Color(from.Color)).Render(from.Label),
				lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(to.Color)).Render(to.Label),
				dim.Render(fmt.Sprintf("(same session %s · %.1fs · session.Update)", sid, b.Duration.Seconds())),
			)
			lines = append(lines, line)

		case blockMode:
			opt := modeByID(b.Mode)
			pill := lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Background(lipgloss.Color(opt.Bg)).Bold(true).Render(" " + strings.ToUpper(opt.Short) + " ")
			lines = append(lines, fmt.Sprintf(" %s  %s", pill, dim.Render(opt.Desc+" ("+b.Text+")")))

		case blockApproval:
			if b.Approval == approvalAuto {
				pill := lipgloss.NewStyle().Foreground(lipgloss.Color("#D1FAE5")).Background(lipgloss.Color("#065F46")).Bold(true).Render(" ✓ AUTO-ACCEPT ")
				lines = append(lines, fmt.Sprintf(" %s  %s", pill, dim.Render(b.Text)))
			} else if b.OK {
				pill := lipgloss.NewStyle().Foreground(lipgloss.Color("#FEF3C7")).Background(lipgloss.Color("#92400E")).Bold(true).Render(" ✓ APPROVED ")
				lines = append(lines, fmt.Sprintf(" %s  %s", pill, dim.Render(b.Text)))
			} else {
				pill := lipgloss.NewStyle().Foreground(lipgloss.Color("#FEE2E2")).Background(lipgloss.Color("#991B1B")).Bold(true).Render(" ▲ MANUAL EDITS ")
				lines = append(lines, fmt.Sprintf(" %s  %s", pill, dim.Render(b.Text)))
			}

		case blockDiff:
			lines = append(lines, " "+lipgloss.NewStyle().Foreground(lipgloss.Color("#60A5FA")).Bold(true).Render("⏺ Diff"))
			for _, dl := range strings.Split(b.Text, "\n") {
				trimmed := truncateStr(dl, max(40, w-6))
				switch {
				case strings.HasPrefix(dl, "+ "):
					lines = append(lines, "   "+lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80")).Render(trimmed))
				case strings.HasPrefix(dl, "- "):
					lines = append(lines, "   "+lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Render(trimmed))
				case strings.HasPrefix(dl, "--- "):
					lines = append(lines, "   "+lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Bold(true).Render(trimmed))
				default:
					lines = append(lines, "   "+dim.Render(trimmed))
				}
			}

		case blockTest:
			if b.OK {
				badge := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#22C55E")).Render("✓ go test -race -count=1 ./... PASS")
				lines = append(lines, fmt.Sprintf(" %s  %s", badge, dim.Render(fmt.Sprintf("(%.1fs)", b.Duration.Seconds()))))
			} else {
				badge := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#EF4444")).Render("✗ go test -race -count=1 ./... "+b.Text)
				lines = append(lines, fmt.Sprintf(" %s  %s", badge, dim.Render(fmt.Sprintf("(%.1fs)", b.Duration.Seconds()))))
			}

		case blockSkills:
			head := lipgloss.NewStyle().Foreground(lipgloss.Color("#F4A261")).Bold(true).Render("⏺ Synced Skills") +
				dim.Render(fmt.Sprintf(" (%d loaded from agent/orchestrator/skills/ via agent.Sync)", len(b.Skills)))
			lines = append(lines, " "+head)
			for _, sk := range b.Skills {
				name := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-24s", sk.Name))
				desc := dim.Render(truncateStr(sk.Description, max(30, w-34)))
				lines = append(lines, fmt.Sprintf("   • %s %s", name, desc))
			}
			lines = append(lines, "   "+lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("Add any *.md skill to skills/ — Stream Agents syncs and activates it automatically."))

		case blockMCP:
			head := lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Bold(true).Render("⏺ Router MCP & OAuth Connectors") +
				dim.Render(fmt.Sprintf(" (%d available on GET /v1/agents/connectors)", len(b.Connectors)))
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
				badge := lipgloss.NewStyle().Foreground(lipgloss.Color(kindCol)).Bold(true).Render(fmt.Sprintf("[%-4s]", strings.ToUpper(c.Kind)))
				name := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-18s", c.Name))
				idStr := dim.Render(fmt.Sprintf("%-16s", c.ID))
				authStr := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render(c.Auth)
				lines = append(lines, fmt.Sprintf("   %s %s %s %s", badge, name, idStr, authStr))
			}
			if len(b.Connectors) > len(shown) {
				lines = append(lines, fmt.Sprintf("   %s", dim.Render(fmt.Sprintf("... +%d more connectors · bind built-in or custom MCP servers in agent.yaml (OAuth + write approvals built in)", len(b.Connectors)-len(shown)))))
			}

		case blockError:
			lines = append(lines, " "+lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444")).Bold(true).Render("✗ Error: "+b.Text))
		}
	}

	if m.busy && m.pendingApproval == nil && m.activeAns == nil && (len(m.blocks) == 0 || m.blocks[len(m.blocks)-1].Kind != blockBatch) {
		cur := modelByID(m.model)
		spin := lipgloss.NewStyle().Foreground(lipgloss.Color(cur.Color)).Bold(true).Render(spinner[m.frame])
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
		lines = append(lines, "", " "+spin+" "+dim.Render(label))
	}
	if m.swapping {
		spin := lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Bold(true).Render(spinner[m.frame])
		lines = append(lines, "", " "+spin+" "+lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Render("Hot-swapping model via PATCH /v1/agents/sessions/{id}..."))
	}

	return lines
}

func (m *cliModel) renderPicker() string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	var rows []string
	rows = append(rows, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC")).Render("Select Active Model (hot-swap same live session)"))
	rows = append(rows, dim.Render("↑/↓ move · Enter swap · Esc cancel"))
	rows = append(rows, "")

	for i, opt := range availableModels {
		cursor := "  "
		if i == m.pickerIdx {
			cursor = lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Bold(true).Render("▸ ")
		}
		dot := lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Render("●")
		name := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(i == m.pickerIdx).Render(fmt.Sprintf("%-18s", opt.Label))
		prov := dim.Render(fmt.Sprintf("%-16s", opt.Provider))
		active := ""
		if opt.ID == m.model {
			active = lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Render(" (active)")
		}
		rows = append(rows, fmt.Sprintf("%s%s %s %s%s", cursor, dot, name, prov, active))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#1769FF")).
		Padding(0, 2).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderModePicker() string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	var rows []string
	rows = append(rows, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC")).Render("Select Mode (Shift+Tab cycles anytime)"))
	rows = append(rows, dim.Render("↑/↓ move · Enter select · Esc cancel"))
	rows = append(rows, "")

	for i, opt := range availableModes {
		cursor := "  "
		if i == m.modePickerIdx {
			cursor = lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render("▸ ")
		}
		badge := lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Background(lipgloss.Color(opt.Bg)).Bold(true).Render(fmt.Sprintf(" %-18s ", opt.Short))
		desc := dim.Render(opt.Desc)
		active := ""
		if opt.ID == m.mode {
			active = lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Render(" (active)")
		}
		rows = append(rows, fmt.Sprintf("%s%s  %s%s", cursor, badge, desc, active))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#6D28D9")).
		Padding(0, 2).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderApprovalPrompt(maxW int) string {
	req := m.pendingApproval
	amber := lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Bold(true)
	white := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	green := lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true)
	red := lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Bold(true)

	rows := []string{
		amber.Render("▲ Approval Required") + dim.Render(" · ") + white.Render(req.Action),
		dim.Render(req.Detail),
		"",
		white.Render("[y]") + dim.Render(" Allow once   ") +
			green.Render("[a]") + dim.Render(" Auto-accept edits (session)   ") +
			red.Render("[n]") + dim.Render(" Deny"),
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#F59E0B")).
		Padding(0, 2).
		Width(min(maxW, 88)).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderComposer(w int) string {
	cur := modelByID(m.model)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	div := lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")).Render(strings.Repeat("─", min(w-2, 114)))

	prompt := lipgloss.NewStyle().Foreground(lipgloss.Color(cur.Color)).Bold(true).Render("❯ ")
	inputView := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Render(m.input) +
		lipgloss.NewStyle().Foreground(lipgloss.Color(cur.Color)).Render("▍")
	if m.input == "" && !m.busy && !m.swapping && m.pendingApproval == nil {
		switch m.mode {
		case modeMultitask:
			inputView = dim.Render("Multitask ready — assign a task for parallel subagents, or type /...")
		case modePlan:
			inputView = dim.Render("Plan mode (read-only) — describe a feature to draft a step-by-step plan...")
		case modeAsk:
			inputView = dim.Render("Ask mode (read-only) — ask anything about this codebase...")
		default:
			inputView = dim.Render("Ask " + cur.Label + " anything, press Shift+Tab for modes, or type /...")
		}
	}

	status := m.renderStatusBar(min(w-2, 114))
	return lipgloss.JoinVertical(lipgloss.Left, div, " "+prompt+inputView, div, status)
}

func (m *cliModel) renderStatusBar(maxW int) string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))

	curMode := modeByID(m.mode)
	modePill := lipgloss.NewStyle().Foreground(lipgloss.Color(curMode.Color)).Background(lipgloss.Color(curMode.Bg)).Bold(true).Render(" " + curMode.Short + " ")
	appPill := lipgloss.NewStyle().Foreground(lipgloss.Color("#FDE68A")).Background(lipgloss.Color("#334155")).Bold(true).Render(" ▲ Ask edits ")
	if m.approval == approvalAuto {
		appPill = lipgloss.NewStyle().Foreground(lipgloss.Color("#D1FAE5")).Background(lipgloss.Color("#065F46")).Bold(true).Render(" ✓ Auto-accept ")
	}

	// Show live running subagents under the input bar.
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].Kind == blockBatch {
			var running []string
			for _, s := range m.blocks[i].Subagents {
				if !s.Done {
					meta := modelByID(s.Model)
					running = append(running, lipgloss.NewStyle().Foreground(lipgloss.Color(meta.Color)).Render(s.Role+" ("+meta.Label+")"))
				}
			}
			if len(running) > 0 {
				compactPill := lipgloss.NewStyle().Foreground(lipgloss.Color("#F5F3FF")).Background(lipgloss.Color("#6D28D9")).Bold(true).Render(" ✦ Multitask ")
				spin := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render(spinner[m.frame])
				return fmt.Sprintf(" %s  %s %s %s", compactPill, spin, lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0")).Bold(true).Render(fmt.Sprintf("%d running:", len(running))), strings.Join(running, dim.Render(" · ")))
			}
			break
		}
	}

	pills := " " + modePill + " " + appPill
	if m.pendingApproval != nil {
		return pills + dim.Render("  y allow once · a auto-accept edits · n deny")
	}
	if m.pickerOpen {
		return pills + dim.Render("  ↑/↓ move · Enter hot-swap model · Esc cancel")
	}
	if m.modePickerOpen {
		return pills + dim.Render("  ↑/↓ move · Enter switch mode · Esc cancel")
	}
	if len(m.matchingSuggestions()) > 0 {
		return pills + dim.Render("  ↑/↓ select · Tab autocomplete · Enter run · Esc dismiss")
	}
	return pills + dim.Render("  Shift+Tab: mode · /approval · /model · /skills · /mcp · /diff · /test")
}

func (m *cliModel) renderAutocomplete(sug []slashSuggestion, maxW int) string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	selIdx := min(m.acIdx, len(sug)-1)
	var rows []string
	for i, s := range sug {
		prefix := "  "
		if i == selIdx {
			prefix = lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render("▸ ")
		}
		cmdColor := "#E2E8F0"
		tagView := lipgloss.NewStyle().Foreground(lipgloss.Color("#60A5FA")).Render("[cmd]  ")
		switch s.Tag {
		case "skill":
			cmdColor = "#F4A261"
			tagView = lipgloss.NewStyle().Foreground(lipgloss.Color("#F4A261")).Bold(true).Render("[skill]")
		case "mode":
			cmdColor = "#C084FC"
			tagView = lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Bold(true).Render("[mode] ")
		}
		if i == selIdx {
			cmdColor = "#FFFFFF"
		}
		cmdView := lipgloss.NewStyle().Foreground(lipgloss.Color(cmdColor)).Bold(i == selIdx).Render(fmt.Sprintf("%-24s", s.Cmd))
		descView := dim.Render(truncateStr(s.Desc, max(24, maxW-38)))
		rows = append(rows, fmt.Sprintf("%s%s %s  %s", prefix, cmdView, tagView, descView))
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#334155")).
		Padding(0, 1).
		Width(maxW).
		Render(strings.Join(rows, "\n"))
}

func compactOneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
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

func wrapText(s string, width int) []string {
	if width < 10 {
		return []string{s}
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		cur := ""
		for _, word := range words {
			if cur == "" {
				cur = word
				continue
			}
			if len([]rune(cur))+1+len([]rune(word)) <= width {
				cur += " " + word
			} else {
				out = append(out, cur)
				cur = word
			}
		}
		if cur != "" {
			out = append(out, cur)
		}
	}
	return out
}
