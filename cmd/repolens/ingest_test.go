package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/store"
)

const promptMarker = "PROMPT-MARKER-7f3a"

func claudePayload(cwd, event string) string {
	b, _ := json.Marshal(map[string]any{
		"session_id": "s1", "cwd": cwd, "hook_event_name": event, "prompt_id": "p1",
		"prompt": promptMarker, "transcript_path": "~/.claude/t.jsonl",
	})
	return string(b)
}

func (h *harness) dataDir() string { return filepath.Dir(h.defaultDB()) }

func (h *harness) spooled() []agent.Record {
	h.t.Helper()
	var out []agent.Record
	if _, err := agent.SpoolIn(h.dataDir()).Drain(time.Now(), func(r []agent.Record) error { out = append(out, r...); return nil }); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *harness) ingestLog() string {
	b, _ := os.ReadFile(filepath.Join(h.dataDir(), ingestLogName))
	return string(b)
}

func (h *harness) writeRoots(roots agent.Roots) {
	h.t.Helper()
	if err := agent.WriteRoots(filepath.Join(h.dataDir(), agent.RootsFile), roots); err != nil {
		h.t.Fatal(err)
	}
}

// TestIngestWithoutRootsDropsAndCounts: without a readable roots.json
// nothing is known to be monitored, so events are dropped and counted
// (fail closed; security review F5).
func TestIngestWithoutRootsDropsAndCounts(t *testing.T) {
	h := newHarness(t)
	h.stdin = claudePayload("/work/repo", "UserPromptSubmit")
	if code := h.run("ingest", "--client", "claude"); code != 0 || h.stdout.Len()+h.stderr.Len() != 0 {
		t.Fatalf("exit %d, out %q err %q", code, h.stdout.String(), h.stderr.String())
	}
	if recs := h.spooled(); len(recs) != 0 {
		t.Fatalf("spooled %+v without roots.json", recs)
	}
	if d := agent.SpoolIn(h.dataDir()).Drops(); d != 1 {
		t.Errorf("drops = %d, want 1", d)
	}
	if exists(h.defaultDB()) || exists(store.LockPath(h.defaultDB())) {
		t.Error("ingest created the database or its lock")
	}
	// An unreadable roots.json fails closed too.
	if err := os.WriteFile(filepath.Join(h.dataDir(), agent.RootsFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.stdin = claudePayload("/work/repo", "UserPromptSubmit")
	h.run("ingest", "--client", "claude")
	if recs := h.spooled(); len(recs) != 0 || agent.SpoolIn(h.dataDir()).Drops() != 2 {
		t.Fatalf("unreadable roots: spooled %d, drops %d", len(recs), agent.SpoolIn(h.dataDir()).Drops())
	}
}

// TestIngestDropsPathsOutsideRoots: reported paths in no monitored
// checkout are never stored (security review F5).
func TestIngestDropsPathsOutsideRoots(t *testing.T) {
	h := newHarness(t)
	h.writeRoots(agent.Roots{{Path: "/work/repo"}, {Path: "/work/repo-feat"}})
	write := func(path string) string {
		b, _ := json.Marshal(map[string]any{
			"session_id": "s1", "cwd": "/work/repo", "hook_event_name": "PostToolUse", "prompt_id": "p1",
			"tool_name": "Write", "tool_use_id": "u-" + path, "tool_input": map[string]any{"file_path": path, "content": "x"},
		})
		return string(b)
	}
	for _, p := range []string{"/work/repo/a.go", "/work/repo-feat/b.go", "/home/u/.ssh/config", "../../etc/passwd"} {
		h.stdin = write(p)
		h.run("ingest", "--client", "claude")
	}
	var got []string
	for _, r := range h.spooled() {
		for _, p := range r.Event.Paths {
			got = append(got, p.Path)
		}
	}
	if want := []string{"/work/repo/a.go", "/work/repo-feat/b.go"}; !slices.Equal(got, want) {
		t.Errorf("stored paths %v, want %v", got, want)
	}
	if log := h.ingestLog(); !strings.Contains(log, "dropped 1 reported paths") || strings.Contains(log, ".ssh") {
		t.Errorf("log %q", log)
	}
}

func TestIngestRoots(t *testing.T) {
	h := newHarness(t)
	h.writeRoots(agent.Roots{{Path: "/work/text", AgentText: true}, {Path: "/work/plain"}})
	for _, cwd := range []string{"/work/text/sub", "/work/plain", "/elsewhere", "/work/textual"} {
		h.stdin = claudePayload(cwd, "UserPromptSubmit")
		if code := h.run("ingest", "--client", "claude"); code != 0 {
			t.Fatalf("exit %d", code)
		}
	}
	recs := h.spooled()
	if len(recs) != 2 {
		t.Fatalf("spooled %d records, want 2 (inside roots only)", len(recs))
	}
	if recs[0].Event.Cwd != "/work/text/sub" || recs[0].Event.Prompt != promptMarker {
		t.Errorf("opted-in root: %+v", recs[0].Event)
	}
	if recs[1].Event.Cwd != "/work/plain" || recs[1].Event.Prompt != "" {
		t.Errorf("root without agent text: %+v", recs[1].Event)
	}
}

func TestIngestMalformedAndOversized(t *testing.T) {
	h := newHarness(t)
	h.writeRoots(agent.Roots{{Path: "/w"}})
	h.stdin = "{not json " + promptMarker
	h.run("ingest", "--client", "codex")
	h.stdin = `{"session_id":"s","hook_event_name":"UserPromptSubmit","prompt":"` + strings.Repeat("x", maxHookPayload) + `"}`
	if code := h.run("ingest", "--client", "claude"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if recs := h.spooled(); len(recs) != 0 {
		t.Fatalf("spooled %+v: unreadable events have no cwd inside a root", recs)
	}
	log := h.ingestLog()
	if !strings.Contains(log, "unreadable payload") || !strings.Contains(log, "payload over") {
		t.Errorf("log %q", log)
	}
	if strings.Contains(log, promptMarker) || strings.Contains(log, "xxxx") {
		t.Error("payload content in ingest.log")
	}
	if fi, err := os.Stat(filepath.Join(h.dataDir(), ingestLogName)); err != nil || (fi.Mode().Perm() != 0o600) {
		t.Errorf("ingest.log: %v %v", fi, err)
	}
}

func TestIngestNeverFails(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"ingest"},
		{"ingest", "--client"},
		{"ingest", "--client=claude", "--bogus", "x", "-tee=false"},
		{"ingest", "--client", "nobody"},
		{"--db", filepath.Join(h.dataDir(), "other.db"), "ingest", "--client", "claude"},
	} {
		h.stdin = claudePayload("/w", "Stop")
		if code := h.run(args...); code != 0 || h.stderr.Len() != 0 {
			t.Errorf("%v: exit %d, stderr %q", args, code, h.stderr.String())
		}
	}
	if log := h.ingestLog(); !strings.Contains(log, `unknown --client "nobody"`) || !strings.Contains(log, `ignored arguments`) {
		t.Errorf("log %q", log)
	}
	h.env = map[string]string{} // no data dir at all
	if code := h.run("ingest", "--client", "claude"); code != 0 {
		t.Errorf("no HOME: exit %d", code)
	}
}

func TestParseIngestArgs(t *testing.T) {
	a := parseIngestArgs([]string{"--client=codex-exec", "-db", "/d.db", "--tee", "--cwd", "/w", "stray", "--x=1"})
	if a.client != "codex-exec" || a.db != "/d.db" || !a.tee || a.cwd != "/w" || !slices.Equal(a.unknown, []string{"stray", "--x=1"}) {
		t.Errorf("%+v", a)
	}
	if a := parseIngestArgs([]string{"--tee=false", "--client"}); a.tee || a.client != "" {
		t.Errorf("%+v", a)
	}
}

func TestIngestLogRotates(t *testing.T) {
	h := newHarness(t)
	os.MkdirAll(h.dataDir(), 0o700)
	file := filepath.Join(h.dataDir(), ingestLogName)
	os.WriteFile(file, []byte(strings.Repeat("old\n", maxIngestLog/4+1)), 0o600)
	h.run("ingest", "--client", "nobody")
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "old") || !strings.Contains(string(b), "nobody") {
		t.Errorf("log not rotated: %d bytes", len(b))
	}
	if fi, err := os.Stat(file + ".1"); err != nil || fi.Size() <= maxIngestLog {
		t.Errorf("rotated log: %v %v", fi, err)
	}
}

