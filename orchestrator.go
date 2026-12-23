package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/stream-agents-go/acceleration"
	"github.com/GetStream/stream-agents-go/agents"
	"github.com/GetStream/stream-agents-go/client"
	"github.com/GetStream/stream-agents-go/stream"
	"github.com/GetStream/stream-agents-go/tools"
)

type modelOption struct {
	ID            string
	Label         string
	Provider      string
	Color         string
	ContextWindow int64
}

var availableModels = []modelOption{
	{ID: "anthropic/claude-opus-5-6", Label: "Claude Opus 5.6", Provider: "Anthropic", Color: "#E07A5F", ContextWindow: 1_000_000},
	{ID: "openai/gpt-6.3-astra", Label: "GPT-6.3 Astra", Provider: "OpenAI", Color: "#10B981", ContextWindow: 1_050_000},
	{ID: "gemini/gemini-4-neon", Label: "Gemini 4 Neon", Provider: "Google", Color: "#60A5FA", ContextWindow: 1_048_576},
	{ID: "xai/grok-4.7", Label: "Grok 4.7", Provider: "xAI", Color: "#C084FC", ContextWindow: 500_000},
	{ID: "deepseek/DeepSeek-V4.1-Flash-1214", Label: "DeepSeek V4.1", Provider: "Open Weights", Color: "#38BDF8", ContextWindow: 1_048_576},
	{ID: "baseten/moonshotai/Kimi-K3.1-Pro", Label: "Kimi K3.1 Pro", Provider: "Open Weights", Color: "#F59E0B", ContextWindow: 1_048_576},
	{ID: "gemma/gemma-4-26B-A4B-it", Label: "Gemma 4 26B", Provider: "Open · Free GPU", Color: "#34D399", ContextWindow: 256_000},
}

func modelByID(id string) modelOption {
	for _, m := range availableModels {
		if m.ID == id {
			return m
		}
	}
	parts := strings.SplitN(id, "/", 2)
	if len(parts) == 2 {
		return modelOption{ID: id, Label: parts[1], Provider: parts[0], Color: "#94A3B8", ContextWindow: 256_000}
	}
	return modelOption{ID: id, Label: id, Provider: "Model", Color: "#94A3B8", ContextWindow: 256_000}
}

type subagentTask struct {
	Role     string `json:"role" schema:"short label for this subagent (default 'general', or a custom agent name from agent/agents/)"`
	Model    string `json:"model" schema:"provider/model routed by Stream Agents, e.g. anthropic/claude-opus-5-6, openai/gpt-6.3-astra, gemini/gemini-4-neon, deepseek/DeepSeek-V4.1-Flash-1214, or gemma/gemma-4-26B-A4B-it"`
	Prompt   string `json:"prompt" schema:"concise task instructions for this subagent"`
	ReadOnly bool   `json:"read_only" schema:"true for read-only research/review, false for a subagent that edits files"`
}

type customSubagent struct {
	Name         string
	Description  string
	DefaultModel string
	ReadOnly     *bool
	Instructions string
}

type subagentResult struct {
	Role       string `json:"role"`
	Model      string `json:"model"`
	Status     string `json:"status"`
	DurationMs int64  `json:"duration_ms"`
	Summary    string `json:"summary"`
	Diff       string `json:"diff,omitempty"`
	TestStatus string `json:"test_status,omitempty"`
}

type skillInfo struct {
	Name        string
	Description string
	Source      string
}

type connectorInfo struct {
	ID     string
	Name   string
	Kind   string
	Auth   string
	Custom bool
}

type modelUsageRow struct {
	ID                string
	Label             string
	Requests          int64
	InputTokens       int64
	CachedInputTokens int64
	OutputTokens      int64
	CostMicros        int64
	IsHelper          bool
}

type contextSnapshot struct {
	SessionID        string
	ActiveModel      string
	RouterModel      string
	ContextWindow    int64
	ContextTruncated bool
	SkillsCount      int
	ToolsCount       int
	ConnectorsCount  int
	Requests         int64
	CurrentPrompt    int64
	CurrentInst      int64
	CurrentToolDefs  int64
	CurrentMessages  int64
	CurrentToolUse   int64
	TotalInput       int64
	TotalCachedInput int64
	TotalOutput      int64
	TotalCostMicros  int64
	Models           []modelUsageRow
	Err              string
}

type agentMode string

const (
	modeAgent     agentMode = "agent"
	modeAsk       agentMode = "ask"
	modePlan      agentMode = "plan"
	modeMultitask agentMode = "multitask"
)

type modeOption struct {
	ID    agentMode
	Icon  string
	Label string
	Short string
	Desc  string
	Color string
}

var availableModes = []modeOption{
	{ID: modeAgent, Icon: "●", Label: "Agent", Short: "● Agent", Desc: "Single-agent direct coding (read, search, edit, run)", Color: "#38BDF8"},
	{ID: modeAsk, Icon: "○", Label: "Ask (read-only)", Short: "○ Ask", Desc: "Read-only codebase Q&A (no file edits or commands)", Color: "#22D3EE"},
	{ID: modePlan, Icon: "◈", Label: "Plan (read-only)", Short: "◈ Plan", Desc: "Read-only exploration & step-by-step plan before edits", Color: "#FBBF24"},
	{ID: modeMultitask, Icon: "✦", Label: "Multitask", Short: "✦ Multitask", Desc: "Parallel cross-provider Orchestrator subagents", Color: "#C084FC"},
}

