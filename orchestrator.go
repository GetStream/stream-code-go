package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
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
	ID       string
	Label    string
	Provider string
	Color    string
}

var availableModels = []modelOption{
	{ID: "anthropic/claude-opus-5-6", Label: "Claude Opus 5.6", Provider: "Anthropic", Color: "#E07A5F"},
	{ID: "openai/gpt-6.3-astra", Label: "GPT-6.3 Astra", Provider: "OpenAI", Color: "#10B981"},
	{ID: "gemini/gemini-4-neon", Label: "Gemini 4 Neon", Provider: "Google", Color: "#60A5FA"},
	{ID: "xai/grok-4.7", Label: "Grok 4.7", Provider: "xAI", Color: "#C084FC"},
	{ID: "deepseek/DeepSeek-V4.1-Flash-1214", Label: "DeepSeek V4.1", Provider: "Open Weights", Color: "#38BDF8"},
	{ID: "baseten/moonshotai/Kimi-K3.1-Pro", Label: "Kimi K3.1 Pro", Provider: "Open Weights", Color: "#F59E0B"},
	{ID: "gemma/gemma-4-26B-A4B-it", Label: "Gemma 4 26B", Provider: "Open · Free GPU", Color: "#34D399"},
}

func modelByID(id string) modelOption {
	for _, m := range availableModels {
		if m.ID == id {
			return m
		}
	}
	parts := strings.SplitN(id, "/", 2)
	if len(parts) == 2 {
		return modelOption{ID: id, Label: parts[1], Provider: parts[0], Color: "#94A3B8"}
	}
	return modelOption{ID: id, Label: id, Provider: "Model", Color: "#94A3B8"}
}

type subagentTask struct {
	Role     string `json:"role" schema:"short role name, e.g. coder, reviewer, or auditor"`
	Model    string `json:"model" schema:"provider/model routed by Stream Agents, e.g. anthropic/claude-opus-5-6, openai/gpt-6.2-sol, gemini/gemini-4-neon, or xai/grok-4.7"`
	Prompt   string `json:"prompt" schema:"concise task instructions for this subagent"`
	ReadOnly bool   `json:"read_only" schema:"true for read-only reviewers/auditors, false for the coder that edits files"`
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
	ID       string
	Name     string
	Kind     string
	Auth     string
	Custom   bool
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
	Label string
	Short string
	Desc  string
	Color string
	Bg    string
}

