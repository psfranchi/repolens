package gitsrc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// liveEnv isolates git from the user's configuration and pins identity.
func liveEnv(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.invalid",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.invalid",
	} {
		t.Setenv(k, v)
	}
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "init.defaultBranch=main", "-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lines(n int, tag string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d%s\n", i, tag)
	}
	return b.String()
}

// live is a running collector feeding a model.State.
type live struct {
	t   *testing.T
	c   *Collector
	st  *model.State
	msg chan any
}

// sendTo is a context-aware delivery into a test channel.
func sendTo(ctx context.Context, ch chan any, m any) {
	select {
	case ch <- m:
	case <-ctx.Done():
	}
}

func (l *live) waitFor(what string, ok func() bool) {
	l.t.Helper()
	deadline := time.After(10 * time.Second)
	for !ok() {
		select {
		case m := <-l.msg:
			l.st.ApplyUpdate(m.(model.Update))
		case <-deadline:
			l.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// matchesGit compares a worktree header with an independent git query
// (porcelain v1 status, rev-parse, branch --show-current).
func (l *live) matchesGit(id, dir string) bool {
	w, ok := l.st.Worktree(id)
	if !ok || w.Err != "" {
		return false
	}
	var want []string
	for _, rec := range splitV1(gitT(l.t, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")) {
		want = append(want, rec)
	}
	var got []string
	for _, f := range w.Status {
		got = append(got, fmt.Sprintf("%c%c %s", f.X, f.Y, f.Path))
	}
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(want, "|") != strings.Join(got, "|") {
		return false
	}
	head := strings.TrimSpace(runOK(dir, "rev-parse", "--short=7", "HEAD"))
	branch := strings.TrimSpace(gitT(l.t, dir, "branch", "--show-current"))
	detached := branch == "" && head != ""
	if detached {
		branch = "(detached)"
	}
	return w.Head == head && w.Branch == branch && w.Detached == detached && w.Unborn == (head == "")
}

// runOK returns git's stdout, or "" when it fails (rev-parse HEAD on an
// unborn branch).
func runOK(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// splitV1 turns porcelain v1 -z records into "XY path" with '.' for blanks.
func splitV1(out string) []string {
	var recs []string
	fields := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		x, y := f[0], f[1]
		if x == ' ' {
			x = '.'
		}
		if y == ' ' {
			y = '.'
		}
		recs = append(recs, fmt.Sprintf("%c%c %s", x, y, f[3:]))
		if f[0] == 'R' || f[0] == 'C' {
			i++ // rename source
		}
	}
	return recs
}

func (l *live) latest(id, path string) model.FileVersion {
	v, _ := l.st.LatestVersion(id, path)
	return v
}

func (l *live) hasActivity(id string, typ model.ActivityType, contains string) bool {
	for _, a := range l.st.Timeline(id) {
		if a.Type == typ && strings.Contains(a.Summary, contains) {
			return true
		}
	}
	return false
}

func (l *live) diff(req model.DiffRequest) model.Diff {
	l.t.Helper()
	return l.c.LoadDiff(context.Background(), req)
}

func hunkText(d model.Diff) string {
	var b strings.Builder
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			b.WriteByte(ln.Kind)
			b.WriteString(ln.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func TestLiveCollector(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	a, feat, gone, b := filepath.Join(root, "alpha"), filepath.Join(root, "alpha-feat"), filepath.Join(root, "alpha-gone"), filepath.Join(root, "beta")
	gitT(t, root, "init", "-q", a)
	write(t, a, "a.txt", "one\n")
	write(t, a, "with space.txt", lines(20, ""))
	write(t, a, "logo.bin", "\x00\x01\x02png")
	gitT(t, a, "add", ".")
	gitT(t, a, "commit", "-qm", "init")
	gitT(t, a, "worktree", "add", "-q", "-b", "feat", feat)
	gitT(t, a, "worktree", "add", "-q", "-b", "gone", gone)
	gitT(t, root, "init", "-q", b)

	baseline := runtime.NumGoroutine()
	repos, err := Discover(context.Background(), []string{a, b, feat})
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].Name != "alpha" || repos[1].Name != "beta" {
		t.Fatalf("repos = %+v", repos)
	}
	l := &live{t: t, st: model.NewState(), msg: make(chan any, 1024)}
	l.c = New(repos, 50*time.Millisecond, func(ctx context.Context, m any) { sendTo(ctx, l.msg, m) })
	ups, err := l.c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range ups {
		l.st.ApplyUpdate(u)
	}
	idA, idFeat, idGone, idB := WorktreeID("alpha", a), WorktreeID("alpha", feat), WorktreeID("alpha", gone), WorktreeID("beta", b)
	if got := l.st.WorktreeIDs(); strings.Join(got, ",") != strings.Join([]string{idA, idFeat, idGone, idB}, ",") {
		t.Fatalf("worktrees = %v", got)
	}
	if w, _ := l.st.Worktree(idFeat); !w.Linked || w.Branch != "feat" {
		t.Fatalf("linked worktree = %+v", w)
	}
	if w, _ := l.st.Worktree(idB); !w.Unborn || w.Head != "" {
		t.Fatalf("empty repo = %+v", w)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.c.Start(ctx)
	closed := false
	defer func() {
		if !closed {
			cancel()
			l.c.Close()
		}
	}()

	// Edit.
	write(t, a, "a.txt", "one\ntwo\n")
	l.waitFor("edit", func() bool { return l.matchesGit(idA, a) && l.latest(idA, "a.txt").State == model.Uncommitted })
	v := l.latest(idA, "a.txt")
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "a.txt", Side: model.SideUnstaged, VersionSeq: v.Seq}); hunkText(d) != " one\n+two\n" {
		t.Fatalf("unstaged diff = %+v", d)
	}

	// Stage.
	gitT(t, a, "add", "a.txt")
	l.waitFor("stage", func() bool { return l.matchesGit(idA, a) && l.latest(idA, "a.txt").State == model.Staged })
	if !l.hasActivity(idA, model.ActivityStage, "") {
		t.Error("no stage activity")
	}
	v = l.latest(idA, "a.txt")
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "a.txt", Side: model.SideStaged, VersionSeq: v.Seq}); hunkText(d) != " one\n+two\n" {
		t.Fatalf("staged diff = %+v", d)
	}
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "a.txt", Side: model.SideStaged, VersionSeq: v.Seq - 1}); !strings.HasPrefix(d.Unavailable, "superseded") {
		t.Fatalf("old version diff = %+v", d)
	}

	// Partial stage: only the first of two hunks goes to the index.
	write(t, a, "with space.txt", strings.Replace(strings.Replace(lines(20, ""), "line 1\n", "line 1 changed\n", 1), "line 20\n", "line 20 changed\n", 1))
	full := gitT(t, a, "diff", "--", "with space.txt")
	second := strings.LastIndex(full, "\n@@") + 1
	patch := filepath.Join(root, "first-hunk.patch")
	if err := os.WriteFile(patch, []byte(full[:second]), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, a, "apply", "--cached", patch)
	l.waitFor("partial stage", func() bool {
		return l.matchesGit(idA, a) && l.latest(idA, "with space.txt").State == model.PartiallyStaged
	})
	v = l.latest(idA, "with space.txt")
	st := l.diff(model.DiffRequest{Worktree: idA, Path: v.Path, Side: model.SideStaged, VersionSeq: v.Seq})
	un := l.diff(model.DiffRequest{Worktree: idA, Path: v.Path, Side: model.SideUnstaged, VersionSeq: v.Seq})
	if !strings.Contains(hunkText(st), "+line 1 changed") || strings.Contains(hunkText(st), "line 20 changed") ||
		!strings.Contains(hunkText(un), "+line 20 changed") || strings.Contains(hunkText(un), "line 1 changed") {
		t.Fatalf("partial diffs:\nstaged %q\nunstaged %q", hunkText(st), hunkText(un))
	}

	// Commit: unseen commit with lazy files; the committed path leaves review.
	gitT(t, a, "commit", "-qm", "add two")
	head := strings.TrimSpace(gitT(t, a, "rev-parse", "--short=7", "HEAD"))
	l.waitFor("commit", func() bool {
		w, _ := l.st.Worktree(idA)
		return l.matchesGit(idA, a) && len(w.UnseenCommits) == 1 && w.UnseenCommits[0] == head
	})
	c := l.st.Commits[head]
	if c.Subject != "add two" || len(c.Files) != 2 || !c.Files[0].Diff.Lazy {
		t.Fatalf("commit = %+v", c)
	}
	if v := l.latest(idA, "a.txt"); v.State != model.Committed || v.CommitSHA != head {
		t.Fatalf("a.txt after commit = %+v", v)
	}
	if v := l.latest(idA, "with space.txt"); v.State == model.Committed || v.State == model.Resolved {
		t.Fatalf("half-committed file left review: %+v", v)
	}
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "a.txt", Side: model.SideCommit, Commit: head}); hunkText(d) != " one\n+two\n" {
		t.Fatalf("commit diff = %+v", d)
	}

	// Delete, binary, untracked path with a space.
	if err := os.Remove(filepath.Join(a, "a.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, a, "logo.bin", "\x00\x03\x04png2")
	write(t, a, "new file.txt", "fresh\n")
	l.waitFor("delete/binary/untracked", func() bool {
		return l.matchesGit(idA, a) && l.latest(idA, "new file.txt").State == model.Untracked
	})
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "logo.bin", Side: model.SideUnstaged, VersionSeq: l.latest(idA, "logo.bin").Seq}); d.Unavailable != "binary file" || d.Size != 7 {
		t.Fatalf("binary diff = %+v", d)
	}
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "new file.txt", Side: model.SideUntracked, VersionSeq: 1}); hunkText(d) != "+fresh\n" {
		t.Fatalf("untracked diff = %+v", d)
	}
	if d := l.diff(model.DiffRequest{Worktree: idA, Path: "a.txt", Side: model.SideUnstaged, VersionSeq: l.latest(idA, "a.txt").Seq}); hunkText(d) != "-one\n-two\n" {
		t.Fatalf("deleted diff = %+v", d)
	}

	// Branch switch and detach in the linked worktree.
	gitT(t, feat, "switch", "-q", "-c", "other")
	l.waitFor("branch switch", func() bool {
		return l.matchesGit(idFeat, feat) && l.hasActivity(idFeat, model.ActivityHead, "switched to other")
	})
	gitT(t, feat, "checkout", "-q", "--detach")
	l.waitFor("detach", func() bool {
		w, _ := l.st.Worktree(idFeat)
		return l.matchesGit(idFeat, feat) && w.Detached && w.Branch == "(detached)"
	})

	// Empty repo: staged diff against no commits, then the first commit.
	write(t, b, "readme.md", "hello\n")
	gitT(t, b, "add", "readme.md")
	l.waitFor("unborn staged", func() bool { return l.matchesGit(idB, b) && l.latest(idB, "readme.md").State == model.Staged })
	if d := l.diff(model.DiffRequest{Worktree: idB, Path: "readme.md", Side: model.SideStaged, VersionSeq: 1}); hunkText(d) != "+hello\n" {
		t.Fatalf("unborn staged diff = %+v", d)
	}
	gitT(t, b, "commit", "-qm", "first")
	l.waitFor("first commit", func() bool {
		w, _ := l.st.Worktree(idB)
		return l.matchesGit(idB, b) && !w.Unborn && len(w.UnseenCommits) == 1
	})

	// A checkout whose directory vanished, then one removed properly.
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	l.waitFor("missing worktree", func() bool {
		w, ok := l.st.Worktree(idGone)
		return ok && w.Err == missingError && w.Stale
	})
	gitT(t, a, "worktree", "remove", "--force", feat)
	l.waitFor("removed worktree", func() bool { _, ok := l.st.Worktree(idFeat); return !ok })
	if _, ok := l.st.Worktree(idA); !ok {
		t.Fatal("main worktree lost")
	}

	cancel()
	l.c.Close()
	closed = true
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > baseline && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > baseline {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines after Close = %d, baseline %d\n%s", n, baseline, buf[:runtime.Stack(buf, true)])
	}
}

