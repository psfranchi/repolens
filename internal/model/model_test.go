package model

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

func version(id, wt, path string, seq int, at time.Time) FileVersion {
	return FileVersion{ID: id, Worktree: wt, Path: path, Seq: seq, ObservedAt: at, From: "HEAD"}
}

func newTestState() *State {
	s := NewState()
	s.Projects = []Project{{Name: "api", Worktrees: []Worktree{{ID: "api:main", Project: "api", Branch: "main"}}}}
	for _, v := range []FileVersion{
		version("b1", "api:main", "bucket.go", 1, t0),
		version("m1", "api:main", "middleware.go", 1, t0.Add(time.Minute)),
	} {
		s.Versions[v.ID] = v
	}
	return s
}

func TestUnreadCountAndLatestVersion(t *testing.T) {
	s := newTestState()
	if got := s.UnreadCount("api:main"); got != 2 {
		t.Fatalf("UnreadCount = %d, want 2", got)
	}
	v2 := version("b2", "api:main", "bucket.go", 2, t0.Add(2*time.Minute))
	s.Apply(Event{Version: &v2, Activity: Activity{ID: "a", Worktree: "api:main"}})
	latest, ok := s.LatestVersion("api:main", "bucket.go")
	if !ok || latest.ID != "b2" {
		t.Fatalf("LatestVersion = %q, want b2", latest.ID)
	}
	if got := s.UnreadCount("api:main"); got != 2 {
		t.Fatalf("UnreadCount after second version = %d, want 2 (one per path)", got)
	}
	if got := s.UnreadCount("web:main"); got != 0 {
		t.Fatalf("UnreadCount(other worktree) = %d, want 0", got)
	}
}

func TestMarkReviewedOnlyMarksThatVersion(t *testing.T) {
	s := newTestState()
	if !s.MarkReviewed("b1") {
		t.Fatal("MarkReviewed(b1) = false")
	}
	if got := s.UnreadCount("api:main"); got != 1 {
		t.Fatalf("UnreadCount after reviewing b1 = %d, want 1", got)
	}
	v2 := version("b2", "api:main", "bucket.go", 2, t0.Add(2*time.Minute))
	s.Apply(Event{Version: &v2, Activity: Activity{ID: "a", Worktree: "api:main"}})

	if s.IsReviewed(v2) {
		t.Error("v2 reported reviewed after only v1 was marked")
	}
	if !s.IsReviewed(s.Versions["b1"]) {
		t.Error("v1 no longer reviewed")
	}
	queue := s.ToReview("api:main")
	if len(queue) != 2 || queue[0].ID != "b2" {
		t.Fatalf("ToReview = %+v, want b2 then m1", queue)
	}
	from, _ := s.Comparison(v2)
	if from != "Reviewed v1" {
		t.Errorf("Comparison from = %q, want %q", from, "Reviewed v1")
	}
	if s.MarkReviewed("missing") {
		t.Error("MarkReviewed(missing) = true")
	}
}

func TestComparisonLabels(t *testing.T) {
	s := newTestState()
	from, to := s.Comparison(s.Versions["b1"])
	if from != "HEAD" || to != "observed 14:00:00" {
		t.Errorf("first version = %q → %q", from, to)
	}
	v2 := version("b2", "api:main", "bucket.go", 2, t0.Add(2*time.Minute))
	s.Versions["b2"] = v2
	from, _ = s.Comparison(v2)
	if from != "v1 (observed 14:00:00)" {
		t.Errorf("unreviewed prior from = %q", from)
	}
	idx := FileVersion{ID: "x", Worktree: "api:main", Path: "x.go", Seq: 1, From: "Index", To: "working tree"}
	if from, to := s.Comparison(idx); from != "Index" || to != "working tree" {
		t.Errorf("explicit labels = %q → %q", from, to)
	}
}

func TestApplyCommitIsUnseenUntilOpened(t *testing.T) {
	s := newTestState()
	s.Apply(Event{
		Commit:   &Commit{SHA: "a1b2c3d", Worktree: "api:main", Parents: []string{"0000000"}},
		Activity: Activity{ID: "c", Worktree: "api:main", Type: ActivityCommit, CommitSHA: "a1b2c3d", End: t0},
	})
	w, _ := s.Worktree("api:main")
	if w.Head != "a1b2c3d" || len(w.UnseenCommits) != 1 {
		t.Fatalf("after commit: head=%q unseen=%v", w.Head, w.UnseenCommits)
	}
	s.MarkCommitSeen("a1b2c3d")
	if len(w.UnseenCommits) != 0 {
		t.Fatalf("unseen after MarkCommitSeen = %v", w.UnseenCommits)
	}
}

