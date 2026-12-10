package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/psfranchi/repolens/internal/model"
)

// maxEnumerated caps the commits one HEAD move lists; older ones are
// counted ("+N earlier commits not listed").
const maxEnumerated = 200

// Commit path lists are capped; a longer one fails the scan (stale) rather
// than being parsed partially.
var maxListBytes = maxStatusBytes

// HeadInfo says how HEAD moved between two polls and which commits it
// brought.
type HeadInfo struct {
	OID string // new HEAD
	// Kind is "" when HEAD moved forward (or got its first commits), else
	// model.HeadAmend, HeadRewrite or HeadReset.
	Kind     string
	Commits  []CommitInfo // new commits, oldest first, at most maxEnumerated
	More     int          // new commits older than those listed
	Replaced int          // rewrite: commits no longer on the branch; reset: commits gone back
	Prev     string       // amend: the replaced commit
}

// CommitInfo is one commit with the paths it changed (first parent).
type CommitInfo struct {
	LogRecord
	Files []string
}

// committedIn returns the full SHA of the newest new commit that changed
// path, if any did.
func (h *HeadInfo) committedIn(path string) (string, bool) {
	for i := len(h.Commits) - 1; i >= 0; i-- {
		if contains(h.Commits[i].Files, path) {
			return h.Commits[i].OID, true
		}
	}
	return "", false
}

// headInfo works out how HEAD moved from prev to oid on the same branch:
// forward (the commits in between, first-parent), an amend, a rewrite
// (rebase, reset and recommit) or a reset back to an ancestor.
func headInfo(ctx context.Context, dir string, guard []string, oid string, prev Snapshot) (*HeadInfo, error) {
	h := &HeadInfo{OID: oid}
	rng := oid
	if !prev.Unborn {
		fwd, err := isAncestor(ctx, dir, guard, prev.OID, oid)
		switch {
		case err != nil:
			if !missingCommit(ctx, dir, guard, prev.OID) {
				return nil, err // a timeout or other failure: retry next poll
			}
			// The previous HEAD is gone (gc'd, or a repository swapped):
			// nothing to compare with.
			h.Kind = model.HeadRewrite
			return h, nil
		case fwd:
			rng = prev.OID + ".." + oid
		default:
			return rewriteInfo(ctx, dir, guard, h, prev.OID)
		}
	}
	var err error
	h.Commits, h.More, err = listCommits(ctx, dir, guard, rng, maxEnumerated, true)
	return h, err
}

// rewriteInfo classifies a move to a commit prev is not an ancestor of.
func rewriteInfo(ctx context.Context, dir string, guard []string, h *HeadInfo, prev string) (*HeadInfo, error) {
	back, err := isAncestor(ctx, dir, guard, h.OID, prev)
	if err != nil {
		return nil, err
	}
	if back {
		h.Kind = model.HeadReset
		h.Replaced, err = countCommits(ctx, dir, guard, h.OID+".."+prev)
		return h, err
	}
	out, _, err := git(ctx, dir, guard, 1<<10, "merge-base", prev, h.OID)
	mb := strings.TrimSpace(string(out))
	if err != nil || mb == "" {
		h.Kind = model.HeadRewrite // unrelated histories: list nothing
		return h, nil
	}
	if h.Commits, h.More, err = listCommits(ctx, dir, guard, mb+".."+h.OID, maxEnumerated, true); err != nil {
		return nil, err
	}
	if h.Replaced, err = countCommits(ctx, dir, guard, mb+".."+prev); err != nil {
		return nil, err
	}
	h.Kind = model.HeadRewrite
	if h.Replaced == 1 && len(h.Commits) == 1 && h.More == 0 {
		// An amend keeps the parents: one commit replaced by a merge on
		// the same first parent is a rewrite.
		old, err := parents(ctx, dir, guard, prev)
		if err != nil {
			return nil, err
		}
		if slices.Equal(old, h.Commits[0].Parents) {
			h.Kind, h.Prev = model.HeadAmend, prev
		}
	}
	return h, nil
}

