package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// workspace wraps a target directory with safe path checks, diff tracking,
// search, surgical edits, and command execution. In demo mode (!inPlace) it
// works on a temp copy and protects *_test.go so repeated runs start clean.
type workspace struct {
	mu         sync.RWMutex
	sourceRoot string
	root       string
	tempCopy   bool
	allowTests bool
	originals  map[string]string
	existed    map[string]bool
	touched    map[string]bool
}

type searchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type cmdResult struct {
	Command  string        `json:"command"`
	ExitCode int           `json:"exit_code"`
	Passed   bool          `json:"passed"`
	Duration time.Duration `json:"-"`
	Summary  string        `json:"summary"`
	Output   string        `json:"output"`
}

func skipDirName(name string) bool {
	return strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "dist" || name == "build" || name == "target" || name == "__pycache__"
}

func openWorkspace(srcDir string, inPlace bool) (*workspace, error) {
	absSrc, err := filepath.Abs(srcDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absSrc)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", absSrc)
	}

	originals := map[string]string{}
	existed := map[string]bool{}
	touched := map[string]bool{}

	if inPlace {
		// In-place mode starts instantly even in large repositories; files are
		// snapshotted lazily right before the first edit for accurate /diff output.
		return &workspace{
			sourceRoot: absSrc,
			root:       absSrc,
			tempCopy:   false,
			allowTests: true,
			originals:  originals,
			existed:    existed,
			touched:    touched,
		}, nil
	}

	tmp, err := os.MkdirTemp("", "stream-code-go-*")
	if err != nil {
		return nil, err
	}
	err = filepath.WalkDir(absSrc, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(absSrc, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if skipDirName(d.Name()) {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(tmp, rel), 0o755)
		}
		finfo, err := d.Info()
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, rel), data, 0o644); err != nil {
			return err
		}
		if finfo.Size() <= 512*1024 && !bytes.ContainsRune(data[:min(len(data), 512)], 0) {
			key := filepath.ToSlash(rel)
			originals[key] = string(data)
			existed[key] = true
		}
		return nil
	})
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	return &workspace{
		sourceRoot: absSrc,
		root:       tmp,
		tempCopy:   true,
		allowTests: false,
		originals:  originals,
		existed:    existed,
		touched:    touched,
	}, nil
}

func (w *workspace) cleanup() {
	if w != nil && w.tempCopy && w.root != "" {
		_ = os.RemoveAll(w.root)
	}
}