// fakeStream records the lines it was given.
type fakeStream struct {
	cwd   string
	text  bool
	lines []string
}

func (f *fakeStream) Line(l []byte, recv time.Time) []agent.Event {
	f.lines = append(f.lines, string(l))
	return []agent.Event{{Provider: agent.Codex, SessionID: "t", Kind: agent.KindTool, Cwd: f.cwd, RecvAt: recv}}
}

func (f *fakeStream) End(recv time.Time) []agent.Event {
	return []agent.Event{{Provider: agent.Codex, SessionID: "t", Kind: agent.KindStop, RecvAt: recv}}
}

func TestIngestCodexExecTee(t *testing.T) {
	original := newExecStream
	t.Cleanup(func() { newExecStream = original })
	newExecStream = nil
	stream := "{\"type\":\"thread.started\"}\n\n" + strings.Repeat("y", 100<<10) + "\n{\"type\":\"turn.started\"}"
	h := newHarness(t)
	h.writeRoots(agent.Roots{{Path: "/w"}})
	h.stdin = stream
	if code := h.run("ingest", "--client", "codex-exec", "--tee", "--cwd", "/w"); code != 0 || h.stdout.String() != stream {
		t.Fatalf("exit %d, tee passed %d of %d bytes", code, h.stdout.Len(), len(stream))
	}
	if len(h.spooled()) != 0 || !strings.Contains(h.ingestLog(), "not parsed by this build") {
		t.Errorf("no parser: spool or log wrong: %q", h.ingestLog())
	}

	var fake *fakeStream
	newExecStream = func(cwd string, opt agent.Options) agent.StreamParser {
		fake = &fakeStream{cwd: cwd, text: opt.Text}
		return fake
	}
	h.writeRoots(agent.Roots{{Path: "/w", AgentText: true}})
	if code := h.run("ingest", "--client", "codex-exec", "--tee", "--cwd", "/w/sub"); code != 0 || h.stdout.String() != stream {
		t.Fatalf("exit %d, tee %d bytes", code, h.stdout.Len())
	}
	if len(fake.lines) != 3 || len(fake.lines[1]) != 100<<10+1 || !fake.text || fake.cwd != "/w/sub" {
		t.Fatalf("parser got %d lines, text %v cwd %q", len(fake.lines), fake.text, fake.cwd)
	}
	recs := h.spooled()
	if len(recs) != 4 || recs[0].Client != "codex-exec" || recs[3].Event.Kind != agent.KindStop {
		t.Errorf("spooled %d records", len(recs))
	}
	h.writeRoots(agent.Roots{{Path: "/other"}})
	fake = nil
	h.run("ingest", "--client", "codex-exec", "--cwd", "/w")
	if fake != nil || len(h.spooled()) != 0 {
		t.Error("stream outside the roots was parsed")
	}
}

