package ui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

// Agent monitoring in the UI: source tags on timeline rows, agent turn rows,
// the interaction screen and the adapter health in the status line.

// maxAuthor bounds a commit author shown as a timeline tag.
const maxAuthor = 16

// sourceTag names who made an activity, and how sure RepoLens is, as text:
// "reported·claude" (the agent reported the change), "during claude" or
// "during 2 sessions" (observed while agent turns ran), "observed" (git
// only), a commit's author, or the fixture source. Agent turn rows carry
// their provider in the row text and get no tag.
func (m *Model) sourceTag(a model.Activity) (string, lipgloss.Style) {
	src := string(a.Source)
	if a.Source == model.SourceUnknown || a.Source == model.SourceManual {
		src = "agent"
	}
	switch {
	case a.Type == model.ActivityAgent && len(m.st.ActivityInteractions(a)) > 0:
		return "", styleDim
	case a.Attribution == model.AttributionReported:
		return "reported·" + src, styleGood
	case a.Attribution == model.AttributionDuringTurn:
		if n := m.st.Sessions(a); n > 1 {
			return fmt.Sprintf("during %d sessions", n), styleInfo
		}
		return "during " + src, styleInfo
	case a.Type == model.ActivityCommit && a.Source != model.SourceClaude && a.Source != model.SourceCodex:
		if c, ok := m.st.Commits[a.CommitSHA]; ok && c.Author != "" {
			return ansi.Truncate(c.Author, maxAuthor, "…"), styleDim
		}
	}
	if a.Attribution == model.AttributionObserved || (m.live && a.Attribution == "" && a.Source == model.SourceUnknown) {
		return "observed", styleDim
	}
	return string(a.Source), styleDim
}

// agentKept reports whether the agent filter keeps an activity: agent turns
// and changes agents reported or made during their turns (fixtures: any
// agent source).
func agentKept(a model.Activity) bool {
	switch {
	case a.Type == model.ActivityAgent:
		return true
	case a.Attribution == model.AttributionReported || a.Attribution == model.AttributionDuringTurn:
		return true
	case a.Attribution == "":
		return a.Source == model.SourceClaude || a.Source == model.SourceCodex
	}
	return false
}

var turnStateStyles = map[model.TurnState]lipgloss.Style{
	model.TurnRunning: styleGood, model.TurnDone: styleDim, model.TurnFailed: styleWarn,
	model.TurnInterrupted: styleWarn, model.TurnUnknown: styleDim,
}

// turnTitle is "claude · turn 3".
func turnTitle(it model.Interaction) string {
	t := fmt.Sprintf("%s · turn %d", it.Provider, it.Seq)
	if it.Continuation {
		t += " (resumed)"
	}
	return t
}

// agentLabel names who ran the turn: the main agent's type, else its
// subagents' ("→ reviewer").
func agentLabel(it model.Interaction) string {
	if it.Agent != "" {
		return it.Agent
	}
	if len(it.Subagents) > 0 {
		return "→ " + strings.Join(it.Subagents, ", ")
	}
	return ""
}

// turnSummary describes a turn in one line of at most room cells:
// "claude · turn 3 · builder · 5 tools · 2 files reported · done". Less
// important words go first when it does not fit; the state stays.
func turnSummary(it model.Interaction, room int) string {
	tools := fmt.Sprintf("%d %s", len(it.Tools), plural(len(it.Tools), "tool"))
	build := func(label, reported string) string {
		parts := []string{turnTitle(it)}
		if label != "" {
			parts = append(parts, label)
		}
		parts = append(parts, tools)
		if reported != "" {
			parts = append(parts, reported)
		}
		return strings.Join(append(parts, string(it.State)), " · ")
	}
	label := agentLabel(it)
	n := len(it.Reported)
	long, short := "", ""
	if n > 0 {
		long, short = fmt.Sprintf("%d %s reported", n, plural(n, "file")), fmt.Sprintf("%d reported", n)
	}
	for _, s := range []string{build(label, long), build(label, short), build("", short)} {
		if ansi.StringWidth(s) <= room {
			return s
		}
	}
	return build("", short)
}

