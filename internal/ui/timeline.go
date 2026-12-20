package ui

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

type filter int

const (
	filterAll filter = iota
	filterFiles
	filterCommits
	filterAgent
)

func (f filter) String() string {
	return [...]string{"all", "files", "commits", "agent"}[f]
}

func (f filter) keep(a model.Activity) bool {
	if a.Type == model.ActivityGap {
		return true // a gap explains holes in every view
	}
	switch f {
	case filterFiles:
		return a.Type == model.ActivitySave || a.Type == model.ActivityStage
	case filterCommits:
		return a.Type == model.ActivityCommit || a.Type == model.ActivityHead
	case filterAgent:
		return agentKept(a)
	}
	return true
}

// toggled is f, or all when f is already active.
func (cur filter) toggled(f filter) filter {
	if cur == f {
		return filterAll
	}
	return f
}

// setFilter changes the timeline filter. A live list stays live on the new
// filter's newest row, caught up; otherwise the selected row is kept, even while the
// filter hides it.
func (m *Model) setFilter(f filter) {
	live := m.atNewest()
	m.filter = f
	if live {
		m.goNewest()
	}
}

// visible returns the selected worktree's filtered timeline rows, newest
// first (see shapeRows). A cursor or scroll anchor on an activity that now
// shares a row moves to that row.
func (m *Model) visible() []model.Activity {
	var out []model.Activity
	for _, a := range m.st.Timeline(m.overview) {
		if m.filter.keep(a) {
			out = append(out, a)
		}
	}
	rows := m.shapeRows(out)
	if p := m.timelines[m.overview]; p != nil && len(m.members) > 0 {
		p.cursor, p.top = m.rowOf(p.cursor), m.rowOf(p.top)
	}
	return rows
}

func activityIndex(list []model.Activity, id string) int {
	for i, a := range list {
		if a.ID == id {
			return i
		}
	}
	return -1
}

func (m *Model) timelineKey(msg tea.KeyPressMsg) {
	list := m.visible()
	p := m.pos(m.overview)
	i := activityIndex(list, p.cursor)
	k := m.keys
	page := max(1, m.bodyHeight()-3) // rows per page, one line of overlap
	// Moving never changes what live means: the newest row is live, any
	// other row stays put. Expanding, opening and switching panes do not
	// move the cursor.
	switch {
	case len(list) > 0 && key.Matches(msg, k.Top):
		m.goNewest()
	case len(list) > 0 && key.Matches(msg, k.Bottom):
		m.moveTo(list, len(list)-1)
	case len(list) > 0 && i < 0 && (key.Matches(msg, k.Up) || key.Matches(msg, k.Down)):
		m.moveTo(list, 0) // nothing selected yet: start at the top
	case key.Matches(msg, k.Up) && i > 0:
		m.moveTo(list, i-1)
	case key.Matches(msg, k.Down) && i >= 0 && i < len(list)-1:
		m.moveTo(list, i+1)
	case len(list) > 0 && key.Matches(msg, k.PageUp):
		m.moveTo(list, max(i-page, 0))
	case len(list) > 0 && key.Matches(msg, k.PageDown):
		m.moveTo(list, min(max(i, 0)+page, len(list)-1))
	case key.Matches(msg, k.Back):
		m.focus = paneOverview
	case key.Matches(msg, k.Expand) && i >= 0:
		m.expanded[p.cursor] = !m.expanded[p.cursor]
	case key.Matches(msg, k.Open) && i >= 0:
		m.open(list[i])
	case key.Matches(msg, k.Turn) && i >= 0:
		m.openInteraction(list[i])
	}
}

// moveTo selects row i of list. The newest row is live (its worktree's new
// rows caught up); any other row is marked seen as the cursor lands on it.
func (m *Model) moveTo(list []model.Activity, i int) {
	if i == 0 {
		m.goNewest()
		return
	}
	m.pos(m.overview).cursor = list[i].ID
	for _, id := range m.rowMembers(list[i].ID) {
		delete(m.unacked, id)
	}
}

