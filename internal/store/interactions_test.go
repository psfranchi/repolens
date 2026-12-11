package store

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/model"
)

const (
	fixtureSession = "0e2341cf-2326-42f6-96c8-8110492d946b"
	fixtureTurn1   = "342e2724-66ea-4356-a25a-2f17ae3906ea"
)

// History restores agent turns as interactions (tools, reported files,
// stored text), and links attributed activities to them.
func TestLoadStateInteractions(t *testing.T) {
	a := newAgentDB(t)
	a.ingest(claudeRecords(t, "claude-session.jsonl", true))
	if _, err := a.s.w.ExecContext(a.ctx, `INSERT INTO observations(key, worktree_id, kind, source, observed_at, start, "end")
		VALUES ('repo:main#1', ?, 'save', 'git', ?, ?, ?)`, a.wt.ID, unixNano(t0), unixNano(t0), unixNano(t0.Add(3*time.Second))); err != nil {
		t.Fatal(err)
	}
	first := TurnRef{Provider: "claude", SessionID: fixtureSession, TurnKey: fixtureTurn1}
	if err := a.s.Attribute(a.ctx, []AttributionUpdate{{Observation: "repo:main#1", Attribution: Reported, Source: "claude", Turns: []TurnRef{first}}}); err != nil {
		t.Fatal(err)
	}
	loaded, err := a.s.LoadState(a.ctx, LoadOptions{Window: 24 * time.Hour, MaxActivities: 100})
	if err != nil {
		t.Fatal(err)
	}
	its := map[string]model.Interaction{}
	acts := map[string]model.Activity{}
	for _, u := range loaded.Updates {
		for _, e := range u.Events {
			if e.Interaction != nil {
				its[e.Interaction.ID] = *e.Interaction
			}
			if e.Activity.ID != "" {
				acts[e.Activity.ID] = e.Activity
			}
		}
	}
	id := model.InteractionID(model.SourceClaude, fixtureSession, fixtureTurn1)
	it, ok := its[id]
	if !ok || len(its) != 2 {
		t.Fatalf("interactions %v, want 2 including %s", its, id)
	}
	if it.Seq != 1 || it.State != model.TurnDone || it.Prompt == "" || it.Continuation {
		t.Errorf("turn 1 = seq %d state %s prompt %q continuation %v", it.Seq, it.State, it.Prompt, it.Continuation)
	}
	var tools []string
	for _, tc := range it.Tools {
		tools = append(tools, tc.Tool+":"+tc.Agent)
	}
	if got := strings.Join(tools, " "); got != "Write: Bash: Agent: Bash:general-purpose" {
		t.Errorf("tools %q", got)
	}
	if len(it.Subagents) != 1 || it.Subagents[0] != "general-purpose" {
		t.Errorf("subagents %v", it.Subagents)
	}
	if len(it.Reported) != 1 || it.Reported[0] != (model.ReportedFile{Worktree: "repo:main", Path: "hello.txt", Op: "add"}) {
		t.Errorf("reported %+v", it.Reported)
	}
	save := acts["repo:main#1"]
	if save.Attribution != model.AttributionReported || save.Source != model.SourceClaude || len(save.Turns) != 1 || save.Turns[0] != id {
		t.Errorf("save activity %+v", save)
	}
	for _, act := range acts {
		if act.Type == model.ActivityAgent && act.Turns[0] == id && (len(act.Files) != 1 || act.Files[0] != "hello.txt") {
			t.Errorf("agent activity files %v, want the reported file", act.Files)
		}
	}
}

