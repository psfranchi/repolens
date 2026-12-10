package gitsrc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// startLive registers dir, applies Initial and starts polling every 20ms.
func startLive(t *testing.T, dir string) (*live, string) {
	t.Helper()
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	l := &live{t: t, st: model.NewState(), msg: make(chan any, 1024)}
	l.c = New(repos, 20*time.Millisecond, func(ctx context.Context, m any) { sendTo(ctx, l.msg, m) })
	ups, err := l.c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range ups {
		l.st.ApplyUpdate(u)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.c.Start(ctx)
	t.Cleanup(func() { cancel(); l.c.Close() })
	return l, WorktreeID(repos[0].Name, dir)
}

// committedRepo creates a repository with the files committed.
func committedRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	gitT(t, filepath.Dir(dir), "init", "-q", dir)
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, dir, name, content)
	}
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "init")
	return dir
}

// drain applies every update that arrives within d.
func (l *live) drain(d time.Duration) {
	deadline := time.After(d)
	for {
		select {
		case m := <-l.msg:
			l.st.ApplyUpdate(m.(model.Update))
		case <-deadline:
			return
		}
	}
}

func (l *live) versions(id, path string) int {
	n := 0
	for _, v := range l.st.Versions {
		if v.Worktree == id && v.Path == path {
			n++
		}
	}
	return n
}

func TestLiveStagedDeletionWithUntrackedFile(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"x.txt": "kept\n"})
	l, id := startLive(t, dir)
	gitT(t, dir, "rm", "-q", "--cached", "x.txt")
	l.waitFor("staged deletion", func() bool { return l.matchesGit(id, dir) && l.latest(id, "x.txt").Seq == 1 })
	l.drain(100 * time.Millisecond)
	v := l.latest(id, "x.txt")
	if n := l.versions(id, "x.txt"); n != 1 || v.State != model.Staged || !v.WorkingUntracked {
		t.Fatalf("%d versions, latest %+v", n, v)
	}
	if got := l.st.ToReview(id); len(got) != 1 || got[0].ID != v.ID {
		t.Fatalf("to review = %+v", got)
	}
	st := l.diff(model.DiffRequest{Worktree: id, Path: "x.txt", Side: model.SideStaged, VersionSeq: v.Seq})
	un := l.diff(model.DiffRequest{Worktree: id, Path: "x.txt", Side: model.SideUntracked, VersionSeq: v.Seq})
	if hunkText(st) != "-kept\n" || hunkText(un) != "+kept\n" {
		t.Fatalf("staged %+v\nuntracked %+v", st, un)
	}
}

func TestLiveContentIdentity(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "one\n"})
	l, id := startLive(t, dir)
	path := filepath.Join(dir, "a.txt")
	write(t, dir, "a.txt", "two\n")
	l.waitFor("edit", func() bool { return l.latest(id, "a.txt").Seq == 1 })

	// Touch without a change: no new version.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	l.drain(300 * time.Millisecond)
	if v := l.latest(id, "a.txt"); v.Seq != 1 {
		t.Fatalf("touch made a version: %+v", v)
	}

	// Same size, same mtime, different bytes: a new version.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "tw0\n")
	if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	l.waitFor("same-size rewrite", func() bool { return l.latest(id, "a.txt").Seq == 2 })
	if d := l.diff(model.DiffRequest{Worktree: id, Path: "a.txt", Side: model.SideUnstaged, VersionSeq: 2}); !strings.Contains(hunkText(d), "+tw0") {
		t.Fatalf("diff = %+v", d)
	}
}

// TestLiveRecreatedWorktree: a linked worktree removed and added again at
// the same path starts a new history; old versions and review markers do
// not leak into it.
func TestLiveRecreatedWorktree(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "one\n"})
	feat := filepath.Join(filepath.Dir(dir), "feat")
	gitT(t, dir, "worktree", "add", "-q", "-b", "feat", feat)
	l, _ := startLive(t, dir)
	byPath := func() (string, bool) {
		for _, id := range l.st.WorktreeIDs() {
			if w, _ := l.st.Worktree(id); w.Path == feat {
				return id, true
			}
		}
		return "", false
	}
	old, _ := byPath()
	write(t, feat, "a.txt", "old 1\n")
	l.waitFor("old v1", func() bool { return l.latest(old, "a.txt").Seq == 1 })
	l.st.MarkReviewed(l.latest(old, "a.txt").ID)
	write(t, feat, "a.txt", "old 2 longer\n")
	l.waitFor("old v2", func() bool { return l.latest(old, "a.txt").Seq == 2 })

	gitT(t, dir, "worktree", "remove", "--force", feat)
	l.waitFor("removal", func() bool { _, ok := byPath(); return !ok })
	gitT(t, dir, "worktree", "add", "-q", feat, "feat")
	l.waitFor("re-add", func() bool { _, ok := byPath(); return ok })
	cur, _ := byPath()
	if cur == old {
		t.Fatalf("recreated worktree reuses ID %q", cur)
	}
	write(t, feat, "a.txt", "new\n")
	l.waitFor("new edit", func() bool { return l.latest(cur, "a.txt").Seq == 1 })
	got := l.st.ToReview(cur)
	if len(got) != 1 || got[0].Worktree != cur || got[0].Seq != 1 {
		t.Fatalf("to review = %+v", got)
	}
	if d := l.diff(model.DiffRequest{Worktree: cur, Path: "a.txt", Side: model.SideUnstaged, VersionSeq: 1}); hunkText(d) != "-one\n+new\n" {
		t.Fatalf("diff = %+v", d)
	}
}

