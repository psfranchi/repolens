package model

import (
	"reflect"
	"testing"
)

func TestApplyUpdateUpsertsInArrivalOrder(t *testing.T) {
	s := newTestState()
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "web@/w", Project: "web", Branch: "main"}})
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "api@/a2", Project: "api", Branch: "feat", Linked: true}})
	want := []string{"api:main", "api@/a2", "web@/w"}
	if got := s.WorktreeIDs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("WorktreeIDs = %v, want %v", got, want)
	}
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "web@/w", Project: "web", Branch: "dev"}})
	if w, _ := s.Worktree("web@/w"); w.Branch != "dev" {
		t.Fatalf("branch not updated: %q", w.Branch)
	}
	if got := s.WorktreeIDs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("order changed on update: %v", got)
	}
}

func TestApplyUpdateKeepsDirtyAtStartAndUnseen(t *testing.T) {
	s := NewState()
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "w", Project: "p", DirtyAtStart: []string{"a.go"}}})
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "w", Project: "p", Head: "abc1234"}, Events: []Event{{
		Commit:   &Commit{SHA: "abc1234", Worktree: "w"},
		Activity: Activity{ID: "c1", Worktree: "w", Type: ActivityCommit, CommitSHA: "abc1234"},
	}}})
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "w", Project: "p", Head: "abc1234"}})
	w, _ := s.Worktree("w")
	if !reflect.DeepEqual(w.DirtyAtStart, []string{"a.go"}) || !reflect.DeepEqual(w.UnseenCommits, []string{"abc1234"}) {
		t.Fatalf("dirty=%v unseen=%v", w.DirtyAtStart, w.UnseenCommits)
	}
}

func TestApplyUpdateRemoved(t *testing.T) {
	s := newTestState()
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "api@/x", Project: "api"}})
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "web@/w", Project: "web"}})
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "api@/x"}, Removed: true})
	if got := s.WorktreeIDs(); !reflect.DeepEqual(got, []string{"api:main", "web@/w"}) {
		t.Fatalf("after remove: %v", got)
	}
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "web@/w"}, Removed: true})
	if len(s.Projects) != 1 || s.Projects[0].Name != "api" {
		t.Fatalf("empty project kept: %+v", s.Projects)
	}
}

func TestApplySkipsEmptyActivity(t *testing.T) {
	s := newTestState()
	v := s.Versions["b1"]
	v.State = Committed
	s.Apply(Event{Version: &v})
	if len(s.Activities) != 0 {
		t.Fatalf("empty activity appended: %+v", s.Activities)
	}
	if s.Versions["b1"].State != Committed {
		t.Fatal("version not updated")
	}
}

func TestApplyKeepsLoadedDiff(t *testing.T) {
	s := newTestState()
	loaded := Diff{Hunks: []Hunk{{Header: "@@"}}}
	s.SetVersionDiff("b1", false, loaded)
	s.SetVersionDiff("b1", true, Diff{Unavailable: "binary file"})
	v := s.Versions["b1"]
	v.Diff, v.StagedDiff = Diff{Lazy: true}, Diff{Lazy: true}
	s.Apply(Event{Version: &v})
	got := s.Versions["b1"]
	if got.Diff.Lazy || len(got.Diff.Hunks) != 1 || got.StagedDiff.Unavailable != "binary file" {
		t.Fatalf("loaded diff replaced: %+v", got)
	}
}

func TestToReviewDropsCommittedAndResolved(t *testing.T) {
	s := newTestState()
	b, m := s.Versions["b1"], s.Versions["m1"]
	b.State, m.State = Committed, Resolved
	s.Versions["b1"], s.Versions["m1"] = b, m
	if got := s.ToReview("api:main"); len(got) != 0 {
		t.Fatalf("ToReview = %+v, want none", got)
	}
	u := FileVersion{ID: "u1", Worktree: "api:main", Path: "new.go", Seq: 1, State: Untracked}
	s.Versions["u1"] = u
	if got := s.ToReview("api:main"); len(got) != 1 || got[0].ID != "u1" {
		t.Fatalf("untracked not to review: %+v", got)
	}
}

func TestSetCommitFileDiff(t *testing.T) {
	s := newTestState()
	s.Commits["c"] = Commit{SHA: "c", Files: []FilePatch{{Path: "a", Diff: Diff{Lazy: true}}, {Path: "b", Diff: Diff{Lazy: true}}}}
	s.SetCommitFileDiff("c", "b", Diff{Unavailable: "binary file"})
	s.SetCommitFileDiff("missing", "b", Diff{})
	c := s.Commits["c"]
	if !c.Files[0].Diff.Lazy || c.Files[1].Diff.Unavailable != "binary file" {
		t.Fatalf("files = %+v", c.Files)
	}
}

func TestStatusCounts(t *testing.T) {
	w := Worktree{Status: []FileStatus{
		{Path: "s", X: 'M', Y: '.'},
		{Path: "p", X: 'M', Y: 'M'},
		{Path: "m", X: '.', Y: 'M'},
		{Path: "u", X: '?', Y: '?', Untracked: true},
		{Path: "c", X: 'U', Y: 'U', Conflict: true},
	}}
	st, un, ut, co := w.StatusCounts()
	if st != 2 || un != 2 || ut != 1 || co != 1 {
		t.Fatalf("counts = %d %d %d %d", st, un, ut, co)
	}
}
