package hookcfg

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "update hook config goldens")

func TestEntries(t *testing.T) {
	for _, tc := range []struct {
		client Client
		events []string
	}{
		{Claude, []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "SubagentStart", "SubagentStop", "Stop", "StopFailure", "SessionEnd", "Interrupt"}},
		{Codex, []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "SubagentStart", "SubagentStop", "Stop", "Interrupt", "SessionEnd"}},
	} {
		t.Run(string(tc.client), func(t *testing.T) {
			entries := Entries(tc.client, "/opt/it's here/repolens", "/a b/my'db")
			if len(entries) != len(tc.events) {
				t.Fatalf("got %d entries, want %d", len(entries), len(tc.events))
			}
			for i, event := range tc.events {
				want := Entry{Event: event, Timeout: 5, Async: tc.client == Claude && event != "Interrupt",
					Command: `'/opt/it'\''s here/repolens' ingest --client ` + string(tc.client) + ` --db '/a b/my'\''db' || true`}
				if event == "Interrupt" || (tc.client == Codex && event == "SessionEnd") {
					want.Timeout = 2
				}
				if tc.client == Claude && (event == "PostToolUse" || event == "PostToolUseFailure") {
					want.Matcher = "*"
				}
				if entries[i] != want {
					t.Errorf("entry %d = %+v, want %+v", i, entries[i], want)
				}
			}
			if command := Entries(tc.client, "repolens", "")[0].Command; command != "'repolens' ingest --client "+string(tc.client)+" || true" {
				t.Errorf("command without DB = %q", command)
			}
		})
	}
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMergeGolden(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, input string
		client               Client
	}{
		{name: "claude-project-settings", fixture: "claude-project-settings.json", client: Claude},
		{name: "codex-project-hooks", fixture: "codex-project-hooks.json", client: Codex},
		{name: "codex-user-hooks", fixture: "codex-user-hooks.json", client: Codex},
		{name: "empty", input: " \n\t", client: Claude},
		{name: "empty-object", input: "{}", client: Codex},
		{name: "unknown", fixture: "unknown.json", client: Claude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := []byte(tc.input)
			if tc.fixture != "" {
				input = readFile(t, tc.fixture)
			}
			entries := Entries(tc.client, "/opt/Repo Lens/repolens", "/tmp/Repo Lens/history.db")
			merged, changed, err := Merge(input, tc.client, entries)
			if err != nil || !changed {
				t.Fatalf("Merge changed=%v err=%v", changed, err)
			}
			name := tc.name + ".merged.golden"
			if *update {
				if err := os.WriteFile(filepath.Join("testdata", name), merged, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(merged, readFile(t, name)) {
				t.Errorf("merged config differs from %s", name)
			}
			originalRoot, originalHooks, err := parse(input)
			if err != nil {
				t.Fatal(err)
			}
			mergedRoot, mergedHooks, err := parse(merged)
			if err != nil {
				t.Fatal(err)
			}
			for i, field := range *originalRoot {
				if (*mergedRoot)[i].key != field.key ||
					(field.key != "hooks" && !reflect.DeepEqual((*mergedRoot)[i], field)) {
					t.Errorf("root member %q changed or moved", field.key)
				}
			}
			if originalHooks != nil {
				for i, field := range *originalHooks {
					if (*mergedHooks)[i].key != field.key {
						t.Errorf("event %q moved", field.key)
					}
					groups := field.value.([]any)
					got := mergedHooks.get(field.key).([]any)
					if len(got) < len(groups) || !reflect.DeepEqual(got[:len(groups)], groups) {
						t.Errorf("pre-existing groups for %s changed or moved", field.key)
					}
				}
			}
			again, changed, err := Merge(merged, tc.client, entries)
			if err != nil || changed || !bytes.Equal(again, merged) {
				t.Errorf("second Merge changed=%v err=%v", changed, err)
			}
			removed, changed, err := Remove(merged, tc.client)
			if err != nil || !changed {
				t.Fatalf("Remove changed=%v err=%v", changed, err)
			}
			removedRoot, _, err := parse(removed)
			if err != nil || !reflect.DeepEqual(removedRoot, originalRoot) {
				t.Errorf("round trip changed the original config: %s (err=%v)", removed, err)
			}
		})
	}
}

