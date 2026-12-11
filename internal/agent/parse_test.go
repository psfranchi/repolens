package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/snapshot"
)

var recv = time.Date(2026, 12, 10, 14, 20, 0, 0, time.UTC)

func fixtureLines(t *testing.T, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// brief is a one-line description of an event for table comparisons.
func brief(e Event) string {
	var b strings.Builder
	b.WriteString(string(e.Kind))
	for _, s := range []string{e.Tool, string(e.Status), e.Summary} {
		if s != "" {
			b.WriteString(" " + s)
		}
	}
	for _, p := range e.Paths {
		fmt.Fprintf(&b, " %s:%s", p.Op, p.Path)
		if p.From != "" {
			b.WriteString("<" + p.From)
		}
		if p.Excluded {
			b.WriteString("(excluded)")
		}
	}
	if e.AgentID != "" {
		b.WriteString(" @" + e.AgentID)
	}
	if e.Continuation {
		b.WriteString(" continuation")
	}
	if len(e.Background) > 0 {
		b.WriteString(" bg=" + strings.Join(e.Background, ","))
	}
	return b.String()
}

func parseAll(t *testing.T, name string, parse func([]byte, time.Time, Options) Event, opt Options) []Event {
	var out []Event
	for _, l := range fixtureLines(t, name) {
		out = append(out, parse(l, recv, opt))
	}
	return out
}

func wantBriefs(t *testing.T, got []Event, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d", len(got), len(want))
	}
	for i := range want {
		if b := brief(got[i]); b != want[i] {
			t.Errorf("event %d (%s) = %q, want %q", i, got[i].Name, b, want[i])
		}
	}
}

func TestParseClaudeSession(t *testing.T) {
	evs := parseAll(t, "claude-session.jsonl", ParseClaude, Options{})
	wantBriefs(t, evs, []string{
		"session_start",
		"prompt",
		"unknown", // PreToolUse: not used
		"tool Write completed add:/work/repo/hello.txt",
		"unknown",
		"tool Bash completed Delete hello.txt from the repo directory", // shell delete: a command, never a path
		"unknown",
		"subagent_start @ac2e227cc077858e0",
		"tool Agent completed Run ls and return output",
		"unknown @ac2e227cc077858e0",
		"tool Bash completed List files in current directory @ac2e227cc077858e0",
		"stop completed bg=ac2e227cc077858e0",
		"subagent_stop completed @ac2e227cc077858e0",
		"prompt continuation",
		"stop completed",
		"session_end other",
	})
	first := evs[1].TurnKey
	if first == "" || evs[11].TurnKey != first || evs[10].TurnKey != first {
		t.Errorf("turn keys: prompt %q, subagent tool %q, stop %q; want the same prompt_id", first, evs[10].TurnKey, evs[11].TurnKey)
	}
	if evs[13].TurnKey == first {
		t.Error("task-notification prompt should carry its own prompt_id")
	}
	for i, e := range evs {
		if e.Provider != Claude || e.SessionID != "0e2341cf-2326-42f6-96c8-8110492d946b" || e.Cwd != "/work/repo" || !e.RecvAt.Equal(recv) {
			t.Errorf("event %d: provider %q session %q cwd %q recv %v", i, e.Provider, e.SessionID, e.Cwd, e.RecvAt)
		}
		if e.Prompt != "" || e.Response != "" {
			t.Errorf("event %d kept text without Options.Text", i)
		}
	}
	if evs[5].Duration != 370 || !evs[5].Start().Equal(recv.Add(-370*time.Millisecond)) {
		t.Errorf("Bash duration %d start %v", evs[5].Duration, evs[5].Start())
	}
}

func TestParseClaudeTools(t *testing.T) {
	evs := parseAll(t, "claude-tools.jsonl", ParseClaude, Options{})
	wantBriefs(t, evs, []string{
		"session_start",
		"prompt",
		"tool Read completed", // reads change nothing
		"tool Edit completed update:/work/repo/a.txt",
		"tool Bash failed Run false command",
		"tool Read failed File does not exist. Note: your current working directory is /work/repo.",
		"stop completed",
		"session_end other",
		"session_start",
		"prompt",
		"tool Read completed",
		"tool ToolSearch completed",
		"tool NotebookEdit completed update:/work/repo/nb.ipynb",
		"stop completed",
		"session_end other",
		"stop_failure failed model_not_found",
	})
}