func (w *workspace) resolve(rel string) (string, error) {
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	full := filepath.Join(w.root, clean)
	if !strings.HasPrefix(full, w.root+string(filepath.Separator)) && full != w.root {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	return full, nil
}

func (w *workspace) checkWritable(rel string) error {
	if !w.allowTests && strings.HasSuffix(rel, "_test.go") {
		return errors.New("modifying test files is forbidden in demo mode (pass -inplace to edit tests)")
	}
	return nil
}

func (w *workspace) listFiles() ([]string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	const maxFiles = 2000
	var out []string
	err := filepath.WalkDir(w.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != w.root && skipDirName(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(w.root, path)
		if err != nil {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		if len(out) >= maxFiles {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func (w *workspace) readFile(rel string) (string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	full, err := w.resolve(rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// readSnapshot returns the initial file contents before edits so parallel
// read-only reviewers inspect a consistent baseline.
func (w *workspace) readSnapshot(rel string) (string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	clean := filepath.ToSlash(filepath.Clean(rel))
	if orig, ok := w.originals[clean]; ok {
		return orig, nil
	}
	full, err := w.resolve(rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (w *workspace) searchFiles(query, glob string, maxMatches int) ([]searchMatch, bool, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, false, errors.New("query cannot be empty")
	}
	if maxMatches <= 0 {
		maxMatches = 40
	}
	re, reErr := regexp.Compile("(?i)" + query)
	lowQ := strings.ToLower(query)

	w.mu.RLock()
	defer w.mu.RUnlock()

	var matches []searchMatch
	truncated := false
	err := filepath.WalkDir(w.root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path != w.root && skipDirName(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(w.root, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if glob != "" {
			okBase, _ := filepath.Match(glob, filepath.Base(relSlash))
			okFull, _ := filepath.Match(glob, relSlash)
			if !okBase && !okFull {
				return nil
			}
		}
		info, err := d.Info()
		if err != nil || info.Size() > 512*1024 {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || bytes.ContainsRune(data[:min(len(data), 512)], 0) {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		for idx, line := range lines {
			matched := false
			if reErr == nil {
				matched = re.MatchString(line)
			} else {
				matched = strings.Contains(strings.ToLower(line), lowQ)
			}
			if matched {
				txt := strings.TrimSpace(line)
				if len(txt) > 180 {
					txt = txt[:180] + "..."
				}
				matches = append(matches, searchMatch{
					Path: relSlash,
					Line: idx + 1,
					Text: txt,
				})
				if len(matches) >= maxMatches {
					truncated = true
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	return matches, truncated, err
}

func (w *workspace) previewEdit(rel, oldText, newText string) ([]string, error) {
	if err := w.checkWritable(rel); err != nil {
		return nil, err
	}
	if oldText == "" {
		return nil, errors.New("old_text cannot be empty")
	}
	cur, err := w.readFile(rel)
	if err != nil {
		return nil, err
	}
	n := strings.Count(cur, oldText)
	if n == 0 {
		return nil, fmt.Errorf("old_text not found in %s", rel)
	}
	if n > 1 {
		return nil, fmt.Errorf("old_text matches %d places in %s; include more surrounding context", n, rel)
	}
	return buildDiffPreviewLines(oldText, newText, 6), nil
}

func (w *workspace) snapshotBeforeWriteLocked(rel, full string) {
	key := filepath.ToSlash(filepath.Clean(rel))
	w.touched[key] = true
	if _, ok := w.originals[key]; ok {
		return
	}
	if _, recorded := w.existed[key]; recorded {
		return
	}
	if b, err := os.ReadFile(full); err == nil {
		w.originals[key] = string(b)
		w.existed[key] = true
	} else {
		w.originals[key] = ""
		w.existed[key] = false
	}
}

func (w *workspace) editFile(rel, oldText, newText string) (string, error) {
	if err := w.checkWritable(rel); err != nil {
		return "", err
	}
	if oldText == "" {
		return "", errors.New("old_text cannot be empty")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	full, err := w.resolve(rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	cur := string(b)
	n := strings.Count(cur, oldText)
	if n == 0 {
		return "", fmt.Errorf("old_text not found in %s", rel)
	}
	if n > 1 {
		return "", fmt.Errorf("old_text matches %d places in %s; include more surrounding context", n, rel)
	}
	w.snapshotBeforeWriteLocked(rel, full)
	updated := strings.Replace(cur, oldText, newText, 1)
	if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
		return "", err
	}
	add, rem := lineDiffCount(oldText, newText)
	return fmt.Sprintf("+%d/-%d", add, rem), nil
}

func (w *workspace) previewWrite(rel, newContent string) ([]string, error) {
	if err := w.checkWritable(rel); err != nil {
		return nil, err
	}
	if _, err := w.resolve(rel); err != nil {
		return nil, err
	}
	cur, err := w.readFile(rel)
	if err != nil {
		if os.IsNotExist(err) {
			lines := strings.Split(newContent, "\n")
			prev := []string{fmt.Sprintf("(new file, %d lines)", len(lines))}
			for i := 0; i < len(lines) && len(prev) < 6; i++ {
				if strings.TrimSpace(lines[i]) != "" {
					prev = append(prev, "+ "+lines[i])
				}
			}
			return prev, nil
		}
		return nil, err
	}
	return buildDiffPreviewLines(cur, newContent, 6), nil
}

func (w *workspace) writeFile(rel, content string) error {
	if err := w.checkWritable(rel); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	full, err := w.resolve(rel)
	if err != nil {
		return err
	}
	w.snapshotBeforeWriteLocked(rel, full)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

func buildDiffPreviewLines(before, after string, maxLines int) []string {
	add, rem := lineDiffCount(before, after)
	var out []string
	out = append(out, fmt.Sprintf("Changes: +%d/-%d lines", add, rem))

	bLines := strings.Split(before, "\n")
	aLines := strings.Split(after, "\n")
	bSet := map[string]int{}
	for _, l := range bLines {
		bSet[l]++
	}
	aSet := map[string]int{}
	for _, l := range aLines {
		aSet[l]++
	}

	shown := 0
	for _, l := range bLines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if aSet[l] > 0 {
			aSet[l]--
		} else if shown < maxLines/2 {
			out = append(out, "- "+l)
			shown++
		}
	}
	for _, l := range aLines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if bSet[l] > 0 {
			bSet[l]--
		} else if shown < maxLines {
			out = append(out, "+ "+l)
			shown++
		}
	}
	return out
}

type testResult struct {
	Passed   bool          `json:"passed"`
	Duration time.Duration `json:"-"`
	Summary  string        `json:"summary"`
	Output   string        `json:"output"`
}

func (w *workspace) runGoTest(ctx context.Context) testResult {
	testCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	w.mu.RLock()
	root := w.root
	w.mu.RUnlock()

	start := time.Now()
	cmd := exec.CommandContext(testCtx, "go", "test", "-race", "-count=1", "-v", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	elapsed := time.Since(start)

	raw := strings.TrimSpace(buf.String())
	if len(raw) > 3500 {
		raw = raw[:3500] + "\n... (truncated)"
	}
	if err == nil {
		return testResult{Passed: true, Duration: elapsed, Summary: "PASS", Output: raw}
	}
	summary := "FAIL"
	if strings.Contains(raw, "WARNING: DATA RACE") {
		summary = "DATA RACE"
	} else if strings.Contains(raw, "build failed") || strings.Contains(raw, "[build failed]") {
		summary = "BUILD ERR"
	}
	return testResult{Passed: false, Duration: elapsed, Summary: summary, Output: raw}
}

func (w *workspace) runCommand(ctx context.Context, command string) cmdResult {
	command = strings.TrimSpace(command)
	if command == "" {
		return cmdResult{Passed: false, ExitCode: 1, Summary: "empty command", Output: "command cannot be empty"}
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	w.mu.RLock()
	root := w.root
	w.mu.RUnlock()

	start := time.Now()
	cmd := exec.CommandContext(cmdCtx, "sh", "-c", command)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	elapsed := time.Since(start)

	raw := strings.TrimSpace(buf.String())
	if len(raw) > 4000 {
		raw = raw[:4000] + "\n... (truncated)"
	}
	if err == nil {
		return cmdResult{Command: command, ExitCode: 0, Passed: true, Duration: elapsed, Summary: "exit 0", Output: raw}
	}
	code := 1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	summary := fmt.Sprintf("exit %d", code)
	if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
		summary = "timed out (30s)"
	} else if errors.Is(ctx.Err(), context.Canceled) {
		summary = "cancelled"
	}
	return cmdResult{Command: command, ExitCode: code, Passed: false, Duration: elapsed, Summary: summary, Output: raw}
}

func (w *workspace) changedFilesLocked() []string {
	seen := map[string]struct{}{}
	for rel := range w.touched {
		seen[rel] = struct{}{}
	}
	if w.tempCopy {
		for rel := range w.originals {
			seen[rel] = struct{}{}
		}
		_ = filepath.WalkDir(w.root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != w.root && skipDirName(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(w.root, path)
			if err == nil {
				seen[filepath.ToSlash(rel)] = struct{}{}
			}
			return nil
		})
	}
	var keys []string
	for k := range seen {
		if !w.allowTests && strings.HasSuffix(k, "_test.go") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (w *workspace) diffStats() (added, removed int) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	for _, rel := range w.changedFilesLocked() {
		orig := w.originals[rel]
		full, err := w.resolve(rel)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if len(b) > 512*1024 || bytes.ContainsRune(b[:min(len(b), 512)], 0) {
			continue
		}
		cur := string(b)
		if cur == orig {
			continue
		}
		a, r := lineDiffCount(orig, cur)
		added += a
		removed += r
	}
	return added, removed
}

func lineDiffCount(before, after string) (added, removed int) {
	if before == "" && after == "" {
		return 0, 0
	}
	var bLines, aLines []string
	if before != "" {
		bLines = strings.Split(before, "\n")
	}
	if after != "" {
		aLines = strings.Split(after, "\n")
	}
	counts := make(map[string]int, len(bLines))
	for _, l := range bLines {
		counts[l]++
	}
	for _, l := range aLines {
		if counts[l] > 0 {
			counts[l]--
		} else {
			added++
		}
	}
	for _, rem := range counts {
		removed += rem
	}
	return added, removed
}

// compactDiff returns a concise color-ready diff preview of modified and new files.
func (w *workspace) compactDiff(maxLines int) (string, int, int) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	var out []string
	totalAdd, totalRem := 0, 0
	for _, rel := range w.changedFilesLocked() {
		orig := w.originals[rel]
		existed := w.existed[rel]
		full, err := w.resolve(rel)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if len(b) > 512*1024 || bytes.ContainsRune(b[:min(len(b), 512)], 0) {
			continue
		}
		cur := string(b)
		if existed && cur == orig {
			continue
		}
		a, r := lineDiffCount(orig, cur)
		totalAdd += a
		totalRem += r

		if !existed {
			out = append(out, fmt.Sprintf("--- /dev/null  +++ b/%s  (new file, +%d)", rel, a))
		} else {
			out = append(out, fmt.Sprintf("--- a/%s  +++ b/%s  (+%d/-%d)", rel, rel, a, r))
		}

		var origLines, curLines []string
		if orig != "" {
			origLines = strings.Split(orig, "\n")
		}
		if cur != "" {
			curLines = strings.Split(cur, "\n")
		}
		origSet := map[string]int{}
		for _, l := range origLines {
			origSet[l]++
		}
		curSet := map[string]int{}
		for _, l := range curLines {
			curSet[l]++
		}

		shown := 0
		for _, l := range origLines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			if curSet[l] > 0 {
				curSet[l]--
			} else if shown < maxLines/2 {
				out = append(out, "- "+l)
				shown++
			}
		}
		for _, l := range curLines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			if origSet[l] > 0 {
				origSet[l]--
			} else if shown < maxLines {
				out = append(out, "+ "+l)
				shown++
			}
		}
		if a+r > shown {
			out = append(out, fmt.Sprintf("  ... (%d more changed lines)", (a+r)-shown))
		}
	}
	if len(out) == 0 {
		return "No file changes yet.", 0, 0
	}
	return strings.Join(out, "\n"), totalAdd, totalRem
}