func TestStaleCommandAndMixedGroup(t *testing.T) {
	input := []byte(`{"hooks":{"PostToolUse":[{"matcher":"*","meta":1E+02,"hooks":[{"type":"prompt","prompt":"keep"},{"timeout":2,"command":"'/old/repolens' ingest --client claude --db '/old.db' || true","type":"command","extra":true},{"command":"repolens ingest --client codex"}]}],"Stop":[]}}`)
	entry := Entry{Event: "PostToolUse", Matcher: "*", Command: "'/new/repolens' ingest --client claude || true", Timeout: 5, Async: true}
	merged, changed, err := Merge(input, Claude, []Entry{entry})
	if err != nil || !changed {
		t.Fatalf("Merge changed=%v err=%v", changed, err)
	}
	want, _, err := parse(bytes.Replace(input, []byte("'/old/repolens' ingest --client claude --db '/old.db' || true"), []byte(entry.Command), 1))
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := parse(merged)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("expected only an in-place command update, got %s (err=%v)", merged, err)
	}
	removed, changed, err := Remove(merged, Claude)
	if err != nil || !changed {
		t.Fatalf("Remove changed=%v err=%v", changed, err)
	}
	want, _, err = parse(bytes.Replace(input, []byte(`{"timeout":2,"command":"'/old/repolens' ingest --client claude --db '/old.db' || true","type":"command","extra":true},`), nil, 1))
	if err != nil {
		t.Fatal(err)
	}
	got, _, err = parse(removed)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("expected only the Claude handler to be removed, got %s (err=%v)", removed, err)
	}
	again, changed, err := Remove(removed, Claude)
	if err != nil || changed || !bytes.Equal(again, removed) {
		t.Errorf("second Remove changed=%v err=%v", changed, err)
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, input := range []string{`{`, `{"hooks":{`, `{"hooks":{"Stop":[1,]}}`, `{} {}`, `[]`, `null`, `{"hooks":null}`, `{"hooks":[]}`, `{"hooks":false}`} {
		t.Run(input, func(t *testing.T) {
			data := []byte(input)
			if out, changed, err := Merge(data, Codex, Entries(Codex, "repolens", "")); err == nil || changed || out != nil {
				t.Errorf("Merge = %q, %v, %v", out, changed, err)
			}
			if out, changed, err := Remove(data, Codex); err == nil || changed || out != nil {
				t.Errorf("Remove = %q, %v, %v", out, changed, err)
			}
			if _, err := Status(data, Codex); err == nil {
				t.Error("Status accepted invalid input")
			}
		})
	}
}

func TestStatus(t *testing.T) {
	input := []byte(`{"hooks":{"SessionStart":[{"hooks":[{"command":"unrelated"},{"type":"command","command":"'/r/repolens' ingest --client codex || true"}]}],"Stop":[{"hooks":[{"type":"command","command":"'/r/repolens' ingest --client claude || true"}]}],"Custom":[{"hooks":[{"type":"command","command":"'/old/repolens' ingest --client codex --db '/x' || true"}]}]}}`)
	report, err := Status(input, Codex)
	if err != nil {
		t.Fatal(err)
	}
	want := []EventStatus{
		{Event: "SessionStart", Present: true, Command: "'/r/repolens' ingest --client codex || true"},
		{Event: "UserPromptSubmit"}, {Event: "PostToolUse"}, {Event: "SubagentStart"}, {Event: "SubagentStop"},
		{Event: "Stop"}, {Event: "Interrupt"}, {Event: "SessionEnd"},
		{Event: "Custom", Present: true, Command: "'/old/repolens' ingest --client codex --db '/x' || true"},
	}
	if !reflect.DeepEqual(report.Events, want) {
		t.Errorf("events = %+v, want %+v", report.Events, want)
	}
}

func TestMergeMultipleEntries(t *testing.T) {
	input := []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/second/repolens' ingest --client codex || true"}]}]}}`)
	entries := []Entry{
		{Event: "Stop", Command: "'/first/repolens' ingest --client codex || true"},
		{Event: "Stop", Command: "'/second/repolens' ingest --client codex || true"},
	}
	merged, changed, err := Merge(input, Codex, entries)
	if err != nil || !changed {
		t.Fatalf("Merge changed=%v err=%v", changed, err)
	}
	_, hooks, err := parse(merged)
	if err != nil {
		t.Fatal(err)
	}
	groups := hooks.get("Stop").([]any)
	if len(groups) != 2 ||
		firstOwnedCommand(groups[:1], Codex) != entries[1].Command ||
		firstOwnedCommand(groups[1:], Codex) != entries[0].Command {
		t.Errorf("expected the existing match first and the appended entry second, got %s", merged)
	}
	again, changed, err := Merge(merged, Codex, entries)
	if err != nil || changed || !bytes.Equal(again, merged) {
		t.Errorf("second Merge changed=%v err=%v", changed, err)
	}
}