func TestParseClaudeText(t *testing.T) {
	evs := parseAll(t, "claude-session.jsonl", ParseClaude, Options{Text: true})
	if evs[1].Prompt == "" || evs[11].Response != "done" {
		t.Errorf("text on: prompt %q response %q", evs[1].Prompt, evs[11].Response)
	}
	if evs[13].Prompt != "" {
		t.Errorf("task-notification kept as prompt text: %q", evs[13].Prompt)
	}
}

// The Agent tool's response names the background subagent it launched;
// only subagent tasks count as background work a turn waits for.
func TestParseClaudeBackgroundLaunch(t *testing.T) {
	evs := parseAll(t, "claude-session.jsonl", ParseClaude, Options{})
	if evs[8].Tool != "Agent" || evs[8].Launched != "ac2e227cc077858e0" {
		t.Errorf("Agent launch: tool %q launched %q", evs[8].Tool, evs[8].Launched)
	}
	raw := `{"session_id":"s","prompt_id":"p","hook_event_name":"Stop","background_tasks":[` +
		`{"id":"ag1","type":"subagent","status":"running"},{"id":"b5x","type":"local_bash","status":"running"},` +
		`{"id":"ag2","status":"running"},{"id":"ag3","type":"subagent","status":"completed"}]}`
	if got := ParseClaude([]byte(raw), t0, Options{}).Background; !reflect.DeepEqual(got, []string{"ag1", "ag2"}) {
		t.Errorf("background %v, want the running subagents", got)
	}
}

// TestParseDropsContents: no file content, edit strings, outputs or
// transcript paths survive parsing.
func TestParseDropsContents(t *testing.T) {
	for _, tc := range []struct {
		file  string
		parse func([]byte, time.Time, Options) Event
		bad   []string
	}{
		{"claude-session.jsonl", ParseClaude, []string{`"hi"`, "seed.txt", "transcript", "outputFile", "originalFile"}},
		{"claude-tools.jsonl", ParseClaude, []string{"line2", "LINE1", "x = 1", "y = 2", "structuredPatch", "transcript"}},
		{"codex-hooks.jsonl", ParseCodexHook, []string{"+hi", "+hello", "Wall time", "Success.", "transcript", "token_usage"}},
	} {
		for i, e := range parseAll(t, tc.file, tc.parse, Options{}) {
			b, _ := json.Marshal(e)
			for _, s := range tc.bad {
				if strings.Contains(string(b), s) {
					t.Errorf("%s event %d keeps %q: %s", tc.file, i, s, b)
				}
			}
		}
	}
}

// TestParseCodexHook: a real Codex 0.175 hook capture (codex exec in a
// trusted project): apply_patch add + update with paths relative to cwd,
// `rm` through Bash, tool_response a string starting "Exit code: N",
// Pre* and model-request events unused, SessionEnd fired twice.
func TestParseCodexHook(t *testing.T) {
	evs := parseAll(t, "codex-hooks.jsonl", ParseCodexHook, Options{})
	wantBriefs(t, evs, []string{
		"session_start",
		"prompt",
		"unknown", "unknown", "unknown", // PreModelRequest, PreToolUse, PostModelRequest
		"tool apply_patch completed add:/work/repo/hello.txt",
		"unknown", "unknown", "unknown",
		"tool apply_patch completed update:/work/repo/hello.txt",
		"unknown", "unknown", "unknown",
		"tool Bash completed rm hello.txt",
		"unknown", "unknown",
		"stop completed",
		"session_end other",
		"session_end other",
	})
	if evs[1].TurnKey == "" || evs[5].TurnKey != evs[1].TurnKey || evs[16].TurnKey != evs[1].TurnKey || evs[0].TurnKey != "" {
		t.Errorf("turn keys %q %q %q", evs[0].TurnKey, evs[1].TurnKey, evs[16].TurnKey)
	}
	if evs[5].ExitCode == nil || *evs[5].ExitCode != 0 || evs[13].ExitCode != nil {
		t.Errorf("exit codes %v %v", evs[5].ExitCode, evs[13].ExitCode)
	}
	for _, e := range evs {
		if e.Provider != Codex || e.Prompt != "" || e.Response != "" {
			t.Errorf("%s: provider %q text %q/%q", e.Name, e.Provider, e.Prompt, e.Response)
		}
	}
}

