package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Codex hooks name the model on every event but SessionEnd (common field
// `model`, real 0.175 capture); real Claude Code 2.1.341 `claude -p` hooks name none.
func TestHookModelFromFixtures(t *testing.T) {
	recv := time.Unix(1000, 0)
	n := 0
	for _, line := range fixtureLines(t, "codex-hooks.jsonl") {
		ev := ParseCodexHook(line, recv, Options{})
		if ev.Kind == KindUnknown {
			continue
		}
		n++
		if want := "gpt-6.2-sol"; ev.Model != want && !(ev.Kind == KindSessionEnd && ev.Model == "") {
			t.Errorf("codex %s: model %q", ev.Name, ev.Model)
		}
	}
	if n == 0 {
		t.Fatal("no codex events")
	}
	for _, name := range []string{"claude-session.jsonl", "claude-tools.jsonl"} {
		for _, line := range fixtureLines(t, name) {
			if ev := ParseClaude(line, recv, Options{}); ev.Model != "" {
				t.Errorf("%s %s: model %q from a payload that names none", name, ev.Name, ev.Model)
			}
		}
	}
}

// An interactive Claude Code SessionStart (docs shape) names the model;
// a context marker is cut and an invalid name dropped.
func TestClaudeSessionStartModel(t *testing.T) {
	recv := time.Unix(1000, 0)
	for raw, want := range map[string]string{
		`{"session_id":"s","cwd":"/work/repo","hook_event_name":"SessionStart","source":"startup","model":"claude-sonnet-4-5-20250929"}`: "claude-sonnet-4-5-20250929",
		`{"session_id":"s","cwd":"/work/repo","hook_event_name":"SessionStart","source":"startup","model":"claude-opus-4-6[1m]"}`:        "claude-opus-4-6",
		`{"session_id":"s","cwd":"/work/repo","hook_event_name":"SessionStart","source":"startup","model":"qwen3:32b"}`:                  "qwen3:32b",
		`{"session_id":"s","cwd":"/work/repo","hook_event_name":"SessionStart","source":"startup","model":"bad model; rm"}`:              "",
		`{"session_id":"s","cwd":"/work/repo","hook_event_name":"SessionStart","source":"startup","model":{"id":"x"}}`:                   "",
	} {
		if ev := ParseClaude([]byte(raw), recv, Options{}); ev.Model != want || ev.Kind != KindSessionStart {
			t.Errorf("%s: model %q kind %s, want %q", raw, ev.Model, ev.Kind, want)
		}
	}
}

func copyFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "0e2341cf.jsonl")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The transcript's last main-agent assistant message names the turn's
// model: after a /model switch, past a subagent's and a <synthetic> one.
func TestTranscriptModel(t *testing.T) {
	p := copyFixture(t, "claude-transcript.jsonl")
	if got := TranscriptModel(p); got != "claude-opus-4-6" {
		t.Errorf("model %q, want claude-opus-4-6", got)
	}
	stop := `{"session_id":"s","transcript_path":` + quote(p) + `,"cwd":"/work/repo","prompt_id":"p","hook_event_name":"Stop"}`
	if got := ClaudeStopModel([]byte(stop)); got != "claude-opus-4-6" {
		t.Errorf("stop model %q", got)
	}
	for name, raw := range map[string]string{
		"not a stop":    `{"session_id":"s","transcript_path":` + quote(p) + `,"hook_event_name":"PostToolUse"}`,
		"subagent stop": `{"session_id":"s","transcript_path":` + quote(p) + `,"hook_event_name":"Stop","agent_id":"a1"}`,
		"relative":      `{"session_id":"s","transcript_path":"~/.claude/projects/x/s.jsonl","hook_event_name":"Stop"}`,
		"not jsonl":     `{"session_id":"s","transcript_path":` + quote(filepath.Dir(p)) + `,"hook_event_name":"Stop"}`,
		"missing":       `{"session_id":"s","transcript_path":"/nonexistent/s.jsonl","hook_event_name":"Stop"}`,
		"unreadable":    `not json`,
	} {
		if got := ClaudeStopModel([]byte(raw)); got != "" {
			t.Errorf("%s: model %q", name, got)
		}
	}
}

// Only the tail is read: a model named only before the last 256 KiB is
// not seen, and a line cut by the window is skipped.
func TestTranscriptModelReadsTailOnly(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	head := `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","model":"claude-old-1"}}` + "\n"
	filler := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("x", 1000) + `"}}` + "\n"
	body := head + strings.Repeat(filler, 300) // ≈ 300 KiB
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := TranscriptModel(p); got != "" {
		t.Errorf("read past the tail: %q", got)
	}
	tail := `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","model":"qwen3:32b"}}` + "\n"
	if err := os.WriteFile(p, []byte(body+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := TranscriptModel(p); got != "qwen3:32b" {
		t.Errorf("model %q, want qwen3:32b", got)
	}
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"` }
