package ui

import (
	"fmt"
	"slices"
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
		return "reported·" + src, styleReported
	case a.Attribution == model.AttributionDuringTurn:
		if n := m.st.Sessions(a); n > 1 {
			return fmt.Sprintf("during %d sessions", n), styleDuring
		}
		return "during " + src, styleDuring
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

// stateStyle colours a turn state: running green, failed or interrupted
// red, unknown dim, done plain.
func stateStyle(st model.TurnState) lipgloss.Style {
	switch st {
	case model.TurnRunning:
		return styleRunning
	case model.TurnFailed, model.TurnInterrupted:
		return styleAlert
	case model.TurnUnknown:
		return styleDim
	}
	return lipgloss.NewStyle()
}

// withState colours the state that ends a summary line (fitParts keeps it
// last; a state cut to fit stays plain).
func withState(s string, st model.TurnState) string {
	if !strings.HasSuffix(s, string(st)) {
		return s
	}
	return s[:len(s)-len(st)] + stateStyle(st).Render(string(st))
}

// turnTitle is "claude · turn 3".
func turnTitle(it model.Interaction) string {
	t := fmt.Sprintf("%s · turn %d", it.Provider, it.Seq)
	if it.Continuation {
		t += " (resumed)"
	}
	return t
}

// turnHead is turnTitle with the turn's model: "claude (sonnet-4-5) ·
// turn 3" (see shortModel).
func turnHead(it model.Interaction) string {
	m := shortModel(it.Provider, it.Model)
	if m == "" {
		return turnTitle(it)
	}
	t := fmt.Sprintf("%s (%s) · turn %d", it.Provider, m, it.Seq)
	if it.Continuation {
		t += " (resumed)"
	}
	return t
}

// shortModel is a model name as a turn row shows it: Anthropic's
// "claude-" prefix and release date cut ("claude-sonnet-4-5-20250929" →
// "sonnet-4-5"); any other name as it is ("gpt-5.2", "qwen3:32b"); empty
// when unknown or the provider's own name.
func shortModel(provider model.Source, name string) string {
	s := strings.TrimPrefix(name, "claude-")
	if i := strings.LastIndexByte(s, '-'); s != name && i > 0 && len(s)-i-1 == 8 && strings.Trim(s[i+1:], "0123456789") == "" {
		s = s[:i]
	}
	if s == "" || s == string(provider) {
		return ""
	}
	return s
}

// localCalls counts the turn's local model calls (all its agents').
func localCalls(it model.Interaction) int {
	n := 0
	for _, tc := range it.Tools {
		if tc.LocalLLM.Provider != "" {
			n++
		}
	}
	return n
}

// localTag is a tool's local model call as a label, "[ollama qwen3:32b]"
// (or "[ollama]" when the model is unknown), violet: it is agent work run
// on this machine. Empty for none.
func localTag(l model.LocalLLM) string {
	if l.Provider == "" {
		return ""
	}
	t := l.Provider
	if l.Model != "" {
		t += " " + l.Model
	}
	return label(styleAgentKind, t)
}

// agentLabel names who ran the turn: the main agent's type, else (turns
// recorded without subagent runs) its subagents' ("→ reviewer"). A main
// agent without a type of its own reports the provider ("claude"), which
// the title already names: no label.
func agentLabel(it model.Interaction) string {
	if it.Agent != "" && it.Agent != string(it.Provider) {
		return it.Agent
	}
	if len(it.Subagents) > 0 && len(it.Runs) == 0 {
		return "→ " + strings.Join(it.Subagents, ", ")
	}
	return ""
}

// turnSummary describes a turn in one line of at most room cells:
// "claude (sonnet-4-5) · turn 3 · builder · 5 tools · 1 local · +2
// subagents · 2 files reported · done" (tools of the main agent; subagents
// have rows of their own; local model calls of the whole turn). The label
// goes first when it does not fit, then the reported count, the model and
// the other counts; the state always stays.
func turnSummary(it model.Interaction, room int) string {
	n := len(runTools(it, ""))
	tools := fmt.Sprintf("%d %s", n, plural(n, "tool"))
	subs := ""
	if k := len(shownRuns(it)); k > 0 {
		subs = fmt.Sprintf("+%d %s", k, plural(k, "subagent"))
	}
	long, short := "", ""
	if k := len(it.Reported); k > 0 {
		long, short = fmt.Sprintf("%d %s reported", k, plural(k, "file")), fmt.Sprintf("%d reported", k)
	}
	parts := func(ps ...string) []string {
		var out []string
		for _, p := range ps {
			if p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	local := ""
	if k := localCalls(it); k > 0 {
		local = fmt.Sprintf("%d local", k)
	}
	head, title, label := turnHead(it), turnTitle(it), agentLabel(it)
	return withState(fitParts([][]string{
		parts(head, label, tools, local, subs, long),
		parts(head, label, tools, local, subs, short),
		parts(head, tools, local, subs, short),
		parts(head, tools, local, subs),
		parts(title, tools, local, subs),
		parts(title, tools, local),
		parts(title, tools),
		parts(title),
	}, string(it.State), room), it.State)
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
			kids = append(kids, child{"reported", stylePath(shortenPath(f.Path, room-ansi.StringWidth(f.Op)-1)) + " " + styleDim.Render(f.Op)})
		}
	}
	return append(kids, m.toolChildren(runTools(it, ""), room)...)
}

// toolChildren lists the first tool calls of an expanded turn or subagent
// row, each within room cells.
func (m *Model) toolChildren(tools []model.ToolCall, room int) []child {
	const maxTools = 5
	var kids []child
	for i, tc := range tools {
		if i == maxTools {
			kids = append(kids, child{"tool", styleDim.Render(fmt.Sprintf("… %d more (enter: details)", len(tools)-maxTools))})
			break
		}
		kids = append(kids, child{"tool", fitTool(tc, room)})
	}
	return kids
}

// fitTool is toolText within room cells: a line too long cuts its
// description with "…" and keeps the exit code and failed / interrupted
// status whole, unless room cannot hold them and one cell besides.
func fitTool(tc model.ToolCall, room int) string {
	status := toolStatus(tc)
	if sw := ansi.StringWidth(status); sw < room {
		return ansi.Truncate(toolHead(tc), room-sw, "…") + status
	}
	return ansi.Truncate(toolText(tc), room, "…")
}

// toolText is "Bash rm old.go · exit 0" or "Write cart/total.go"; a git
// operation's verb is coloured by its class, after a "[rewrite]" /
// "[discard]" tag when it can lose work and "↑" / "↓" for push / pull,
// and a local model call is tagged "[ollama qwen3:32b]" (marks and tags
// are kept ahead of the command, which is cut first). Failures are red.
func toolText(tc model.ToolCall) string { return toolHead(tc) + toolStatus(tc) }

// toolHead is toolText without its status: the tool, its git marks and
// its description.
func toolHead(tc model.ToolCall) string {
	t := tc.Tool // the agent that ran it heads its group in the interaction screen
	if marks := gitMarks(tc.GitOp); marks != "" {
		t += " " + marks
	}
	if tag := localTag(tc.LocalLLM); tag != "" {
		t += " " + tag
	}
	switch {
	case tc.Summary != "":
		t += " " + gitSummary(tc.Summary, tc.GitOp)
	case len(tc.Paths) > 0:
		var ps []string
		for _, p := range tc.Paths {
			ps = append(ps, stylePath(displayPath(p.Path)))
		}
		t += " " + strings.Join(ps, ", ")
	}
	return t
}

// toolStatus is " · exit N" and " · failed" / " · interrupted", red
// unless the exit is 0; empty when the call has neither.
func toolStatus(tc model.ToolCall) string {
	var t string
	if tc.ExitCode != nil {
		exit := fmt.Sprintf("exit %d", *tc.ExitCode)
		if *tc.ExitCode != 0 {
			exit = styleAlert.Render(exit)
		}
		t += " · " + exit
	}
	if tc.Status == "failed" || tc.Status == "interrupted" {
		t += " · " + styleAlert.Render(tc.Status)
	}
	return t
}

// gitMarks are the text marks of a git operation: "[rewrite]" or
// "[discard]" when it can lose work or change commits, "↑" for a push,
// "↓" for a pull.
func gitMarks(op model.GitOp) string {
	var marks []string
	if op.Class.Severity() > model.GitHistory.Severity() {
		marks = append(marks, "["+string(op.Class)+"]")
	}
	switch op.Verb {
	case "push":
		marks = append(marks, "↑")
	case "pull":
		marks = append(marks, "↓")
	}
	if len(marks) == 0 {
		return ""
	}
	return gitStyle(op.Class).Render(strings.Join(marks, " "))
}

// gitSummary colours the git verb in a tool's summary. A summary that
// does not show it (the agent's description) gets "git <verb> · " first.
func gitSummary(summary string, op model.GitOp) string {
	if op.Verb == "" {
		return summary
	}
	tool := "git"
	if op.Verb == ghPRVerb {
		tool = "gh"
	}
	if i := verbIndex(summary, tool, op.Verb); i >= 0 {
		return summary[:i] + gitStyle(op.Class).Render(op.Verb) + summary[i+len(op.Verb):]
	}
	return tool + " " + gitStyle(op.Class).Render(op.Verb) + " · " + summary
}

// ghPRVerb is the verb of `gh pr merge` (agent.GitOps).
const ghPRVerb = "pr merge"

// verbIndex finds verb where a command names it: as the subcommand right
// after the word tool and its options (`git -C dir push`), not as a word
// further on (`git commit -m "push it"`); -1 when absent.
func verbIndex(s, tool, verb string) int {
	for from := 0; ; {
		t := wordIndex(s, tool, from)
		if t < 0 {
			return -1
		}
		i := skipOptions(s, t+len(tool))
		if strings.HasPrefix(s[i:], verb) && (i+len(verb) == len(s) || strings.IndexByte(" \t'\";&|()", s[i+len(verb)]) >= 0) {
			return i
		}
		from = t + len(tool)
	}
}

// skipOptions is the index of the first word at or after i that is not
// a git global option (-C and -c take the next word).
func skipOptions(s string, i int) int {
	word := func(i int) (int, string) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		j := i
		for j < len(s) && s[j] != ' ' && s[j] != '\t' {
			j++
		}
		return i, s[i:j]
	}
	for {
		start, w := word(i)
		if !strings.HasPrefix(w, "-") {
			return start
		}
		i = start + len(w)
		if w == "-C" || w == "-c" || w == "--git-dir" || w == "--work-tree" {
			vs, v := word(i)
			i = vs + len(v)
		}
	}
}

