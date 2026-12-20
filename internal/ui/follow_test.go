package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// Live is positional: on the newest row the cursor rides along with new
// rows; on any other row it stays on the same row and screen line, and new
// rows above it are counted (↑ N new). g, f and ↑ onto the top go back.

// cartFileSave is a save of its own file in shop:feat/cart: its own row.
func cartFileSave(id string, n int) model.Event {
	e := cartSave(id, fixedNow.Add(time.Duration(n)*time.Second))
	e.Activity.Files = []string{fmt.Sprintf("cart/new%d.go", n)}
	return e
}

// timelineHeader is the timeline title line, without color.
func timelineHeader(m *Model) string { return screenLines(m)[1] }

// hintBar is the key-hint line at the bottom, without color.
func hintBar(m *Model) string {
	lines := screenLines(m)
	return lines[len(lines)-1]
}

func headerEnds(t *testing.T, m *Model, want string) {
	t.Helper()
	if h := strings.TrimRight(timelineHeader(m), " "); !strings.HasSuffix(h, want) {
		t.Fatalf("timeline header %q, want it to end with %q", h, want)
	}
}

func TestTopRowRidesAlong(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter")
	cursorOn(t, m, m.visible()[0].ID)
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("cart-new%d", i)
		m.Update(cartFileSave(id, i))
		cursorOn(t, m, id)
	}
	if len(m.unacked) != 0 {
		t.Fatalf("unacked %v, want none while live", m.unacked)
	}
	headerEnds(t, m, "● LIVE")
	mustContain(t, m, "LIVE · filter: all")
}

func TestOlderRowNeverMoves(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j", "j")
	id, line := m.pos(m.overview).cursor, markerLine(t, m)
	headerEnds(t, m, "g newest")
	for i := 1; i <= 3; i++ {
		m.Update(cartFileSave(fmt.Sprintf("cart-new%d", i), i))
		cursorOn(t, m, id)
		if got := markerLine(t, m); got != line {
			t.Fatalf("after %d new: selected row moved from screen line %d to %d", i, line, got)
		}
		headerEnds(t, m, fmt.Sprintf("↑ %d new · g newest", i))
	}
	mustContain(t, m, "↑ 3 new · filter: all")
	// Another worktree's event is not above the cursor: counted apart.
	m.Update(mainSave("main-new", fixedNow))
	headerEnds(t, m, "↑ 3 new · g newest")
	mustContain(t, m, "↑ 3 new · 1 new elsewhere")
}

func TestMovingUpCountsDown(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j")
	m.Update(cartFileSave("cart-new1", 1))
	m.Update(cartFileSave("cart-new2", 2))
	press(m, "k")
	cursorOn(t, m, "cart#agent-x1")
	headerEnds(t, m, "↑ 2 new · g newest")
	press(m, "k")
	cursorOn(t, m, "cart-new1")
	headerEnds(t, m, "↑ 1 new · g newest")
	press(m, "k")
	cursorOn(t, m, "cart-new2")
	headerEnds(t, m, "● LIVE")
	if len(m.unacked) != 0 {
		t.Fatalf("unacked %v, want caught up on the newest row", m.unacked)
	}
}

func TestBackToNewest(t *testing.T) {
	for _, keys := range [][]string{{"g"}, {"home"}, {"f"}, {"k", "k", "k", "k"}, {"pgup"}, {"ctrl+u"}} {
		m := newAgents(t, 80, 24)
		press(m, "j", "enter", "j", "j")
		m.Update(cartFileSave("cart-new1", 1))
		m.Update(cartFileSave("cart-new2", 2))
		m.Update(mainSave("main-new", fixedNow))
		press(m, keys...)
		cursorOn(t, m, "cart-new2")
		if m.overview != scenario.ShopCart || len(m.unacked) != 1 || m.unacked["main-new"] == "" {
			t.Fatalf("%v: worktree %q unacked %v, want this worktree caught up only", keys, m.overview, m.unacked)
		}
		headerEnds(t, m, "● LIVE")
		m.Update(cartFileSave("cart-new3", 3))
		cursorOn(t, m, "cart-new3") // live again: rides along
	}
}

func TestEscFromDetailKeepsRow(t *testing.T) {
	for _, keys := range [][]string{{"enter"}, {"j", "enter"}, {"?"}} {
		m := newAgents(t, 80, 24)
		press(m, "j", "enter")
		press(m, keys...)
		id, line := m.pos(m.overview).cursor, -1
		if len(m.stack) != 1 {
			t.Fatalf("%v: no detail screen", keys)
		}
		m.Update(cartFileSave("cart-new1", 1))
		m.Update(cartFileSave("cart-new2", 2))
		mustContain(t, m, "READING (new events held) · 2 new")
		press(m, "esc")
		cursorOn(t, m, id)
		line = markerLine(t, m)
		headerEnds(t, m, "↑ 2 new · g newest")
		m.Update(cartFileSave("cart-new3", 3))
		cursorOn(t, m, id)
		if got := markerLine(t, m); got != line {
			t.Fatalf("%v: selected row moved from line %d to %d", keys, line, got)
		}
	}
}

func TestExpandTopRowRidesAlong(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "space")
	cursorOn(t, m, "cart#agent-x1")
	headerEnds(t, m, "● LIVE")
	m.Update(cartSave("cart-new", fixedNow.Add(-time.Minute)))
	cursorOn(t, m, "cart-new")
	if !m.expanded["cart#agent-x1"] {
		t.Error("expanded row collapsed by a new row")
	}
	// Expanding an older row does not change anything either.
	press(m, "j", "space")
	cursorOn(t, m, "cart#agent-x1")
	m.Update(cartFileSave("cart-new2", 2))
	cursorOn(t, m, "cart#agent-x1")
	headerEnds(t, m, "↑ 1 new · g newest")
}

