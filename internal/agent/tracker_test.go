package agent

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

func at(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }

// ev builds a record received at sec.
func ev(client string, p Provider, session, turn string, k Kind, sec float64, mods ...func(*Event)) Record {
	e := Event{Provider: p, SessionID: session, TurnKey: turn, Kind: k, Cwd: "/work/repo", RecvAt: at(sec)}
	for _, m := range mods {
		m(&e)
	}
	return NewRecord(client, e)
}

func wrote(paths ...string) func(*Event) {
	return func(e *Event) {
		e.Tool, e.Status = "Write", StatusCompleted
		for _, p := range paths {
			e.Paths = append(e.Paths, PathChange{Path: p, Op: OpUpdate})
		}
	}
}

func shell(cmd string) func(*Event) {
	return func(e *Event) { e.Tool, e.Summary, e.Status = "Bash", cmd, StatusCompleted }
}
func cwd(dir string) func(*Event) { return func(e *Event) { e.Cwd = dir } }
func background(ids ...string) func(*Event) {
	return func(e *Event) { e.Background = ids }
}
func agentID(id string) func(*Event) { return func(e *Event) { e.AgentID = id } }

func saveObs(id string, sec float64, files ...string) Observation {
	return Observation{ID: id, Checkout: "/work/repo", Files: files, Kind: ObsChange, Start: at(sec), End: at(sec)}
}

func claudeTurn(session, turn string) TurnRef { return TurnRef{Claude, session, turn} }

// scanned sets the previous scan of the checkout.
func scanned(o Observation, since float64) Observation { o.Since = at(since); return o }

// gone marks files git saw deleted.
func gone(o Observation, files ...string) Observation { o.Deleted = files; return o }

func deleted(paths ...string) func(*Event) {
	return func(e *Event) {
		e.Tool, e.Status = "apply_patch", StatusCompleted
		for _, p := range paths {
			e.Paths = append(e.Paths, PathChange{Path: p, Op: OpDelete})
		}
	}
}

func tool(name string) func(*Event) {
	return func(e *Event) { e.Tool, e.Status = name, StatusCompleted }
}

func took(ms int64) func(*Event) { return func(e *Event) { e.Duration = ms } }

