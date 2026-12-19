package ui

import (
	"fmt"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"strings"
	"time"

	"github.com/psfranchi/repolens/internal/model"

	"github.com/psfranchi/repolens/internal/scenario"
)

// newAgents returns the UI on the agents scenario at the given size.
func newAgents(t *testing.T, w, h int) *Model {
	t.Helper()
	sc := scenario.Agents(fixedNow)
	m := New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name})
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func TestAgentsGoldenViews(t *testing.T) {
	screens := []struct {
		name string
		keys []string
	}{
		{"agents_timeline", []string{"j", "enter", "j", "space"}},
		{"agents_main", []string{"enter", "j", "space"}},
		{"agents_filter", []string{"j", "enter", "4"}},
		{"agents_interaction", []string{"j", "enter", "j", "enter"}},
		{"agents_turn_of_change", []string{"j", "enter", "j", "j", "j", "j", "i", "n"}},
		{"agents_reported_diff", []string{"j", "enter", "j", "enter", "j", "enter"}},
		{"agents_local", []string{"j", "enter", "space"}},
		{"agents_local_interaction", []string{"j", "enter", "enter"}},
	}
	for _, sc := range screens {
		for _, sz := range [][2]int{{80, 24}, {140, 40}, {230, 40}} {
			name := fmt.Sprintf("%s_%dx%d", sc.name, sz[0], sz[1])
			t.Run(name, func(t *testing.T) {
				m := newAgents(t, sz[0], sz[1])
				press(m, sc.keys...)
				checkGolden(t, name, screenText(m))
			})
		}
	}
}

// Esc from the interaction screen restores the timeline selection and
// scroll; enter on a reported file opens its diff and esc
// comes back.
func TestInteractionScreenNavigation(t *testing.T) {
	m := newAgents(t, 80, 12)
	press(m, "j", "enter", "j", "j", "j", "j", "j") // shop:feat/cart, cursor on cart/cart.go (reported by Claude)
	before := *m.pos(scenario.ShopCart)
	press(m, "i")
	if len(m.stack) != 1 || m.stack[0].kind != screenInteraction {
		t.Fatalf("i did not open the interaction screen: %+v", m.stack)
	}
	press(m, "enter")
	if top := m.stack[len(m.stack)-1]; top.kind != screenDiff || m.st.Versions[top.files[0]].Path != scenario.TotalPath {
		t.Fatalf("enter on the first reported file: %+v", top)
	}
	press(m, "esc")
	if top := m.stack[len(m.stack)-1]; top.kind != screenInteraction {
		t.Fatalf("esc from the diff: %+v", top)
	}
	press(m, "esc")
	if len(m.stack) != 0 || *m.pos(scenario.ShopCart) != before {
		t.Fatalf("esc: stack %d, timeline %+v, want %+v", len(m.stack), *m.pos(scenario.ShopCart), before)
	}
}

func TestTurnKeyNeedsTurns(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "enter", "j", "j", "j", "i") // shop:main: the [pre] commit has no turn
	if len(m.stack) != 0 {
		t.Fatalf("i opened %+v on an activity without turns", m.stack)
	}
	press(m, "k", "k", "k", "i") // README.md: observed, no turn
	if len(m.stack) != 0 {
		t.Fatalf("i opened %+v on an observed change", m.stack)
	}
}

func TestAgentFilterKeepsAgentWork(t *testing.T) {
	m := newAgents(t, 80, 24)
	press(m, "enter", "4")
	for _, a := range m.visible() {
		if a.ID == "main-readme" || a.ID == "main-pre" {
			t.Errorf("agent filter keeps %s (%s)", a.ID, a.Attribution)
		}
	}
	if n := len(m.visible()); n != 2 {
		t.Errorf("agent filter shows %d rows on main, want the turn and the change during it", n)
	}
}

