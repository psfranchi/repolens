package store

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/model"
)

// claudeRecords parses an internal/agent fixture into spool records, one
// second apart from t0.
func claudeRecords(t *testing.T, name string, text bool) []agent.Record {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "agent", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []agent.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for i := 0; sc.Scan(); i++ {
		ev := agent.ParseClaude(sc.Bytes(), t0.Add(time.Duration(i)*time.Second), agent.Options{Text: text})
		out = append(out, agent.NewRecord("claude", ev))
	}
	return out
}

type agentDB struct {
	t   *testing.T
	s   *Store
	ctx context.Context
	wt  Enrollment
	rid int64
}

func newAgentDB(t *testing.T) *agentDB {
	s := openTest(t)
	ctx := context.Background()
	rid, err := s.UpsertRepo(ctx, "/work/repo/.git", "repo", "/work/repo", true)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := s.EnrollWorktree(ctx, rid, "/work/repo", "repo:main")
	if err != nil {
		t.Fatal(err)
	}
	return &agentDB{t: t, s: s, ctx: ctx, wt: wt, rid: rid}
}

func (a *agentDB) count(q string, args ...any) int64 {
	a.t.Helper()
	var n int64
	if err := a.s.r.QueryRowContext(a.ctx, q, args...).Scan(&n); err != nil {
		a.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (a *agentDB) str(q string, args ...any) string {
	a.t.Helper()
	var s string
	if err := a.s.r.QueryRowContext(a.ctx, q, args...).Scan(&s); err != nil {
		a.t.Fatalf("%s: %v", q, err)
	}
	return s
}

func (a *agentDB) ingest(recs []agent.Record) IngestResult {
	a.t.Helper()
	res, err := a.s.IngestEvents(a.ctx, recs)
	if err != nil {
		a.t.Fatal(err)
	}
	return res
}

func TestIngestClaudeSession(t *testing.T) {
	a := newAgentDB(t)
	recs := claudeRecords(t, "claude-session.jsonl", true)
	res := a.ingest(recs)
	if res != (IngestResult{Inserted: 12, Unknown: 4}) {
		t.Fatalf("result %+v, want 12 inserted, 4 unknown (PreToolUse)", res)
	}
	if n := a.count(`SELECT count(*) FROM sessions WHERE provider = 'claude' AND state = 'ended' AND worktree_id = ? AND cwd = '/work/repo'`, a.wt.ID); n != 1 {
		t.Errorf("sessions %d", n)
	}
	if got := a.str(`SELECT group_concat(seq || ':' || kind || ':' || state || ':' || open_tasks, ' ') FROM turns ORDER BY seq`); got != "1:user:completed: 2:continuation:completed:" {
		t.Errorf("turns %q", got)
	}
	if got := a.str(`SELECT prompt_text FROM turns WHERE seq = 1`); got == "" {
		t.Error("prompt text not stored with text on")
	}
	if n := a.count(`SELECT count(*) FROM turns WHERE seq = 2 AND prompt_text IS NULL`); n != 1 {
		t.Error("task-notification stored as prompt text")
	}
	if got := a.str(`SELECT group_concat(p.op || ' ' || p.path || ' ' || (p.worktree_id = ?), ';') FROM agent_event_paths p`, a.wt.ID); got != "add hello.txt 1" {
		t.Errorf("paths %q", got)
	}
	if got := a.str(`SELECT group_concat(kind || ' ' || source || ' ' || attribution || ' ' || (turn_id IS NOT NULL), ';') FROM observations`); got != "agent claude reported 1;agent claude reported 1" {
		t.Errorf("turn observations %q (want one per turn in the worktree)", got)
	}
	if n := a.count(`SELECT count(*) FROM observation_turns`); n != 2 {
		t.Errorf("observation_turns %d", n)
	}
	h, err := a.s.AdapterHealth(a.ctx)
	if err != nil || len(h) != 1 || h[0].Client != "claude" || h[0].Events != 16 || h[0].Unknown != 4 || !h[0].LastEvent.Equal(t0.Add(15*time.Second)) {
		t.Fatalf("health %+v %v", h, err)
	}

	// Re-ingesting the batch (a drain retried after a crash) changes nothing.
	before := a.count(`SELECT count(*) FROM agent_events`)
	if res := a.ingest(recs); res != (IngestResult{Duplicates: 12, Unknown: 4}) {
		t.Errorf("re-ingest %+v", res)
	}
	if a.count(`SELECT count(*) FROM agent_events`) != before || a.count(`SELECT count(*) FROM turns`) != 2 {
		t.Error("re-ingest added rows")
	}
}

// The turn stays open for its background subagent until SubagentStop.
func TestIngestBackgroundTasks(t *testing.T) {
	a := newAgentDB(t)
	recs := claudeRecords(t, "claude-session.jsonl", false)
	a.ingest(recs[:12]) // through the Stop that lists the running subagent
	if got := a.str(`SELECT open_tasks FROM turns WHERE seq = 1`); got != "ac2e227cc077858e0" {
		t.Fatalf("open tasks %q", got)
	}
	a.ingest(recs[12:13]) // SubagentStop
	if got := a.str(`SELECT open_tasks FROM turns WHERE seq = 1`); got != "" {
		t.Errorf("open tasks after SubagentStop %q", got)
	}
	if n := a.count(`SELECT count(*) FROM turns WHERE prompt_text IS NOT NULL OR response_text IS NOT NULL`); n != 0 {
		t.Error("text stored with text off")
	}
}

// A SubagentStop drained before its turn's Stop leaves no open task (S6).
func TestIngestSubagentStopBeforeStop(t *testing.T) {
	a := newAgentDB(t)
	ev := func(kind agent.Kind, s int, mods ...func(*agent.Event)) agent.Record {
		e := agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: "p1", Kind: kind, Cwd: "/work/repo", RecvAt: t0.Add(time.Duration(s) * time.Second)}
		for _, m := range mods {
			m(&e)
		}
		return agent.NewRecord("claude", e)
	}
	a.ingest([]agent.Record{ev(agent.KindPrompt, 0), ev(agent.KindSubagentStop, 7, func(e *agent.Event) { e.AgentID = "ag1" })})
	a.ingest([]agent.Record{ev(agent.KindStop, 8, func(e *agent.Event) { e.Background = []string{"ag1", "ag2"} })})
	if got := a.str(`SELECT open_tasks FROM turns`); got != "ag2" {
		t.Errorf("open tasks %q, want only the task still running", got)
	}
}

func TestIngestSessionEndClosesOpenTurn(t *testing.T) {
	a := newAgentDB(t)
	ev := func(kind agent.Kind, turn string, s int) agent.Record {
		return agent.NewRecord("claude", agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: turn, Kind: kind, Cwd: "/work/repo", RecvAt: t0.Add(time.Duration(s) * time.Second)})
	}
	a.ingest([]agent.Record{ev(agent.KindPrompt, "p1", 0), ev(agent.KindSessionEnd, "p1", 5)})
	if got := a.str(`SELECT state || ' ' || (ended_at = ?) FROM turns`, unixNano(t0.Add(5*time.Second))); got != "unknown 1" {
		t.Errorf("turn %q, want closed unknown at SessionEnd (SIGINT: no Stop)", got)
	}
}

