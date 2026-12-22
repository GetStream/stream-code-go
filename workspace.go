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
	"strings"
	"sync"
	"time"
)

// workspace wraps a target Go directory with safe path checks, *_test.go
// write protection, and diff tracking. In demo mode it works on a temp copy
// so repeated runs start from the same failing baseline.
type workspace struct {
	mu        sync.RWMutex
	root      string
	tempCopy  bool
	originals map[string]string
}

func openWorkspace(srcDir string, inPlace bool) (*workspace, error) {
	absSrc, err := filepath.Abs(srcDir)
	if err != nil {
		return nil, err
	}

	root := absSrc
	if !inPlace {
		tmp, err := os.MkdirTemp("", "stream-code-go-*")
		if err != nil {
			return nil, err
		}
		root = tmp
	}

	originals := map[string]string{}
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
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			if !inPlace {
				return os.MkdirAll(filepath.Join(root, rel), 0o755)
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !inPlace {
			if err := os.WriteFile(filepath.Join(root, rel), data, 0o644); err != nil {
				return err
			}
		}
		originals[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		if !inPlace {
			_ = os.RemoveAll(root)
		}
		return nil, err
	}
	return &workspace{root: root, tempCopy: !inPlace, originals: originals}, nil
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

func (w *workspace) listFiles() ([]string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	var out []string
	err := filepath.WalkDir(w.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(w.root, path)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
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

// readSnapshot returns the initial file contents before the coder modifies
// them, so parallel read-only reviewers inspect a consistent baseline.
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

func (w *workspace) writeFile(rel, content string) error {
	if strings.HasSuffix(rel, "_test.go") {
		return errors.New("modifying test files is forbidden; fix production code instead")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	full, err := w.resolve(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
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

func (w *workspace) diffStats() (added, removed int) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	for rel, orig := range w.originals {
		if strings.HasSuffix(rel, "_test.go") {
			continue
		}
		full, err := w.resolve(rel)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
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
	bLines := strings.Split(before, "\n")
	aLines := strings.Split(after, "\n")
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

// compactDiff returns a concise color-ready diff preview of modified production files.
func (w *workspace) compactDiff(maxLines int) (string, int, int) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	var out []string
	totalAdd, totalRem := 0, 0
	for rel, orig := range w.originals {
		if strings.HasSuffix(rel, "_test.go") {
			continue
		}
		full, err := w.resolve(rel)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		cur := string(b)
		if cur == orig {
			continue
		}
		a, r := lineDiffCount(orig, cur)
		totalAdd += a
		totalRem += r

		out = append(out, fmt.Sprintf("--- a/%s  +++ b/%s  (+%d/-%d)", rel, rel, a, r))

		origLines := strings.Split(orig, "\n")
		curLines := strings.Split(cur, "\n")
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
