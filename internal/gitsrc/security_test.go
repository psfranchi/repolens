package gitsrc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/model"
)

// Regression tests for the trust boundary: a checkout's own configuration
// (including a submodule's, and config that only becomes active later) must
// never run a program.

// noMarker fails the test when the hook script ran.
func noMarker(t *testing.T, marker string) {
	t.Helper()
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("repository config ran a program:\n%s", b)
	}
}

// appendFile appends text to the file at path.
func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// TestSubmoduleConfigNeverRuns: with the parent asking for full submodule
// diffs, no diff side may run git inside a submodule whose own config names
// an external diff program.
func TestSubmoduleConfigNeverRuns(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	marker := filepath.Join(root, "marker")
	hook := hookScript(t, root, marker)
	sub := committedRepo(t, map[string]string{"f.txt": "one\n"})
	dir := filepath.Join(root, "parent")
	gitT(t, root, "init", "-q", dir)
	write(t, dir, "a.txt", "a\n")
	gitT(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	gitT(t, dir, "commit", "-qam", "init")
	head := strings.TrimSpace(gitT(t, dir, "rev-parse", "--short=7", "HEAD"))
	sm := filepath.Join(dir, "sub")
	// Staged: the gitlink moves to a new submodule commit; unstaged: it
	// moves again.
	write(t, sm, "f.txt", "two\n")
	gitT(t, sm, "commit", "-qam", "two")
	gitT(t, dir, "add", "sub")
	write(t, sm, "f.txt", "three\n")
	gitT(t, sm, "commit", "-qam", "three")
	// From here on the test's own git calls would run the hook.
	gitT(t, dir, "config", "diff.submodule", "diff")
	appendFile(t, filepath.Join(dir, ".git", "modules", "sub", "config"), "[diff]\n\texternal = "+hook+"\n")

	m := newManual(t, dir)
	for _, req := range []model.DiffRequest{
		{Path: "sub", Side: model.SideUnstaged, VersionSeq: 1},
		{Path: "sub", Side: model.SideStaged, VersionSeq: 1},
		{Path: "sub", Side: model.SideCommit, Commit: head},
	} {
		req.Worktree = m.id
		if d := m.c.LoadDiff(context.Background(), req); d.Unavailable != "" || len(d.Hunks) == 0 {
			t.Errorf("diff %v = %+v", req.Side, d)
		}
	}
	m.poll(t)
	noMarker(t, marker)
}
