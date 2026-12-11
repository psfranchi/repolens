package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// Dogfood pass 1 regressions (D1–D10): live UI findings on a real repo.

// D2: backfilled commit rows recorded by older versions carry a "before
// monitoring: " summary prefix; the row shows the subject and [pre] only.
func TestBackfilledRowDropsLegacyPrefix(t *testing.T) {
	m := newAgents(t, 160, 24)
	for i, a := range m.st.Activities {
		if a.ID == "main-pre" {
			m.st.Activities[i].Summary = "before monitoring: " + a.Summary
		}
	}
	press(m, "enter")
	got := screenText(m)
	if strings.Contains(got, "before monitoring") || !strings.Contains(got, "7a8b9c0 chore: initial layout [pre]") {
		t.Fatalf("backfilled row:\n%s", got)
	}
}

// row returns the rendered timeline line of the visible row id.
func row(t *testing.T, m *Model, id string) string {
	t.Helper()
	_, w := m.paneWidths()
	for _, it := range m.timelineItems(w) {
		if it.id == id {
			return ansi.Strip(it.lines[0])
		}
	}
	t.Fatalf("no row %q in %v", id, ids(m.visible()))
	return ""
}

func ids(list []model.Activity) []string {
	var out []string
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

// D6: the turn state is always shown, whatever the room: labels and counts
// go first, then the title is cut.
func TestTurnSummaryKeepsState(t *testing.T) {
	it := model.Interaction{Provider: model.SourceClaude, Seq: 12, Agent: "builder", State: model.TurnInterrupted,
		Tools:    make([]model.ToolCall, 19),
		Reported: make([]model.ReportedFile, 3),
		Runs:     []model.SubagentRun{{ID: "a1"}, {ID: "a2"}}}
	for room := 14; room <= 90; room++ {
		got := ansi.Strip(turnSummary(it, room))
		if ansi.StringWidth(got) > room || !strings.HasSuffix(got, "interrupted") {
			t.Errorf("room %d: %q", room, got)
		}
	}
	if got := ansi.Strip(turnSummary(it, 90)); got != "claude · turn 12 · builder · 19 tools · +2 subagents · 3 files reported · interrupted" {
		t.Errorf("wide: %q", got)
	}
	m := newAgents(t, 100, 24)
	press(m, "enter")
	if r := row(t, m, "main#agent-1"); !strings.HasSuffix(strings.TrimSpace(r), "interrupted") {
		t.Errorf("agent row at 100 columns cuts the state: %q", r)
	}
}

// D4: a turn's subagents get rows of their own under it, and the parent
// row counts them.
func TestSubagentRows(t *testing.T) {
	m := newAgents(t, 140, 40)
	press(m, "j", "enter")
	list := ids(m.visible())
	parent := indexOf(list, "cart#agent-3")
	sub := subagentRowID("cart#agent-3", scenario.ReviewerAgent)
	if parent < 0 || indexOf(list, sub) != parent+1 {
		t.Fatalf("rows %q: subagent row not right under its turn", list)
	}
	if r := row(t, m, "cart#agent-3"); !strings.Contains(r, "claude · turn 3 · 5 tools · +1 subagent · done") {
		t.Errorf("parent row %q", r)
	}
	if r := row(t, m, sub); !strings.Contains(r, "claude · turn 3 · reviewer (a7f3c21…) · 2 tools · done") {
		t.Errorf("subagent row %q", r)
	}
	// Enter on the subagent row opens the turn at the subagent's tools.
	for m.pos(scenario.ShopCart).cursor != sub {
		press(m, "j")
	}
	press(m, "enter")
	if len(m.stack) != 1 || m.stack[0].kind != screenInteraction {
		t.Fatalf("enter on a subagent row: %+v", m.stack)
	}
	mustContain(t, m, "reviewer (a7f3c21…) · 2 tools · done", "Run the cart tests")
}

// D4/D8: the interaction screen groups tools by agent and lists them all,
// scrolling with j/k instead of cutting at a fixed count.
func TestInteractionToolsGroupedAndScroll(t *testing.T) {
	m := newAgents(t, 80, 24)
	it := m.st.Interactions[scenario.ClaudeTurn]
	for i := 0; i < 30; i++ {
		it.Tools = append(it.Tools, model.ToolCall{At: it.End, Tool: "Bash", Summary: fmt.Sprintf("step %02d", i)})
	}
	m.st.Interactions[it.ID] = it
	press(m, "j", "enter")
	for m.pos(scenario.ShopCart).cursor != "cart#agent-3" {
		press(m, "j")
	}
	press(m, "enter")
	seen := screenText(m)
	for i := 0; i < 60; i++ {
		press(m, "j")
		seen += screenText(m)
	}
	if !strings.Contains(seen, "builder · 35 tools") || !strings.Contains(seen, "step 29") || !strings.Contains(seen, "reviewer (a7f3c21…) · 2 tools · done") {
		t.Errorf("last tool or subagent group never shown")
	}
	if strings.Contains(seen, " more\n") && strings.Contains(seen, "  … ") {
		t.Errorf("tools capped")
	}
}

// D9: a continuation turn without tools (a subagent's result coming back)
// has no timeline row; the turn it continues says it came back.
func TestEmptyContinuationFolded(t *testing.T) {
	m := newAgents(t, 140, 40)
	press(m, "j", "enter")
	if indexOf(ids(m.visible()), "cart#agent-4") >= 0 {
		t.Fatalf("0-tool continuation has a row: %v", ids(m.visible()))
	}
	for m.pos(scenario.ShopCart).cursor != "cart#agent-3" {
		press(m, "j")
	}
	press(m, "enter")
	mustContain(t, m, "subagent result received 14:13:42")
}

// D3: changes during a turn are grouped by worktree: the one viewed first,
// the others under "in other worktrees".
func TestInteractionChangesByWorktree(t *testing.T) {
	m := newAgents(t, 140, 40)
	v := model.FileVersion{ID: "shop:main/hookcfg.go#1", Worktree: scenario.ShopMain, Path: "internal/hookcfg.go", Seq: 1, ObservedAt: m.now}
	m.st.Versions[v.ID] = v
	m.st.Activities = append(m.st.Activities, model.Activity{ID: "main-hookcfg", Worktree: scenario.ShopMain, Type: model.ActivitySave,
		Source: model.SourceClaude, Start: m.st.Interactions[scenario.ClaudeTurn].Start, End: m.st.Interactions[scenario.ClaudeTurn].End,
		Files: []string{v.Path}, VersionIDs: []string{v.ID}, Attribution: model.AttributionDuringTurn, Turns: []string{scenario.ClaudeTurn}})
	press(m, "j", "enter")
	for m.pos(scenario.ShopCart).cursor != "cart#agent-3" {
		press(m, "j")
	}
	press(m, "enter")
	got := screenText(m)
	here, other, file := strings.Index(got, "go.sum"), strings.Index(got, "in other worktrees"), strings.Index(got, "internal/hookcfg.go")
	if here < 0 || other < 0 || file < 0 || !(here < other && other < file) || !strings.Contains(got, "shop / main") {
		t.Errorf("changes not grouped by worktree (go.sum %d, heading %d, other file %d):\n%s", here, other, file, got)
	}
}

// D7: consecutive saves of one file in one turn within the burst window
// are one row "path v8–v10"; it expands to its versions and opens the
// newest.
func TestRapidSavesGrouped(t *testing.T) {
	m := newAgents(t, 140, 40)
	base := m.st.Interactions[scenario.InterruptedTurn].Start
	var vids []string
	for i, seq := range []int{8, 9, 10} {
		v := model.FileVersion{ID: fmt.Sprintf("shop:main/attrib.go#%d", seq), Worktree: scenario.ShopMain, Path: "cmd/attrib.go",
			Seq: seq, ObservedAt: base.Add(time.Duration(i*4) * time.Second), State: model.Uncommitted}
		m.st.Versions[v.ID] = v
		vids = append(vids, v.ID)
		m.st.Activities = append(m.st.Activities, model.Activity{ID: fmt.Sprintf("main-attrib-%d", seq), Worktree: scenario.ShopMain,
			Type: model.ActivitySave, Source: model.SourceClaude, Start: v.ObservedAt, End: v.ObservedAt, Saves: []time.Time{v.ObservedAt},
			Files: []string{v.Path}, VersionIDs: []string{v.ID}, Attribution: model.AttributionDuringTurn, Turns: []string{scenario.InterruptedTurn}})
	}
	press(m, "enter")
	list := ids(m.visible())
	if indexOf(list, "main-attrib-8") < 0 || indexOf(list, "main-attrib-9") >= 0 || indexOf(list, "main-attrib-10") >= 0 {
		t.Fatalf("rows %q, want one row for the three saves", list)
	}
	r := row(t, m, "main-attrib-8")
	if !strings.Contains(r, "save×3") || !strings.Contains(r, "cmd/attrib.go v8–v10") {
		t.Errorf("grouped row %q", r)
	}
	for m.pos(scenario.ShopMain).cursor != "main-attrib-8" {
		press(m, "j")
	}
	press(m, "space")
	mustContain(t, m, "v8 of attrib.go", "v10 of attrib.go")
	press(m, "enter")
	if top := m.stack[len(m.stack)-1]; top.kind != screenDiff || top.files[top.idx] != vids[2] {
		t.Errorf("enter opened %+v, want the newest version", top)
	}
}

// D6: a row that exactly fills the pane with nothing on the right is not
// cut (spread used to add a separator space and lose the last cell).
func TestSpreadExactFit(t *testing.T) {
	if got := spread("claude · turn 16 · done", "", 23); got != "claude · turn 16 · done" {
		t.Errorf("exact fit = %q", got)
	}
	if got := spread("abc", "xyz", 6); got != "abc x…" {
		t.Errorf("overflow with a right part = %q", got)
	}
}

// D4: a subagent row too narrow for the turn title keeps the subagent and
// its state, nested under its turn.
func TestSubagentSummaryNarrow(t *testing.T) {
	it := model.Interaction{Provider: model.SourceClaude, Seq: 16, State: model.TurnRunning,
		Tools: []model.ToolCall{{AgentID: "a84017"}}}
	r := model.SubagentRun{ID: "a84017", Type: "builder"}
	if got := ansi.Strip(subagentSummary(it, r, 34)); got != "↳ builder (a84017) · 1 tool · running" && got != "↳ builder · 1 tool · running" {
		t.Errorf("narrow subagent row %q", got)
	}
}

// D4: a subagent that only stopped in a turn (its tools ran in an earlier
// one) gets no row there and is not counted.
func TestStoppedEmptyRunHasNoRow(t *testing.T) {
	m := newAgents(t, 140, 40)
	it := m.st.Interactions[scenario.ClaudeTurn]
	it.Runs = append(it.Runs, model.SubagentRun{ID: "late", Type: "security", Start: it.End, End: it.End, Stopped: true})
	m.st.Interactions[it.ID] = it
	press(m, "j", "enter")
	if indexOf(ids(m.visible()), subagentRowID("cart#agent-3", "late")) >= 0 {
		t.Errorf("stopped run without tools has a row")
	}
	if r := row(t, m, "cart#agent-3"); !strings.Contains(r, "+1 subagent ") {
		t.Errorf("parent row %q counts it", r)
	}
}

// A main agent without a type of its own reports the provider as its type:
// the row does not repeat it ("claude · turn 3 · claude · …").
func TestTurnSummaryDropsProviderLabel(t *testing.T) {
	it := model.Interaction{Provider: model.SourceClaude, Seq: 3, Agent: "claude", State: model.TurnDone,
		Tools: make([]model.ToolCall, 5)}
	if got := turnSummary(it, 120); got != "claude · turn 3 · 5 tools · done" {
		t.Errorf("main agent: %q", got)
	}
	it.Agent = "builder"
	if got := turnSummary(it, 120); got != "claude · turn 3 · builder · 5 tools · done" {
		t.Errorf("typed agent: %q", got)
	}
}
