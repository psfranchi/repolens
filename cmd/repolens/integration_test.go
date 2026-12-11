package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/store"
)

// Integration tests of agent attribution (M4 phase 7): real git in a temp
// checkout, hook payloads through the real `repolens ingest`, the spool,
// the attributor's drainer and tracker, the collector and the store. One
// fake clock drives ingest receipt times, git scans, the tracker and the
// store, so every window and scan time is exact. The attributor runs
// synchronously (no goroutine): drain and observe are called in order.

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

// at sets the clock to start+d.
func (c *fakeClock) at(start time.Time, d time.Duration) {
	c.mu.Lock()
	c.t = start.Add(d)
	c.mu.Unlock()
}

var itStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// rig is one monitor session over one checkout.
type rig struct {
	t       *testing.T
	ctx     context.Context
	clk     *fakeClock
	repo    string // checkout
	dataDir string
	db      string
	st      *store.Store
	jr      *store.Journal
	col     *gitsrc.Collector
	attr    *attributor
	out     *sent
	live    []model.Update // the collector's updates (git monitoring output)
	closed  bool
}

// itRepo makes a checkout whose one commit (seed.txt and tracked) has a
// fixed date, so its SHA is the same in every run, and returns its real
// path.
func itRepo(t *testing.T, tracked ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "repo")
	os.MkdirAll(dir, 0o755)
	r := &rig{t: t, repo: dir, clk: &fakeClock{t: itStart.Add(-time.Hour)}}
	r.git("init", "-q", "-b", "main")
	for _, f := range append([]string{"seed.txt"}, tracked...) {
		r.write(f, "seed\n")
	}
	r.git("add", ".")
	r.git("commit", "-q", "-m", "init")
	return dir
}

