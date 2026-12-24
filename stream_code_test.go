package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestWorkspaceTools(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("cache.go", "package demo\n\nfunc Get() int {\n\treturn 1\n}\n")
	mustWrite("cache_test.go", "package demo\n// test file\n")
	mustWrite(".git/config", "should be ignored\n")

	// Demo mode (!inPlace): copies to temp and protects *_test.go.
	demoWS, err := openWorkspace(dir, false)
	if err != nil {
		t.Fatalf("openWorkspace demo: %v", err)
	}
	defer demoWS.cleanup()

	if _, err := demoWS.editFile("cache_test.go", "test file", "hacked"); err == nil {
		t.Fatal("expected demo mode to refuse editing *_test.go")
	}

	// Search finds matches in Go files and ignores .git/.
	matches, trunc, err := demoWS.searchFiles("return 1", "*.go", 10)
	if err != nil {
		t.Fatalf("searchFiles: %v", err)
	}
	if trunc || len(matches) != 1 || matches[0].Path != "cache.go" || matches[0].Line != 4 {
		t.Fatalf("unexpected search matches: %+v (trunc=%v)", matches, trunc)
	}
	gitMatches, _, err := demoWS.searchFiles("should be ignored", "", 10)
	if err != nil || len(gitMatches) != 0 {
		t.Fatalf("expected .git to be skipped, got %+v err=%v", gitMatches, err)
	}

	// Targeted edit_file works and rejects ambiguous or missing snippets.
	if _, err := demoWS.editFile("cache.go", "not present", "x"); err == nil {
		t.Fatal("expected missing old_text to fail")
	}
	prev, err := demoWS.previewEdit("cache.go", "return 1", "return 42")
	if err != nil {
		t.Fatalf("previewEdit: %v", err)
	}
	if !strings.Contains(strings.Join(prev, "\n"), "+ return 42") {
		t.Fatalf("preview missing added line: %v", prev)
	}
	if _, err := demoWS.editFile("cache.go", "return 1", "return 42"); err != nil {
		t.Fatalf("editFile: %v", err)
	}
	// New file appears in compactDiff and diffStats.
	if err := demoWS.writeFile("extra.go", "package demo\n\nconst Version = 2\n"); err != nil {
		t.Fatalf("writeFile new: %v", err)
	}
	diffTxt, add, rem := demoWS.compactDiff(14)
	if add == 0 || rem == 0 || !strings.Contains(diffTxt, "extra.go") || !strings.Contains(diffTxt, "return 42") {
		t.Fatalf("unexpected diff (+%d/-%d):\n%s", add, rem, diffTxt)
	}

	// runCommand executes in workspace root and captures output + exit code.
	res := demoWS.runCommand(context.Background(), "ls -1")
	if !res.Passed || res.ExitCode != 0 || !strings.Contains(res.Output, "extra.go") {
		t.Fatalf("unexpected runCommand result: %+v", res)
	}
	failRes := demoWS.runCommand(context.Background(), "exit 7")
	if failRes.Passed || failRes.ExitCode != 7 {
		t.Fatalf("expected exit 7, got %+v", failRes)
	}

	// Cancel context aborts running command quickly.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	cRes := demoWS.runCommand(cancelCtx, "sleep 5")
	if cRes.Passed {
		t.Fatal("expected cancelled command to fail")
	}

	// In-place mode starts lazily without reading all files, allows editing *_test.go, and tracks diffs.
	liveWS, err := openWorkspace(dir, true)
	if err != nil {
		t.Fatalf("openWorkspace inplace: %v", err)
	}
	defer liveWS.cleanup()
	if _, err := liveWS.editFile("cache_test.go", "test file", "updated test"); err != nil {
		t.Fatalf("expected inplace mode to allow editing *_test.go, got: %v", err)
	}
	if err := liveWS.writeFile("brand_new.go", "package demo\n"); err != nil {
		t.Fatalf("inplace writeFile new: %v", err)
	}
	liveDiff, liveAdd, liveRem := liveWS.compactDiff(14)
	if liveAdd == 0 || liveRem == 0 || !strings.Contains(liveDiff, "cache_test.go") || !strings.Contains(liveDiff, "brand_new.go") {
		t.Fatalf("expected inplace lazy diff to show edited test + new file, got (+%d/-%d):\n%s", liveAdd, liveRem, liveDiff)
	}
}