// f in the projects pane catches up across worktrees (it may switch to the
// worktree with the newest unseen event); in the timeline it stays put.
func TestOverviewFollowJumpsWorktrees(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j")
	m.Update(cartSave("cart-new", fixedNow.Add(-2*time.Minute)))
	m.Update(mainSave("main-new", fixedNow.Add(-time.Minute)))
	press(m, "tab", "f")
	if m.overview != scenario.ShopMain || len(m.unacked) != 0 {
		t.Fatalf("worktree %q unacked %v, want caught up on %q", m.overview, m.unacked, scenario.ShopMain)
	}
	cursorOn(t, m, "main-new")
}

func TestFilterKeepsSelectedRow(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j", "j", "j", "j")
	id := m.pos(m.overview).cursor
	press(m, "3", "1") // commits only (hides the row), then all again
	cursorOn(t, m, id)
	// Live stays live across a filter change.
	press(m, "g", "2")
	cursorOn(t, m, m.visible()[0].ID)
	headerEnds(t, m, "● LIVE")
}

func TestPageKeys(t *testing.T) {
	m := newAgents(t, 80, 12)
	withLongSaves(m)
	press(m, "j", "enter")
	list := m.visible()
	page := m.bodyHeight() - 3
	idx := func() int { return activityIndex(m.visible(), m.pos(m.overview).cursor) }
	press(m, "pgdown")
	if got, want := idx(), min(page, len(list)-1); got != want {
		t.Fatalf("pgdown: row %d, want %d", got, want)
	}
	press(m, "ctrl+d")
	if got, want := idx(), min(2*page, len(list)-1); got != want {
		t.Fatalf("ctrl+d: row %d, want %d", got, want)
	}
	press(m, "G")
	if got := idx(); got != len(list)-1 {
		t.Fatalf("G: row %d, want the oldest %d", got, len(list)-1)
	}
	press(m, "home", "end")
	if got := idx(); got != len(list)-1 {
		t.Fatalf("end: row %d, want the oldest %d", got, len(list)-1)
	}
	press(m, "pgup")
	if got := idx(); got != len(list)-1-page {
		t.Fatalf("pgup: row %d, want %d", got, len(list)-1-page)
	}
	id, line := m.pos(m.overview).cursor, markerLine(t, m)
	m.Update(cartFileSave("cart-new1", 1))
	cursorOn(t, m, id)
	if got := markerLine(t, m); got != line {
		t.Fatalf("paged row moved from line %d to %d", line, got)
	}
	for i := 0; i < len(list) && !m.atNewest(); i++ {
		press(m, "pgup")
	}
	cursorOn(t, m, "cart-new1")
	headerEnds(t, m, "● LIVE")
}

// The key-hint bar leads with "g newest" whenever the cursor is off the
// newest row of the timeline.
func TestNewestHint(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter")
	if strings.Contains(hintBar(m), "g newest") {
		t.Errorf("on the newest row the hint bar shows g newest: %q", hintBar(m))
	}
	press(m, "j")
	if !strings.HasPrefix(hintBar(m), "g newest") {
		t.Errorf("off the newest row the hint bar %q does not start with g newest", hintBar(m))
	}
}

// The timeline header names the state in text, right-aligned; the
// project / branch part is cut first when the line is short.
func TestTimelineHeaderState(t *testing.T) {
	cases := []struct {
		name  string
		keys  []string
		event bool
		want  string
	}{
		{"live", nil, false, "● LIVE"},
		{"older row", []string{"j"}, false, "g newest"},
		{"new above", []string{"j"}, true, "↑ 1 new · g newest"},
	}
	for _, c := range cases {
		for _, noColor := range []bool{false, true} {
			sc := scenario.Agents(fixedNow)
			m := New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name, NoColor: noColor})
			m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			press(m, "j", "enter")
			press(m, c.keys...)
			if c.event {
				m.Update(cartFileSave("cart-new1", 1))
			}
			view := m.View().Content
			if noColor && strings.Contains(view, "\x1b") {
				t.Errorf("%s: escape sequence under NO_COLOR", c.name)
			}
			head := strings.Split(ansi.Strip(view), "\n")[1]
			if !strings.HasPrefix(head, "● TIMELINE ") || !strings.HasSuffix(head, c.want) || ansi.StringWidth(head) != 80 {
				t.Errorf("%s (no color %v): header %q", c.name, noColor, head)
			}
		}
	}
	m := newAgents(t, 40, 24)
	press(m, "j", "enter", "j")
	m.Update(cartFileSave("cart-new1", 1))
	head := timelineHeader(m)
	if !strings.HasSuffix(head, "↑ 1 new · g newest") || !strings.Contains(head, "…") || ansi.StringWidth(head) > 40 {
		t.Errorf("narrow header %q: want the path cut, the state whole", head)
	}
}

// mainSave is a save in shop:main, the worktree not selected by "j enter".
func mainSave(id string, at time.Time) model.Event {
	return model.Event{Activity: model.Activity{ID: id, Worktree: scenario.ShopMain, Type: model.ActivitySave,
		Source: model.SourceUnknown, Start: at, End: at, Saves: []time.Time{at}, Files: []string{"main/new.go"}}}
}
