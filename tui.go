package main

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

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
	mode       agentMode
	approval   approvalPolicy
	sessionID  string
	model      string
	skills     []skillInfo
	connectors []connectorInfo
	files      []string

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
	errBanner       string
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
		m.engine.Close()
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

func (m *cliModel) submitInput() (tea.Model, tea.Cmd) {
	text := strings.TrimSpace(m.input)
	if text == "" || !m.ready || m.busy || m.swapping {
		return m, nil
	}
	m.recordHistory(text)
	m.input = ""
	m.cursor = 0

	if text == "/quit" || text == "/exit" {
		m.engine.Close()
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

	leftW := 54
	padLeft := func(s string) string {
		gap := max(1, leftW-lipgloss.Width(s))
		return s + strings.Repeat(" ", gap)
	}

	curMode := modeByID(m.mode)
	modeCmd := lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Bold(true).Render("/mode")
	modeVal := lipgloss.NewStyle().Foreground(lipgloss.Color(curMode.Color)).Bold(true).Render(curMode.Short)
	appCmd := lipgloss.NewStyle().Foreground(lipgloss.Color("#F59E0B")).Bold(true).Render("/approval")
	appVal := dim.Render(" ask edits")
	if m.approval == approvalAuto {
		appCmd = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true).Render("/approval")
		appVal = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Render(" auto-accept")
	}

	dirLabel := middleTruncatePath(m.workDir, 33)
	dirView := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0")).Render(dirLabel)
	if m.sandbox {
		dirLabel = middleTruncatePath(m.workDir, 24)
		dirView = lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0")).Render(dirLabel) +
			lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Render(" (sandbox)")
	}

	boat := renderStreamBoatLogo()
	row1 := padLeft(boat[0]+"  "+white.Render("Stream Code v0.1")+dim.Render(" · ")+streamSky.Render("getstream.io")) +
		sep + " " + accent.Render("/model") + dim.Render("   Opus 5.6 · GPT-6.3 · DeepSeek · Gemma 4 (+3)")
	row2 := padLeft(boat[1]+"  "+accent.Render(cur.Label)+dim.Render(" · "+sid)) +
		sep + " " + modeCmd + "    " + modeVal + dim.Render(" · ") + appCmd + appVal
	row3 := padLeft(boat[2]+"  "+dim.Render("dir ")+dirView) +
		sep + " " + lipgloss.NewStyle().Foreground(lipgloss.Color("#F4A261")).Bold(true).Render("/skills") +
		dim.Render(fmt.Sprintf("  %d · ", len(m.skills))) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Bold(true).Render("/mcp") +
		dim.Render(fmt.Sprintf(" %d · ", len(m.connectors))) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render("/context") +
		dim.Render(" · /help")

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
	cmdSet := map[string]inputTokenKind{
		"/model":        tokCommand,
		"/context":      tokCommand,
		"/skills":       tokCommand,
		"/mcp":          tokCommand,
		"/agents":       tokCommand,
		"/diff":         tokCommand,
		"/test":         tokCommand,
		"/clear":        tokCommand,
		"/new":          tokCommand,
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
			} else if ck, ok := cmdSet[tok]; ok {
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
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF6E")).Background(lipgloss.Color("#3B2614")).Bold(true)
	case tokCommand:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true)
	case tokModeCmd:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Bold(true)
	case tokFile:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#7DD3FC")).Background(lipgloss.Color("#162C42")).Bold(true)
	default:
		st := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC"))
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
	cmdSet := map[string]inputTokenKind{
		"/model": tokCommand, "/context": tokCommand, "/skills": tokCommand,
		"/mcp": tokCommand, "/agents": tokCommand, "/diff": tokCommand,
		"/test": tokCommand, "/clear": tokCommand, "/new": tokCommand,
		"/help": tokCommand, "/quit": tokCommand, "/exit": tokCommand,
		"/mode": tokModeCmd, "/agent": tokModeCmd, "/ask": tokModeCmd,
		"/plan": tokModeCmd, "/multitask": tokModeCmd, "/orchestrator": tokModeCmd,
		"/approval": tokModeCmd,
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
			} else if ck, ok := cmdSet[low]; ok {
				k = ck
			}
		} else if strings.HasPrefix(low, "@") {
			if _, ok := fileSet[low]; ok {
				k = tokFile
			}
		}
		var rendered string
		if k == tokSkill || k == tokFile {
			rendered = styleForInputToken(k, boldPlain).Render(" " + w + " ")
		} else {
			rendered = styleForInputToken(k, boldPlain).Render(w)
		}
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

