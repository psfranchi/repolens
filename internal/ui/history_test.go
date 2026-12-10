package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

func TestRestoredEventsAddNoNewCounts(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	v2 := liveVersion(liveA, "a.go", 2, model.Uncommitted, fixedNow)
	c := model.Commit{SHA: "fff0000", Worktree: liveA, Subject: "old", Time: fixedNow}
	send(m, model.Update{Worktree: liveWorktree(liveA, "alpha", "main", false), Events: []model.Event{
		{Version: &v2, Activity: model.Activity{ID: "a#9", Worktree: liveA, Type: model.ActivitySave, End: fixedNow,
			VersionIDs: []string{v2.ID}, Files: []string{"a.go"}}, Restored: true},
		{Commit: &c, Activity: model.Activity{ID: "a#10", Worktree: liveA, Type: model.ActivityCommit, End: fixedNow,
			CommitSHA: c.SHA}, Restored: true},
	}})
	w, _ := m.st.Worktree(liveA)
	if len(m.unacked) != 0 || len(w.UnseenCommits) != 0 || w.Head == c.SHA {
		t.Fatalf("restored events counted: unacked %v worktree %+v", m.unacked, w)
	}
	if m.pos(liveA).cursor == "a#10" || m.pos(liveA).cursor == "a#9" {
		t.Fatalf("restored event moved the cursor to %q", m.pos(liveA).cursor)
	}
}

func TestGapAndHeadKindRows(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	send(m, model.Update{Worktree: liveWorktree(liveA, "alpha", "main", false), Events: []model.Event{
		{Activity: model.Activity{ID: "a#2", Worktree: liveA, Type: model.ActivityGap, Start: fixedNow.Add(-time.Hour),
			End: fixedNow.Add(-time.Minute), Summary: "RepoLens was not running 13:20–14:19"}},
		{Activity: model.Activity{ID: "a#3", Worktree: liveA, Type: model.ActivityHead, End: fixedNow, HeadKind: model.HeadReset,
			Summary: "reset back 2 commits to abc1234"}},
	}})
	press(m, "enter")
	mustContain(t, m, "── RepoLens was not running 13:20–14:19 ──", "[reset] reset back 2 commits")
	press(m, "3") // the commits filter keeps gaps
	mustContain(t, m, "RepoLens was not running")
	for _, l := range strings.Split(screenText(m), "\n") {
		if ansi.StringWidth(l) > 80 {
			t.Errorf("line over 80 cells: %q", l)
		}
	}
}

// taggedSource answers like a history-backed collector: frozen for v1,
// live for the latest, and a version comparison.
type taggedSource struct{ calls []model.DiffRequest }

func (s *taggedSource) load(_ context.Context, r model.DiffRequest) model.Diff {
	s.calls = append(s.calls, r)
	switch {
	case r.Side == model.SidePrior:
		return model.Diff{Hunks: model.ParseHunks("@@ -1 +1 @@\n-v1 text\n+v2 text"), Tag: "frozen 14:19"}
	case r.VersionSeq == 1:
		return model.Diff{Hunks: model.ParseHunks("@@ -1 +1 @@\n-old\n+first"), Tag: "frozen 14:19"}
	}
	return model.Diff{Hunks: model.ParseHunks("@@ -1 +1 @@\n-old\n+second"), Tag: "live"}
}

func TestHistoryDiffScreen(t *testing.T) {
	st := model.NewState()
	src := &taggedSource{}
	var reviewed []string
	st.ApplyUpdate(saveUpdate(liveWorktree(liveA, "alpha", "main", false), liveVersion(liveA, "a.go", 1, model.Uncommitted,
		fixedNow.Add(-time.Minute)), "a#1"))
	m := New(Config{State: st, Now: fixedNow, Live: true, LoadDiff: src.load, Source: "live: 1 repo", Interval: time.Second,
		OnReviewed: func(id string) { reviewed = append(reviewed, id) }})
	send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	pressRun(m, "enter", "enter")
	mustContain(t, m, "[frozen 14:19]", "+ first")
	if src.calls[0].VersionID != model.VersionID(liveA, "a.go", 1) {
		t.Fatalf("request = %+v", src.calls[0])
	}
	pressRun(m, "r")
	if len(reviewed) != 1 || reviewed[0] != model.VersionID(liveA, "a.go", 1) {
		t.Fatalf("OnReviewed calls = %v", reviewed)
	}

	// v2 arrives while v1 is open: v1 stays, with a hint and a jump key.
	v2 := liveVersion(liveA, "a.go", 2, model.Uncommitted, fixedNow)
	send(m, saveUpdate(liveWorktree(liveA, "alpha", "main", false), v2, "a#2"))
	mustContain(t, m, "+ first", "newer v2 unread · v to jump", "v newest version")
	pressRun(m, "v")
	mustContain(t, m, "+ second", "[live]", "showing the newest version, v2")
	if strings.Contains(screenText(m), "newer v2") {
		t.Error("newer hint on the newest version")
	}

	// Comparison with the reviewed version, and back.
	pressRun(m, "c")
	mustContain(t, m, "Reviewed v1 → v2 (observed 14:20:00)", "+ v2 text")
	last := src.calls[len(src.calls)-1]
	if last.Side != model.SidePrior || last.Base != model.VersionID(liveA, "a.go", 1) || last.VersionID != v2.ID {
		t.Fatalf("comparison request = %+v", last)
	}
	pressRun(m, "c")
	mustContain(t, m, "+ second")
	if len(reviewed) != 1 {
		t.Fatalf("OnReviewed called without a mark: %v", reviewed)
	}
}

func TestNoticeInStatusLine(t *testing.T) {
	m, _ := newLive(t, 140, 24)
	send(m, model.Notice{Text: "history not saved: disk full"})
	mustContain(t, m, "history not saved: disk full")
}

func TestOpeningUnseenCommitCallsOnCommitSeen(t *testing.T) {
	st := model.NewState()
	var seen []string
	st.ApplyUpdate(model.Update{Worktree: liveWorktree(liveA, "alpha", "main", false)})
	m := New(Config{State: st, Now: fixedNow, Live: true, LoadDiff: (&fakeSource{}).load, Interval: time.Second,
		OnCommitSeen: func(wt, sha string) { seen = append(seen, wt+" "+sha) }})
	c := model.Commit{SHA: "abc1234", Worktree: liveA, Subject: "s", Time: fixedNow}
	send(m, model.Update{Worktree: liveWorktree(liveA, "alpha", "main", false), Events: []model.Event{{Commit: &c,
		Activity: model.Activity{ID: "a#1", Worktree: liveA, Type: model.ActivityCommit, End: fixedNow, CommitSHA: c.SHA}}}})
	pressRun(m, "enter", "enter", "esc", "enter")
	if len(seen) != 1 || seen[0] != liveA+" abc1234" {
		t.Fatalf("OnCommitSeen calls = %v", seen)
	}
}