// agentChildren expands an agent turn row: the stored prompt, the files the
// turn reported in this worktree, and its tools, each text within room cells.
func (m *Model) agentChildren(a model.Activity, it model.Interaction, room int) []child {
	var kids []child
	if it.Prompt != "" {
		kids = append(kids, child{"prompt", ansi.Truncate(strings.Join(strings.Fields(it.Prompt), " "), room, "…")})
	}
	for _, f := range it.Reported {
		if f.Worktree == a.Worktree {
			kids = append(kids, child{"reported", shortenPath(f.Path, room-ansi.StringWidth(f.Op)-1) + " " + styleDim.Render(f.Op)})
		}
	}
	const maxTools = 5
	for i, tc := range it.Tools {
		if i == maxTools {
			kids = append(kids, child{"tool", styleDim.Render(fmt.Sprintf("… %d more (enter: details)", len(it.Tools)-maxTools))})
			break
		}
		kids = append(kids, child{"tool", ansi.Truncate(toolText(tc), room, "…")})
	}
	return kids
}

// toolText is "Bash rm old.go · exit 0" or "Write cart/total.go".
func toolText(tc model.ToolCall) string {
	t := tc.Tool
	if tc.Agent != "" {
		t += " [" + tc.Agent + "]"
	}
	switch {
	case tc.Summary != "":
		t += " " + tc.Summary
	case len(tc.Paths) > 0:
		var ps []string
		for _, p := range tc.Paths {
			ps = append(ps, p.Path)
		}
		t += " " + strings.Join(ps, ", ")
	}
	if tc.ExitCode != nil {
		t += fmt.Sprintf(" · exit %d", *tc.ExitCode)
	}
	if tc.Status == "failed" || tc.Status == "interrupted" {
		t += " · " + tc.Status
	}
	return t
}

// openInteraction pushes the interaction screen for an activity's turns,
// showing the first.
func (m *Model) openInteraction(a model.Activity) {
	var ids []string
	for _, it := range m.st.ActivityInteractions(a) {
		ids = append(ids, it.ID)
	}
	if len(ids) == 0 {
		return
	}
	delete(m.unacked, a.ID)
	m.stack = append(m.stack, screen{kind: screenInteraction, worktree: a.Worktree, files: ids})
}

// interactionKey: j/k pick a reported file (scrolling past the ends), enter
// opens its diff, n/p switch between the change's turns.
func (m *Model) interactionKey(s *screen, msg tea.KeyPressMsg) {
	k := m.keys
	it := m.st.Interactions[s.files[s.idx]]
	n := len(it.Reported)
	switch {
	case key.Matches(msg, k.NextFile) && s.idx < len(s.files)-1:
		s.idx, s.sel, s.scroll, s.note = s.idx+1, 0, 0, ""
	case key.Matches(msg, k.PrevFile) && s.idx > 0:
		s.idx, s.sel, s.scroll, s.note = s.idx-1, 0, 0, ""
	case key.Matches(msg, k.Down):
		if s.sel < n-1 {
			s.sel++
		} else {
			s.scroll++
		}
	case key.Matches(msg, k.Up):
		if s.sel > 0 {
			s.sel--
		} else {
			s.scroll--
		}
	case key.Matches(msg, k.Open) && n > 0:
		m.openReported(s, it, it.Reported[s.sel])
		return
	}
	lines, sel := m.interactionLayout(*s, m.width)
	h := m.bodyHeight()
	if sel >= 0 {
		s.scroll = min(max(s.scroll, sel-h+2), sel) // keep the selected file in view, above the "more" line
	}
	s.scroll = clampScroll(s.scroll, len(lines), h)
}

