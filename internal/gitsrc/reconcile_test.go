package gitsrc

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

const (
	oid1 = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	oid2 = "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	oid3 = "3333333ccccccccccccccccccccccccccccccccc"
)

// ci is a commit whose first parent is oid1.
func ci(oid, subject string, files ...string) CommitInfo {
	return CommitInfo{LogRecord: LogRecord{OID: oid, Parents: []string{oid1}, Subject: subject, Author: "T"}, Files: files}
}

var rt0 = time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

// poll is one observed state: snapshot files with their working-file stats.
type poll struct {
	oid      string
	branch   string
	detached bool
	unborn   bool
	files    []model.FileStatus
	stat     map[string]string // path → working content identity; default "s1"
	index    map[string]string // path → index OID; default "i1"
	heads    map[string]string // path → HEAD blob OID; default none
	head     *HeadInfo
}

func (p poll) snapshot() (Snapshot, map[string]Fingerprint) {
	s := Snapshot{OID: p.oid, Branch: p.branch, Detached: p.detached, Unborn: p.unborn, Files: p.files,
		IndexOID: map[string]string{}, HeadOID: p.heads}
	if s.OID == "" && !s.Unborn {
		s.OID = oid1
	}
	if s.Branch == "" && !s.Detached {
		s.Branch = "main"
	}
	fp := map[string]Fingerprint{}
	for _, f := range p.files {
		s.IndexOID[f.Path] = "i1"
		if v, ok := p.index[f.Path]; ok {
			s.IndexOID[f.Path] = v
		}
	}
	for _, e := range s.entries() {
		st := "s1"
		if v, ok := p.stat[e.Path]; ok {
			st = v
		}
		fp[e.Path] = fingerprint(e, s, st)
	}
	return s, fp
}

func newTestTracker() *tracker {
	return newTracker(model.Worktree{ID: "p@/w", Project: "p", Path: "/w"}, Resume{First: true})
}

func run(t *testing.T, tr *tracker, polls ...poll) model.Update {
	t.Helper()
	var u model.Update
	for i, p := range polls {
		s, fp := p.snapshot()
		u = reconcile(tr, s, fp, p.head, rt0.Add(time.Duration(i)*time.Second))
	}
	return u
}

// summary renders an update's events compactly: "save[a.txt@v1 Uncommitted]".
func summary(u model.Update) []string {
	var out []string
	var pending []string
	for _, e := range u.Events {
		if e.Version != nil {
			pending = append(pending, e.Version.Path+"@"+e.Version.Label()+" "+stateName(e.Version.State))
		}
		if e.Commit != nil {
			pending = append(pending, "commit "+e.Commit.SHA)
		}
		if e.Activity.ID != "" {
			out = append(out, string(e.Activity.Type)+"["+strings.Join(pending, ", ")+"] "+e.Activity.Summary)
			pending = nil
		}
	}
	if len(pending) > 0 {
		out = append(out, "-["+strings.Join(pending, ", ")+"]")
	}
	return out
}

func stateName(s model.CommitState) string {
	return [...]string{"Uncommitted", "Staged", "PartiallyStaged", "Committed", "Untracked", "Resolved"}[s]
}

func modified(p string) model.FileStatus { return fs(p, '.', 'M') }
func staged(p string) model.FileStatus   { return fs(p, 'M', '.') }
func partial(p string) model.FileStatus  { return fs(p, 'M', 'M') }