// parents lists a commit's parent OIDs.
func parents(ctx context.Context, dir string, guard []string, oid string) ([]string, error) {
	out, _, err := git(ctx, dir, guard, 1<<12, "log", "-1", "--format=%P", oid, "--")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// missingCommit reports whether git says oid names no commit in the
// repository (as opposed to failing for another reason).
func missingCommit(ctx context.Context, dir string, guard []string, oid string) bool {
	if ctx.Err() != nil {
		return false
	}
	_, _, err := git(ctx, dir, guard, 1<<10, "cat-file", "-e", oid+"^{commit}")
	code := exitCode(err)
	return err != nil && ctx.Err() == nil && (code == 1 || code == 128)
}

// isAncestor reports whether a is an ancestor of b; an error means git
// could not tell (an object is missing).
func isAncestor(ctx context.Context, dir string, guard []string, a, b string) (bool, error) {
	_, _, err := git(ctx, dir, guard, 1<<10, "merge-base", "--is-ancestor", a, b)
	switch code := exitCode(err); {
	case err == nil:
		return true, nil
	case code == 1:
		return false, nil
	}
	return false, err
}

// listCommits lists the newest n commits of rng, oldest first, with the
// paths each changed, and how many older ones rng has beyond them.
func listCommits(ctx context.Context, dir string, guard []string, rng string, n int, firstParent bool) ([]CommitInfo, int, error) {
	return listRevs(ctx, dir, guard, []string{rng}, n, firstParent)
}

// listRevs is listCommits for a revision list ("HEAD", "^<oid>" ...).
// Revisions git does not know are ignored.
func listRevs(ctx context.Context, dir string, guard []string, revs []string, n int, firstParent bool) ([]CommitInfo, int, error) {
	args := []string{"log", "-z", headFormat, fmt.Sprintf("--max-count=%d", n)}
	if firstParent {
		args = append(args, "--first-parent")
	}
	out, truncated, err := git(ctx, dir, guard, maxListBytes, append(append(args, "--ignore-missing"), append(revs, "--")...)...)
	if err != nil {
		return nil, 0, err
	}
	if truncated {
		return nil, 0, errors.New("log: commit metadata over the limit")
	}
	recs, err := ParseLogRecords(out)
	if err != nil {
		return nil, 0, err
	}
	files, err := changedFiles(ctx, dir, guard, revs, n, firstParent)
	if err != nil {
		return nil, 0, err
	}
	cs := make([]CommitInfo, len(recs))
	for i, r := range recs {
		r.AuthorTime = r.AuthorTime.Local()
		cs[len(recs)-1-i] = CommitInfo{LogRecord: r, Files: files[r.OID]}
	}
	more := 0
	if len(recs) == n {
		total, err := countRevs(ctx, dir, guard, revs, firstParentArg(firstParent)...)
		if err != nil {
			return nil, 0, err
		}
		more = total - n
	}
	return cs, more, nil
}

func firstParentArg(on bool) []string {
	if on {
		return []string{"--first-parent"}
	}
	return nil
}

// changedFiles maps each of rng's newest n commits to the paths it
// changed (against its first parent; a root commit lists all its files).
// Renames are listed as their two paths (--no-renames): a rename source
// that leaves status was committed too.
//
// With -z each commit is "\x00\x01<sha>\x00" (the format's leading NUL
// makes an empty field, which no path can be), then "\n<path>\x00" for the
// first path and "<path>\x00" for the rest. Headers and paths are told apart
// by position, never by content.
func changedFiles(ctx context.Context, dir string, guard []string, revs []string, n int, firstParent bool) (map[string][]string, error) {
	args := []string{"log", "-z", "--name-only", "--no-renames", "--root", "--format=%x00%x01%H", "--diff-merges=first-parent",
		fmt.Sprintf("--max-count=%d", n), "--ignore-missing"}
	args = append(args, firstParentArg(firstParent)...)
	out, truncated, err := git(ctx, dir, guard, maxListBytes, append(args, append(revs, "--")...)...)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, errors.New("log: commit file lists over the limit")
	}
	return parseChangedFiles(strings.Split(string(out), "\x00")), nil
}

func parseChangedFiles(fields []string) map[string][]string {
	files := map[string][]string{}
	sha, first := "", false
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			if i+1 < len(fields) && strings.HasPrefix(fields[i+1], "\x01") {
				sha, first = fields[i+1][1:], true
				i++
			}
			continue
		}
		if first {
			f, first = strings.TrimPrefix(f, "\n"), false
		}
		if sha != "" && f != "" {
			files[sha] = append(files[sha], f)
		}
	}
	return files
}

func countCommits(ctx context.Context, dir string, guard []string, rng string, extra ...string) (int, error) {
	return countRevs(ctx, dir, guard, []string{rng}, extra...)
}

func countRevs(ctx context.Context, dir string, guard []string, revs []string, extra ...string) (int, error) {
	args := append([]string{"rev-list", "--count", "--ignore-missing"}, extra...)
	out, _, err := git(ctx, dir, guard, 1<<10, append(args, append(revs, "--")...)...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// backfill lists the newest n commits of HEAD for a checkout enrolled for
// the first time, leaving out those the known HEADs (other worktrees of the
// repository) already reach: a linked worktree lists only its own commits.
// A known HEAD git no longer has is ignored.
func backfill(ctx context.Context, dir string, guard []string, n int, known []string) ([]CommitInfo, error) {
	if n <= 0 {
		return nil, nil
	}
	revs := []string{"HEAD"}
	for _, oid := range known {
		revs = append(revs, "^"+oid)
	}
	cs, _, err := listRevs(ctx, dir, guard, revs, n, false)
	return cs, err
}