// openReported shows the diff of the version a reported file had when the
// turn ended (the newest observed during it), else its newest version.
func (m *Model) openReported(s *screen, it model.Interaction, f model.ReportedFile) {
	if f.Worktree == "" {
		s.note = f.Path + " is not in a monitored checkout"
		return
	}
	end := it.End
	if end.IsZero() {
		end = m.now
	}
	var best model.FileVersion
	found := false
	for _, v := range m.st.Versions {
		if v.Worktree != f.Worktree || v.Path != f.Path || v.ObservedAt.Before(it.Start.Add(-turnSlack)) || v.ObservedAt.After(end.Add(turnSlack)) {
			continue
		}
		if !found || v.Seq > best.Seq {
			best, found = v, true
		}
	}
	if !found {
		best, found = m.st.LatestVersion(f.Worktree, f.Path)
	}
	if !found {
		s.note = "no version of " + f.Path + " was observed"
		return
	}
	s.note = ""
	m.stack = append(m.stack, screen{kind: screenDiff, worktree: f.Worktree, files: []string{best.ID}, context: defaultContext})
}

// turnSlack is how far around a turn a version still counts as its result.
const turnSlack = 2 * time.Second

// interactionLayout renders the interaction screen and returns the line of
// the selected reported file (-1: none).
func (m *Model) interactionLayout(s screen, w int) ([]string, int) {
	it, ok := m.st.Interactions[s.files[s.idx]]
	if !ok {
		return []string{styleTitle.Render("AGENT TURN"), "not loaded"}, -1
	}
	where := ""
	if wt, ok := m.st.Worktree(s.worktree); ok {
		where = " · " + wt.Project + " / " + wt.Branch
	}
	title := strings.ToUpper(turnTitle(it)) + where
	if len(s.files) > 1 {
		title += fmt.Sprintf(" · %d/%d", s.idx+1, len(s.files))
	}
	lines := []string{styleTitle.Render(title)}

	var info []string
	if l := agentLabel(it); l != "" {
		info = append(info, l)
	}
	info = append(info, turnStateStyles[it.State].Render(string(it.State)))
	span := m.clock(it.Start) + "–"
	if !it.End.IsZero() {
		span += it.End.Format("15:04:05") + " (" + it.End.Sub(it.Start).Round(time.Second).String() + ")"
	}
	info = append(info, span, "session "+shortID(it.SessionID))
	lines = append(lines, strings.Join(info, " · "))

	text := max(w-9, 10)
	if it.Prompt == "" && it.Response == "" {
		repo := "<repo>"
		if wt, ok := m.st.Worktree(s.worktree); ok {
			repo = wt.Project
		}
		lines = append(lines, "prompt   "+styleDim.Render("not stored (repolens agent-text "+repo+" on)"))
	} else {
		lines = append(lines, labelled("prompt   ", it.Prompt, text, 3)...)
		lines = append(lines, labelled("response ", it.Response, text, 3)...)
	}

	lines = append(lines, "", styleTitle.Render(fmt.Sprintf("TOOLS (%d)", len(it.Tools))))
	const maxTools = 12
	for i, tc := range it.Tools {
		if i == maxTools {
			lines = append(lines, styleDim.Render(fmt.Sprintf("  … %d more", len(it.Tools)-maxTools)))
			break
		}
		lines = append(lines, "  "+tc.At.Format("15:04:05")+"  "+ansi.Truncate(toolText(tc), max(w-12, 8), "…"))
	}

	heading := fmt.Sprintf("REPORTED FILES (%d)", len(it.Reported))
	if len(it.Reported) > 0 {
		heading += styleDim.Render(" · enter: diff")
	}
	lines = append(lines, "", styleTitle.Render(heading))
	sel := -1
	reported := map[string]bool{}
	for i, f := range it.Reported {
		marker := "  "
		if i == s.sel {
			marker, sel = "▸ ", len(lines)
		}
		p := f.Path
		if f.From != "" {
			p += " ← " + f.From
		}
		line := fmt.Sprintf("%s%-7s %s", marker, f.Op, shortenPath(p, max(w-12, 8)))
		if f.Excluded {
			line += " " + label(styleDim, "excluded")
		}
		if f.Worktree != s.worktree {
			line += " " + styleDim.Render(m.worktreeName(f.Worktree))
		}
		if i == s.sel {
			line = selectRow(line, w)
		}
		lines = append(lines, line)
		reported[f.Worktree+"\x00"+f.Path] = true
	}

	lines = append(lines, "", styleTitle.Render("ALSO CHANGED DURING THIS TURN"))
	var commits []model.Activity
	also := 0
	seen := map[string]bool{}
	for _, a := range m.st.TurnActivities(it.ID) {
		switch a.Type {
		case model.ActivityCommit:
			commits = append(commits, a)
			continue
		case model.ActivitySave, model.ActivityStage:
		default:
			continue
		}
		tag, style := m.sourceTag(a)
		for _, f := range a.Files {
			k := a.Worktree + "\x00" + f
			if reported[k] || seen[k] {
				continue
			}
			seen[k] = true
			also++
			lines = append(lines, spread("  "+shortenPath(f, max(w-24, 8)), style.Render("("+tag+")"), w))
		}
	}
	if also == 0 {
		lines = append(lines, styleDim.Render("  nothing else observed"))
	}
	if len(commits) > 0 {
		lines = append(lines, "", styleTitle.Render("COMMITS"))
		for _, c := range commits {
			lines = append(lines, "  "+c.CommitSHA+" "+commitSummary(c))
		}
	}
	if s.note != "" {
		lines = append(lines, "", styleWarn.Render(s.note))
	}
	return lines, sel
}

