package ui

import (
	"fmt"
	"path"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

// activeWindow is how recent the last activity must be for "[active]".
const activeWindow = 15 * time.Minute

// listKey handles keys on the overview/timeline screen.
func (m *Model) listKey(msg tea.KeyPressMsg) {
	k := m.keys
	switch {
	case key.Matches(msg, k.Help):
		m.stack = append(m.stack, screen{kind: screenHelp})
	case key.Matches(msg, k.Focus) && m.focus == paneTimeline:
		m.focus = paneOverview
	case key.Matches(msg, k.Focus):
		m.focusTimeline()
	case key.Matches(msg, k.Follow) && m.focus == paneOverview:
		m.follow()
	case key.Matches(msg, k.Follow):
		m.goNewest()
	case key.Matches(msg, k.FilterAll):
		m.setFilter(filterAll)
	case key.Matches(msg, k.FilterFiles):
		m.setFilter(m.filter.toggled(filterFiles))
	case key.Matches(msg, k.FilterCommit):
		m.setFilter(m.filter.toggled(filterCommits))
	case key.Matches(msg, k.FilterAgent):
		m.setFilter(m.filter.toggled(filterAgent))
	case m.focus == paneOverview:
		m.overviewKey(msg)
	default:
		m.timelineKey(msg)
	}
}

func (m *Model) overviewKey(msg tea.KeyPressMsg) {
	ids := m.st.WorktreeIDs()
	i := indexOf(ids, m.overview)
	switch {
	case key.Matches(msg, m.keys.Up) && i > 0:
		m.overview = ids[i-1]
	case key.Matches(msg, m.keys.Down) && i < len(ids)-1:
		m.overview = ids[i+1]
	case key.Matches(msg, m.keys.Open):
		m.focusTimeline()
	}
}

// focusTimeline moves the focus to the timeline. A timeline with nothing
// selected (the selected row filtered out) starts at its newest
// row, so enter opens something.
func (m *Model) focusTimeline() {
	m.focus = paneTimeline
	p := m.pos(m.overview)
	if list := m.visible(); len(list) > 0 && activityIndex(list, p.cursor) < 0 {
		p.cursor = list[0].ID
	}
}

// overviewRow is one rendered worktree row (two lines) or project heading.
type overviewRow struct {
	worktree string // empty for a project heading
	lines    []string
}

func (m *Model) overviewRows(w int) []overviewRow {
	var rows []overviewRow
	for _, p := range m.st.Projects {
		rows = append(rows, overviewRow{lines: []string{styleTitle.Render(p.Name)}})
		for _, wt := range p.Worktrees {
			rows = append(rows, overviewRow{worktree: wt.ID, lines: m.worktreeLines(wt, w)})
		}
	}
	return rows
}

func (m *Model) worktreeLines(wt model.Worktree, w int) []string {
	marker := "  "
	if wt.ID == m.overview {
		marker = selectMarker
	}
	review := styleGood.Render("clean")
	if n := m.st.UnreadCount(wt.ID); n > 0 {
		review = styleWarn.Render(fmt.Sprintf("%d to review", n))
	} else if len(wt.Status) > 0 {
		review = styleGood.Render("reviewed") // dirty, but every change seen
	}
	branchName := wt.Branch
	if wt.Detached {
		branchName = "HEAD " + wt.Head
	}
	last, hasLast := m.st.LastActivity(wt.ID)
	when := ""
	if hasLast {
		when = m.elapsed(last.End)
	}
	// Review count and elapsed time are reserved first; the branch gets what
	// is left.
	room := w - ansi.StringWidth(marker) - 2 - ansi.StringWidth(review) - 1 - ansi.StringWidth(when)
	branch := ansi.Truncate(branchName, max(room, 1), "…")
	line1 := spread(marker+branch+"  "+review, when, w)

	var labels []string
	if n := m.unackedIn(wt.ID); n > 0 {
		labels = append(labels, label(styleNew, fmt.Sprintf("%d new", n)))
	}
	if m.live {
		labels = append(labels, liveLabels(wt, w)...)
	}
	if len(wt.UnseenCommits) > 0 {
		labels = append(labels, label(styleHistory, "unseen commit"))
	}
	if len(wt.DirtyAtStart) > 0 {
		labels = append(labels, label(styleInfo, baselineLabel(wt)))
	}
	if hasLast && m.now.Sub(last.End) < activeWindow {
		labels = append(labels, label(styleGood, "active"))
	}
	if hasLast && m.now.Sub(last.End) >= 24*time.Hour {
		labels = append(labels, label(styleDim, "idle"))
	}
	if wt.Linked {
		labels = append(labels, label(styleDim, "linked"))
	}
	brief := ""
	if hasLast {
		brief = styleDim.Render(m.activityBrief(last))
	}
	lines := append([]string{line1}, wrapLabels(labels, brief, w)...)
	if wt.ID == m.overview && m.focus == paneOverview {
		for i := range lines {
			lines[i] = selectRow(lines[i], w)
		}
	}
	return lines
}

// liveLabels describe a live checkout's git state: status counts, HEAD
// state and refresh problems.
func liveLabels(wt model.Worktree, w int) []string {
	var out []string
	staged, unstaged, untracked, conflicted := wt.StatusCounts()
	for _, c := range []struct {
		n    int
		what string
	}{{staged, "staged"}, {unstaged, "modified"}, {untracked, "untracked"}, {conflicted, "conflicted"}} {
		if c.n > 0 {
			out = append(out, label(styleInfo, fmt.Sprintf("%d %s", c.n, c.what)))
		}
	}
	if wt.Detached {
		out = append(out, label(styleWarn, "detached"))
	}
	if wt.Unborn {
		out = append(out, label(styleDim, "no commits"))
	}
	if wt.HelpersDisabled {
		out = append(out, label(styleWarn, "helpers disabled"))
	}
	if wt.WatchMode != "" {
		out = append(out, label(styleWarn, wt.WatchMode))
	}
	if wt.Err != "" {
		msg := ansi.Truncate(wt.Err, max(w-16, 10), "…")
		out = append(out, label(styleDel, "error: "+msg))
	}
	if wt.Stale {
		out = append(out, label(styleWarn, "stale"))
	}
	return out
}

// wrapLabels lays labels out on indented lines without ever cutting one, then
// appends the brief (which may be truncated) where there is room.
func wrapLabels(labels []string, brief string, w int) []string {
	const indent = "    "
	const minBrief = 12
	var lines []string
	cur := indent
	for _, l := range labels {
		if cur != indent && ansi.StringWidth(cur)+1+ansi.StringWidth(l) > w {
			lines = append(lines, cur)
			cur = indent
		}
		if cur != indent {
			cur += " "
		}
		cur += l
	}
	if brief != "" {
		switch {
		case cur == indent:
			cur += brief
		case w-ansi.StringWidth(cur)-1 < minBrief:
			lines = append(lines, cur)
			cur = indent + brief
		default:
			cur += " " + brief
		}
	}
	return append(lines, cur)
}

// activityBrief is a one-phrase summary of the last meaningful activity.
func (m *Model) activityBrief(a model.Activity) string {
	switch a.Type {
	case model.ActivityCommit:
		return "commit " + a.CommitSHA + " " + a.Summary
	case model.ActivityAgent:
		if its := m.st.ActivityInteractions(a); len(its) > 0 {
			return turnTitle(its[0]) + " · " + string(its[0].State)
		}
		return string(a.Source) + ": " + a.Summary
	case model.ActivityHead:
		return a.Summary
	}
	files := make([]string, len(a.Files))
	for i, f := range a.Files {
		files[i] = displayPath(path.Base(f))
	}
	verb := string(a.Type)
	if n := len(a.Saves); n > 1 {
		verb = fmt.Sprintf("%d saves", n)
	}
	return verb + " " + strings.Join(files, ", ")
}

// unackedIn counts the unseen events of a worktree. It runs for every
// worktree row at every redraw (the clock ticks each second): it must not
// look activities up, a linear scan of the whole history each.
func (m *Model) unackedIn(worktree string) int {
	n := 0
	for _, wt := range m.unacked {
		if wt == worktree {
			n++
		}
	}
	return n
}

func (m *Model) syncOverview(w, h int) {
	ids := m.st.WorktreeIDs()
	if indexOf(ids, m.overview) < 0 && len(ids) > 0 {
		m.overview = ids[0]
	}
	start, end, heading, line := 0, 0, 0, 0
	for _, r := range m.overviewRows(w) {
		if r.worktree == "" {
			heading = line
		}
		if r.worktree == m.overview {
			start, end = line, line+len(r.lines)
			if end-heading <= h { // keep the project heading in view
				start = heading
			}
		}
		line += len(r.lines)
	}
	if start < m.ovOffset {
		m.ovOffset = start
	}
	if end > m.ovOffset+h {
		m.ovOffset = end - h
	}
	m.ovOffset = max(0, min(m.ovOffset, line-h))
}

// overviewStart is the first line of the selected worktree's row among all
// overview lines, or -1.
func (m *Model) overviewStart(w int) int {
	line := 0
	for _, r := range m.overviewRows(w) {
		if r.worktree != "" && r.worktree == m.overview {
			return line
		}
		line += len(r.lines)
	}
	return -1
}

// selectedOverviewRow is how many lines the selected worktree sits below the
// first shown overview line, when it is in view.
func (m *Model) selectedOverviewRow(w int) (int, bool) {
	start := m.overviewStart(w)
	if start < m.ovOffset {
		return 0, false
	}
	return start - m.ovOffset, true
}

// setSelectedOverviewRow scrolls the overview so the selected worktree sits
// row lines below the first shown one; syncOverview then clamps.
func (m *Model) setSelectedOverviewRow(w, row int) {
	if start := m.overviewStart(w); start >= 0 {
		m.ovOffset = max(0, start-row)
	}
}

func (m *Model) renderOverview(w, h int) []string {
	title := "○ PROJECTS"
	if m.focus == paneOverview {
		title = "● PROJECTS"
	}
	var all []string
	for _, r := range m.overviewRows(w) {
		all = append(all, r.lines...)
	}
	out := []string{styleTitle.Render(title)}
	for i := m.ovOffset; i < len(all) && len(out) < h; i++ {
		out = append(out, all[i])
	}
	return out
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

// baselineLabel names a checkout's first-seen content: "dirty at start"
// when monitoring started on a dirty checkout, "new worktree" for a worktree created
// while its repository was monitored (the content it was created with).
func baselineLabel(wt model.Worktree) string {
	if wt.New {
		return "new worktree"
	}
	return "dirty at start"
}
