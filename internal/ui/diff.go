package ui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/psfranchi/repolens/internal/model"
)

const (
	defaultContext = 3
	contextStep    = 3
	maxContext     = 12
)

func (m *Model) diffKey(s *screen, msg tea.KeyPressMsg) {
	k := m.keys
	switch {
	case key.Matches(msg, k.NextFile) && s.idx < len(s.files)-1:
		s.idx, s.scroll, s.note = s.idx+1, 0, ""
	case key.Matches(msg, k.PrevFile) && s.idx > 0:
		s.idx, s.scroll, s.note = s.idx-1, 0, ""
	case key.Matches(msg, k.Reviewed):
		v := m.st.Versions[s.files[s.idx]]
		m.st.MarkReviewed(v.ID)
		s.note = fmt.Sprintf("marked %s %s reviewed", v.Path, v.Label())
	default:
		m.detailCommonKey(s, msg)
	}
	header, body := m.diffLayout(*s, m.width)
	s.scroll = clampScroll(s.scroll, len(body), m.bodyHeight()-len(header))
}

// detailCommonKey handles scrolling and context keys shared by diff and
// commit screens.
func (m *Model) detailCommonKey(s *screen, msg tea.KeyPressMsg) {
	k := m.keys
	switch {
	case key.Matches(msg, k.Down):
		s.scroll++
	case key.Matches(msg, k.Up):
		s.scroll--
	case key.Matches(msg, k.MoreContext):
		s.context = min(s.context+contextStep, maxContext)
	case key.Matches(msg, k.LessContext):
		s.context = max(s.context-contextStep, 0)
	}
}

func clampScroll(scroll, total, view int) int {
	return max(0, min(scroll, total-view))
}

// diffLayout returns the fixed heading and the scrollable body of a diff.
func (m *Model) diffLayout(s screen, w int) (header, body []string) {
	v := m.st.Versions[s.files[s.idx]]
	wt, _ := m.st.Worktree(v.Worktree)
	title := fmt.Sprintf("DIFF  %s / %s · file %d/%d", wt.Project, wt.Branch, s.idx+1, len(s.files))
	header = append(header, styleTitle.Render(title))
	header = append(header, wrapPath(v.Path, w)...)

	from, to := m.st.Comparison(v)
	header = append(header, styleInfo.Render(from+" → "+to))

	labels := []string{label(styleTitle, v.Label())}
	if m.st.IsReviewed(v) {
		labels = append(labels, label(styleGood, "reviewed"))
	} else {
		labels = append(labels, label(styleWarn, "unread"))
	}
	labels = append(labels, label(styleInfo, commitState(v)))
	if latest, ok := m.st.LatestVersion(v.Worktree, v.Path); ok && latest.Seq > v.Seq {
		state := "unread"
		if m.st.IsReviewed(latest) {
			state = "reviewed"
		}
		labels = append(labels, label(styleNew, fmt.Sprintf("newer %s %s", latest.Label(), state)))
	}
	for _, p := range wt.DirtyAtStart {
		if p == v.Path {
			labels = append(labels, label(styleInfo, "dirty at start"))
		}
	}
	labels = append(labels, styleDim.Render(fmt.Sprintf("context %d", s.context)))
	header = append(header, strings.Join(labels, " "))
	if s.note != "" {
		header = append(header, styleGood.Render(s.note))
	}
	header = append(header, styleDim.Render(strings.Repeat("─", w)))
	return header, renderDiffBody(v.Path, v.Diff, s.context)
}

func commitState(v model.FileVersion) string {
	switch v.State {
	case model.Staged:
		return "staged, not committed"
	case model.PartiallyStaged:
		return "partially staged, not committed"
	case model.Committed:
		return "committed in " + v.CommitSHA
	}
	return "not committed"
}

func (m *Model) renderDiff(s screen, w, h int) []string {
	header, body := m.diffLayout(s, w)
	return window(header, body, s.scroll, h)
}

// window stacks a fixed header over a scrolled slice of body that fits h.
func window(header, body []string, scroll, h int) []string {
	out := append([]string{}, header...)
	for i := scroll; i < len(body) && len(out) < h; i++ {
		out = append(out, body[i])
	}
	return out
}

// renderDiffBody renders hunks with ctx context lines around each change, or
// a placeholder naming path, size and reason when no preview is available.
func renderDiffBody(path string, d model.Diff, ctx int) []string {
	if d.Unavailable != "" {
		return []string{
			styleWarn.Render("Preview unavailable"),
			"  path:   " + path,
			"  size:   " + humanSize(d.Size),
			"  reason: " + d.Unavailable,
		}
	}
	var out []string
	for _, h := range d.Hunks {
		out = append(out, styleHunk.Render(h.Header))
		keep := contextMask(h.Lines, ctx)
		hidden := 0
		flush := func() {
			if hidden > 0 {
				out = append(out, styleDim.Render(fmt.Sprintf("  ⋯ %d unchanged %s", hidden, plural(hidden, "line"))))
				hidden = 0
			}
		}
		for i, l := range h.Lines {
			if !keep[i] {
				hidden++
				continue
			}
			flush()
			text := expandTabs(l.Text)
			switch l.Kind {
			case '+':
				out = append(out, styleAdd.Render("+ "+text))
			case '-':
				out = append(out, styleDel.Render("- "+text))
			default:
				out = append(out, "  "+text)
			}
		}
		flush()
	}
	return out
}

// contextMask marks changed lines and up to ctx unchanged lines around them.
func contextMask(lines []model.DiffLine, ctx int) []bool {
	keep := make([]bool, len(lines))
	for i, l := range lines {
		if !l.Changed() {
			continue
		}
		for j := max(0, i-ctx); j <= min(len(lines)-1, i+ctx); j++ {
			keep[j] = true
		}
	}
	return keep
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB (%d bytes)", float64(n)/(1<<20), n)
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB (%d bytes)", float64(n)/(1<<10), n)
	}
	return fmt.Sprintf("%d bytes", n)
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