// TestRewriteKeepsStringSpelling: existing strings (and keys) are written
// back exactly as spelled, escapes included; new strings are not
// HTML-escaped.
func TestRewriteKeepsStringSpelling(t *testing.T) {
	input := []byte(`{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "a \u0026 b && c > \/tmp\/x \u00e9 \"q\"", "timeout": 1e1}]}]},
  "x\u002dkey": "<html>"}`)
	verbatim := []string{`"a \u0026 b && c > \/tmp\/x \u00e9 \"q\""`, `"x\u002dkey": "<html>"`, `"timeout": 1e1`}
	merged, changed, err := Merge(input, Codex, Entries(Codex, "/opt/a&b/repolens", ""))
	if err != nil || !changed {
		t.Fatalf("Merge changed=%v err=%v", changed, err)
	}
	for _, s := range append(verbatim, `"command": "'/opt/a&b/repolens' ingest --client codex || true"`) {
		if !bytes.Contains(merged, []byte(s)) {
			t.Errorf("merged lost %s:\n%s", s, merged)
		}
	}
	removed, changed, err := Remove(merged, Codex)
	if err != nil || !changed {
		t.Fatalf("Remove changed=%v err=%v", changed, err)
	}
	for _, s := range verbatim {
		if !bytes.Contains(removed, []byte(s)) {
			t.Errorf("removed lost %s:\n%s", s, removed)
		}
	}
	if bytes.Contains(removed, []byte("repolens")) {
		t.Errorf("our entries remain:\n%s", removed)
	}
}

func TestCodexTrustKeys(t *testing.T) {
	merged, _, err := Merge(readFile(t, "codex-user-hooks.json"), Codex, Entries(Codex, "/bin/repolens", ""))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := CodexTrustKeys("/h/.codex/hooks.json", merged, Codex)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/h/.codex/hooks.json:session_start:1:0", // after the herdr entry
		"/h/.codex/hooks.json:user_prompt_submit:0:0",
		"/h/.codex/hooks.json:post_tool_use:0:0",
		"/h/.codex/hooks.json:subagent_start:0:0",
		"/h/.codex/hooks.json:subagent_stop:0:0",
		"/h/.codex/hooks.json:stop:0:0",
		"/h/.codex/hooks.json:interrupt:0:0",
		"/h/.codex/hooks.json:session_end:0:0",
	}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys %q\nwant %q", keys, want)
	}
}

// Only the exact command form Entries generates is RepoLens's: a user's
// wrapper that mentions repolens and ingest is never replaced or removed
// (C4). A stale form (another binary path or --db) still is ours.
func TestOwnershipIsTheExactCommandForm(t *testing.T) {
	foreign := []string{
		`/home/u/bin/repolens-wrapper ingest --client codex || true`,
		`'/home/u/bin/notrepolens' ingest --client codex || true`,
		`echo repolens; '/bin/repolens' ingest --client codex || true`,
		`'/bin/repolens' ingest --client codex --verbose || true`,
		`'/bin/repolens' ingest --client codex`,
		`repolens ingest --client codex || true`,
	}
	var groups []string
	for _, c := range foreign {
		groups = append(groups, `{"hooks":[{"type":"command","command":`+quote(c)+`}]}`)
	}
	input := []byte(`{"hooks":{"Stop":[` + strings.Join(groups, ",") + `]}}`)
	if _, changed, err := Remove(input, Codex); err != nil || changed {
		t.Fatalf("Remove touched a foreign hook: changed=%v err=%v", changed, err)
	}
	merged, _, err := Merge(input, Codex, Entries(Codex, "/new/repolens", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range foreign {
		if !bytes.Contains(merged, []byte(quote(c))) {
			t.Errorf("Merge replaced %s", c)
		}
	}
	if keys, _ := CodexTrustKeys("f", input, Codex); len(keys) != 0 {
		t.Errorf("foreign hooks counted as ours: %v", keys)
	}
	stale := []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/old/it'\\''s/repolens' ingest --client codex --db '/old/h.db' || true","timeout":5}]}]}}`)
	if _, changed, err := Remove(stale, Codex); err != nil || !changed {
		t.Fatalf("stale RepoLens command not ours: changed=%v err=%v", changed, err)
	}
}

// Removing a RepoLens group that sits before other Codex entries shifts
// their trust positions: Remove's caller must be able to warn (C4).
func TestCodexRemoveShifts(t *testing.T) {
	ours := `{"hooks":[{"type":"command","command":"'/bin/repolens' ingest --client codex || true","timeout":5}]}`
	user := `{"hooks":[{"type":"command","command":"herdr hook"}]}`
	mixed := `{"hooks":[{"type":"command","command":"'/bin/repolens' ingest --client codex || true"},{"type":"command","command":"other"}]}`
	input := []byte(`{"hooks":{"Stop":[` + ours + `,` + user + `],"SessionEnd":[` + user + `,` + ours + `],"PostToolUse":[` + mixed + `]}}`)
	shifts, err := RemoveShifts("/h/hooks.json", input, Codex)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/h/hooks.json:stop:1:0 -> 0:0", "/h/hooks.json:post_tool_use:0:1 -> 0:0"}
	if !reflect.DeepEqual(shifts, want) {
		t.Fatalf("shifts %q, want %q", shifts, want)
	}
}