func TestInteractionReportedFileWithoutVersion(t *testing.T) {
	m := newAgents(t, 80, 24)
	it := m.st.Interactions[scenario.InterruptedTurn]
	it.Reported = []model.ReportedFile{{Path: "/elsewhere/x.go", Op: "update"}, {Worktree: scenario.ShopMain, Path: "gone.go", Op: "delete"}}
	m.st.Interactions[it.ID] = it
	press(m, "enter", "j", "enter") // the interrupted turn on shop:main
	press(m, "enter")               // files in this worktree first
	mustContain(t, m, "no version of gone.go was observed")
	press(m, "j", "enter")
	mustContain(t, m, "/elsewhere/x.go is not in a monitored checkout", "(outside monitored checkouts)")
	if len(m.stack) != 1 {
		t.Fatalf("stack %d, want the interaction screen only", len(m.stack))
	}
}

func TestLiveAgentTurnAndHealth(t *testing.T) {
	m, _ := newLive(t, 80, 24)
	mustContain(t, m, "agents: claude — · codex —")
	id := model.InteractionID(model.SourceClaude, "s1", "p1")
	it := model.Interaction{ID: id, Provider: model.SourceClaude, SessionID: "s1", Seq: 1, State: model.TurnRunning, Start: m.now,
		Tools: []model.ToolCall{{At: m.now, Tool: "Write"}}}
	act := model.Activity{ID: "a#agent-1", Worktree: liveA, Type: model.ActivityAgent, Source: model.SourceClaude,
		Start: m.now, End: m.now, Attribution: model.AttributionReported, Turns: []string{id}}
	send(m, model.Event{Interaction: &it, Activity: act})
	n := len(m.st.Timeline(liveA))
	it.State, it.End = model.TurnDone, m.now.Add(time.Second)
	act.End = it.End
	send(m, model.Event{Interaction: &it, Activity: act})
	if len(m.st.Timeline(liveA)) != n {
		t.Fatalf("a growing turn added a row")
	}
	pressRun(m, "enter")
	mustContain(t, m, "claude · turn 1 · 1 tool · done")
	if !m.now.Equal(it.End) {
		t.Errorf("clock %v, want moved to the turn's end %v", m.now, it.End)
	}

	send(m, model.Event{Reattribute: &model.Reattribution{Activity: "a#1", Source: model.SourceClaude,
		Attribution: model.AttributionDuringTurn, Turns: []string{id}}})
	a, _ := m.st.Activity("a#1")
	if tag, _ := m.sourceTag(a); tag != "during claude" {
		t.Errorf("tag %q", tag)
	}

	send(m, model.AgentHealth{{Client: "claude", LastEvent: m.now.Add(-12 * time.Second)},
		{Client: "codex-exec", LastEvent: m.now.Add(-5 * time.Minute)}, {Client: "spool", Drops: 2}})
	if got := ansi.Strip(m.renderStatus()); !strings.Contains(got, "agents: claude 12s · codex 5m · spool !") {
		t.Errorf("status %q", got)
	}
}

func TestSourceTags(t *testing.T) {
	m := newAgents(t, 80, 24)
	m.live = true
	cases := []struct {
		a    model.Activity
		want string
	}{
		{model.Activity{Type: model.ActivitySave, Source: model.SourceUnknown}, "observed"},
		{model.Activity{Type: model.ActivitySave, Source: model.SourceCodex, Attribution: model.AttributionReported}, "reported·codex"},
		{model.Activity{Type: model.ActivitySave, Source: model.SourceUnknown, Attribution: model.AttributionDuringTurn}, "during agent"},
		{model.Activity{Type: model.ActivityCommit, Source: model.SourceUnknown, CommitSHA: "7a8b9c0"}, "Lee Park"},
		{model.Activity{Type: model.ActivityCommit, Source: model.SourceUnknown, CommitSHA: "missing"}, "observed"},
	}
	for _, c := range cases {
		if got, _ := m.sourceTag(c.a); got != c.want {
			t.Errorf("%+v: tag %q, want %q", c.a, got, c.want)
		}
	}
}

