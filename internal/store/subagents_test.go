package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/model"
)

// Background subagents (D11, D12): Claude files a background subagent's
// events under the session's CURRENT prompt_id, so they arrive under
// later turns. They belong to the turn that launched the subagent, which
// runs until its Stop and every SubagentStop of its own subagents.

// hook builds a Claude hook payload of session "s" received at sec.
func hook(sec int, prompt, event, extra string) agent.Record {
	raw := fmt.Sprintf(`{"session_id":"s","cwd":"/work/repo","prompt_id":%q,"hook_event_name":%q%s}`, prompt, event, extra)
	return agent.NewRecord("claude", agent.ParseClaude([]byte(raw), t0.Add(time.Duration(sec)*time.Second), agent.Options{}))
}

func userPrompt(sec int, prompt string) agent.Record {
	return hook(sec, prompt, "UserPromptSubmit", `,"prompt":"do it"`)
}

func taskNotification(sec int, prompt string) agent.Record {
	return hook(sec, prompt, "UserPromptSubmit", `,"prompt":"<task-notification>done</task-notification>"`)
}

// launch: the Agent tool starts background subagent id in turn prompt.
func launch(sec int, prompt, id string) []agent.Record {
	return []agent.Record{
		hook(sec, prompt, "SubagentStart", fmt.Sprintf(`,"agent_id":%q,"agent_type":"builder"`, id)),
		hook(sec, prompt, "PostToolUse", fmt.Sprintf(`,"tool_name":"Agent","tool_use_id":"launch-%s","tool_input":{"description":"build"},"tool_response":{"isAsync":true,"status":"async_launched","agentId":%q}`, id, id)),
	}
}

// subagentWrite: subagent id writes file, its event carrying prompt.
func subagentWrite(sec int, prompt, id, file string) agent.Record {
	return hook(sec, prompt, "PostToolUse", fmt.Sprintf(`,"agent_id":%q,"agent_type":"builder","tool_name":"Write","tool_use_id":"w-%s-%d","tool_input":{"file_path":"/work/repo/%s"},"tool_response":{"type":"create"}`, id, id, sec, file))
}

func subagentStop(sec int, prompt, id string) agent.Record {
	return hook(sec, prompt, "SubagentStop", fmt.Sprintf(`,"agent_id":%q,"agent_type":"builder"`, id))
}

// stop: the main agent stops, listing the background tasks still running.
func stop(sec int, prompt string, running ...string) agent.Record {
	tasks := ""
	for i, id := range running {
		if i > 0 {
			tasks += ","
		}
		tasks += fmt.Sprintf(`{"id":%q,"type":"subagent","status":"running"}`, id)
	}
	return hook(sec, prompt, "Stop", `,"background_tasks":[`+tasks+`]`)
}

func batch(groups ...any) []agent.Record {
	var out []agent.Record
	for _, g := range groups {
		switch v := g.(type) {
		case agent.Record:
			out = append(out, v)
		case []agent.Record:
			out = append(out, v...)
		}
	}
	return out
}

// drain records a batch the way the attributor does.
func (a *agentDB) drain(tr *agent.Tracker, recs []agent.Record) {
	a.t.Helper()
	recs = tr.Normalize(recs)
	a.ingest(recs)
	tr.Add(recs)
}

// turn reads one turn of session "s" as the UI gets it.
func (a *agentDB) turn(key string) model.Interaction {
	a.t.Helper()
	evs, err := a.s.AgentTurns(a.ctx, []TurnRef{{Provider: "claude", SessionID: "s", TurnKey: key}})
	if err != nil {
		a.t.Fatal(err)
	}
	for _, e := range evs {
		if e.Interaction != nil {
			return *e.Interaction
		}
	}
	a.t.Fatalf("turn %s not found", key)
	return model.Interaction{}
}

// toolsOf lists a turn's tool calls as "tool:agent".
func toolsOf(it model.Interaction) []string {
	var out []string
	for _, tc := range it.Tools {
		out = append(out, tc.Tool+":"+tc.AgentID)
	}
	return out
}

func checkTurn(t *testing.T, it model.Interaction, state model.TurnState, tools []string, stopped ...string) {
	t.Helper()
	if it.State != state {
		t.Errorf("turn %d: state %s, want %s", it.Seq, it.State, state)
	}
	if state == model.TurnRunning && !it.End.IsZero() {
		t.Errorf("turn %d: running with an end %v", it.Seq, it.End)
	}
	if got := toolsOf(it); !slices.Equal(got, tools) {
		t.Errorf("turn %d: tools %v, want %v", it.Seq, got, tools)
	}
	var got []string
	for _, r := range it.Runs {
		if r.Stopped {
			got = append(got, r.ID)
		}
	}
	if !slices.Equal(got, stopped) {
		t.Errorf("turn %d: stopped runs %v, want %v", it.Seq, got, stopped)
	}
}

