package gitsrc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psfranchi/repolens/internal/model"
)

// frozenDiff diffs two contents with `git diff --no-index` in a private
// temporary directory (0700, removed afterwards) under tmp (the data
// directory in the command, so stored bytes never land in a shared $TMPDIR;
// empty means os.TempDir). GIT_CEILING_DIRECTORIES
// stops repository discovery at the directory, so no repository's config
// applies; the call goes through the hardened runner and ClassifyDiff like
// every other diff. The output only depends on a and b.
func frozenDiff(ctx context.Context, tmp string, a, b []byte) model.Diff {
	dir, err := os.MkdirTemp(tmp, "repolens-diff-")
	if err != nil {
		return model.Diff{Unavailable: "diff failed: " + err.Error()}
	}
	defer os.RemoveAll(dir)
	for name, data := range map[string][]byte{"a": a, "b": b} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return model.Diff{Unavailable: "diff failed: " + err.Error()}
		}
	}
	// No global or system config either, and the options that config could
	// change spelled out: the same two contents always give the same hunks.
	call := gitCall{dir: dir, limit: maxDiffBytes, env: []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}}
	out, truncated, err := runGit(ctx, call, "diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv",
		"--submodule=short", "--unified=3", "--diff-algorithm=myers", "--indent-heuristic", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/", "--", "a", "b")
	if err != nil && exitCode(err) != 1 {
		return model.Diff{Unavailable: "diff failed: " + err.Error()}
	}
	return ClassifyDiff(out, truncated, int64(len(b)))
}

// frozen diffs a version from its stored content. ok is false when the
// content the side needs was not stored.
func (c *Collector) frozen(ctx context.Context, req model.DiffRequest, v StoredVersion) (model.Diff, bool) {
	var a, b []byte
	var ok bool
	switch req.Side {
	case model.SideUnstaged:
		if a, ok = c.indexSide(ctx, v); !ok {
			return model.Diff{}, false
		}
		b, ok = c.workSide(ctx, v)
	case model.SideUntracked:
		b, ok = c.workSide(ctx, v)
	case model.SideStaged:
		if b, ok = c.indexSide(ctx, v); !ok {
			return model.Diff{}, false
		}
		var gone string
		if a, gone = c.headSide(ctx, req.Worktree, v); gone != "" {
			return model.Diff{Unavailable: gone}, true
		}
	case model.SidePrior:
		base, found, err := c.journal.Snapshot(ctx, req.Base)
		if err != nil || !found {
			return model.Diff{}, false
		}
		if a, ok = c.workSide(ctx, base); !ok {
			return model.Diff{}, false
		}
		b, ok = c.workSide(ctx, v)
	}
	if !ok {
		return model.Diff{}, false
	}
	d := frozenDiff(ctx, c.opt.TempDir, a, b)
	at := v.ObservedAt.Local().Format("15:04")
	d.Tag = "frozen " + at
	switch {
	case v.State == model.Resolved && v.X == '?':
		d.Tag = "deleted · last observed " + at
	case req.Side == model.SideUnstaged && workAbsent(v):
		d.Tag += " · deleted"
	}
	if d.Unavailable != "" {
		d.Size = v.Size
	}
	return d, true
}

func workAbsent(v StoredVersion) bool {
	return v.Snapshot == SnapAbsent || (v.Y == 'D' && !v.Untracked)
}

// workSide is the version's stored working file (empty when it had none).
func (c *Collector) workSide(ctx context.Context, v StoredVersion) ([]byte, bool) {
	if workAbsent(v) {
		return []byte{}, true
	}
	if v.WorkHash == "" {
		return nil, false
	}
	data, err := c.journal.Blob(ctx, v.WorkHash)
	return data, err == nil
}

// indexSide is the version's stored index blob (empty when the index had
// none at the path).
func (c *Collector) indexSide(ctx context.Context, v StoredVersion) ([]byte, bool) {
	if !hasBlob(v.IndexOID) {
		return []byte{}, true
	}
	if v.IndexHash == "" {
		return nil, false
	}
	data, err := c.journal.Blob(ctx, v.IndexHash)
	return data, err == nil
}

// headSide reads the version's HEAD blob from the repository; gone names
// why it cannot (the object was pruned, the checkout is gone).
func (c *Collector) headSide(ctx context.Context, worktree string, v StoredVersion) (data []byte, gone string) {
	if !hasBlob(v.HeadOID) {
		return []byte{}, ""
	}
	c.mu.Lock()
	lc, ok := c.live[worktree]
	c.mu.Unlock()
	if !ok {
		return nil, "base object unavailable: worktree no longer monitored"
	}
	g, err := readGuard(ctx, lc.path)
	if err != nil {
		return nil, "diff failed: " + err.Error()
	}
	blobs := catBlobs(ctx, lc.path, g.args, []string{v.HeadOID}, max(c.policy.MaxFileBytes, maxDiffBytes))
	data, ok = blobs[v.HeadOID]
	if !ok {
		return nil, "base object gone (" + short(v.HeadOID) + ")"
	}
	return data, ""
}

// notStored says why a version has no stored content to diff.
func (c *Collector) notStored(v *StoredVersion) string {
	if v == nil {
		return "no snapshot stored"
	}
	switch v.Snapshot {
	case SnapExcluded:
		_, pattern := c.policy.Classify(v.Path, 0, nil)
		if pattern == "" {
			return "excluded: sensitive path"
		}
		return fmt.Sprintf("excluded: sensitive path (%s)", pattern)
	case SnapBinary:
		return "binary file"
	case SnapTooLarge:
		return "over the " + sizeLabel(c.policy.MaxFileBytes) + " snapshot limit"
	case SnapEvicted:
		return "evicted (storage budget)"
	}
	return "no snapshot stored"
}

// sizeLabel is a byte count for a message: "1 MB", "512 KB".
func sizeLabel(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
