package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/GetStream/stream-agents-go/stream"
	tea "github.com/charmbracelet/bubbletea"
)

func main() {
	loadDotEnv(".env")

	dir := flag.String("dir", "./challenge", "Go workspace directory to work on")
	inPlace := flag.Bool("inplace", false, "edit files in -dir directly instead of an isolated temp copy")
	agentDir := flag.String("agent-dir", "./agent", "path to agent config directory")
	startModel := flag.String("model", "anthropic/claude-opus-5-6", "initial active model")
	startMode := flag.String("mode", string(modeAgent), "initial mode: agent, ask, plan, or multitask")
	startApproval := flag.String("approval", string(approvalManual), "edit approval policy: manual or auto")
	plain := flag.Bool("plain", false, "run a headless smoke test and exit")
	flag.Parse()

	if os.Getenv("STREAM_ACCELERATION_URL") == "" && (os.Getenv("STREAM_API_KEY") == "" || os.Getenv("STREAM_API_SECRET") == "") {
		fmt.Fprint(os.Stderr, `Missing STREAM_API_KEY / STREAM_API_SECRET.

Stream Code connects directly to Stream's hosted production API (no local backend needed).

  Fastest (Stream CLI, instant guest app with $1 free credit):
    curl -fsSL https://getstream.io/cli.sh | bash
    getstream init --guest && getstream env --target web
    go run .

  Or via Dashboard:
    1. Sign up free: https://dashboard.getstream.io/signup/
    2. cp .env.example .env  (paste your App Key & Secret)
    3. go run .
`)
		os.Exit(1)
	}

	ws, err := openWorkspace(*dir, *inPlace)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer ws.cleanup()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	backend := stream.Backend{}

	initMode := parseAgentMode(*startMode)
	initApproval := parseApprovalPolicy(*startApproval)

	if *plain {
		os.Exit(runPlainTest(ctx, backend, *agentDir, ws, *startModel))
	}

	// Keep the terminal screen clean for Bubble Tea (prevent SDK warnings on stderr).
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))

	events := make(chan uiEvent, 256)
	model := newCLIModel(ctx, *dir, *startModel, initMode, initApproval, events)
	engine := newRuntimeEngine(backend, *agentDir, ws, *startModel, initMode, initApproval, func(ev uiEvent) {
		select {
		case events <- ev:
		case <-ctx.Done():
		}
	})
	model.engine = engine

	prog := tea.NewProgram(model, tea.WithAltScreen(), tea.WithContext(ctx))
	if _, err := prog.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runPlainTest(ctx context.Context, backend stream.Backend, agentDir string, ws *workspace, startModel string) int {
	doneCh := make(chan uiEvent, 16)
	engine := newRuntimeEngine(backend, agentDir, ws, startModel, modeMultitask, approvalAuto, func(ev uiEvent) {
		switch ev.Kind {
		case uiReady:
			fmt.Printf("[READY] session=%s model=%s\n", ev.SessionID, ev.Model)
		case uiSubagentBatch:
			fmt.Printf("[ORCHESTRATOR] spawning %d parallel subagents:\n", len(ev.Tasks))
			for _, t := range ev.Tasks {
				fmt.Printf("  - [%s] %s (read_only=%v)\n", t.Role, t.Model, t.ReadOnly)
			}
		case uiSubagentStep:
			fmt.Printf("  [%s / %s] %s\n", ev.Role, ev.Model, ev.Step)
		case uiSubagentDone:
			fmt.Printf("  [DONE %s / %s] ok=%v test=%s diff=%s (%.1fs): %s\n",
				ev.Role, ev.Model, ev.StatusOK, ev.TestStatus, ev.Diff, ev.Duration.Seconds(), compactOneLine(ev.Text))
		case uiAnswerDone:
			fmt.Printf("[ANSWER %s (%.1fs)] %s\n", ev.Model, ev.Duration.Seconds(), ev.Text)
			doneCh <- ev
		case uiSwapped:
			fmt.Printf("[SWAPPED] %s -> %s (%.1fs, same session %s)\n", ev.FromModel, ev.Model, ev.Duration.Seconds(), ev.SessionID)
		case uiError:
			fmt.Printf("[ERROR] %s\n", ev.Err)
			doneCh <- ev
		}
	})
	defer engine.Close()

	if err := engine.Start(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "start:", err)
		return 1
	}

	engine.SetMode(modeMultitask)
	if err := engine.SendPrompt(ctx, "Fix the concurrency bugs in singlecache.go and run parallel security + concurrency reviews."); err != nil {
		fmt.Fprintln(os.Stderr, "prompt 1:", err)
		return 1
	}
	ev1 := <-doneCh
	if ev1.Kind == uiError {
		return 1
	}

	engine.SetMode(modeAgent)
	if _, err := engine.SwapModel(ctx, "openai/gpt-6.3-astra"); err != nil {
		fmt.Fprintln(os.Stderr, "swap:", err)
		return 1
	}

	if err := engine.SendPrompt(ctx, "Review the final singlecache.go and confirm in 2 short sentences if the fix is safe to merge."); err != nil {
		fmt.Fprintln(os.Stderr, "prompt 2:", err)
		return 1
	}
	select {
	case ev2 := <-doneCh:
		if ev2.Kind == uiError {
			return 1
		}
	case <-time.After(60 * time.Second):
		fmt.Fprintln(os.Stderr, "timeout waiting for turn 2")
		return 1
	}
	return 0
}

func parseAgentMode(raw string) agentMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ask":
		return modeAsk
	case "plan":
		return modePlan
	case "multitask", "orchestrator":
		return modeMultitask
	default:
		return modeAgent
	}
}

func parseApprovalPolicy(raw string) approvalPolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto", "auto-accept", "auto-edit":
		return approvalAuto
	default:
		return approvalManual
	}
}

// loadDotEnv loads KEY=VALUE pairs from a local .env file if present,
// without overriding variables already set in the environment.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}