// Prompt A launches a background builder; the user sends prompt B; the
// builder's tools and SubagentStop arrive with B's prompt_id.
func backgroundReplay() (first, second []agent.Record) {
	first = batch(
		userPrompt(0, "pA"),
		launch(1, "pA", "ag1"),
		stop(3, "pA", "ag1"),
		userPrompt(5, "pB"),
	)
	second = batch(
		subagentWrite(6, "pB", "ag1", "a.txt"),
		stop(7, "pB", "ag1"), // background_tasks is session-wide
		subagentStop(9, "pB", "ag1"),
		taskNotification(10, "pC"),
		stop(11, "pC"),
	)
	return first, second
}

func TestBackgroundSubagentBelongsToLaunchingTurn(t *testing.T) {
	a := newAgentDB(t)
	tr := agent.NewTracker()
	first, second := backgroundReplay()
	a.drain(tr, first)
	a.drain(tr, second[:2]) // the write and B's Stop
	checkTurn(t, a.turn("pA"), model.TurnRunning, []string{"Agent:", "Write:ag1"})
	checkTurn(t, a.turn("pB"), model.TurnDone, nil)

	a.drain(tr, second[2:])
	pa := a.turn("pA")
	checkTurn(t, pa, model.TurnDone, []string{"Agent:", "Write:ag1"}, "ag1")
	if !pa.End.Equal(t0.Add(9 * time.Second)) {
		t.Errorf("turn A ends %v, want at its subagent's stop", pa.End)
	}
	checkTurn(t, a.turn("pB"), model.TurnDone, nil)
	checkTurn(t, a.turn("pC"), model.TurnDone, nil)
	if n := a.count(`SELECT count(*) FROM turns WHERE state = 'open' OR open_tasks != ''`); n != 0 {
		t.Errorf("%d turns left open", n)
	}
}