// cursorRow is how many lines the selected row sits below the first shown
// row, when the cursor is in the list and in view.
func (m *Model) cursorRow(w int) (int, bool) {
	items := m.timelineItems(w)
	p := m.pos(m.overview)
	cur, top := -1, -1
	for i, it := range items {
		if it.id == p.cursor {
			cur = i
		}
		if it.id == p.top {
			top = i
		}
	}
	if cur < 0 || top < 0 || top > cur {
		return 0, false
	}
	return linesBetween(items, top, cur-1), true
}

// setCursorRow scrolls the timeline so the selected row sits row lines below
// the first shown row, or as close as whole rows allow.
func (m *Model) setCursorRow(w, row int) {
	items := m.timelineItems(w)
	p := m.pos(m.overview)
	top := -1
	for i, it := range items {
		if it.id == p.cursor {
			top = i
		}
	}
	if top < 0 {
		return
	}
	for n := 0; top > 0 && n+len(items[top-1].lines) <= row; {
		top--
		n += len(items[top].lines)
	}
	p.top = items[top].id
}

// open pushes the detail screen for an activity: an agent turn, a commit,
// or the diffs of the files it changed.
func (m *Model) open(a model.Activity) {
	if a.Type == model.ActivityAgent && len(m.st.ActivityInteractions(a)) > 0 {
		m.openInteraction(a)
		return
	}
	for _, id := range m.rowMembers(a.ID) {
		delete(m.unacked, id)
	}
	if a.Type == model.ActivityCommit {
		if w, ok := m.st.Worktree(a.Worktree); ok && m.onSeen != nil && indexOf(w.UnseenCommits, a.CommitSHA) >= 0 {
			m.onSeen(a.Worktree, a.CommitSHA)
		}
		m.st.MarkCommitSeen(a.CommitSHA)
		m.stack = append(m.stack, screen{kind: screenCommit, worktree: a.Worktree, sha: a.CommitSHA, context: defaultContext})
		return
	}
	if len(a.VersionIDs) == 0 {
		return
	}
	opened := a.VersionIDs[0]
	if len(m.rowMembers(a.ID)) > 1 {
		opened = a.VersionIDs[len(a.VersionIDs)-1] // a run of saves of one file: its newest
	}
	files, idx := m.reviewQueue(a.Worktree, opened)
	m.stack = append(m.stack, screen{kind: screenDiff, worktree: a.Worktree, files: files, idx: idx, context: defaultContext})
}

// reviewQueue lists the worktree's files awaiting review (latest versions),
// with the opened version standing in for its path so n/p walk the rest.
func (m *Model) reviewQueue(worktree, opened string) ([]string, int) {
	ov := m.st.Versions[opened]
	var files []string
	idx := -1
	for _, v := range m.st.ToReview(worktree) {
		if v.Path == ov.Path {
			idx = len(files)
			files = append(files, opened)
			continue
		}
		files = append(files, v.ID)
	}
	if idx < 0 { // already reviewed: show it first
		files = append([]string{opened}, files...)
		idx = 0
	}
	return files, idx
}

// timelineItem is one rendered activity (one line, more when expanded).
type timelineItem struct {
	id    string
	lines []string
}

func (m *Model) timelineItems(w int) []timelineItem {
	p := m.pos(m.overview)
	var items []timelineItem
	for _, a := range m.visible() {
		items = append(items, timelineItem{id: a.ID, lines: m.activityLines(a, a.ID == p.cursor, w)})
	}
	return items
}

