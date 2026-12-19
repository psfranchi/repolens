package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/model"
)

func modelRec(kind agent.Kind, turn string, s int, f func(*agent.Event)) agent.Record {
	e := agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: turn, Kind: kind, Cwd: "/work/repo",
		RecvAt: t0.Add(time.Duration(s) * time.Second)}
	if f != nil {
		f(&e)
	}
	return agent.NewRecord("claude", e)
}

// A tool call's local model call and each turn's model are stored and
// read back; a session's model fills turns that named none; a subagent's
// model never becomes the turn's.
func TestModelsRoundTrip(t *testing.T) {
	a := newAgentDB(t)
	a.ingest([]agent.Record{
		modelRec(agent.KindSessionStart, "", 0, func(e *agent.Event) { e.Model = "claude-sonnet-4-5" }),
		modelRec(agent.KindPrompt, "t1", 1, nil),
		modelRec(agent.KindTool, "t1", 2, func(e *agent.Event) {
			e.Tool, e.ToolUseID, e.Status, e.Summary = "Bash", "u1", agent.StatusCompleted, "ollama run qwen3:8b hi"
			e.LocalLLM = model.LocalLLM{Provider: "ollama", Model: "qwen3:8b"}
		}),
		modelRec(agent.KindTool, "t1", 3, func(e *agent.Event) {
			e.Tool, e.ToolUseID, e.Status = "mcp__ollama__chat", "u2", agent.StatusCompleted
			e.LocalLLM = model.LocalLLM{Provider: "ollama"}
		}),
		modelRec(agent.KindTool, "t1", 4, func(e *agent.Event) {
			e.Tool, e.ToolUseID, e.Status, e.AgentID, e.AgentType = "Read", "u3", agent.StatusCompleted, "a1", "reviewer"
			e.Model = "claude-haiku-4-5"
		}),
		modelRec(agent.KindStop, "t1", 5, nil),
		// Turn 2 after /model: its Stop names the new model.
		modelRec(agent.KindPrompt, "t2", 6, nil),
		modelRec(agent.KindStop, "t2", 7, func(e *agent.Event) { e.Model = "qwen3:32b" }),
	})
	t1 := a.turn("t1")
	if t1.Model != "claude-sonnet-4-5" {
		t.Errorf("turn 1 model %q, want the session's", t1.Model)
	}
	var locals []model.LocalLLM
	for _, tc := range t1.Tools {
		locals = append(locals, tc.LocalLLM)
	}
	want := []model.LocalLLM{{Provider: "ollama", Model: "qwen3:8b"}, {Provider: "ollama"}, {}}
	if len(locals) != len(want) {
		t.Fatalf("tools %+v", t1.Tools)
	}
	for i := range want {
		if locals[i] != want[i] {
			t.Errorf("tool %d local %+v, want %+v", i, locals[i], want[i])
		}
	}
	if t2 := a.turn("t2"); t2.Model != "qwen3:32b" {
		t.Errorf("turn 2 model %q", t2.Model)
	}
	if got := a.str(`SELECT model FROM sessions`); got != "qwen3:32b" {
		t.Errorf("session model %q, want the latest", got)
	}
	if n := a.count(`SELECT count(*) FROM agent_events WHERE local_provider IS NULL AND local_model IS NULL`); n != 6 {
		t.Errorf("%d events without a local call stored NULL, want 6", n)
	}
	// A value no parser makes, written behind the store's back, loads as none.
	if _, err := a.s.w.ExecContext(a.ctx, `UPDATE agent_events SET local_provider = 'lmstudio' WHERE tool_use_id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.s.w.ExecContext(a.ctx, `UPDATE turns SET model = 'bad model' WHERE provider_turn_key = 't2'`); err != nil {
		t.Fatal(err)
	}
	if tc := a.turn("t1").Tools[0]; tc.LocalLLM != (model.LocalLLM{}) {
		t.Errorf("forged provider loaded: %+v", tc.LocalLLM)
	}
	if m := a.turn("t2").Model; m != "" {
		t.Errorf("forged model loaded: %q", m)
	}
}

// A populated v4 database upgrades to v5: a backup is taken (and removed
// once verified), old rows read as no model and no local call.
func TestMigrateV4ToV5(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "repolens.db")
	if err := prepareFile(path); err != nil {
		t.Fatal(err)
	}
	db := rawDB(t, path)
	v4 := fstest.MapFS{}
	for _, n := range []string{"0001_init.sql", "0002_agents.sql", "0003_new_checkouts.sql", "0004_git_ops.sql"} {
		b, err := embedded.ReadFile("migrations/" + n)
		if err != nil {
			t.Fatal(err)
		}
		v4[n] = &fstest.MapFile{Data: b}
	}
	if err := migrate(ctx, db, path, v4); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO repos(id, common_dir, name, toplevel, registered, added_at) VALUES (1, '/work/repo/.git', 'repo', '/work/repo', 1, 1)`,
		`INSERT INTO worktrees(id, repo_id, path, gen, key, first_seen, last_seen) VALUES (1, 1, '/work/repo', 1, 'repo:main', 1, 1)`,
		`INSERT INTO sessions(id, provider, provider_session_id, worktree_id, started_at, state) VALUES (1, 'claude', 's', 1, 1, 'ended')`,
		`INSERT INTO turns(id, session_id, seq, provider_turn_key, started_at, state) VALUES (1, 1, 1, 'old', 1, 'completed')`,
		`INSERT INTO agent_events(dedupe_key, session_id, turn_id, worktree_id, client, kind, tool, status, summary, recv_at)
			VALUES ('k1', 1, 1, 1, 'claude', 'tool', 'Bash', 'completed', 'ollama run qwen3:8b', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var backups []string
	db.Close()
	s, err := Open(path, Options{Clock: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	backups, _ = backupFiles(path)
	if len(backups) != 0 {
		t.Errorf("backup left after a verified migration: %v", backups)
	}
	if _, err := os.Stat(path + ".bak-v4"); !os.IsNotExist(err) {
		t.Errorf("bak-v4: %v", err)
	}
	if v, _ := userVersion(ctx, s.r); v != 5 {
		t.Fatalf("user_version %d", v)
	}
	a := &agentDB{t: t, s: s, ctx: ctx, wt: Enrollment{ID: 1}}
	it := a.turn("old")
	if it.Model != "" || len(it.Tools) != 1 || it.Tools[0].LocalLLM != (model.LocalLLM{}) {
		t.Errorf("v4 turn after upgrade: model %q tools %+v", it.Model, it.Tools)
	}
	a.ingest([]agent.Record{modelRec(agent.KindStop, "old", 9, func(e *agent.Event) { e.Model = "claude-opus-4-6" })})
	if m := a.turn("old").Model; m != "claude-opus-4-6" {
		t.Errorf("model after upgrade %q", m)
	}
}
