package ui

import (
	"context"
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
		if m.onReview != nil {
			m.onReview(v.ID)
		}
		s.note = fmt.Sprintf("marked %s %s reviewed", displayPath(v.Path), v.Label())
	case m.live && key.Matches(msg, k.Newer):
		if id := m.newerOf(*s); id != "" {
			s.files[s.idx], s.scroll = id, 0
			s.note = "showing the newest version, " + m.st.Versions[id].Label()
		}
	case m.live && key.Matches(msg, k.Compare):
		s.compare, s.scroll = !s.compare, 0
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
	header = append(header, stylePathLines(wrapPath(v.Path, w))...)

	from, to := m.st.Comparison(v)
	base, baseLabel := m.compareBase(v)
	switch {
	case m.live && s.compare && base != "":
		from, to = baseLabel, v.Label()+" (observed "+v.ObservedAt.Format("15:04:05")+")"
	case m.live: // live diffs compare git states, not earlier versions
		from, to = v.From, v.To
	}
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
		hint := fmt.Sprintf("newer %s %s", latest.Label(), state)
		if m.live {
			hint += " · v to jump"
		}
		labels = append(labels, label(styleNew, hint))
	}
	for _, tag := range m.diffTags(s, v, base) {
		labels = append(labels, label(styleDim, tag))
	}
	for _, p := range wt.DirtyAtStart {
		if p == v.Path {
			labels = append(labels, label(styleInfo, baselineLabel(*wt)))
		}
	}
	labels = append(labels, styleDim.Render(fmt.Sprintf("context %d", s.context)))
	header = append(header, strings.Join(labels, " "))
	if s.note != "" {
		header = append(header, styleGood.Render(s.note))
	}
	header = append(header, styleDim.Render(strings.Repeat("─", w)))
	if m.live && s.compare {
		if base == "" {
			return header, []string{styleDim.Render("  no earlier version to compare with")}
		}
		return header, renderDiffBody(v.Path, m.comparedDiff(v.ID, base), s.context)
	}
	if !present(v.StagedDiff) {
		return header, renderDiffBody(v.Path, v.Diff, s.context)
	}
	body = append(body, styleInfo.Render("HEAD → index (staged)"))
	body = append(body, renderDiffBody(v.Path, v.StagedDiff, s.context)...)
	second := "Index → working tree (unstaged)"
	if v.WorkingUntracked {
		second = "Untracked file in the working tree"
	}
	body = append(body, "", styleInfo.Render(second))
	if !present(v.Diff) {
		return header, append(body, styleDim.Render("  no unstaged changes"))
	}
	return header, append(body, renderDiffBody(v.Path, v.Diff, s.context)...)
}

// present reports whether a diff side has something to show: hunks, a
// pending load or a reason it cannot be shown.
func present(d model.Diff) bool { return d.Lazy || d.Unavailable != "" || len(d.Hunks) > 0 }