func TestAgentTurns(t *testing.T) {
	a := newAgentDB(t)
	a.ingest(claudeRecords(t, "claude-session.jsonl", false))
	evs, err := a.s.AgentTurns(a.ctx, []TurnRef{
		{Provider: "claude", SessionID: fixtureSession, TurnKey: fixtureTurn1},
		{Provider: "claude", SessionID: fixtureSession},                        // latest turn: the continuation
		{Provider: "claude", SessionID: fixtureSession, TurnKey: fixtureTurn1}, // duplicate
		{Provider: "codex", SessionID: "nope", TurnKey: "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("%d events, want one per turn", len(evs))
	}
	for i, e := range evs {
		if e.Interaction == nil || e.Activity.Type != model.ActivityAgent || e.Activity.Worktree != "repo:main" ||
			e.Activity.Turns[0] != e.Interaction.ID || e.Interaction.Seq != i+1 {
			t.Errorf("event %d: %+v", i, e)
		}
	}
	if !evs[1].Interaction.Continuation || evs[1].Interaction.Prompt != "" {
		t.Errorf("turn 2 %+v", evs[1].Interaction)
	}
	h, err := a.s.AgentHealth(a.ctx)
	if err != nil || len(h) != 1 || h[0].Client != "claude" || h[0].Unknown != 4 {
		t.Errorf("health %+v %v", h, err)
	}
}

// A failed or unfinished file tool is listed with its paths, but its files
// are not reported changes of the turn (C1).
func TestInteractionReportedOnlyCompletedTools(t *testing.T) {
	a := newAgentDB(t)
	ev := func(kind agent.Kind, s float64, mods ...func(*agent.Event)) agent.Record {
		e := agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: "p1", Kind: kind, Cwd: "/work/repo",
			RecvAt: t0.Add(time.Duration(s * float64(time.Second)))}
		for _, m := range mods {
			m(&e)
		}
		return agent.NewRecord("claude", e)
	}
	write := func(path string, status agent.Status) func(*agent.Event) {
		return func(e *agent.Event) {
			e.Tool, e.Status, e.ToolUseID = "Write", status, path
			e.Paths = []agent.PathChange{{Path: "/work/repo/" + path, Op: agent.OpUpdate}}
		}
	}
	a.ingest([]agent.Record{
		ev(agent.KindPrompt, 0),
		ev(agent.KindTool, 1, write("ok.txt", agent.StatusCompleted)),
		ev(agent.KindTool, 2, write("failed.txt", agent.StatusFailed)),
		ev(agent.KindTool, 3, write("cut.txt", agent.StatusInterrupted)),
		ev(agent.KindStop, 4),
	})
	evs, err := a.s.AgentTurns(a.ctx, []TurnRef{{Provider: "claude", SessionID: "s", TurnKey: "p1"}})
	if err != nil || len(evs) != 1 || evs[0].Interaction == nil {
		t.Fatalf("turns %+v %v", evs, err)
	}
	it := evs[0].Interaction
	if len(it.Tools) != 3 || len(it.Tools[1].Paths) != 1 {
		t.Errorf("tools %+v: every call is listed with its paths", it.Tools)
	}
	if len(it.Reported) != 1 || it.Reported[0].Path != "ok.txt" {
		t.Errorf("reported %+v, want only ok.txt", it.Reported)
	}
	if f := evs[0].Activity.Files; len(f) != 1 || f[0] != "ok.txt" {
		t.Errorf("agent activity files %v, want only ok.txt", f)
	}
}

// D4: an interaction lists each subagent's run (id, type, first and last
// event, stopped or not) and tags its tool calls with the subagent's id.
func TestInteractionSubagentRuns(t *testing.T) {
	a := newAgentDB(t)
	ev := func(kind agent.Kind, s float64, agentID, agentType string) agent.Record {
		e := agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: "p1", Kind: kind, Cwd: "/work/repo",
			RecvAt: t0.Add(time.Duration(s * float64(time.Second))), AgentID: agentID, AgentType: agentType}
		if kind == agent.KindTool {
			e.Tool, e.Status, e.ToolUseID = "Bash", agent.StatusCompleted, agentID+"-"+strconv.FormatFloat(s, 'f', 1, 64)
		}
		return agent.NewRecord("claude", e)
	}
	a.ingest([]agent.Record{
		ev(agent.KindPrompt, 0, "", ""),
		ev(agent.KindTool, 1, "", ""),
		ev(agent.KindSubagentStart, 2, "a1", "builder"),
		ev(agent.KindTool, 3, "a1", "builder"),
		ev(agent.KindSubagentStart, 3.5, "a2", "builder"),
		ev(agent.KindTool, 4, "a2", "builder"),
		ev(agent.KindTool, 5, "a1", "builder"),
		ev(agent.KindSubagentStop, 6, "a1", "builder"),
	})
	evs, err := a.s.AgentTurns(a.ctx, []TurnRef{{Provider: "claude", SessionID: "s", TurnKey: "p1"}})
	if err != nil || len(evs) != 1 || evs[0].Interaction == nil {
		t.Fatalf("turns %+v %v", evs, err)
	}
	it := evs[0].Interaction
	var ids []string
	for _, tc := range it.Tools {
		ids = append(ids, tc.AgentID)
	}
	if strings.Join(ids, ",") != ",a1,a2,a1" {
		t.Errorf("tool agent ids %q", ids)
	}
	if len(it.Runs) != 2 {
		t.Fatalf("runs %+v", it.Runs)
	}
	r1, r2 := it.Runs[0], it.Runs[1]
	if r1.ID != "a1" || r1.Type != "builder" || !r1.Stopped || !r1.Start.Equal(t0.Add(2*time.Second)) || !r1.End.Equal(t0.Add(6*time.Second)) {
		t.Errorf("run a1 %+v", r1)
	}
	if r2.ID != "a2" || r2.Stopped || !r2.End.Equal(t0.Add(4*time.Second)) {
		t.Errorf("run a2 %+v", r2)
	}
}

// A tool call's git operation is stored with its event and restored; an
// event recorded before (NULL) gets its stored summary classified.
func TestToolGitOpRestored(t *testing.T) {
	a := newAgentDB(t)
	recs := claudeRecords(t, "claude-session.jsonl", false)
	bash := -1
	for i, r := range recs {
		if r.Event.Kind == agent.KindTool && r.Event.Tool == "Bash" && r.Event.AgentID == "" {
			bash = i
			break
		}
	}
	if bash < 0 {
		t.Fatal("fixture has no main-agent Bash call")
	}
	recs[bash].Event.GitOp = model.GitOp{Verb: "push", Class: model.GitHistory}
	a.ingest(recs)
	if n := a.count(`SELECT count(*) FROM agent_events WHERE git_verb = 'push' AND git_class = 'history'`); n != 1 {
		t.Fatalf("%d events store the push", n)
	}
	// The subagent's Bash call, as recorded before git operations were.
	if _, err := a.s.w.ExecContext(a.ctx, `UPDATE agent_events SET git_verb = NULL, git_class = NULL, summary = 'git reset --hard'
		WHERE kind = 'tool' AND tool = 'Bash' AND agent_id != ''`); err != nil {
		t.Fatal(err)
	}
	loaded, err := a.s.LoadState(a.ctx, LoadOptions{Window: 24 * time.Hour, MaxActivities: 100})
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, u := range loaded.Updates {
		for _, e := range u.Events {
			if e.Interaction == nil || e.Interaction.ID != model.InteractionID(model.SourceClaude, fixtureSession, fixtureTurn1) {
				continue
			}
			for _, tc := range e.Interaction.Tools {
				ops = append(ops, tc.Tool+":"+tc.GitOp.Verb+":"+string(tc.GitOp.Class))
			}
		}
	}
	if got := strings.Join(ops, " "); got != "Write:: Bash:push:history Agent:: Bash:reset:discard" {
		t.Errorf("tool git ops %q", got)
	}
}
