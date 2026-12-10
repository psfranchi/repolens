package gitsrc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// hookScript writes a script that appends its arguments to marker and
// passes stdin through (a working clean filter / textconv).
func hookScript(t *testing.T, dir, marker string) string {
	t.Helper()
	p := filepath.Join(dir, "hook.sh")
	body := "#!/bin/sh\necho \"$0 $*\" >> '" + marker + "'\ncat\n"
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRepoConfigNeverRunsPrograms points every program-running key of a
// checkout's own config at a marker script, then polls and loads diffs on
// all sides: the script must never run.
func TestRepoConfigNeverRunsPrograms(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	dir := filepath.Join(root, "evil")
	marker := filepath.Join(root, "marker")
	hook := hookScript(t, root, marker)
	gitT(t, root, "init", "-q", dir)
	write(t, dir, ".gitattributes", "*.txt filter=evil diff=evil\n")
	write(t, dir, "a.txt", "one\n")
	write(t, dir, "s.txt", "staged\n")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "init")
	head := strings.TrimSpace(gitT(t, dir, "rev-parse", "--short=7", "HEAD"))
	write(t, dir, "s.txt", "staged\nmore\n")
	gitT(t, dir, "add", "s.txt")
	// From here on the test's own git calls would run the hooks: only the
	// collector touches the repository.
	cfg := "[core]\n\tfsmonitor = " + hook + "\n[filter \"evil\"]\n\tclean = " + hook + "\n\tsmudge = " + hook +
		"\n\tprocess = " + hook + "\n\trequired = true\n[diff \"evil\"]\n\ttextconv = " + hook + "\n\tcommand = " + hook +
		"\n[diff]\n\texternal = " + hook + "\n[log]\n\tshowSignature = true\n[gpg]\n\tprogram = " + hook + "\n"
	f, err := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(cfg); err != nil {
		t.Fatal(err)
	}
	f.Close()
	write(t, dir, "a.txt", "one\ntwo\n")
	write(t, dir, "u.txt", "new\n")

	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	l := &live{t: t, st: model.NewState(), msg: make(chan any, 64)}
	l.c = New(repos, 20*time.Millisecond, func(_ context.Context, m any) { l.msg <- m })
	ups, err := l.c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range ups {
		l.st.ApplyUpdate(u)
	}
	id := WorktreeID("evil", dir)
	l.c.Start(context.Background())
	time.Sleep(100 * time.Millisecond) // a few polls
	write(t, dir, "a.txt", "one\ntwo\nthree\n")
	l.waitFor("edit", func() bool { v := l.latest(id, "a.txt"); return v.Seq >= 2 })
	for _, req := range []model.DiffRequest{
		{Path: "a.txt", Side: model.SideUnstaged, VersionSeq: l.latest(id, "a.txt").Seq},
		{Path: "s.txt", Side: model.SideStaged, VersionSeq: 1},
		{Path: "u.txt", Side: model.SideUntracked, VersionSeq: 1},
		{Path: "a.txt", Side: model.SideCommit, Commit: head},
	} {
		req.Worktree = id
		if d := l.diff(req); d.Unavailable != "" || len(d.Hunks) == 0 {
			t.Errorf("diff %v %s = %+v", req.Side, req.Path, d)
		}
	}
	l.c.Close()

	w, _ := l.st.Worktree(id)
	if !w.HelpersDisabled || w.Err != "" {
		t.Errorf("worktree = %+v", w)
	}
	var got []string
	for _, f := range w.Status {
		got = append(got, string([]byte{f.X, f.Y})+" "+f.Path)
	}
	if strings.Join(got, "|") != ".M a.txt|M. s.txt|?? u.txt" {
		t.Errorf("status = %v", got)
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("repository config ran a program:\n%s", b)
	}

	// The setup is live: plain git runs the hook.
	exec.Command("git", "-C", dir, "status").Run()
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("plain git status did not run the hook; the test proves nothing")
	}
}

// TestGuardRereadsChangedConfig: a filter added after the guard was built
// makes it stale; the new guard neutralises it.
func TestGuardRereadsChangedConfig(t *testing.T) {
	liveEnv(t)
	dir := filepath.Join(t.TempDir(), "r")
	gitT(t, filepath.Dir(dir), "init", "-q", dir)
	g, err := readGuard(context.Background(), dir)
	if err != nil || g.disabled || len(g.args) != 0 || g.stale() {
		t.Fatalf("clean guard = %+v, %v", g, err)
	}
	time.Sleep(10 * time.Millisecond) // distinct mtime
	f, err := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[filter \"Lfs.x\"]\n\tprocess = /bin/false\n")
	f.Close()
	if !g.stale() {
		t.Fatal("guard not stale after config change")
	}
	if g, err = readGuard(context.Background(), dir); err != nil || !g.disabled ||
		!strings.Contains(strings.Join(g.args, " "), "filter.Lfs.x.process=") {
		t.Fatalf("guard = %+v, %v", g, err)
	}
}
