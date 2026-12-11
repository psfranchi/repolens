package store

import (
	"context"
	"os"
	oexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/snapshot"
)

// Gate integration tests: a real repository, a real store, a collector
// polled by hand and a fake clock, across restarts.

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func gitEnvT(t *testing.T) {
	t.Helper()
	if _, err := oexec.LookPath("git"); err != nil {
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

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := oexec.Command("git", append([]string{"-c", "init.defaultBranch=main", "-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo creates a repository with files committed.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	gitEnvT(t)
	dir := filepath.Join(t.TempDir(), "repo")
	gitIn(t, filepath.Dir(dir), "init", "-q", dir)
	for name, content := range files {
		writeFile(t, dir, name, content)
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-qm", "init")
	return dir
}

// gate is one monitor session after another on the same repository and
// database.
type gate struct {
	t     *testing.T
	dir   string
	db    string
	clk   *fakeClock
	cfg   snapshot.Config
	s     *Store
	j     *Journal
	c     *gitsrc.Collector
	st    *model.State
	id    string
	notes []string
	wrap  func(gitsrc.Journal) gitsrc.Journal // optional: wraps the journal the collector uses
}

func newGate(t *testing.T, dir string) *gate {
	return &gate{t: t, dir: dir, db: filepath.Join(t.TempDir(), "data", "repolens.db"),
		clk: &fakeClock{t: time.Date(2026, 12, 10, 14, 0, 0, 0, time.Local)}, cfg: snapshot.Defaults()}
}

// start opens the database and runs a collector's first poll.
func (g *gate) start() []model.Update {
	g.t.Helper()
	ctx := context.Background()
	var err error
	if g.s, err = Open(g.db, Options{Clock: g.clk.now}); err != nil {
		g.t.Fatal(err)
	}
	if g.j, err = g.s.StartJournal(ctx, JournalOptions{PID: 1, Version: "test", BudgetBytes: g.cfg.Snapshots.BudgetBytes,
		Notify: func(s string) { g.notes = append(g.notes, s) }}); err != nil {
		g.t.Fatal(err)
	}
	repos, err := gitsrc.Discover(ctx, []string{g.dir})
	if err != nil {
		g.t.Fatal(err)
	}
	var jr gitsrc.Journal = g.j
	if g.wrap != nil {
		jr = g.wrap(g.j)
	}
	g.c = gitsrc.NewWith(repos, time.Second, func(_ context.Context, m any) {
		if n, ok := m.(model.Notice); ok {
			g.notes = append(g.notes, n.Text)
		}
	}, gitsrc.Options{Journal: jr, Clock: g.clk.now, Snapshots: g.cfg, TempDir: filepath.Dir(g.db)})
	g.st = model.NewState()
	loaded, err := g.s.LoadState(ctx, LoadOptions{Window: 14 * 24 * time.Hour, MaxActivities: 1000})
	if err != nil {
		g.t.Fatal(err)
	}
	ups, err := g.c.Initial(ctx)
	if err != nil {
		g.t.Fatal(err)
	}
	for _, u := range loaded.Updates { // as the command does
		g.st.ApplyUpdate(u)
	}
	for _, r := range loaded.Reviews {
		g.st.RestoreReview(r.Worktree, r.Path, r.Version)
	}
	for _, u := range ups {
		g.st.ApplyUpdate(u)
	}
	g.id = ups[0].Worktree.ID
	g.t.Cleanup(g.stop)
	return ups
}

// poll polls again and applies the update.
func (g *gate) poll() model.Update {
	g.t.Helper()
	u := g.c.PollNow(context.Background())[0]
	if u.Worktree.Err != "" {
		g.t.Fatal(u.Worktree.Err)
	}
	g.st.ApplyUpdate(u)
	return u
}

// stop ends the session cleanly.
func (g *gate) stop() {
	if g.s == nil {
		return
	}
	g.c.Close()
	g.j.Close(context.Background())
	g.s.Close()
	g.s = nil
}

func (g *gate) count(query string, args ...any) int64 {
	g.t.Helper()
	var n int64
	if err := g.s.r.QueryRow(query, args...).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *gate) latest(path string) model.FileVersion {
	v, _ := g.st.LatestVersion(g.id, path)
	return v
}

func TestGateRestartResumesAndRecordsGap(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n", "b.txt": "b\n"})
	writeFile(t, dir, "a.txt", "two\n")
	writeFile(t, dir, "b.txt", "b2\n")
	g := newGate(t, dir)
	g.start()
	if v := g.latest("a.txt"); v.Seq != 1 || v.Snapshot != gitsrc.SnapStored {
		t.Fatalf("startup a.txt = %+v", v)
	}
	stopped := g.clk.now()
	g.stop()

	writeFile(t, dir, "a.txt", "three\n") // changed while not running; b.txt unchanged
	g.clk.advance(2 * time.Hour)
	ups := g.start()
	var gap, resumed model.Activity
	for _, e := range ups[0].Events {
		switch {
		case e.Activity.Type == model.ActivityGap:
			gap = e.Activity
		case e.Activity.ID != "":
			resumed = e.Activity
		}
	}
	if !gap.Start.Equal(stopped) || !gap.End.Equal(g.clk.now()) || gap.Summary != "RepoLens was not running 14:00–16:00" {
		t.Fatalf("gap = %+v", gap)
	}
	if resumed.Summary != "1 file changed while RepoLens was not running" || len(resumed.VersionIDs) != 1 {
		t.Fatalf("resume activity = %+v", resumed)
	}
	if v := g.latest("a.txt"); v.Seq != 2 || v.From != "changed while RepoLens was not running" {
		t.Fatalf("a.txt = %+v", v)
	}
	if v := g.latest("b.txt"); v.Seq != 1 {
		t.Fatalf("unchanged b.txt = %+v, want its restored v1", v)
	}
	if !equalStrings(ups[0].Worktree.DirtyAtStart, []string{"a.txt", "b.txt"}) {
		t.Fatalf("DirtyAtStart = %v", ups[0].Worktree.DirtyAtStart)
	}
	if n := g.count(`SELECT count(*) FROM file_versions`); n != 3 {
		t.Fatalf("%d versions stored, want 3", n)
	}
	if n := g.count(`SELECT count(*) FROM observations WHERE kind = 'gap'`); n != 1 {
		t.Fatalf("%d gaps stored", n)
	}
	if n := g.count(`SELECT count(*) FROM file_versions WHERE resumed = 1 AND path = 'a.txt' AND seq = 2`); n != 1 {
		t.Fatal("resumed flag not stored")
	}

	// Cleaned while not running: resolved, and the next edit continues the
	// sequence.
	g.stop()
	gitIn(t, dir, "checkout", "--", "a.txt")
	g.start()
	if v := g.latest("a.txt"); v.Seq != 2 || v.State != model.Resolved {
		t.Fatalf("cleaned a.txt = %+v", v)
	}
	writeFile(t, dir, "a.txt", "four\n")
	g.poll()
	if v := g.latest("a.txt"); v.Seq != 3 {
		t.Fatalf("seq after resolve = %+v", v)
	}
}

func equalStrings(a, b []string) bool { return strings.Join(a, "\x00") == strings.Join(b, "\x00") }

func TestGateSuspendGapAndIdle(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	g := newGate(t, dir)
	g.start()
	counts := func() string {
		var parts []string
		for _, q := range []string{`SELECT count(*) FROM observations`, `SELECT count(*) FROM file_versions`,
			`SELECT coalesce(max(updated_at), 0) FROM tracker_state`, `SELECT coalesce(max(last_seen), 0) FROM coverage`,
			`SELECT count(*) FROM blobs`} {
			parts = append(parts, time.Unix(0, g.count(q)).String())
		}
		return strings.Join(parts, "|")
	}
	before := counts()
	g.clk.advance(time.Second)
	g.poll()
	g.clk.advance(time.Second)
	g.poll()
	if after := counts(); after != before {
		t.Fatalf("idle polls wrote: %s → %s", before, after)
	}
	from := g.clk.now()
	g.clk.advance(3 * time.Hour)
	u := g.poll()
	if len(u.Events) != 1 || u.Events[0].Activity.Type != model.ActivityGap {
		t.Fatalf("events after suspend = %+v", u.Events)
	}
	if a := u.Events[0].Activity; !a.Start.Equal(from) || !a.End.Equal(g.clk.now()) || a.Summary != "RepoLens was suspended 14:00–17:00" {
		t.Fatalf("suspend gap = %+v", a)
	}
	if n := g.count(`SELECT count(*) FROM observations WHERE kind = 'gap'`); n != 1 {
		t.Fatalf("%d gaps stored", n)
	}
}

func TestGateCapturePolicy(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n", ".env": "A=1\n", "bin.dat": "x\n", "big.txt": "x\n"})
	writeFile(t, dir, "a.txt", "two\n")
	writeFile(t, dir, ".env", "SECRET=hunter2\n")
	writeFile(t, dir, "bin.dat", "a\x00b")
	writeFile(t, dir, "big.txt", strings.Repeat("x", 2000))
	g := newGate(t, dir)
	g.cfg.Snapshots.MaxFileBytes = 1000
	g.start()
	want := map[string]string{"a.txt": "stored", ".env": "excluded", "bin.dat": "binary", "big.txt": "too_large"}
	for path, snap := range want {
		if v := g.latest(path); v.Snapshot != snap {
			t.Errorf("%s snapshot = %q, want %q", path, v.Snapshot, snap)
		}
	}
	h := HashBytes([]byte("two\n"))
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = 'a.txt' AND work_hash = ? AND index_hash = ?`,
		h, HashBytes([]byte("one\n"))); n != 1 {
		t.Fatal("a.txt working and index content not stored")
	}
	// Each side is classified on its own: the index side of bin.dat and
	// big.txt is short text.
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path <> 'a.txt' AND work_hash IS NOT NULL`); n != 0 {
		t.Fatal("working content stored for an excluded, binary or oversized path")
	}
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = '.env' AND index_hash IS NOT NULL`); n != 0 {
		t.Fatal("index content stored for an excluded path")
	}
	if n := g.count(`SELECT count(*) FROM tracker_paths WHERE path = '.env' AND content_hash IS NULL AND stat <> ''`); n != 1 {
		t.Fatal(".env content hash persisted")
	}
	if n := g.count(`SELECT count(*) FROM blobs WHERE instr(data, 'hunter2') > 0`); n != 0 {
		t.Fatal("secret stored")
	}
	// The excluded file survives a restart unchanged: no new version.
	g.stop()
	g.start()
	if v := g.latest(".env"); v.Seq != 1 {
		t.Fatalf(".env after restart = %+v", v)
	}
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = '.env'`); n != 1 {
		t.Fatalf("%d .env versions after restart", n)
	}
}

func TestRecordIsAtomic(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	g := newGate(t, dir)
	g.start()
	before := g.count(`SELECT count(*) FROM blobs`)
	v := model.FileVersion{ID: model.VersionID(g.id, "x", 1), Worktree: g.id, Path: "x", Seq: 1}
	err := g.j.Record(context.Background(), gitsrc.Batch{Worktree: g.id, At: g.clk.now(),
		Versions:     []gitsrc.VersionRecord{{Version: v, New: true, Work: []byte("unique-content")}},
		Observations: []gitsrc.Observation{{Activity: model.Activity{ID: "bad"}, Kind: "nonsense"}}})
	if err == nil {
		t.Fatal("bad observation kind accepted")
	}
	if n := g.count(`SELECT count(*) FROM file_versions`); n != 0 {
		t.Fatalf("%d versions left by a failed batch", n)
	}
	if n := g.count(`SELECT count(*) FROM blobs`); n != before {
		t.Fatal("blob left by a failed batch")
	}
}

// Gate (4): a newly enrolled clean repository lists its last commits, each
// opening with its patch; they are seen, not unseen, and listed once.
func TestGateBackfill(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "a\n"})
	for i, s := range []string{"two", "three"} {
		writeFile(t, dir, "a.txt", strings.Repeat("a\n", i+2))
		gitIn(t, dir, "commit", "-qam", s)
	}
	g := newGate(t, dir)
	g.cfg.BackfillCommits = 2
	g.start()
	var subjects []string
	for _, a := range g.st.Timeline(g.id) {
		if a.Type == model.ActivityCommit {
			subjects = append(subjects, a.Summary)
		}
	}
	if strings.Join(subjects, "|") != "three|two" {
		t.Fatalf("backfilled %q", subjects)
	}
	w, _ := g.st.Worktree(g.id)
	if len(w.UnseenCommits) != 0 {
		t.Fatalf("backfilled commits unseen: %v", w.UnseenCommits)
	}
	head := strings.TrimSpace(gitIn(t, dir, "rev-parse", "--short=7", "HEAD"))
	c := g.st.Commits[head]
	if !c.Backfilled || len(c.Files) != 1 {
		t.Fatalf("commit = %+v", c)
	}
	d := g.c.LoadDiff(context.Background(), model.DiffRequest{Worktree: g.id, Path: "a.txt", Commit: head, Side: model.SideCommit})
	if len(d.Hunks) != 1 {
		t.Fatalf("commit diff = %+v", d)
	}
	if n := g.count(`SELECT count(*) FROM worktree_commits WHERE backfilled = 1 AND seen = 1 AND observation_id IS NOT NULL`); n != 2 {
		t.Fatalf("%d backfilled commits stored", n)
	}
	g.stop()
	g.start()
	if n := g.count(`SELECT count(*) FROM observations WHERE kind = 'commit'`); n != 2 {
		t.Fatalf("%d commit observations after a restart, want the backfill once", n)
	}
}

// Backfilled commits are listed by their (old) commit date but were
// enrolled now: they survive restarts past the restore window and
// retention, while ordinary history older than retention still goes.
func TestGateBackfillOlderThanWindowAndRetention(t *testing.T) {
	old := time.Date(2026, 10, 11, 12, 0, 0, 0, time.Local).Format(time.RFC3339) // 60 days before the gate clock
	t.Setenv("GIT_AUTHOR_DATE", old)
	t.Setenv("GIT_COMMITTER_DATE", old)
	dir := newRepo(t, map[string]string{"a.txt": "a\n"})
	for i, s := range []string{"two", "three"} {
		writeFile(t, dir, "a.txt", strings.Repeat("a\n", i+2))
		gitIn(t, dir, "commit", "-qam", s)
	}
	g := newGate(t, dir)
	g.cfg.BackfillCommits = 3
	backfilled := func(when string) {
		t.Helper()
		var subjects []string
		for _, a := range g.st.Timeline(g.id) {
			if a.Type == model.ActivityCommit {
				if c := g.st.Commits[a.CommitSHA]; !c.Backfilled {
					t.Fatalf("%s: %s not marked backfilled", when, a.Summary)
				}
				subjects = append(subjects, a.Summary)
			}
		}
		if strings.Join(subjects, "|") != "three|two|init" {
			t.Fatalf("%s: commits %q, want three|two|init", when, subjects)
		}
	}
	g.start()
	backfilled("first run")
	g.stop()

	g.clk.advance(time.Hour)
	g.start() // records a gap ending now
	backfilled("restart")
	g.stop()

	g.clk.advance(40 * 24 * time.Hour)
	g.start()
	if n := g.count(`SELECT count(*) FROM observations WHERE kind = 'gap'`); n != 2 {
		t.Fatalf("%d gaps before retention, want 2", n)
	}
	if _, err := g.s.Retention(context.Background(), g.clk.now(), 30); err != nil {
		t.Fatal(err)
	}
	if n := g.count(`SELECT count(*) FROM observations WHERE kind = 'gap'`); n != 1 {
		t.Fatalf("%d gaps after retention, want the 40-day-old one purged", n)
	}
	g.stop()
	g.start()
	backfilled("restart after retention")
}

// Gate (3): two commits between polls are two entries, each path
// attributed to the commit that changed it.
func TestGateCommitsBetweenPolls(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	writeFile(t, dir, "a.txt", "a2\n")
	writeFile(t, dir, "b.txt", "b2\n")
	g := newGate(t, dir)
	g.cfg.BackfillCommits = 0
	g.start()
	gitIn(t, dir, "commit", "-qm", "first", "a.txt")
	first := strings.TrimSpace(gitIn(t, dir, "rev-parse", "HEAD"))
	gitIn(t, dir, "commit", "-qm", "second", "b.txt")
	second := strings.TrimSpace(gitIn(t, dir, "rev-parse", "HEAD"))
	g.poll()
	if a, b := g.latest("a.txt"), g.latest("b.txt"); a.CommitSHA != first[:7] || b.CommitSHA != second[:7] {
		t.Fatalf("a = %+v\nb = %+v", a, b)
	}
	for _, c := range []struct{ oid, path string }{{first, "a.txt"}, {second, "b.txt"}} {
		if n := g.count(`SELECT count(*) FROM worktree_commits wc JOIN commit_files cf ON cf.oid = wc.oid
			WHERE wc.oid = ? AND wc.seen = 0 AND cf.path = ?`, c.oid, c.path); n != 1 {
			t.Errorf("commit %s not stored with %s", c.oid, c.path)
		}
	}
	if n := g.count(`SELECT count(*) FROM file_versions WHERE state = ?`, StateCommitted); n != 2 {
		t.Fatalf("%d committed versions stored", n)
	}
}

func (g *gate) diff(v model.FileVersion, side model.DiffSide) model.Diff {
	g.t.Helper()
	return g.c.LoadDiff(context.Background(), model.DiffRequest{Worktree: g.id, Path: v.Path, OrigPath: v.OrigPath,
		Side: side, VersionSeq: v.Seq, VersionID: v.ID})
}

func hunks(d model.Diff) string {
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

// Gate (1): after a restart an older version's diff is byte-identical and
// the newer one intact.
func TestGateFrozenDiffSurvivesRestart(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	writeFile(t, dir, "a.txt", "two\n")
	g := newGate(t, dir)
	g.start()
	v1 := g.latest("a.txt")
	before := g.diff(v1, model.SideUnstaged)
	if hunks(before) != "-one\n+two\n" || !strings.HasPrefix(before.Tag, "frozen ") {
		t.Fatalf("v1 diff = %+v", before)
	}
	g.stop()
	writeFile(t, dir, "a.txt", "three\n")
	g.clk.advance(time.Hour)
	g.start()
	after := g.diff(v1, model.SideUnstaged)
	if hunks(after) != hunks(before) || after.Tag != before.Tag {
		t.Fatalf("v1 after restart = %+v, want %+v", after, before)
	}
	if d := g.diff(g.latest("a.txt"), model.SideUnstaged); hunks(d) != "-one\n+three\n" {
		t.Fatalf("v2 diff = %+v", d)
	}
	// Comparing versions: v1's working file → v2's.
	v2 := g.latest("a.txt")
	d := g.c.LoadDiff(context.Background(), model.DiffRequest{Worktree: g.id, Path: "a.txt", Side: model.SidePrior,
		VersionSeq: 2, VersionID: v2.ID, Base: v1.ID})
	if hunks(d) != "-two\n+three\n" {
		t.Fatalf("v1 → v2 = %+v", d)
	}
}

// Gate (5): a staged version keeps its diffs after the blob it staged is
// unstaged and pruned.
func TestGateStagedBlobPruned(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	g := newGate(t, dir)
	g.start()
	writeFile(t, dir, "a.txt", "two\n")
	gitIn(t, dir, "add", "a.txt")
	g.poll()
	v1 := g.latest("a.txt")
	staged := g.diff(v1, model.SideStaged)
	if hunks(staged) != "-one\n+two\n" {
		t.Fatalf("v1 staged = %+v", staged)
	}
	gitIn(t, dir, "reset", "-q", "a.txt")
	g.poll()
	gitIn(t, dir, "gc", "-q", "--prune=now")
	writeFile(t, dir, "a.txt", "three\n")
	g.poll()
	if g.latest("a.txt").Seq != 3 {
		t.Fatalf("latest = %+v", g.latest("a.txt"))
	}
	if d := g.diff(v1, model.SideStaged); hunks(d) != hunks(staged) {
		t.Fatalf("v1 staged after prune = %+v", d)
	}
	v2, _ := g.st.Versions[model.VersionID(g.id, "a.txt", 2)]
	if d := g.diff(v2, model.SideUnstaged); hunks(d) != "-one\n+two\n" {
		t.Fatalf("v2 unstaged = %+v", d)
	}
}

// Gate (7): deletion previews, tracked and untracked; versions without a
// snapshot say why.
func TestGateDeletionPreviewsAndReasons(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "gone\n", ".env": "A=1\n"})
	g := newGate(t, dir)
	g.start()
	if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "n.txt", "new file\n")
	g.poll()
	if d := g.diff(g.latest("a.txt"), model.SideUnstaged); hunks(d) != "-gone\n" || !strings.HasSuffix(d.Tag, "· deleted") {
		t.Fatalf("tracked deletion = %+v", d)
	}
	n1 := g.latest("n.txt")
	if err := os.Remove(filepath.Join(dir, "n.txt")); err != nil {
		t.Fatal(err)
	}
	g.poll()
	if v := g.latest("n.txt"); v.State != model.Resolved {
		t.Fatalf("n.txt = %+v", v)
	}
	if d := g.diff(n1, model.SideUntracked); hunks(d) != "+new file\n" || !strings.HasPrefix(d.Tag, "deleted · last observed ") {
		t.Fatalf("removed untracked = %+v", d)
	}

	writeFile(t, dir, ".env", "A=2\n")
	g.poll()
	writeFile(t, dir, ".env", "A=3\n")
	g.poll()
	e1 := g.st.Versions[model.VersionID(g.id, ".env", 1)]
	if d := g.diff(e1, model.SideUnstaged); d.Unavailable != "superseded; excluded: sensitive path (.env)" {
		t.Fatalf("old .env = %+v", d)
	}
	if d := g.diff(g.latest(".env"), model.SideUnstaged); d.Tag != "live · not stored" || hunks(d) != "-A=1\n+A=3\n" {
		t.Fatalf("latest .env = %+v", d)
	}
}