func (m *cliModel) renderTranscript(w int) []string {
	var lines []string
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))

	if len(m.blocks) == 0 && !m.pickerOpen && !m.modePickerOpen {
		scope := "live workspace (edits ask for approval)"
		if m.sandbox {
			scope = "isolated temp sandbox (source untouched)"
		}
		lines = append(lines, "")
		lines = append(lines, "  "+lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render("Working dir: ")+lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render(m.workDir)+dim.Render(" · "+scope))
		lines = append(lines, dim.Render("  Modes: Agent · Ask (read-only) · Plan (read-only) · Multitask. Press Shift+Tab or /mode to switch."))
		lines = append(lines, dim.Render("  Type / for skills & commands, @ to reference files, Tab to autocomplete, /help for shortcuts."))
		return lines
	}

	for _, b := range m.blocks {
		lines = append(lines, "")
		switch b.Kind {
		case blockUser:
			promptIcon := lipgloss.NewStyle().Foreground(lipgloss.Color("#E07A5F")).Bold(true).Render("❯ ")
			wrapped := m.renderHighlightedLines(b.Text, max(36, w-5), true)
			for idx, wl := range wrapped {
				if idx == 0 {
					lines = append(lines, " "+promptIcon+wl)
				} else {
					lines = append(lines, "   "+wl)
				}
			}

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
					} else if s.OK {
						detail = lipgloss.NewStyle().Foreground(lipgloss.Color("#86EFAC")).Render("done")
					} else {
						detail = lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Render("stopped")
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
				lipgloss.NewStyle().Foreground(lipgloss.Color(from.Color)).Render(from.Label),
				lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(to.Color)).Render(to.Label),
				dim.Render(fmt.Sprintf("(same session %s · %.1fs)", sid, b.Duration.Seconds())),
			)
			lines = append(lines, line)

		case blockMode:
			opt := modeByID(b.Mode)
			tag := lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Bold(true).Render(opt.Short)
			lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(opt.Desc+" ("+b.Text+")")))

		case blockApproval:
			if b.Approval == approvalAuto {
				tag := lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true).Render("✓ Auto-accept")
				lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(b.Text)))
			} else if b.OK {
				tag := lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Bold(true).Render("✓ Approved")
				lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(b.Text)))
			} else {
				tag := lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Bold(true).Render("▲ Manual edits")
				lines = append(lines, fmt.Sprintf(" %s  %s", tag, dim.Render(b.Text)))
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
			head := lipgloss.NewStyle().Foreground(lipgloss.Color("#F4A261")).Bold(true).Render("⏺ Skills") +
				dim.Render(fmt.Sprintf(" (%d loaded)", len(b.Skills)))
			lines = append(lines, " "+head)
			for _, sk := range b.Skills {
				name := styleForInputToken(tokSkill, false).Render(" /" + sk.Name + " ")
				pad := strings.Repeat(" ", max(1, 26-len(sk.Name)-3))
				desc := dim.Render(truncateStr(sk.Description, max(30, w-34)))
				lines = append(lines, fmt.Sprintf("   %s%s%s", name, pad, desc))
			}
			lines = append(lines, "   "+dim.Render("Add any *.md skill to skills/ and Stream Agents syncs it automatically."))

		case blockAgents:
			head := lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Bold(true).Render("⏺ Subagents") +
				dim.Render(" (used in Multitask mode via spawn_subagents)")
			lines = append(lines, " "+head)
			genName := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-18s", "general"))
			lines = append(lines, "   • "+genName+dim.Render("Built-in general-purpose worker (runs on any routed model, read-only or write)"))
			for _, ca := range b.CustomAgents {
				cName := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render(fmt.Sprintf("%-18s", ca.Name))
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
			sky := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true)
			white := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true)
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
				{"/diff · /test · /clear · /quit", "Workspace diff, go test -race, fresh session, exit"},
			}
			for _, row := range rows {
				lines = append(lines, fmt.Sprintf("   %s  %s", white.Render(fmt.Sprintf("%-34s", row[0])), dim.Render(row[1])))
			}

		case blockMCP:
			head := lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Bold(true).Render("⏺ MCP & OAuth Connectors") +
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
				badge := lipgloss.NewStyle().Foreground(lipgloss.Color(kindCol)).Bold(true).Render(fmt.Sprintf("[%-4s]", strings.ToUpper(c.Kind)))
				name := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-18s", c.Name))
				idStr := dim.Render(fmt.Sprintf("%-16s", c.ID))
				authStr := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render(c.Auth)
				lines = append(lines, fmt.Sprintf("   %s %s %s %s", badge, name, idStr, authStr))
			}
			if len(b.Connectors) > len(shown) {
				more := fmt.Sprintf("... +%d more · bind built-in or custom MCP servers in agent.yaml (OAuth + write approvals)", len(b.Connectors)-len(shown))
				lines = append(lines, "   "+dim.Render(truncateStr(more, max(40, w-6))))
			}

		case blockContext:
			lines = append(lines, m.renderContextBlock(b.Context, w)...)

		case blockNotice:
			lines = append(lines, " "+lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render("↺ "+b.Text))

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
		elapsed := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render(fmt.Sprintf("%.1fs", m.busyElapsed.Seconds()))
		lines = append(lines, "", " "+spin+" "+dim.Render(label)+"  "+elapsed+"  "+dim.Render("(Esc to cancel)"))
	}
	if m.swapping {
		spin := lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Bold(true).Render(spinner[m.frame])
		lines = append(lines, "", " "+spin+" "+lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Render("Switching model..."))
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
		selected := i == m.modePickerIdx
		cursor := "  "
		if selected {
			cursor = lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Bold(true).Render("▸ ")
		}
		icon := lipgloss.NewStyle().Foreground(lipgloss.Color(opt.Color)).Bold(selected).Render(opt.Icon)
		labelColor := "#CBD5E1"
		if selected {
			labelColor = "#FFFFFF"
		}
		label := lipgloss.NewStyle().Foreground(lipgloss.Color(labelColor)).Bold(selected).Render(fmt.Sprintf("%-18s", opt.Label))
		descColor := "#64748B"
		if selected {
			descColor = "#CBD5E1"
		}
		desc := lipgloss.NewStyle().Foreground(lipgloss.Color(descColor)).Render(opt.Desc)
		active := ""
		if opt.ID == m.mode {
			active = lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Render(" (active)")
		}
		rows = append(rows, fmt.Sprintf("%s%s %s  %s%s", cursor, icon, label, desc, active))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#1769FF")).
		Padding(0, 2).
		Render(strings.Join(rows, "\n"))
}