func TestTrackerAttribution(t *testing.T) {
	A, B := "sess-a", "sess-b"
	turnA := claudeTurn(A, "p1")
	type obs struct {
		o    Observation
		want Verdict // zero Attribution: stays observed
	}
	tests := []struct {
		name string
		recs []Record
		obs  []obs
	}{
		{
			name: "reported write",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{{saveObs("o1", 5.4, "a.txt"), Verdict{ID: "o1", Attribution: AttrReported, Source: "claude",
				Turns: []TurnRef{turnA}, Reported: []string{"a.txt"}}}},
		},
		{
			name: "shell change is during the turn, never reported",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, shell("rm b.txt")),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{{saveObs("o1", 5.3, "b.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}}},
		},
		{
			name: "partly reported change is during the turn with per-file marks",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
			},
			obs: []obs{{saveObs("o1", 5.5, "a.txt", "b.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude",
				Turns: []TurnRef{turnA}, Reported: []string{"a.txt"}}}},
		},
		{
			name: "failed or unfinished write is never reported",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt"), func(e *Event) { e.Status = StatusFailed }),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/b.txt"), func(e *Event) { e.Status = StatusInterrupted }),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/c.txt"), func(e *Event) { e.Status = "" }),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{
				{saveObs("o1", 5.4, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{saveObs("o2", 5.4, "b.txt"), Verdict{ID: "o2", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{saveObs("o3", 5.4, "c.txt"), Verdict{ID: "o3", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
			},
		},
		{
			name: "a shell command after the write makes it ambiguous",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, A, "p1", KindTool, 5.3, shell("sed -i s/x/y/ a.txt"), took(100)),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{{scanned(saveObs("o1", 5.4, "a.txt"), 4.9), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}}},
		},
		{
			name: "a shell command after the scan or before the write does not",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 4.5, shell("go generate"), took(200)),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, A, "p1", KindTool, 5.2, tool("Read")),
				ev("claude", Claude, A, "p1", KindTool, 7, shell("go test ./..."), took(1000)),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{{scanned(saveObs("o1", 5.4, "a.txt"), 4.9), Verdict{ID: "o1", Attribution: AttrReported, Source: "claude",
				Turns: []TurnRef{turnA}, Reported: []string{"a.txt"}}}},
		},
		{
			name: "an unfinished command or a failed file call may still write",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 3, shell("sleep 1; echo x > a.txt"), func(e *Event) { e.Status = StatusInterrupted }),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt", "/work/repo/b.txt")),
				ev("claude", Claude, B, "q1", KindTool, 5.2, wrote("/work/repo/b.txt"), func(e *Event) { e.Status = StatusFailed }),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{
				{saveObs("o1", 5.4, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA, claudeTurn(B, "q1")}}},
				{saveObs("o2", 5.4, "b.txt"), Verdict{ID: "o2", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA, claudeTurn(B, "q1")}}},
			},
		},
		{
			name: "operations must match: an update is not a deletion",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, A, "p1", KindTool, 5, deleted("/work/repo/b.txt")),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{
				{gone(saveObs("o1", 5.4, "a.txt"), "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{saveObs("o2", 5.4, "b.txt"), Verdict{ID: "o2", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{gone(saveObs("o3", 5.4, "b.txt"), "b.txt"), Verdict{ID: "o3", Attribution: AttrReported, Source: "claude",
					Turns: []TurnRef{turnA}, Reported: []string{"b.txt"}}},
			},
		},
		{
			name: "evidence from before the previous scan does not count",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{{scanned(saveObs("o1", 6.5, "a.txt"), 5.5), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}}},
		},
		{
			name: "two sessions reporting one file: during both turns",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, B, "q1", KindPrompt, 0, cwd("/work/elsewhere")),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, B, "q1", KindTool, 5.1, wrote("/work/repo/a.txt")),
				ev("claude", Claude, A, "p1", KindStop, 8),
				ev("claude", Claude, B, "q1", KindStop, 8),
			},
			obs: []obs{{saveObs("o1", 5.4, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude",
				Turns: []TurnRef{turnA, claudeTurn(B, "q1")}}}},
		},
		{
			name: "manual edit after the stop grace stays observed",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindStop, 8),
			},
			obs: []obs{
				{saveObs("o1", 9.5, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{saveObs("o2", 10.5, "a.txt"), Verdict{}},
				{saveObs("o3", -1, "a.txt"), Verdict{}},
			},
		},
		{
			name: "background subagent holds the window until SubagentStop",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindStop, 8, background("ag1")),
				ev("claude", Claude, A, "p2", KindPrompt, 9, func(e *Event) { e.Continuation = true }),
				ev("claude", Claude, A, "p2", KindStop, 10),
				ev("claude", Claude, A, "p1", KindSubagentStop, 30, agentID("ag1")),
			},
			obs: []obs{
				{saveObs("o1", 20, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{saveObs("o2", 40, "a.txt"), Verdict{}},
			},
		},
		{
			name: "session end and a new prompt close an open turn",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p2", KindPrompt, 10),
				ev("claude", Claude, A, "p2", KindSessionEnd, 20),
			},
			obs: []obs{
				{saveObs("o1", 5, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{saveObs("o2", 15, "a.txt"), Verdict{ID: "o2", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{claudeTurn(A, "p2")}}},
				{saveObs("o3", 25, "a.txt"), Verdict{}},
			},
		},
		{
			name: "commit during a turn that ran git commit",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, A, "p1", KindTool, 5, shell("git add -A && git commit -m wip")),
				ev("claude", Claude, A, "p1", KindStop, 8),
				ev("claude", Claude, A, "p2", KindPrompt, 20),
				ev("claude", Claude, A, "p2", KindTool, 22, shell("go test ./...")),
				ev("claude", Claude, A, "p2", KindStop, 30),
			},
			obs: []obs{
				{Observation{ID: "c1", Checkout: "/work/repo", Kind: ObsCommit, Start: at(5.5), End: at(5.5)},
					Verdict{ID: "c1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}},
				{Observation{ID: "c2", Checkout: "/work/repo", Kind: ObsCommit, Start: at(25), End: at(25)}, Verdict{}},
			},
		},
		{
			name: "two sessions in one checkout",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("claude", Claude, B, "q1", KindPrompt, 1),
				ev("claude", Claude, A, "p1", KindTool, 5, wrote("/work/repo/a.txt")),
				ev("claude", Claude, B, "q1", KindTool, 5, wrote("/work/repo/b.txt")),
			},
			obs: []obs{
				{saveObs("o1", 5.2, "a.txt"), Verdict{ID: "o1", Attribution: AttrReported, Source: "claude", Turns: []TurnRef{turnA}, Reported: []string{"a.txt"}}},
				{saveObs("o2", 5.2, "b.txt"), Verdict{ID: "o2", Attribution: AttrReported, Source: "claude", Turns: []TurnRef{claudeTurn(B, "q1")}, Reported: []string{"b.txt"}}},
				{saveObs("o3", 5.2, "a.txt", "b.txt"), Verdict{ID: "o3", Attribution: AttrDuringTurn, Source: "claude",
					Turns: []TurnRef{turnA, claudeTurn(B, "q1")}, Reported: []string{"a.txt", "b.txt"}}},
			},
		},
		{
			name: "providers disagree: source unknown",
			recs: []Record{
				ev("claude", Claude, A, "p1", KindPrompt, 0),
				ev("codex", Codex, "thr", "t1", KindPrompt, 1),
			},
			obs: []obs{{saveObs("o1", 5, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "unknown",
				Turns: []TurnRef{turnA, {Codex, "thr", "t1"}}}}},
		},
		{
			name: "a session in another checkout is not involved",
			recs: []Record{ev("claude", Claude, A, "p1", KindPrompt, 0, cwd("/work/other"))},
			obs:  []obs{{saveObs("o1", 5, "a.txt"), Verdict{}}},
		},
		{
			name: "session cwd above the checkout is involved",
			recs: []Record{ev("claude", Claude, A, "p1", KindPrompt, 0, cwd("/work"))},
			obs:  []obs{{saveObs("o1", 5, "a.txt"), Verdict{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turnA}}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := NewTracker()
			tr.Add(tt.recs)
			for _, o := range tt.obs {
				got, ok := tr.Observe(o.o, at(40))
				if o.want.Attribution == "" {
					if ok {
						t.Errorf("%s: got %+v, want observed", o.o.ID, got)
					}
					continue
				}
				if !ok || !reflect.DeepEqual(got, o.want) {
					t.Errorf("%s:\n got %+v (%v)\nwant %+v", o.o.ID, got, ok, o.want)
				}
			}
		})
	}
}