func TestIngestPathsAcrossCheckouts(t *testing.T) {
	a := newAgentDB(t)
	other, err := a.s.EnrollWorktree(a.ctx, a.rid, "/work/repo-feat", "repo:feat")
	if err != nil {
		t.Fatal(err)
	}
	nested, _ := a.s.EnrollWorktree(a.ctx, a.rid, "/work/repo/.wt/x", "repo:x")
	e := agent.Event{Provider: agent.Codex, SessionID: "c", TurnKey: "1", Kind: agent.KindTool, Cwd: "/work/repo", RecvAt: t0,
		Paths: []agent.PathChange{
			{Path: "/work/repo/a.go", Op: agent.OpUpdate},
			{Path: "/work/repo-feat/b.go", Op: agent.OpAdd},
			{Path: "/work/repo/.wt/x/c.go", Op: agent.OpDelete},
			{Path: "/work/repo/new.go", Op: agent.OpRename, From: "/work/repo/old.go"},
			{Path: "/elsewhere/d.go", Op: agent.OpUpdate, Excluded: true},
		}}
	a.ingest([]agent.Record{agent.NewRecord("codex-exec", e)})
	got := a.str(`SELECT group_concat(path || '|' || coalesce(worktree_id, 0) || '|' || orig_path || '|' || excluded, ' ') FROM
		(SELECT * FROM agent_event_paths ORDER BY path)`)
	want := "/elsewhere/d.go|0||1 a.go|" + itoa(a.wt.ID) + "||0 b.go|" + itoa(other.ID) + "||0 c.go|" + itoa(nested.ID) + "||0 new.go|" + itoa(a.wt.ID) + "|old.go|0"
	if got != want {
		t.Errorf("paths\n got %s\nwant %s", got, want)
	}
	if n := a.count(`SELECT count(DISTINCT worktree_id) FROM observations WHERE kind = 'agent'`); n != 3 {
		t.Errorf("turn observations in %d worktrees, want 3", n)
	}
	if n := a.count(`SELECT count(*) FROM sessions WHERE provider = 'codex'`); n != 1 {
		t.Errorf("codex sessions %d", n)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestIngestConcurrentSessions(t *testing.T) {
	a := newAgentDB(t)
	var recs []agent.Record
	for i, s := range []string{"a", "b", "a", "b"} {
		recs = append(recs, agent.NewRecord("claude", agent.Event{Provider: agent.Claude, SessionID: s, TurnKey: "t-" + s,
			Kind: agent.KindTool, ToolUseID: "u" + itoa(int64(i)), Tool: "Edit", Cwd: "/work/repo", RecvAt: t0.Add(time.Duration(i) * time.Second),
			Paths: []agent.PathChange{{Path: "/work/repo/" + s + ".go", Op: agent.OpUpdate}}}))
	}
	a.ingest(recs)
	if got := a.str(`SELECT group_concat(s.provider_session_id || ':' || p.path, ' ') FROM (SELECT * FROM agent_event_paths ORDER BY event_id) p
		JOIN agent_events e ON e.id = p.event_id JOIN sessions s ON s.id = e.session_id`); got != "a:a.go b:b.go a:a.go b:b.go" {
		t.Errorf("paths by session %q", got)
	}
	if n := a.count(`SELECT count(*) FROM turns`); n != 2 {
		t.Errorf("turns %d", n)
	}
}

func TestIngestUnknownAndMalformed(t *testing.T) {
	a := newAgentDB(t)
	res := a.ingest([]agent.Record{
		agent.NewRecord("codex", agent.Event{Provider: agent.Codex, Kind: agent.KindUnknown, RecvAt: t0}),
		agent.NewRecord("", agent.Event{Provider: agent.Claude, Kind: agent.KindTool, RecvAt: t0}), // no session
	})
	if res != (IngestResult{Unknown: 2}) || a.count(`SELECT count(*) FROM agent_events`) != 0 || a.count(`SELECT count(*) FROM observations`) != 0 {
		t.Errorf("unknown events recorded: %+v", res)
	}
	h, _ := a.s.AdapterHealth(a.ctx)
	if len(h) != 2 || h[0].Client != "codex" || h[0].Unknown != 1 || h[1].Client != "unknown" {
		t.Errorf("health %+v", h)
	}
	if err := a.s.RecordIngestProblem(a.ctx, "spool", 7, ""); err != nil {
		t.Fatal(err)
	}
	a.s.RecordIngestProblem(a.ctx, "spool", 3, "drain: boom") // drops only grow
	h, _ = a.s.AdapterHealth(a.ctx)
	if h[1].Client != "spool" || h[1].Drops != 7 || h[1].Errors != 1 || h[1].LastError != "drain: boom" {
		t.Errorf("spool health %+v", h[1])
	}
}

func TestAttributeUpgradesOnly(t *testing.T) {
	a := newAgentDB(t)
	a.ingest(claudeRecords(t, "claude-session.jsonl", false))
	if _, err := a.s.w.ExecContext(a.ctx, `INSERT INTO observations(key, worktree_id, kind, source, observed_at, start, "end")
		VALUES ('repo:main#1', ?, 'save', 'git', 1, 1, 1)`, a.wt.ID); err != nil {
		t.Fatal(err)
	}
	first := TurnRef{Provider: "claude", SessionID: "0e2341cf-2326-42f6-96c8-8110492d946b", TurnKey: "342e2724-66ea-4356-a25a-2f17ae3906ea"}
	state := func() string {
		return a.str(`SELECT attribution || ' ' || source || ' ' || coalesce(turn_id, 0) || ' ' ||
			(SELECT count(*) FROM observation_turns ot WHERE ot.observation_id = o.id) FROM observations o WHERE key = 'repo:main#1'`)
	}
	turn1 := itoa(a.count(`SELECT id FROM turns WHERE seq = 1`))
	steps := []struct {
		up   AttributionUpdate
		want string
	}{
		{AttributionUpdate{Observation: "repo:main#1", Attribution: ObservedDuringTurn, Source: "claude", Turns: []TurnRef{first}}, "observed_during_turn claude " + turn1 + " 1"},
		{AttributionUpdate{Observation: "repo:main#1", Attribution: Observed, Source: "git"}, "observed_during_turn claude " + turn1 + " 1"},
		{AttributionUpdate{Observation: "repo:main#1", Attribution: Reported, Source: "bogus", Turns: []TurnRef{first, {Provider: "codex", SessionID: "x", TurnKey: "y"}}}, "reported unknown " + turn1 + " 1"},
		{AttributionUpdate{Observation: "repo:main#1", Attribution: ObservedDuringTurn, Source: "codex"}, "reported unknown " + turn1 + " 1"},
		{AttributionUpdate{Observation: "missing", Attribution: Reported}, "reported unknown " + turn1 + " 1"},
	}
	for i, st := range steps {
		if err := a.s.Attribute(a.ctx, []AttributionUpdate{st.up}); err != nil {
			t.Fatal(err)
		}
		if got := state(); got != st.want {
			t.Errorf("step %d: %q, want %q", i, got, st.want)
		}
	}
	if err := a.s.Attribute(a.ctx, []AttributionUpdate{{Observation: "repo:main#1", Attribution: "maybe"}}); err == nil {
		t.Error("unknown attribution accepted")
	}
}

func TestLoadStateAgentSource(t *testing.T) {
	a := newAgentDB(t)
	a.ingest(claudeRecords(t, "claude-session.jsonl", false))
	loaded, err := a.s.LoadState(a.ctx, LoadOptions{Window: 24 * time.Hour, MaxActivities: 100})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, u := range loaded.Updates {
		for _, e := range u.Events {
			if e.Activity.Type == model.ActivityAgent {
				n++
				if e.Activity.Source != model.SourceClaude {
					t.Errorf("agent activity source %q", e.Activity.Source)
				}
			}
		}
	}
	if n != 2 {
		t.Errorf("%d agent activities restored, want 2 (one per turn)", n)
	}
}

func TestAgentTextRootsAndToggle(t *testing.T) {
	a := newAgentDB(t)
	if err := a.s.SetAgentText(a.ctx, a.rid, true); err != nil {
		t.Fatal(err)
	}
	roots, _ := a.s.AgentRoots(a.ctx)
	if len(roots) != 1 || !roots[0].AgentText {
		t.Errorf("roots %+v", roots)
	}
	if err := a.s.SetAgentText(a.ctx, 999, true); err == nil {
		t.Error("unknown repo accepted")
	}
}

func TestAgentRetention(t *testing.T) {
	a := newAgentDB(t)
	a.ingest(claudeRecords(t, "claude-session.jsonl", true))
	// Everything is at t0..t0+15s; retention 1 day at t0+2d removes it all.
	res, err := a.s.Retention(a.ctx, t0.Add(48*time.Hour), 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != (AgentPurge{Sessions: 1, Turns: 2, Events: 12}) {
		t.Errorf("retention %+v", res.Agent)
	}
	for _, tbl := range []string{"agent_events", "agent_event_paths", "turns", "sessions", "observation_turns", "observations"} {
		if n := a.count(`SELECT count(*) FROM ` + tbl); n != 0 {
			t.Errorf("%s: %d rows left", tbl, n)
		}
	}
	// Younger than the cutoff: kept.
	a.ingest(claudeRecords(t, "claude-session.jsonl", true)[:3])
	if res, _ := a.s.Retention(a.ctx, t0.Add(time.Hour), 1); res.Agent != (AgentPurge{}) {
		t.Errorf("young history deleted: %+v", res.Agent)
	}
}

func uniquePrompt(t *testing.T) string {
	rnd := make([]byte, 12)
	rand.Read(rnd)
	return "PROMPT-MARKER-" + hex.EncodeToString(rnd)
}

func promptRecords(marker, session, cwd string) []agent.Record {
	ev := func(kind agent.Kind, s int) agent.Event {
		return agent.Event{Provider: agent.Claude, SessionID: session, TurnKey: "p-" + session, Kind: kind, Cwd: cwd,
			RecvAt: t0.Add(time.Duration(s) * time.Second), Prompt: marker, Response: marker + "-response"}
	}
	return []agent.Record{agent.NewRecord("claude", ev(agent.KindPrompt, 0)), agent.NewRecord("claude", ev(agent.KindStop, 1))}
}

// Purge removes stored agent text from the database and its WAL.
func TestPurgeRemovesAgentText(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope func(a *agentDB) PurgeScope
	}{
		{"all", func(*agentDB) PurgeScope { return PurgeScope{} }},
		{"repo", func(a *agentDB) PurgeScope { return PurgeScope{RepoID: a.rid} }},
		{"older-than", func(*agentDB) PurgeScope { return PurgeScope{Before: t0.Add(time.Hour)} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAgentDB(t)
			otherRepo, _ := a.s.UpsertRepo(a.ctx, "/work/other/.git", "other", "/work/other", true)
			a.s.EnrollWorktree(a.ctx, otherRepo, "/work/other", "other:main")
			marker := uniquePrompt(t)
			a.ingest(promptRecords(marker, "s1", "/work/repo"))
			a.ingest(promptRecords("KEEP-"+marker[7:], "s2", "/work/other"))
			if !fileHas(t, a.s.Path(), []byte(marker)) && !fileHas(t, a.s.Path()+"-wal", []byte(marker)) {
				t.Fatal("marker not stored")
			}
			sum, err := a.s.Purge(a.ctx, tc.scope(a), true)
			if err != nil {
				t.Fatal(err)
			}
			if sum.Turns < 1 || sum.AgentEvents < 2 {
				t.Errorf("summary %+v", sum)
			}
			if err := a.s.Compact(a.ctx); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{a.s.Path(), a.s.Path() + "-wal"} {
				if fileHas(t, f, []byte(marker)) {
					t.Errorf("prompt text left in %s", filepath.Base(f))
				}
			}
			kept := a.count(`SELECT count(*) FROM turns t JOIN sessions s ON s.id = t.session_id WHERE s.provider_session_id = 's2'`)
			if tc.name == "repo" && kept != 1 {
				t.Error("repo purge deleted another repository's turn")
			}
		})
	}
}

// A populated v1 database upgrades to v2 with its history intact.
func TestMigrateV1ToV2(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "repolens.db")
	if err := prepareFile(path); err != nil {
		t.Fatal(err)
	}
	db := rawDB(t, path)
	v1sql, err := embedded.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, path, fstest.MapFS{"0001_init.sql": {Data: v1sql}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO repos(id, common_dir, name, toplevel, registered, added_at) VALUES (1, '/work/repo/.git', 'repo', '/work/repo', 1, 1)`,
		`INSERT INTO worktrees(id, repo_id, path, gen, key, first_seen, last_seen) VALUES (1, 1, '/work/repo', 1, 'repo:main', 1, 1)`,
		`INSERT INTO sessions(id, provider, provider_session_id, worktree_id, started_at, state) VALUES (1, 'codex', 'old', 1, 1, 'ended')`,
		`INSERT INTO turns(id, session_id, seq, started_at, state) VALUES (1, 1, 1, 1, 'completed')`,
		`INSERT INTO observations(key, worktree_id, kind, source, observed_at, start, "end", session_id, turn_id) VALUES ('repo:main#1', 1, 'save', 'git', 1, 1, 1, 1, 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(path, Options{Clock: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := &agentDB{t: t, s: s, ctx: ctx}
	ms, _ := loadMigrations(migrations)
	if v, _ := userVersion(ctx, s.r); v != len(ms) || v < 2 {
		t.Fatalf("user_version %d", v)
	}
	if got := a.str(`SELECT kind || ' ' || open_tasks || ' ' || coalesce(prompt_text, 'null') FROM turns`); got != "user  null" {
		t.Errorf("v1 turn after upgrade %q", got)
	}
	if got := a.str(`SELECT cwd || '|' || agent_label || '|' || coalesce(last_event_at, 'null') FROM sessions`); got != "||null" {
		t.Errorf("v1 session after upgrade %q", got)
	}
	if n := a.count(`SELECT count(*) FROM repos WHERE agent_text = 0`); n != 1 {
		t.Error("repo agent_text default")
	}
	if n := a.count(`SELECT count(*) FROM observations WHERE attribution = 'observed' AND turn_id = 1`); n != 1 {
		t.Error("v1 observation lost")
	}
	if _, err := os.Stat(path + ".bak-v1"); !os.IsNotExist(err) {
		t.Errorf("backup left after a verified migration: %v", err)
	}
	// The upgraded database takes agent events into the old session.
	a.wt = Enrollment{ID: 1}
	res, err := s.IngestEvents(ctx, []agent.Record{agent.NewRecord("codex-exec", agent.Event{Provider: agent.Codex, SessionID: "old", TurnKey: "2",
		Kind: agent.KindTool, Cwd: "/work/repo", RecvAt: t0})})
	if err != nil || res.Inserted != 1 {
		t.Fatalf("ingest after upgrade: %+v %v", res, err)
	}
	if got := a.str(`SELECT group_concat(seq, ',') FROM turns`); got != "1,2" {
		t.Errorf("turn seqs %q", got)
	}
}

// CloseTurns ends turns the tracker closed without a Stop; a turn that
// stopped meanwhile keeps its state.
func TestCloseTurns(t *testing.T) {
	a := newAgentDB(t)
	ev := func(kind agent.Kind, turn string, s int) agent.Record {
		return agent.NewRecord("claude", agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: turn, Kind: kind, Cwd: "/work/repo", RecvAt: t0.Add(time.Duration(s) * time.Second)})
	}
	a.ingest([]agent.Record{ev(agent.KindPrompt, "p1", 0), ev(agent.KindPrompt, "p2", 10), ev(agent.KindStop, "p2", 12)})
	err := a.s.CloseTurns(a.ctx, []TurnEnd{
		{Ref: TurnRef{Provider: "claude", SessionID: "s", TurnKey: "p1"}, At: t0.Add(10 * time.Second)},
		{Ref: TurnRef{Provider: "claude", SessionID: "s", TurnKey: "p2"}, At: t0.Add(30 * time.Second)},
		{Ref: TurnRef{Provider: "claude", SessionID: "s", TurnKey: "nope"}, At: t0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.str(`SELECT group_concat(provider_turn_key || ' ' || state || ' ' || (ended_at / 1000000000 - ?), ',') FROM turns`, t0.Unix()); got != "p1 unknown 10,p2 completed 12" {
		t.Fatalf("turns %q", got)
	}
}

// D10: the real Codex 0.175 capture ends with two SessionEnds; the second
// names a session that sent nothing else. Neither a SessionEnd of an unknown
// session nor a repeated one adds a session or an event.
func TestIngestCodexSessionEndDedupe(t *testing.T) {
	a := newAgentDB(t)
	f, err := os.Open(filepath.Join("..", "agent", "testdata", "codex-hooks.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var recs []agent.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for i := 0; sc.Scan(); i++ {
		recs = append(recs, agent.NewRecord("codex", agent.ParseCodexHook(sc.Bytes(), t0.Add(time.Duration(i)*100*time.Millisecond), agent.Options{})))
	}
	again := recs[17]
	again.RecvNS += int64(200 * time.Millisecond)
	again.Event.RecvAt = again.Event.RecvAt.Add(200 * time.Millisecond)
	a.ingest(append(recs, again))
	if n := a.count(`SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("%d sessions, want the one that ran", n)
	}
	if n := a.count(`SELECT count(*) FROM agent_events WHERE kind = 'session_end'`); n != 1 {
		t.Errorf("%d session ends stored, want 1", n)
	}
	if n := a.count(`SELECT count(*) FROM agent_events WHERE kind = 'tool' AND exit_code = 0`); n != 2 {
		t.Errorf("%d tools with exit code 0, want the two apply_patch calls", n)
	}
}

// TestIngestSkipsRecordTheSchemaRefuses: one record the schema refuses
// (a forged op) is rolled back alone; the rest of the batch is recorded
// (security review F6).
func TestIngestSkipsRecordTheSchemaRefuses(t *testing.T) {
	a := newAgentDB(t)
	bad := agent.Event{Provider: agent.Claude, SessionID: "S", TurnKey: "t", Kind: agent.KindTool, ToolUseID: "x", Cwd: "/work/repo", RecvAt: t0,
		Paths: []agent.PathChange{{Path: "/work/repo/a", Op: "chmod"}}}
	good := agent.Event{Provider: agent.Claude, SessionID: "T", Kind: agent.KindSessionStart, Cwd: "/work/repo", RecvAt: t0.Add(time.Second)}
	res := a.ingest([]agent.Record{agent.NewRecord("claude", bad), agent.NewRecord("claude", good)})
	if res != (IngestResult{Inserted: 1, Rejected: 1}) {
		t.Fatalf("result %+v", res)
	}
	if n := a.count(`SELECT count(*) FROM sessions WHERE provider_session_id = 'S'`); n != 0 {
		t.Errorf("refused record left %d sessions behind", n)
	}
	if n := a.count(`SELECT count(*) FROM agent_events`); n != 1 {
		t.Errorf("%d events, want 1", n)
	}
	h, _ := a.s.AdapterHealth(a.ctx)
	if len(h) != 1 || h[0].Events != 2 || h[0].Unknown != 1 {
		t.Errorf("health %+v", h)
	}
}