func (m *cliModel) renderApprovalPrompt(maxW int) string {
	req := m.pendingApproval
	boxW := min(maxW, 92)
	amber := lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Bold(true)
	white := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	green := lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true)
	red := lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Bold(true)
	sky := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true)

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
				rows = append(rows, "  "+lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80")).Render(txt))
			case strings.HasPrefix(pl, "- "):
				rows = append(rows, "  "+lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Render(txt))
			case strings.HasPrefix(pl, "$ "):
				rows = append(rows, "  "+sky.Render(txt))
			default:
				rows = append(rows, "  "+lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render(txt))
			}
		}
	}
	rows = append(rows, "",
		white.Render("[y]") + dim.Render(" Allow once   ") +
			green.Render("[a]") + dim.Render(" Auto-accept (session)   ") +
			red.Render("[n]") + dim.Render(" Deny"),
	)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#F59E0B")).
		Padding(0, 2).
		Width(boxW).
		Render(strings.Join(rows, "\n"))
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

func (m *cliModel) renderComposer(w int) string {
	cur := modelByID(m.model)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	ghostStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#475569"))
	div := lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")).Render(strings.Repeat("─", min(w-2, 114)))

	prompt := lipgloss.NewStyle().Foreground(lipgloss.Color(cur.Color)).Bold(true).Render("❯ ")
	focused := m.ready && !m.busy && !m.swapping && m.pendingApproval == nil && !m.pickerOpen && !m.modePickerOpen
	cursorOn := (m.blinkTick/6)%2 == 0
	cursorInv := lipgloss.NewStyle().Background(lipgloss.Color("#E2E8F0")).Foreground(lipgloss.Color("#0F172A"))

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
				sb.WriteString(lipgloss.NewStyle().Background(lipgloss.Color("#E2E8F0")).Render(" "))
			} else {
				sb.WriteString(" ")
			}
		}

		// Show a crisp inline badge when the leading token is a recognized skill.
		if kinds[0] == tokSkill {
			sb.WriteString("  " + lipgloss.NewStyle().Foreground(lipgloss.Color("#F4A261")).Render("✦ skill"))
		}
		inputView = sb.String()
	}

	status := m.renderStatusBar(min(w-2, 114))
	return lipgloss.JoinVertical(lipgloss.Left, div, " "+prompt+inputView, div, status)
}