func TestTrackerLateEventsUpgradeRecentObservations(t *testing.T) {
	tr := NewTracker()
	if _, ok := tr.Observe(saveObs("o1", 5, "a.txt"), at(5.1)); ok {
		t.Fatal("no agent events yet: observed")
	}
	if _, ok := tr.Observe(saveObs("old", 5, "c.txt"), at(5.1)); ok {
		t.Fatal("no agent events yet: observed")
	}
	tr.Add([]Record{
		ev("claude", Claude, "s", "p1", KindPrompt, 0),
		ev("claude", Claude, "s", "p1", KindTool, 4.8, wrote("/work/repo/a.txt")),
	})
	got := tr.Recheck(at(5.2))
	want := []Verdict{
		{ID: "o1", Attribution: AttrReported, Source: "claude", Turns: []TurnRef{claudeTurn("s", "p1")}, Reported: []string{"a.txt"}},
		{ID: "old", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{claudeTurn("s", "p1")}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recheck:\n got %+v\nwant %+v", got, want)
	}
	tr.Ack(got)
	if again := tr.Recheck(at(5.3)); len(again) != 0 {
		t.Fatalf("nothing new: %+v", again)
	}
	// Past Recent, an observation is no longer re-evaluated.
	if v, ok := tr.Observe(saveObs("o2", 6, "b.txt"), at(6)); ok {
		tr.Ack([]Verdict{v})
	}
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindTool, 6+Recent.Seconds()+0.5, wrote("/work/repo/b.txt"))})
	if got := tr.Recheck(at(6).Add(Recent + time.Second)); len(got) != 0 {
		t.Fatalf("too old to re-evaluate: %+v", got)
	}
}