func modeByID(id agentMode) modeOption {
	for _, opt := range availableModes {
		if opt.ID == id {
			return opt
		}
	}
	return availableModes[0]
}

func nextAgentMode(cur agentMode) agentMode {
	for i, opt := range availableModes {
		if opt.ID == cur {
			return availableModes[(i+1)%len(availableModes)].ID
		}
	}
	return modeAgent
}

type approvalPolicy string

const (
	approvalManual approvalPolicy = "manual"
	approvalAuto   approvalPolicy = "auto"
)

type approvalDecision int

const (
	approveOnce approvalDecision = iota
	approveAuto
	approveDeny
)

type approvalRequest struct {
	Action  string
	Detail  string
	Preview []string
	Resp    chan approvalDecision
}

type uiEventKind int

const (
	uiReady uiEventKind = iota
	uiOrchestratorTool
	uiSubagentBatch
	uiSubagentStep
	uiSubagentDone
	uiAnswerDelta
	uiAnswerDone
	uiSwapped
	uiApprovalReq
	uiApprovalChanged
	uiSessionReset
	uiTurnCancelled
	uiError
)

type uiEvent struct {
	Kind         uiEventKind
	SessionID    string
	Model        string
	FromModel    string
	BatchID      int
	SubIdx       int
	Role         string
	Tasks        []subagentTask
	Step         string
	StatusOK     bool
	Text         string
	Diff         string
	TestStatus   string
	Duration     time.Duration
	Skills       []skillInfo
	Connectors   []connectorInfo
	Approval     *approvalRequest
	ApprovalMode approvalPolicy
	Err          string
}

type runtimeEngine struct {
	backend  stream.Backend
	agentDir string
	ws       *workspace
	emit     func(uiEvent)

	mu           sync.Mutex
	model        string
	mode         agentMode
	approval     approvalPolicy
	session      *agents.Session
	sessionID    string
	apiClient    *acceleration.ClientWithResponses
	skills       []skillInfo
	connectors   []connectorInfo
	customAgents map[string]customSubagent
	batchSeq     int

	turnMu       sync.Mutex
	turnCtx      context.Context
	turnCancel   context.CancelFunc
	turnGen      uint64
	cancelledGen uint64
}

func newRuntimeEngine(backend stream.Backend, agentDir string, ws *workspace, startModel string, startMode agentMode, startApproval approvalPolicy, emit func(uiEvent)) *runtimeEngine {
	if startMode == "" {
		startMode = modeAgent
	}
	if startApproval == "" {
		startApproval = approvalManual
	}
	return &runtimeEngine{
		backend:  backend,
		agentDir: agentDir,
		ws:       ws,
		model:    startModel,
		mode:     startMode,
		approval: startApproval,
		emit:     emit,
	}
}

func (e *runtimeEngine) Start(ctx context.Context) error {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Sync both stored configs (orchestrator + worker) and skills once on the Stream Agents router.
	var syncedSkills []skillInfo
	var apiClient *acceleration.ClientWithResponses
	for _, sub := range []struct {
		dir  string
		name string
	}{
		{filepath.Join(e.agentDir, "orchestrator"), "stream-code-orchestrator"},
		{filepath.Join(e.agentDir, "worker"), "stream-code-worker"},
	} {
		ag, err := agents.New(agents.Options{
			Dir: sub.dir,
			LLM: stream.Accelerated(stream.Config{
				Agent:   sub.name,
				Backend: e.backend,
				Logger:  logger,
			}),
			Logger: logger,
		})
		if err != nil {
			return fmt.Errorf("load %s: %w", sub.name, err)
		}
		if _, err := ag.Sync(ctx); err != nil {
			return fmt.Errorf("sync %s: %w", sub.name, err)
		}
		if sub.name == "stream-code-orchestrator" {
			if folder := ag.Folder(); folder != nil {
				for _, sk := range folder.Skills {
					syncedSkills = append(syncedSkills, skillInfo{
						Name:        sk.Name,
						Description: sk.Description,
						Source:      "skills/" + sk.Name + ".md",
					})
				}
			}
			if cli, err := ag.Client(); err == nil {
				apiClient = cli
			}
		}
	}

	conns := fetchConnectors(ctx, apiClient, "")
	customAgents := loadCustomSubagents(filepath.Join(e.agentDir, "agents"))
	if home, err := os.UserHomeDir(); err == nil {
		for k, v := range loadCustomSubagents(filepath.Join(home, ".stream-code", "agents")) {
			customAgents[k] = v
		}
	}
	if e.ws != nil && e.ws.sourceRoot != "" {
		for k, v := range loadCustomSubagents(filepath.Join(e.ws.sourceRoot, ".stream-code", "agents")) {
			customAgents[k] = v
		}
	}

	sess, err := e.openOrchestratorSession(ctx, e.model)
	if err != nil {
		return err
	}

	e.mu.Lock()
	e.session = sess
	e.sessionID = sess.ID()
	e.apiClient = apiClient
	e.skills = syncedSkills
	e.connectors = conns
	e.customAgents = customAgents
	e.mu.Unlock()

	go e.pumpOrchestratorEvents(sess)

	e.emit(uiEvent{
		Kind:       uiReady,
		SessionID:  sess.ID(),
		Model:      e.model,
		Skills:     syncedSkills,
		Connectors: conns,
	})
	return nil
}

