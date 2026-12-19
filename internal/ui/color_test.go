package ui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// newColorAgents is the agents scenario with one git operation of each
// class among the Claude turn's first tools (git status plain, the commit
// amber, a failed force push red) and the Codex turn still running.
func newColorAgents(t *testing.T, w, h int, noColor bool) *Model {
	t.Helper()
	sc := scenario.Agents(fixedNow)
	it := sc.State.Interactions[scenario.ClaudeTurn]
	at := it.Tools[3].At
	exit := func(n int) *int { return &n }
	var commit model.ToolCall
	var rest []model.ToolCall
	for _, tc := range it.Tools[2:] {
		if tc.GitOp.Verb == "commit" {
			commit = tc
		} else {
			rest = append(rest, tc)
		}
	}
	tools := append([]model.ToolCall{it.Tools[0], it.Tools[1],
		{At: at, Tool: "Bash", Summary: "git status --short", Status: "completed", ExitCode: exit(0),
			GitOp: model.GitOp{Verb: "status", Class: model.GitPlain}},
		commit,
		{At: at, Tool: "Bash", Summary: "git push -f", Status: "failed", ExitCode: exit(1),
			GitOp: model.GitOp{Verb: "push", Class: model.GitRewrite}},
	}, rest...)
	it.Tools = tools
	sc.State.Interactions[it.ID] = it
	codex := sc.State.Interactions[scenario.CodexTurn]
	codex.State = model.TurnRunning
	sc.State.Interactions[codex.ID] = codex
	m := New(Config{State: sc.State, Script: sc.Script, Now: sc.Now, Name: sc.Name, NoColor: noColor})
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

// ansi256 is the view as a 256-colour terminal gets it, escapes shown as
// "\e" so golden diffs stay readable.
func ansi256(t *testing.T, m *Model) string {
	t.Helper()
	var buf bytes.Buffer
	cw := &colorprofile.Writer{Forward: &buf, Profile: colorprofile.ANSI256}
	if _, err := cw.WriteString(m.View().Content); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(buf.String(), "\x1b", `\e`)
}

var colorScreens = []struct {
	name string
	h    int
	keys []string
}{
	{"timeline", 24, []string{"j", "enter", "j", "space"}},
	{"interaction", 40, []string{"j", "enter", "j", "enter"}},
}

// Colour regressions show in style goldens: the agents timeline (kind
// words, agent states, source tags, git operations of each class) and
// the interaction screen, at 80 columns, as a 256-colour terminal gets
// them.
func TestStyleGoldens(t *testing.T) {
	for _, sc := range colorScreens {
		name := fmt.Sprintf("style_%s_80x%d", sc.name, sc.h)
		t.Run(name, func(t *testing.T) {
			m := newColorAgents(t, 80, sc.h, false)
			press(m, sc.keys...)
			checkGolden(t, name, ansi256(t, m))
		})
	}
}

// Colour only speeds scanning: without it the same text carries every
// meaning (the git operation's tags, the failure), and NO_COLOR renders no
// escape sequence at all.
func TestNoColor(t *testing.T) {
	for _, sc := range append(colorScreens[:2:2],
		struct {
			name string
			h    int
			keys []string
		}{"overview", 24, nil},
		struct {
			name string
			h    int
			keys []string
		}{"diff", 24, []string{"j", "enter", "j", "enter", "j", "enter"}},
		struct {
			name string
			h    int
			keys []string
		}{"help", 24, []string{"?"}}) {
		colored := newColorAgents(t, 80, sc.h, false)
		plain := newColorAgents(t, 80, sc.h, true)
		press(colored, sc.keys...)
		press(plain, sc.keys...)
		got := plain.View().Content
		if strings.Contains(got, "\x1b") {
			t.Errorf("%s: NO_COLOR view has escape sequences: %q", sc.name, got)
		}
		if !strings.Contains(colored.View().Content, "\x1b") {
			t.Errorf("%s: coloured view has no escape sequence", sc.name)
		}
		if got != screenText(colored) {
			t.Errorf("%s: NO_COLOR text differs from the coloured view's:\n%s\n---\n%s", sc.name, got, screenText(colored))
		}
	}
	m := newColorAgents(t, 80, 24, true)
	press(m, "j", "enter", "j", "space")
	mustContain(t, m, "Bash git status --short · exit 0", `Bash git commit -am "feat: cart total"`,
		"Bash [rewrite] ↑ git push -f · exit 1 · failed")
}

// A tool line colours its git verb by class, with the text tags first;
// a description summary gets the verb named; a non-zero exit and a
// failure are red.
func TestToolTextGitOps(t *testing.T) {
	exit := func(n int) *int { return &n }
	for _, c := range []struct {
		tc         model.ToolCall
		plain, has string
	}{
		{model.ToolCall{Tool: "Bash", Summary: "git -C ../wt reset --hard", GitOp: model.GitOp{Verb: "reset", Class: model.GitDiscard}},
			"Bash [discard] git -C ../wt reset --hard", styleAlert.Bold(true).Render("reset")},
		{model.ToolCall{Tool: "Bash", Summary: "Publish the branch", GitOp: model.GitOp{Verb: "push", Class: model.GitHistory}},
			"Bash ↑ git push · Publish the branch", styleHistory.Bold(true).Render("push")},
		{model.ToolCall{Tool: "Bash", Summary: "gh pr merge 12 --squash", GitOp: model.GitOp{Verb: "pr merge", Class: model.GitHistory}},
			"Bash gh pr merge 12 --squash", styleHistory.Bold(true).Render("pr merge")},
		{model.ToolCall{Tool: "Bash", Summary: "git pull", GitOp: model.GitOp{Verb: "pull", Class: model.GitHistory}},
			"Bash ↓ git pull", styleHistory.Bold(true).Render("↓")},
		{model.ToolCall{Tool: "Bash", Summary: "git add -A && git stash", GitOp: model.GitOp{Verb: "add", Class: model.GitPlain}},
			"Bash git add -A && git stash", styleVerb.Render("add")},
		{model.ToolCall{Tool: "Bash", Summary: "go test ./...", Status: "failed", ExitCode: exit(1)},
			"Bash go test ./... · exit 1 · failed", styleAlert.Render("exit 1")},
	} {
		got := toolText(c.tc)
		if plain := ansi.Strip(got); plain != c.plain {
			t.Errorf("%+v: %q, want %q", c.tc, plain, c.plain)
		}
		if !strings.Contains(got, c.has) {
			t.Errorf("%+v: %q lacks %q", c.tc, got, c.has)
		}
	}
}

// The verb is coloured where the command names it, not where the same
// word appears in its arguments (review v0.1.2 #13).
func TestToolTextVerbPosition(t *testing.T) {
	push := styleHistory.Bold(true).Render("push")
	for _, c := range []struct{ summary, want string }{
		{`git commit -m "push it" && git push`, `git commit -m "push it" && git ` + push},
		{`git -c push.default=x -C ../wt push`, `git -c push.default=x -C ../wt ` + push},
		{`git log --grep push`, `git ` + push + ` · git log --grep push`},
	} {
		got := gitSummary(c.summary, model.GitOp{Verb: "push", Class: model.GitHistory})
		if got != c.want {
			t.Errorf("%q: %q, want %q", c.summary, got, c.want)
		}
	}
}

// Kind words and turn states carry one meaning per colour: agent violet,
// commits amber unless they rewrite history (amend: red, like resets and
// rewrites), a switch bold only; running green, failed or interrupted red,
// unknown dim, done plain.
func TestKindAndStateStyles(t *testing.T) {
	for _, c := range []struct {
		a    model.Activity
		want lipgloss.Style
	}{
		{model.Activity{Type: model.ActivityAgent}, styleAgentKind},
		{model.Activity{Type: model.ActivityCommit}, styleHistory},
		{model.Activity{Type: model.ActivityCommit, HeadKind: model.HeadAmend}, styleAlert},
		{model.Activity{Type: model.ActivityHead, HeadKind: model.HeadReset}, styleAlert.Bold(true)},
		{model.Activity{Type: model.ActivityHead, HeadKind: model.HeadRewrite}, styleAlert.Bold(true)},
		{model.Activity{Type: model.ActivityHead, HeadKind: model.HeadSwitch}, styleVerb},
		{model.Activity{Type: model.ActivitySave}, lipgloss.NewStyle()},
	} {
		if got, want := kindStyle(c.a).Render("x"), c.want.Render("x"); got != want {
			t.Errorf("%s/%s: %q, want %q", c.a.Type, c.a.HeadKind, got, want)
		}
	}
	for st, want := range map[model.TurnState]lipgloss.Style{
		model.TurnRunning: styleRunning, model.TurnFailed: styleAlert, model.TurnInterrupted: styleAlert,
		model.TurnUnknown: styleDim, model.TurnDone: lipgloss.NewStyle(),
	} {
		if got := withState("claude · turn 1 · "+string(st), st); got != "claude · turn 1 · "+want.Render(string(st)) {
			t.Errorf("%s: %q", st, got)
		}
	}
	if got := withState("claude · turn 1 · runn…", model.TurnRunning); got != "claude · turn 1 · runn…" {
		t.Errorf("a cut state is styled: %q", got)
	}
}

// Without colour (no reverse video) the focused pane's selected row shows
// "»", the other pane's "▸" (review v0.1.2 #13).
func TestNoColorFocusMarker(t *testing.T) {
	m := newColorAgents(t, 140, 40, true)
	press(m, "j")
	text := m.View().Content
	if strings.Count(text, "» ") != 1 || !strings.Contains(text, "▸ ") {
		t.Errorf("focus markers:\n%s", text)
	}
}

// A local model call's tag and a turn's model are text: NO_COLOR keeps
// them whole.
func TestNoColorLocalModel(t *testing.T) {
	for _, keys := range [][]string{{"j", "enter", "space"}, {"j", "enter", "enter"}} {
		colored := newColorAgents(t, 80, 24, false)
		plain := newColorAgents(t, 80, 24, true)
		press(colored, keys...)
		press(plain, keys...)
		got := plain.View().Content
		if strings.Contains(got, "\x1b") {
			t.Errorf("%v: NO_COLOR view has escape sequences", keys)
		}
		if got != screenText(colored) {
			t.Errorf("%v: NO_COLOR text differs:\n%s\n---\n%s", keys, got, screenText(colored))
		}
	}
	m := newColorAgents(t, 80, 24, true)
	press(m, "j", "enter", "space")
	mustContain(t, m, "codex (gpt-5.2) · turn 1", "· 1 local ·", `Bash [ollama qwen3:32b] ollama run qwen3:32b "revie… · exit 0`)
	press(m, "enter")
	mustContain(t, m, "model gpt-5.2 · local ollama qwen3:32b")
}

func TestShortModel(t *testing.T) {
	for _, c := range []struct {
		provider model.Source
		in, want string
	}{
		{model.SourceClaude, "claude-sonnet-4-5-20250929", "sonnet-4-5"},
		{model.SourceClaude, "claude-opus-4-6", "opus-4-6"},
		{model.SourceClaude, "qwen3:32b", "qwen3:32b"},
		{model.SourceClaude, "claude", ""},
		{model.SourceClaude, "", ""},
		{model.SourceCodex, "gpt-5.2", "gpt-5.2"},
		{model.SourceCodex, "codex", ""},
		{model.SourceCodex, "gpt-4o-20240513", "gpt-4o-20240513"}, // dates cut only from Anthropic names
	} {
		if got := shortModel(c.provider, c.in); got != c.want {
			t.Errorf("shortModel(%s, %q) = %q, want %q", c.provider, c.in, got, c.want)
		}
	}
	it := model.Interaction{Provider: model.SourceClaude, Seq: 3, Model: "claude-sonnet-4-5-20250929", State: model.TurnDone}
	if got := ansi.Strip(turnSummary(it, 120)); got != "claude (sonnet-4-5) · turn 3 · 0 tools · done" {
		t.Errorf("turn summary %q", got)
	}
	// Narrow: the model goes before the tool count.
	if got := ansi.Strip(turnSummary(it, 40)); got != "claude · turn 3 · 0 tools · done" {
		t.Errorf("narrow turn summary %q", got)
	}
}
