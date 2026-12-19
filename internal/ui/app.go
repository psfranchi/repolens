// Package ui is the RepoLens Bubble Tea interface. It renders a model.State
// and never touches Git, the filesystem or storage: data comes from fixture
// scenarios or, live, as model.Update messages plus a LoadDiff function.
package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

// autoResume is how long an implicit pause (moving off the newest row,
// coming back from a commit) lasts without moving in the timeline before
// following resumes. A pause with f lasts until the user resumes.
const autoResume = 8 * time.Second

// wideWidth is the width from which the overview and timeline sit side by side.
const wideWidth = 100

type pane int

const (
	paneOverview pane = iota
	paneTimeline
)

type screenKind int

const (
	screenDiff screenKind = iota
	screenCommit
	screenHelp
	screenInteraction
)

// screen is a full-width detail pushed over the list. Popping it reveals the
// list exactly as it was.
type screen struct {
	kind     screenKind
	worktree string
	compare  bool     // diff: since the reviewed (or prior) version instead of git sides
	files    []string // diff: version IDs; interaction: interaction IDs
	sha      string   // commit
	idx      int      // current file (interaction: current turn)
	sel      int      // interaction: selected reported file
	scroll   int
	context  int
	note     string
}

// listPos is a timeline position anchored on activity IDs, so inserting new
// activities never moves the cursor or the scroll.
type listPos struct{ cursor, top string }

// Config wires a scenario or a live source into the UI.
type Config struct {
	State  *model.State
	Script []model.Event // ascending At offsets from Now
	Now    time.Time     // fixed clock; elapsed times are relative to it
	Speed  float64       // script playback speed; 0 = manual step only
	Name   string        // scenario name shown in the header

	// Live mode: model.Update messages arrive from a collector, the clock
	// ticks every second and lazy diffs are loaded on demand.
	Live     bool
	LoadDiff func(context.Context, model.DiffRequest) model.Diff
	Source   string        // header label, e.g. "live: 2 repos"
	Interval time.Duration // poll interval shown in the status line
	// OnReviewed is called after a version is marked reviewed, OnCommitSeen
	// after an unseen commit is opened: the source records them. They must
	// not block.
	OnReviewed   func(versionID string)
	OnCommitSeen func(worktree, sha string)
	// NoColor renders plain text, without any escape sequence (NO_COLOR is
	// set): every meaning is carried by text labels and markers.
	NoColor bool
}

// Model is the root Bubble Tea model.
type Model struct {
	st     *model.State
	script []model.Event
	next   int
	start  time.Time
	now    time.Time
	speed  float64
	name   string
	keys   keyMap

	width, height int
	stack         []screen
	focus         pane
	overview      string // selected worktree ID
	ovOffset      int
	timelines     map[string]*listPos
	filter        filter
	expanded      map[string]bool
	following     bool
	pausedByUser  bool                // paused with f: only f, g or ↑ to the newest row resume
	lastKey       time.Time           // last move in the timeline or start of a pause, for autoResume
	unacked       map[string]bool     // activity IDs not yet seen by the reader
	members       map[string][]string // merged timeline row ID → the activities it shows (see shapeRows)

	live     bool
	loadDiff func(context.Context, model.DiffRequest) model.Diff
	source   string
	interval time.Duration
	inflight map[string]bool // lazy diffs being loaded, by diffKey
	notice   string          // last notice from the source, shown in the status line
	compared map[string]model.Diff
	onReview func(string)
	onSeen   func(string, string)
	health   model.AgentHealth // live: agent adapter health
	noColor  bool              // NO_COLOR: plain text only
}

// New builds the root model.
func New(cfg Config) *Model {
	m := &Model{
		st: cfg.State, script: cfg.Script, start: cfg.Now, now: cfg.Now, speed: cfg.Speed,
		name: cfg.Name, keys: newKeyMap(), width: 80, height: 24,
		timelines: map[string]*listPos{}, expanded: map[string]bool{}, unacked: map[string]bool{},
		following: true, lastKey: cfg.Now,
		live: cfg.Live, loadDiff: cfg.LoadDiff, source: cfg.Source, interval: cfg.Interval,
		inflight: map[string]bool{}, compared: map[string]model.Diff{},
		onReview: cfg.OnReviewed, onSeen: cfg.OnCommitSeen, noColor: cfg.NoColor,
	}
	cleanState(m.st)
	if ids := m.st.WorktreeIDs(); len(ids) > 0 {
		m.overview = ids[0]
	}
	m.sync()
	return m
}