func TestTrackerIdleClose(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindPrompt, 0)})
	late := t0.Add(IdleClose + time.Minute)
	tr.Recheck(late)
	if v, ok := tr.Observe(Observation{ID: "o", Checkout: "/work/repo", Files: []string{"a"}, Start: late, End: late}, late); ok {
		t.Fatalf("idle turn closed: got %+v", v)
	}
}

func TestTrackerCodexExecOwnsLifecycle(t *testing.T) {
	// A hook session_id equals the exec thread_id (see
	// TestCodexHooksAndExecShareThread): one window, from the exec stream.
	tr := NewTracker()
	tr.Add([]Record{
		ev("codex", Codex, "thr", "turn-abc", KindPrompt, 0),
		ev("codex-exec", Codex, "thr", "1", KindPrompt, 0.1),
		ev("codex-exec", Codex, "thr", "1", KindTool, 2.9, func(e *Event) {
			e.Tool, e.Status, e.Paths = "apply_patch", StatusCompleted, []PathChange{{Path: "/work/repo/a.txt", Op: OpAdd}}
		}),
		ev("codex", Codex, "thr", "turn-abc", KindTool, 3, func(e *Event) {
			e.Tool, e.Status, e.Paths = "apply_patch", StatusCompleted, []PathChange{{Path: "/work/repo/a.txt", Op: OpAdd}}
		}),
		ev("codex", Codex, "thr", "turn-abc", KindTool, 2.5, func(e *Event) { e.Tool, e.Status = "mcp__docs__search", StatusCompleted }),
		ev("codex", Codex, "thr", "turn-abc", KindStop, 4),
		ev("codex-exec", Codex, "thr", "1", KindStop, 20),
	})
	// The stream reports the patch itself: the hook's copy is dropped; a
	// tool the stream does not report moves to the exec turn.
	var kept []string
	for _, r := range tr.Normalize([]Record{
		ev("codex", Codex, "thr", "turn-abc", KindTool, 21, func(e *Event) { e.Tool = "apply_patch" }),
		ev("codex", Codex, "thr", "turn-abc", KindTool, 21, func(e *Event) { e.Tool = "Bash" }),
		ev("codex", Codex, "thr", "turn-abc", KindTool, 21, func(e *Event) { e.Tool = "mcp__docs__search" }),
	}) {
		kept = append(kept, r.Event.Tool+"@"+r.Event.TurnKey)
	}
	if !reflect.DeepEqual(kept, []string{"mcp__docs__search@1"}) {
		t.Fatalf("hook tools kept %v", kept)
	}
	exec1 := TurnRef{Codex, "thr", "1"}
	got, ok := tr.Observe(saveObs("o1", 3.2, "a.txt"), at(30))
	want := Verdict{ID: "o1", Attribution: AttrReported, Source: "codex", Turns: []TurnRef{exec1}, Reported: []string{"a.txt"}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// The hook's Stop at 4 s did not end the exec turn.
	got, ok = tr.Observe(saveObs("o2", 15, "z.txt"), at(30))
	if !ok || got.Attribution != AttrDuringTurn || !reflect.DeepEqual(got.Turns, []TurnRef{exec1}) {
		t.Fatalf("o2: got %+v", got)
	}
}

func TestGitCommitCommand(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git commit -m x":             true,
		"git add . && git commit":     true,
		"git -C /r commit --amend":    true,
		"cd x; git commit -am wip":    true,
		"git status":                  false,
		"echo commit":                 false,
		"legit commit":                false,
		"go test ./... && git push":   false,
		"git log --oneline | head -1": false,
	} {
		if got := gitCommit.MatchString(cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
}

// A background task that finishes before its turn's Stop arrives (two
// drains) must not hold the window open (S6).
func TestTrackerSubagentStopBeforeStop(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{
		ev("claude", Claude, "s", "p1", KindPrompt, 0),
		ev("claude", Claude, "s", "p1", KindSubagentStop, 7, agentID("ag1")),
	})
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindStop, 8, background("ag1"))})
	if v, ok := tr.Observe(saveObs("o1", 20, "a.txt"), at(20)); ok {
		t.Fatalf("finished task held the window open: %+v", v)
	}
}