func (m *Model) renderInteraction(s screen, w, h int) []string {
	lines, _ := m.interactionLayout(s, w)
	out := window(nil, lines, s.scroll, h)
	if below := len(lines) - s.scroll - h; below > 0 && h > 1 {
		out[h-1] = styleDim.Render(fmt.Sprintf("  ↓ %d more %s (j)", below+1, plural(below+1, "line")))
	}
	return out
}

// worktreeName is "(project / branch)", or "(outside monitored checkouts)".
func (m *Model) worktreeName(id string) string {
	if wt, ok := m.st.Worktree(id); ok {
		return "(" + wt.Project + " / " + wt.Branch + ")"
	}
	return "(outside monitored checkouts)"
}

// labelled word-wraps text after a label over at most n lines of width w.
func labelled(lbl, text string, w, n int) []string {
	if text == "" {
		return []string{lbl + styleDim.Render("—")}
	}
	wrapped := strings.Split(ansi.Wordwrap(strings.Join(strings.Fields(text), " "), w, ""), "\n")
	if len(wrapped) > n {
		wrapped = wrapped[:n]
		wrapped[n-1] = ansi.Truncate(wrapped[n-1]+" …", w, "…")
	}
	pad := strings.Repeat(" ", len(lbl))
	for i := range wrapped {
		if i == 0 {
			wrapped[i] = lbl + wrapped[i]
		} else {
			wrapped[i] = pad + wrapped[i]
		}
	}
	return wrapped
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// agentStatus is the status line's adapter health: "agents: claude 12s ·
// codex —" (time since each provider's last event, "—" never), with "!"
// after a provider whose events could not be read and "spool !" when the
// spool dropped events or a drain failed.
func (m *Model) agentStatus() string {
	type seen struct {
		last time.Time
		bad  bool
	}
	providers := map[string]*seen{"claude": {}, "codex": {}}
	spoolBad := false
	for _, h := range m.health {
		name := h.Client
		if name == "codex-exec" {
			name = "codex"
		}
		p, ok := providers[name]
		if !ok {
			spoolBad = spoolBad || h.Drops > 0 || h.Errors > 0
			continue
		}
		if h.LastEvent.After(p.last) {
			p.last = h.LastEvent
		}
		p.bad = p.bad || h.Drops > 0 || h.Errors > 0
	}
	var parts []string
	for _, name := range []string{"claude", "codex"} {
		p := providers[name]
		age := "—"
		if !p.last.IsZero() {
			age = shortAge(m.now.Sub(p.last))
		}
		part := name + " " + age
		if p.bad {
			part += " " + styleWarn.Render("!")
		}
		parts = append(parts, part)
	}
	if spoolBad {
		parts = append(parts, "spool "+styleWarn.Render("!"))
	}
	return "agents: " + strings.Join(parts, " · ")
}

// shortAge is "12s", "5m", "3h" or "2d".
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
