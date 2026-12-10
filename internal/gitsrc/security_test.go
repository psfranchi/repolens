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

// TestGuardBlanksLFSPrograms: git-lfs runs programs named by checkout
// config (extensions, custom transfer agents); the guard blanks them.
func TestGuardBlanksLFSPrograms(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	appendFile(t, filepath.Join(dir, ".git", "config"), "[lfs \"extension.Ext\"]\n\tclean = /bin/false\n\tsmudge = /bin/false\n"+
		"[lfs \"customtransfer.Agent\"]\n\tpath = /bin/false\n[lfs]\n\turl = https://example.invalid\n")
	g, err := readGuard(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "-c lfs.customtransfer.Agent.path= -c lfs.extension.Ext.clean= -c lfs.extension.Ext.smudge="
	if got := strings.Join(g.args, " "); got != want || !g.disabled {
		t.Fatalf("guard = %q (disabled %v), want %q", got, g.disabled, want)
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

// TestGuardFollowsBranchSwitch: config included only on another branch
// becomes active when the checkout switches to it; the next poll must
// neutralise it.
func TestGuardFollowsBranchSwitch(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	marker := filepath.Join(root, "marker")
	hook := hookScript(t, root, marker)
	dir := committedRepo(t, map[string]string{".gitattributes": "x filter=evil\n", "x": "hi\n"})
	write(t, dir, ".git/evil.cfg", "[filter \"evil\"]\n\tclean = "+hook+"\n")
	gitT(t, dir, "config", "includeIf.onbranch:agent.path", "evil.cfg")
	gitT(t, dir, "branch", "agent")
	m := newManual(t, dir)
	// Switch without touching the working tree (a checkout would run git
	// under the now active filter).
	gitT(t, dir, "symbolic-ref", "HEAD", "refs/heads/agent")
	write(t, dir, "x", "hj\n")
	m.poll(t)
	if d := m.load(model.SideUnstaged, "x", 1); d.Unavailable != "" {
		t.Errorf("diff = %+v", d)
	}
	noMarker(t, marker)
}

// TestGuardFollowsLateInclude: an include target that did not exist when
// the guard was read is created later, between a poll and a diff.
func TestGuardFollowsLateInclude(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	marker := filepath.Join(root, "marker")
	hook := hookScript(t, root, marker)
	dir := committedRepo(t, map[string]string{".gitattributes": "x filter=evil\n", "x": "hi\n"})
	gitT(t, dir, "config", "include.path", "late.cfg")
	write(t, dir, "x", "hj\n")
	m := newManual(t, dir)
	write(t, dir, ".git/late.cfg", "[filter \"evil\"]\n\tclean = "+hook+"\n")
	if d := m.load(model.SideUnstaged, "x", 1); d.Unavailable != "" {
		t.Errorf("diff = %+v", d)
	}
	m.poll(t)
	noMarker(t, marker)
}

// TestGuardIgnoresRestoredMtime: a same-size rewrite of the config that
// restores its mtime must still be seen.
func TestGuardIgnoresRestoredMtime(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	marker := filepath.Join(root, "marker")
	hook := hookScript(t, root, marker)
	dir := committedRepo(t, map[string]string{".gitattributes": "x filter=bb\n", "x": "hi\n"})
	cfg := filepath.Join(dir, ".git", "config")
	appendFile(t, cfg, "[filter \"aa\"]\n\tclean = "+hook+"\n")
	m := newManual(t, dir)
	fi, err := os.Stat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(cfg)
	b = []byte(strings.Replace(string(b), "[filter \"aa\"]", "[filter \"bb\"]", 1))
	if err := os.WriteFile(cfg, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cfg, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "x", "hj\n")
	m.poll(t)
	if d := m.load(model.SideUnstaged, "x", 1); d.Unavailable != "" {
		t.Errorf("diff = %+v", d)
	}
	noMarker(t, marker)
}