func TestAddRemoveWriteRoots(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "r"))
	if code := h.run("add", repo); code != 0 {
		t.Fatalf("add: %d %s", code, h.stderr.String())
	}
	roots, err := agent.LoadRoots(filepath.Join(h.dataDir(), agent.RootsFile))
	if err != nil {
		t.Fatal(err)
	}
	top := resolve(repo)
	if _, ok := roots.Match(filepath.Join(top, "sub")); !ok {
		t.Fatalf("roots %+v do not cover %s", roots, top)
	}
	if code := h.run("remove", repo); code != 0 {
		t.Fatalf("remove: %d %s", code, h.stderr.String())
	}
	if roots, _ := agent.LoadRoots(filepath.Join(h.dataDir(), agent.RootsFile)); len(roots) != 0 {
		t.Errorf("roots after remove: %+v", roots)
	}
}

// TestIngestLatency: a hook must not slow the agent down. 200 runs of the
// real binary per payload, p95 under 20 ms: an ordinary tool call, a
// shell call to a local model, and a Stop reading the model from a
// transcript larger than the 256 KiB it reads.
func TestIngestLatency(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("timing test: not under -short or -race")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "repolens")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Skipf("build: %v\n%s", err, out)
	}
	data := filepath.Join(dir, "data")
	if err := agent.WriteRoots(filepath.Join(data, agent.RootsFile), agent.Roots{{Path: "/work/repo"}}); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, "s1.jsonl")
	filler := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("x", 2000) + `"}}` + "\n"
	last := `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","model":"claude-sonnet-4-5-20250929","content":[{"type":"text","text":"` + strings.Repeat("y", 4000) + `"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(strings.Repeat(filler, 512)+last), 0o600); err != nil { // ≈ 1 MiB
		t.Fatal(err)
	}
	ollama, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/work/repo", "hook_event_name": "PostToolUse", "prompt_id": "p1",
		"tool_name": "Bash", "tool_use_id": "u1", "tool_input": map[string]any{"command": `cd /work/repo && ollama run qwen3:8b "summarize the diff" | tee out.txt`}})
	stop, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/work/repo", "hook_event_name": "Stop", "prompt_id": "p1",
		"transcript_path": transcript, "last_assistant_message": "x"})
	const runs = 200
	for _, c := range []struct{ name, payload, model string }{
		{"tool", claudePayload("/work/repo", "PostToolUse"), ""},
		{"ollama bash", string(ollama), ""},
		{"stop + transcript", string(stop), "claude-sonnet-4-5-20250929"},
	} {
		took := make([]time.Duration, 0, runs)
		for range runs {
			cmd := exec.Command(bin, "ingest", "--client", "claude")
			cmd.Env = []string{"REPOLENS_DATA_DIR=" + data, "HOME=" + dir}
			cmd.Stdin = strings.NewReader(c.payload)
			start := time.Now()
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			took = append(took, time.Since(start))
		}
		slices.Sort(took)
		p95 := took[runs*95/100]
		t.Logf("ingest %s: p50 %v p95 %v max %v", c.name, took[runs/2], p95, took[runs-1])
		if p95 > 20*time.Millisecond {
			t.Errorf("%s: p95 %v over 20ms", c.name, p95)
		}
		n, models := 0, 0
		agent.SpoolIn(data).Drain(time.Now(), func(r []agent.Record) error {
			for _, rec := range r {
				n++
				if rec.Event.Model == c.model {
					models++
				}
			}
			return nil
		})
		if n != runs || models != runs {
			t.Errorf("%s: spooled %d of %d, %d with model %q", c.name, n, runs, models, c.model)
		}
	}
}

func TestWatchWritesRootsForWatchedPaths(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "w"))
	if code := h.run(repo); code != 0 {
		t.Fatalf("watch: %d %s", code, h.stderr.String())
	}
	roots, err := agent.LoadRoots(filepath.Join(h.dataDir(), agent.RootsFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := roots.Match(resolve(repo)); !ok {
		t.Errorf("watched (unregistered) checkout missing from roots %+v", roots)
	}
}

func TestIngestCodexExecFixture(t *testing.T) {
	stream, err := os.ReadFile("../../internal/agent/testdata/codex-exec-readonly.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.stdin = string(stream)
	h.writeRoots(agent.Roots{{Path: "/work/repo"}})
	if code := h.run("ingest", "--client", "codex-exec", "--tee", "--cwd", "/work/repo"); code != 0 || h.stdout.String() != string(stream) {
		t.Fatalf("exit %d, tee passed %d of %d bytes", code, h.stdout.Len(), len(stream))
	}
	want := []agent.Kind{agent.KindSessionStart, agent.KindPrompt, agent.KindTool, agent.KindTool, agent.KindTool, agent.KindStop}
	recs := h.spooled()
	if len(recs) != len(want) {
		t.Fatalf("spooled %d records, want %d", len(recs), len(want))
	}
	for i, rec := range recs {
		if rec.Client != "codex-exec" || rec.Event.Kind != want[i] || rec.Event.Cwd != "/work/repo" {
			t.Errorf("record %d = %+v", i, rec)
		}
	}
}

// textStream answers every line with an event carrying response text.
type textStream struct{}

func (textStream) Line(_ []byte, recv time.Time) []agent.Event {
	return []agent.Event{{Provider: agent.Codex, SessionID: "t", TurnKey: "1", Kind: agent.KindStop, Response: "said", RecvAt: recv}}
}
func (textStream) End(time.Time) []agent.Event { return nil }

// A running exec pipeline follows roots.json: once agent text is turned
// off (or the repository removed) it stops spooling text (events) (S9).
func TestIngestCodexExecFollowsRootsChanges(t *testing.T) {
	original, recheck := newExecStream, rootsRecheck
	t.Cleanup(func() { newExecStream, rootsRecheck = original, recheck })
	newExecStream = func(string, agent.Options) agent.StreamParser { return textStream{} }
	rootsRecheck = 0
	dir := t.TempDir()
	rootsFile := filepath.Join(dir, agent.RootsFile)
	setRoots := func(roots agent.Roots, age time.Duration) {
		if err := agent.WriteRoots(rootsFile, roots); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(age)
		os.Chtimes(rootsFile, mt, mt)
	}
	setRoots(agent.Roots{{Path: "/w", AgentText: true}}, -time.Hour)
	in := ingestInput{client: "codex-exec", spool: agent.SpoolIn(dir), log: &ingestLog{}, rootsFile: rootsFile}
	in.loadRoots()
	spooled := func() []agent.Record {
		raw, _ := os.ReadFile(filepath.Join(agent.SpoolIn(dir).Dir, agent.SpoolFile))
		var recs []agent.Record
		for _, l := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			var r agent.Record
			if json.Unmarshal(l, &r) == nil {
				recs = append(recs, r)
			}
		}
		return recs
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() { in.execStream(pr, io.Discard, false, "/w"); close(done) }()
	wait := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); len(spooled()) < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("spool has %d records, want %d", len(spooled()), n)
			}
		}
	}
	fmt.Fprintln(pw, `{"n":1}`)
	wait(1)
	setRoots(agent.Roots{{Path: "/w"}}, 0) // agent-text off
	fmt.Fprintln(pw, `{"n":2}`)
	wait(2)
	setRoots(agent.Roots{{Path: "/other"}}, time.Hour) // repository removed
	fmt.Fprintln(pw, `{"n":3}`)
	pw.Close()
	<-done
	recs := spooled()
	if len(recs) != 2 || recs[0].Event.Response != "said" || recs[1].Event.Response != "" {
		t.Fatalf("spooled %+v, want text only before agent-text off, nothing after removal", recs)
	}
}

// An exec pipeline started in a checkout before it was monitored (a new
// linked worktree) keeps its events once roots.json lists the checkout
// (security review round 2 #6).
func TestIngestCodexExecAdmitsAfterRootsRefresh(t *testing.T) {
	original, recheck := newExecStream, rootsRecheck
	t.Cleanup(func() { newExecStream, rootsRecheck = original, recheck })
	newExecStream = func(string, agent.Options) agent.StreamParser { return textStream{} }
	rootsRecheck = 0
	dir := t.TempDir()
	rootsFile := filepath.Join(dir, agent.RootsFile)
	setRoots := func(roots agent.Roots, age time.Duration) {
		if err := agent.WriteRoots(rootsFile, roots); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(age)
		os.Chtimes(rootsFile, mt, mt)
	}
	setRoots(agent.Roots{{Path: "/other"}}, -time.Hour)
	in := ingestInput{client: "codex-exec", spool: agent.SpoolIn(dir), log: &ingestLog{}, rootsFile: rootsFile}
	in.loadRoots()
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() { in.execStream(pr, io.Discard, false, "/w"); close(done) }()
	fmt.Fprintln(pw, `{"n":1}`) // not monitored yet: dropped
	fmt.Fprint(pw, `{"n":`)     // returns once line 1 is handled
	setRoots(agent.Roots{{Path: "/other"}, {Path: "/w"}}, 0)
	fmt.Fprintln(pw, `2}`)
	fmt.Fprintln(pw, `{"n":3}`)
	pw.Close()
	<-done
	raw, _ := os.ReadFile(filepath.Join(agent.SpoolIn(dir).Dir, agent.SpoolFile))
	if n := len(bytes.Split(bytes.TrimSpace(raw), []byte("\n"))); len(raw) == 0 || n != 2 {
		t.Fatalf("spool %q, want the 2 events after the refresh", raw)
	}
}

// A hook reporting a checkout through a symlinked path is kept, spelled
// under the registered path (security review round 2 #6).
func TestIngestAdmitsSymlinkedCheckout(t *testing.T) {
	tmp := t.TempDir()
	real := filepath.Join(tmp, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(tmp, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Skip("no symlinks:", err)
	}
	h := newHarness(t)
	h.writeRoots(agent.Roots{{Path: real}})
	b, _ := json.Marshal(map[string]any{
		"session_id": "s1", "cwd": alias, "hook_event_name": "PostToolUse", "prompt_id": "p1",
		"tool_name": "Write", "tool_use_id": "u1", "tool_input": map[string]any{"file_path": filepath.Join(alias, "a.go"), "content": "x"},
	})
	h.stdin = string(b)
	h.run("ingest", "--client", "claude")
	recs := h.spooled()
	if len(recs) != 1 || recs[0].Event.Cwd != real || len(recs[0].Event.Paths) != 1 || recs[0].Event.Paths[0].Path != filepath.Join(real, "a.go") {
		t.Fatalf("spooled %+v", recs)
	}
}

// TestIngestClaudeStopModel: a Claude Stop records the model of the
// turn's last assistant message, read from the transcript's tail; the
// spooled record holds the model name and nothing else of the transcript.
func TestIngestClaudeStopModel(t *testing.T) {
	h := newHarness(t)
	h.writeRoots(agent.Roots{{Path: "/work/repo"}})
	transcript := filepath.Join(t.TempDir(), "s1.jsonl")
	lines := `{"type":"user","message":{"role":"user","content":"` + promptMarker + `"}}` + "\n" +
		`{"type":"assistant","isSidechain":false,"message":{"role":"assistant","model":"qwen3:32b","content":[{"type":"text","text":"` + promptMarker + `"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/work/repo", "hook_event_name": "Stop", "prompt_id": "p1",
		"transcript_path": transcript, "last_assistant_message": "x"})
	h.stdin = string(b)
	h.run("ingest", "--client", "claude")
	recs := h.spooled()
	if len(recs) != 1 || recs[0].Event.Model != "qwen3:32b" {
		t.Fatalf("spooled %+v", recs)
	}
	spool, _ := json.Marshal(recs)
	if strings.Contains(string(spool), promptMarker) || strings.Contains(string(spool), transcript) {
		t.Errorf("transcript content or path spooled: %s", spool)
	}
}