func TestEmbeddedAgentDirWorksFromAnyFolder(t *testing.T) {
	emptyDir := t.TempDir()
	t.Chdir(emptyDir)

	dir, cleanup, err := resolveAgentDir("", emptyDir)
	if err != nil {
		t.Fatalf("resolveAgentDir from external folder: %v", err)
	}
	defer cleanup()

	for _, rel := range []string{
		"orchestrator/agent.yaml",
		"orchestrator/instructions.md",
		"orchestrator/skills/go_concurrency_review.md",
		"worker/agent.yaml",
		"worker/instructions.md",
	} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("missing embedded file %s: %v", rel, err)
		}
	}
}

func newTestTUIModel() *cliModel {
	m := newCLIModel(context.Background(), "~/Projects/demo-app", false, "anthropic/claude-opus-5-6", modeAgent, approvalManual, make(chan uiEvent, 8))
	m.ready = true
	m.sessionID = "01a29fd7test"
	m.skills = []skillInfo{
		{Name: "go_concurrency_review", Description: "Audit Go code for data races"},
		{Name: "security_audit", Description: "Check trust boundaries"},
	}
	m.files = []string{"go.mod", "singlecache.go", "singlecache_test.go"}
	return m
}

func typeStr(m *cliModel, s string) {
	for _, ch := range s {
		if ch == ' ' {
			m.handleMainKey(tea.KeyMsg{Type: tea.KeySpace})
		} else {
			m.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{ch}})
		}
	}
}