type scriptTickMsg struct{ idx int }

// clockMsg advances the live clock.
type clockMsg time.Time

// Init starts scripted playback when Speed > 0, and the clock when live.
func (m *Model) Init() tea.Cmd {
	if m.live {
		return tea.Batch(m.scheduleFrom(-1), clockTick())
	}
	return m.scheduleFrom(-1)
}

func clockTick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return clockMsg(t) })
}

// scheduleFrom schedules the tick for m.next, timed from script event prev
// (-1 = start).
func (m *Model) scheduleFrom(prev int) tea.Cmd {
	if m.speed <= 0 || m.next >= len(m.script) {
		return nil
	}
	var base time.Duration
	if prev >= 0 {
		base = m.script[prev].At
	}
	d := time.Duration(float64(m.script[m.next].At-base) / m.speed)
	if d < 0 {
		d = 0
	}
	idx := m.next
	return tea.Tick(d, func(time.Time) tea.Msg { return scriptTickMsg{idx} })
}

// Update handles keys, resizes and scripted events.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case scriptTickMsg:
		// Exactly one tick is outstanding; a stale one (the event was
		// stepped manually) just reschedules the chain.
		if msg.idx == m.next {
			m.keepView(m.applyNext)
		}
		cmd = m.scheduleFrom(msg.idx)
	case clockMsg:
		m.now = time.Time(msg)
		cmd = clockTick()
	case model.Update:
		m.keepView(func() { m.applyLive(msg) })
	case model.Notice:
		m.notice = msg.Text
	case model.AgentHealth:
		m.health = msg
	case model.Event: // a live event outside a worktree update (agent turn, re-attribution)
		if msg.Activity.End.After(m.now) && !msg.Restored {
			m.now = msg.Activity.End
		}
		m.keepView(func() { m.applyEvent(msg) })
	case diffLoadedMsg:
		m.diffLoaded(msg)
	case tea.KeyPressMsg:
		wasPaused, moving := m.pausedOnList(), m.timelineMove(msg)
		cmd = m.handleKey(msg)
		if moving || (!wasPaused && m.pausedOnList()) {
			m.lastKey = m.now // after the key: a replay step (.) moves the clock
		}
	}
	if m.following {
		m.pausedByUser = false
	}
	if !m.following && !m.pausedByUser && len(m.stack) == 0 && m.resumeIn() <= 0 {
		m.resume()
	}
	m.sync()
	return m, tea.Batch(cmd, m.loadCurrent())
}

// back closes the top detail screen. Back on the list it is live again,
// unless the user paused with f.
func (m *Model) back() {
	m.stack = m.stack[:len(m.stack)-1]
	if len(m.stack) == 0 && !m.pausedByUser {
		m.resume()
	}
}

// resume follows live again on the worktree the user is looking at (an
// automatic return: idle time, esc from a detail screen): its unseen events
// shown in the timeline are caught up and the cursor goes to its newest row.
// Events of other worktrees stay counted as new.
func (m *Model) resume() {
	m.following, m.pausedByUser = true, false
	for id := range m.unacked {
		if a, ok := m.st.Activity(id); ok && a.Worktree == m.overview && m.filter.keep(a) {
			delete(m.unacked, id)
		}
	}
	m.toNewest()
}

// follow is f while paused: follows live again and catches up everything,
// jumping to the worktree with the newest unseen event.
func (m *Model) follow() {
	m.following, m.pausedByUser = true, false
	m.catchUp()
	m.toNewest()
}

func (m *Model) toNewest() {
	if list := m.visible(); len(list) > 0 {
		m.pos(m.overview).cursor = list[0].ID
	}
}

// pausedOnList is an implicit pause on the overview/timeline screen, the
// state autoResume ends.
func (m *Model) pausedOnList() bool {
	return len(m.stack) == 0 && !m.following && !m.pausedByUser
}