func TestTimelineNewestFirst(t *testing.T) {
	s := newTestState()
	s.Activities = []Activity{
		{ID: "old", Worktree: "api:main", End: t0},
		{ID: "other", Worktree: "web:main", End: t0.Add(time.Hour)},
		{ID: "new", Worktree: "api:main", End: t0.Add(time.Minute)},
	}
	tl := s.Timeline("api:main")
	if len(tl) != 2 || tl[0].ID != "new" || tl[1].ID != "old" {
		t.Fatalf("Timeline = %+v", tl)
	}
	if a, ok := s.LastActivity("api:main"); !ok || a.ID != "new" {
		t.Fatalf("LastActivity = %+v", a)
	}
}

func TestGroupSaves(t *testing.T) {
	var saves []Save
	for i := 0; i < 6; i++ {
		saves = append(saves, Save{Worktree: "api:main", Path: "bucket.go", At: t0.Add(time.Duration(i*8) * time.Second), Source: SourceManual})
	}
	saves = append(saves, Save{Worktree: "api:main", Path: "bucket.go", At: t0.Add(5 * time.Minute), Source: SourceManual})
	got := GroupSaves(saves, 15*time.Second, "s")
	if len(got) != 2 {
		t.Fatalf("groups = %d, want 2", len(got))
	}
	if len(got[0].Saves) != 6 || got[0].End.Sub(got[0].Start) != 40*time.Second {
		t.Errorf("first group = %d saves over %s", len(got[0].Saves), got[0].End.Sub(got[0].Start))
	}
	if got[0].ID != "s-1" || got[1].ID != "s-2" {
		t.Errorf("ids = %q, %q", got[0].ID, got[1].ID)
	}
}

func TestParseHunks(t *testing.T) {
	h := ParseHunks(`
@@ -1,3 +1,3 @@ func x()
 a
-b
+c
@@ -9 +9 @@
+d
`)
	if len(h) != 2 || len(h[0].Lines) != 3 || h[0].Lines[1].Kind != '-' || h[0].Lines[2].Text != "c" {
		t.Fatalf("ParseHunks = %+v", h)
	}
	if !h[1].Lines[0].Changed() || h[0].Lines[0].Changed() {
		t.Error("Changed() wrong")
	}
}

func TestMarkReviewedOlderVersionKeepsPointer(t *testing.T) {
	s := newTestState()
	v2 := version("b2", "api:main", "bucket.go", 2, t0.Add(2*time.Minute))
	s.Apply(Event{Version: &v2, Activity: Activity{ID: "a", Worktree: "api:main"}})
	s.MarkReviewed("b2")
	s.MarkReviewed("b1") // re-reviewing the old version
	if id, _ := s.ReviewedVersion("api:main", "bucket.go"); id != "b2" {
		t.Fatalf("review pointer = %q, want b2", id)
	}
	if !s.IsReviewed(s.Versions["b2"]) {
		t.Fatal("v2 unread again after re-reviewing v1")
	}
}

func TestHistoryEvents(t *testing.T) {
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	s := NewState()
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "w", Project: "p", Head: "aaaaaaa"}})
	for _, c := range []Event{
		{Commit: &Commit{SHA: "bbbbbbb", Worktree: "w"}, Restored: true},
		{Commit: &Commit{SHA: "ccccccc", Worktree: "w", Backfilled: true}},
	} {
		s.Apply(c)
	}
	if w, _ := s.Worktree("w"); w.Head != "aaaaaaa" || len(w.UnseenCommits) != 0 {
		t.Fatalf("restored/backfilled commits changed the worktree: %+v", w)
	}
	// Same end time: the activity added last first, gaps below.
	for _, a := range []Activity{
		{ID: "gap", Worktree: "w", Type: ActivityGap, End: at},
		{ID: "c1", Worktree: "w", Type: ActivityCommit, End: at},
		{ID: "c2", Worktree: "w", Type: ActivityCommit, End: at},
		{ID: "old", Worktree: "w", Type: ActivitySave, End: at.Add(-time.Minute)},
	} {
		s.Apply(Event{Activity: a})
	}
	var ids []string
	for _, a := range s.Timeline("w") {
		ids = append(ids, a.ID)
	}
	if strings.Join(ids, ",") != "c2,c1,gap,old" {
		t.Fatalf("timeline = %v", ids)
	}
	s.Apply(Event{Version: &FileVersion{ID: "v1", Worktree: "w", Path: "a", Seq: 1}})
	s.RestoreReview("w", "a", "v1")
	if id, ok := s.ReviewedVersion("w", "a"); !ok || id != "v1" {
		t.Fatalf("restored pointer = %q %v", id, ok)
	}
}