func TestTabAutocompleteAndGhostAndHighlighting(t *testing.T) {
	m := newTestTUIModel()

	// 1. /cont + Tab -> /context and closes popup.
	typeStr(m, "/cont")
	sug := m.matchingSuggestions()
	if len(sug) == 0 || sug[0].Insert != "/context" {
		t.Fatalf("expected /context suggestion, got %+v", sug)
	}
	if ghost := m.ghostCompletionSuffix(sug); ghost != "ext" {
		t.Fatalf("expected ghost 'ext', got %q", ghost)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.input != "/context" || m.cursor != len("/context") {
		t.Fatalf("got input=%q cursor=%d", m.input, m.cursor)
	}
	if len(m.matchingSuggestions()) != 0 {
		t.Fatal("expected popup to close after Tab completion")
	}

	// 2. /go_ + Tab -> "/go_concurrency_review " with trailing space and skill token highlight.
	m.setInputEnd("")
	m.acDismissed = false
	typeStr(m, "/go_")
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.input != "/go_concurrency_review " {
		t.Fatalf("expected trailing space after skill Tab, got %q", m.input)
	}
	typeStr(m, "check @sin")
	sug = m.matchingSuggestions()
	if len(sug) == 0 || sug[0].Insert != "@singlecache.go" || sug[0].Tag != "file" {
		t.Fatalf("expected @singlecache.go file suggestion, got %+v", sug)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.input != "/go_concurrency_review check @singlecache.go " {
		t.Fatalf("unexpected input after @file Tab: %q", m.input)
	}

	kinds := m.classifyInputRunes([]rune(m.input))
	if kinds[0] != tokSkill || kinds[len("/go_concurrency_review")-1] != tokSkill {
		t.Fatalf("expected skill token highlight on leading skill, got %v", kinds[:23])
	}
	atIdx := strings.Index(m.input, "@singlecache.go")
	if kinds[atIdx] != tokFile || kinds[atIdx+len("@singlecache.go")-1] != tokFile {
		t.Fatalf("expected file token highlight on @singlecache.go")
	}

	// 3. Argument Tab completion for /mode and /model.
	m.setInputEnd("")
	m.acDismissed = false
	typeStr(m, "/mode m")
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.input != "/mode multitask" {
		t.Fatalf("expected '/mode multitask', got %q", m.input)
	}

	m.setInputEnd("")
	m.acDismissed = false
	typeStr(m, "/model gemma")
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.input != "/model gemma/gemma-4-26B-A4B-it" {
		t.Fatalf("expected gemma model ID, got %q", m.input)
	}
}

func TestLineEditingAndHistoryAndScroll(t *testing.T) {
	m := newTestTUIModel()

	typeStr(m, "hello world")
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlA})
	if m.cursor != 0 {
		t.Fatalf("Ctrl+A cursor=%d", m.cursor)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyDelete}) // forward delete 'h'
	if m.input != "ello world" {
		t.Fatalf("Delete failed: %q", m.input)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlE})
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlW}) // delete 'world'
	if m.input != "ello " {
		t.Fatalf("Ctrl+W failed: %q", m.input)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlU})
	if m.input != "" || m.cursor != 0 {
		t.Fatalf("Ctrl+U failed: %q cursor=%d", m.input, m.cursor)
	}

	// Cmd+Backspace via \x18\x7f (macOS Natural Text Editing / iTerm2 / VS Code).
	typeStr(m, "erase this whole line")
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlX})
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyBackspace})
	if m.input != "" || m.cursor != 0 {
		t.Fatalf("Ctrl+X Backspace (Cmd+Backspace) failed: %q cursor=%d", m.input, m.cursor)
	}

	// Cmd+Backspace via Kitty/CSI-u (127;9u) and Cmd+Left (1;9D).
	typeStr(m, "kitty protocol line")
	if !m.handleUnknownCSI("?CSI[49 59 57 68]?") || m.cursor != 0 {
		t.Fatalf("CSI-u Cmd+Left failed: cursor=%d", m.cursor)
	}
	if !m.handleUnknownCSI("?CSI[49 59 57 67]?") || m.cursor != len("kitty protocol line") {
		t.Fatalf("CSI-u Cmd+Right failed: cursor=%d", m.cursor)
	}
	if !m.handleUnknownCSI("?CSI[49 50 55 59 57 117]?") || m.input != "" {
		t.Fatalf("CSI-u Cmd+Backspace failed: %q", m.input)
	}

	// Header renders cleanly in 5 lines (top border + 3 rows + bottom border) with working dir visible.
	hdr := m.renderHeader(118)
	if lines := strings.Split(hdr, "\n"); len(lines) != 5 {
		t.Fatalf("expected 5-line header box, got %d:\n%s", len(lines), hdr)
	}
	if !strings.Contains(hdr, "~/Projects/demo-app") {
		t.Fatalf("expected working dir in header:\n%s", hdr)
	}

	// Live busy timer updates on tick and renders in both spinner line and input bar.
	m.startBusy("")
	m.busyStart = time.Now().Add(-4200 * time.Millisecond)
	m.Update(tickMsg(time.Now()))
	view := m.View()
	if !strings.Contains(view, "4.2s") && !strings.Contains(view, "4.3s") {
		t.Fatalf("expected live elapsed timer (~4.2s) while busy, got:\n%s", view)
	}
	m.stopBusy()

	// History navigation preserves unsent draft.
	m.recordHistory("first prompt")
	m.recordHistory("second prompt")
	typeStr(m, "draft text")
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyUp})
	if m.input != "second prompt" {
		t.Fatalf("Up 1 got %q", m.input)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyUp})
	if m.input != "first prompt" {
		t.Fatalf("Up 2 got %q", m.input)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyDown})
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyDown})
	if m.input != "draft text" {
		t.Fatalf("Down back to draft got %q", m.input)
	}

	// Scroll offset moves up/down and resets on Esc.
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyPgUp})
	if m.scrollOffset != 8 {
		t.Fatalf("PgUp scrollOffset=%d", m.scrollOffset)
	}
	m.handleMainKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.scrollOffset != 0 {
		t.Fatalf("Esc did not reset scrollOffset=%d", m.scrollOffset)
	}
}