func (m *Model) activityLines(a model.Activity, selected bool, w int) []string {
	marker := "  "
	if selected {
		marker = selectMarker
	}
	if a.Type == model.ActivityGap {
		line := marker + "    " + styleDim.Render(ansi.Truncate("── "+a.Summary+" "+strings.Repeat("─", w), max(w-6, 1), ""))
		if selected && m.focus == paneTimeline {
			line = selectRow(line, w)
		}
		return []string{line}
	}
	tag := "    "
	for _, id := range m.rowMembers(a.ID) {
		if _, ok := m.unacked[id]; ok {
			tag = styleNew.Render("NEW ")
		}
	}
	kind := string(a.Type)
	if n := len(a.Saves); n > 1 {
		kind = fmt.Sprintf("save×%d", n)
	}
	head := fmt.Sprintf("%s%s%s  %s%s ", marker, tag, m.clock(a.End), kindStyle(a).Render(kind), strings.Repeat(" ", max(7-ansi.StringWidth(kind), 0)))
	srcText, srcStyle := m.sourceTag(a)
	src, room := "", w-ansi.StringWidth(head)
	if srcText != "" {
		src = srcStyle.Render("(" + srcText + ")")
		room -= ansi.StringWidth(srcText) + 3
	}
	what := ansi.Truncate(m.activityWhat(a, room), max(room, 1), "…")
	if c, ok := m.st.Commits[a.CommitSHA]; ok && a.Type == model.ActivityCommit && c.Backfilled {
		// The tag survives a long subject: the subject is cut instead.
		what = ansi.Truncate(m.activityWhat(a, room-6), max(room-6, 1), "…") + " " + styleDim.Render("[pre]")
	}
	line := spread(head+what, src, w)
	if selected && m.focus == paneTimeline {
		line = selectRow(line, w)
	}
	lines := []string{line}
	if !m.expanded[a.ID] {
		return lines
	}
	textRoom := childRoom(w)
	if its := m.st.ActivityInteractions(a); a.Type == model.ActivityAgent && len(its) > 0 {
		if _, sub, ok := subagentOf(a.ID); ok {
			return append(lines, childLines(m.toolChildren(runTools(its[0], sub), textRoom), w)...)
		}
		return append(lines, childLines(m.agentChildren(a, its[0], textRoom), w)...)
	}
	var kids []child
	for _, f := range a.Files {
		mark := styleDim.Render(m.versionsOf(a, f))
		if m.st.Reported(a, f) {
			mark += " " + styleReported.Render("reported")
		}
		kids = append(kids, child{"file", stylePath(shortenPath(f, textRoom-ansi.StringWidth(mark))) + mark})
	}
	if len(a.Saves) > 1 {
		var ts []string
		for _, t := range a.Saves {
			ts = append(ts, t.Format("15:04:05"))
		}
		kids = append(kids, child{"saves", styleDim.Render(strings.Join(ts, " "))})
	}
	// Each version of its own when a file has several (or is not listed
	// above); a file's only version is on its file line.
	for _, id := range a.VersionIDs {
		if v := m.st.Versions[id]; !slices.Contains(a.Files, v.Path) || strings.Contains(m.versionsOf(a, v.Path), "–") {
			kids = append(kids, child{"version", styleDim.Render(v.Label()+" of ") + displayPath(path.Base(v.Path))})
		}
	}
	if a.Type == model.ActivityCommit {
		c := m.st.Commits[a.CommitSHA]
		kids = append(kids, child{"author", c.Author + " · parents " + strings.Join(c.Parents, " ")})
	}
	return append(lines, childLines(kids, w)...)
}

// child is one line nested under an expanded timeline row: what it is
// ("file", "tool", ...) and its text.
type child struct{ kind, text string }

const (
	childLead  = "      " // up to the parent row's time column
	childGuide = 4        // "├── "
	childKind  = 9        // "reported "
)

// childRoom is the width left for a child's text in a w-cell pane.
func childRoom(w int) int {
	return max(w-len(childLead)-childGuide-childKind, 8)
}

// childLines nests children under their row: a tree guide starting at the
// parent's time column ("├── ", "└── " for the last), the kind as a dim
// label, then the text, cut with "…" at the right edge (never wrapped).
func childLines(kids []child, w int) []string {
	out := make([]string, len(kids))
	for i, c := range kids {
		guide := "├── "
		if i == len(kids)-1 {
			guide = "└── "
		}
		kind := fmt.Sprintf("%-*s", childKind, c.kind)
		out[i] = ansi.Truncate(childLead+styleDim.Render(guide+kind)+c.text, w, "…")
	}
	return out
}

