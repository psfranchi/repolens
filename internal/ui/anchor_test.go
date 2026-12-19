package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// Selection is anchored on item identity: events arriving while the reader
// is somewhere other than the newest row never move the selected row or the
// scroll, in either pane.

// screenLines is the rendered view without color, one entry per line.
func screenLines(m *Model) []string { return strings.Split(screenText(m), "\n") }

// markerLine is the screen line of the first selected row ("▸", or "»" in
// the focused pane).
func markerLine(t *testing.T, m *Model) int {
	t.Helper()
	for i, l := range screenLines(m) {
		if strings.ContainsAny(l, "▸»") {
			return i
		}
	}
	t.Fatalf("no selected row:\n%s", screenText(m))
	return -1
}

// timelineBody is the timeline rows below its title and info line, without
// the status lines.
func timelineBody(m *Model) []string {
	ls := screenLines(m)
	return ls[3 : len(ls)-2]
}

func cartSave(id string, at time.Time) model.Event {
	return model.Event{Activity: model.Activity{ID: id, Worktree: scenario.ShopCart, Type: model.ActivitySave,
		Source: model.SourceUnknown, Start: at, End: at, Saves: []time.Time{at}, Files: []string{"cart/new.go"}}}
}

// claudeRunning is the claude turn growing in place: still running, ending
// later, so its row re-sorts to the top.
func claudeRunning(t *testing.T, m *Model, end time.Time) model.Event {
	t.Helper()
	a, ok := m.st.Activity("cart#agent-3")
	if !ok {
		t.Fatal("no claude turn row")
	}
	it := m.st.Interactions[scenario.ClaudeTurn]
	it.State, it.End, a.End = model.TurnRunning, end, end
	return model.Event{Interaction: &it, Activity: a}
}

func cursorOn(t *testing.T, m *Model, want string) {
	t.Helper()
	if got := m.pos(m.overview).cursor; got != want {
		t.Fatalf("cursor on %q, want %q:\n%s", got, want, screenText(m))
	}
}

func TestNewActivityKeepsSelectionAndScroll(t *testing.T) {
	m := newAgents(t, 80, 12)
	press(m, "j", "enter", "j", "j", "j", "j", "j", "j") // shop:feat/cart, row 6 (after the subagent row): cart/cart.go
	cursorOn(t, m, "cart-cart")
	line, body := markerLine(t, m), timelineBody(m)
	m.Update(cartSave("cart-new", fixedNow.Add(-time.Minute)))
	cursorOn(t, m, "cart-cart")
	if got := markerLine(t, m); got != line {
		t.Errorf("selected row moved from screen line %d to %d", line, got)
	}
	if got := timelineBody(m); strings.Join(got, "\n") != strings.Join(body, "\n") {
		t.Errorf("visible rows changed:\n%s\n--- want\n%s", strings.Join(got, "\n"), strings.Join(body, "\n"))
	}
	mustContain(t, m, "↑ 1 new · g newest", "↑1 more")
}

func TestRunningTurnUpdateKeepsOtherSelection(t *testing.T) {
	m := newAgents(t, 80, 12)
	press(m, "j", "enter", "j", "j", "j", "j") // cart-gosum
	cursorOn(t, m, "cart-gosum")
	line := markerLine(t, m)
	m.Update(claudeRunning(t, m, fixedNow.Add(-time.Minute)))
	cursorOn(t, m, "cart-gosum")
	if got := markerLine(t, m); got != line {
		t.Errorf("selected row moved from screen line %d to %d", line, got)
	}
	if list := m.visible(); list[0].ID != "cart#agent-3" {
		t.Fatalf("running turn did not re-sort to the top: %s", list[0].ID)
	}
}

func TestAgentRowResortFollowsIdentity(t *testing.T) {
	// The selected turn re-sorts: the selection moves with it.
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j") // the claude turn, second row
	cursorOn(t, m, "cart#agent-3")
	m.Update(claudeRunning(t, m, fixedNow.Add(-2*time.Minute)))
	cursorOn(t, m, "cart#agent-3")

	// Another turn re-sorts above a selected older row: the selection
	// stays on the row it was on.
	m = newAgents(t, 80, 24)
	press(m, "j", "enter", "space") // live on the codex turn
	m.Update(cartSave("cart-new", fixedNow.Add(-3*time.Minute)))
	press(m, "j") // back on the codex turn, now an older row
	cursorOn(t, m, "cart#agent-x1")
	m.Update(claudeRunning(t, m, fixedNow.Add(-2*time.Minute)))
	cursorOn(t, m, "cart#agent-x1")
	if list := m.visible(); list[3].ID != "cart#agent-x1" { // under the claude turn, its subagent and cart-new
		t.Fatalf("codex turn should now be fourth, got %s", list[3].ID)
	}
}