// timelineMove is a key that moves in the timeline (↑↓ jk, space): only these
// restart the autoResume countdown. A replay step (.) does too: it moves the
// clock, it is not the reader idling.
func (m *Model) timelineMove(msg tea.KeyPressMsg) bool {
	k := m.keys
	if key.Matches(msg, k.Step) {
		return true
	}
	return len(m.stack) == 0 && m.focus == paneTimeline &&
		(key.Matches(msg, k.Up) || key.Matches(msg, k.Down) || key.Matches(msg, k.Expand))
}

// resumeIn is how long an implicit pause has left.
func (m *Model) resumeIn() time.Duration { return autoResume - m.now.Sub(m.lastKey) }

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	switch {
	case key.Matches(msg, m.keys.Quit):
		return tea.Quit
	case key.Matches(msg, m.keys.Step):
		m.keepView(m.applyNext)
		return nil
	}
	if len(m.stack) == 0 {
		m.listKey(msg)
		return nil
	}
	top := &m.stack[len(m.stack)-1]
	switch {
	case key.Matches(msg, m.keys.Back):
		m.back()
	case key.Matches(msg, m.keys.Help):
		if top.kind == screenHelp {
			m.back()
		} else {
			m.stack = append(m.stack, screen{kind: screenHelp})
		}
	case top.kind == screenDiff:
		m.diffKey(top, msg)
	case top.kind == screenCommit:
		m.commitKey(top, msg)
	case top.kind == screenInteraction:
		m.interactionKey(top, msg)
	case top.kind == screenHelp:
		m.detailCommonKey(top, msg)
		top.scroll = clampScroll(top.scroll, len(m.renderHelp()), m.bodyHeight())
	}
	return nil
}

// applyNext applies the next scripted event.
func (m *Model) applyNext() {
	if m.next >= len(m.script) {
		return
	}
	e := m.script[m.next]
	m.next++
	if t := m.start.Add(e.At); t.After(m.now) {
		m.now = t
	}
	m.applyEvent(e)
}

// applyLive applies a collector update. The worktree header changes in place;
// a removed worktree hands the selection to its neighbour and closes detail
// screens showing it. Events go through applyEvent like scripted ones.
func (m *Model) applyLive(u model.Update) {
	if u.Removed {
		m.removeWorktree(u.Worktree.ID)
		return
	}
	m.st.ApplyUpdate(model.Update{Worktree: u.Worktree})
	for _, e := range u.Events {
		if e.Activity.End.After(m.now) {
			m.now = e.Activity.End
		}
		m.applyEvent(e)
	}
}

func (m *Model) removeWorktree(id string) {
	ids := m.st.WorktreeIDs()
	i := indexOf(ids, id)
	m.st.ApplyUpdate(model.Update{Worktree: model.Worktree{ID: id}, Removed: true})
	if i < 0 {
		return
	}
	if m.overview == id {
		rest := m.st.WorktreeIDs()
		m.overview = ""
		if len(rest) > 0 {
			m.overview = rest[min(i, len(rest)-1)]
		}
	}
	kept := m.stack[:0]
	for _, s := range m.stack {
		if s.worktree != id {
			kept = append(kept, s)
		}
	}
	m.stack = kept
	for aid := range m.unacked {
		if a, ok := m.st.Activity(aid); ok && a.Worktree == id {
			delete(m.unacked, aid)
		}
	}
}

// applyEvent adds an event to the state. While the reader is on a detail
// screen, paused, looking at another worktree, or filtering the event out, the
// event only bumps the "new" counter and never moves a cursor. When following,
// the cursor goes to the newest row (the event's, or a turn it re-sorted to
// the top). Events without an activity (a version changing state) only update
// the state.
func (m *Model) applyEvent(e model.Event) {
	e = cleanEvent(e)
	m.st.Apply(e)
	id := e.Activity.ID
	if id == "" || e.Restored { // history: nothing new to follow
		return
	}
	if m.following && len(m.stack) == 0 && e.Activity.Worktree == m.overview && m.filter.keep(e.Activity) {
		m.pos(m.overview).cursor = m.visible()[0].ID
		return
	}
	m.unacked[id] = true
}