// Gate (2): reviewing v1 while v2 arrives leaves v2 unread; the pointer and
// unseen commits persist across a restart, and history is restored.
func TestGateReviewPersists(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n", "b.txt": "b\n"})
	g := newGate(t, dir)
	g.cfg.BackfillCommits = 0
	g.start()
	writeFile(t, dir, "a.txt", "two\n")
	g.poll()
	v1 := g.latest("a.txt")
	g.st.MarkReviewed(v1.ID)
	if err := g.s.SetReviewed(context.Background(), v1.ID); err != nil { // what OnReviewed does
		t.Fatal(err)
	}
	writeFile(t, dir, "a.txt", "three\n")
	g.poll()
	writeFile(t, dir, "b.txt", "b2\n")
	gitIn(t, dir, "commit", "-qm", "b", "b.txt")
	g.poll()
	review := g.st.ToReview(g.id)
	if len(review) != 1 || review[0].Seq != 2 {
		t.Fatalf("to review = %+v", review)
	}
	acts := len(g.st.Timeline(g.id))
	g.stop()

	g.start()
	if r, ok := g.st.ReviewedVersion(g.id, "a.txt"); !ok || r != v1.ID {
		t.Fatalf("pointer after restart = %q %v", r, ok)
	}
	if review := g.st.ToReview(g.id); len(review) != 1 || review[0].Seq != 2 {
		t.Fatalf("to review after restart = %+v", review)
	}
	if n := len(g.st.Timeline(g.id)); n != acts {
		t.Fatalf("%d activities restored, want %d", n, acts)
	}
	w, _ := g.st.Worktree(g.id)
	head := strings.TrimSpace(gitIn(t, dir, "rev-parse", "--short=7", "HEAD"))
	if len(w.UnseenCommits) != 1 || w.UnseenCommits[0] != head || w.Head != head {
		t.Fatalf("worktree after restart = %+v", w)
	}
	if c := g.st.Commits[head]; c.Subject != "b" || len(c.Files) != 1 || !c.Files[0].Diff.Lazy {
		t.Fatalf("restored commit = %+v", c)
	}
	if err := g.s.MarkCommitSeen(context.Background(), g.id, head); err != nil {
		t.Fatal(err)
	}
	// An older review never moves the pointer back.
	if err := g.s.SetReviewed(context.Background(), v1.ID); err != nil {
		t.Fatal(err)
	}
	v2 := g.latest("a.txt")
	if err := g.s.SetReviewed(context.Background(), v2.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.s.SetReviewed(context.Background(), v1.ID); err != nil {
		t.Fatal(err)
	}
	g.stop()
	g.start()
	if r, _ := g.st.ReviewedVersion(g.id, "a.txt"); r != v2.ID {
		t.Fatalf("pointer = %q, want %q", r, v2.ID)
	}
	if w, _ := g.st.Worktree(g.id); len(w.UnseenCommits) != 0 {
		t.Fatalf("seen commit still unseen: %v", w.UnseenCommits)
	}
	if len(g.st.ToReview(g.id)) != 0 {
		t.Fatalf("to review = %+v", g.st.ToReview(g.id))
	}
}

// D2: a linked worktree enrolled for the first time lists only the commits
// no other worktree's HEAD already reaches, without the "before monitoring"
// prefix in the row text.
func TestGateBackfillLinkedWorktreeSkipsSharedHistory(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "a\n"})
	for i, s := range []string{"two", "three"} {
		writeFile(t, dir, "a.txt", strings.Repeat("a\n", i+2))
		gitIn(t, dir, "commit", "-qam", s)
	}
	linked := filepath.Join(filepath.Dir(dir), "linked")
	gitIn(t, dir, "worktree", "add", "-q", "-b", "side", linked)
	writeFile(t, linked, "b.txt", "b\n")
	gitIn(t, linked, "add", "b.txt")
	gitIn(t, linked, "commit", "-qm", "side only")
	g := newGate(t, dir)
	g.cfg.BackfillCommits = 5
	ups := g.start()
	subjects := func(id string) string {
		var out []string
		for _, a := range g.st.Timeline(id) {
			if a.Type == model.ActivityCommit {
				out = append(out, a.Summary)
			}
		}
		return strings.Join(out, "|")
	}
	if got := subjects(g.id); got != "three|two|init" {
		t.Fatalf("main backfill %q", got)
	}
	var lid string
	for _, u := range ups {
		if u.Worktree.Linked {
			lid = u.Worktree.ID
		}
	}
	if lid == "" {
		t.Fatal("linked worktree not enrolled")
	}
	if got := subjects(lid); got != "side only" {
		t.Fatalf("linked backfill %q, want only its own commit", got)
	}
}
