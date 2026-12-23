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
	blockContext
	blockAgents
	blockHelp
	blockNotice
	blockError
)

type transcriptBlock struct {
	Kind         blockKind
	BatchID      int
	Model        string
	FromModel    string
	Mode         agentMode
	Approval     approvalPolicy
	Text         string
	OK           bool
	Duration     time.Duration
	Subagents    []*subagentNode
	Skills       []skillInfo
	Connectors   []connectorInfo
	CustomAgents []customSubagent
	Context      *contextSnapshot
}

type localTestDoneMsg struct {
	res testResult
}

type mcpLoadedMsg struct {
	query      string
	connectors []connectorInfo
}

type contextLoadedMsg struct {
	snap contextSnapshot
}

type tickMsg time.Time

type acSuggestion struct {
	Display      string
	Insert       string
	Tag          string // "cmd", "skill", "mode", "model", "file"
	Desc         string
	ReplaceStart int // rune index in input
	ReplaceEnd   int // rune index in input
	AppendSpace  bool
}

type inputTokenKind int

const (
	tokPlain inputTokenKind = iota
	tokSkill
	tokCommand
	tokModeCmd
	tokFile
)

type cliModel struct {
	ctx    context.Context
	engine *runtimeEngine
	events chan uiEvent

	width     int
	height    int
	frame     int
	blinkTick int
	workDir   string
	sandbox   bool

	ready       bool
	busy        bool
	busyText    string
	busyStart   time.Time
	busyElapsed time.Duration
	swapping    bool
	mode        agentMode
	approval    approvalPolicy
	sessionID   string
	model       string
	skills      []skillInfo
	connectors  []connectorInfo
	files       []string

	input           string
	cursor          int // rune index in input
	ctrlXPending    bool
	history         []string
	histIdx         int // len(history) means live unsent draft
	histDraft       string
	acIdx           int
	acDismissed     bool
	scrollOffset    int
	pickerOpen      bool
	pickerIdx       int
	modePickerOpen  bool
	modePickerIdx   int
	pendingApproval *approvalRequest
	blocks          []*transcriptBlock
	activeAns       *transcriptBlock
}

