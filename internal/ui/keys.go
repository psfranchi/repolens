package ui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"github.com/charmbracelet/x/ansi"
)

type keyMap struct {
	Up, Down, Focus, Open, Back, Expand  key.Binding
	FilterAll, FilterFiles, FilterCommit key.Binding
	FilterAgent, Follow, NextFile        key.Binding
	PrevFile, MoreContext, LessContext   key.Binding
	Reviewed, Timeline, Step, Help, Quit key.Binding
	Newer, Compare, Turn, Top            key.Binding
	Bottom, PageUp, PageDown             key.Binding
}

func newKeyMap() keyMap {
	b := func(keys []string, help, desc string) key.Binding {
		return key.NewBinding(key.WithKeys(keys...), key.WithHelp(help, desc))
	}
	return keyMap{
		Up:           b([]string{"up", "k"}, "↑/k", "up"),
		Down:         b([]string{"down", "j"}, "↓/j", "down"),
		Focus:        b([]string{"tab"}, "tab", "switch pane"),
		Open:         b([]string{"enter"}, "enter", "open"),
		Back:         b([]string{"esc"}, "esc", "back"),
		Expand:       b([]string{"space"}, "space", "expand"),
		FilterAll:    b([]string{"1"}, "1", "all in worktree"),
		FilterFiles:  b([]string{"2"}, "2", "files"),
		FilterCommit: b([]string{"3"}, "3", "commits"),
		FilterAgent:  b([]string{"4"}, "4", "agent"),
		Follow:       b([]string{"f"}, "f", "newest"),
		NextFile:     b([]string{"n"}, "n", "next file"),
		PrevFile:     b([]string{"p"}, "p", "prev file"),
		MoreContext:  b([]string{"+", "="}, "+", "more context"),
		LessContext:  b([]string{"-"}, "-", "less context"),
		Reviewed:     b([]string{"r"}, "r", "mark reviewed"),
		Timeline:     b([]string{"t"}, "t", "worktree timeline"),
		Step:         b([]string{"."}, ".", "next scripted event"),
		Help:         b([]string{"?"}, "?", "help"),
		Quit:         b([]string{"q", "ctrl+c"}, "q", "quit"),
		Newer:        b([]string{"v"}, "v", "newest version"),
		Compare:      b([]string{"c"}, "c", "compare versions"),
		Turn:         b([]string{"i"}, "i", "agent turn"),
		Top:          b([]string{"g", "home"}, "g", "newest"),
		Bottom:       b([]string{"G", "end"}, "G", "oldest"),
		PageUp:       b([]string{"pgup", "ctrl+u"}, "pgup", "page up"),
		PageDown:     b([]string{"pgdown", "ctrl+d"}, "pgdn", "page down"),
	}
}

// hints renders "key desc" pairs for the status bar within w cells. Bindings
// are listed in priority order: when they do not all fit, the lowest-priority
// ones are dropped whole, never cut, and "? help" is always kept.
func hints(w int, all ...key.Binding) string {
	const sep = "  "
	var bs []key.Binding
	for _, b := range all {
		if b.Enabled() {
			bs = append(bs, b)
		}
	}
	text := func(b key.Binding) string { return b.Help().Key + " " + b.Help().Desc }
	isHelp := func(b key.Binding) bool { return b.Help().Key == "?" }
	used, n := 0, 0 // cells and hints kept so far
	add := func(b key.Binding) bool {
		cost := ansi.StringWidth(text(b))
		if n > 0 {
			cost += len(sep)
		}
		if used+cost > w && !isHelp(b) {
			return false
		}
		used, n = used+cost, n+1
		return true
	}
	keep := make([]bool, len(bs))
	for i, b := range bs {
		if isHelp(b) {
			keep[i] = add(b)
		}
	}
	for i, b := range bs {
		if !isHelp(b) {
			if !add(b) {
				break
			}
			keep[i] = true
		}
	}
	var out []string
	for i, b := range bs {
		if keep[i] {
			out = append(out, text(b))
		}
	}
	return strings.Join(out, sep)
}