func TestRenderMarkdownPreservesStructure(t *testing.T) {
	md := "First paragraph with `singlecache.go` and **Document `entry`**.\n\n```go\nfunc foo() {\n    return\n}\n```\n\n- item one\n- item two"
	lines := renderMarkdown(md, 70)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "singlecache.go") || !strings.Contains(joined, "Document") || !strings.Contains(joined, "entry") {
		t.Fatalf("missing inline content: %s", joined)
	}
	if strings.Contains(joined, "`entry`") {
		t.Fatalf("nested backticks inside bold were not rendered:\n%s", joined)
	}
	if !strings.Contains(joined, "│ ") || !strings.Contains(joined, "    return") {
		t.Fatalf("code block indentation lost:\n%s", joined)
	}
	if !strings.Contains(joined, "• ") {
		t.Fatalf("bullets missing:\n%s", joined)
	}
	// Verify blank line preserved between paragraphs.
	hasBlank := false
	for _, l := range lines {
		if l == "" {
			hasBlank = true
			break
		}
	}
	if !hasBlank {
		t.Fatalf("expected paragraph blank line in:\n%s", joined)
	}

	// Verify long user messages wrap cleanly instead of clipping.
	m := newTestTUIModel()
	wrapped := m.renderHighlightedLines("/go_concurrency_review audit @singlecache.go and check every mutex lock and context cancel path carefully", 50, true)
	if len(wrapped) < 2 {
		t.Fatalf("expected wrapped user lines, got %d: %v", len(wrapped), wrapped)
	}
}