func (e *runtimeEngine) openOrchestratorSession(ctx context.Context, model string) (*agents.Session, error) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	orchID := fmt.Sprintf("sc-orch-%d", time.Now().UnixNano())
	pipeline := stream.Accelerated(stream.Config{
		Agent:         "stream-code-orchestrator",
		LLM:           model,
		MaxToolRounds: 10,
		ToolTimeout:   130 * time.Second,
		Backend:       e.backend,
		Logger:        logger,
	})
	orch, err := agents.New(agents.Options{
		Name:   "stream-code-orchestrator",
		UserID: orchID,
		LLM:    pipeline,
		Logger: logger,
	})
	if err != nil {
		return nil, err
	}

	e.registerOrchestratorTools(orch.Tools())

	modelCopy := model
	sess, err := orch.Chat(ctx, agents.SessionOptions{
		AgentID: orchID,
		Title:   "Stream Code",
		ModelOverwrites: &acceleration.ModelOverwrites{
			Llm: &modelCopy,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open orchestrator session: %w", err)
	}
	return sess, nil
}

// ResetSession starts a fresh server-side session on the active model (/clear).
func (e *runtimeEngine) ResetSession(ctx context.Context) (string, error) {
	e.CancelTurn()

	e.mu.Lock()
	oldSess := e.session
	curModel := e.model
	e.mu.Unlock()

	newSess, err := e.openOrchestratorSession(ctx, curModel)
	if err != nil {
		return "", err
	}

	e.mu.Lock()
	e.session = newSess
	e.sessionID = newSess.ID()
	e.mu.Unlock()

	if oldSess != nil {
		go func(s *agents.Session) {
			closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.Close(closeCtx)
		}(oldSess)
	}

	go e.pumpOrchestratorEvents(newSess)

	e.emit(uiEvent{
		Kind:      uiSessionReset,
		SessionID: newSess.ID(),
		Model:     curModel,
	})
	return newSess.ID(), nil
}

func (e *runtimeEngine) isCurrentSession(sess *agents.Session) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.session == sess
}

func (e *runtimeEngine) beginTurn() uint64 {
	e.turnMu.Lock()
	defer e.turnMu.Unlock()
	if e.turnCancel != nil {
		e.turnCancel()
	}
	e.turnCtx, e.turnCancel = context.WithCancel(context.Background())
	e.turnGen++
	return e.turnGen
}

func (e *runtimeEngine) isTurnCancelled() bool {
	e.turnMu.Lock()
	defer e.turnMu.Unlock()
	return e.turnGen > 0 && e.cancelledGen == e.turnGen
}

func (e *runtimeEngine) turnContext(parent context.Context) (context.Context, context.CancelFunc) {
	e.turnMu.Lock()
	tctx := e.turnCtx
	e.turnMu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	if tctx == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(tctx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// CancelTurn aborts any active subagents, tools, or in-flight model generation (Esc).
func (e *runtimeEngine) CancelTurn() {
	e.turnMu.Lock()
	if e.turnCancel != nil {
		e.turnCancel()
	}
	e.cancelledGen = e.turnGen
	e.turnMu.Unlock()

	e.mu.Lock()
	sess := e.session
	e.mu.Unlock()
	if sess != nil {
		_ = sess.Interrupt()
	}
	e.emit(uiEvent{Kind: uiTurnCancelled})
}

func (e *runtimeEngine) ListConnectors(ctx context.Context, query string) []connectorInfo {
	e.mu.Lock()
	cli := e.apiClient
	cached := e.connectors
	e.mu.Unlock()
	if cli == nil {
		return cached
	}
	fresh := fetchConnectors(ctx, cli, query)
	if len(fresh) == 0 && query == "" {
		return cached
	}
	return fresh
}

func (e *runtimeEngine) Skills() []skillInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]skillInfo(nil), e.skills...)
}

