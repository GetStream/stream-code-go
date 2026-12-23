package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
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

// loadCustomSubagents loads optional user-defined subagents from *.md files.
// Always returns a non-nil map so callers can merge multiple overlay directories safely.
func loadCustomSubagents(dir string) map[string]customSubagent {
	out := map[string]customSubagent{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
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
