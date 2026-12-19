package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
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
}

// Live is the default: esc from a detail screen, or 8 s without moving in
// the list, ends an implicit pause; only f pauses until the user resumes.

func TestEscFromDetailReturnsLive(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j", "enter") // open the second row
	if len(m.stack) != 1 {
		t.Fatal("setup: enter did not open a detail screen")
	}
	m.Update(cartSave("cart-new", fixedNow.Add(-2*time.Minute)))
	second := cartSave("cart-new2", fixedNow.Add(-time.Minute))
	second.Activity.Files = []string{"cart/other.go"} // its own row
	m.Update(second)
	mustContain(t, m, "READING (new events held) · 2 new")
	press(m, "esc")
	if !m.following || len(m.unacked) != 0 {
		t.Fatalf("following %v unacked %v, want live and caught up", m.following, m.unacked)
	}
	cursorOn(t, m, "cart-new2")
	mustContain(t, m, "● LIVE", "FOLLOWING")
}

func TestEscAfterExplicitPauseStaysPaused(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "f", "j", "enter") // pause with f, then open the second row
	m.Update(cartSave("cart-new", fixedNow.Add(-time.Minute)))
	press(m, "esc")
	if m.following || len(m.unacked) != 1 {
		t.Fatalf("following %v unacked %v, want paused with the row held", m.following, m.unacked)
	}
	mustContain(t, m, "⏸ PAUSED · 1 new · f resume")
}

func tick(m *Model, d time.Duration) { m.Update(clockMsg(fixedNow.Add(d))) }

func TestAutoResumeAfterIdle(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j") // off the newest row: implicit pause
	m.Update(cartSave("cart-new", fixedNow.Add(-time.Minute)))
	tick(m, 7*time.Second)
	if m.following {
		t.Fatal("resumed before 8 s")
	}
	mustContain(t, m, "⏸ PAUSED · 1 new · resumes in 1s", "PAUSED · f resume")
	tick(m, 8*time.Second)
	if !m.following || len(m.unacked) != 0 {
		t.Fatalf("following %v unacked %v, want live after 8 s idle", m.following, m.unacked)
	}
	cursorOn(t, m, "cart-new")
	mustContain(t, m, "● LIVE")
}

// Only moving in the timeline (↑↓ jk, space) restarts the countdown.
func TestMoveRestartsAutoResume(t *testing.T) {
	for _, k := range []string{"j", "down", "space"} {
		m := newAgents(t, 80, 24)
		press(m, "j", "enter", "j")
		tick(m, 5*time.Second)
		press(m, k)
		tick(m, 12*time.Second)
		if m.following {
			t.Fatalf("%s: resumed 7 s after moving", k)
		}
		mustContain(t, m, "resumes in 1s")
		tick(m, 13*time.Second)
		if !m.following {
			t.Fatalf("%s: not resumed 8 s after moving", k)
		}
		cursorOn(t, m, m.visible()[0].ID)
	}
}

func TestOtherKeysKeepAutoResumeCountdown(t *testing.T) {
	cases := [][]string{{"tab"}, {"tab", "j"}, {"2"}, {"1"}, {"esc"}, {"?", "esc"}}
	for _, keys := range cases {
		m := newAgents(t, 80, 24)
		press(m, "j", "enter", "j")
		tick(m, 5*time.Second)
		press(m, keys...)
		if keys[0] == "?" {
			if !m.following {
				t.Fatalf("%v: esc from help should return live", keys)
			}
			continue
		}
		tick(m, 7*time.Second)
		if m.following {
			t.Fatalf("%v: resumed before 8 s", keys)
		}
		tick(m, 8*time.Second)
		if !m.following {
			t.Fatalf("%v: countdown restarted by a key that does not move in the timeline", keys)
		}
	}
}

// t from a commit pauses on the commit's row: a fresh countdown, however
// long the commit was read.
func TestCommitToTimelineStartsCountdown(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, ".", ".", "j", "j", "enter", "enter")
	m.Update(clockMsg(m.now.Add(time.Minute)))
	press(m, "t")
	if m.following || len(m.stack) != 0 {
		t.Fatalf("following %v stack %d, want paused on the timeline", m.following, len(m.stack))
	}
	mustContain(t, m, "resumes in 8s")
}

func TestNoAutoResumeWhileReading(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "j", "enter")
	tick(m, time.Hour)
	if m.following || len(m.stack) != 1 {
		t.Fatalf("following %v stack %d, want the detail screen kept", m.following, len(m.stack))
	}
}