// Normalize gives persistence and tracking the same view of a Codex
// thread seen by hooks and an exec stream: hook tool calls belong to the
// exec turn, hook lifecycle events are dropped (S5).
func TestTrackerNormalizeCodexHooksIntoExec(t *testing.T) {
	tr := NewTracker()
	recs := []Record{
		ev("codex", Codex, "thr", "turn-abc", KindPrompt, 0),
		ev("codex-exec", Codex, "thr", "thr#x#1", KindPrompt, 0.1),
		ev("codex", Codex, "thr", "turn-abc", KindTool, 3, wrote("/work/repo/a.txt")),
		ev("codex", Codex, "thr", "turn-abc", KindStop, 4),
		ev("claude", Claude, "thr", "p1", KindPrompt, 5),
	}
	got := tr.Normalize(recs)
	var keys []string
	for _, r := range got {
		keys = append(keys, r.Client+":"+string(r.Event.Kind)+":"+r.Event.TurnKey)
	}
	want := []string{"codex-exec:prompt:thr#x#1", "codex:tool:thr#x#1", "claude:prompt:p1"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("normalized %v, want %v", keys, want)
	}
	// A later batch: the tracker remembers the exec session.
	tr.Add(got)
	later := tr.Normalize([]Record{ev("codex", Codex, "thr", "turn-def", KindTool, 6, wrote("/work/repo/b.txt"))})
	if len(later) != 1 || later[0].Event.TurnKey != "thr#x#1" {
		t.Fatalf("later hook tool %+v", later)
	}
}

// A verdict counts as delivered only once acknowledged: until then every
// Recheck offers it again, even past Recent (S7).
func TestTrackerRetriesUnacknowledgedVerdicts(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{
		ev("claude", Claude, "s", "p1", KindPrompt, 0),
		ev("claude", Claude, "s", "p1", KindTool, 5, wrote("/work/repo/a.txt")),
	})
	v, ok := tr.Observe(saveObs("o1", 5.2, "a.txt"), at(5.2))
	if !ok || v.Attribution != AttrReported {
		t.Fatalf("observe %+v %v", v, ok)
	}
	// The write failed: nothing acknowledged.
	late := at(5.2).Add(Recent + time.Second)
	if got := tr.Recheck(late); len(got) != 1 || got[0].ID != "o1" {
		t.Fatalf("unacknowledged verdict not offered again: %+v", got)
	}
	tr.Ack([]Verdict{v})
	if got := tr.Recheck(late.Add(time.Second)); len(got) != 0 {
		t.Fatalf("acknowledged verdict offered again: %+v", got)
	}
}

// Records received in time but drained late still upgrade an observation
// older than Recent (S7).
func TestTrackerLateDrainMatchesByReceiveTime(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindPrompt, 0)})
	tr.Observe(saveObs("o1", 5.2, "a.txt"), at(5.2))
	tr.Ack([]Verdict{{ID: "o1", Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{claudeTurn("s", "p1")}}})
	// Received at 5.3, drained 20 s later.
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindTool, 5.3, wrote("/work/repo/a.txt"))})
	got := tr.Recheck(at(25))
	if len(got) != 1 || got[0].Attribution != AttrReported {
		t.Fatalf("late drain: %+v, want o1 reported", got)
	}
	tr.Ack(got)
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindTool, 40, wrote("/work/repo/a.txt"))})
	if got := tr.Recheck(at(41)); len(got) != 0 {
		t.Fatalf("records received too late re-evaluated: %+v", got)
	}
}

