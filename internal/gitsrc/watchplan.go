package gitsrc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// InotifyBudget reads a positive watch limit and allocates a fraction of it.
func InotifyBudget(procPath string, fraction float64) (int, error) {
	data, err := os.ReadFile(procPath)
	if err != nil {
		return 0, err
	}
	limit, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("parse watch limit in %s: %w", procPath, err)
	}
	if limit <= 0 {
		return 0, fmt.Errorf("watch limit in %s must be positive", procPath)
	}
	return max(1, int(float64(limit)*fraction)), nil
}

// DefaultWatchBudget uses a quarter of the system limit when available.
func DefaultWatchBudget() int {
	budget, err := InotifyBudget("/proc/sys/fs/inotify/max_user_watches", 0.25)
	if err != nil {
		return 8192
	}
	return budget
}

// ParseIgnoredDirs extracts ignored directory paths from porcelain v2 -z status.
func ParseIgnoredDirs(b []byte) ([]string, error) {
	var dirs []string
	for len(b) > 0 {
		record, rest, found := bytes.Cut(b, []byte{0})
		if !found {
			return nil, fmt.Errorf("git status record: %w", io.ErrUnexpectedEOF)
		}
		b = rest
		switch {
		case bytes.HasPrefix(record, []byte("2 ")):
			// The original path is a separate NUL-terminated field.
			original, rest, found := bytes.Cut(b, []byte{0})
			if !found || len(original) == 0 {
				return nil, fmt.Errorf("git status rename source: %w", io.ErrUnexpectedEOF)
			}
			b = rest
		case bytes.HasPrefix(record, []byte("! ")) && len(record) > 3 && record[len(record)-1] == '/':
			dirs = append(dirs, string(record[2:len(record)-1]))
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}

// WatchPlan lists absolute watch paths and root-relative pruned directories.
type WatchPlan struct {
	Dirs    []string
	Skipped []string
}

// PlanWatches walks root in lexical order. It returns ok=false when another
// eligible directory would exceed the budget, or when the walk fails.
func PlanWatches(root string, ignored []string, budget int) (WatchPlan, bool, error) {
	return PlanWatchesContext(context.Background(), root, ignored, budget)
}

// PlanWatchesContext is PlanWatches that stops when ctx ends.
func PlanWatchesContext(ctx context.Context, root string, ignored []string, budget int) (WatchPlan, bool, error) {
	var plan WatchPlan
	root, err := filepath.Abs(root)
	if err != nil {
		return plan, false, err
	}

	ignoredDirs := make(map[string]struct{}, len(ignored))
	for _, path := range ignored {
		ignoredDirs[filepath.Clean(filepath.FromSlash(path))] = struct{}{}
	}

	exceeded := false
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		if path != root {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			// Skipping an ignored directory also skips all its descendants.
			if _, ignored := ignoredDirs[rel]; ignored {
				plan.Skipped = append(plan.Skipped, rel)
				return filepath.SkipDir
			}
			_, err = os.Lstat(filepath.Join(path, ".git"))
			if err == nil {
				plan.Skipped = append(plan.Skipped, rel)
				return filepath.SkipDir
			}
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}

		if len(plan.Dirs) >= budget {
			exceeded = true
			return filepath.SkipAll
		}
		plan.Dirs = append(plan.Dirs, path)
		return nil
	})
	if err != nil {
		return plan, false, err
	}
	return plan, !exceeded, nil
}