// wordIndex is the first index ≥ from of w in s between word boundaries
// (start or end, a space, a quote, ; & | ( )).
func wordIndex(s, w string, from int) int {
	boundary := func(i int) bool {
		return i < 0 || i >= len(s) || strings.IndexByte(" \t'\";&|()", s[i]) >= 0
	}
	for i := from; i <= len(s)-len(w); i++ {
		j := strings.Index(s[i:], w)
		if j < 0 {
			return -1
		}
		i += j
		if boundary(i-1) && boundary(i+len(w)) {
			return i
		}
	}
	return -1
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
	s := screen{kind: screenInteraction, worktree: a.Worktree, files: ids}
	if _, sub, ok := subagentOf(a.ID); ok {
		// A subagent row opens its turn scrolled to the subagent's tools.
		lines, _, groups := m.interactionLayout(s, m.width)
		s.scroll = clampScroll(groups[sub], len(lines), m.bodyHeight())
	}
	m.stack = append(m.stack, s)
}

// interactionKey: j/k pick a reported file while it is in view, else
// scroll (the tools below are as long as they need), enter opens its diff,
// n/p switch between the change's turns.
func (m *Model) interactionKey(s *screen, msg tea.KeyPressMsg) {
	k := m.keys
	it := m.st.Interactions[s.files[s.idx]]
	order := reportedOrder(it, s.worktree)
	n := len(order)
	h := m.bodyHeight()
	_, selLine, _ := m.interactionLayout(*s, m.width)
	inView := selLine >= s.scroll && selLine < s.scroll+h-1
	moved := false
	switch {
	case key.Matches(msg, k.NextFile) && s.idx < len(s.files)-1:
		s.idx, s.sel, s.scroll, s.note = s.idx+1, 0, 0, ""
	case key.Matches(msg, k.PrevFile) && s.idx > 0:
		s.idx, s.sel, s.scroll, s.note = s.idx-1, 0, 0, ""
	case key.Matches(msg, k.Down):
		if s.sel < n-1 && inView {
			s.sel, moved = s.sel+1, true
		} else {
			s.scroll++
		}
	case key.Matches(msg, k.Up):
		if s.sel > 0 && inView {
			s.sel, moved = s.sel-1, true
		} else {
			s.scroll--
		}
	case key.Matches(msg, k.Open) && n > 0:
		m.openReported(s, it, it.Reported[order[s.sel]])
		return
	}
	lines, sel, _ := m.interactionLayout(*s, m.width)
	if moved && sel >= 0 {
		s.scroll = min(max(s.scroll, sel-h+2), sel) // keep the selected file in view, above the "more" line
	}
	s.scroll = clampScroll(s.scroll, len(lines), h)
}