func TestReconcile(t *testing.T) {
	commitTo := func(oid string, files ...string) *HeadInfo {
		return &HeadInfo{OID: oid, Commits: []CommitInfo{ci(oid, "fix", files...)}}
	}
	tests := []struct {
		name  string
		polls []poll
		want  []string
	}{
		{"clean startup", []poll{{}}, nil},
		{"startup dirty", []poll{{files: []model.FileStatus{modified("a.txt"), untracked("n.txt")}}},
			[]string{"save[a.txt@v1 Uncommitted, n.txt@v1 Untracked] 2 files dirty at startup"}},
		{"no change", []poll{{files: []model.FileStatus{modified("a.txt")}}, {files: []model.FileStatus{modified("a.txt")}}}, nil},
		{"new edit", []poll{{}, {files: []model.FileStatus{modified("a.txt")}}},
			[]string{"save[a.txt@v1 Uncommitted] "}},
		{"re-edit of modified file", []poll{
			{files: []model.FileStatus{modified("a.txt")}},
			{files: []model.FileStatus{modified("a.txt")}, stat: map[string]string{"a.txt": "s2"}}},
			[]string{"save[a.txt@v2 Uncommitted] "}},
		{"stage only", []poll{
			{files: []model.FileStatus{modified("a.txt")}},
			{files: []model.FileStatus{staged("a.txt")}, index: map[string]string{"a.txt": "i2"}}},
			[]string{"stage[a.txt@v2 Staged] "}},
		{"partial", []poll{
			{files: []model.FileStatus{modified("a.txt")}},
			{files: []model.FileStatus{partial("a.txt")}, index: map[string]string{"a.txt": "i2"}}},
			[]string{"stage[a.txt@v2 PartiallyStaged] "}},
		{"commit", []poll{
			{files: []model.FileStatus{staged("a.txt"), modified("b.txt")}},
			{oid: oid2, files: []model.FileStatus{modified("b.txt")}, head: commitTo(oid2, "a.txt")}},
			[]string{"commit[commit 2222222] fix", "-[a.txt@v1 Committed]"}},
		{"several commits at once", []poll{{},
			{oid: oid2, head: &HeadInfo{OID: oid2, Commits: []CommitInfo{ci(oid3, "first"), ci(oid2, "last")}, More: 2}}},
			[]string{"commit[commit 3333333] first (+2 earlier commits not listed)", "commit[commit 2222222] last"}},
		{"amend", []poll{{files: []model.FileStatus{staged("a.txt")}},
			{oid: oid2, head: &HeadInfo{OID: oid2, Kind: model.HeadAmend, Prev: oid1, Commits: []CommitInfo{ci(oid2, "fix", "a.txt")}}}},
			[]string{"commit[commit 2222222] fix (amends 1111111)", "-[a.txt@v1 Committed]"}},
		{"rewrite", []poll{{},
			{oid: oid2, head: &HeadInfo{OID: oid2, Kind: model.HeadRewrite, Replaced: 3, Commits: []CommitInfo{ci(oid3, "a"), ci(oid2, "b")}}}},
			[]string{"head[] main rewritten: 3 commits replaced (reset/rebase/amend)", "commit[commit 3333333] a", "commit[commit 2222222] b"}},
		{"rewrite of a vanished HEAD", []poll{{}, {oid: oid2, head: &HeadInfo{OID: oid2, Kind: model.HeadRewrite}}},
			[]string{"head[] HEAD moved to 2222222 (history rewritten)"}},
		{"revert", []poll{{files: []model.FileStatus{modified("a.txt")}}, {}},
			[]string{"-[a.txt@v1 Resolved]"}},
		{"delete", []poll{{}, {files: []model.FileStatus{fs("a.txt", '.', 'D')}, stat: map[string]string{"a.txt": "absent"}}},
			[]string{"save[a.txt@v1 Uncommitted] "}},
		{"rename", []poll{{}, {files: []model.FileStatus{{Path: "b.txt", OrigPath: "a.txt", X: 'R', Y: '.'}}}},
			[]string{"save[b.txt@v1 Staged] "}},
		{"staged deletion with the file kept", []poll{{}, {files: []model.FileStatus{fs("x", 'D', '.'), untracked("x")}}},
			[]string{"save[x@v1 Staged] "}},
		{"startup staged deletion with the file kept", []poll{{files: []model.FileStatus{fs("x", 'D', '.'), untracked("x")}}},
			[]string{"save[x@v1 Staged] 1 file dirty at startup"}},
		{"soft reset under a staged file", []poll{
			{files: []model.FileStatus{staged("a.txt")}, heads: map[string]string{"a.txt": "h1"}},
			{oid: oid2, files: []model.FileStatus{staged("a.txt")}, heads: map[string]string{"a.txt": "h2"},
				head: &HeadInfo{OID: oid2, Kind: model.HeadReset, Replaced: 1}}},
			[]string{"head[] reset back 1 commit to 2222222", "-[a.txt@v2 Staged]"}},
		{"rename source changed", []poll{
			{files: []model.FileStatus{{Path: "b.txt", OrigPath: "a.txt", X: 'R', Y: '.'}}},
			{files: []model.FileStatus{{Path: "b.txt", OrigPath: "c.txt", X: 'R', Y: '.'}}}},
			[]string{"stage[b.txt@v2 Staged] "}},
		{"branch switch", []poll{{}, {oid: oid2, branch: "feat", head: &HeadInfo{OID: oid2}}},
			[]string{"head[] switched to feat at 2222222"}},
		{"reset", []poll{{}, {oid: oid2, head: &HeadInfo{OID: oid2, Kind: model.HeadReset, Replaced: 2}}},
			[]string{"head[] reset back 2 commits to 2222222"}},
		{"detached", []poll{{}, {oid: oid2, detached: true, head: &HeadInfo{OID: oid2}}},
			[]string{"head[] detached HEAD at 2222222"}},
		{"new branch at same commit", []poll{{}, {branch: "feat"}},
			[]string{"head[] switched to feat at 1111111"}},
		{"detach at same commit", []poll{{}, {detached: true}},
			[]string{"head[] detached HEAD at 1111111"}},
		{"orphan branch", []poll{{}, {unborn: true, branch: "orphan"}},
			[]string{"head[] switched to orphan (no commits)"}},
		{"unborn to first commit", []poll{
			{unborn: true, files: []model.FileStatus{untracked("a.txt")}},
			{oid: oid1, head: &HeadInfo{OID: oid1, Commits: []CommitInfo{ci(oid1, "init", "a.txt")}}}},
			[]string{"commit[commit 1111111] init", "-[a.txt@v1 Committed]"}},
		{"staged half committed", []poll{
			{files: []model.FileStatus{partial("a.txt")}},
			{oid: oid2, files: []model.FileStatus{modified("a.txt")}, head: commitTo(oid2, "a.txt")}},
			[]string{"commit[commit 2222222] fix", "-[a.txt@v2 Uncommitted]"}},
		{"staged alongside an unrelated commit", []poll{
			{files: []model.FileStatus{modified("a.txt"), staged("b.txt")}},
			{oid: oid2, files: []model.FileStatus{staged("a.txt")}, index: map[string]string{"a.txt": "i2"}, head: commitTo(oid2, "b.txt")}},
			[]string{"commit[commit 2222222] fix", "stage[a.txt@v2 Staged] ", "-[b.txt@v1 Committed]"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := summary(run(t, newTestTracker(), tc.polls...))
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestReconcileHeaderAndLabels(t *testing.T) {
	tr := newTestTracker()
	u := run(t, tr, poll{files: []model.FileStatus{partial("a.txt")}})
	w := u.Worktree
	if w.ID != "p@/w" || w.Branch != "main" || w.Head != "1111111" || len(w.Status) != 1 || !reflect.DeepEqual(w.DirtyAtStart, []string{"a.txt"}) {
		t.Fatalf("header = %+v", w)
	}
	v := u.Events[0].Version
	if v.From != "At startup (dirty)" || !v.Diff.Lazy || !v.StagedDiff.Lazy {
		t.Fatalf("startup version = %+v", v)
	}
	u = run(t, tr, poll{files: []model.FileStatus{staged("a.txt")}, index: map[string]string{"a.txt": "i2"}})
	v = u.Events[0].Version
	if v.From != "HEAD 1111111" || v.To != "index" || v.Diff.Lazy || !v.StagedDiff.Lazy {
		t.Fatalf("staged version = %+v", v)
	}
	if len(u.Worktree.DirtyAtStart) != 0 {
		t.Fatalf("DirtyAtStart re-sent: %v", u.Worktree.DirtyAtStart)
	}

	u = run(t, newTestTracker(), poll{unborn: true, branch: "main"})
	if !u.Worktree.Unborn || u.Worktree.Head != "" {
		t.Fatalf("unborn header = %+v", u.Worktree)
	}
	u = run(t, newTestTracker(), poll{detached: true})
	if !u.Worktree.Detached || u.Worktree.Branch != "(detached)" {
		t.Fatalf("detached header = %+v", u.Worktree)
	}
}

func TestReconcileCommitIsLazy(t *testing.T) {
	u := run(t, newTestTracker(), poll{}, poll{oid: oid2, head: &HeadInfo{OID: oid2, Commits: []CommitInfo{ci(oid2, "x", "a", "b")}}})
	c := u.Events[0].Commit
	if c == nil || c.Parents[0] != "1111111" || len(c.Files) != 2 || !c.Files[0].Diff.Lazy {
		t.Fatalf("commit = %+v", c)
	}
	if a := u.Events[0].Activity; a.CommitSHA != c.SHA || !reflect.DeepEqual(a.Files, []string{"a", "b"}) {
		t.Fatalf("activity = %+v", a)
	}
}

func TestFailKeepsStatusAndMarksStale(t *testing.T) {
	tr := newTestTracker()
	u := run(t, tr, poll{files: []model.FileStatus{modified("a.txt")}})
	if !tr.worthSending(u) {
		t.Fatal("first update not worth sending")
	}
	f := tr.fail("timed out", rt0.Add(time.Minute))
	if f.Worktree.Err != "timed out" || !f.Worktree.Stale || len(f.Worktree.Status) != 1 || len(f.Events) != 0 {
		t.Fatalf("fail = %+v", f.Worktree)
	}
	if !tr.worthSending(f) {
		t.Fatal("error not worth sending")
	}
	if tr.worthSending(tr.fail("timed out", rt0.Add(2*time.Minute))) {
		t.Fatal("repeated identical error sent again")
	}
	// Recovery clears the error and keeps the version history.
	u = run(t, tr, poll{files: []model.FileStatus{modified("a.txt")}, stat: map[string]string{"a.txt": "s2"}})
	if u.Worktree.Err != "" || u.Worktree.Stale || !tr.worthSending(u) {
		t.Fatalf("recovered = %+v", u.Worktree)
	}
	if got := summary(u); !reflect.DeepEqual(got, []string{"save[a.txt@v2 Uncommitted] "}) {
		t.Fatalf("after recovery %q", got)
	}
}

func TestWorthSendingIgnoresTimings(t *testing.T) {
	tr := newTestTracker()
	a := run(t, tr, poll{})
	if !tr.worthSending(a) {
		t.Fatal("first header not sent")
	}
	b := run(t, tr, poll{})
	b.Worktree.RefreshTook = time.Second
	if tr.worthSending(b) {
		t.Fatal("idle poll is worth sending")
	}
	c := run(t, tr, poll{files: []model.FileStatus{modified("x")}})
	if !tr.worthSending(c) {
		t.Fatal("status change not sent")
	}
}

func TestReconcileStagedDeletionWithUntrackedFile(t *testing.T) {
	u := run(t, newTestTracker(), poll{}, poll{files: []model.FileStatus{fs("x", 'D', '.'), untracked("x")}})
	if len(u.Events) != 1 {
		t.Fatalf("events = %+v", u.Events)
	}
	v := u.Events[0].Version
	if v.State != model.Staged || !v.WorkingUntracked || !v.StagedDiff.Lazy || !v.Diff.Lazy || v.From != "HEAD 1111111" {
		t.Fatalf("version = %+v", v)
	}
}

func TestReconcileCarriesComparisonInputs(t *testing.T) {
	tr := newTestTracker()
	run(t, tr, poll{files: []model.FileStatus{{Path: "b.txt", OrigPath: "a.txt", X: 'R', Y: '.'}}})
	u := run(t, tr, poll{files: []model.FileStatus{{Path: "b.txt", OrigPath: "c.txt", X: 'R', Y: '.'}}})
	if v := u.Events[0].Version; v.OrigPath != "c.txt" {
		t.Fatalf("version = %+v", v)
	}
	u = run(t, tr, poll{oid: oid2, files: []model.FileStatus{{Path: "b.txt", OrigPath: "c.txt", X: 'R', Y: '.'}},
		heads: map[string]string{"b.txt": "h2"}, head: &HeadInfo{OID: oid2, Kind: model.HeadReset, Replaced: 1}})
	if v := u.Events[1].Version; v.From != "HEAD 2222222" || v.Seq != 3 {
		t.Fatalf("after reset = %+v", v)
	}
}

// Each poll records when the previous one ran: what it observed changed
// after that (the agent tracker bounds its evidence to the interval).
func TestReconcileRecordsPreviousPoll(t *testing.T) {
	tr := newTestTracker()
	run(t, tr, poll{})
	if !tr.rec.since.IsZero() {
		t.Fatalf("first poll since %v, want zero", tr.rec.since)
	}
	run(t, tr, poll{}, poll{files: []model.FileStatus{modified("a")}})
	if want := rt0; !tr.rec.since.Equal(want) {
		t.Fatalf("since %v, want %v", tr.rec.since, want)
	}
}

// A new checkout's first content is labelled as what it was created with,
// not as dirty at startup.
func TestReconcileNewCheckoutBaseline(t *testing.T) {
	tr := newTestTracker()
	tr.ident.New = true
	u := run(t, tr, poll{files: []model.FileStatus{modified("a.txt")}})
	if !u.Worktree.New || !reflect.DeepEqual(u.Worktree.DirtyAtStart, []string{"a.txt"}) {
		t.Fatalf("header = %+v", u.Worktree)
	}
	if v := u.Events[0].Version; v.From != "First seen (new worktree)" {
		t.Errorf("version from %q", v.From)
	}
	for _, e := range u.Events {
		if e.Activity.ID != "" && e.Activity.Summary != "1 file when the worktree was first seen" {
			t.Errorf("activity summary %q", e.Activity.Summary)
		}
	}
}
