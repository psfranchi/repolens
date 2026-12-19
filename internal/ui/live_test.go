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

// Live worktree IDs are opaque project@path strings.
const (
	liveA    = "alpha@/src/alpha"
	liveAFix = "alpha@/src/alpha-fix"
	liveB    = "beta@/src/beta"
)

type fakeSource struct{ calls []model.DiffRequest }

func (f *fakeSource) load(_ context.Context, r model.DiffRequest) model.Diff {
	f.calls = append(f.calls, r)
	text := "@@ -1 +1 @@\n-old\n+new " + r.Path
	if r.Side == model.SideStaged {
		text = "@@ -1 +1 @@\n-head\n+index " + r.Path
	}
	return model.Diff{Hunks: model.ParseHunks(text)}
}

func liveWorktree(id, project, branch string, linked bool, status ...model.FileStatus) model.Worktree {
	return model.Worktree{ID: id, Project: project, Branch: branch, Path: strings.TrimPrefix(id, project+"@"),
		Linked: linked, Head: "abc1234", Status: status, RefreshTook: 14 * time.Millisecond}
}

func liveVersion(wt, path string, seq int, state model.CommitState, at time.Time) model.FileVersion {
	v := model.FileVersion{ID: model.VersionID(wt, path, seq), Worktree: wt, Path: path, Seq: seq, ObservedAt: at,
		State: state, From: "Index", To: "working tree", Diff: model.Diff{Lazy: true}}
	if state == model.PartiallyStaged || state == model.Staged {
		v.From, v.StagedDiff = "HEAD abc1234", model.Diff{Lazy: true}
	}
	if state == model.Staged {
		v.To, v.Diff = "index", model.Diff{}
	}
	return v
}

// saveUpdate is a live update adding one version with its save activity.
func saveUpdate(w model.Worktree, v model.FileVersion, id string) model.Update {
	return model.Update{Worktree: w, Events: []model.Event{{Version: &v, Activity: model.Activity{
		ID: id, Worktree: v.Worktree, Type: model.ActivitySave, Source: model.SourceUnknown,
		Start: v.ObservedAt, End: v.ObservedAt, Saves: []time.Time{v.ObservedAt}, Files: []string{v.Path}, VersionIDs: []string{v.ID}}}}}
}

// newLive returns a live UI over two projects (alpha with a linked worktree,
// beta), each alpha checkout with one modified file.
func newLive(t *testing.T, w, h int) (*Model, *fakeSource) {
	t.Helper()
	st := model.NewState()
	src := &fakeSource{}
	at := fixedNow.Add(-time.Minute)
	st.ApplyUpdate(saveUpdate(liveWorktree(liveA, "alpha", "main", false, model.FileStatus{Path: "a.go", X: '.', Y: 'M'}),
		liveVersion(liveA, "a.go", 1, model.Uncommitted, at), "a#1"))
	st.ApplyUpdate(saveUpdate(liveWorktree(liveAFix, "alpha", "fix", true, model.FileStatus{Path: "f.go", X: '.', Y: 'M'}),
		liveVersion(liveAFix, "f.go", 1, model.Uncommitted, at), "f#1"))
	st.ApplyUpdate(model.Update{Worktree: liveWorktree(liveB, "beta", "main", false)})
	m := New(Config{State: st, Now: fixedNow, Live: true, LoadDiff: src.load, Source: "live: 2 repos", Interval: time.Second})
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m, src
}

// send delivers a message and runs the commands it returns (lazy loads),
// feeding their results back.
func send(m *Model, msg tea.Msg) int {
	_, cmd := m.Update(msg)
	return run(m, cmd)
}

func run(m *Model, cmd tea.Cmd) int {
	if cmd == nil {
		return 0
	}
	switch msg := cmd().(type) {
	case nil:
		return 0
	case tea.BatchMsg:
		n := 0
		for _, c := range msg {
			n += run(m, c)
		}
		return n
	default:
		return 1 + send(m, msg)
	}
}

func pressRun(m *Model, keys ...string) {
	for _, k := range keys {
		send(m, keyMsg(k))
	}
}