func TestIdleCollectorSendsNothing(t *testing.T) {
	liveEnv(t)
	dir := filepath.Join(t.TempDir(), "idle")
	gitT(t, filepath.Dir(dir), "init", "-q", dir)
	write(t, dir, "a.txt", "x\n")
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	msgs := make(chan any, 64)
	c := New(repos, 20*time.Millisecond, func(ctx context.Context, m any) { sendTo(ctx, msgs, m) })
	if _, err := c.Initial(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Start(context.Background())
	time.Sleep(300 * time.Millisecond) // 15 polls, 3 worktree lists
	c.Close()
	if n := len(msgs); n != 0 {
		t.Fatalf("idle collector sent %d messages: %+v", n, <-msgs)
	}
}

func TestDiscoverErrors(t *testing.T) {
	liveEnv(t)
	if _, err := Discover(context.Background(), []string{t.TempDir()}); err == nil || !strings.Contains(err.Error(), "not a git checkout") {
		t.Fatalf("non-git dir: %v", err)
	}
}

func TestDiscoverDisambiguatesNames(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	one, two := filepath.Join(root, "work", "api"), filepath.Join(root, "play", "api")
	for _, d := range []string{one, two} {
		if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
			t.Fatal(err)
		}
		gitT(t, filepath.Dir(d), "init", "-q", d)
	}
	repos, err := Discover(context.Background(), []string{one, two, filepath.Join(one, ".")})
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].Name != "api (work)" || repos[1].Name != "api (play)" {
		t.Fatalf("repos = %+v", repos)
	}
}

// TestCloseWithBlockedConsumer: a consumer that never reads must not hang
// worktree removal or Close.
func TestCloseWithBlockedConsumer(t *testing.T) {
	liveEnv(t)
	root := t.TempDir()
	dir, wt := filepath.Join(root, "main"), filepath.Join(root, "linked")
	gitT(t, root, "init", "-q", dir)
	write(t, dir, "a.txt", "x\n")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "init")
	gitT(t, dir, "worktree", "add", "-q", "-b", "l", wt)
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	attempts := make(chan struct{}, 64)
	c := New(repos, 10*time.Millisecond, func(ctx context.Context, _ any) {
		attempts <- struct{}{}
		<-ctx.Done() // never consumes
	})
	if _, err := c.Initial(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Start(context.Background())
	write(t, dir, "a.txt", "y\n")
	write(t, wt, "a.txt", "y\n")
	<-attempts
	gitT(t, dir, "worktree", "remove", "--force", wt) // removal waits for the linked loop
	time.Sleep(200 * time.Millisecond)
	done := make(chan struct{})
	go func() { c.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on a blocked consumer")
	}
}
