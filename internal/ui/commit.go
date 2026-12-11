package ui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

func (m *Model) commitKey(s *screen, msg tea.KeyPressMsg) {
	k := m.keys
	files := len(m.st.Commits[s.sha].Files)
	switch {
	case key.Matches(msg, k.Timeline):
		m.toTimeline(s.sha)
		return
	case key.Matches(msg, k.NextFile) && s.idx < files-1:
		s.idx, s.scroll = s.idx+1, 0
	case key.Matches(msg, k.PrevFile) && s.idx > 0:
		s.idx, s.scroll = s.idx-1, 0
	default:
		m.detailCommonKey(s, msg)
	}
	header, body := m.commitLayout(*s, m.width, m.bodyHeight())
	s.scroll = clampScroll(s.scroll, len(body), m.bodyHeight()-len(header))
}

// toTimeline closes every detail screen and shows the commit on its
// worktree's timeline.
func (m *Model) toTimeline(sha string) {
	c := m.st.Commits[sha]
	m.stack = nil
	m.overview = c.Worktree
	m.focus = paneTimeline
	m.following = false // reading this commit, not the newest row
	for _, a := range m.st.Timeline(c.Worktree) {
		if a.CommitSHA == sha {
			m.pos(c.Worktree).cursor = a.ID
		}
	}
}

func (m *Model) commitSource(sha string) model.Source {
	for _, a := range m.st.Activities {
		if a.CommitSHA == sha {
			return a.Source
		}
	}
	return model.SourceUnknown
}

// commitLayout returns the fixed heading and the scrollable patch of a commit
// shown in h rows. The file list is bounded so the patch always gets room.
func (m *Model) commitLayout(s screen, w, h int) (header, body []string) {
	c := m.st.Commits[s.sha]
	wt, _ := m.st.Worktree(c.Worktree)
	header = append(header,
		styleTitle.Render(fmt.Sprintf("COMMIT %s · %s / %s", c.SHA, wt.Project, wt.Branch)),
		styleTitle.Render(c.Subject),
		fmt.Sprintf("author %s · %s · source %s", c.Author, m.clock(c.Time), m.commitSource(c.SHA)),
	)
	parents := "parents " + strings.Join(c.Parents, " ")
	if c.Backfilled {
		parents += " · " + label(styleDim, "before monitoring")
	}
	if c.IsMerge() {
		parents += " · " + label(styleInfo, "merge: compared with first parent "+c.Parents[0])
	}
	header = append(header, parents, fmt.Sprintf("changed %d files:", len(c.Files)))
	from, to := fileWindow(len(c.Files), s.idx, max(3, (h-len(header)-1)/2))
	if from > 0 {
		header = append(header, styleDim.Render(fmt.Sprintf("    ↑%d more", from)))
	}
	for i := from; i < to; i++ {
		marker := "  "
		if i == s.idx {
			marker = "▸ "
		}
		header = append(header, "  "+marker+stylePath(shortenPath(c.Files[i].Path, w-4)))
	}
	if below := len(c.Files) - to; below > 0 {
		header = append(header, styleDim.Render(fmt.Sprintf("    ↓%d more", below)))
	}
	if len(c.Files) == 0 {
		return header, nil
	}
	f := c.Files[s.idx]
	sep := fmt.Sprintf("── %s (file %d/%d) · context %d ", shortenPath(f.Path, w/2), s.idx+1, len(c.Files), s.context)
	sep += strings.Repeat("─", max(0, w-ansi.StringWidth(sep)))
	header = append(header, styleDim.Render(fit(sep, w)))
	return header, renderDiffBody(f.Path, f.Diff, s.context)
}

// fileWindow returns the range of n files to list in at most rows lines
// (including "more" markers), keeping the selected file idx in view.
func fileWindow(n, idx, rows int) (from, to int) {
	if n <= rows {
		return 0, n
	}
	shown := max(1, rows-2) // room for both markers
	from = max(0, min(idx-shown/2, n-shown))
	return from, from + shown
}

func (m *Model) renderCommit(s screen, w, h int) []string {
	header, body := m.commitLayout(s, w, h)
	return window(header, body, s.scroll, h)
}