// activityWhat describes an activity within room cells.
func (m *Model) activityWhat(a model.Activity, room int) string {
	kind := ""
	if a.HeadKind != "" {
		kind = gitStyle(headClass(a.HeadKind)).Render("["+a.HeadKind+"]") + " "
	}
	if its := m.st.ActivityInteractions(a); a.Type == model.ActivityAgent && len(its) > 0 {
		if _, sub, ok := subagentOf(a.ID); ok {
			r, _ := its[0].Run(sub)
			return subagentSummary(its[0], r, room)
		}
		return turnSummary(its[0], room)
	}
	switch a.Type {
	case model.ActivityCommit:
		return kind + styleHistory.Render(a.CommitSHA) + " " + commitSummary(a)
	case model.ActivityAgent, model.ActivityHead:
		return kind + a.Summary
	}
	if len(a.Files) == 1 && len(m.rowMembers(a.ID)) > 1 {
		// A run of saves of one file: "attrib.go v8–v10".
		first, last := m.st.Versions[a.VersionIDs[0]], m.st.Versions[a.VersionIDs[len(a.VersionIDs)-1]]
		span := first.Label() + "–" + last.Label()
		return stylePath(shortenPath(a.Files[0], max(room-ansi.StringWidth(span)-1, 8))) + " " + styleDim.Render(span)
	}
	if len(a.Files) > 1 {
		return m.filesWhat(a, room)
	}
	var parts []string
	if len(a.Files) == 1 {
		parts = append(parts, stylePath(shortenPath(a.Files[0], max(room-4, 8))))
	}
	for _, id := range a.VersionIDs {
		parts = append(parts, styleDim.Render(m.st.Versions[id].Label()))
	}
	return strings.Join(parts, " ")
}

// filesWhat describes an activity of several files, each with the
// versions it produced: "2 files: docs/a.md v1, docs/b.md v3", with base
// names when the paths do not fit room.
// Only the files that could fit are named (each takes at least three
// columns with its separator); "…" stands for the rest.
func (m *Model) filesWhat(a model.Activity, room int) string {
	files := a.Files
	if n := max(room, 0)/3 + 1; len(files) > n {
		files = files[:n]
	}
	join := func(name func(string) string) string {
		parts := make([]string, len(files), len(files)+1)
		for i, f := range files {
			parts[i] = stylePath(name(f)) + styleDim.Render(m.versionsOf(a, f))
		}
		if len(files) < len(a.Files) {
			parts = append(parts, "…")
		}
		return fmt.Sprintf("%d files: %s", len(a.Files), strings.Join(parts, ", "))
	}
	if s := join(displayPath); ansi.StringWidth(s) <= room {
		return s
	}
	tails := uniqueTails(files)
	return join(func(f string) string { return displayPath(tails[f]) })
}

// kindStyle colours a row's kind word by what it is: agent turns violet,
// commits amber (red when they rewrite history: an amend), HEAD moves by
// their class, saves and stages plain.
func kindStyle(a model.Activity) lipgloss.Style {
	switch a.Type {
	case model.ActivityAgent:
		return styleAgentKind
	case model.ActivityCommit:
		if headClass(a.HeadKind).Severity() > model.GitHistory.Severity() {
			return styleAlert
		}
		return styleHistory
	case model.ActivityHead:
		return gitStyle(headClass(a.HeadKind))
	}
	return lipgloss.NewStyle()
}

// uniqueTails maps each path to its shortest tail of segments no other
// path ends with: the base name, unless two share it
// (".agents/skills/x/SKILL.md", ".claude/skills/y/SKILL.md" → "x/SKILL.md",
// "y/SKILL.md").
func uniqueTails(paths []string) map[string]string {
	tail := func(p string, k int) string {
		parts := strings.Split(p, "/")
		return strings.Join(parts[max(len(parts)-k, 0):], "/")
	}
	out := map[string]string{}
	for _, p := range paths {
		n := strings.Count(p, "/") + 1
		for k := 1; k <= n; k++ {
			t := tail(p, k)
			if k == n || !slices.ContainsFunc(paths, func(o string) bool { return o != p && (o == t || strings.HasSuffix(o, "/"+t)) }) {
				out[p] = t
				break
			}
		}
	}
	return out
}