// Turns closed without their Stop (next prompt, session end, idle) are
// reported once, so the store and the UI stop showing them running.
func TestTrackerReportsTurnsClosedWithoutStop(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{
		ev("claude", Claude, "s", "p1", KindPrompt, 0),
		ev("claude", Claude, "s", "p2", KindPrompt, 10),
		ev("claude", Claude, "s", "p2", KindSessionEnd, 20),
		ev("claude", Claude, "t", "q1", KindPrompt, 0),
		ev("claude", Claude, "t", "q1", KindStop, 5),
		ev("claude", Claude, "u", "r1", KindPrompt, 30),
	})
	want := []TurnClose{{claudeTurn("s", "p1"), at(10)}, {claudeTurn("s", "p2"), at(20)}}
	if got := tr.Closed(); !reflect.DeepEqual(got, want) {
		t.Fatalf("closed %+v, want %+v", got, want)
	}
	if got := tr.Closed(); len(got) != 0 {
		t.Fatalf("reported twice: %+v", got)
	}
	tr.Recheck(at(30).Add(IdleClose))
	if got := tr.Closed(); !reflect.DeepEqual(got, []TurnClose{{claudeTurn("u", "r1"), at(30).Add(Slack)}}) {
		t.Fatalf("idle close %+v", got)
	}
}

func launched(id string) func(*Event) {
	return func(e *Event) { e.Tool, e.Status, e.Launched = "Agent", StatusCompleted, id }
}

// turnKeys lists normalized records as "kind:turn".
func turnKeys(recs []Record) []string {
	var out []string
	for _, r := range recs {
		out = append(out, string(r.Event.Kind)+":"+r.Event.TurnKey)
	}
	return out
}

// D11/D12: a background subagent's events carry the session's current
// prompt_id; Normalize files them under the turn that launched it, and
// that turn's window holds until the subagent stops, whatever came since.
func TestTrackerBackgroundSubagentOwnsLaunchingTurn(t *testing.T) {
	tr := NewTracker()
	recs := []Record{
		ev("claude", Claude, "s", "p1", KindPrompt, 0),
		ev("claude", Claude, "s", "p1", KindTool, 1, launched("ag1")),
		ev("claude", Claude, "s", "p1", KindStop, 2, background("ag1")),
		ev("claude", Claude, "s", "p2", KindPrompt, 5),
		ev("claude", Claude, "s", "p2", KindTool, 6, agentID("ag1"), wrote("/work/repo/a.txt")),
		ev("claude", Claude, "s", "p2", KindStop, 7, background("ag1")),           // session-wide list
		ev("claude", Claude, "s", "p3", KindTool, 8, agentID("ag9"), shell("ls")), // never launched: the current turn
	}
	got := tr.Normalize(recs)
	want := []string{"prompt:p1", "tool:p1", "stop:p1", "prompt:p2", "tool:p1", "stop:p2", "tool:p2"}
	if !reflect.DeepEqual(turnKeys(got), want) {
		t.Fatalf("normalized %v, want %v", turnKeys(got), want)
	}
	if bg := got[5].Event.Background; len(bg) != 0 {
		t.Errorf("turn p2 holds p1's subagent: %v", bg)
	}
	tr.Add(got)
	if v, _ := tr.Observe(saveObs("o1", 30, "b.txt"), at(30)); !reflect.DeepEqual(v.Turns, []TurnRef{claudeTurn("s", "p1")}) {
		t.Errorf("open window while ag1 runs: %+v, want only p1", v)
	}
	// The stop arrives under yet another prompt_id and closes p1.
	tr.Add([]Record{ev("claude", Claude, "s", "p4", KindSubagentStop, 40, agentID("ag1"))})
	if v, ok := tr.Observe(saveObs("o2", 60, "c.txt"), at(60)); ok {
		t.Errorf("p1 still open after its subagent stopped: %+v", v)
	}
}

// A restored tracker keeps the owners and the current turn.
func TestTrackerRestore(t *testing.T) {
	tr := NewTracker()
	tr.Restore([]SessionState{{Provider: Claude, SessionID: "s", Current: "p2",
		Runs: []AgentRun{{ID: "ag1", TurnKey: "p1"}, {ID: "ag2", TurnKey: "p1", Stopped: true}}}})
	got := tr.Normalize([]Record{
		ev("claude", Claude, "s", "p3", KindTool, 1, agentID("ag1"), shell("ls")),
		ev("claude", Claude, "s", "p3", KindSubagentStop, 2, agentID("ag7")),
		ev("claude", Claude, "s", "p3", KindSubagentStart, 3, agentID("ag2")), // resumed: a new run
		ev("claude", Claude, "s", "p4", KindTool, 4, agentID("ag2"), shell("ls")),
	})
	want := []string{"tool:p1", "subagent_stop:p2", "subagent_start:p3", "tool:p3"}
	if !reflect.DeepEqual(turnKeys(got), want) {
		t.Fatalf("normalized %v, want %v", turnKeys(got), want)
	}
}