func (e *runtimeEngine) CustomAgents() []customSubagent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]customSubagent, 0, len(e.customAgents))
	for _, ca := range e.customAgents {
		out = append(out, ca)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (e *runtimeEngine) Files() []string {
	if e == nil || e.ws == nil {
		return nil
	}
	files, _ := e.ws.listFiles()
	return files
}

// FetchContext reads live server-side session state and token breakdown
// (GET /v1/agents/sessions/{id} and GET /v1/agents/sessions/{id}/tokens).
func (e *runtimeEngine) FetchContext(ctx context.Context) contextSnapshot {
	e.mu.Lock()
	cli := e.apiClient
	sid := e.sessionID
	activeModel := e.model
	skillsCount := len(e.skills)
	connsCount := len(e.connectors)
	e.mu.Unlock()

	meta := modelByID(activeModel)
	snap := contextSnapshot{
		SessionID:       sid,
		ActiveModel:     activeModel,
		RouterModel:     activeModel,
		ContextWindow:   meta.ContextWindow,
		SkillsCount:     skillsCount,
		ToolsCount:      8,
		ConnectorsCount: connsCount,
	}
	if cli == nil || sid == "" {
		snap.Err = "session not ready"
		return snap
	}

	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	if gs, err := cli.GetSessionWithResponse(reqCtx, sid); err == nil && gs.JSON200 != nil {
		if gs.JSON200.Llm != nil && *gs.JSON200.Llm != "" {
			snap.RouterModel = *gs.JSON200.Llm
			if m := modelByID(snap.RouterModel); m.ContextWindow > 0 {
				snap.ContextWindow = m.ContextWindow
			}
		}
		if gs.JSON200.ContextTruncated != nil {
			snap.ContextTruncated = *gs.JSON200.ContextTruncated
		}
	}

	tokResp, err := cli.GetSessionTokensWithResponse(reqCtx, sid)
	if err != nil {
		snap.Err = err.Error()
		return snap
	}
	if tokResp.JSON200 == nil {
		snap.Err = fmt.Sprintf("HTTP %d from /tokens", tokResp.StatusCode())
		return snap
	}

	tok := tokResp.JSON200
	snap.Requests = tok.Requests
	snap.TotalInput = tok.InputTokens
	snap.TotalCachedInput = tok.CachedInputTokens
	snap.TotalOutput = tok.OutputTokens
	snap.TotalCostMicros = tok.CostMicros

	var chosen *acceleration.ModelTokens
	for i := range tok.Models {
		m := &tok.Models[i]
		fullID := m.Provider + "/" + m.Model
		isHelper := (m.Label != nil && *m.Label != "") || (m.InputParts.ToolDefinitions == 0 && fullID != snap.RouterModel && fullID != snap.ActiveModel)
		label := fullID
		if m.Label != nil && *m.Label != "" {
			label = *m.Label + " (" + fullID + ")"
		}
		snap.Models = append(snap.Models, modelUsageRow{
			ID:                fullID,
			Label:             label,
			Requests:          m.Requests,
			InputTokens:       m.InputTokens,
			CachedInputTokens: m.CachedInputTokens,
			OutputTokens:      m.OutputTokens,
			CostMicros:        m.CostMicros,
			IsHelper:          isHelper,
		})
		if fullID == snap.RouterModel || fullID == snap.ActiveModel {
			chosen = m
		} else if chosen == nil && !isHelper && m.Requests > 0 {
			chosen = m
		}
	}

	if chosen != nil && chosen.Requests > 0 {
		snap.CurrentPrompt = chosen.InputTokens / chosen.Requests
		snap.CurrentInst = chosen.InputParts.Instructions / chosen.Requests
		snap.CurrentToolDefs = chosen.InputParts.ToolDefinitions / chosen.Requests
		snap.CurrentMessages = chosen.InputParts.Messages / chosen.Requests
		snap.CurrentToolUse = chosen.InputParts.ToolUse / chosen.Requests
	} else if tok.Requests > 0 {
		snap.CurrentPrompt = tok.InputTokens / tok.Requests
		snap.CurrentInst = tok.InputParts.Instructions / tok.Requests
		snap.CurrentToolDefs = tok.InputParts.ToolDefinitions / tok.Requests
		snap.CurrentMessages = tok.InputParts.Messages / tok.Requests
		snap.CurrentToolUse = tok.InputParts.ToolUse / tok.Requests
	}

	return snap
}

func fetchConnectors(ctx context.Context, cli *acceleration.ClientWithResponses, query string) []connectorInfo {
	if cli == nil {
		return nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	limit := int64(25)
	params := &acceleration.ListConnectorsParams{Limit: &limit}
	if strings.TrimSpace(query) != "" {
		q := strings.TrimSpace(query)
		params.Q = &q
	}
	resp, err := cli.ListConnectorsWithResponse(reqCtx, params)
	if err != nil || resp.JSON200 == nil || resp.JSON200.Items == nil {
		return nil
	}
	var out []connectorInfo
	for _, c := range *resp.JSON200.Items {
		kind := "http"
		if c.ToolSources != nil {
			for _, src := range *c.ToolSources {
				if strings.EqualFold(string(src.Kind), "mcp") {
					kind = "mcp"
					break
				}
				if string(src.Kind) != "" {
					kind = string(src.Kind)
				}
			}
		}
		auth := "api_key"
		if c.Schemes != nil && len(*c.Schemes) > 0 {
			auth = (*c.Schemes)[0]
		}
		custom := c.Custom != nil && *c.Custom
		out = append(out, connectorInfo{
			ID:     c.Id,
			Name:   c.Name,
			Kind:   kind,
			Auth:   auth,
			Custom: custom,
		})
	}
	return out
}

func (e *runtimeEngine) Close() {
	e.turnMu.Lock()
	if e.turnCancel != nil {
		e.turnCancel()
	}
	e.turnMu.Unlock()

	e.mu.Lock()
	sess := e.session
	e.mu.Unlock()
	if sess != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sess.Close(ctx)
	}
}

func (e *runtimeEngine) Mode() agentMode {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.mode
}

func (e *runtimeEngine) SetMode(m agentMode) agentMode {
	e.mu.Lock()
	e.mode = m
	e.mu.Unlock()
	return m
}

func (e *runtimeEngine) Approval() approvalPolicy {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.approval
}

func (e *runtimeEngine) SetApproval(p approvalPolicy) approvalPolicy {
	e.mu.Lock()
	e.approval = p
	e.mu.Unlock()
	return p
}

func (e *runtimeEngine) requestApproval(ctx context.Context, action, detail string, preview []string) error {
	if e.Approval() == approvalAuto {
		return nil
	}
	req := &approvalRequest{
		Action:  action,
		Detail:  detail,
		Preview: preview,
		Resp:    make(chan approvalDecision, 1),
	}
	e.emit(uiEvent{Kind: uiApprovalReq, Approval: req})
	select {
	case dec := <-req.Resp:
		switch dec {
		case approveOnce:
			return nil
		case approveAuto:
			e.SetApproval(approvalAuto)
			e.emit(uiEvent{Kind: uiApprovalChanged, ApprovalMode: approvalAuto})
			return nil
		default:
			return fmt.Errorf("user denied %s", action)
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *runtimeEngine) SendPrompt(ctx context.Context, text string) error {
	e.mu.Lock()
	sess := e.session
	curMode := e.mode
	curModel := e.model
	e.mu.Unlock()
	if sess == nil {
		return errors.New("session not ready")
	}
	e.beginTurn()
	modeTag := "AGENT"
	switch curMode {
	case modeAsk:
		modeTag = "ASK_READ_ONLY"
	case modePlan:
		modeTag = "PLAN_READ_ONLY"
	case modeMultitask:
		modeTag = "MULTITASK_ORCHESTRATOR"
	}
	meta := modelByID(curModel)
	extra := ""
	e.mu.Lock()
	if len(e.customAgents) > 0 {
		var names []string
		for _, ca := range e.customAgents {
			if ca.Description != "" {
				names = append(names, ca.Name+" ("+ca.Description+")")
			} else {
				names = append(names, ca.Name)
			}
		}
		sort.Strings(names)
		extra = " | CUSTOM_AGENTS: " + strings.Join(names, ", ")
	}
	e.mu.Unlock()
	header := fmt.Sprintf("[MODE: %s | ACTIVE_MODEL: %s (%s)%s]\n", modeTag, curModel, meta.Label, extra)
	_, err := sess.Responses.Create(ctx, header+text)
	return err
}

// SwapModel hot-swaps the live Orchestrator session to another provider/model
// using one Stream Agents SDK call (PATCH /v1/agents/sessions/{id}).
func (e *runtimeEngine) SwapModel(ctx context.Context, newModel string) (time.Duration, error) {
	e.mu.Lock()
	sess := e.session
	prev := e.model
	sid := e.sessionID
	e.mu.Unlock()
	if sess == nil {
		return 0, errors.New("orchestrator session not ready")
	}
	start := time.Now()
	modelCopy := newModel
	updated, err := sess.Update(ctx, client.SessionUpdate{Llm: &modelCopy})
	if err != nil {
		return 0, err
	}
	dur := time.Since(start)
	resolved := newModel
	if updated != nil && updated.Llm != nil && *updated.Llm != "" {
		resolved = *updated.Llm
	}

	e.mu.Lock()
	e.model = resolved
	e.mu.Unlock()

	e.emit(uiEvent{
		Kind:      uiSwapped,
		SessionID: sid,
		FromModel: prev,
		Model:     resolved,
		Duration:  dur,
	})
	return dur, nil
}

func (e *runtimeEngine) pumpOrchestratorEvents(sess *agents.Session) {
	var turnStart time.Time
	for ev := range sess.Events() {
		if !e.isCurrentSession(sess) {
			return
		}
		if e.isTurnCancelled() {
			if ev.Kind == "responded" || ev.Kind == "error" {
				turnStart = time.Time{}
			}
			continue
		}
		switch ev.Kind {
		case "responding":
			if turnStart.IsZero() {
				turnStart = time.Now()
			}
		case "response_delta":
			if turnStart.IsZero() {
				turnStart = time.Now()
			}
			e.emit(uiEvent{Kind: uiAnswerDelta, Text: ev.Text})
		case "responded":
			if ev.PendingWork {
				continue
			}
			dur := time.Since(turnStart)
			turnStart = time.Time{}
			e.mu.Lock()
			curModel := e.model
			e.mu.Unlock()
			e.emit(uiEvent{
				Kind:     uiAnswerDone,
				Model:    curModel,
				Text:     ev.Text,
				Duration: dur,
			})
		case "error":
			turnStart = time.Time{}
			msg := ev.Error
			if msg == "" {
				msg = ev.ErrorCode
			}
			e.emit(uiEvent{Kind: uiError, Err: msg})
		}
	}
}

func (e *runtimeEngine) registerOrchestratorTools(reg *tools.Registry) {
	_ = tools.Register(reg, "spawn_subagents",
		"Run general-purpose or custom subagents in parallel on any routed models through Stream Agents (requires Multitask mode)",
		func(ctx context.Context, in struct {
			Tasks []subagentTask `json:"tasks" schema:"list of parallel subagents to spawn (each with role, model, prompt, read_only)"`
		}) (any, error) {
			tctx, cancel := e.turnContext(ctx)
			defer cancel()

			if e.Mode() != modeMultitask {
				return nil, fmt.Errorf("multitask mode is off (active mode: %s); work directly according to the active mode", e.Mode())
			}
			if len(in.Tasks) == 0 {
				return nil, errors.New("tasks cannot be empty")
			}

			e.mu.Lock()
			activeModel := e.model
			customMap := e.customAgents
			e.mu.Unlock()
			for i := range in.Tasks {
				if strings.TrimSpace(in.Tasks[i].Role) == "" {
					in.Tasks[i].Role = "general"
				}
				if ca, ok := customMap[strings.ToLower(strings.TrimSpace(in.Tasks[i].Role))]; ok {
					if strings.TrimSpace(in.Tasks[i].Model) == "" && ca.DefaultModel != "" {
						in.Tasks[i].Model = ca.DefaultModel
					}
					if ca.ReadOnly != nil {
						in.Tasks[i].ReadOnly = *ca.ReadOnly
					}
				}
				if strings.TrimSpace(in.Tasks[i].Model) == "" {
					in.Tasks[i].Model = activeModel
				}
			}

			hasWriter := false
			var preview []string
			for _, t := range in.Tasks {
				access := "read-only"
				if !t.ReadOnly {
					hasWriter = true
					access = "write"
				}
				preview = append(preview, fmt.Sprintf("• [%s] %s (%s)", t.Role, modelByID(t.Model).Label, access))
			}
			if hasWriter {
				if err := e.requestApproval(tctx,
					fmt.Sprintf("Multitask (%d subagents)", len(in.Tasks)),
					"Spawns write-enabled subagent(s) in parallel",
					preview,
				); err != nil {
					return nil, err
				}
			}

			e.mu.Lock()
			e.batchSeq++
			batchID := e.batchSeq
			e.mu.Unlock()

			e.emit(uiEvent{
				Kind:    uiSubagentBatch,
				BatchID: batchID,
				Tasks:   in.Tasks,
			})

			results := make([]subagentResult, len(in.Tasks))
			var wg sync.WaitGroup
			for i, task := range in.Tasks {
				wg.Add(1)
				go func(idx int, t subagentTask) {
					defer wg.Done()
					results[idx] = e.runWorkerSubagent(tctx, batchID, idx, t)
				}(i, task)
			}
			wg.Wait()
			return map[string]any{"results": results}, nil
		})

	_ = tools.Register(reg, "list_files",
		"List files in the current workspace",
		func(_ context.Context, _ struct{}) (any, error) {
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: "ListFiles()"})
			files, err := e.ws.listFiles()
			if err != nil {
				return nil, err
			}
			return map[string]any{"files": files}, nil
		})

	_ = tools.Register(reg, "search_files",
		"Search text or regex across files in the workspace (like grep)",
		func(_ context.Context, in struct {
			Query string `json:"query" schema:"text or regular expression to search for"`
			Glob  string `json:"glob,omitempty" schema:"optional file glob filter, e.g. *.go or *.ts"`
		}) (any, error) {
			label := fmt.Sprintf("Search(%q)", in.Query)
			if in.Glob != "" {
				label = fmt.Sprintf("Search(%q, %s)", in.Query, in.Glob)
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: label})
			matches, truncated, err := e.ws.searchFiles(in.Query, in.Glob, 40)
			if err != nil {
				return nil, err
			}
			return map[string]any{"matches": matches, "count": len(matches), "truncated": truncated}, nil
		})

	_ = tools.Register(reg, "read_file",
		"Read a file from the current workspace",
		func(_ context.Context, in struct {
			Path string `json:"path" schema:"relative path to file, e.g. singlecache.go"`
		}) (any, error) {
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Read(%s)", in.Path)})
			content, err := e.ws.readFile(in.Path)
			if err != nil {
				return nil, err
			}
			return map[string]any{"path": in.Path, "content": content}, nil
		})

	_ = tools.Register(reg, "edit_file",
		"Replace a unique exact snippet inside an existing workspace file (preferred for targeted edits)",
		func(ctx context.Context, in struct {
			Path    string `json:"path" schema:"relative path to the file"`
			OldText string `json:"old_text" schema:"exact existing text to replace (must match uniquely)"`
			NewText string `json:"new_text" schema:"replacement text"`
		}) (any, error) {
			tctx, cancel := e.turnContext(ctx)
			defer cancel()

			if m := e.Mode(); m == modeAsk || m == modePlan {
				return nil, fmt.Errorf("%s mode is read-only; switch to Agent or Multitask mode to edit files", m)
			}
			preview, err := e.ws.previewEdit(in.Path, in.OldText, in.NewText)
			if err != nil {
				return nil, err
			}
			if err := e.requestApproval(tctx, fmt.Sprintf("Edit(%s)", in.Path), "Apply targeted edit to file", preview); err != nil {
				return nil, err
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Edit(%s)", in.Path)})
			diffStr, err := e.ws.editFile(in.Path, in.OldText, in.NewText)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "path": in.Path, "diff": diffStr}, nil
		})

	_ = tools.Register(reg, "write_file",
		"Create a new file or replace the full contents of a workspace file",
		func(ctx context.Context, in struct {
			Path    string `json:"path" schema:"relative path inside workspace"`
			Content string `json:"content" schema:"complete file content"`
		}) (any, error) {
			tctx, cancel := e.turnContext(ctx)
			defer cancel()

			if m := e.Mode(); m == modeAsk || m == modePlan {
				return nil, fmt.Errorf("%s mode is read-only; switch to Agent or Multitask mode to edit files", m)
			}
			preview, err := e.ws.previewWrite(in.Path, in.Content)
			if err != nil {
				return nil, err
			}
			if err := e.requestApproval(tctx, fmt.Sprintf("Write(%s)", in.Path), "Write complete file contents", preview); err != nil {
				return nil, err
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Write(%s)", in.Path)})
			if err := e.ws.writeFile(in.Path, in.Content); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "path": in.Path}, nil
		})

	_ = tools.Register(reg, "run_command",
		"Run a shell command in the workspace root (builds, tests, linters, git status, etc.)",
		func(ctx context.Context, in struct {
			Command string `json:"command" schema:"shell command to run inside the workspace directory"`
		}) (any, error) {
			tctx, cancel := e.turnContext(ctx)
			defer cancel()

			if m := e.Mode(); m == modeAsk || m == modePlan {
				return nil, fmt.Errorf("%s mode is read-only; switch to Agent mode to run commands", m)
			}
			cmdText := strings.TrimSpace(in.Command)
			if cmdText == "" {
				return nil, errors.New("command cannot be empty")
			}
			if err := e.requestApproval(tctx, "Bash", "Run shell command in workspace", []string{"$ " + cmdText}); err != nil {
				return nil, err
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Bash(%s)", truncateOneLine(cmdText, 64))})
			res := e.ws.runCommand(tctx, cmdText)
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Bash -> %s (%.1fs)", res.Summary, res.Duration.Seconds())})
			return res, nil
		})

	_ = tools.Register(reg, "run_go_test",
		"Run go test -race -count=1 ./... in the workspace",
		func(ctx context.Context, _ struct{}) (any, error) {
			tctx, cancel := e.turnContext(ctx)
			defer cancel()

			if m := e.Mode(); m == modeAsk || m == modePlan {
				return nil, fmt.Errorf("%s mode is read-only; switch to Agent mode to run commands", m)
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: "Bash(go test -race ./...)"})
			res := e.ws.runGoTest(tctx)
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Bash(go test -race) -> %s (%.1fs)", res.Summary, res.Duration.Seconds())})
			return res, nil
		})
}