// keepView applies a change the reader did not ask for (an event, a live
// update) without moving what they look at: the selected timeline row and
// the selected worktree stay on the same screen line, whatever is inserted,
// updated or re-sorted around them. When following, sync then moves the
// cursor to the newest row instead.
func (m *Model) keepView(apply func()) {
	left, right := m.paneWidths()
	wt := m.overview
	row, rowOK := m.cursorRow(right)
	ovRow, ovOK := m.selectedOverviewRow(left)
	apply()
	if m.overview != wt {
		return
	}
	if rowOK && !m.following {
		m.setCursorRow(right, row)
	}
	if ovOK {
		m.setSelectedOverviewRow(left, ovRow)
	}
}

// catchUp jumps to the newest unseen activity and clears the counter.
func (m *Model) catchUp() {
	var newest model.Activity
	found := false
	for id := range m.unacked {
		if a, ok := m.st.Activity(id); ok && (!found || a.End.After(newest.End)) {
			newest, found = a, true
		}
	}
	m.unacked = map[string]bool{}
	if !found {
		return
	}
	m.overview = newest.Worktree
	m.filter = filterAll
	m.focus = paneTimeline
	m.pos(newest.Worktree).cursor = newest.ID
}

func (m *Model) pos(worktree string) *listPos {
	p, ok := m.timelines[worktree]
	if !ok {
		p = &listPos{}
		m.timelines[worktree] = p
	}
	return p
}

func (m *Model) wide() bool { return m.width >= wideWidth }

// bodyHeight is the height left for content below the header and above the
// two status lines.
func (m *Model) bodyHeight() int {
	if h := m.height - 3; h > 1 {
		return h
	}
	return 1
}

// paneWidths returns the overview and timeline widths. In a narrow terminal
// only the focused pane is shown, at full width.
func (m *Model) paneWidths() (left, right int) {
	if !m.wide() {
		return m.width, m.width
	}
	left = m.width * 2 / 5
	left = max(40, min(left, 56))
	return left, m.width - left - 3
}

// sync clamps cursors and scroll offsets after any change. While a detail
// screen is open the list underneath keeps its anchors untouched (even across
// resizes); they are reconciled with the viewport when the detail is closed.
func (m *Model) sync() {
	if len(m.stack) > 0 {
		return
	}
	left, right := m.paneWidths()
	m.syncOverview(left, m.bodyHeight()-1)
	m.syncTimeline(right, m.bodyHeight()-2)
}

// View renders the whole screen.
func (m *Model) View() tea.View {
	content := m.render()
	if m.noColor {
		content = ansi.Strip(content)
	}
	v := tea.NewView(content)
	v.AltScreen = true
	return v
}

func (m *Model) render() string {
	var body []string
	h := m.bodyHeight()
	if len(m.stack) > 0 {
		top := m.stack[len(m.stack)-1]
		switch top.kind {
		case screenDiff:
			body = m.renderDiff(top, m.width, h)
		case screenCommit:
			body = m.renderCommit(top, m.width, h)
		case screenHelp:
			body = window(nil, m.renderHelp(), top.scroll, h)
		case screenInteraction:
			body = m.renderInteraction(top, m.width, h)
		}
	} else {
		body = m.renderList(h)
	}
	lines := []string{m.renderHeader()}
	for i := 0; i < h; i++ {
		l := ""
		if i < len(body) {
			l = body[i]
		}
		lines = append(lines, fit(l, m.width))
	}
	lines = append(lines, fit(m.renderStatus(), m.width), fit(styleDim.Render(m.renderHints()), m.width))
	return strings.Join(lines, "\n")
}

func (m *Model) renderList(h int) []string {
	left, right := m.paneWidths()
	ov := m.renderOverview(left, h)
	tl := m.renderTimeline(right, h)
	if !m.wide() {
		if m.focus == paneTimeline {
			return tl
		}
		return ov
	}
	out := make([]string, h)
	for i := range out {
		l, r := "", ""
		if i < len(ov) {
			l = ov[i]
		}
		if i < len(tl) {
			r = tl[i]
		}
		out[i] = fit(l, left) + " " + styleDim.Render("│") + " " + fit(r, right)
	}
	return out
}