func inDirs(dirs ...string) func(*Event) { return func(e *Event) { e.Dirs = dirs } }
func addsWorktree(path string) func(*Event) {
	return func(e *Event) { e.NewWorktrees = []WorktreeAdd{{Path: path, From: "/work/repo"}} }
}
func wtObs(id string, sec float64, checkout string, files ...string) Observation {
	o := saveObs(id, sec, files...)
	o.Checkout = checkout
	return o
}

// A session started in one checkout that cd's into another (or creates it
// with `git worktree add`) and changes files there with shell commands:
// changes in that checkout are during its turns, never reported. A checkout
// no command of the session targeted stays observed.
func TestTrackerShellDirsTieSessionToCheckout(t *testing.T) {
	turn := claudeTurn("s", "p1")
	during := func(id string) Verdict {
		return Verdict{ID: id, Attribution: AttrDuringTurn, Source: "claude", Turns: []TurnRef{turn}}
	}
	for _, tc := range []struct {
		name string
		mod  func(*Event)
	}{
		{"cd", inDirs("/work/repo.wt")},
		{"cd below", inDirs("/work/repo.wt/sub")},
		{"worktree add", addsWorktree("/work/repo.wt")},
	} {
		tr := NewTracker()
		tr.Add([]Record{
			ev("claude", Claude, "s", "p1", KindPrompt, 0),
			ev("claude", Claude, "s", "p1", KindTool, 5, shell("make"), tc.mod),
		})
		if v, ok := tr.Observe(wtObs("o1", 5.3, "/work/repo.wt", "a.txt"), at(5.3)); !ok || !reflect.DeepEqual(v, during("o1")) {
			t.Errorf("%s: %+v, want during the turn", tc.name, v)
		}
		if v, ok := tr.Observe(wtObs("o2", 5.3, "/work/other", "a.txt"), at(5.3)); ok {
			t.Errorf("%s: untargeted checkout: %+v", tc.name, v)
		}
		// Later turns of the session keep working there (the shell's cwd
		// persists); earlier ones never did.
		tr.Add([]Record{
			ev("claude", Claude, "s", "p1", KindStop, 6),
			ev("claude", Claude, "s", "p2", KindPrompt, 20),
			ev("claude", Claude, "s", "p2", KindTool, 22, shell("sed -i s/a/b/ a.txt")),
		})
		if v, ok := tr.Observe(wtObs("o3", 22.2, "/work/repo.wt", "a.txt"), at(22.2)); !ok || !reflect.DeepEqual(v.Turns, []TurnRef{claudeTurn("s", "p2")}) {
			t.Errorf("%s: next turn: %+v", tc.name, v)
		}
	}
}

// A command that runs long reports its directories only when it ends:
// the checkout's observations since its turn started are re-checked then,
// whatever their age (upgraded to during the turn, never reported); those
// before the turn stay observed.
func TestTrackerShellDirsRecheckFromTurnStart(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{
		ev("claude", Claude, "s", "p0", KindPrompt, 0),
		ev("claude", Claude, "s", "p0", KindStop, 2),
		ev("claude", Claude, "s", "p1", KindPrompt, 10),
	})
	for _, o := range []Observation{wtObs("before", 1, "/work/repo.wt", "x.txt"), wtObs("o1", 20, "/work/repo.wt", "a.txt"),
		wtObs("o2", 40, "/work/repo.wt", "r.txt"), wtObs("other", 40, "/work/other", "a.txt")} {
		if v, ok := tr.Observe(o, o.End); ok {
			tr.Ack([]Verdict{v})
		}
	}
	tr.Recheck(at(45))
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindTool, 90, shell("./migrate.sh"), inDirs("/work/repo.wt"), took(80_000))})
	got := tr.Recheck(at(90))
	ids := map[string]Attribution{}
	for _, v := range got {
		ids[v.ID] = v.Attribution
	}
	if !reflect.DeepEqual(ids, map[string]Attribution{"o1": AttrDuringTurn, "o2": AttrDuringTurn}) {
		t.Fatalf("recheck: %+v", got)
	}
}

