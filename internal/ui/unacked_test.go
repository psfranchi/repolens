package ui

import (
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/psfranchi/repolens/internal/model"
)

// A long session piles up unseen events in worktrees the reader does not
// look at. Counting them per worktree row must not look each one up in the
// whole history: the overview redraws every row at every clock tick, and a
// lookup per unseen event made each tick quadratic in the session's length
// (seconds of CPU per tick after a day with ~40 worktrees).
func TestUnseenEventsKeepClockTickCheap(t *testing.T) {
	const worktrees, events = 40, 3000
	st := model.NewState()
	var wts []model.Worktree
	for i := range worktrees {
		w := liveWorktree(fmt.Sprintf("p@/src/w%02d", i), "p", fmt.Sprintf("b%d", i), i > 0)
		wts = append(wts, w)
		st.ApplyUpdate(model.Update{Worktree: w})
	}
	m := New(Config{State: st, Now: fixedNow, Live: true, LoadDiff: (&fakeSource{}).load, Source: "live", Interval: time.Second})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	at := fixedNow.Add(-2 * time.Hour)
	for n := range events {
		w := wts[1+n%(worktrees-1)] // never the selected worktree: all stay unseen
		v := liveVersion(w.ID, fmt.Sprintf("f%d.go", n%50), n/50+1, model.Uncommitted, at.Add(time.Duration(n)*time.Second))
		for _, e := range saveUpdate(w, v, fmt.Sprintf("a#%d", n)).Events {
			m.applyEvent(e)
		}
	}
	if len(m.unacked) != events {
		t.Fatalf("unacked %d, want %d", len(m.unacked), events)
	}
	per := events / (worktrees - 1)
	if n := m.unackedIn(wts[1].ID); n < per || n > per+1 {
		t.Fatalf("unseen in %s: %d, want %d or %d", wts[1].ID, n, per, per+1)
	}
	best := time.Duration(1 << 62)
	for range 3 {
		start := time.Now()
		m.Update(clockMsg(fixedNow))
		_ = m.View()
		best = min(best, time.Since(start))
	}
	// Linear work takes a few ms here (tens under -race); the lookup per
	// unseen event took seconds.
	if best > time.Second {
		t.Fatalf("one clock tick with %d unseen events took %v", events, best)
	}
}