func commitState(v model.FileVersion) string {
	switch v.State {
	case model.Staged:
		return "staged, not committed"
	case model.PartiallyStaged:
		return "partially staged, not committed"
	case model.Committed:
		return "committed in " + v.CommitSHA
	case model.Untracked:
		return "untracked, not committed"
	case model.Resolved:
		return "no longer changed"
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
	if d.Lazy {
		return []string{styleDim.Render("  loading…")}
	}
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

// diffLoadedMsg carries a lazy diff loaded by the live source.
type diffLoadedMsg struct {
	key     string
	version string // version ID; empty for a commit file
	staged  bool
	sha     string // commit file
	path    string
	base    string // version comparison: the version compared against
	diff    model.Diff
}

func (m *Model) diffLoaded(msg diffLoadedMsg) {
	delete(m.inflight, msg.key)
	if msg.base != "" {
		m.compared[msg.version+"|"+msg.base] = msg.diff
		return
	}
	if msg.version != "" {
		m.st.SetVersionDiff(msg.version, msg.staged, msg.diff)
		return
	}
	m.st.SetCommitFileDiff(msg.sha, msg.path, msg.diff)
}

// loadCurrent requests the lazy sides of the file shown on the top detail
// screen, once each while a load is in flight.
func (m *Model) loadCurrent() tea.Cmd {
	if m.loadDiff == nil || len(m.stack) == 0 {
		return nil
	}
	top := m.stack[len(m.stack)-1]
	var cmds []tea.Cmd
	switch top.kind {
	case screenDiff:
		v := m.st.Versions[top.files[top.idx]]
		req := model.DiffRequest{Worktree: v.Worktree, Path: v.Path, VersionSeq: v.Seq, VersionID: v.ID}
		if top.compare {
			if base, _ := m.compareBase(v); base != "" && m.comparedDiff(v.ID, base).Lazy {
				r := req
				r.Side, r.Base = model.SidePrior, base
				cmds = append(cmds, m.load(r, diffLoadedMsg{version: v.ID, base: base}))
			}
			break
		}
		if v.StagedDiff.Lazy {
			r := req
			r.Side, r.OrigPath = model.SideStaged, v.OrigPath
			if r.OrigPath == "" {
				r.OrigPath = m.origPath(v.Worktree, v.Path)
			}
			cmds = append(cmds, m.load(r, diffLoadedMsg{version: v.ID, staged: true}))
		}
		if v.Diff.Lazy {
			r := req
			r.Side = model.SideUnstaged
			if v.State == model.Untracked || v.WorkingUntracked {
				r.Side = model.SideUntracked
			}
			cmds = append(cmds, m.load(r, diffLoadedMsg{version: v.ID}))
		}
	case screenCommit:
		c := m.st.Commits[top.sha]
		if top.idx < len(c.Files) && c.Files[top.idx].Diff.Lazy {
			f := c.Files[top.idx]
			r := model.DiffRequest{Worktree: c.Worktree, Path: f.Path, Commit: c.SHA, Side: model.SideCommit}
			cmds = append(cmds, m.load(r, diffLoadedMsg{sha: c.SHA, path: f.Path}))
		}
	}
	return tea.Batch(cmds...)
}

// load returns a command loading one diff, or nil when it is in flight.
func (m *Model) load(req model.DiffRequest, msg diffLoadedMsg) tea.Cmd {
	msg.key = fmt.Sprintf("%s|%s|%t|%s|%s|%s", msg.version, msg.sha, msg.staged, msg.path, req.Path, msg.base)
	if m.inflight[msg.key] {
		return nil
	}
	m.inflight[msg.key] = true
	load := m.loadDiff
	return func() tea.Msg {
		msg.diff = load(context.Background(), req)
		return msg
	}
}

// origPath is the rename source of a path in the worktree's status.
func (m *Model) origPath(worktree, path string) string {
	if w, ok := m.st.Worktree(worktree); ok {
		for _, f := range w.Status {
			if f.Path == path {
				return f.OrigPath
			}
		}
	}
	return ""
}

// newerOf is the ID of the newest version of the shown file's path when it
// is newer than the one shown, else "".
func (m *Model) newerOf(s screen) string {
	v := m.st.Versions[s.files[s.idx]]
	if latest, ok := m.st.LatestVersion(v.Worktree, v.Path); ok && latest.Seq > v.Seq {
		return latest.ID
	}
	return ""
}

// compareBase is the version v is compared with in comparison mode: the
// reviewed version when it is older, else the prior one ("" for a first
// version), with its label.
func (m *Model) compareBase(v model.FileVersion) (id, lbl string) {
	if r, ok := m.st.ReviewedVersion(v.Worktree, v.Path); ok {
		if rv, ok := m.st.Versions[r]; ok && rv.Seq < v.Seq {
			return r, "Reviewed " + rv.Label()
		}
	}
	if v.Seq <= 1 {
		return "", ""
	}
	id = model.VersionID(v.Worktree, v.Path, v.Seq-1)
	if pv, ok := m.st.Versions[id]; ok {
		return id, fmt.Sprintf("%s (observed %s)", pv.Label(), pv.ObservedAt.Format("15:04:05"))
	}
	return id, fmt.Sprintf("v%d", v.Seq-1)
}

// comparedDiff is the loaded comparison of a version with base, lazy until
// it is.
func (m *Model) comparedDiff(version, base string) model.Diff {
	if d, ok := m.compared[version+"|"+base]; ok {
		return d
	}
	return model.Diff{Lazy: true}
}

// diffTags lists where the shown diffs come from ("frozen 14:20", "live").
func (m *Model) diffTags(s screen, v model.FileVersion, base string) []string {
	sides := []model.Diff{v.StagedDiff, v.Diff}
	if s.compare && base != "" {
		sides = []model.Diff{m.comparedDiff(v.ID, base)}
	}
	var tags []string
	for _, d := range sides {
		if d.Tag != "" && !containsStr(tags, d.Tag) {
			tags = append(tags, d.Tag)
		}
	}
	return tags
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
