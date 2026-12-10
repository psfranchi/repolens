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
)

var rt0 = time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

// poll is one observed state: snapshot files with their working-file stats.
type poll struct {
	oid      string
	branch   string
	detached bool
	unborn   bool
	files    []model.FileStatus
	stat     map[string]string // path → stat; default "s1"
	index    map[string]string // path → index OID; default "i1"
	head     *HeadInfo
}

func (p poll) snapshot() (Snapshot, map[string]Fingerprint) {
	s := Snapshot{OID: p.oid, Branch: p.branch, Detached: p.detached, Unborn: p.unborn, Files: p.files, IndexOID: map[string]string{}}
	if s.OID == "" && !s.Unborn {
		s.OID = oid1
	}
	if s.Branch == "" && !s.Detached {
		s.Branch = "main"
	}
	fp := map[string]Fingerprint{}
	for _, f := range p.files {
		st, ix := "s1", "i1"
		if v, ok := p.stat[f.Path]; ok {
			st = v
		}
		if v, ok := p.index[f.Path]; ok {
			ix = v
		}
		fp[f.Path] = Fingerprint{X: f.X, Y: f.Y, IndexOID: ix, Stat: st}
	}
	return s, fp
}

func newTestTracker() *tracker {
	return newTracker(model.Worktree{ID: "p@/w", Project: "p", Path: "/w"})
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
		return &HeadInfo{OID: oid, Parents: []string{oid1}, Subject: "fix", Author: "T", Files: files, Ahead: 1}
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
			{oid: oid2, head: &HeadInfo{OID: oid2, Parents: []string{"x"}, Subject: "last", Ahead: 3}}},
			[]string{"commit[commit 2222222] last (+2 earlier commits; M3 lists them)"}},
		{"revert", []poll{{files: []model.FileStatus{modified("a.txt")}}, {}},
			[]string{"-[a.txt@v1 Resolved]"}},
		{"delete", []poll{{}, {files: []model.FileStatus{fs("a.txt", '.', 'D')}, stat: map[string]string{"a.txt": "absent"}}},
			[]string{"save[a.txt@v1 Uncommitted] "}},
		{"rename", []poll{{}, {files: []model.FileStatus{{Path: "b.txt", OrigPath: "a.txt", X: 'R', Y: '.'}}}},
			[]string{"save[b.txt@v1 Staged] "}},
		{"branch switch", []poll{{}, {oid: oid2, branch: "feat", head: &HeadInfo{OID: oid2}}},
			[]string{"head[] switched to feat at 2222222"}},
		{"reset", []poll{{}, {oid: oid2, head: &HeadInfo{OID: oid2, Parents: []string{"zzz"}}}},
			[]string{"head[] HEAD moved to 2222222 (reset/rebase?)"}},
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
			{oid: oid1, head: &HeadInfo{OID: oid1, Subject: "init", Files: []string{"a.txt"}, Ahead: 1}}},
			[]string{"commit[commit 1111111] init", "-[a.txt@v1 Committed]"}},
		{"staged half committed", []poll{
			{files: []model.FileStatus{partial("a.txt")}},
			{oid: oid2, files: []model.FileStatus{modified("a.txt")}, head: commitTo(oid2, "a.txt")}},
			[]string{"commit[commit 2222222] fix", "-[a.txt@v2 Uncommitted]"}},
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
	u := run(t, newTestTracker(), poll{}, poll{oid: oid2, head: &HeadInfo{OID: oid2, Parents: []string{oid1}, Files: []string{"a", "b"}, Ahead: 1}})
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
