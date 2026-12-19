package ui

import (
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/scenario"
)

// Following is tied to the newest row: moving off it pauses, coming back to
// it (↑, g, esc from a detail screen) resumes.

func TestDownPausesUpToTopResumes(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, "j", "enter") // api timeline, newest row
	press(m, "j")
	if m.following {
		t.Fatal("↓ off the newest row should pause")
	}
	mustContain(t, m, "PAUSED · f resume")
	press(m, "j", "k")
	if m.following {
		t.Fatal("↑ to an older row should stay paused")
	}
	press(m, "k")
	cursorOn(t, m, m.visible()[0].ID)
	if !m.following {
		t.Fatal("↑ onto the newest row should resume following")
	}
	mustContain(t, m, "FOLLOWING")
}

func TestEscOnNewestRowResumes(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, "j", "enter", "enter") // open the newest row
	if len(m.stack) != 1 {
		t.Fatal("setup: enter did not open a detail screen")
	}
	press(m, "esc")
	if !m.following {
		t.Fatal("esc back onto the newest row should resume following")
	}
	mustContain(t, m, "FOLLOWING")

	// A new row arrived while reading: the cursor is no longer on the
	// newest row, so esc leaves following paused and the row counted.
	press(m, "enter", ".", ".", "esc")
	if m.following || len(m.unacked) == 0 {
		t.Fatalf("following %v unacked %v, want paused with new rows", m.following, m.unacked)
	}
	mustContain(t, m, "PAUSED · f resume · ")
}

func TestEscOnOlderRowStaysPaused(t *testing.T) {
	m := newJourney(t, 80, 24)
	openBucketV1(t, m) // second row
	press(m, "esc")
	if m.following {
		t.Fatal("esc back onto an older row should stay paused")
	}
	if m.pos(scenario.APIRateLimit).cursor == m.visible()[0].ID {
		t.Fatal("setup: cursor on the newest row")
	}
}

func TestExpandNewestRowKeepsFollowing(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "space")
	cursorOn(t, m, "cart#agent-x1")
	if !m.following || !m.expanded["cart#agent-x1"] {
		t.Fatalf("following %v expanded %v, want both", m.following, m.expanded["cart#agent-x1"])
	}
	m.Update(cartSave("cart-new", fixedNow.Add(-time.Minute)))
	cursorOn(t, m, "cart-new")
	if !m.expanded["cart#agent-x1"] {
		t.Error("expanded row collapsed by a new row")
	}
	mustContain(t, m, "FOLLOWING")
}