// Shapes from the Codex docs the real capture did not exercise: an argv
// command, a failing "Exit code: N" (and the documented exit_code object),
// a rename, subagents, an interrupt. Outputs and secrets never survive.
func TestParseCodexHookDocShapes(t *testing.T) {
	const head = `"session_id": "s", "cwd": "/work/repo", "turn_id": "t1", `
	patch := `*** Begin Patch\n*** Update File: old.go\n*** Move to: new.go\n*** Delete File: notes.txt\n*** End Patch\n`
	lines := []string{
		`{` + head + `"hook_event_name": "PostToolUse", "tool_name": "apply_patch", "tool_use_id": "c1", "tool_input": {"command": "` + patch + `"}, "tool_response": "Exit code: 0\nOutput:\nsecret output"}`,
		`{` + head + `"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "c2", "tool_input": {"command": ["bash", "-lc", "cd /work/repo && GITHUB_TOKEN=not-a-real-value git commit -m x"]}, "tool_response": "Exit code: 1\nWall time: 0 seconds\nOutput:\nsecret output"}`,
		`{` + head + `"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "c3", "tool_input": {"command": "false"}, "tool_response": {"exit_code": 2, "output": "secret output"}}`,
		`{` + head + `"hook_event_name": "SubagentStart", "agent_id": "agent-1", "agent_type": "worker"}`,
		`{` + head + `"hook_event_name": "SubagentStop", "agent_id": "agent-1", "agent_type": "worker", "last_assistant_message": "ok"}`,
		`{` + head + `"hook_event_name": "Interrupt"}`,
	}
	var got []string
	for i, l := range lines {
		e := ParseCodexHook([]byte(l), recv, Options{Policy: snapshot.Policy{Exclude: []string{"notes.txt"}}})
		got = append(got, brief(e))
		b, _ := json.Marshal(e)
		for _, bad := range []string{"secret output", "not-a-real-value"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("line %d keeps %q", i, bad)
			}
		}
		if i == 1 && (e.ExitCode == nil || *e.ExitCode != 1 || !e.GitCommit) {
			t.Errorf("failing commit: exit %v git commit %v", e.ExitCode, e.GitCommit)
		}
	}
	want := []string{
		"tool apply_patch completed rename:/work/repo/new.go</work/repo/old.go delete:/work/repo/notes.txt(excluded)",
		"tool Bash failed bash -lc cd . && GITHUB_TOKEN=[REDACTED] git commit -m x",
		"tool Bash failed false",
		"subagent_start @agent-1",
		"subagent_stop completed @agent-1",
		"interrupt interrupted",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseMalformed(t *testing.T) {
	for name, parse := range map[string]func([]byte, time.Time, Options) Event{"claude": ParseClaude, "codex": ParseCodexHook} {
		for i, l := range fixtureLines(t, "malformed.jsonl") {
			e := parse(l, recv, Options{Text: true})
			// Line 4 has a session and a usable event: a tool with nothing readable.
			if i == 4 {
				if e.Kind != KindTool || len(e.Paths) != 0 {
					t.Errorf("%s line %d: %s", name, i, brief(e))
				}
				continue
			}
			if i == 7 { // Stop with unreadable background_tasks: still a stop
				if brief(e) != "stop completed" {
					t.Errorf("%s line %d: %s", name, i, brief(e))
				}
				continue
			}
			if e.Kind != KindUnknown || !e.RecvAt.Equal(recv) {
				t.Errorf("%s line %d: kind %q recv %v, want unknown", name, i, e.Kind, e.RecvAt)
			}
		}
	}
}

// Prompts Claude Code submits itself (a background subagent's
// <task-notification>, another session's hand-back message) are
// continuations: never user text, even with agent text on.
func TestParseClaudeAgentMadePrompts(t *testing.T) {
	for _, c := range []struct {
		prompt string
		cont   bool
	}{
		{"<task-notification>\n<task-id>a1</task-id>", true},
		{"  <task-notification>x", true},
		{"Another Claude session sent a message:\n<agent-message from=\"a89662e5f770fe998\">\n[Subagent hand-back] done", true},
		{"Another Claude session sent a message: hi", false}, // no agent-message envelope
		{"please read <task-notification> docs", false},
		{"fix the bug", false},
	} {
		raw, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": "s1", "prompt_id": "p1", "prompt": c.prompt, "cwd": "/tmp"})
		e := ParseClaude(raw, recv, Options{Text: true})
		if e.Continuation != c.cont || (c.cont && e.Prompt != "") {
			t.Errorf("%q: continuation %v prompt %q", c.prompt, e.Continuation, e.Prompt)
		}
	}
}