func TestReattributeInPlace(t *testing.T) {
	s := newTestState()
	s.Apply(Event{Activity: Activity{ID: "a1", Worktree: "api:main", Type: ActivitySave, Source: SourceUnknown}})
	s.Apply(Event{Activity: Activity{ID: "a2", Worktree: "api:main", Type: ActivitySave, Source: SourceUnknown}})
	s.Apply(Event{Reattribute: &Reattribution{Activity: "a1", Source: SourceClaude, Attribution: AttributionReported}})
	s.Apply(Event{Reattribute: &Reattribution{Activity: "missing", Source: SourceCodex}})
	if len(s.Activities) != 2 {
		t.Fatalf("re-attribution added activities: %d", len(s.Activities))
	}
	a1, _ := s.Activity("a1")
	a2, _ := s.Activity("a2")
	if a1.Source != SourceClaude || a1.Attribution != AttributionReported {
		t.Errorf("a1 = %s/%s, want claude/reported", a1.Source, a1.Attribution)
	}
	if a2.Source != SourceUnknown || a2.Attribution != "" {
		t.Errorf("a2 changed: %s/%s", a2.Source, a2.Attribution)
	}
}

// A re-attribution that reaches the state before its activity waits for
// it (S8): the attribution was saved, the UI must show it.
func TestReattributeBeforeActivity(t *testing.T) {
	s := newTestState()
	s.Apply(Event{Reattribute: &Reattribution{Activity: "a1", Source: SourceClaude, Attribution: AttributionDuringTurn, Turns: []string{"t1"}}})
	s.Apply(Event{Reattribute: &Reattribution{Activity: "a1", Source: SourceClaude, Attribution: AttributionReported, Turns: []string{"t1"}}})
	if len(s.Activities) != 0 {
		t.Fatalf("re-attribution added activities: %+v", s.Activities)
	}
	s.Apply(Event{Activity: Activity{ID: "a1", Worktree: "api:main", Type: ActivitySave, Source: SourceUnknown}})
	a1, _ := s.Activity("a1")
	if a1.Source != SourceClaude || a1.Attribution != AttributionReported || len(a1.Turns) != 1 {
		t.Errorf("a1 = %+v, want claude/reported linked to t1", a1)
	}
	// Applied once: a later copy of the activity is not re-attributed.
	s.Apply(Event{Activity: Activity{ID: "a2", Worktree: "api:main", Type: ActivitySave, Source: SourceUnknown}})
	if a2, _ := s.Activity("a2"); a2.Source != SourceUnknown {
		t.Errorf("a2 = %+v", a2)
	}
}

// A commit one worktree saw land stays a live commit when another worktree
// sharing the history lists it as backfill at its enrollment (D1: live
// commits showed [pre]).
func TestBackfillNeverDowngradesLiveCommit(t *testing.T) {
	s := NewState()
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "main", Project: "p"}})
	s.ApplyUpdate(Update{Worktree: Worktree{ID: "linked", Project: "p", Linked: true}})
	s.Apply(Event{Commit: &Commit{SHA: "3b340b3", Worktree: "main", Subject: "s"}})
	s.Apply(Event{Commit: &Commit{SHA: "3b340b3", Worktree: "linked", Subject: "s", Backfilled: true}})
	if c := s.Commits["3b340b3"]; c.Backfilled || c.Worktree != "main" {
		t.Fatalf("live commit overwritten by a backfill: %+v", c)
	}
	// Backfilled first, then seen landing elsewhere: no longer [pre].
	s.Apply(Event{Commit: &Commit{SHA: "aaaaaaa", Worktree: "linked", Backfilled: true}})
	s.Apply(Event{Commit: &Commit{SHA: "aaaaaaa", Worktree: "main"}})
	if c := s.Commits["aaaaaaa"]; c.Backfilled {
		t.Fatalf("commit seen landing still backfilled: %+v", c)
	}
}
