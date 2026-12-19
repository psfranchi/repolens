package agent

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/snapshot"
)

func TestCodexExecFixtures(t *testing.T) {
	recv := time.Unix(100, 0)
	eof := recv.Add(time.Second)
	bash := func(id, command string, code int) Event {
		status := StatusCompleted
		if code != 0 {
			status = StatusFailed
		}
		return Event{Kind: KindTool, Name: "item.completed", Tool: "Bash", ToolUseID: id,
			Summary: command, ExitCode: &code, Status: status}
	}
	// gitPlain marks a command's plain git operation.
	gitPlain := func(e Event, verb string) Event {
		e.GitOp = model.GitOp{Verb: verb, Class: model.GitPlain}
		return e
	}
	stop := Event{Kind: KindStop, Name: "turn.completed", Status: StatusCompleted}
	for _, tc := range []struct {
		name, session string
		events        []Event
	}{
		{"readonly", "01a26146-cf1c-7a43-af62-b273918c6f33", []Event{
			gitPlain(bash("item_1", "/usr/bin/zsh -lc 'git log --oneline'", 0), "log"),
			gitPlain(bash("item_2", "/usr/bin/zsh -lc 'GIT_OPTIONAL_LOCKS=0 git status'", 0), "status"),
			bash("item_3", "/usr/bin/zsh -lc 'cat calc.go'", 0),
			stop,
		}},
		{"write", "01a2615a-f2c1-7941-875d-db98b22204fb", []Event{
			gitPlain(bash("item_1", `/usr/bin/zsh -lc "git status --short && rg --files -g 'AGENTS.md' -g '*.go' -g 'go.mod' -g 'notes.txt' && cat calc.go"`, 0), "status"),
			{Kind: KindTool, Name: "item.completed", Tool: "apply_patch", ToolUseID: "item_2", Status: StatusCompleted, Paths: []PathChange{
				{Path: "/work/repo/calc.go", Op: OpUpdate},
				{Path: "/work/repo/calc_test.go", Op: OpAdd},
			}},
			bash("item_3", "/usr/bin/zsh -lc 'rm -- notes.txt'", 0),
			gitPlain(bash("item_4", "/usr/bin/zsh -lc 'git status --short && git diff --check'", 0), "status"),
			bash("item_5", "/usr/bin/zsh -lc false", 1),
			bash("item_6", "/usr/bin/zsh -lc 'go test calc.go calc_test.go'", 1),
			bash("item_7", "/usr/bin/bash -lc 'command -v go; ls /usr/local/go/bin/go /snap/go/current/bin/go /usr/lib/go*/bin/go 2>/dev/null'", 2),
			bash("item_8", "/usr/bin/zsh -lc 'GOTOOLCHAIN=local GOENV=off GOCACHE=$(mktemp -d) /snap/go/current/bin/go test calc.go calc_test.go'", 0),
			stop,
		}},
		{"interrupted", "01a2615b-5244-7a12-a1d4-5707b5a990dc", []Event{
			// Unfinished at EOF: interrupted, at its own start time (C1).
			{Kind: KindTool, Name: "item.started", Tool: "Bash", ToolUseID: "item_1",
				Summary: "/usr/bin/zsh -c 'sleep 60'", Status: StatusInterrupted},
			{Kind: KindInterrupt, Status: StatusInterrupted, RecvAt: eof},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.Open("testdata/codex-exec-" + tc.name + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			p := NewCodexExecStream("/work/repo", Options{})
			var got []Event
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				got = append(got, p.Line(sc.Bytes(), recv)...)
			}
			if err := sc.Err(); err != nil {
				t.Fatal(err)
			}
			got = append(got, p.End(eof)...)
			want := append([]Event{
				{Kind: KindSessionStart, Name: "thread.started"},
				{Kind: KindPrompt, Name: "turn.started"},
			}, tc.events...)
			if len(got) != len(want) {
				t.Fatalf("got %d events, want %d: %+v", len(got), len(want), got)
			}
			for i := range want {
				ev := &want[i]
				ev.Provider, ev.SessionID, ev.Cwd = Codex, tc.session, "/work/repo"
				if i > 0 {
					ev.TurnKey = tc.session + "#" + strconv.FormatInt(recv.UnixNano(), 36) + "#1"
				}
				if ev.RecvAt.IsZero() {
					ev.RecvAt = recv
				}
				if !reflect.DeepEqual(got[i], *ev) {
					actual, _ := json.Marshal(got[i])
					expected, _ := json.Marshal(ev)
					t.Errorf("event %d\n got %s\nwant %s", i, actual, expected)
				}
			}
			if again := p.End(eof); len(again) != 0 {
				t.Errorf("repeated EOF emitted %+v", again)
			}
		})
	}
}

