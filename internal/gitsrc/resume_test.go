package gitsrc

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// resumeOf is what a journal would give back for the tracker's state.
func resumeOf(t *tracker, lastSeen time.Time) Resume {
	r := Resume{ID: t.ident.ID, Head: HeadState{OID: t.snap.OID, Branch: t.snap.Branch, Detached: t.snap.Detached, Unborn: t.snap.Unborn},
		Seq: map[string]int{}, Latest: map[string]model.FileVersion{}, Acts: t.acts, LastSeen: lastSeen}
	for k, v := range t.seq {
		r.Seq[k] = v
	}
	for _, e := range t.snap.entries() {
		fp := t.fp[e.Path]
		r.Paths = append(r.Paths, PathState{FileStatus: e.FileStatus, AlsoUntracked: e.alsoUntracked,
			HeadOID: fp.HeadOID, IndexOID: fp.IndexOID, Work: fp.Work})
		if v, ok := t.latest[e.Path]; ok {
			r.Latest[e.Path] = v
			if v.From == startupFrom {
				r.DirtyAtStart = append(r.DirtyAtStart, e.Path)
			}
		}
	}
	return r
}

func restart(tr *tracker, lastSeen time.Time) *tracker {
	return newTracker(model.Worktree{ID: "p@/w", Project: "p", Path: "/w"}, resumeOf(tr, lastSeen))
}

func TestResume(t *testing.T) {
	dirtyA := poll{files: []model.FileStatus{modified("a.txt"), modified("b.txt")}}
	tests := []struct {
		name  string
		after poll // first poll after the restart
		want  []string
	}{
		{"unchanged dirty keeps its version", dirtyA, nil},
		{"changed while not running", poll{files: dirtyA.files, stat: map[string]string{"a.txt": "s2"}},
			[]string{"save[a.txt@v2 Uncommitted] 1 file " + resumedFrom}},
		{"staged while not running", poll{files: []model.FileStatus{staged("a.txt"), modified("b.txt")}, index: map[string]string{"a.txt": "i2"}},
			[]string{"save[a.txt@v2 Staged] 1 file " + resumedFrom}},
		{"cleaned while not running", poll{files: []model.FileStatus{modified("b.txt")}},
			[]string{"-[a.txt@v1 Resolved]"}},
		{"new file while not running", poll{files: append(dirtyA.files, untracked("n.txt"))},
			[]string{"save[n.txt@v1 Untracked] 1 file " + resumedFrom}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTestTracker()
			run(t, tr, dirtyA)
			tr2 := restart(tr, rt0)
			u := run(t, tr2, tc.after)
			if got := summary(u); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			if !reflect.DeepEqual(u.Worktree.DirtyAtStart, []string{"a.txt", "b.txt"}) {
				t.Errorf("DirtyAtStart = %v, want restored", u.Worktree.DirtyAtStart)
			}
			for _, e := range u.Events {
				if e.Activity.ID != "" && e.Activity.ID != "p@/w#2" {
					t.Errorf("activity ID %q, want numbering to continue at #2", e.Activity.ID)
				}
			}
		})
	}
}

func TestResumeSeqContinuesAndDirtyAtStartOnlyFirst(t *testing.T) {
	tr := newTestTracker()
	run(t, tr, poll{files: []model.FileStatus{modified("a.txt")}}, poll{}) // a.txt v1, then resolved
	tr2 := restart(tr, rt0)
	u := run(t, tr2, poll{files: []model.FileStatus{modified("a.txt")}})
	if got := summary(u); !reflect.DeepEqual(got, []string{"save[a.txt@v2 Uncommitted] 1 file " + resumedFrom}) {
		t.Fatalf("got %q", got)
	}
	if len(u.Worktree.DirtyAtStart) != 0 {
		t.Fatalf("DirtyAtStart = %v after a restart with nothing dirty at first enrollment", u.Worktree.DirtyAtStart)
	}
	v := u.Events[0].Version
	if v.From != resumedFrom || !tr2.rec.versions[0].Resumed || tr2.rec.versions[0].AtStartup {
		t.Fatalf("version %+v record %+v", v, tr2.rec.versions[0])
	}
}

func TestResumeGap(t *testing.T) {
	tr := newTestTracker()
	run(t, tr, poll{})
	last := rt0.Add(-2 * time.Hour)
	u := run(t, restart(tr, last), poll{})
	if len(u.Events) != 1 || u.Events[0].Activity.Type != model.ActivityGap {
		t.Fatalf("events = %+v", u.Events)
	}
	a := u.Events[0].Activity
	if !a.Start.Equal(last) || !a.End.Equal(rt0) || !strings.HasPrefix(a.Summary, notRunning+" ") {
		t.Fatalf("gap = %+v", a)
	}
	// A short stop is no gap.
	if u := run(t, restart(tr, rt0.Add(-offlineAfter)), poll{}); len(u.Events) != 0 {
		t.Fatalf("short stop: %+v", u.Events)
	}
}

func TestRecordOnlyWhatChanged(t *testing.T) {
	tr := newTestTracker()
	run(t, tr, poll{})
	if !tr.rec.head || len(tr.rec.versions) != 0 {
		t.Fatalf("clean startup record = %+v, want the head only", tr.rec)
	}
	run(t, tr, poll{})
	if !tr.rec.empty() {
		t.Fatalf("idle poll record = %+v", tr.rec)
	}
	run(t, tr, poll{files: []model.FileStatus{modified("a.txt")}})
	if r := tr.rec; r.head || len(r.versions) != 1 || len(r.obs) != 1 || !reflect.DeepEqual(r.paths, []string{"a.txt"}) {
		t.Fatalf("edit record = %+v", r)
	}
	run(t, tr, poll{})
	if r := tr.rec; len(r.versions) != 1 || r.versions[0].New || !reflect.DeepEqual(r.gone, []string{"a.txt"}) {
		t.Fatalf("revert record = %+v", r)
	}
}

func TestSpan(t *testing.T) {
	a := time.Date(2026, 12, 10, 14, 2, 0, 0, time.Local)
	if got := span(a, a.Add(98*time.Minute)); got != "14:02–15:40" {
		t.Errorf("same day = %q", got)
	}
	if got := span(a, a.Add(24*time.Hour)); got != "Dec 10 14:02 – Dec 11 14:02" {
		t.Errorf("two days = %q", got)
	}
}
