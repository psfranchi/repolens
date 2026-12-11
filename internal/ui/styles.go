package ui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

// Styles only add emphasis. Every colored element also carries a text label
// ("[unseen commit]", "+", "-", "NEW", "PAUSED") so meaning survives without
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

// selectRow renders a row as plain reverse-video text so nested styles do not
// break the highlight.
func selectRow(s string, w int) string {
	return styleSelected.Render(fit(ansi.Strip(s), w))
}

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