func TestLightAndDarkThemeSupport(t *testing.T) {
	// 1. Every hex color referenced in any non-test Go source file must be explicitly
	// classified in either nativeTextColors or lightPalette.
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{6}`)
	goFiles, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go: %v", err)
	}
	for _, fname := range goFiles {
		if fname == "theme.go" || strings.HasSuffix(fname, "_test.go") {
			continue
		}
		data, err := os.ReadFile(fname)
		if err != nil {
			t.Fatalf("read %s: %v", fname, err)
		}
		for _, match := range hexRe.FindAllString(string(data), -1) {
			key := strings.ToUpper(match)
			_, isNative := nativeTextColors[key]
			_, isMapped := lightPalette[key]
			if !isNative && !isMapped {
				t.Errorf("%s uses %s which is missing from nativeTextColors/lightPalette", fname, key)
			}
		}
	}

	// 2. Primary text must use the terminal's native default foreground (never hardcoded
	// near-white #F8FAFC or near-black #0F172A/#1E293B), so it cannot become invisible
	// on either dark or light backgrounds even if a terminal misreports its theme.
	prevDark := lipgloss.HasDarkBackground()
	prevProf := lipgloss.ColorProfile()
	t.Cleanup(func() {
		lipgloss.SetHasDarkBackground(prevDark)
		lipgloss.SetColorProfile(prevProf)
	})
	lipgloss.SetColorProfile(termenv.TrueColor)

	m := newTestTUIModel()
	m.pickerOpen = true
	m.blocks = append(m.blocks,
		&transcriptBlock{Kind: blockUser, Text: "who are you?"},
		&transcriptBlock{Kind: blockAnswer, Model: "deepseek/DeepSeek-V4.1-Flash-1214", Text: "I'm **DeepSeek V4.1** serving `go test -race`."},
	)

	for _, hex := range []string{"#FFFFFF", "#F8FAFC", "#E2E8F0", "#CBD5E1", "#0F172A"} {
		if _, ok := tc(hex).(lipgloss.NoColor); !ok {
			t.Fatalf("tc(%s) = %T, want lipgloss.NoColor", hex, tc(hex))
		}
	}

	forbiddenNeutral := []string{"#FFFFFF", "#F8FAFC", "#E2E8F0", "#0F172A", "#020617", "#1E293B"}
	for _, picker := range []bool{false, true} {
		m.pickerOpen = picker
		for _, dark := range []bool{false, true} {
			lipgloss.SetHasDarkBackground(dark)
			view := m.View()
			for _, hex := range forbiddenNeutral {
				seq := termenv.TrueColor.Color(hex).Sequence(false)
				if strings.Contains(view, seq) {
					t.Fatalf("picker=%v dark=%v leaked hardcoded neutral foreground %s (%s)", picker, dark, hex, seq)
				}
			}
		}
	}

	// 3. Accents still adapt cleanly between light (#0284C7) and dark (#38BDF8).
	lipgloss.SetHasDarkBackground(false)
	lightSky := termenv.TrueColor.Color("#0284C7").Sequence(false)
	if !strings.Contains(m.View(), lightSky) {
		t.Fatalf("light theme missing #0284C7 (%s) accent", lightSky)
	}
	lipgloss.SetHasDarkBackground(true)
	darkSky := termenv.TrueColor.Color("#38BDF8").Sequence(false)
	if !strings.Contains(m.View(), darkSky) {
		t.Fatalf("dark theme missing #38BDF8 (%s) accent", darkSky)
	}

	// 4. /theme switches theme live inside the TUI.
	m.pickerOpen = false
	m.setInputEnd("/theme light")
	m.submitInput()
	if lipgloss.HasDarkBackground() {
		t.Fatal("/theme light did not switch Lipgloss to light background")
	}
	m.setInputEnd("/theme dark")
	m.submitInput()
	if !lipgloss.HasDarkBackground() {
		t.Fatal("/theme dark did not switch Lipgloss to dark background")
	}
}

func TestWorkspaceSecurityAndHardening(t *testing.T) {
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	// Create a symlink inside workspace pointing outside.
	if err := os.Symlink(outside, filepath.Join(wsDir, "escape")); err != nil {
		t.Fatal(err)
	}
	// Create an executable script and a binary file inside workspace.
	scriptPath := filepath.Join(wsDir, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "bin.dat"), []byte{0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := openWorkspace(wsDir, true)
	if err != nil {
		t.Fatalf("openWorkspace: %v", err)
	}
	defer ws.cleanup()

	// 1. Symlink escape must be refused on read, snapshot, edit, and write.
	if _, err := ws.readFile("escape/secret.txt"); err == nil {
		t.Fatal("expected readFile through outside symlink to fail")
	}
	if _, err := ws.readSnapshot("escape/secret.txt"); err == nil {
		t.Fatal("expected readSnapshot through outside symlink to fail")
	}
	if err := ws.writeFile("escape/pwned.txt", "bad"); err == nil {
		t.Fatal("expected writeFile through outside symlink to fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); !os.IsNotExist(err) {
		t.Fatal("symlink write created file outside workspace")
	}

	// 2. Binary file read is cleanly rejected.
	if _, err := ws.readFile("bin.dat"); err == nil {
		t.Fatal("expected binary file read to return error")
	}

	// 3. Editing preserves existing executable file mode.
	if _, err := ws.editFile("run.sh", "echo hi", "echo hello"); err != nil {
		t.Fatalf("editFile script: %v", err)
	}
	info, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permission to be preserved, got %o", info.Mode().Perm())
	}

	// 4. limitedBuffer bounds memory on runaway writes and marks truncation.
	lb := &limitedBuffer{limit: 16}
	_, _ = lb.Write([]byte(strings.Repeat("a", 100)))
	if out := lb.String(); !strings.Contains(out, "truncated") || len(out) > 64 {
		t.Fatalf("expected bounded truncated output, got %q", out)
	}

	// 5. UTF-8 rune-safe truncation never produces invalid UTF-8.
	got := truncateRunes("привет мир", 6, "…")
	if got != "привет…" {
		t.Fatalf("unexpected UTF-8 truncation: %q", got)
	}

	// 6. Process-group cancellation terminates child processes promptly without waiting for sleep.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := ws.runCommand(cancelCtx, "sleep 30 & wait")
	if res.Passed {
		t.Fatal("expected cancelled command with background child to fail")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("process-group cancellation took too long (%v); child process likely leaked", elapsed)
	}
}

func TestCustomSubagentOverlayNoNilPanic(t *testing.T) {
	// Missing base dir must return an initialized empty map (not nil) so overlays never panic.
	base := loadCustomSubagents(filepath.Join(t.TempDir(), "does-not-exist"))
	if base == nil {
		t.Fatal("expected non-nil map for missing agents directory")
	}

	overlayDir := t.TempDir()
	md := "---\nname: sec-reviewer\ndescription: Security boundary audit\nmodel: openai/gpt-6.3-astra\nread_only: true\n---\nCheck all trust boundaries.\n"
	if err := os.WriteFile(filepath.Join(overlayDir, "sec.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range loadCustomSubagents(overlayDir) {
		base[k] = v
	}
	ca, ok := base["sec-reviewer"]
	if !ok {
		t.Fatalf("expected sec-reviewer in merged map, got %+v", base)
	}
	if ca.DefaultModel != "openai/gpt-6.3-astra" || ca.ReadOnly == nil || !*ca.ReadOnly || ca.Instructions != "Check all trust boundaries." {
		t.Fatalf("unexpected parsed custom subagent: %+v", ca)
	}
}