func (m *cliModel) renderStatusBar(maxW int) string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")).Render("│")

	curMode := modeByID(m.mode)
	modeTag := lipgloss.NewStyle().Foreground(lipgloss.Color(curMode.Color)).Bold(true).Render(curMode.Short)
	appTag := lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Bold(true).Render("▲ Ask edits")
	if m.approval == approvalAuto {
		appTag = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true).Render("✓ Auto-accept")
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
				compactTag := lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Bold(true).Render("✦ Multitask")
				spin := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render(spinner[m.frame])
				return fmt.Sprintf(" %s  %s  %s %s %s  %s",
					compactTag, sep, spin,
					lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0")).Bold(true).Render(fmt.Sprintf("%d running:", len(running))),
					strings.Join(running, dim.Render(" · ")),
					dim.Render("Esc cancel"),
				)
			}
			break
		}
	}

	badges := " " + modeTag + dim.Render("  ·  ") + appTag + "  " + sep + "  "
	if m.scrollOffset > 0 {
		return badges + lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Render(fmt.Sprintf("↑ scrolled +%d lines", m.scrollOffset)) + dim.Render(" · PgUp/PgDn scroll · Esc live")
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
		case "model":
			cmdColor = "#34D399"
			tagView = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true).Render("[model]")
		case "file":
			cmdColor = "#7DD3FC"
			tagView = lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render("[file] ")
		}
		if i == selIdx {
			cmdColor = "#FFFFFF"
		}
		cmdView := lipgloss.NewStyle().Foreground(lipgloss.Color(cmdColor)).Bold(i == selIdx).Render(fmt.Sprintf("%-24s", truncateStr(s.Display, 24)))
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

func (m *cliModel) renderContextBlock(snap *contextSnapshot, w int) []string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	white := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true)

	if snap == nil {
		return []string{" " + dim.Render("No context data.")}
	}
	if snap.Err != "" {
		return []string{" " + lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444")).Bold(true).Render("✗ Context error: "+snap.Err)}
	}

	meta := modelByID(snap.RouterModel)
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(meta.Color)).Bold(true)
	head := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Bold(true).Render("⏺ Context Usage")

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
	bar := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Render(strings.Repeat("█", filled)) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("#1E293B")).Render(strings.Repeat("█", barW-filled))

	truncStr := lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Render("not truncated")
	if snap.ContextTruncated {
		truncStr = lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Render("compacted")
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
	cInst := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Render("■")
	cTools := lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Render("■")
	cMsgs := lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Render("■")
	cUse := lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Render("■")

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
			lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Bold(true).Render(fmtUSD(snap.TotalCostMicros)),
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
			dot := lipgloss.NewStyle().Foreground(lipgloss.Color(mm.Color)).Render("●")
			name := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(fmt.Sprintf("%-34s", truncateStr(mr.ID, 34)))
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