var availableModes = []modeOption{
	{ID: modeAgent, Label: "Agent", Short: "● Agent", Desc: "Single-agent direct coding (read, edit, test)", Color: "#E2E8F0", Bg: "#1E293B"},
	{ID: modeAsk, Label: "Ask", Short: "○ Ask (read-only)", Desc: "Read-only codebase Q&A (no file edits or commands)", Color: "#E0F2FE", Bg: "#0E7490"},
	{ID: modePlan, Label: "Plan", Short: "◈ Plan (read-only)", Desc: "Read-only exploration & step-by-step plan before edits", Color: "#FEF3C7", Bg: "#B45309"},
	{ID: modeMultitask, Label: "Multitask", Short: "✦ Multitask", Desc: "Parallel cross-provider Orchestrator subagents", Color: "#F5F3FF", Bg: "#6D28D9"},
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
	Action string
	Detail string
	Resp   chan approvalDecision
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

	mu         sync.Mutex
	model      string
	mode       agentMode
	approval   approvalPolicy
	session    *agents.Session
	sessionID  string
	apiClient  *acceleration.ClientWithResponses
	skills     []skillInfo
	connectors []connectorInfo
	batchSeq   int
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

	orchID := fmt.Sprintf("sc-orch-%d", time.Now().UnixNano())
	pipeline := stream.Accelerated(stream.Config{
		Agent:         "stream-code-orchestrator",
		LLM:           e.model,
		MaxToolRounds: 8,
		ToolTimeout:   90 * time.Second,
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
		return err
	}

	e.registerOrchestratorTools(orch.Tools())

	modelCopy := e.model
	sess, err := orch.Chat(ctx, agents.SessionOptions{
		AgentID:   orchID,
		Incognito: true,
		ModelOverwrites: &acceleration.ModelOverwrites{
			Llm: &modelCopy,
		},
	})
	if err != nil {
		return fmt.Errorf("open orchestrator session: %w", err)
	}

	e.mu.Lock()
	e.session = sess
	e.sessionID = sess.ID()
	e.apiClient = apiClient
	e.skills = syncedSkills
	e.connectors = conns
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

func (e *runtimeEngine) requestApproval(ctx context.Context, action, detail string) error {
	if e.Approval() == approvalAuto {
		return nil
	}
	req := &approvalRequest{
		Action: action,
		Detail: detail,
		Resp:   make(chan approvalDecision, 1),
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
	e.mu.Unlock()
	if sess == nil {
		return errors.New("session not ready")
	}
	modeHeader := "[MODE: AGENT]\n"
	switch curMode {
	case modeAsk:
		modeHeader = "[MODE: ASK_READ_ONLY]\n"
	case modePlan:
		modeHeader = "[MODE: PLAN_READ_ONLY]\n"
	case modeMultitask:
		modeHeader = "[MODE: MULTITASK_ORCHESTRATOR]\n"
	}
	_, err := sess.Responses.Create(ctx, modeHeader+text)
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
	if _, err := sess.Update(ctx, client.SessionUpdate{Llm: &modelCopy}); err != nil {
		return 0, err
	}
	dur := time.Since(start)

	e.mu.Lock()
	e.model = newModel
	e.mu.Unlock()

	e.emit(uiEvent{
		Kind:      uiSwapped,
		SessionID: sid,
		FromModel: prev,
		Model:     newModel,
		Duration:  dur,
	})
	return dur, nil
}

func (e *runtimeEngine) pumpOrchestratorEvents(sess *agents.Session) {
	var turnStart time.Time
	for ev := range sess.Events() {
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
		"Run multiple specialist subagents in parallel on different models through Stream Agents (requires Multitask mode)",
		func(ctx context.Context, in struct {
			Tasks []subagentTask `json:"tasks" schema:"list of parallel subagents to spawn (each with role, model, prompt, read_only)"`
		}) (any, error) {
			if e.Mode() != modeMultitask {
				return nil, fmt.Errorf("multitask mode is off (active mode: %s); work directly according to the active mode", e.Mode())
			}
			if len(in.Tasks) == 0 {
				return nil, errors.New("tasks cannot be empty")
			}

			hasWriter := false
			for _, t := range in.Tasks {
				if !t.ReadOnly {
					hasWriter = true
					break
				}
			}
			if hasWriter {
				if err := e.requestApproval(ctx,
					fmt.Sprintf("Multitask (%d subagents)", len(in.Tasks)),
					"Spawns write-enabled coder subagent (edits Go files + runs go test -race)",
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
					results[idx] = e.runWorkerSubagent(ctx, batchID, idx, t)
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

	_ = tools.Register(reg, "write_file",
		"Write updated Go source code to a non-test file in the workspace",
		func(ctx context.Context, in struct {
			Path    string `json:"path" schema:"relative path (cannot end in _test.go)"`
			Content string `json:"content" schema:"complete updated Go file"`
		}) (any, error) {
			if m := e.Mode(); m == modeAsk || m == modePlan {
				return nil, fmt.Errorf("%s mode is read-only; switch to Agent or Multitask mode to edit files", m)
			}
			if err := e.requestApproval(ctx, fmt.Sprintf("Edit(%s)", in.Path), "Write changes to workspace file"); err != nil {
				return nil, err
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Edit(%s)", in.Path)})
			if err := e.ws.writeFile(in.Path, in.Content); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "path": in.Path}, nil
		})

	_ = tools.Register(reg, "run_go_test",
		"Run go test -race -count=1 ./... in the workspace",
		func(ctx context.Context, _ struct{}) (any, error) {
			if m := e.Mode(); m == modeAsk || m == modePlan {
				return nil, fmt.Errorf("%s mode is read-only; switch to Agent mode to run commands", m)
			}
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: "Bash(go test -race ./...)"})
			res := e.ws.runGoTest(ctx)
			e.emit(uiEvent{Kind: uiOrchestratorTool, Step: fmt.Sprintf("Bash(go test -race) -> %s (%.1fs)", res.Summary, res.Duration.Seconds())})
			return res, nil
		})
}

func (e *runtimeEngine) runWorkerSubagent(ctx context.Context, batchID, idx int, task subagentTask) subagentResult {
	start := time.Now()
	workerCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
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

	modeLine := "You may edit production Go files (never *_test.go) and must verify with run_go_test."
	if task.ReadOnly {
		modeLine = "READ-ONLY mode: inspect files only (do not edit), and reply in 1-2 short sentences."
	}
	prompt := fmt.Sprintf("Role: %s.\n%s\nTask: %s", task.Role, modeLine, task.Prompt)

	emitStep("thinking...")
	if _, err := sess.Responses.Create(workerCtx, prompt); err != nil {
		return e.finishWorker(batchID, idx, task, start, false, "", "", fmt.Sprintf("prompt error: %v", err))
	}

	var answer strings.Builder
	for {
		select {
		case <-workerCtx.Done():
			return e.finishWorker(batchID, idx, task, start, false, "", "", "timed out")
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
		emitStep("verifying go test -race...")
		res := e.ws.runGoTest(context.WithoutCancel(ctx))
		added, removed := e.ws.diffStats()
		diffStr := fmt.Sprintf("+%d/-%d", added, removed)
		return e.finishWorker(batchID, idx, task, start, res.Passed, diffStr, res.Summary, summary)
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
	_ = tools.Register(reg, "list_files", "List files in the Go workspace",
		func(_ context.Context, _ struct{}) (any, error) {
			emitStep("ListFiles()")
			files, err := e.ws.listFiles()
			if err != nil {
				return nil, err
			}
			return map[string]any{"files": files}, nil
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

	_ = tools.Register(reg, "write_file", "Write updated Go source code to a non-test file",
		func(_ context.Context, in struct {
			Path    string `json:"path" schema:"relative path (cannot end in _test.go)"`
			Content string `json:"content" schema:"complete updated Go file"`
		}) (any, error) {
			if readOnly {
				return nil, errors.New("subagent is read-only")
			}
			emitStep(fmt.Sprintf("Edit(%s)", in.Path))
			if err := e.ws.writeFile(in.Path, in.Content); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "path": in.Path}, nil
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