func (m *Model) renderHeader() string {
	left := styleTitle.Render("RepoLens") + "  " + m.now.Format("Mon 15:04:05")
	if m.name != "" {
		left += styleDim.Render("  scenario: " + m.name)
	}
	if m.source != "" {
		left += styleDim.Render("  " + m.source)
	}
	return spread(left, "? help", m.width)
}

func (m *Model) renderStatus() string {
	var parts []string
	switch {
	case len(m.stack) > 0:
		parts = append(parts, styleWarn.Render("READING")+" (new events held)")
	case m.following:
		parts = append(parts, styleGood.Render("FOLLOWING")+" live")
	default:
		parts = append(parts, styleWarn.Render("PAUSED"), "f resume")
	}
	if n := len(m.unacked); n > 0 {
		parts = append(parts, styleNew.Render(fmt.Sprintf("%d new", n)))
	}
	if len(m.stack) == 0 {
		parts = append(parts, "filter: "+m.filter.String())
	}
	if len(m.script) > 0 {
		parts = append(parts, fmt.Sprintf("script %d/%d", m.next, len(m.script)))
	}
	refresh := -1
	if m.live {
		refresh = len(parts)
		parts = append(parts, m.refreshMode()+" · last "+m.slowestRefresh().Round(time.Millisecond).String(), m.agentStatus())
	}
	if m.notice != "" {
		parts = append(parts, styleWarn.Render(m.notice))
	}
	line := strings.Join(parts, " · ")
	if refresh >= 0 && ansi.StringWidth(line) > m.width {
		parts[refresh] = m.refreshMode() // the refresh time goes first when the line is full
		line = strings.Join(parts, " · ")
	}
	return line
}

// refreshMode says how live worktrees are refreshed: "watching" when every
// one is on filesystem events, "poll 1s" when none is, "watching 2/3 ·
// poll 1s" when some fell back to polling.
func (m *Model) refreshMode() string {
	watched, total := 0, 0
	for _, p := range m.st.Projects {
		for _, w := range p.Worktrees {
			total++
			if w.Watched {
				watched++
			}
		}
	}
	poll := "poll " + m.interval.String()
	switch {
	case watched == 0:
		return poll
	case watched == total:
		return "watching"
	}
	return fmt.Sprintf("watching %d/%d · %s", watched, total, poll)
}

// slowestRefresh is the longest last refresh across live worktrees.
func (m *Model) slowestRefresh() time.Duration {
	var d time.Duration
	for _, p := range m.st.Projects {
		for _, w := range p.Worktrees {
			d = max(d, w.RefreshTook)
		}
	}
	return d
}

func (m *Model) renderHints() string {
	k := m.keys
	if len(m.script) == 0 {
		k.Step.SetEnabled(false)
	}
	if len(m.stack) > 0 {
		switch m.stack[len(m.stack)-1].kind {
		case screenDiff:
			if m.live {
				top := m.stack[len(m.stack)-1]
				k.Newer.SetEnabled(m.newerOf(top) != "")
				return hints(m.width, k.Back, k.NextFile, k.PrevFile, k.Reviewed, k.Newer, k.Compare, k.MoreContext, k.LessContext, k.Down, k.Help)
			}
			return hints(m.width, k.Back, k.NextFile, k.PrevFile, k.Reviewed, k.MoreContext, k.LessContext, k.Down, k.Step, k.Help)
		case screenCommit:
			return hints(m.width, k.Back, k.Timeline, k.NextFile, k.PrevFile, k.MoreContext, k.LessContext, k.Down, k.Step, k.Help)
		case screenInteraction:
			top := m.stack[len(m.stack)-1]
			open, next, prev := k.Open, k.NextFile, k.PrevFile
			open.SetHelp("enter", "diff")
			next.SetHelp("n", "next turn")
			prev.SetHelp("p", "prev turn")
			open.SetEnabled(len(m.st.Interactions[top.files[top.idx]].Reported) > 0)
			next.SetEnabled(len(top.files) > 1)
			prev.SetEnabled(len(top.files) > 1)
			return hints(m.width, k.Back, open, k.Down, next, prev, k.Help)
		default:
			down := k.Down
			down.SetEnabled(len(m.renderHelp()) > m.bodyHeight())
			return hints(m.width, k.Back, down, k.Quit)
		}
	}
	follow := k.Follow
	switch {
	case !m.following:
		follow.SetHelp("f", "follow")
	case len(m.unacked) > 0:
		follow.SetHelp("f", "catch up")
	default:
		follow.SetHelp("f", "pause")
	}
	if m.focus == paneOverview {
		return hints(m.width, k.Open, k.Focus, k.Down, follow, k.Step, k.Help, k.Quit)
	}
	turn := k.Turn
	list := m.visible()
	i := activityIndex(list, m.pos(m.overview).cursor)
	turn.SetEnabled(i >= 0 && list[i].Type != model.ActivityAgent && len(m.st.ActivityInteractions(list[i])) > 0)
	return hints(m.width, k.Open, k.Back, turn, follow, k.Expand, k.FilterAll, k.FilterFiles, k.FilterCommit, k.FilterAgent, k.Step, k.Help, k.Quit)
}