func TestExpandedRowStaysSelectedAcrossEvents(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "space") // expand the newest row
	m.Update(cartSave("cart-new", fixedNow.Add(-3*time.Minute)))
	press(m, "j") // the expanded row, now below the newest
	cursorOn(t, m, "cart#agent-x1")
	mustContain(t, m, "g newest")
	line := markerLine(t, m)
	m.Update(cartSave("cart-new2", fixedNow.Add(-time.Minute)))
	m.Update(claudeRunning(t, m, fixedNow.Add(-30*time.Second)))
	cursorOn(t, m, "cart#agent-x1")
	if !m.expanded["cart#agent-x1"] {
		t.Error("row collapsed by incoming events")
	}
	if got := markerLine(t, m); got != line {
		t.Errorf("selected row moved from screen line %d to %d", line, got)
	}
}

func TestOverviewInsertKeepsSelectedWorktreeInPlace(t *testing.T) {
	m, _ := newLive(t, 60, 12)
	send(m, model.Update{Worktree: liveWorktree("gamma@/src/gamma", "gamma", "main", false)})
	press(m, "j", "j", "j", "k") // beta main, scrolled
	if m.overview != liveB {
		t.Fatalf("setup: selected %q", m.overview)
	}
	line := markerLine(t, m)
	// A new worktree of the project above: rows are inserted above the
	// selection.
	send(m, model.Update{Worktree: liveWorktree("alpha@/src/alpha-x", "alpha", "x", true)})
	if m.overview != liveB {
		t.Fatalf("selection moved to %q", m.overview)
	}
	if got := markerLine(t, m); got != line {
		t.Errorf("selected worktree moved from screen line %d to %d:\n%s", line, got, screenText(m))
	}
}

func TestMovingAwayStaysAndNewestReturns(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, "j", "enter") // api timeline, newest row
	mustContain(t, m, "● LIVE", "LIVE · filter")
	press(m, "k") // already on the newest row: still live
	mustContain(t, m, "● LIVE")
	press(m, "j")
	mustContain(t, m, "g newest")
	cursor := m.pos(scenario.APIRateLimit).cursor
	press(m, ".", ".") // web commit, then bucket.go v2 in this worktree
	if m.pos(scenario.APIRateLimit).cursor != cursor {
		t.Fatal("older row: cursor moved")
	}
	press(m, "f")
	mustContain(t, m, "● LIVE")
	cursorOn(t, m, m.visible()[0].ID)

	for _, top := range []string{"g", "home"} {
		press(m, "j")
		mustContain(t, m, "g newest")
		press(m, top)
		mustContain(t, m, "● LIVE")
		cursorOn(t, m, m.visible()[0].ID)
	}
}

// Expanded children nest under their row: a tree guide from the time
// column, the kind as a text label, one line each, cut at the right edge.
func TestExpandedChildrenNestUnderRow(t *testing.T) {
	for _, w := range []int{80, 60, 40} {
		m := newAgents(t, w, 30)
		press(m, "j", "enter", "j", "space") // the claude turn
		var kids []string
		for _, l := range screenLines(m) {
			if strings.HasPrefix(l, "      ├── ") || strings.HasPrefix(l, "      └── ") {
				kids = append(kids, l)
			}
			if n := ansi.StringWidth(l); n > w {
				t.Errorf("w=%d: line %d cells wide: %q", w, n, l)
			}
		}
		if len(kids) != 8 {
			t.Fatalf("w=%d: %d nested lines, want 8:\n%s", w, len(kids), screenText(m))
		}
		if !strings.HasPrefix(kids[7], "      └── tool     Bash") {
			t.Errorf("w=%d: last child %q, want └── tool", w, kids[7])
		}
		for i, kind := range []string{"prompt", "reported", "reported", "tool"} {
			if !strings.HasPrefix(kids[i][len("      ├── "):], kind+" ") {
				t.Errorf("w=%d: child %d = %q, want kind %q", w, i, kids[i], kind)
			}
		}
		if !strings.HasSuffix(strings.TrimRight(kids[0], " "), "…") {
			t.Errorf("w=%d: long prompt not cut with …: %q", w, kids[0])
		}
	}
}

func TestFollowingTracksNewestRow(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter")
	cursorOn(t, m, "cart#agent-x1")
	m.Update(cartSave("cart-new", fixedNow.Add(-time.Minute)))
	cursorOn(t, m, "cart-new")
	// An older turn updating in place re-sorts to the top: still the newest row.
	m.Update(claudeRunning(t, m, fixedNow.Add(-30*time.Second)))
	cursorOn(t, m, "cart#agent-3")
	mustContain(t, m, "● LIVE")
}
