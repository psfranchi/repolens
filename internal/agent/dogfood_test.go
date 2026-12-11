package agent

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// claudeBash builds a Claude PostToolUse payload for a Bash call.
func claudeBash(t *testing.T, input map[string]string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": "s", "cwd": "/work/repo", "prompt_id": "p",
		"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "t", "tool_input": input,
		"tool_response": map[string]any{"stdout": "secret output"}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// D5: a Bash call is summarised by Claude's description (redacted, at most
// MaxDescription runes), else by its command without a leading `cd <dir> &&`;
// paths under the session's cwd read relative. A git commit stays detectable
// whatever the summary says.
func TestClaudeBashSummary(t *testing.T) {
	long := ""
	for len(long) < 300 {
		long += "describe "
	}
	for _, c := range []struct {
		input  map[string]string
		want   string
		commit bool
	}{
		{map[string]string{"command": "cd /work/repo && go test ./internal/agent", "description": "Run agent tests"},
			"Run agent tests", false},
		{map[string]string{"command": "cd /work/repo && go test ./internal/agent"}, "go test ./internal/agent", false},
		{map[string]string{"command": `cd "/work/repo" && sed -n 1,5p /work/repo/cmd/x.go`}, "sed -n 1,5p cmd/x.go", false},
		{map[string]string{"command": "ls /work/repo /work/repository"}, "ls . /work/repository", false},
		{map[string]string{"command": "cd /work/repo && git add -A && git commit -m wip", "description": "Commit the fix"},
			"Commit the fix", true},
		{map[string]string{"command": "true", "description": "Use GITHUB_TOKEN=abc123 for /work/repo/x"},
			"Use GITHUB_TOKEN=[REDACTED] for x", false},
	} {
		e := ParseClaude(claudeBash(t, c.input), recv, Options{})
		if e.Summary != c.want || e.GitCommit != c.commit {
			t.Errorf("%v: summary %q commit %v, want %q %v", c.input, e.Summary, e.GitCommit, c.want, c.commit)
		}
	}
	e := ParseClaude(claudeBash(t, map[string]string{"command": "x", "description": long}), recv, Options{})
	if n := len([]rune(e.Summary)); n != MaxDescription {
		t.Errorf("long description kept %d runes, want %d", n, MaxDescription)
	}
}

// D5: the tracker counts a git commit by the parse-time flag, not the
// summary text (a description hides the command).
func TestTrackerGitCommitFlag(t *testing.T) {
	e := ParseClaude(claudeBash(t, map[string]string{"command": "git commit -m x", "description": "Commit"}), recv, Options{})
	tr := NewTracker()
	tr.Add([]Record{{Client: "claude", RecvNS: recv.UnixNano(), Event: e}})
	if w := tr.windows[TurnRef{Claude, "s", "p"}]; w == nil || !w.gitCommit {
		t.Fatalf("window %+v: git commit not seen", w)
	}
}

// D10: a real Codex 0.175 run (codex exec --json in a trusted project with
// hooks) gives the hooks' session_id the exec thread_id: one thread, whose
// turn the exec stream owns; hook tool calls land in it.
func TestCodexHooksAndExecShareThread(t *testing.T) {
	execLines := fixtureLines(t, "codex-exec-hooks-run.jsonl")
	stream := NewCodexExecStream("/work/repo", Options{})
	var recs []Record
	at := func(i int) time.Time { return recv.Add(time.Duration(i) * 100 * time.Millisecond) }
	n := 0
	for _, l := range execLines[:4] { // thread.started, two notices, turn.started
		for _, e := range stream.Line(l, at(n)) {
			recs = append(recs, NewRecord("codex-exec", e))
		}
		n++
	}
	for _, l := range fixtureLines(t, "codex-hooks.jsonl") {
		recs = append(recs, NewRecord("codex", ParseCodexHook(l, at(n), Options{})))
		n++
	}
	for _, l := range execLines[4:] {
		for _, e := range stream.Line(l, at(n)) {
			recs = append(recs, NewRecord("codex-exec", e))
		}
		n++
	}
	for _, e := range stream.End(at(n)) {
		recs = append(recs, NewRecord("codex-exec", e))
	}
	sessions := map[string]bool{}
	for _, r := range recs {
		// The capture's last line is a SessionEnd of another session id
		// that sent nothing else (the store drops such ends).
		if r.Event.SessionID != "" && r.Event.Kind != KindSessionEnd {
			sessions[r.Event.SessionID] = true
		}
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions %v, want the hook session_id to equal the exec thread_id", sessions)
	}
	tr := NewTracker()
	var tools []string
	for _, r := range tr.Normalize(recs) {
		if r.Client == "codex" && lifecycle[r.Event.Kind] && sessions[r.Event.SessionID] {
			t.Errorf("hook lifecycle event kept: %s", brief(r.Event))
		}
		if r.Event.Kind == KindTool {
			if r.Client == "codex" {
				t.Errorf("hook tool kept although the stream reports it: %s", brief(r.Event))
			}
			if !strings.Contains(r.Event.TurnKey, "#") {
				t.Errorf("tool outside the exec turn: %s", brief(r.Event))
			}
			tools = append(tools, r.Event.Tool)
		}
	}
	// Each call once: the two patches and the rm, from the stream.
	if !slices.Equal(tools, []string{"apply_patch", "apply_patch", "Bash"}) {
		t.Fatalf("tool calls %q", tools)
	}
}

// The directories a Bash call works in come from the raw command, before
// the summary drops its leading cd or a description replaces it.
func TestClaudeBashDirs(t *testing.T) {
	e := ParseClaude(claudeBash(t, map[string]string{
		"command":     "git worktree add ../repo.feat -b feat && cd ../repo.feat && sed -i s/a/b/ README.md",
		"description": "Create the worktree and edit"}), recv, Options{})
	if !reflect.DeepEqual(e.Dirs, []string{"/work/repo.feat"}) ||
		!reflect.DeepEqual(e.NewWorktrees, []WorktreeAdd{{Path: "/work/repo.feat", From: "/work/repo"}}) {
		t.Errorf("dirs %q worktrees %+v", e.Dirs, e.NewWorktrees)
	}
	if e.Summary != "Create the worktree and edit" {
		t.Errorf("summary %q", e.Summary)
	}
}