func newCLIModel(ctx context.Context, workDir string, sandbox bool, startModel string, startMode agentMode, startApproval approvalPolicy, events chan uiEvent) *cliModel {
	return &cliModel{
		ctx:      ctx,
		events:   events,
		width:    120,
		height:   36,
		workDir:  workDir,
		sandbox:  sandbox,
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

func (m *cliModel) refreshFiles() {
	if m.engine != nil {
		m.files = m.engine.Files()
	}
}

func (m *cliModel) closeEngine() {
	if m.engine != nil {
		m.engine.Close()
	}
}

func (m *cliModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tickMsg:
		m.frame = (m.frame + 1) % len(spinner)
		m.blinkTick++
		now := time.Time(msg)
		if m.busy && !m.busyStart.IsZero() && m.pendingApproval == nil {
			m.busyElapsed = now.Sub(m.busyStart)
		}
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
		m.stopBusy()
		m.blocks = append(m.blocks, &transcriptBlock{
			Kind:     blockTest,
			OK:       msg.res.Passed,
			Text:     msg.res.Summary,
			Duration: msg.res.Duration,
		})
		return m, nil

	case mcpLoadedMsg:
		m.stopBusy()
		m.blocks = append(m.blocks, &transcriptBlock{
			Kind:       blockMCP,
			Text:       msg.query,
			Connectors: msg.connectors,
		})
		return m, nil

	case contextLoadedMsg:
		m.stopBusy()
		snap := msg.snap
		m.blocks = append(m.blocks, &transcriptBlock{
			Kind:    blockContext,
			Context: &snap,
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
			m.refreshFiles()
		case uiOrchestratorTool:
			m.blocks = append(m.blocks, &transcriptBlock{
				Kind:  blockTool,
				Model: m.model,
				Text:  msg.Step,
			})
			if strings.HasPrefix(msg.Step, "Write(") || strings.HasPrefix(msg.Step, "Edit(") {
				m.refreshFiles()
			}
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
			m.refreshFiles()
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
			m.stopBusy()
			m.refreshFiles()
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
		case uiSessionReset:
			m.sessionID = msg.SessionID
			m.model = msg.Model
			m.stopBusy()
			m.activeAns = nil
			m.pendingApproval = nil
			m.scrollOffset = 0
			short := msg.SessionID
			if len(short) > 8 {
				short = short[:8]
			}
			m.blocks = []*transcriptBlock{
				{Kind: blockNotice, Text: fmt.Sprintf("Started fresh session %s (%s)", short, modelByID(msg.Model).Label)},
			}
		case uiTurnCancelled:
			wasBusy := m.busy || m.pendingApproval != nil || m.activeAns != nil
			if m.pendingApproval != nil {
				select {
				case m.pendingApproval.Resp <- approveDeny:
				default:
				}
				m.pendingApproval = nil
			}
			for _, b := range m.blocks {
				if b.Kind == blockBatch {
					for _, s := range b.Subagents {
						if !s.Done {
							s.Done = true
							s.OK = false
							s.Summary = "cancelled"
						}
					}
				}
			}
			m.stopBusy()
			m.activeAns = nil
			if wasBusy {
				m.blocks = append(m.blocks, &transcriptBlock{
					Kind: blockNotice,
					Text: "Cancelled active turn (Esc)",
				})
			}
		case uiError:
			m.stopBusy()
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
		return m.handleMainKey(msg)

	default:
		// Handle Kitty / CSI-u keyboard sequences (e.g. Ghostty / Kitty / WezTerm Cmd+Backspace)
		// that Bubble Tea v1 reports as unknownCSISequenceMsg.
		if s, ok := msg.(fmt.Stringer); ok {
			if m.handleUnknownCSI(s.String()) {
				return m, nil
			}
		}
	}
	return m, nil
}

func (m *cliModel) handleMainKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	sug := m.matchingSuggestions()

	// Handle macOS Natural Text Editing Cmd+Backspace (\x18\x7f).
	if m.ctrlXPending {
		m.ctrlXPending = false
		if msg.Type == tea.KeyBackspace || msg.Type == tea.KeyCtrlH {
			m.clearBeforeCursor()
			return m, nil
		}
	}

	switch msg.Type {
	case tea.KeyCtrlX:
		m.ctrlXPending = true
		return m, nil

	case tea.KeyCtrlC:
		m.closeEngine()
		return m, tea.Quit

	case tea.KeyPgUp:
		m.scrollOffset += 8
		return m, nil

	case tea.KeyPgDown:
		m.scrollOffset = max(0, m.scrollOffset-8)
		return m, nil

	case tea.KeyShiftUp:
		m.scrollOffset += 2
		return m, nil

	case tea.KeyShiftDown:
		m.scrollOffset = max(0, m.scrollOffset-2)
		return m, nil

	case tea.KeyShiftTab:
		if m.ready && !m.busy && !m.swapping {
			m.setMode(nextAgentMode(m.mode), "Shift+Tab")
			m.scrollOffset = 0
		}
		return m, nil

	case tea.KeyEsc:
		if m.busy {
			go m.engine.CancelTurn()
			return m, nil
		}
		if len(sug) > 0 {
			m.acDismissed = true
			m.acIdx = 0
			return m, nil
		}
		if m.scrollOffset > 0 {
			m.scrollOffset = 0
			return m, nil
		}
		if m.input != "" {
			m.input = ""
			m.cursor = 0
			m.acIdx = 0
			m.acDismissed = false
			m.blinkTick = 0
		}
		return m, nil

	case tea.KeyUp:
		if len(sug) > 0 {
			if m.acIdx > 0 {
				m.acIdx--
			}
			return m, nil
		}
		if !m.busy && !m.swapping && len(m.history) > 0 {
			if m.histIdx == len(m.history) {
				m.histDraft = m.input
			}
			if m.histIdx > 0 {
				m.histIdx--
				m.setInputEnd(m.history[m.histIdx])
				m.acDismissed = true
			}
		}
		return m, nil

	case tea.KeyDown:
		if len(sug) > 0 {
			if m.acIdx < len(sug)-1 {
				m.acIdx++
			}
			return m, nil
		}
		if !m.busy && !m.swapping && len(m.history) > 0 && m.histIdx < len(m.history) {
			m.histIdx++
			if m.histIdx == len(m.history) {
				m.setInputEnd(m.histDraft)
			} else {
				m.setInputEnd(m.history[m.histIdx])
			}
			m.acDismissed = true
		}
		return m, nil

	case tea.KeyTab:
		if len(sug) > 0 {
			m.applySuggestion(sug[min(m.acIdx, len(sug)-1)])
			return m, nil
		}
		return m, nil

	case tea.KeyLeft:
		if msg.Alt {
			m.moveWordLeft()
		} else if m.cursor > 0 {
			m.cursor--
		}
		m.blinkTick = 0
		return m, nil

	case tea.KeyRight:
		rLen := len([]rune(m.input))
		if msg.Alt {
			m.moveWordRight()
		} else if m.cursor < rLen {
			m.cursor++
		}
		m.blinkTick = 0
		return m, nil

	case tea.KeyCtrlLeft:
		m.moveWordLeft()
		m.blinkTick = 0
		return m, nil

	case tea.KeyCtrlRight:
		m.moveWordRight()
		m.blinkTick = 0
		return m, nil

	case tea.KeyHome, tea.KeyCtrlA:
		m.cursor = 0
		m.blinkTick = 0
		return m, nil

	case tea.KeyEnd, tea.KeyCtrlE:
		if m.input == "" && m.scrollOffset > 0 {
			m.scrollOffset = 0
			return m, nil
		}
		m.cursor = len([]rune(m.input))
		m.blinkTick = 0
		return m, nil

	case tea.KeyCtrlW:
		m.deleteWordBefore()
		return m, nil

	case tea.KeyCtrlU:
		m.clearBeforeCursor()
		return m, nil

	case tea.KeyCtrlK:
		r := []rune(m.input)
		if m.cursor < len(r) {
			m.input = string(r[:m.cursor])
			m.onInputEdited()
		}
		return m, nil

	case tea.KeyBackspace, tea.KeyCtrlH:
		if msg.Alt {
			m.deleteWordBefore()
			return m, nil
		}
		m.deleteBefore()
		return m, nil

	case tea.KeyDelete, tea.KeyCtrlD:
		m.deleteAt()
		return m, nil

	case tea.KeyEnter:
		if len(sug) > 0 {
			chosen := sug[min(m.acIdx, len(sug)-1)]
			// Completing an @file mention inserts the file and lets the user keep typing.
			if chosen.Tag == "file" {
				m.applySuggestion(chosen)
				return m, nil
			}
			// Complete a partial slash command/skill or argument before submitting.
			r := []rune(m.input)
			curTok := string(r[chosen.ReplaceStart:chosen.ReplaceEnd])
			if curTok != chosen.Insert {
				m.applySuggestion(chosen)
				// If it's a skill with no extra text yet, allow running immediately on Enter.
			}
		}
		m.acIdx = 0
		m.acDismissed = false
		m.blinkTick = 0
		m.scrollOffset = 0
		return m.submitInput()

	case tea.KeySpace:
		m.insertRunes([]rune{' '})
		return m, nil

	case tea.KeyRunes:
		if msg.Alt && len(msg.Runes) == 1 {
			switch msg.Runes[0] {
			case 'b', 'B':
				m.moveWordLeft()
				m.blinkTick = 0
				return m, nil
			case 'f', 'F':
				m.moveWordRight()
				m.blinkTick = 0
				return m, nil
			}
		}
		clean := make([]rune, 0, len(msg.Runes))
		for _, ch := range msg.Runes {
			if ch == '\r' || ch == '\n' {
				clean = append(clean, ' ')
			} else {
				clean = append(clean, ch)
			}
		}
		m.insertRunes(clean)
		return m, nil
	}
	return m, nil
}

func (m *cliModel) startBusy(text string) {
	m.busy = true
	m.busyText = text
	m.busyStart = time.Now()
	m.busyElapsed = 0
}

func (m *cliModel) stopBusy() {
	m.busy = false
	m.busyText = ""
	m.busyStart = time.Time{}
	m.busyElapsed = 0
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
		m.closeEngine()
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

func (m *cliModel) handlePickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		m.closeEngine()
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
	m.recordHistory(text)
	m.input = ""
	m.cursor = 0

	if text == "/quit" || text == "/exit" {
		m.closeEngine()
		return m, tea.Quit
	}
	if text == "/clear" || text == "/new" {
		m.startBusy("Opening fresh Stream Agents session...")
		return m, func() tea.Msg {
			if _, err := m.engine.ResetSession(m.ctx); err != nil {
				return uiEvent{Kind: uiError, Err: "clear failed: " + err.Error()}
			}
			return nil
		}
	}
	if text == "/theme" || strings.HasPrefix(text, "/theme ") {
		arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(text, "/theme")))
		nextDark := !lipgloss.HasDarkBackground()
		switch arg {
		case "light":
			nextDark = false
		case "dark":
			nextDark = true
		}
		lipgloss.SetHasDarkBackground(nextDark)
		label := "light"
		if nextDark {
			label = "dark"
		}
		m.blocks = append(m.blocks,
			&transcriptBlock{Kind: blockUser, Text: text},
			&transcriptBlock{Kind: blockNotice, Text: "Switched color theme to " + label},
		)
		return m, nil
	}
	if text == "/help" {
		m.blocks = append(m.blocks,
			&transcriptBlock{Kind: blockUser, Text: "/help"},
			&transcriptBlock{Kind: blockHelp},
		)
		return m, nil
	}
	if text == "/agents" {
		m.blocks = append(m.blocks,
			&transcriptBlock{Kind: blockUser, Text: "/agents"},
			&transcriptBlock{Kind: blockAgents, CustomAgents: m.engine.CustomAgents()},
		)
		return m, nil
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
	if text == "/context" {
		m.startBusy("Loading context usage...")
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: "/context"})
		return m, func() tea.Msg {
			return contextLoadedMsg{snap: m.engine.FetchContext(m.ctx)}
		}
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
		m.startBusy("Loading connectors...")
		m.blocks = append(m.blocks, &transcriptBlock{Kind: blockUser, Text: text})
		return m, func() tea.Msg {
			conns := m.engine.ListConnectors(m.ctx, q)
			return mcpLoadedMsg{query: q, connectors: conns}
		}
	}
	if text == "/diff" {
		diffText, _, _ := m.engine.ws.compactDiff(14)
		m.blocks = append(m.blocks,
			&transcriptBlock{Kind: blockUser, Text: "/diff"},
			&transcriptBlock{Kind: blockDiff, Text: diffText},
		)
		return m, nil
	}
	if text == "/test" {
		m.startBusy("Running go test -race -count=1 ./...")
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
				m.startBusy("")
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

	m.startBusy("")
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