// renderHelp lists keys and labels; the help screen scrolls when they do
// not fit.
func (m *Model) renderHelp() []string {
	rows := [][2]string{
		{"↑↓ jk", "move, or scroll a detail screen"},
		{"tab", "switch between projects and timeline"},
		{"enter", "open worktree / change / commit / agent turn"},
		{"esc", "back; the list returns to live unless paused with f"},
		{"space", "expand a grouped change"},
		{"1 2 3 4", "timeline filter: all / files / commits / agent work"},
		{"i", "agent turn a change or commit happened during"},
		{"f", "follow live / pause / catch up on new events"},
		{"g home", "newest row, following again"},
		{"", "moving off the newest row pauses; ↑ to the top, g or f resumes,"},
		{"", "and so does 8 s without moving in the list (not after f)"},
		{"n p", "next / previous file"},
		{"+ -", "more / less diff context"},
		{"r", "mark this file version reviewed (newer stay unread)"},
		{"t", "from a commit, back to its worktree timeline"},
	}
	if m.live {
		rows = append(rows, [2]string{"v", "jump to the newest version of the file"},
			[2]string{"c", "compare with the reviewed (or prior) version / git sides"})
	}
	if len(m.script) > 0 {
		rows = append(rows, [2]string{".", "inject the next scripted event (demo)"})
	}
	rows = append(rows, [2]string{"?", "close help"}, [2]string{"q", "quit"})
	out := []string{styleTitle.Render("HELP")}
	for _, r := range rows {
		out = append(out, fmt.Sprintf("  %-8s %s", r[0], r[1]))
	}
	out = append(out, styleDim.Render("  labels: [N to review] [unseen commit] [dirty at start] [new worktree] [active] [idle] [linked] [N new]"),
		styleDim.Render("  source: (reported·claude) the agent reported it · (observed) git only"),
		styleDim.Render("    (during claude) / (during 2 sessions) changed while agent turns ran"),
		styleDim.Render("    commit rows: author · [pre] committed before monitoring started"),
		styleDim.Render("  git in tools: [rewrite] changes commits · [discard] can lose work · ↑ push · ↓ pull"))
	if m.live {
		out = append(out, styleDim.Render("  live: [N staged] [N modified] [N untracked] [N conflicted] [detached] [no commits] [error: …] [stale]"),
			styleDim.Render("  history: [switch] [amend] [rewrite] [reset] · frozen = from stored content · live = from git now"),
			styleDim.Render("  agents: claude 12s = last event 12s ago · — none yet · ! dropped/errors"))
	}
	return out
}

// elapsed formats how long ago t was, e.g. "12m ago".
func (m *Model) elapsed(t time.Time) string {
	d := m.now.Sub(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// clock formats an event time: HH:MM:SS today, otherwise the date.
func (m *Model) clock(t time.Time) string {
	if y1, m1, d1 := t.Date(); y1 == m.now.Year() && m1 == m.now.Month() && d1 == m.now.Day() {
		return t.Format("15:04:05")
	}
	return t.Format("Jan 02  ")
}