// versionsOf is " v3" (" v3–v5" for several) for the versions an activity
// produced of file f, empty when it produced none.
func (m *Model) versionsOf(a model.Activity, f string) string {
	var labels []string
	for _, id := range a.VersionIDs {
		if v := m.st.Versions[id]; v.Path == f {
			labels = append(labels, v.Label())
		}
	}
	switch len(labels) {
	case 0:
		return ""
	case 1:
		return " " + labels[0]
	}
	return " " + labels[0] + "–" + labels[len(labels)-1]
}

// legacyBackfill prefixed backfilled commit summaries recorded before the
// [pre] tag existed.
const legacyBackfill = "before monitoring: "

// commitSummary is a commit row's subject.
func commitSummary(a model.Activity) string {
	return strings.TrimPrefix(a.Summary, legacyBackfill)
}

func (m *Model) syncTimeline(w, h int) {
	p := m.pos(m.overview)
	items := m.timelineItems(w)
	if len(items) == 0 {
		return
	}
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.id
	}
	cur := indexOf(ids, p.cursor)
	if cur < 0 && p.cursor != "" {
		// The selected row is hidden (filtered out): it is kept, never
		// replaced by a passive update; j/k, g or f select again.
		if indexOf(ids, p.top) < 0 {
			p.top = ids[0]
		}
		return
	}
	if cur < 0 {
		cur = 0
		p.cursor = ids[0]
		items = m.timelineItems(w)
	}
	top := indexOf(ids, p.top)
	if top < 0 || top > cur {
		top = cur
	}
	for top < cur && linesBetween(items, top, cur) > h {
		top++
	}
	p.top = ids[top]
}

func linesBetween(items []timelineItem, from, to int) int {
	n := 0
	for i := from; i <= to; i++ {
		n += len(items[i].lines)
	}
	return n
}

// liveState labels the timeline header: live on the newest row, otherwise
// how many new rows wait above the cursor and the way back to them.
func (m *Model) liveState() string {
	if m.atNewest() {
		return styleGood.Render("● LIVE")
	}
	if rows, _ := m.newAbove(); rows > 0 {
		return styleWarn.Render(fmt.Sprintf("↑ %d new · g newest", rows))
	}
	return styleDim.Render("g newest")
}

func (m *Model) renderTimeline(w, h int) []string {
	title := "○ TIMELINE"
	if m.focus == paneTimeline {
		title = "● TIMELINE"
	}
	wt, _ := m.st.Worktree(m.overview)
	if wt == nil {
		return []string{styleTitle.Render(title)}
	}
	state := m.liveState()
	// The project / branch is cut first: the state stays whole.
	room := w - ansi.StringWidth(title) - ansi.StringWidth(state) - 2
	where := ansi.Truncate(wt.Project+" / "+wt.Branch, max(room, 0), "…")
	out := []string{spread(styleTitle.Render(title)+" "+where, state, w)}

	items := m.timelineItems(w)
	p := m.pos(m.overview)
	top := 0
	for i, it := range items {
		if it.id == p.top {
			top = i
		}
	}
	// A block that does not fit is cut, never dropped: its first (selectable)
	// line stays visible.
	var body []string
	shown := 0
	for i := top; i < len(items) && len(body) < h-2; i++ {
		body = append(body, items[i].lines[:min(len(items[i].lines), h-2-len(body))]...)
		shown++
	}
	info := fmt.Sprintf("HEAD %s · %s · filter: %s", wt.Head, wt.Path, m.filter)
	if top > 0 {
		info += fmt.Sprintf(" · ↑%d more", top)
	}
	if below := len(items) - top - shown; below > 0 {
		info += fmt.Sprintf(" · ↓%d more", below)
	}
	out = append(out, styleDim.Render(info))
	if len(items) == 0 {
		out = append(out, "  no activity matches filter: "+m.filter.String())
	}
	return append(out, body...)
}