func (e *runtimeEngine) runWorkerSubagent(ctx context.Context, batchID, idx int, task subagentTask) subagentResult {
	start := time.Now()
	workerCtx, cancel := context.WithTimeout(ctx, 115*time.Second)
	defer cancel()

	emitStep := func(step string) {
		e.emit(uiEvent{
			Kind:    uiSubagentStep,
			BatchID: batchID,
			SubIdx:  idx,
			Role:    task.Role,
			Model:   task.Model,
			Step:    step,
		})
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	workerID := fmt.Sprintf("sc-sub-%d-%d-%d", time.Now().UnixNano(), batchID, idx)
	pipeline := stream.Accelerated(stream.Config{
		Agent:         "stream-code-worker",
		LLM:           task.Model,
		MaxToolRounds: 10,
		ToolTimeout:   30 * time.Second,
		Backend:       e.backend,
		Logger:        logger,
	})
	worker, err := agents.New(agents.Options{
		Name:   "stream-code-worker",
		UserID: workerID,
		LLM:    pipeline,
		Logger: logger,
	})
	if err != nil {
		return e.finishWorker(batchID, idx, task, start, false, "", "", fmt.Sprintf("init error: %v", err))
	}

	e.registerWorkerTools(worker.Tools(), task.ReadOnly, emitStep)

	modelCopy := task.Model
	sess, err := worker.Chat(workerCtx, agents.SessionOptions{
		AgentID:   workerID,
		Incognito: true,
		ModelOverwrites: &acceleration.ModelOverwrites{
			Llm: &modelCopy,
		},
	})
	if err != nil {
		return e.finishWorker(batchID, idx, task, start, false, "", "", fmt.Sprintf("session error: %v", err))
	}
	defer sess.Close(context.WithoutCancel(ctx))

	modeLine := "You may edit files (prefer edit_file for targeted changes, write_file for new/full files) and verify with run_go_test or run_command."
	if task.ReadOnly {
		modeLine = "READ-ONLY mode: inspect files only (do not edit or run commands), and reply in 1-2 short sentences."
	}
	customInstr := ""
	e.mu.Lock()
	if ca, ok := e.customAgents[strings.ToLower(strings.TrimSpace(task.Role))]; ok && ca.Instructions != "" {
		customInstr = "\nCustom agent instructions:\n" + ca.Instructions + "\n"
	}
	e.mu.Unlock()
	prompt := fmt.Sprintf("Role: %s.\n%s%s\nTask: %s", task.Role, modeLine, customInstr, task.Prompt)

	emitStep("thinking...")
	if _, err := sess.Responses.Create(workerCtx, prompt); err != nil {
		return e.finishWorker(batchID, idx, task, start, false, "", "", fmt.Sprintf("prompt error: %v", err))
	}

	var answer strings.Builder
	for {
		select {
		case <-workerCtx.Done():
			reason := "timed out"
			if errors.Is(ctx.Err(), context.Canceled) {
				reason = "cancelled"
			}
			return e.finishWorker(batchID, idx, task, start, false, "", "", reason)
		case ev, ok := <-sess.Events():
			if !ok {
				goto done
			}
			switch ev.Kind {
			case "response_delta":
				answer.WriteString(ev.Text)
			case "responded":
				if ev.PendingWork {
					continue
				}
				if ev.Text != "" && answer.Len() == 0 {
					answer.WriteString(ev.Text)
				}
				goto done
			case "error":
				return e.finishWorker(batchID, idx, task, start, false, "", "", ev.Error)
			}
		}
	}

done:
	summary := strings.TrimSpace(answer.String())
	if summary == "" {
		summary = "completed"
	}

	if !task.ReadOnly {
		added, removed := e.ws.diffStats()
		diffStr := fmt.Sprintf("+%d/-%d", added, removed)
		if _, err := e.ws.readFile("go.mod"); err == nil {
			emitStep("verifying go test -race...")
			res := e.ws.runGoTest(context.WithoutCancel(ctx))
			return e.finishWorker(batchID, idx, task, start, res.Passed, diffStr, res.Summary, summary)
		}
		return e.finishWorker(batchID, idx, task, start, true, diffStr, "", summary)
	}

	return e.finishWorker(batchID, idx, task, start, true, "", "", summary)
}

func (e *runtimeEngine) finishWorker(batchID, idx int, task subagentTask, start time.Time, ok bool, diff, testStatus, summary string) subagentResult {
	dur := time.Since(start)
	status := "ok"
	if !ok {
		status = "failed"
	}
	e.emit(uiEvent{
		Kind:       uiSubagentDone,
		BatchID:    batchID,
		SubIdx:     idx,
		Role:       task.Role,
		Model:      task.Model,
		StatusOK:   ok,
		Text:       summary,
		Diff:       diff,
		TestStatus: testStatus,
		Duration:   dur,
	})
	return subagentResult{
		Role:       task.Role,
		Model:      task.Model,
		Status:     status,
		DurationMs: dur.Milliseconds(),
		Summary:    summary,
		Diff:       diff,
		TestStatus: testStatus,
	}
}

func (e *runtimeEngine) registerWorkerTools(reg *tools.Registry, readOnly bool, emitStep func(string)) {
	_ = tools.Register(reg, "list_files", "List files in the workspace",
		func(_ context.Context, _ struct{}) (any, error) {
			emitStep("ListFiles()")
			files, err := e.ws.listFiles()
			if err != nil {
				return nil, err
			}
			return map[string]any{"files": files}, nil
		})

	_ = tools.Register(reg, "search_files", "Search text or regex across workspace files",
		func(_ context.Context, in struct {
			Query string `json:"query" schema:"text or regex to search for"`
			Glob  string `json:"glob,omitempty" schema:"optional file glob filter, e.g. *.go"`
		}) (any, error) {
			emitStep(fmt.Sprintf("Search(%q)", in.Query))
			matches, truncated, err := e.ws.searchFiles(in.Query, in.Glob, 40)
			if err != nil {
				return nil, err
			}
			return map[string]any{"matches": matches, "count": len(matches), "truncated": truncated}, nil
		})

	_ = tools.Register(reg, "read_file", "Read a file by relative path",
		func(_ context.Context, in struct {
			Path string `json:"path" schema:"relative path, e.g. singlecache.go"`
		}) (any, error) {
			emitStep(fmt.Sprintf("Read(%s)", in.Path))
			var content string
			var err error
			if readOnly {
				content, err = e.ws.readSnapshot(in.Path)
			} else {
				content, err = e.ws.readFile(in.Path)
			}
			if err != nil {
				return nil, err
			}
			return map[string]any{"path": in.Path, "content": content}, nil
		})

	_ = tools.Register(reg, "edit_file", "Replace a unique exact snippet inside an existing file",
		func(_ context.Context, in struct {
			Path    string `json:"path" schema:"relative path"`
			OldText string `json:"old_text" schema:"exact existing text to replace"`
			NewText string `json:"new_text" schema:"replacement text"`
		}) (any, error) {
			if readOnly {
				return nil, errors.New("subagent is read-only")
			}
			emitStep(fmt.Sprintf("Edit(%s)", in.Path))
			diffStr, err := e.ws.editFile(in.Path, in.OldText, in.NewText)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "path": in.Path, "diff": diffStr}, nil
		})

	_ = tools.Register(reg, "write_file", "Create or rewrite a file in the workspace",
		func(_ context.Context, in struct {
			Path    string `json:"path" schema:"relative path"`
			Content string `json:"content" schema:"complete file content"`
		}) (any, error) {
			if readOnly {
				return nil, errors.New("subagent is read-only")
			}
			emitStep(fmt.Sprintf("Write(%s)", in.Path))
			if err := e.ws.writeFile(in.Path, in.Content); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "path": in.Path}, nil
		})

	_ = tools.Register(reg, "run_command", "Run a shell command in the workspace root",
		func(ctx context.Context, in struct {
			Command string `json:"command" schema:"shell command to run"`
		}) (any, error) {
			if readOnly {
				return nil, errors.New("read-only subagent cannot run commands")
			}
			cmdText := strings.TrimSpace(in.Command)
			emitStep(fmt.Sprintf("Bash(%s)", truncateOneLine(cmdText, 48)))
			res := e.ws.runCommand(ctx, cmdText)
			emitStep(fmt.Sprintf("Bash -> %s", res.Summary))
			return res, nil
		})

	_ = tools.Register(reg, "run_go_test", "Run go test -race -count=1 ./... in the workspace",
		func(ctx context.Context, _ struct{}) (any, error) {
			if readOnly {
				return nil, errors.New("read-only reviewers should inspect code without running tests")
			}
			emitStep("Bash(go test -race ./...)")
			res := e.ws.runGoTest(ctx)
			emitStep(fmt.Sprintf("Bash(go test -race) -> %s", res.Summary))
			return res, nil
		})
}