// TestCommitsBetweenPolls: two commits land between polls; the first
// commits a.txt, the tip only b.txt. Each path is attributed to its commit.
func TestCommitsBetweenPolls(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	write(t, dir, "a.txt", "a2\n")
	write(t, dir, "b.txt", "b2\n")
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	c := New(repos, time.Hour, func(context.Context, any) {})
	st := model.NewState()
	ups, err := c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st.ApplyUpdate(ups[0])
	gitT(t, dir, "commit", "-qm", "first", "a.txt")
	first := strings.TrimSpace(gitT(t, dir, "rev-parse", "--short=7", "HEAD"))
	gitT(t, dir, "commit", "-qm", "second", "b.txt")
	second := strings.TrimSpace(gitT(t, dir, "rev-parse", "--short=7", "HEAD"))
	co := c.initial[repos[0].Name][0]
	u := c.poll(context.Background(), co)
	if u.Worktree.Err != "" {
		t.Fatal(u.Worktree.Err)
	}
	st.ApplyUpdate(u)
	id := co.tr.ident.ID
	a, _ := st.LatestVersion(id, "a.txt")
	b, _ := st.LatestVersion(id, "b.txt")
	if a.State != model.Committed || a.CommitSHA != first || b.State != model.Committed || b.CommitSHA != second {
		t.Fatalf("a = %+v\nb = %+v", a, b)
	}
	var commits []string
	for _, act := range st.Timeline(id) {
		if act.Type == model.ActivityCommit {
			commits = append(commits, act.CommitSHA+" "+act.Summary+" "+strings.Join(act.Files, ","))
		}
	}
	want := []string{second + " second b.txt", first + " first a.txt"} // newest first
	if strings.Join(commits, "|") != strings.Join(want, "|") {
		t.Fatalf("commit activities %q, want %q", commits, want)
	}
	if w, _ := st.Worktree(id); strings.Join(w.UnseenCommits, ",") != first+","+second || w.Head != second {
		t.Fatalf("worktree %+v", w)
	}
}

// TestHeadInfoRejectsTruncatedLists: a commit path list over the cap is an
// error (the scan goes stale), never a partial list.
func TestHeadInfoRejectsTruncatedLists(t *testing.T) {
	liveEnv(t)
	files := map[string]string{}
	for i := 0; i < 20; i++ {
		files[strings.Repeat("f", 40)+string(rune('a'+i))] = "x\n"
	}
	dir := committedRepo(t, files)
	oid := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
	defer func(n int) { maxListBytes = n }(maxListBytes)
	maxListBytes = 100
	if h, err := headInfo(context.Background(), dir, nil, oid, Snapshot{Unborn: true}); err == nil {
		t.Fatalf("truncated list accepted: %+v", h)
	}
}

func TestUntrackedFileNamedDash(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	write(t, dir, "-", "dash content\n")
	l, id := startLive(t, dir)
	l.waitFor("untracked -", func() bool { return l.latest(id, "-").State == model.Untracked })
	if d := l.diff(model.DiffRequest{Worktree: id, Path: "-", Side: model.SideUntracked, VersionSeq: 1}); hunkText(d) != "+dash content\n" {
		t.Fatalf("diff = %+v", d)
	}
}

// manual is a collector that only polls when the test says so.
type manual struct {
	c  *Collector
	co *checkout
	st *model.State
	id string
}

func newManual(t *testing.T, dir string) *manual {
	t.Helper()
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	m := &manual{c: New(repos, time.Hour, func(context.Context, any) {}), st: model.NewState()}
	ups, err := m.c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.st.ApplyUpdate(ups[0])
	m.co = m.c.initial[repos[0].Name][0]
	m.id = m.co.tr.ident.ID
	return m
}

func (m *manual) poll(t *testing.T) {
	t.Helper()
	u := m.c.poll(context.Background(), m.co)
	if u.Worktree.Err != "" {
		t.Fatal(u.Worktree.Err)
	}
	m.st.ApplyUpdate(u)
}

func (m *manual) load(side model.DiffSide, path string, seq int) model.Diff {
	return m.c.LoadDiff(context.Background(), model.DiffRequest{Worktree: m.id, Path: path, Side: side, VersionSeq: seq})
}

// TestLoadDiffMatchesItsVersion: a preview never shows bytes newer than
// the version asking for it.
func TestLoadDiffMatchesItsVersion(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "one\n", "s.txt": "s\n"})
	write(t, dir, "a.txt", "two\n")
	write(t, dir, "s.txt", "s2\n")
	gitT(t, dir, "add", "s.txt")
	m := newManual(t, dir)
	if d := m.load(model.SideUnstaged, "a.txt", 1); hunkText(d) != "-one\n+two\n" {
		t.Fatalf("current version diff = %+v", d)
	}

	// Edited after the poll: the working tree no longer matches v1.
	write(t, dir, "a.txt", "three\n")
	if d := m.load(model.SideUnstaged, "a.txt", 1); d.Unavailable != changedWhileLoading {
		t.Fatalf("edited between polls: %+v", d)
	}
	// Re-staged after the poll: the index no longer matches v1.
	write(t, dir, "s.txt", "s3\n")
	gitT(t, dir, "add", "s.txt")
	if d := m.load(model.SideStaged, "s.txt", 1); d.Unavailable != changedWhileLoading {
		t.Fatalf("restaged between polls: %+v", d)
	}
	// Committed (and polled): the version ended; nothing live to show.
	gitT(t, dir, "commit", "-qm", "s", "s.txt")
	m.poll(t)
	if v, _ := m.st.LatestVersion(m.id, "s.txt"); v.State != model.Committed {
		t.Fatalf("s.txt = %+v", v)
	}
	if d := m.load(model.SideStaged, "s.txt", 1); !strings.HasPrefix(d.Unavailable, "no longer changed") {
		t.Fatalf("ended version: %+v", d)
	}
}