func TestCodexExecInvalidAndDuplicateItems(t *testing.T) {
	p := NewCodexExecStream("/repo", Options{})
	recv := time.Unix(100, 0)
	p.Line([]byte(`{"type":"thread.started","thread_id":"t"}`), recv)
	p.Line([]byte(`{"type":"turn.started"}`), recv)
	for _, tc := range []struct {
		line string
		kind Kind
	}{
		{`{"type":`, KindUnknown},
		{`{"type":"novel.event"}`, KindUnknown},
		{`{"type":"item.completed","item":{"id":"unsupported","type":"novel_item"}}`, KindUnknown},
		{`{"type":"item.completed","item":{"id":"orphan","type":"command_execution"}}`, KindUnknown},
		{`{"type":"item.completed","item":{"id":"orphan","type":"command_execution"}}`, ""},
		{`{"type":"item.started","item":{"id":"cmd","type":"command_execution"}}`, ""},
		{`{"type":"item.completed","item":{"id":"cmd","type":"command_execution","exit_code":0}}`, KindTool},
		{`{"type":"item.completed","item":{"id":"cmd","type":"command_execution","exit_code":0}}`, ""},
	} {
		got := p.Line([]byte(tc.line), recv)
		if tc.kind == "" {
			if len(got) != 0 {
				t.Errorf("%s emitted %+v", tc.line, got)
			}
		} else if len(got) != 1 || got[0].Kind != tc.kind {
			t.Errorf("%s emitted %+v, want %s", tc.line, got, tc.kind)
		}
	}
}

func TestCodexExecFailureAndPrivacy(t *testing.T) {
	const marker = "UNIQUE-CODEX-OUTPUT-cd2d43"
	for _, tc := range []struct {
		terminal string
		text     bool
		response string
	}{
		{"turn.failed", true, "Bearer [REDACTED]"},
		{"error", false, ""},
	} {
		t.Run(tc.terminal, func(t *testing.T) {
			p := NewCodexExecStream("/repo", Options{Text: tc.text, Policy: snapshot.Policy{Exclude: []string{"*.pem"}}})
			recv := time.Unix(100, 0)
			var events []Event
			for _, line := range []string{
				`{"type":"thread.started","thread_id":"t"}`,
				`{"type":"turn.started"}`,
				`{"type":"item.started","item":{"id":"a","type":"command_execution","aggregated_output":"` + marker + `"}}`,
				`{"type":"item.completed","item":{"id":"a","type":"command_execution","command":"  TOKEN=example   false","status":"failed","exit_code":0,"aggregated_output":"` + marker + `"}}`,
				`{"type":"item.started","item":{"id":"b","type":"command_execution"}}`,
				`{"type":"item.completed","item":{"id":"b","type":"command_execution","status":"completed","exit_code":3,"stdout":"` + marker + `"}}`,
				`{"type":"item.started","item":{"id":"c","type":"file_change"}}`,
				`{"type":"item.completed","item":{"id":"c","type":"file_change","status":"failed","changes":[{"path":"/repo/./key.pem","kind":"delete","patch":"` + marker + `","content":"` + marker + `"}]}}`,
				`{"type":"item.completed","item":{"id":"msg","type":"agent_message","text":"Bearer example"}}`,
				`{"type":"` + tc.terminal + `"}`,
				`{"type":"turn.started"}`,
				`{"type":"turn.completed"}`,
			} {
				events = append(events, p.Line([]byte(line), recv)...)
			}
			events = append(events, p.End(recv)...)
			if len(events) != 8 {
				t.Fatalf("got %+v, want 8 events", events)
			}
			if events[2].Summary != "TOKEN=[REDACTED] false" || events[2].Status != StatusFailed || events[3].Status != StatusFailed {
				t.Errorf("command events = %+v", events[2:4])
			}
			wantPath := []PathChange{{Path: "/repo/./key.pem", Op: OpDelete, Excluded: true}}
			if events[4].Status != StatusFailed || !reflect.DeepEqual(events[4].Paths, wantPath) {
				t.Errorf("patch event = %+v", events[4])
			}
			if stop := events[5]; stop.Kind != KindStopFailure || stop.Status != StatusFailed || stop.Response != tc.response {
				t.Errorf("failed stop = %+v", stop)
			}
			if events[6].TurnKey != "t#"+strconv.FormatInt(recv.UnixNano(), 36)+"#2" || events[7].Response != "" {
				t.Errorf("second turn = %+v", events[6:])
			}
			raw, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), marker) {
				t.Error("tool output or file contents survived event parsing")
			}
		})
	}
}