func TestExplicitPauseNeverAutoResumes(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "j", "enter", "f", "j")
	tick(m, time.Hour)
	if m.following {
		t.Fatal("f pause resumed by itself")
	}
	mustContain(t, m, "⏸ PAUSED · 0 new · f resume")
	press(m, "f")
	if !m.following {
		t.Fatal("f did not resume")
	}
	cursorOn(t, m, m.visible()[0].ID)
}

// The timeline header names the state in text, right-aligned; the
// project / branch part is cut first when the line is short.
func TestTimelineHeaderState(t *testing.T) {
	cases := []struct {
		name string
		keys []string
		want string
	}{
		{"live", nil, "● LIVE"},
		{"implicit", []string{"j"}, "⏸ PAUSED · 0 new · resumes in 8s"},
		{"explicit", []string{"f"}, "⏸ PAUSED · 0 new · f resume"},
	}
	for _, c := range cases {
		for _, noColor := range []bool{false, true} {
			sc := scenario.Agents(fixedNow)
			m := New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name, NoColor: noColor})
			m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			press(m, "j", "enter")
			press(m, c.keys...)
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
	m := newAgents(t, 50, 24)
	press(m, "j", "enter", "f")
	head := screenLines(m)[1]
	if !strings.HasSuffix(head, "⏸ PAUSED · 0 new · f resume") || !strings.Contains(head, "…") || ansi.StringWidth(head) > 50 {
		t.Errorf("narrow header %q: want the path cut, the state whole", head)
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

// Automatic returns to live stay on the worktree the user is looking at;
// only f may jump to another worktree's newest unseen event.

// mainSave is a save in shop:main, the worktree not selected by "j enter".
func mainSave(id string, at time.Time) model.Event {
	return model.Event{Activity: model.Activity{ID: id, Worktree: scenario.ShopMain, Type: model.ActivitySave,
		Source: model.SourceUnknown, Start: at, End: at, Saves: []time.Time{at}, Files: []string{"main/new.go"}}}
}

// pausedWithOtherWorktreeNewest pauses on shop:feat/cart (implicitly, or
// with f) and adds a cart save, then a newer save in shop:main.
func pausedWithOtherWorktreeNewest(t *testing.T, keys ...string) *Model {
	t.Helper()
	m := newAgents(t, 80, 24)
	press(m, "j", "enter")
	press(m, keys...)
	if m.overview != scenario.ShopCart || m.following {
		t.Fatalf("setup: worktree %q following %v", m.overview, m.following)
	}
	m.Update(cartSave("cart-new", fixedNow.Add(-2*time.Minute)))
	m.Update(mainSave("main-new", fixedNow.Add(-time.Minute)))
	return m
}

func assertLiveOnCart(t *testing.T, m *Model) {
	t.Helper()
	if !m.following || m.overview != scenario.ShopCart {
		t.Fatalf("following %v worktree %q, want live on %q", m.following, m.overview, scenario.ShopCart)
	}
	cursorOn(t, m, "cart-new")
	if len(m.unacked) != 1 || !m.unacked["main-new"] {
		t.Fatalf("unacked %v, want only the other worktree's event", m.unacked)
	}
	if n := m.unackedIn(scenario.ShopMain); n != 1 {
		t.Errorf("overview counts %d new in %s, want 1", n, scenario.ShopMain)
	}
}

func TestAutoResumeStaysOnSelectedWorktree(t *testing.T) {
	m := pausedWithOtherWorktreeNewest(t, "j")
	tick(m, 8*time.Second)
	assertLiveOnCart(t, m)
}

func TestEscFromDetailStaysOnSelectedWorktree(t *testing.T) {
	m := pausedWithOtherWorktreeNewest(t, "j", "enter")
	if len(m.stack) != 1 {
		t.Fatal("setup: enter did not open a detail screen")
	}
	press(m, "esc")
	assertLiveOnCart(t, m)
}

func TestFollowKeyCatchesUpAcrossWorktrees(t *testing.T) {
	m := pausedWithOtherWorktreeNewest(t, "f")
	press(m, "f")
	if !m.following || m.overview != scenario.ShopMain || len(m.unacked) != 0 {
		t.Fatalf("following %v worktree %q unacked %v, want caught up on %q", m.following, m.overview, m.unacked, scenario.ShopMain)
	}
	cursorOn(t, m, "main-new")
}