// A reported file opens the version it had when the turn ended, never a
// later one silently, and the diff says which version that is. A save row
// in the timeline opens its own version.
func TestReportedFileOpensTheTurnsVersion(t *testing.T) {
	setup := func(t *testing.T, edit func(m *Model, v1 model.FileVersion)) *Model {
		t.Helper()
		m := newAgents(t, 80, 24)
		v1, ok := m.st.LatestVersion(scenario.ShopCart, scenario.TotalPath)
		if !ok || v1.Seq != 1 {
			t.Fatalf("scenario: %+v", v1)
		}
		later := v1
		later.ID, later.Seq, later.ObservedAt = v1.ID+"-later", 2, v1.ObservedAt.Add(time.Hour)
		m.st.Versions[later.ID] = later
		edit(m, v1)
		press(m, "j", "enter", "j", "j", "j", "j", "j", "i", "enter") // the Claude turn's first reported file
		return m
	}
	opened := func(m *Model) model.FileVersion {
		top := m.stack[len(m.stack)-1]
		if top.kind != screenDiff {
			t.Fatalf("top screen %+v", top)
		}
		return m.st.Versions[top.files[top.idx]]
	}

	m := setup(t, func(*Model, model.FileVersion) {})
	if v := opened(m); v.Seq != 1 {
		t.Fatalf("opened %s, want v1 (the version at the end of the turn)", v.Label())
	}
	mustContain(t, m, "v1: newest version during this turn")

	m = setup(t, func(m *Model, v1 model.FileVersion) { // observed before the turn only
		v1.ObservedAt = v1.ObservedAt.Add(-time.Hour)
		m.st.Versions[v1.ID] = v1
	})
	if v := opened(m); v.Seq != 1 {
		t.Fatalf("opened %s, want v1 (the newest before the turn ended)", v.Label())
	}
	mustContain(t, m, "v1: none observed during this turn; version before it")

	m = setup(t, func(m *Model, v1 model.FileVersion) { delete(m.st.Versions, v1.ID) }) // only a later one
	if v := opened(m); v.Seq != 2 {
		t.Fatalf("opened %s, want v2", v.Label())
	}
	mustContain(t, m, "v2: none up to this turn's end; newest, observed later")

	// A save seen within the timing tolerance after the turn ended never
	// beats one seen during it, and is labelled when it is the pick.
	turnEnd := func(m *Model, v1 model.FileVersion) time.Time {
		t.Helper()
		for _, it := range m.st.Interactions {
			for _, f := range it.Reported {
				if f.Worktree == v1.Worktree && f.Path == v1.Path && !it.End.IsZero() &&
					!v1.ObservedAt.Before(it.Start) && !v1.ObservedAt.After(it.End) {
					return it.End
				}
			}
		}
		t.Fatal("no finished turn reports total.go v1")
		return time.Time{}
	}
	m = setup(t, func(m *Model, v1 model.FileVersion) {
		slack := v1
		slack.ID, slack.Seq, slack.ObservedAt = v1.ID+"-slack", 3, turnEnd(m, v1).Add(time.Second)
		m.st.Versions[slack.ID] = slack
	})
	if v := opened(m); v.Seq != 1 {
		t.Fatalf("opened %s, want v1 (seen during the turn) over v3 (1s after it)", v.Label())
	}
	mustContain(t, m, "v1: newest version during this turn")
	m = setup(t, func(m *Model, v1 model.FileVersion) {
		v1.ObservedAt = turnEnd(m, v1).Add(time.Second)
		m.st.Versions[v1.ID] = v1
	})
	if v := opened(m); v.Seq != 1 {
		t.Fatalf("opened %s, want v1 (within the tolerance)", v.Label())
	}
	mustContain(t, m, "v1: observed 1s after the turn ended")

	// The timeline row of total.go v1 opens v1 although v2 exists.
	m = newAgents(t, 80, 24)
	v1, _ := m.st.LatestVersion(scenario.ShopCart, scenario.TotalPath)
	later := v1
	later.ID, later.Seq, later.ObservedAt = v1.ID+"-later", 2, v1.ObservedAt.Add(time.Hour)
	m.st.Versions[later.ID] = later
	for _, a := range m.st.Timeline(scenario.ShopCart) {
		if a.Type == model.ActivitySave && len(a.VersionIDs) == 1 && a.VersionIDs[0] == v1.ID {
			m.open(a)
			if v := opened(m); v.ID != v1.ID {
				t.Fatalf("save row of v1 opened %s", v.Label())
			}
			return
		}
	}
	t.Fatal("no save row for total.go v1")
}