// A finished item's duration runs from its start line, so the tracker
// knows when the command really started.
func TestCodexExecItemDuration(t *testing.T) {
	p := NewCodexExecStream("/repo", Options{})
	recv := time.Unix(100, 0)
	p.Line([]byte(`{"type":"thread.started","thread_id":"t"}`), recv)
	p.Line([]byte(`{"type":"turn.started"}`), recv)
	p.Line([]byte(`{"type":"item.started","item":{"id":"cmd","type":"command_execution"}}`), recv)
	got := p.Line([]byte(`{"type":"item.completed","item":{"id":"cmd","type":"command_execution","exit_code":0}}`), recv.Add(1500*time.Millisecond))
	if len(got) != 1 || got[0].Duration != 1500 || !got[0].Start().Equal(recv) {
		t.Fatalf("got %+v, want a 1500 ms call started at %v", got, recv)
	}
}

// Each exec invocation numbers its turns in its own namespace: resuming a
// thread never reuses an earlier invocation's turn keys (S5).
func TestCodexExecTurnNamespacePerInvocation(t *testing.T) {
	keys := map[string]bool{}
	for i, start := range []time.Time{time.Unix(100, 0), time.Unix(200, 0)} {
		p := NewCodexExecStream("/repo", Options{})
		p.Line([]byte(`{"type":"thread.started","thread_id":"thr"}`), start)
		got := p.Line([]byte(`{"type":"turn.started"}`), start)
		if len(got) != 1 || !strings.HasPrefix(got[0].TurnKey, "thr#") || !strings.HasSuffix(got[0].TurnKey, "#1") {
			t.Fatalf("invocation %d: turn %+v, want thr#<invocation>#1", i, got)
		}
		keys[got[0].TurnKey] = true
	}
	if len(keys) != 2 {
		t.Fatalf("resumed thread reused a turn key: %v", keys)
	}
}

// TestCodexExecShellDirs: an exec stream's shell commands record their
// directories like the hooks' (review v0.1.2 #9).
func TestCodexExecShellDirs(t *testing.T) {
	p := NewCodexExecStream("/repo", Options{})
	p.Line([]byte(`{"type":"thread.started","thread_id":"t"}`), recv)
	p.Line([]byte(`{"type":"turn.started"}`), recv)
	cmd := `{"id":"c","type":"command_execution","command":"bash -lc 'cd ../repo.wt && git worktree add ../x'"`
	p.Line([]byte(`{"type":"item.started","item":`+cmd+`}}`), recv)
	evs := p.Line([]byte(`{"type":"item.completed","item":`+cmd+`,"exit_code":0}}`), recv)
	if len(evs) != 1 {
		t.Fatalf("emitted %+v", evs)
	}
	e := evs[0]
	if !reflect.DeepEqual(e.Dirs, []string{"/repo.wt"}) || !reflect.DeepEqual(e.NewWorktrees, []WorktreeAdd{{Path: "/x", From: "/repo.wt"}}) {
		t.Errorf("dirs %q, worktrees %+v", e.Dirs, e.NewWorktrees)
	}
}