// reportedOrder lists the turn's reported files (indices) as the screen
// shows them: those in the viewed worktree first.
func reportedOrder(it model.Interaction, worktree string) []int {
	var here, other []int
	for i, f := range it.Reported {
		if f.Worktree == worktree {
			here = append(here, i)
		} else {
			other = append(other, i)
		}
	}
	return append(here, other...)
}

// openReported shows the diff of the version a reported file had when the
// turn ended: the newest observed during it, else the newest observed
// within turnSlack of it (labelled with how far outside), else the newest
// observed before it, else (only later ones exist) the newest. A note
// under the diff heading says which of these it is.
func (m *Model) openReported(s *screen, it model.Interaction, f model.ReportedFile) {
	if f.Worktree == "" {
		s.note = displayPath(f.Path) + " is not in a monitored checkout"
		return
	}
	end := it.End
	if end.IsZero() {
		end = m.now
	}
	from, to := it.Start.Add(-turnSlack), end.Add(turnSlack)
	var during, near, before model.FileVersion
	var inTurn, nearTurn, upToEnd bool
	for _, v := range m.st.Versions {
		if v.Worktree != f.Worktree || v.Path != f.Path || v.ObservedAt.After(to) {
			continue
		}
		strict := !v.ObservedAt.Before(it.Start) && !v.ObservedAt.After(end)
		if strict && (!inTurn || v.Seq > during.Seq) {
			during, inTurn = v, true
		}
		if !strict && !v.ObservedAt.Before(from) && (!nearTurn || v.Seq > near.Seq) {
			near, nearTurn = v, true
		}
		if !upToEnd || v.Seq > before.Seq {
			before, upToEnd = v, true
		}
	}
	var best model.FileVersion
	var why string
	switch {
	case inTurn:
		best, why = during, "newest version during this turn"
	case nearTurn && near.ObservedAt.After(end):
		best, why = near, "observed "+ceilSeconds(near.ObservedAt.Sub(end))+" after the turn ended"
	case nearTurn:
		best, why = near, "observed "+ceilSeconds(it.Start.Sub(near.ObservedAt))+" before the turn started"
	case upToEnd:
		best, why = before, "none observed during this turn; version before it"
	default:
		v, ok := m.st.LatestVersion(f.Worktree, f.Path)
		if !ok {
			s.note = "no version of " + displayPath(f.Path) + " was observed"
			return
		}
		best, why = v, "none up to this turn's end; newest, observed later"
	}
	s.note = ""
	m.stack = append(m.stack, screen{kind: screenDiff, worktree: f.Worktree, files: []string{best.ID}, context: defaultContext,
		note: best.Label() + ": " + why})
}

