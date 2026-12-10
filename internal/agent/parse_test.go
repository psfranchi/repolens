package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
		"tool Bash completed rm hello.txt", // shell delete: a command, never a path
		"unknown",
		"subagent_start @ac2e227cc077858e0",
		"tool Agent completed",
		"unknown @ac2e227cc077858e0",
		"tool Bash completed ls @ac2e227cc077858e0",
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
		"tool Bash failed false",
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
		{"codex-hooks.synthetic.jsonl", ParseCodexHook, []string{"return a", "+hi", "secret output", "not-a-real-value", "transcript"}},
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

func TestParseCodexHookSynthetic(t *testing.T) {
	evs := parseAll(t, "codex-hooks.synthetic.jsonl", ParseCodexHook, Options{Policy: snapshot.Policy{Exclude: []string{"notes.txt"}}})
	wantBriefs(t, evs, []string{
		"session_start",
		"prompt",
		"tool apply_patch completed add:/work/repo/hello.txt update:/work/repo/src/calc.go rename:/work/repo/new.go</work/repo/old.go delete:/work/repo/notes.txt(excluded)",
		"tool Bash failed bash -lc rm notes.txt && GITHUB_TOKEN=[REDACTED] git push",
		"subagent_start @agent-1",
		"subagent_stop completed @agent-1",
		"stop completed",
		"interrupt interrupted",
		"session_end other",
	})
	if evs[1].TurnKey == "" || evs[6].TurnKey != evs[1].TurnKey || evs[0].TurnKey != "" {
		t.Errorf("turn keys %q %q %q", evs[0].TurnKey, evs[1].TurnKey, evs[6].TurnKey)
	}
	if evs[3].ExitCode == nil || *evs[3].ExitCode != 1 {
		t.Errorf("exit code %v", evs[3].ExitCode)
	}
	for _, e := range evs {
		if e.Provider != Codex || e.Prompt != "" || e.Response != "" {
			t.Errorf("%s: provider %q text %q/%q", e.Name, e.Provider, e.Prompt, e.Response)
		}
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