// A monitor restart between the launch and the subagent's later events
// keeps the launching turn (the tracker is restored from the store).
func TestBackgroundSubagentSurvivesRestart(t *testing.T) {
	a := newAgentDB(t)
	first, second := backgroundReplay()
	a.drain(agent.NewTracker(), first)

	tr := agent.NewTracker()
	states, err := a.s.AgentSessions(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr.Restore(states)
	a.drain(tr, second)
	checkTurn(t, a.turn("pA"), model.TurnDone, []string{"Agent:", "Write:ag1"}, "ag1")
	checkTurn(t, a.turn("pB"), model.TurnDone, nil)
}

// Two background subagents launched by different turns, both reporting
// under a third turn's prompt_id: each goes to its own launcher, which
// closes on its own subagent's stop.
func TestConcurrentBackgroundSubagents(t *testing.T) {
	a := newAgentDB(t)
	tr := agent.NewTracker()
	a.drain(tr, batch(
		userPrompt(0, "pA"), launch(1, "pA", "ag1"), stop(2, "pA", "ag1"),
		userPrompt(3, "pB"), launch(4, "pB", "ag2"), stop(5, "pB", "ag1", "ag2"),
		userPrompt(6, "pC"),
		subagentWrite(7, "pC", "ag1", "a.txt"),
		subagentWrite(8, "pC", "ag2", "b.txt"),
		subagentWrite(9, "pC", "ag1", "c.txt"),
		stop(10, "pC", "ag1", "ag2"),
		subagentStop(11, "pC", "ag2"),
	))
	checkTurn(t, a.turn("pA"), model.TurnRunning, []string{"Agent:", "Write:ag1", "Write:ag1"})
	checkTurn(t, a.turn("pB"), model.TurnDone, []string{"Agent:", "Write:ag2"}, "ag2")
	checkTurn(t, a.turn("pC"), model.TurnDone, nil)

	a.drain(tr, batch(subagentStop(12, "pD", "ag1")))
	checkTurn(t, a.turn("pA"), model.TurnDone, []string{"Agent:", "Write:ag1", "Write:ag1"}, "ag1")
	if n := a.count(`SELECT count(*) FROM turns`); n != 3 {
		t.Errorf("%d turns, want 3 (no turn for the subagent's stray prompt_id)", n)
	}
}

// Turns recorded before the fix: stopped turns kept stale open tasks
// (session-wide background lists: subagents other turns launched or that
// stopped under another turn, shell tasks) and phantom turns of a
// later prompt_id hold only subagent events and never stop. A reconcile
// closes them when every subagent involved has stopped.
func TestReconcileStuckTurns(t *testing.T) {
	a := newAgentDB(t)
	ev := func(kind agent.Kind, turn string, sec int, mods ...func(*agent.Event)) agent.Record {
		e := agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: turn, Kind: kind, Cwd: "/work/repo", RecvAt: t0.Add(time.Duration(sec) * time.Second)}
		for _, m := range mods {
			m(&e)
		}
		return agent.NewRecord("claude", e)
	}
	in := func(id string) func(*agent.Event) {
		return func(e *agent.Event) {
			e.AgentID, e.AgentType, e.Tool, e.Status = id, "builder", "Bash", agent.StatusCompleted
		}
	}
	a.ingest([]agent.Record{ // as stored before: no normalization
		ev(agent.KindPrompt, "pA", 0),
		ev(agent.KindSubagentStart, "pA", 1, in("ag1")),
		ev(agent.KindSubagentStart, "pA", 1, in("ag9")),
		ev(agent.KindStop, "pA", 2, func(e *agent.Event) { e.Background = []string{"ag1", "bshell", "ag9"} }),
		ev(agent.KindTool, "pX", 3, in("ag1")), // phantom turn: ag1 stops later
		ev(agent.KindTool, "pY", 4, in("ag9")), // phantom turn: ag9 still runs
		ev(agent.KindPrompt, "pB", 5),
		ev(agent.KindSubagentStop, "pB", 6, in("ag1")),
		ev(agent.KindStop, "pB", 7, func(e *agent.Event) { e.Background = []string{"ag9"} }), // session-wide list
	})
	if got := a.str(`SELECT group_concat(provider_turn_key || ':' || state || ':' || open_tasks, ' ') FROM turns ORDER BY seq`); got != "pA:completed:ag1 bshell ag9 pX:open: pY:open: pB:completed:ag9" {
		t.Fatalf("legacy turns %q", got)
	}
	refs, err := a.s.ReconcileTurns(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.str(`SELECT group_concat(provider_turn_key || ':' || state || ':' || open_tasks, ' ') FROM turns ORDER BY seq`); got != "pA:completed:ag9 pX:completed: pY:open: pB:completed:" {
		t.Errorf("reconciled turns %q", got)
	}
	var keys []string
	for _, r := range refs {
		keys = append(keys, r.TurnKey)
	}
	if !slices.Equal(keys, []string{"pA", "pX", "pB"}) {
		t.Errorf("reconciled refs %v", keys)
	}
	if got := a.str(`SELECT ended_at FROM turns WHERE provider_turn_key = 'pX'`); got != fmt.Sprint(unixNano(t0.Add(3*time.Second))) {
		t.Errorf("phantom turn ends at %s, want its last event", got)
	}
	if refs, err := a.s.ReconcileTurns(a.ctx); err != nil || len(refs) != 0 {
		t.Errorf("second reconcile %v %v, want nothing", refs, err)
	}
}

// A turn waiting for background subagents stops waiting when its session
// ends or the tracker closes it (idle): it never stays running for good.
func TestBackgroundWaitEndsWithSessionOrClose(t *testing.T) {
	a := newAgentDB(t)
	tr := agent.NewTracker()
	a.drain(tr, batch(userPrompt(0, "pA"), launch(1, "pA", "ag1"), stop(2, "pA", "ag1")))
	if it := a.turn("pA"); it.State != model.TurnRunning {
		t.Fatalf("turn A %s, want running while ag1 runs", it.State)
	}
	if err := a.s.CloseTurns(a.ctx, []TurnEnd{{Ref: TurnRef{Provider: "claude", SessionID: "s", TurnKey: "pA"}, At: t0.Add(time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if it := a.turn("pA"); it.State != model.TurnDone || !it.End.Equal(t0.Add(time.Hour)) {
		t.Errorf("closed turn A %s ending %v, want done at the close", it.State, it.End)
	}

	a.drain(tr, batch(userPrompt(10, "pB"), launch(11, "pB", "ag2"), stop(12, "pB", "ag2"), hook(13, "pB", "SessionEnd", `,"reason":"other"`)))
	if it := a.turn("pB"); it.State != model.TurnDone {
		t.Errorf("turn B %s after SessionEnd, want done", it.State)
	}
}