// newRig opens the store in dataDir and starts a monitor session on repo
// at the clock's current time: roots.json, initial scan, then what
// attributor.run does first (restore, backlog drain without attributing).
func newRig(t *testing.T, clk *fakeClock, repo, dataDir string) *rig {
	t.Helper()
	ctx := context.Background()
	r := &rig{t: t, ctx: ctx, clk: clk, repo: repo, dataDir: dataDir, db: filepath.Join(dataDir, "repolens.db"), out: &sent{}}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(r.db, store.Options{Clock: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	r.st = st
	t.Cleanup(r.close)
	if err := writeRootsFile(ctx, st, []string{repo}); err != nil {
		t.Fatal(err)
	}
	r.jr, err = st.StartJournal(ctx, store.JournalOptions{PID: os.Getpid(), Version: version})
	if err != nil {
		t.Fatal(err)
	}
	r.attr = newAttributor(st, agent.SpoolIn(dataDir), r.out.send)
	r.attr.now = clk.Now
	journal := newAttribJournal(r.jr, r.attr.observed, nil)
	repos, err := gitsrc.Discover(ctx, []string{repo})
	if err != nil {
		t.Fatal(err)
	}
	r.col = gitsrc.NewWith(repos, time.Hour, func(context.Context, any) {}, gitsrc.Options{Journal: journal, Clock: clk.Now, TempDir: dataDir})
	ups, err := r.col.Initial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.live = append(r.live, ups...)
	r.attr.restore(ctx)
	r.attr.drain(ctx, false)
	return r
}

// close stops the monitor session (the store too); the spool stays.
func (r *rig) close() {
	if r.closed {
		return
	}
	r.closed = true
	if r.col != nil {
		r.col.Close()
	}
	if r.jr != nil {
		r.jr.Close(context.Background())
	}
	r.st.Close()
}

// at sets the clock to itStart+d.
func (r *rig) at(d time.Duration) *rig { r.clk.at(itStart, d); return r }

// ingest runs `repolens ingest --client client` on one payload, received now.
func (r *rig) ingest(client string, payload []byte) {
	r.t.Helper()
	var stdout, stderr bytes.Buffer
	c := cli{stdin: bytes.NewReader(payload), stdout: &stdout, stderr: &stderr, now: r.clk.Now,
		env: func(string) string { return "" }}
	if code := c.ingest([]string{"--client", client, "--db", r.db}); code != 0 {
		r.t.Fatalf("ingest exit %d: %s", code, stderr.String())
	}
}

// ingestStream runs `repolens ingest --client codex-exec --cwd repo` on a
// whole stream; every line is received now.
func (r *rig) ingestStream(stream []byte) {
	r.t.Helper()
	var stdout bytes.Buffer
	c := cli{stdin: bytes.NewReader(stream), stdout: &stdout, stderr: &stdout, now: r.clk.Now,
		env: func(string) string { return "" }}
	c.ingest([]string{"--client", "codex-exec", "--cwd", r.repo, "--db", r.db})
}

// drain is the drainer waking on spool writes.
func (r *rig) drain() { r.attr.drain(r.ctx, true) }

// poll is one collector scan.
func (r *rig) poll() { r.live = append(r.live, r.col.PollNow(r.ctx)...) }

func (r *rig) write(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.repo, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) remove(name string) {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.repo, name)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.repo, "-c", "user.name=T", "-c", "user.email=t@example.invalid"}, args...)...)
	d := r.clk.Now().Format(time.RFC3339)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+d, "GIT_COMMITTER_DATE="+d)
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// loaded is what a restarted monitor restores.
func (r *rig) loaded() store.Loaded {
	r.t.Helper()
	l, err := r.st.LoadState(r.ctx, store.LoadOptions{Window: 14 * 24 * time.Hour, MaxActivities: 1000})
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

// saves are the stored save activities naming file, oldest first.
func (r *rig) saves(file string) []model.Activity {
	r.t.Helper()
	var found []model.Activity
	for _, u := range r.loaded().Updates {
		for _, e := range u.Events {
			if e.Activity.Type == model.ActivitySave && slices.Contains(e.Activity.Files, file) {
				found = append(found, e.Activity)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b model.Activity) int { return a.Start.Compare(b.Start) })
	return found
}

// save is the one stored save activity naming file.
func (r *rig) save(file string) model.Activity {
	r.t.Helper()
	found := r.saves(file)
	if len(found) != 1 {
		r.t.Fatalf("save activities naming %s: %+v", file, found)
	}
	return found[0]
}

// interactions are the stored turns a restarted monitor shows, by start.
func (r *rig) interactions() []model.Interaction {
	r.t.Helper()
	var out []model.Interaction
	for _, u := range r.loaded().Updates {
		for _, e := range u.Events {
			if e.Interaction != nil && !slices.ContainsFunc(out, func(i model.Interaction) bool { return i.ID == e.Interaction.ID }) {
				out = append(out, *e.Interaction)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b model.Interaction) int { return a.Start.Compare(b.Start) })
	return out
}

// turn is the stored interaction of one turn.
func (r *rig) turn(provider agent.Provider, session, key string) model.Interaction {
	r.t.Helper()
	evs, err := r.st.AgentTurns(r.ctx, []store.TurnRef{{Provider: string(provider), SessionID: session, TurnKey: key}})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range evs {
		if e.Interaction != nil {
			return *e.Interaction
		}
	}
	r.t.Fatalf("no stored turn %s/%s/%s", provider, session, key)
	return model.Interaction{}
}

func wantAttribution(t *testing.T, what string, a model.Activity, attr model.Attribution, src model.Source, turns ...string) {
	t.Helper()
	if a.Attribution != attr || a.Source != src || !slices.Equal(a.Turns, turns) {
		t.Errorf("%s: got %s %s %v, want %s %s %v", what, a.Attribution, a.Source, a.Turns, attr, src, turns)
	}
}

func claudeID(session, key string) string {
	return model.InteractionID(model.SourceClaude, session, key)
}
func codexID(session, key string) string { return model.InteractionID(model.SourceCodex, session, key) }

// fixtureLines reads a testdata fixture with its checkout /work/repo moved
// to repo.
func fixtureLines(t *testing.T, name, repo string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "agent", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	sc := bufio.NewScanner(bytes.NewReader(bytes.ReplaceAll(data, []byte("/work/repo"), []byte(repo))))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	return out
}

// hookName is a payload's hook_event_name and tool_name.
func hookName(line []byte) (event, tool string) {
	var p struct {
		Event string `json:"hook_event_name"`
		Tool  string `json:"tool_name"`
	}
	json.Unmarshal(line, &p)
	return p.Event, p.Tool
}

// claudeHook builds a Claude hook payload in repo.
func claudeHook(repo, session, prompt, event string, fields map[string]any) []byte {
	p := map[string]any{"session_id": session, "cwd": repo, "hook_event_name": event}
	if prompt != "" {
		p["prompt_id"] = prompt
	}
	for k, v := range fields {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return b
}

func claudeWrite(repo, session, prompt, agentID, file string) []byte {
	f := map[string]any{"tool_name": "Write", "tool_use_id": "toolu_" + file,
		"tool_input":    map[string]any{"file_path": filepath.Join(repo, file), "content": "x"},
		"tool_response": map[string]any{"type": "create", "filePath": filepath.Join(repo, file)}, "duration_ms": 5}
	if agentID != "" {
		f["agent_id"], f["agent_type"] = agentID, "general-purpose"
	}
	return claudeHook(repo, session, prompt, "PostToolUse", f)
}

const (
	claudeSession = "0e2341cf-2326-42f6-96c8-8110492d946b"
	claudeTurn1   = "342e2724-66ea-4356-a25a-2f17ae3906ea"
	claudeTurn2   = "fe7a2603-45fa-46d3-88e3-8b9a47971b3a"
	codexThread   = "01a26232-bccc-7e12-8318-5ac510ce5c75"
	codexTurn     = "01a26232-c051-72d1-9f5d-f3f774462e3e"
)

// The real Claude session replayed with the file changes it made: the
// Write is reported, the `rm` is only observed during the turn, and an
// edit after the session is plain observed.
func TestIntegrationClaudeReplay(t *testing.T) {
	clk := &fakeClock{t: itStart}
	r := newRig(t, clk, itRepo(t, "hello.txt"), t.TempDir())
	step := 0
	next := func() *rig { step++; return r.at(time.Duration(step) * time.Second) }
	for _, line := range fixtureLines(t, "claude-session.jsonl", r.repo) {
		event, tool := hookName(line)
		if event == "PreToolUse" {
			continue // not installed by `repolens hooks install`
		}
		switch {
		case event == "PostToolUse" && tool == "Write":
			next().write("hello.txt", "hi") // a tracked file: the rm is a change git keeps
		case event == "PostToolUse" && tool == "Bash" && bytes.Contains(line, []byte("rm hello.txt")):
			next().remove("hello.txt")
		}
		next().ingest("claude", line)
		r.drain()
		next().poll() // the scan follows each hook: the change is reported first
	}
	r.at(time.Minute).write("manual.txt", "by hand")
	r.poll()
	hello := r.saves("hello.txt")
	if len(hello) != 2 {
		t.Fatalf("hello.txt saves: %+v", hello)
	}
	add, del := hello[0], hello[1]
	turn1 := claudeID(claudeSession, claudeTurn1)
	wantAttribution(t, "Write hello.txt", add, model.AttributionReported, model.SourceClaude, turn1)
	wantAttribution(t, "rm hello.txt", del, model.AttributionDuringTurn, model.SourceClaude, turn1)
	wantAttribution(t, "manual edit", r.save("manual.txt"), model.AttributionObserved, model.SourceUnknown)
	it := r.turn(agent.Claude, claudeSession, claudeTurn1)
	if len(it.Reported) != 1 || it.Reported[0].Path != "hello.txt" {
		t.Errorf("turn 1 reported %+v", it.Reported)
	}
	if it.State != model.TurnDone || len(it.Runs) != 1 || !it.Runs[0].Stopped {
		t.Errorf("turn 1 state %s runs %+v", it.State, it.Runs)
	}
}

// A background subagent launched in turn 1 keeps writing while the user's
// turn 2 runs: its file is reported for turn 1, the main agent's for turn 2.
func TestIntegrationBackgroundSubagentAcrossTurns(t *testing.T) {
	clk := &fakeClock{t: itStart}
	r := newRig(t, clk, itRepo(t), t.TempDir())
	const s, p1, p2, sub = "sess-bg", "prompt-1", "prompt-2", "agent-bg"
	hook := func(d time.Duration, payload []byte) { r.at(d).ingest("claude", payload); r.drain() }
	hook(1*time.Second, claudeHook(r.repo, s, "", "SessionStart", nil))
	hook(2*time.Second, claudeHook(r.repo, s, p1, "UserPromptSubmit", map[string]any{"prompt": "launch a subagent"}))
	hook(3*time.Second, claudeHook(r.repo, s, p1, "PostToolUse", map[string]any{"tool_name": "Agent", "tool_use_id": "toolu_agent",
		"tool_input": map[string]any{"subagent_type": "general-purpose"}, "tool_response": map[string]any{"status": "async_launched", "agentId": sub}}))
	hook(3500*time.Millisecond, claudeHook(r.repo, s, p1, "SubagentStart", map[string]any{"agent_id": sub, "agent_type": "general-purpose"}))
	hook(4*time.Second, claudeHook(r.repo, s, p1, "Stop", map[string]any{"background_tasks": []any{
		map[string]any{"id": sub, "type": "subagent", "status": "running"}}}))
	hook(20*time.Second, claudeHook(r.repo, s, p2, "UserPromptSubmit", map[string]any{"prompt": "meanwhile, edit main.txt"}))
	// Turn 2 runs; the subagent's events carry the session's current prompt.
	r.at(21*time.Second).write("sub.txt", "from the subagent")
	hook(21*time.Second, claudeWrite(r.repo, s, p2, sub, "sub.txt"))
	r.at(22 * time.Second).poll()
	r.at(23*time.Second).write("main.txt", "from the main agent")
	hook(23*time.Second, claudeWrite(r.repo, s, p2, "", "main.txt"))
	r.at(24 * time.Second).poll()
	hook(25*time.Second, claudeHook(r.repo, s, p2, "SubagentStop", map[string]any{"agent_id": sub, "agent_type": "general-purpose"}))
	hook(26*time.Second, claudeHook(r.repo, s, p2, "Stop", map[string]any{"background_tasks": []any{}}))

	wantAttribution(t, "subagent write", r.save("sub.txt"), model.AttributionReported, model.SourceClaude, claudeID(s, p1))
	wantAttribution(t, "main write", r.save("main.txt"), model.AttributionReported, model.SourceClaude, claudeID(s, p2))
	t1, t2 := r.turn(agent.Claude, s, p1), r.turn(agent.Claude, s, p2)
	if len(t1.Reported) != 1 || t1.Reported[0].Path != "sub.txt" || len(t2.Reported) != 1 || t2.Reported[0].Path != "main.txt" {
		t.Errorf("reported: turn 1 %+v, turn 2 %+v", t1.Reported, t2.Reported)
	}
	if len(t1.Runs) != 1 || t1.Runs[0].ID != sub || !t1.Runs[0].Stopped || t1.State != model.TurnDone {
		t.Errorf("turn 1: state %s runs %+v", t1.State, t1.Runs)
	}
	if len(t2.Runs) != 0 {
		t.Errorf("turn 2 got the subagent: %+v", t2.Runs)
	}
}

// Two Claude sessions in one checkout: each file goes to the session that
// reported it; a scan holding both files, or a file another session's
// shell command may have touched since the report, is only observed
// during both turns.
func TestIntegrationTwoSessionsOneCheckout(t *testing.T) {
	clk := &fakeClock{t: itStart}
	r := newRig(t, clk, itRepo(t), t.TempDir())
	const a, b, pa, pb = "sess-a", "sess-b", "prompt-a", "prompt-b"
	hook := func(d time.Duration, payload []byte) { r.at(d).ingest("claude", payload); r.drain() }
	hook(1*time.Second, claudeHook(r.repo, a, pa, "UserPromptSubmit", map[string]any{"prompt": "a"}))
	hook(1500*time.Millisecond, claudeHook(r.repo, b, pb, "UserPromptSubmit", map[string]any{"prompt": "b"}))

	r.at(2*time.Second).write("a.txt", "a")
	hook(2*time.Second, claudeWrite(r.repo, a, pa, "", "a.txt"))
	r.at(3 * time.Second).poll()
	r.at(4*time.Second).write("b.txt", "b")
	hook(4*time.Second, claudeWrite(r.repo, b, pb, "", "b.txt"))
	r.at(5 * time.Second).poll()

	r.at(6*time.Second).write("both-a.txt", "a")
	hook(6*time.Second, claudeWrite(r.repo, a, pa, "", "both-a.txt"))
	r.at(6500*time.Millisecond).write("both-b.txt", "b")
	hook(6500*time.Millisecond, claudeWrite(r.repo, b, pb, "", "both-b.txt"))
	r.at(7 * time.Second).poll()

	r.at(8*time.Second).write("c.txt", "a")
	hook(8*time.Second, claudeWrite(r.repo, a, pa, "", "c.txt"))
	hook(9*time.Second, claudeHook(r.repo, b, pb, "PostToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "toolu_sh",
		"tool_input": map[string]any{"command": "./gen.sh"}, "tool_response": map[string]any{}, "duration_ms": 500}))
	r.at(10 * time.Second).poll()

	ta, tb := claudeID(a, pa), claudeID(b, pb)
	wantAttribution(t, "a.txt", r.save("a.txt"), model.AttributionReported, model.SourceClaude, ta)
	wantAttribution(t, "b.txt", r.save("b.txt"), model.AttributionReported, model.SourceClaude, tb)
	wantAttribution(t, "one scan, two sessions", r.save("both-a.txt"), model.AttributionDuringTurn, model.SourceClaude, ta, tb)
	wantAttribution(t, "shell of the other session", r.save("c.txt"), model.AttributionDuringTurn, model.SourceClaude, ta, tb)
	if got := r.turn(agent.Claude, b, pb).Reported; len(got) != 2 || slices.ContainsFunc(got, func(f model.ReportedFile) bool { return f.Path == "a.txt" }) {
		t.Errorf("session b reported %+v", got)
	}
}

// lineFeed hands an exec stream to ingest one line at a time: each Read
// waits for the next line, and asked says ingest finished the previous one.
type lineFeed struct {
	lines chan []byte
	asked chan struct{}
}

func (f *lineFeed) Read(p []byte) (int, error) {
	f.asked <- struct{}{}
	line, ok := <-f.lines
	if !ok {
		return 0, io.EOF
	}
	return copy(p, line), nil
}

// execPipe runs `repolens ingest --client codex-exec` in the background;
// send passes one line at the clock's time and returns once it is
// spooled; end closes the stream and waits for ingest to exit.
func (r *rig) execPipe() (send func([]byte), end func()) {
	f := &lineFeed{lines: make(chan []byte), asked: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c := cli{stdin: f, stdout: io.Discard, stderr: io.Discard, now: r.clk.Now, env: func(string) string { return "" }}
		c.ingest([]string{"--client", "codex-exec", "--cwd", r.repo, "--db", r.db})
	}()
	<-f.asked
	send = func(line []byte) {
		f.lines <- append(line, '\n')
		<-f.asked
	}
	end = func() { close(f.lines); <-done }
	return send, end
}

// The real Codex 0.175 hooks and `codex exec --json` stream of one run,
// interleaved as they arrived: one turn, each tool call once, the patches
// reported.
func TestIntegrationCodexHooksAndExecStream(t *testing.T) {
	clk := &fakeClock{t: itStart}
	r := newRig(t, clk, itRepo(t), t.TempDir())
	hooks := fixtureLines(t, "codex-hooks.jsonl", r.repo)
	stream := fixtureLines(t, "codex-exec-hooks-run.jsonl", r.repo)
	send, end := r.execPipe()
	at := time.Second
	tick := func() *rig { at += 250 * time.Millisecond; return r.at(at) }
	hook := func(i int) { tick().ingest("codex", hooks[i]); r.drain() }
	exec := func(i int) { tick(); send(stream[i]); r.drain() }
	// thread.started, hook SessionStart, the two clamp errors, turn.started, hook prompt.
	exec(0)
	hook(0)
	exec(1)
	exec(2)
	exec(3)
	hook(1)
	exec(4)
	// apply_patch add: exec item, file, hook PostToolUse, scan.
	exec(5)
	tick().write("hello.txt", "hi\n")
	exec(6)
	hook(5)
	tick().poll()
	// apply_patch update.
	exec(7)
	tick().write("hello.txt", "hi there\n")
	exec(8)
	hook(9)
	tick().poll()
	// rm: an untracked file goes away, git keeps no change.
	exec(9)
	tick().remove("hello.txt")
	exec(10)
	hook(13)
	tick().poll()
	exec(11)
	hook(16) // Stop
	exec(12) // turn.completed
	tick()
	end()
	r.drain()
	hook(17) // SessionEnd, then the other session's SessionEnd
	hook(18)
	r.at(at + time.Minute).drain()

	its := r.interactions()
	if len(its) != 1 {
		t.Fatalf("interactions: %+v", its)
	}
	it := its[0]
	if it.SessionID != codexThread || it.State != model.TurnDone || it.Seq != 1 {
		t.Errorf("turn %s seq %d state %s", it.SessionID, it.Seq, it.State)
	}
	var tools []string
	for _, c := range it.Tools {
		tools = append(tools, c.Tool)
	}
	if len(it.Tools) != 3 {
		t.Errorf("tool calls %v, want the two patches and the rm once each", tools)
	}
	if len(it.Reported) != 1 || it.Reported[0].Path != "hello.txt" {
		t.Errorf("reported %+v", it.Reported)
	}
	saves := r.saves("hello.txt")
	if len(saves) != 2 {
		t.Fatalf("hello.txt saves %+v", saves)
	}
	for _, a := range saves {
		wantAttribution(t, "patch", a, model.AttributionReported, model.SourceCodex, it.ID)
	}
}

// An exec stream cut at EOF while a command runs: the turn ends
// interrupted, a change made during it is observed during the turn, one
// made after it plain observed.
func TestIntegrationExecStreamInterrupted(t *testing.T) {
	clk := &fakeClock{t: itStart}
	r := newRig(t, clk, itRepo(t), t.TempDir())
	send, end := r.execPipe()
	for i, line := range fixtureLines(t, "codex-exec-interrupted.jsonl", r.repo) {
		r.at(time.Duration(i+1) * time.Second)
		send(line)
		r.drain()
	}
	r.at(5*time.Second).write("during.txt", "x")
	r.at(6 * time.Second).poll()
	r.at(7 * time.Second)
	end()
	r.drain()
	r.at(20*time.Second).write("after.txt", "x")
	r.poll()
	r.drain()

	its := r.interactions()
	if len(its) != 1 || its[0].State != model.TurnInterrupted || its[0].End.IsZero() {
		t.Fatalf("interactions %+v", its)
	}
	wantAttribution(t, "during the command", r.save("during.txt"), model.AttributionDuringTurn, model.SourceCodex, its[0].ID)
	wantAttribution(t, "after EOF", r.save("after.txt"), model.AttributionObserved, model.SourceUnknown)
}

// Hook events received while a change waited for its drain: a later drain
// upgrades the observation from during-turn to reported, even past
// tracker.Recent when the records were received in time.
func TestIntegrationLateDrainUpgrades(t *testing.T) {
	for _, delay := range []time.Duration{time.Second, 30 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			clk := &fakeClock{t: itStart}
			r := newRig(t, clk, itRepo(t), t.TempDir())
			const s, p = "sess-late", "prompt-late"
			r.at(time.Second).ingest("claude", claudeHook(r.repo, s, p, "UserPromptSubmit", map[string]any{"prompt": "x"}))
			r.drain()
			r.at(2*time.Second).write("late.txt", "x")
			r.ingest("claude", claudeWrite(r.repo, s, p, "", "late.txt")) // spooled, not drained yet
			r.at(3 * time.Second).poll()
			wantAttribution(t, "before the drain", r.save("late.txt"), model.AttributionDuringTurn, model.SourceClaude, claudeID(s, p))
			r.out.msgs = nil
			r.at(3*time.Second + delay).drain()
			wantAttribution(t, "after the drain", r.save("late.txt"), model.AttributionReported, model.SourceClaude, claudeID(s, p))
			var up *model.Reattribution
			for _, m := range r.out.msgs {
				if e, ok := m.(model.Event); ok && e.Reattribute != nil {
					up = e.Reattribute
				}
			}
			if up == nil || up.Attribution != model.AttributionReported {
				t.Errorf("UI not told: %+v", up)
			}
		})
	}
}

// Events spooled while no monitor runs are drained when it starts, as
// restored history: the turn is stored and shown, the spool emptied, and
// the change made meanwhile is not claimed.
func TestIntegrationOfflineSpoolDrainedAtStart(t *testing.T) {
	clk := &fakeClock{t: itStart}
	repo, data := itRepo(t), t.TempDir()
	r := newRig(t, clk, repo, data)
	r.close()
	const s, p = "sess-offline", "prompt-offline"
	r.at(time.Minute).ingest("claude", claudeHook(repo, s, p, "UserPromptSubmit", map[string]any{"prompt": "x"}))
	r.write("offline.txt", "x")
	r.ingest("claude", claudeWrite(repo, s, p, "", "offline.txt"))
	r.at(time.Minute+time.Second).ingest("claude", claudeHook(repo, s, p, "Stop", nil))
	if agent.SpoolIn(data).Size() == 0 {
		t.Fatal("nothing spooled")
	}

	clk.at(itStart, 2*time.Minute)
	r2 := newRig(t, clk, repo, data)
	if n := agent.SpoolIn(data).Size(); n != 0 {
		t.Errorf("spool left %d bytes", n)
	}
	it := r2.turn(agent.Claude, s, p)
	if it.State != model.TurnDone || len(it.Reported) != 1 {
		t.Errorf("offline turn %+v", it)
	}
	restored := false
	for _, m := range r2.out.msgs {
		if e, ok := m.(model.Event); ok && e.Interaction != nil && e.Interaction.ID == it.ID {
			restored = e.Restored
		}
	}
	if !restored {
		t.Error("offline turn not sent as restored history")
	}
	for _, a := range r2.saves("offline.txt") {
		if a.Attribution == model.AttributionReported {
			t.Errorf("backlog claimed a change: %+v", a)
		}
	}
}

// gitScript is one fixed run of git changes, scans and drains; between
// steps, junk feeds whatever agent input the run is testing.
func gitScript(r *rig, junk func(step int)) {
	steps := []func(){
		func() { r.write("a.txt", "one\n") },
		func() { r.write("seed.txt", "changed\n") },
		func() { r.git("add", "a.txt") },
		func() { r.write("a.txt", "two\n") },
		func() { r.git("commit", "-q", "-m", "a") },
		func() { r.remove("seed.txt") },
		func() { r.write("dir/b.txt", "b\n") },
	}
	for i, step := range steps {
		r.at(time.Duration(i+1) * 10 * time.Second)
		junk(i)
		step()
		r.at(time.Duration(i+1)*10*time.Second + time.Second)
		junk(i)
		r.drain()
		r.poll()
	}
	r.at(2 * time.Minute)
	r.drain()
}

// gitDump is the git monitoring output of a run, with its paths replaced:
// the collector's updates and what a restart restores, agent turns left
// out.
func gitDump(t *testing.T, r *rig) string {
	t.Helper()
	l := r.loaded()
	for i, u := range l.Updates {
		var evs []model.Event
		for _, e := range u.Events {
			if e.Interaction == nil && e.Activity.Type != model.ActivityAgent {
				evs = append(evs, e)
			}
		}
		l.Updates[i].Events = evs
	}
	b, err := json.MarshalIndent(struct {
		Live   []model.Update
		Loaded store.Loaded
	}{r.live, l}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(bytes.ReplaceAll(bytes.ReplaceAll(b, []byte(r.repo), []byte("<repo>")), []byte(r.dataDir), []byte("<data>")))
}

// Malformed, duplicate and unknown agent records and poisoned spool files
// leave the git monitoring output byte-identical to a run without agents.
func TestIntegrationJunkLeavesGitOutputUnchanged(t *testing.T) {
	plain := newRig(t, &fakeClock{t: itStart}, itRepo(t), t.TempDir())
	gitScript(plain, func(int) {})
	want := gitDump(t, plain)
	if !strings.Contains(want, "dir/b.txt") || !strings.Contains(want, `"Type": "commit"`) {
		t.Fatalf("git script recorded too little:\n%s", want)
	}

	r := newRig(t, &fakeClock{t: itStart}, itRepo(t), t.TempDir())
	malformed := fixtureLines(t, "malformed.jsonl", r.repo)
	var withCwd [][]byte // the same lines, now inside the checkout
	for _, l := range malformed {
		var m map[string]any
		if json.Unmarshal(l, &m) == nil && m != nil {
			m["cwd"] = r.repo
			b, _ := json.Marshal(m)
			withCwd = append(withCwd, b)
		}
	}
	unknown := claudeHook(r.repo, "s-junk", "p-junk", "SomethingNew", map[string]any{"x": 1})
	start := claudeHook(r.repo, "s-junk", "", "SessionStart", nil)
	spool := agent.SpoolIn(r.dataDir)
	poison := func(step int) {
		name := func(n int) string {
			return filepath.Join(spool.Dir, fmt.Sprintf("drain-%020d.jsonl", int64(step)*10+int64(n)))
		}
		switch step {
		case 1: // not a regular file
			os.Symlink(filepath.Join(r.repo, "seed.txt"), name(1))
			os.Mkdir(name(2), 0o700)
		case 2: // unreadable lines, another record version, forged values
			forged, _ := json.Marshal(agent.Record{V: agent.RecordVersion, RecvNS: 1, Client: "claude", Event: agent.Event{
				Provider: agent.Claude, SessionID: "s-junk", Kind: "evil", Cwd: r.repo}})
			wrongPath, _ := json.Marshal(agent.Record{V: agent.RecordVersion, RecvNS: 1, Client: "claude", Event: agent.Event{
				Provider: agent.Claude, SessionID: "s-junk", Kind: agent.KindTool, Paths: []agent.PathChange{{Path: "", Op: "nuke"}}}})
			os.WriteFile(name(3), []byte("not json\n{\"v\":99}\n"+string(forged)+"\n"+string(wrongPath)+"\n"+strings.Repeat("x", 70<<10)+"\n"), 0o600)
		case 3: // junk appended to the live spool file
			f, _ := os.OpenFile(filepath.Join(spool.Dir, agent.SpoolFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			f.WriteString("{\"v\":1,\"recv_ns\":\"x\"}\n\x00\x01\n")
			f.Close()
		}
	}
	gitScript(r, func(step int) {
		for _, l := range malformed {
			r.ingest("claude", l)
			r.ingest("codex", l)
		}
		for _, l := range withCwd {
			r.ingest("claude", l)
			r.ingest("codex", l)
		}
		r.ingest("claude", unknown)
		r.ingest("claude", unknown) // duplicate
		r.ingest("claude", start)
		r.ingest("claude", start)
		r.ingestStream(bytes.Join(malformed, []byte("\n")))
		poison(step)
	})
	if got := gitDump(t, r); got != want {
		t.Errorf("git output changed by agent junk:\n%s", lineDiff(want, got))
	}
	if q, _ := filepath.Glob(filepath.Join(spool.Dir, agent.QuarantineDir, "*")); len(q) == 0 {
		t.Error("poisoned drain files not quarantined")
	}
	noticed := false
	for _, m := range r.out.msgs {
		if n, ok := m.(model.Notice); ok && strings.Contains(n.Text, "agent events") {
			noticed = true
		}
	}
	if !noticed {
		t.Error("spool problems not shown")
	}
	for _, it := range r.interactions() {
		t.Errorf("junk made a turn: %+v", it)
	}
}

// lineDiff shows the first lines where a and b differ.
func lineDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return fmt.Sprintf("line %d:\n- %s\n+ %s", i+1, x, y)
		}
	}
	return ""
}