// A short command late in a long turn ties the session to a checkout only
// from when it ran (less Slack): a hand edit there earlier in the turn
// stays observed, one after it is during the turn (review v0.1.2 #4).
func TestTrackerShellDirFromCommandStart(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindPrompt, 0)})
	for _, o := range []Observation{wtObs("hand", 100, "/work/repo.wt", "a.txt")} {
		if v, ok := tr.Observe(o, o.End); ok {
			tr.Ack([]Verdict{v})
		}
	}
	tr.Recheck(at(200))
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindTool, 3000, shell("ls"), inDirs("/work/repo.wt"), took(500))})
	if got := tr.Recheck(at(3001)); len(got) != 0 {
		t.Errorf("an edit 48 min before the cd: %+v", got)
	}
	if v, ok := tr.Observe(wtObs("after", 3000.2, "/work/repo.wt", "b.txt"), at(3000.2)); !ok || v.Attribution != AttrDuringTurn {
		t.Errorf("an edit after the cd: %+v, %v", v, ok)
	}
	if v, ok := tr.Observe(wtObs("just before", 2998.6, "/work/repo.wt", "c.txt"), at(3000.3)); !ok || v.Attribution != AttrDuringTurn {
		t.Errorf("an edit within Slack of the cd: %+v, %v", v, ok)
	}
	if v, ok := tr.Observe(wtObs("hand2", 1000, "/work/repo.wt", "d.txt"), at(3000.4)); ok {
		t.Errorf("a late-seen edit before the cd: %+v", v)
	}
}

// Shell directories are kept once per session and path (the earliest
// command), at most maxSessionDirs a session, the oldest dropped
// (security review v0.1.2 H2).
func TestTrackerShellDirsBounded(t *testing.T) {
	tr := NewTracker()
	tr.Add([]Record{ev("claude", Claude, "s", "p1", KindPrompt, 0)})
	for i := range maxSessionDirs + 10 {
		d := fmt.Sprintf("/work/d%d", i)
		tr.Add([]Record{
			ev("claude", Claude, "s", "p1", KindTool, float64(i+1), shell("cd"), inDirs(d)),
			ev("claude", Claude, "s", "p1", KindTool, float64(i+1), shell("cd"), inDirs(d)),
		})
	}
	dirs := tr.dirs[sessionKey{Claude, "s"}]
	if len(dirs) != maxSessionDirs {
		t.Fatalf("%d dirs kept", len(dirs))
	}
	if _, ok := dirs["/work/d0"]; ok {
		t.Error("the oldest directory was kept")
	}
	if got := dirs["/work/d300"]; !got.IsZero() {
		t.Errorf("never-seen dir: %v", got)
	}
	if got := dirs[fmt.Sprintf("/work/d%d", maxSessionDirs+9)]; !got.Equal(at(float64(maxSessionDirs + 10))) {
		t.Errorf("newest dir start %v", got)
	}
}

// Observations kept for re-evaluation are bounded and indexed by id
// (review v0.1.2 #11).
func TestTrackerRecentBounded(t *testing.T) {
	tr := NewTracker()
	for i := range maxRecent + 5 {
		tr.Observe(saveObs(fmt.Sprint("o", i), 1, "a.txt"), at(1))
	}
	if len(tr.recent) != maxRecent || len(tr.byID) != maxRecent {
		t.Fatalf("recent %d, index %d", len(tr.recent), len(tr.byID))
	}
	if _, ok := tr.byID["o0"]; ok {
		t.Error("the oldest observation is still indexed")
	}
	tr.Ack([]Verdict{{ID: "o9", Attribution: AttrDuringTurn}})
	if tr.byID["o9"][0].acked.Attribution != AttrDuringTurn {
		t.Error("ack by id missed")
	}
	tr.Recheck(at(1).Add(2 * keep))
	if len(tr.recent) != 0 || len(tr.byID) != 0 {
		t.Errorf("after expiry: recent %d, index %d", len(tr.recent), len(tr.byID))
	}
}