func TestLiveHeaderStatusAndLabels(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	b := model.Worktree{ID: liveB, Project: "beta", Branch: "(detached)", Path: "/src/beta", Head: "def5678", Detached: true,
		Status: []model.FileStatus{
			{Path: "s", X: 'M', Y: '.'}, {Path: "p", X: 'M', Y: 'M'}, {Path: "u", X: '?', Y: '?', Untracked: true},
			{Path: "c", X: 'U', Y: 'U', Conflict: true}},
		Err: "fatal: index file corrupt", Stale: true}
	send(m, model.Update{Worktree: b})
	got := screenText(m)
	for _, want := range []string{"live: 2 repos", "poll 1s · last 14ms", "[linked]", "HEAD def5678",
		"[2 staged]", "[1 modified]", "[1 untracked]", "[1 conflicted]", "[detached]", "[error: fatal: index file", "[stale]"} {
		if !strings.Contains(got, want) {
			t.Errorf("screen lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"script", "next scripted event"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("live screen shows %q:\n%s", unwanted, got)
		}
	}
	send(m, model.Update{Worktree: model.Worktree{ID: liveB, Project: "beta", Branch: "main", Unborn: true}})
	mustContain(t, m, "[no commits]")
	if strings.Contains(screenText(m), "[stale]") {
		t.Error("stale kept after a successful refresh")
	}
}

func TestLiveCleanOnlyWithoutStatusAndUnread(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	rows := func() []string {
		var out []string
		for _, l := range strings.Split(screenText(m), "\n") {
			if strings.Contains(l, "main") {
				out = append(out, l)
			}
		}
		return out
	}
	if r := rows(); len(r) != 2 || !strings.Contains(r[0], "1 to review") || !strings.Contains(r[1], "clean") {
		t.Fatalf("rows = %q", r)
	}
	m.st.MarkReviewed(model.VersionID(liveA, "a.go", 1))
	if r := rows(); strings.Contains(r[0], "clean") || !strings.Contains(r[0], "reviewed") {
		t.Fatalf("dirty but reviewed row = %q", r[0])
	}
}

func TestLiveUpdateKeepsCursorAndOpenDiff(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	pressRun(m, "enter", "f", "enter") // alpha main timeline, paused → a.go diff
	if len(m.stack) != 1 {
		t.Fatal("diff not open")
	}
	before := m.stack[0]
	cursor := m.pos(liveA).cursor
	// A new version of the open file and a save in another worktree.
	v2 := liveVersion(liveA, "a.go", 2, model.Uncommitted, fixedNow)
	send(m, saveUpdate(liveWorktree(liveA, "alpha", "main", false, model.FileStatus{Path: "a.go", X: '.', Y: 'M'}), v2, "a#2"))
	send(m, saveUpdate(liveWorktree(liveAFix, "alpha", "fix", true), liveVersion(liveAFix, "g.go", 1, model.Uncommitted, fixedNow), "f#2"))
	top := m.stack[len(m.stack)-1]
	if len(m.stack) != 1 || top.files[top.idx] != before.files[before.idx] || top.scroll != before.scroll {
		t.Fatalf("open diff moved: %+v → %+v", before, top)
	}
	mustContain(t, m, "newer v2 unread")
	press(m, "esc")
	if m.pos(liveA).cursor != cursor || m.overview != liveA {
		t.Fatalf("cursor %q overview %q, want %q on %q", m.pos(liveA).cursor, m.overview, cursor, liveA)
	}
	if m.unacked["a#2"] != true || m.unacked["f#2"] != true {
		t.Fatalf("live events not counted as new: %v", m.unacked)
	}
}

func TestLiveFollowingMovesCursorLikeScript(t *testing.T) {
	m, _ := newLive(t, 140, 40)
	press(m, "enter") // focus alpha main timeline
	v2 := liveVersion(liveA, "a.go", 2, model.Uncommitted, fixedNow)
	send(m, saveUpdate(liveWorktree(liveA, "alpha", "main", false), v2, "a#2"))
	// a#2 saves a.go again right after a#1: one row (see shapeRows).
	if m.rowOf(m.pos(liveA).cursor) != m.rowOf("a#2") || m.visible()[0].ID != m.pos(liveA).cursor || len(m.unacked) != 0 {
		t.Fatalf("following: cursor %q unacked %v", m.pos(liveA).cursor, m.unacked)
	}
	// A version changing state carries no activity: nothing moves or counts.
	v2.State = model.Committed
	send(m, model.Update{Worktree: liveWorktree(liveA, "alpha", "main", false), Events: []model.Event{{Version: &v2}}})
	if m.rowOf(m.pos(liveA).cursor) != m.rowOf("a#2") || len(m.unacked) != 0 || len(m.st.Timeline(liveA)) != 2 {
		t.Fatalf("state-only event: cursor %q unacked %v", m.pos(liveA).cursor, m.unacked)
	}
}

func TestLiveRemovedWorktreeSelectsNeighbour(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	press(m, "j") // alpha fix
	if m.overview != liveAFix {
		t.Fatalf("setup: selected %q", m.overview)
	}
	pressRun(m, "enter", "enter") // its diff
	send(m, model.Update{Worktree: model.Worktree{ID: liveAFix}, Removed: true})
	if m.overview != liveB || len(m.stack) != 0 {
		t.Fatalf("after removal: overview %q stack %d", m.overview, len(m.stack))
	}
	send(m, model.Update{Worktree: model.Worktree{ID: liveB}, Removed: true})
	if m.overview != liveA {
		t.Fatalf("removing the last row selected %q, want %q", m.overview, liveA)
	}
	screenText(m) // renders without the removed worktrees
}

func TestLiveLazyDiffLoadsOnce(t *testing.T) {
	m, src := newLive(t, 80, 24)
	_, cmd := m.Update(keyMsg("enter"))
	if cmd != nil {
		t.Fatal("focusing the timeline loaded something")
	}
	_, cmd = m.Update(keyMsg("enter")) // open a.go: one lazy (unstaged) side
	mustContain(t, m, "loading…")
	// A second update before the load returns must not request it again.
	_, again := m.Update(model.Update{Worktree: liveWorktree(liveB, "beta", "main", false)})
	if n := run(m, again); n != 0 {
		t.Fatalf("duplicate load issued (%d)", n)
	}
	if n := run(m, cmd); n != 1 || len(src.calls) != 1 {
		t.Fatalf("loads = %d, calls = %+v", n, src.calls)
	}
	if r := src.calls[0]; r.Side != model.SideUnstaged || r.Worktree != liveA || r.Path != "a.go" || r.VersionSeq != 1 {
		t.Fatalf("request = %+v", r)
	}
	mustContain(t, m, "+ new a.go", "Index → working tree")
	if strings.Contains(screenText(m), "loading") {
		t.Error("still loading after the diff arrived")
	}
	pressRun(m, "esc", "enter")
	if len(src.calls) != 1 {
		t.Fatalf("loaded diff fetched again: %+v", src.calls)
	}
}

func TestLivePartialShowsBothSides(t *testing.T) {
	m, src := newLive(t, 80, 30)
	p := liveVersion(liveA, "a.go", 2, model.PartiallyStaged, fixedNow)
	send(m, saveUpdate(liveWorktree(liveA, "alpha", "main", false, model.FileStatus{Path: "a.go", X: 'M', Y: 'M'}), p, "a#2"))
	pressRun(m, "enter", "enter")
	if len(src.calls) != 2 {
		t.Fatalf("calls = %+v", src.calls)
	}
	mustContain(t, m, "HEAD abc1234 → working tree", "HEAD → index (staged)", "+ index a.go",
		"Index → working tree (unstaged)", "+ new a.go", "partially staged, not committed")
}

func TestLiveStagedDeletionWithUntrackedFile(t *testing.T) {
	m, src := newLive(t, 80, 30)
	v := liveVersion(liveA, "a.go", 2, model.Staged, fixedNow)
	v.To, v.Diff, v.WorkingUntracked, v.OrigPath = "index, untracked file kept", model.Diff{Lazy: true}, true, "old.go"
	send(m, saveUpdate(liveWorktree(liveA, "alpha", "main", false, model.FileStatus{Path: "a.go", X: 'D', Y: '.'},
		model.FileStatus{Path: "a.go", X: '?', Y: '?', Untracked: true}), v, "a#2"))
	pressRun(m, "enter", "enter")
	if len(src.calls) != 2 || src.calls[0].Side != model.SideStaged || src.calls[0].OrigPath != "old.go" ||
		src.calls[1].Side != model.SideUntracked {
		t.Fatalf("calls = %+v", src.calls)
	}
	mustContain(t, m, "HEAD → index (staged)", "Untracked file in the working tree")
}

func TestLiveCommitFileLoadsLazily(t *testing.T) {
	m, src := newLive(t, 80, 24)
	c := model.Commit{SHA: "fed4321", Worktree: liveA, Subject: "fix it", Author: "T", Time: fixedNow,
		Parents: []string{"abc1234"}, Files: []model.FilePatch{{Path: "a.go", Diff: model.Diff{Lazy: true}}, {Path: "b.go", Diff: model.Diff{Lazy: true}}}}
	send(m, model.Update{Worktree: liveWorktree(liveA, "alpha", "main", false), Events: []model.Event{{Commit: &c,
		Activity: model.Activity{ID: "a#2", Worktree: liveA, Type: model.ActivityCommit, Source: model.SourceUnknown,
			Start: fixedNow, End: fixedNow, CommitSHA: c.SHA, Files: []string{"a.go", "b.go"}, Summary: c.Subject}}}})
	mustContain(t, m, "[unseen commit]")
	pressRun(m, "enter", "enter")
	mustContain(t, m, "COMMIT fed4321", "+ new a.go")
	pressRun(m, "n")
	mustContain(t, m, "+ new b.go")
	if len(src.calls) != 2 || src.calls[1].Side != model.SideCommit || src.calls[1].Commit != "fed4321" {
		t.Fatalf("calls = %+v", src.calls)
	}
}

func TestLiveHeadActivityRendersAndFilters(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	send(m, model.Update{Worktree: liveWorktree(liveA, "alpha", "feat", false), Events: []model.Event{{Activity: model.Activity{
		ID: "a#2", Worktree: liveA, Type: model.ActivityHead, Source: model.SourceUnknown, Start: fixedNow, End: fixedNow,
		Summary: "switched to feat at abc1234"}}}})
	press(m, "enter", "3")
	mustContain(t, m, "head    switched to feat at abc1234")
	if strings.Contains(screenText(m), "a.go") {
		t.Error("commits filter kept a save")
	}
}

func TestLiveFitsNarrowWidths(t *testing.T) {
	for _, w := range []int{60, 80} {
		m, _ := newLive(t, w, 24)
		b := liveWorktree(liveB, "beta", "a-very-long-branch-name/with/many/segments", false,
			model.FileStatus{Path: "s", X: 'M', Y: 'M'}, model.FileStatus{Path: "u", X: '?', Y: '?', Untracked: true})
		b.Err, b.Stale = strings.Repeat("fatal: something went badly wrong ", 4), true
		send(m, model.Update{Worktree: b})
		for _, keys := range [][]string{nil, {"enter"}, {"enter", "enter"}, {"?"}} {
			pressRun(m, keys...)
			for i, l := range strings.Split(screenText(m), "\n") {
				if ansi.StringWidth(l) > w {
					t.Errorf("w=%d keys=%v line %d is %d cells: %q", w, keys, i, ansi.StringWidth(l), l)
				}
			}
			pressRun(m, "esc", "esc", "esc")
		}
	}
}

func TestLiveHelpersDisabledLabel(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	send(m, model.Update{Worktree: model.Worktree{ID: liveB, Project: "beta", Branch: "main", Path: "/src/beta", HelpersDisabled: true}})
	mustContain(t, m, "[helpers disabled]")
}

func TestLiveWatchModeLabel(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	send(m, model.Update{Worktree: model.Worktree{ID: liveB, Project: "beta", Branch: "main", Path: "/src/beta", WatchMode: "polling: inotify limit"}})
	mustContain(t, m, "[polling: inotify limit]")
}

// The status line names how checkouts are refreshed: by filesystem events
// ("watching") when all are watched, the poll interval otherwise.
func TestLiveStatusShowsWatchMode(t *testing.T) {
	m, _ := newLive(t, 120, 24)
	for _, id := range []string{liveA, liveAFix, liveB} {
		w, _ := m.st.Worktree(id)
		w.Watched = true
	}
	if got := m.renderStatus(); !strings.Contains(got, "watching · last") || strings.Contains(got, "poll 1s") {
		t.Fatalf("all watched: status = %q", got)
	}
	w, _ := m.st.Worktree(liveB)
	w.Watched = false
	if got := m.renderStatus(); !strings.Contains(got, "watching 2/3 · poll 1s · last") {
		t.Fatalf("one polled: status = %q", got)
	}
}

func TestLiveReattributionEvent(t *testing.T) {
	m, _ := newLive(t, 140, 40)
	before := len(m.st.Timeline(liveA))
	send(m, model.Event{Reattribute: &model.Reattribution{Activity: "a#1", Source: model.SourceClaude, Attribution: model.AttributionReported}})
	a, _ := m.st.Activity("a#1")
	if a.Source != model.SourceClaude || len(m.st.Timeline(liveA)) != before || len(m.unacked) != 0 {
		t.Fatalf("source %s, timeline %d (was %d), unacked %v", a.Source, len(m.st.Timeline(liveA)), before, m.unacked)
	}
}
