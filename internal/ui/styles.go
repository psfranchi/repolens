package ui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

// Styles only add emphasis. Every colored element also carries a text label
// ("[unseen commit]", "+", "-", "NEW", "↑ N new") so meaning survives without
// color.
var (
	styleTitle    = lipgloss.NewStyle().Bold(true)
	styleDim      = lipgloss.NewStyle().Faint(true)
	styleSelected = lipgloss.NewStyle().Reverse(true)
	styleAdd      = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	styleDel      = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	styleHunk     = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleWarn     = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	styleInfo     = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleGood     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	styleNew      = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true)
)

// The activity palette: five hues, each with one meaning, plus dim for
// secondary detail. ANSI-256 colours of middle luminance, readable (about
// 3:1 or better) on both dark and light backgrounds; the terminal profile
// downsamples them and NO_COLOR drops them (Config.NoColor).
var (
	colorAgent   = lipgloss.Color("98")  // #875fd7 violet: agent turns
	colorHistory = lipgloss.Color("136") // #af8700 amber: commits, history-adding git ops
	colorAlert   = lipgloss.Color("167") // #d75f5f red: failures, git ops that rewrite or discard
	colorRunning = lipgloss.Color("28")  // #008700 green: a running turn
	colorSource  = lipgloss.Color("31")  // #0087af cyan: agent attribution

	styleAgentKind = lipgloss.NewStyle().Foreground(colorAgent)
	styleHistory   = lipgloss.NewStyle().Foreground(colorHistory)
	styleAlert     = lipgloss.NewStyle().Foreground(colorAlert)
	styleRunning   = lipgloss.NewStyle().Foreground(colorRunning)
	styleReported  = lipgloss.NewStyle().Foreground(colorSource).Bold(true)
	styleDuring    = lipgloss.NewStyle().Foreground(colorSource)
	styleVerb      = lipgloss.NewStyle().Bold(true)
)

// gitStyle colours a git operation by class: red when it can lose work or
// change existing commits, amber when it adds or shares commits, else
// bold only.
func gitStyle(c model.GitClass) lipgloss.Style {
	switch c {
	case model.GitRewrite, model.GitDiscard:
		return styleAlert.Bold(true)
	case model.GitHistory:
		return styleHistory.Bold(true)
	}
	return styleVerb
}

// headClass is the class of a HEAD move RepoLens saw: amends, rewrites and
// resets change existing commits; a switch changes none.
func headClass(kind string) model.GitClass {
	switch kind {
	case model.HeadAmend, model.HeadRewrite, model.HeadReset:
		return model.GitRewrite
	case "":
		return ""
	}
	return model.GitPlain
}

// stylePath dims the directory part of a shown path ("cart/…/x.go"),
// keeping the base name in the normal colour.
func stylePath(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return p
	}
	return styleDim.Render(p[:i+1]) + p[i+1:]
}

// stylePathLines dims the directory part of a path wrapped over lines
// (wrapPath): every cell before the base name.
func stylePathLines(lines []string) []string {
	base := strings.LastIndex(strings.Join(lines, ""), "/") + 1
	out := make([]string, len(lines))
	at := 0
	for i, l := range lines {
		switch cut := base - at; {
		case cut >= len(l):
			out[i] = styleDim.Render(l)
		case cut > 0:
			out[i] = styleDim.Render(l[:cut]) + l[cut:]
		default:
			out[i] = l
		}
		at += len(l)
	}
	return out
}

// label renders a bracketed text label with a color.
func label(style lipgloss.Style, text string) string {
	return style.Render("[" + text + "]")
}

// fit truncates s (ANSI-aware) to width w with an ellipsis and pads it with
// spaces to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if pad := w - ansi.StringWidth(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// selectRow renders the focused pane's selected row as plain reverse-video
// text so nested styles do not break the highlight. Its marker becomes
// focusMarker, so the focus shows without reverse video too (NO_COLOR).
func selectRow(s string, w int) string {
	return styleSelected.Render(fit(strings.Replace(ansi.Strip(s), selectMarker, focusMarker, 1), w))
}

// Row markers: the selected row of each pane, and of the focused one.
const (
	selectMarker = "▸ "
	focusMarker  = "» "
)

// spread places left and right on one line of width w, right-aligned.
func spread(left, right string, w int) string {
	gap := w - ansi.StringWidth(left) - ansi.StringWidth(right)
	if right == "" {
		return fit(left, w) // an exact fit needs no separator
	}
	if gap < 1 {
		return fit(left+" "+right, w)
	}
	return left + strings.Repeat(" ", gap) + right
}

// shortenPath fits a path into w cells without losing the start of its base
// name: it elides middle directories ("src/…/__tests__/x.tsx"), then leading
// ones ("…/x.tsx"), then drops them ("x.tsx"); only a base name that
// alone does not fit is truncated, at its end.
func shortenPath(p string, w int) string {
	p = displayPath(p)
	if ansi.StringWidth(p) <= w {
		return p
	}
	parts := strings.Split(p, "/")
	base := parts[len(parts)-1]
	for i := 2; i < len(parts); i++ { // keep the first directory and the tail from i
		if s := parts[0] + "/…/" + strings.Join(parts[i:], "/"); ansi.StringWidth(s) <= w {
			return s
		}
	}
	for i := 1; i < len(parts); i++ { // drop the first directory too
		if s := "…/" + strings.Join(parts[i:], "/"); ansi.StringWidth(s) <= w {
			return s
		}
	}
	if ansi.StringWidth(base) <= w {
		return base
	}
	return ansi.Truncate(base, w, "…")
}

// displayPath is a file name as shown: control characters escaped, not
// dropped. File names stay as they are in the state, so a name with a
// newline still matches its versions.
func displayPath(p string) string { return model.EscapeControls(p) }

// wrapPath wraps a path over lines of width w, breaking after "/" where
// possible and inside a segment only when it alone is too long.
func wrapPath(p string, w int) []string {
	if w <= 0 {
		return nil
	}
	p = displayPath(p)
	var lines []string
	cur := ""
	parts := strings.SplitAfter(p, "/")
	for _, part := range parts {
		if cur != "" && ansi.StringWidth(cur+part) > w {
			lines = append(lines, cur)
			cur = ""
		}
		cur += part
	}
	var out []string
	for _, l := range append(lines, cur) {
		out = append(out, strings.Split(ansi.Hardwrap(l, w, true), "\n")...)
	}
	return out
}

func expandTabs(s string) string { return strings.ReplaceAll(s, "\t", "    ") }
