package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// hostile carries terminal escapes an injected agent could have stored:
// OSC 52 (clipboard), erase screen, a bell and a bidi override.
const hostile = "\x1b]52;c;aGVsbG8=\a\x1b[2J‮"

func poison(it model.Interaction) model.Interaction {
	it.Prompt += hostile
	it.Response += hostile
	it.Agent += hostile
	it.SessionID += hostile
	tools := make([]model.ToolCall, len(it.Tools))
	for i, tc := range it.Tools {
		tc.Tool += hostile
		tc.Summary += hostile
		tools[i] = tc
	}
	it.Tools = tools
	rep := make([]model.ReportedFile, len(it.Reported))
	for i, f := range it.Reported {
		f.Path += hostile
		rep[i] = f
	}
	it.Reported = rep
	return it
}

func assertNoControls(t *testing.T, where, view string) {
	t.Helper()
	for _, bad := range []string{"\x1b]", "\a", "\x1b[2J", "‮"} {
		if strings.Contains(view, bad) {
			t.Errorf("%s: view contains %q", where, bad)
		}
	}
}

// TestStoredAgentTextCannotDriveTerminal: escapes in stored agent data
// (restored state or live events) never reach the rendered view
// (security review F7).
func TestStoredAgentTextCannotDriveTerminal(t *testing.T) {
	sc := scenario.Agents(fixedNow)
	for id, it := range sc.State.Interactions {
		sc.State.Interactions[id] = poison(it)
	}
	m := New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	press(m, "j", "enter", "j", "space")
	assertNoControls(t, "timeline", m.View().Content)
	press(m, "enter")
	if len(m.stack) == 0 || m.stack[len(m.stack)-1].kind != screenInteraction {
		t.Fatalf("not on the interaction screen: %+v", m.stack)
	}
	assertNoControls(t, "interaction", m.View().Content)

	// A live event carrying a poisoned interaction.
	sc = scenario.Agents(fixedNow)
	m = New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	for id, it := range sc.State.Interactions {
		p := poison(it)
		p.ID = id
		m.applyEvent(model.Event{Interaction: &p})
	}
	press(m, "j", "enter", "j", "space")
	assertNoControls(t, "live timeline", m.View().Content)
	press(m, "enter")
	assertNoControls(t, "live interaction", m.View().Content)
}

// TestFileNamesKeepIdentity: a reported file name with a newline keeps it
// in the state (it is not the same file as the name without it) and shows
// it escaped (security review round 2 #7).
func TestFileNamesKeepIdentity(t *testing.T) {
	sc := scenario.Agents(fixedNow)
	var id string
	for k, it := range sc.State.Interactions {
		if len(it.Reported) > 0 {
			id = k
			break
		}
	}
	if id == "" {
		t.Fatal("scenario has no reported files")
	}
	it := sc.State.Interactions[id]
	rep := append([]model.ReportedFile(nil), it.Reported...)
	rep[0].Path = "a\nb\x1b[2J.go"
	it.Reported = rep
	sc.State.Interactions[id] = it
	m := New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	if got := m.st.Interactions[id].Reported[0].Path; got != "a\nb\x1b[2J.go" {
		t.Errorf("state path = %q", got)
	}
	m.stack = append(m.stack, screen{kind: screenInteraction, files: []string{id}})
	view := m.View().Content
	assertNoControls(t, "interaction", view)
	if !strings.Contains(view, `a\x0ab\x1b[2J.go`) {
		t.Errorf("escaped name missing from view:\n%s", view)
	}
}
