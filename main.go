package main

import (
	"bufio"
	"context"
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/GetStream/stream-agents-go/stream"
	tea "github.com/charmbracelet/bubbletea"
)

//go:embed agent/orchestrator agent/worker
var embeddedAgentFS embed.FS

func main() {
	loadDotEnv(".env")
	if home, err := os.UserHomeDir(); err == nil {
		loadDotEnv(filepath.Join(home, ".stream-code", ".env"))
	}

	dir := flag.String("dir", ".", "working directory (defaults to current folder)")
	sandbox := flag.Bool("sandbox", false, "work on an isolated temp copy instead of editing files in place")
	demo := flag.Bool("demo", false, "run on the bundled ./challenge sample package in a safe temp sandbox")
	agentDir := flag.String("agent-dir", "", "path to custom agent config directory (defaults to ./agent or embedded)")
	startModel := flag.String("model", "anthropic/claude-opus-5-6", "initial active model")
	startMode := flag.String("mode", string(modeAgent), "initial mode: agent, ask, plan, or multitask")
	startApproval := flag.String("approval", string(approvalManual), "edit approval policy: manual or auto")
	themeMode := flag.String("theme", "auto", "terminal color theme: auto, dark, or light")
	plain := flag.Bool("plain", false, "run a headless smoke test and exit")
	flag.Parse()

	if os.Getenv("STREAM_ACCELERATION_URL") == "" && (os.Getenv("STREAM_API_KEY") == "" || os.Getenv("STREAM_API_SECRET") == "") {
		fmt.Fprint(os.Stderr, `Missing STREAM_API_KEY / STREAM_API_SECRET.

Stream Code connects directly to Stream's hosted production API (no local backend needed).

  Fastest (Stream CLI, instant guest app with $1 free credit):
    curl -fsSL https://getstream.io/cli.sh | bash
    getstream init --guest && getstream env --target web
    go run .

  Or save keys globally in ~/.stream-code/.env to run from any folder:
    1. Sign up free: https://dashboard.getstream.io/signup/
    2. Put STREAM_API_KEY=... and STREAM_API_SECRET=... in .env (or ~/.stream-code/.env)
    3. Run stream-code-go (or go run .) in any project folder
`)
		os.Exit(1)
	}

	targetDir := *dir
	inPlace := !*sandbox
	if *demo {
		if targetDir == "." {
			targetDir = "./challenge"
		}
		inPlace = false
	}

	ws, err := openWorkspace(targetDir, inPlace)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer ws.cleanup()

	resolvedAgentDir, cleanupAgent, err := resolveAgentDir(*agentDir, ws.sourceRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer cleanupAgent()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	backend := stream.Backend{}

	initMode := parseAgentMode(*startMode)
	initApproval := parseApprovalPolicy(*startApproval)

	if *plain {
		os.Exit(runPlainTest(ctx, backend, resolvedAgentDir, ws, *startModel))
	}

	// Detect terminal background before Bubble Tea starts its stdin reader so
	// light terminals (macOS Terminal Light, etc.) get high-contrast adaptive colors.
	initTheme(*themeMode)

	// Keep the terminal screen clean for Bubble Tea (prevent SDK warnings on stderr).
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))

	events := make(chan uiEvent, 256)
	model := newCLIModel(ctx, formatDisplayDir(ws.sourceRoot), ws.tempCopy, *startModel, initMode, initApproval, events)
	engine := newRuntimeEngine(backend, resolvedAgentDir, ws, *startModel, initMode, initApproval, func(ev uiEvent) {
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

// resolveAgentDir uses an explicit -agent-dir or local ./agent folder when present;
// otherwise it materializes the embedded agent configs into a temp directory so
// an installed binary works from any working directory on the machine.
func resolveAgentDir(explicit, workDir string) (string, func(), error) {
	noop := func() {}
	if explicit != "" {
		return explicit, noop, nil
	}
	if _, err := os.Stat(filepath.Join("agent", "orchestrator", "agent.yaml")); err == nil {
		return "./agent", noop, nil
	}
	tmp, err := os.MkdirTemp("", "stream-code-agent-*")
	if err != nil {
		return "", noop, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	err = fs.WalkDir(embeddedAgentFS, "agent", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := strings.TrimPrefix(p, "agent")
		rel = strings.TrimPrefix(rel, "/")
		if rel == "" {
			return nil
		}
		dst := filepath.Join(tmp, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := embeddedAgentFS.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
	if err != nil {
		cleanup()
		return "", noop, err
	}
	// Overlay optional project or global user skills (.stream-code/skills/*.md).
	var extraSkillDirs []string
	if home, err := os.UserHomeDir(); err == nil {
		extraSkillDirs = append(extraSkillDirs, filepath.Join(home, ".stream-code", "skills"))
	}
	if workDir != "" {
		extraSkillDirs = append(extraSkillDirs, filepath.Join(workDir, ".stream-code", "skills"))
	}
	dstSkills := filepath.Join(tmp, "orchestrator", "skills")
	for _, sdir := range extraSkillDirs {
		entries, err := os.ReadDir(sdir)
		if err != nil {
			continue
		}
		_ = os.MkdirAll(dstSkills, 0o755)
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(sdir, ent.Name())); err == nil {
				_ = os.WriteFile(filepath.Join(dstSkills, ent.Name()), data, 0o644)
			}
		}
	}
	return tmp, cleanup, nil
}

func formatDisplayDir(absPath string) string {
	clean := filepath.Clean(absPath)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if clean == home {
			return "~"
		}
		if strings.HasPrefix(clean, home+string(filepath.Separator)) {
			return "~" + clean[len(home):]
		}
	}
	return clean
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
	defer func() { _ = f.Close() }()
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