func truncateOneLine(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen-1]) + "…"
}

// loadCustomSubagents loads optional user-defined subagents from agent/agents/*.md.
// Each file may include simple YAML frontmatter (name, description, model, read_only)
// followed by markdown instructions. When absent, the built-in general-purpose worker is used.
func loadCustomSubagents(dir string) map[string]customSubagent {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[string]customSubagent{}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
		ca := parseCustomSubagent(name, string(raw))
		if ca.Name != "" {
			out[strings.ToLower(ca.Name)] = ca
		}
	}
	return out
}

func parseCustomSubagent(fallbackName, raw string) customSubagent {
	ca := customSubagent{Name: fallbackName}
	text := strings.TrimSpace(raw)
	if !strings.HasPrefix(text, "---") {
		ca.Instructions = text
		return ca
	}
	rest := strings.TrimPrefix(text, "---")
	rest = strings.TrimLeft(rest, "\r\n")
	head, body, ok := strings.Cut(rest, "\n---")
	if !ok {
		ca.Instructions = text
		return ca
	}
	for _, line := range strings.Split(head, "\n") {
		k, v, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "name":
			if v != "" {
				ca.Name = v
			}
		case "description":
			ca.Description = v
		case "model":
			ca.DefaultModel = v
		case "read_only":
			b := strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
			ca.ReadOnly = &b
		}
	}
	ca.Instructions = strings.TrimSpace(strings.TrimLeft(body, "\r\n"))
	return ca
}
