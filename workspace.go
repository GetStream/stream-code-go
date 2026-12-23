package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

const (
	maxWorkspaceFiles   = 2000
	maxInspectFileBytes = 512 * 1024
	maxCommandOutBytes  = 64 * 1024
	maxTestOutRunes     = 3500
	maxCommandOutRunes  = 4000
	maxSearchLineRunes  = 180
)

// workspace wraps a target directory with symlink-safe path checks, diff
// tracking, search, surgical edits, and bounded command execution.
// In sandbox/demo mode (!inPlace) it works on a temp copy and protects
// *_test.go files so repeated demo runs start clean.
type workspace struct {
	mu         sync.RWMutex
	sourceRoot string
	root       string
	realRoot   string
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

// limitedBuffer caps captured subprocess output so a runaway command cannot
// exhaust memory before its timeout fires.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + "\n... (output truncated)"
	}
	return b.buf.String()
}

func skipDirName(name string) bool {
	switch name {
	case "vendor", "node_modules", "dist", "build", "target", "__pycache__":
		return true
	default:
		return strings.HasPrefix(name, ".")
	}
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
		realRoot, err := filepath.EvalSymlinks(absSrc)
		if err != nil {
			realRoot = absSrc
		}
		// In-place mode starts instantly even in large repositories; files are
		// snapshotted lazily right before the first edit for accurate /diff output.
		return &workspace{
			sourceRoot: absSrc,
			root:       absSrc,
			realRoot:   realRoot,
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
		// Skip symlinks, sockets, and other non-regular files when staging a sandbox copy.
		if !d.Type().IsRegular() {
			return nil
		}
		finfo, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		perm := finfo.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		if err := os.WriteFile(filepath.Join(tmp, rel), data, perm); err != nil {
			return err
		}
		if finfo.Size() <= maxInspectFileBytes && !isBinaryBytes(data) {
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
	realRoot, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		realRoot = tmp
	}
	return &workspace{
		sourceRoot: absSrc,
		root:       tmp,
		realRoot:   realRoot,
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

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolve validates that rel stays inside the workspace root both lexically
// and after resolving symlinks on the deepest existing path ancestor.
func (w *workspace) resolve(rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", errors.New("path cannot be empty")
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	full := filepath.Join(w.root, clean)
	if !isWithinRoot(w.root, full) {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}

	// Walk up to the deepest existing ancestor and ensure symlinks cannot
	// redirect reads or writes outside realRoot.
	probe := full
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			if !isWithinRoot(w.realRoot, resolved) {
				return "", fmt.Errorf("path %q escapes workspace via symlink", rel)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("resolve %q: %w", rel, err)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	return full, nil
}

func (w *workspace) checkWritable(rel string) error {
	if !w.allowTests && strings.HasSuffix(rel, "_test.go") {
		return errors.New("modifying test files is disabled in sandbox/demo mode (run without -demo/-sandbox to edit tests)")
	}
	return nil
}

func isBinaryBytes(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 512)], 0) >= 0
}

func readBoundedTextFile(full string) (string, error) {
	f, err := os.Open(full)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("path is a directory")
	}

	data, err := io.ReadAll(io.LimitReader(f, maxInspectFileBytes+1))
	if err != nil {
		return "", err
	}
	if isBinaryBytes(data) {
		return "", errors.New("binary file cannot be read as text")
	}
	if len(data) > maxInspectFileBytes {
		return string(data[:maxInspectFileBytes]) + "\n... (file truncated at 512 KiB)", nil
	}
	return string(data), nil
}

func (w *workspace) listFiles() ([]string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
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
		if len(out) >= maxWorkspaceFiles {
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
	return readBoundedTextFile(full)
}

// readSnapshot returns the initial file contents before edits so parallel
// read-only reviewers inspect a consistent baseline.
func (w *workspace) readSnapshot(rel string) (string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	full, err := w.resolve(rel)
	if err != nil {
		return "", err
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if orig, ok := w.originals[clean]; ok {
		return orig, nil
	}
	return readBoundedTextFile(full)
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
		if !d.Type().IsRegular() {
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
		if err != nil || info.Size() > maxInspectFileBytes {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || isBinaryBytes(data) {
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
				txt := truncateStr(strings.TrimSpace(line), maxSearchLineRunes)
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

func existingFilePerm(full string) fs.FileMode {
	if info, err := os.Stat(full); err == nil {
		if perm := info.Mode().Perm(); perm != 0 {
			return perm
		}
	}
	return 0o644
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
	if err := os.WriteFile(full, []byte(updated), existingFilePerm(full)); err != nil {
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
		if errors.Is(err, os.ErrNotExist) {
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
	return os.WriteFile(full, []byte(content), existingFilePerm(full))
}

func buildDiffPreviewLines(before, after string, maxLines int) []string {
	add, rem := lineDiffCount(before, after)
	out := []string{fmt.Sprintf("Changes: +%d/-%d lines", add, rem)}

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
	configureCommand(cmd)

	buf := &limitedBuffer{limit: maxCommandOutBytes}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	elapsed := time.Since(start)

	raw := truncateRunes(strings.TrimSpace(buf.String()), maxTestOutRunes, "\n... (truncated)")
	if err == nil {
		return testResult{Passed: true, Duration: elapsed, Summary: "PASS", Output: raw}
	}
	summary := "FAIL"
	if errors.Is(testCtx.Err(), context.DeadlineExceeded) {
		summary = "TIMEOUT"
	} else if errors.Is(ctx.Err(), context.Canceled) {
		summary = "CANCELLED"
	} else if strings.Contains(raw, "WARNING: DATA RACE") {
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
	configureCommand(cmd)

	buf := &limitedBuffer{limit: maxCommandOutBytes}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	elapsed := time.Since(start)

	raw := truncateRunes(strings.TrimSpace(buf.String()), maxCommandOutRunes, "\n... (truncated)")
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

func truncateRunes(s string, maxRunes int, suffix string) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + suffix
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
		if len(b) > maxInspectFileBytes || isBinaryBytes(b) {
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
		if len(b) > maxInspectFileBytes || isBinaryBytes(b) {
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
