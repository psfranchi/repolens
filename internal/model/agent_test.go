package model

import (
	"testing"
	"time"
)

func TestApplyInteractionAndGrowingAgentActivity(t *testing.T) {
	s := newTestState()
	id := InteractionID(SourceClaude, "s1", "p1")
	it := Interaction{ID: id, Provider: SourceClaude, SessionID: "s1", Seq: 1, State: TurnRunning, Start: t0}
	act := Activity{ID: "api:main#agent-1", Worktree: "api:main", Type: ActivityAgent, Source: SourceClaude,
		Start: t0, End: t0, Turns: []string{id}}
	s.Apply(Event{Interaction: &it, Activity: act})

	it.State, it.End = TurnDone, t0.Add(time.Minute)
	act.End = it.End
	s.Apply(Event{Interaction: &it, Activity: act})

	if n := len(s.Timeline("api:main")); n != 1 {
		t.Fatalf("timeline has %d activities, want the agent activity replaced in place (1)", n)
	}
	got, ok := s.Interaction(id)
	if !ok || got.State != TurnDone {
		t.Fatalf("Interaction = %+v, %v; want done", got, ok)
	}
	if a, _ := s.Activity(act.ID); !a.End.Equal(it.End) {
		t.Errorf("agent activity end = %v, want %v", a.End, it.End)
	}
	if acts := s.TurnActivities(id); len(acts) != 1 || acts[0].ID != act.ID {
		t.Errorf("TurnActivities = %+v", acts)
	}
}

func TestReattributeLinksTurnsAndCountsSessions(t *testing.T) {
	s := newTestState()
	a := Activity{ID: "save-1", Worktree: "api:main", Type: ActivitySave, Source: SourceUnknown, Files: []string{"bucket.go"}}
	s.Apply(Event{Activity: a})
	c1 := InteractionID(SourceClaude, "s1", "p1")
	c2 := InteractionID(SourceClaude, "s1", "p2")
	x1 := InteractionID(SourceCodex, "t9", "1")
	s.Apply(Event{Interaction: &Interaction{ID: c1, Provider: SourceClaude, SessionID: "s1",
		Reported: []ReportedFile{{Worktree: "api:main", Path: "bucket.go", Op: "update"}}}})
	s.Apply(Event{Interaction: &Interaction{ID: c2, Provider: SourceClaude, SessionID: "s1"}})

	s.Apply(Event{Reattribute: &Reattribution{Activity: "save-1", Source: SourceClaude, Attribution: AttributionDuringTurn, Turns: []string{c1, c2}}})
	got, _ := s.Activity("save-1")
	if n := s.Sessions(got); n != 1 {
		t.Errorf("Sessions = %d, want 1 (two turns of one session)", n)
	}
	if !s.Reported(got, "bucket.go") || s.Reported(got, "other.go") {
		t.Error("Reported marks wrong")
	}
	s.Apply(Event{Reattribute: &Reattribution{Activity: "save-1", Source: SourceUnknown, Attribution: AttributionDuringTurn, Turns: []string{c1, x1}}})
	got, _ = s.Activity("save-1")
	if len(got.Turns) != 3 {
		t.Errorf("Turns = %v, want merged without duplicates", got.Turns)
	}
	if n := s.Sessions(got); n != 2 {
		t.Errorf("Sessions = %d, want 2 (an unloaded turn counts as its own session)", n)
	}
}

func TestNonAgentActivityWithKnownIDIsAppended(t *testing.T) {
	s := newTestState()
	a := Activity{ID: "x", Worktree: "api:main", Type: ActivitySave}
	s.Apply(Event{Activity: a})
	s.Apply(Event{Activity: a})
	if n := len(s.Activities); n != 2 {
		t.Errorf("activities = %d, want 2 (only agent activities are upserted)", n)
	}
}