// ceilSeconds is d in whole seconds, rounded up ("1s").
func ceilSeconds(d time.Duration) string {
	return (d + time.Second - 1).Truncate(time.Second).String()
}

// turnSlack is how far around a turn a version still counts as its result.
const turnSlack = 2 * time.Second

// interactionLayout renders the interaction screen and returns the line of
// the selected reported file (-1: none) and the line heading each
// subagent's tools (by subagent ID).
func (m *Model) interactionLayout(s screen, w int) ([]string, int, map[string]int) {
	groups := map[string]int{}
	it, ok := m.st.Interactions[s.files[s.idx]]
	if !ok {
		return []string{styleTitle.Render("AGENT TURN"), "not loaded"}, -1, groups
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
	info = append(info, stateStyle(it.State).Render(string(it.State)))
	span := m.clock(it.Start) + "–"
	if !it.End.IsZero() {
		span += it.End.Format("15:04:05") + " (" + it.End.Sub(it.Start).Round(time.Second).String() + ")"
	}
	info = append(info, span, "session "+shortID(it.SessionID))
	lines = append(lines, strings.Join(info, " · "))
	if l := modelLine(it); l != "" {
		lines = append(lines, ansi.Truncate(l, w, "…"))
	}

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
	for _, c := range m.resumedAfter(it) {
		lines = append(lines, styleDim.Render("subagent result received "+c.End.Format("15:04:05")))
	}

	heading := fmt.Sprintf("REPORTED FILES (%d)", len(it.Reported))
	if len(it.Reported) > 0 {
		heading += styleDim.Render(" · enter: diff")
	}
	lines = append(lines, "", styleTitle.Render(heading))
	sel := -1
	reported := map[string]bool{}
	for i, ri := range reportedOrder(it, s.worktree) {
		f := it.Reported[ri]
		marker := "  "
		if i == s.sel {
			marker, sel = "▸ ", len(lines)
		}
		p := f.Path
		if f.From != "" {
			p += " ← " + f.From
		}
		shown := shortenPath(p, max(w-12, 8))
		if f.From == "" {
			shown = stylePath(shown)
		}
		line := fmt.Sprintf("%s%s%s %s", marker, styleReported.Render(f.Op), strings.Repeat(" ", max(7-len(f.Op), 0)), shown)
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
	changes, commits := m.turnChanges(it, reported)
	if len(changes[s.worktree]) == 0 {
		lines = append(lines, styleDim.Render("  nothing else observed here"))
	}
	lines = append(lines, m.changeLines(changes[s.worktree], "  ", w)...)
	var others []string
	for wt := range changes {
		if wt != s.worktree {
			others = append(others, wt)
		}
	}
	slices.Sort(others)
	if len(others) > 0 {
		lines = append(lines, styleDim.Render("  in other worktrees"))
		for _, wt := range others {
			lines = append(lines, "    "+strings.Trim(m.worktreeName(wt), "()"))
			lines = append(lines, m.changeLines(changes[wt], "      ", w)...)
		}
	}
	if len(commits) > 0 {
		lines = append(lines, "", styleTitle.Render("COMMITS"))
		for _, c := range commits {
			lines = append(lines, "  "+styleHistory.Render(c.CommitSHA)+" "+commitSummary(c))
		}
	}

	lines = append(lines, "", styleTitle.Render(fmt.Sprintf("TOOLS (%d)", len(it.Tools))))
	toolLine := func(tc model.ToolCall, indent string) string {
		return indent + tc.At.Format("15:04:05") + "  " + fitTool(tc, max(w-10-len(indent), 8))
	}
	if len(it.Runs) == 0 {
		for _, tc := range it.Tools {
			lines = append(lines, toolLine(tc, "  "))
		}
	} else {
		main := runTools(it, "")
		head := "main"
		if it.Agent != "" {
			head = it.Agent
		}
		lines = append(lines, fmt.Sprintf("  %s · %d %s", head, len(main), plural(len(main), "tool")))
		for _, tc := range main {
			lines = append(lines, toolLine(tc, "    "))
		}
		for _, r := range it.Runs {
			tools := runTools(it, r.ID)
			st := runState(it, r)
			groups[r.ID] = len(lines)
			lines = append(lines, fmt.Sprintf("  %s · %d %s · %s", runName(r), len(tools), plural(len(tools), "tool"),
				stateStyle(st).Render(string(st))))
			for _, tc := range tools {
				lines = append(lines, toolLine(tc, "    "))
			}
		}
	}
	if s.note != "" {
		lines = append(lines, "", styleWarn.Render(s.note))
	}
	return lines, sel, groups
}

// modelLine is the interaction screen's models line: "model
// claude-sonnet-4-5-20250929 · local ollama qwen3:8b ×2, ollama"; empty
// when the turn names neither.
func modelLine(it model.Interaction) string {
	var parts []string
	if it.Model != "" {
		parts = append(parts, "model "+it.Model)
	}
	var order []string
	count := map[string]int{}
	for _, tc := range it.Tools {
		if tc.LocalLLM.Provider == "" {
			continue
		}
		k := strings.TrimSpace(tc.LocalLLM.Provider + " " + tc.LocalLLM.Model)
		if count[k] == 0 {
			order = append(order, k)
		}
		count[k]++
	}
	if len(order) > 0 {
		var calls []string
		for _, k := range order {
			c := styleAgentKind.Render(k)
			if count[k] > 1 {
				c += fmt.Sprintf(" ×%d", count[k])
			}
			calls = append(calls, c)
		}
		parts = append(parts, "local "+strings.Join(calls, ", "))
	}
	return strings.Join(parts, " · ")
}

// changeEntry is one file changed during a turn: its path and source tag.
type changeEntry struct {
	path, tag string
	style     lipgloss.Style
}

// turnChanges groups the saves and stages during a turn (files it did not
// report) by worktree, and lists its commits.
func (m *Model) turnChanges(it model.Interaction, reported map[string]bool) (map[string][]changeEntry, []model.Activity) {
	changes := map[string][]changeEntry{}
	var commits []model.Activity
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
			changes[a.Worktree] = append(changes[a.Worktree], changeEntry{f, tag, style})
		}
	}
	return changes, commits
}

func (m *Model) changeLines(es []changeEntry, indent string, w int) []string {
	var out []string
	for _, e := range es {
		out = append(out, spread(indent+stylePath(shortenPath(e.path, max(w-22-len(indent), 8))), e.style.Render("("+e.tag+")"), w))
	}
	return out
}

// resumedAfter lists the tool-less continuation turns that follow it in its
// session (a background subagent's result coming back), up to the next
// turn the user prompted.
func (m *Model) resumedAfter(it model.Interaction) []model.Interaction {
	var next []model.Interaction
	for _, o := range m.st.Interactions {
		if o.Provider == it.Provider && o.SessionID == it.SessionID && o.Seq > it.Seq {
			next = append(next, o)
		}
	}
	slices.SortFunc(next, func(a, b model.Interaction) int { return a.Seq - b.Seq })
	var out []model.Interaction
	for _, o := range next {
		if !o.Continuation {
			break
		}
		if len(o.Tools) == 0 {
			out = append(out, o)
		}
	}
	return out
}

func (m *Model) renderInteraction(s screen, w, h int) []string {
	lines, _, _ := m.interactionLayout(s, w)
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
