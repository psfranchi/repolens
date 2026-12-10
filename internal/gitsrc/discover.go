package gitsrc

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// discoverTimeout bounds each git call made while registering a path.
const discoverTimeout = 10 * time.Second

// Repo is one registered repository: all checkouts sharing a git common dir.
type Repo struct {
	Name      string // project name shown in the UI
	CommonDir string // absolute git common dir
	Dir       string // a checkout to run repository-wide commands in
}

// Discover resolves registered paths to repositories. Paths inside the same
// repository (main or linked worktrees) become one Repo. A path that is not
// inside a Git checkout is an error.
func Discover(ctx context.Context, paths []string) ([]Repo, error) {
	var repos []Repo
	seen := map[string]bool{}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, discoverTimeout)
		out, _, err := git(cctx, abs, nil, 1<<16, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel")
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%s: not a git checkout: %v", p, err)
		}
		lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
		if len(lines) != 2 {
			return nil, fmt.Errorf("%s: unexpected rev-parse output %q", p, out)
		}
		common := filepath.Clean(lines[0])
		if seen[common] {
			continue
		}
		seen[common] = true
		r := Repo{CommonDir: common, Dir: lines[1]}
		if r.Name, err = r.mainName(ctx); err != nil {
			return nil, fmt.Errorf("%s: %v", p, err)
		}
		repos = append(repos, r)
	}
	disambiguate(repos)
	return repos, nil
}

// mainName is the base name of the repository's main (first non-bare)
// worktree.
func (r Repo) mainName(ctx context.Context) (string, error) {
	entries, err := r.list(ctx)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.Bare {
			return filepath.Base(e.Path), nil
		}
	}
	return filepath.Base(r.Dir), nil
}

// disambiguate appends the parent directory to duplicate names: "api (work)".
func disambiguate(repos []Repo) {
	count := map[string]int{}
	for _, r := range repos {
		count[r.Name]++
	}
	for i := range repos {
		if count[repos[i].Name] > 1 {
			parent := filepath.Base(filepath.Dir(repos[i].Dir))
			repos[i].Name = fmt.Sprintf("%s (%s)", repos[i].Name, parent)
		}
	}
}

func (r Repo) list(ctx context.Context) ([]WorktreeEntry, error) {
	cctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	out, _, err := git(cctx, r.Dir, nil, maxStatusBytes, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	return ParseWorktrees(out)
}

// WorktreeID is the stable ID of a checkout: it survives branch switches.
func WorktreeID(project, path string) string { return project + "@" + path }

// Worktrees lists the repository's checkouts as model worktrees (identity
// only; status comes from polling). Bare entries are skipped; the first
// non-bare entry is the main worktree, the rest are linked. A prunable entry
// (its directory is gone) carries Err "worktree missing".
func (r Repo) Worktrees(ctx context.Context) ([]model.Worktree, error) {
	entries, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	var out []model.Worktree
	for _, e := range entries {
		if e.Bare {
			continue
		}
		w := model.Worktree{
			ID: WorktreeID(r.Name, e.Path), Project: r.Name, Path: e.Path, Linked: len(out) > 0,
			Branch: e.Branch, Head: short(e.HEAD), Detached: e.Detached, Unborn: e.HEAD == "",
		}
		if e.Detached {
			w.Branch = "(detached)"
		}
		if e.Prunable {
			w.Err, w.Stale = "worktree missing", true
		}
		out = append(out, w)
	}
	return out, nil
}

// short abbreviates a full SHA to the 7 characters shown everywhere.
func short(oid string) string {
	if len(oid) > 7 {
		return oid[:7]
	}
	return oid
}
