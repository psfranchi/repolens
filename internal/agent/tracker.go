package agent

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"time"
)

// The Tracker decides how sure RepoLens is that an agent made a change
// git observed. It is pure: it never reads the clock, files or the
// database; callers pass every time in.
//
// It keeps one window per agent turn: from the prompt (or the turn's first
// event) to its Stop plus Slack. Background work listed at the Stop holds
// the window open until each task's SubagentStop. A turn that never stops
// is closed (state unknown) by its session's end, by the session's next
// user prompt, or after IdleClose without events.
//
// A change observation is
//   - reported: one session reported changing every one of its files
//     (Write/Edit/apply_patch… calls that completed, with the operation
//     git saw: deleted or not) since the checkout's previous scan, and
//     nothing else may have written them in between: no other session
//     reported them, and no shell command, unknown tool or failed file
//     call of any session there ran after the report and before the scan;
//   - observed during a turn: it overlaps the window of at least one turn
//     of a session working in that checkout (shell changes never count as
//     reported: the agent only ran a command);
//   - observed otherwise.
//
// A commit is observed during a turn only when that turn ran `git commit`;
// its author stays the one git recorded.

// Tracker tuning.
const (
	// Slack is the tolerance between agent events and git observations,
	// and how long a window stays open after its Stop.
	Slack = 2 * time.Second
	// IdleClose closes a turn without events for this long.
	IdleClose = 30 * time.Minute
	// Recent is how long an observation is re-evaluated as late agent
	// events arrive.
	Recent = 10 * time.Second
	// keep bounds agent state and unacknowledged verdicts.
	keep = time.Hour
)

// Attribution levels, weakest first.
type Attribution string

const (
	AttrObserved   Attribution = "observed"
	AttrDuringTurn Attribution = "observed_during_turn"
	AttrReported   Attribution = "reported"
)

var attrRank = map[Attribution]int{AttrObserved: 0, AttrDuringTurn: 1, AttrReported: 2}

// TurnRef names a turn by its provider identity.
type TurnRef struct {
	Provider  Provider
	SessionID string
	TurnKey   string
}

// ObsKind is what git observed.
type ObsKind int

const (
	ObsChange ObsKind = iota // working-tree saves
	ObsStage                 // index changes
	ObsCommit                // a new commit
)

// Observation is one git activity the Tracker attributes.
type Observation struct {
	ID         string // activity ID
	Checkout   string // absolute checkout path
	Files      []string
	Kind       ObsKind
	Start, End time.Time
	// Since is the previous scan of the checkout (zero: unknown): the
	// change happened after it.
	Since time.Time
	// Deleted lists the Files git saw removed from the working tree.
	Deleted []string
}

// Verdict is an attribution better than observed.
type Verdict struct {
	ID          string
	Attribution Attribution
	// Source is the provider, or "unknown" when the turns involved belong
	// to different providers.
	Source string
	Turns  []TurnRef // ordered by turn start
	// Reported lists the observation's files one session reported
	// changing with nothing else writing them since (all of them when
	// Attribution is AttrReported).
	Reported []string
}

type sessionKey struct {
	provider Provider
	id       string
}

type session struct {
	cwd     string
	current string // turn key of the latest user turn
	exec    bool   // Codex exec stream seen: its lifecycle wins
	runs    map[string]agentRun
}

// agentRun is a Claude subagent: the turn that launched it, and whether
// it stopped since.
type agentRun struct {
	turn    string
	stopped bool
}

// SessionState is what a Tracker needs to remember of a Claude session
// across a monitor restart: its latest user turn and the turn that
// launched each subagent.
type SessionState struct {
	Provider  Provider
	SessionID string
	Current   string // turn key of the latest user turn
	Runs      []AgentRun
}

// AgentRun names the turn that launched a subagent.
type AgentRun struct {
	ID      string
	TurnKey string
	Stopped bool
}

// Restore seeds a new Tracker with stored session state, so events of a
// subagent launched before a restart still go to its launching turn.
// State the Tracker already has wins.
func (t *Tracker) Restore(states []SessionState) {
	for _, st := range states {
		if st.Provider != Claude || st.SessionID == "" {
			continue
		}
		sk := sessionKey{st.Provider, st.SessionID}
		s := t.sessions[sk]
		if s == nil {
			s = &session{}
			t.sessions[sk] = s
		}
		if s.current == "" {
			s.current = st.Current
		}
		if s.runs == nil {
			s.runs = map[string]agentRun{}
		}
		for _, r := range st.Runs {
			if _, ok := s.runs[r.ID]; !ok && r.ID != "" && r.TurnKey != "" {
				s.runs[r.ID] = agentRun{turn: r.TurnKey, stopped: r.Stopped}
			}
		}
	}
}

// ownTurn files a Claude event under the turn that launched its
// subagent. Claude gives a background subagent's events (tools,
// SubagentStop) the session's current prompt_id, so they arrive under
// whatever turn came since; the launch says where they belong: the Agent
// tool call naming the subagent (Launched), else its SubagentStart, else
// the first Stop listing it among background tasks. A subagent seen
// without a launch belongs to the session's latest user turn (current).
// A Stop keeps only the background tasks its own turn launched (Claude
// lists every running one). runs is updated with what the event says.
func ownTurn(e *Event, current string, runs map[string]agentRun) {
	switch {
	case e.AgentID != "":
		r, ok := runs[e.AgentID]
		if e.Kind == KindSubagentStart && e.TurnKey != "" && (!ok || r.stopped) {
			r, ok = agentRun{turn: e.TurnKey}, true // launched, or resumed (SendMessage)
		}
		if !ok {
			r.turn = current
			if r.turn == "" {
				r.turn = e.TurnKey
			}
		}
		if r.turn == "" {
			return
		}
		e.TurnKey = r.turn
		r.stopped = r.stopped || e.Kind == KindSubagentStop
		runs[e.AgentID] = r
	case e.Launched != "" && e.TurnKey != "":
		if r, ok := runs[e.Launched]; !ok || (r.stopped && r.turn != e.TurnKey) {
			runs[e.Launched] = agentRun{turn: e.TurnKey}
		}
	case len(e.Background) > 0 && e.TurnKey != "":
		var own []string
		for _, id := range e.Background {
			r, ok := runs[id]
			if !ok {
				r = agentRun{turn: e.TurnKey}
				runs[id] = r
			}
			if r.turn == e.TurnKey {
				own = append(own, id)
			}
		}
		e.Background = own
	}
}

type window struct {
	ref        TurnRef
	client     string
	cwd        string
	start, end time.Time // end zero: open
	last       time.Time // latest event
	stopped    bool
	pending    map[string]bool // background tasks still running
	finished   map[string]bool // tasks whose SubagentStop arrived
	gitCommit  bool            // ran `git commit`
}

// mark is a file a completed tool call reported changing.
type mark struct {
	ref      TurnRef
	path     string    // absolute, cleaned
	deleted  bool      // the call removed it (a deletion, a rename's old path)
	from, to time.Time // the call: estimated start, receipt
}

// dirMark is a directory a shell command worked in (cd, git -C) or a
// checkout it created (git worktree add): its session works there from
// when that command started.
type dirMark struct {
	path  string // absolute, cleaned
	start time.Time
}

// maxSessionDirs bounds the shell directories kept for one session; past
// it the one recorded earliest is dropped.
const maxSessionDirs = 256

// writer is a call that may have changed files without reporting them: a
// shell command, an unknown tool, or a failed or unfinished file call
// (paths: the files it named). Unfinished ones run until their turn ends.
type writer struct {
	ref      TurnRef
	paths    []string // nil: any file
	from, to time.Time
	exact    bool // from is measured (duration known), not the receipt
	open     bool // unfinished: to is the end of its turn
}

type tracked struct {
	o       Observation
	seen    time.Time // when the Tracker got it
	acked   Verdict   // last verdict the caller recorded (Ack)
	offered Verdict   // last verdict returned
	// stale: past Recent at a Recheck and settled; only a shell command
	// tying a session to its checkout re-checks it (see newDirIn).
	stale bool
}

// pending: a verdict was returned but not acknowledged yet.
func (tr *tracked) pending() bool { return better(tr.offered, tr.acked) }

// Tracker attributes observations to agent turns. It is not safe for
// concurrent use.
type Tracker struct {
	sessions map[sessionKey]*session
	windows  map[TurnRef]*window
	marks    []mark
	writers  []writer
	// dirs are the directories each session's shell commands worked in,
	// with the start of the earliest such command.
	dirs    map[sessionKey]map[string]time.Time
	newDirs []dirMark // added (or earlier) since the last Recheck
	recent  []*tracked
	byID    map[string][]*tracked // recent by observation id
	// firstRecv is the earliest receipt among records added since the
	// last Recheck: an observation seen up to Recent before it is
	// re-evaluated even when the records were drained late.
	firstRecv time.Time
	closed    []TurnClose // turns closed without their Stop, for Closed
}

// TurnClose is a turn the Tracker closed without its Stop: the session's
// next prompt or end, or IdleClose without events.
type TurnClose struct {
	Ref TurnRef
	At  time.Time
}

// Closed returns the turns closed without their Stop since the last call.
func (t *Tracker) Closed() []TurnClose {
	out := t.closed
	t.closed = nil
	sort.SliceStable(out, func(i, j int) bool { // map order: make it stable
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		if out[i].Ref.SessionID != out[j].Ref.SessionID {
			return out[i].Ref.SessionID < out[j].Ref.SessionID
		}
		return out[i].Ref.TurnKey < out[j].Ref.TurnKey
	})
	return out
}

// NewTracker returns an empty Tracker.
func NewTracker() *Tracker {
	return &Tracker{sessions: map[sessionKey]*session{}, windows: map[TurnRef]*window{},
		dirs: map[sessionKey]map[string]time.Time{}, byID: map[string][]*tracked{}}
}

// Add feeds spooled agent records (normalized or not), in receive order.
func (t *Tracker) Add(recs []Record) {
	for _, r := range t.Normalize(recs) {
		if at := r.Event.RecvAt; !at.IsZero() && (t.firstRecv.IsZero() || at.Before(t.firstRecv)) {
			t.firstRecv = at
		}
		t.add(r)
	}
}

// Normalize sorts records by receipt and settles which turn each belongs
// to, so the store and the tracker see the same turns; it changes no
// state and is idempotent.
//
// Codex hooks and a `codex exec --json` stream can describe the same
// thread, with different turn keys (turn_id vs the exec invocation's
// sequence). The exec stream then owns the turn lifecycle: hook lifecycle
// events are dropped, hook calls of the tools the stream reports itself
// (execTools) are dropped so no call counts twice, and other hook tool
// calls move to the exec stream's current turn. A hook session_id equals the exec thread_id (confirmed
// with Codex 0.175: testdata/codex-hooks.jsonl and
// codex-exec-hooks-run.jsonl are one run).
//
// Claude subagent events move to the turn that launched the subagent
// (see ownTurn).
func (t *Tracker) Normalize(recs []Record) []Record {
	sorted := slices.Clone(recs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].RecvNS < sorted[j].RecvNS })
	exec := map[sessionKey]bool{}
	current := map[sessionKey]string{}
	prompt := map[sessionKey]string{}
	runs := map[sessionKey]map[string]agentRun{}
	for sk, s := range t.sessions {
		exec[sk], current[sk], prompt[sk] = s.exec, s.current, s.current
		runs[sk] = maps.Clone(s.runs)
	}
	for _, r := range sorted {
		if r.Client == "codex-exec" && r.Event.Provider == Codex {
			exec[sessionKey{Codex, r.Event.SessionID}] = true
		}
	}
	out := sorted[:0]
	for _, r := range sorted {
		e := r.Event
		sk := sessionKey{e.Provider, e.SessionID}
		if e.Provider == Claude && e.SessionID != "" && e.Kind != KindUnknown {
			if runs[sk] == nil {
				runs[sk] = map[string]agentRun{}
			}
			ownTurn(&r.Event, prompt[sk], runs[sk])
			if k := r.Event.TurnKey; k != "" && (e.Kind == KindPrompt || prompt[sk] == "") && e.Kind != KindSessionEnd {
				prompt[sk] = k // as add sets the session's current turn
			}
		}
		if e.Provider == Codex && e.SessionID != "" && exec[sk] {
			if r.Client == "codex-exec" {
				if e.TurnKey != "" && (e.Kind == KindPrompt || current[sk] == "") {
					current[sk] = e.TurnKey
				}
			} else {
				if lifecycle[e.Kind] || (e.Kind == KindTool && execTools[e.Tool]) {
					continue
				}
				if current[sk] != "" {
					r.Event.TurnKey = current[sk]
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// execTools are the tools a `codex exec --json` stream reports as items
// (file_change, command_execution): their hook calls repeat them.
var execTools = map[string]bool{"apply_patch": true, "Bash": true}

// lifecycle kinds open, close or hold a turn's window.
var lifecycle = map[Kind]bool{
	KindPrompt: true, KindStop: true, KindStopFailure: true, KindInterrupt: true,
	KindSubagentStart: true, KindSubagentStop: true, KindSessionEnd: true,
}

func (t *Tracker) add(r Record) {
	e := r.Event
	if e.Kind == KindUnknown || e.SessionID == "" {
		return
	}
	at := e.RecvAt
	sk := sessionKey{e.Provider, e.SessionID}
	s := t.sessions[sk]
	if s == nil {
		s = &session{}
		t.sessions[sk] = s
	}
	if e.Cwd != "" {
		s.cwd = filepath.Clean(e.Cwd)
	}
	if e.Provider == Claude {
		if s.runs == nil {
			s.runs = map[string]agentRun{}
		}
		ownTurn(&e, s.current, s.runs) // already normalized: records the owners
	}
	turnKey := e.TurnKey
	// An exec stream owns its thread's lifecycle (see Normalize): drop the
	// windows hooks opened before it was seen.
	if e.Provider == Codex && r.Client == "codex-exec" && !s.exec {
		s.exec = true
		for ref, w := range t.windows {
			if ref.Provider == Codex && ref.SessionID == e.SessionID && w.client != "codex-exec" {
				delete(t.windows, ref)
			}
		}
	}
	if e.Kind == KindSessionEnd {
		for ref, w := range t.windows {
			if ref.Provider == e.Provider && ref.SessionID == e.SessionID && w.end.IsZero() {
				w.end = at
				t.closed = append(t.closed, TurnClose{ref, at})
			}
		}
		return
	}
	if turnKey == "" {
		return
	}
	ref := TurnRef{e.Provider, e.SessionID, turnKey}
	if e.Kind == KindPrompt && s.current != turnKey {
		// A new prompt ends the previous turn unless it already stopped
		// and only waits for background work.
		if prev := t.windows[TurnRef{e.Provider, e.SessionID, s.current}]; prev != nil && prev.end.IsZero() && !prev.stopped {
			prev.end = at
			t.closed = append(t.closed, TurnClose{prev.ref, at})
		}
		s.current = turnKey
	}
	w := t.windows[ref]
	if w == nil {
		w = &window{ref: ref, client: r.Client, start: e.Start(), cwd: s.cwd, pending: map[string]bool{}, finished: map[string]bool{}}
		t.windows[ref] = w
		if s.current == "" {
			s.current = turnKey
		}
	}
	if st := e.Start(); st.Before(w.start) {
		w.start = st
	}
	if at.After(w.last) {
		w.last = at
	}
	if w.cwd == "" {
		w.cwd = s.cwd
	}
	if !w.end.IsZero() && e.Kind != KindPrompt {
		w.end = maxTime(w.end, at.Add(Slack)) // a late event of a closed turn
	}
	switch e.Kind {
	case KindTool:
		if e.GitCommit || gitCommit.MatchString(e.Summary) {
			w.gitCommit = true
		}
		t.dirsOf(sk, e)
		t.call(ref, e)
	case KindStop, KindStopFailure, KindInterrupt:
		w.stopped = true
		for _, id := range e.Background {
			if !w.finished[id] { // a SubagentStop can arrive before the Stop
				w.pending[id] = true
			}
		}
		if len(w.pending) == 0 || e.Kind == KindInterrupt {
			w.end = maxTime(w.end, at.Add(Slack))
		} else {
			w.end = time.Time{}
		}
	case KindSubagentStop:
		w.finished[e.AgentID] = true
		delete(w.pending, e.AgentID)
		if w.stopped && len(w.pending) == 0 {
			w.end = maxTime(w.end, at.Add(Slack))
		}
	}
}

// dirsOf records the directories a shell call of session sk worked in
// and the checkouts it created, from the call's start; new ones (or ones
// now known earlier) are re-checked at the next Recheck.
func (t *Tracker) dirsOf(sk sessionKey, e Event) {
	paths := slices.Clone(e.Dirs)
	for _, a := range e.NewWorktrees {
		paths = append(paths, a.Path)
	}
	start := e.Start()
	for _, p := range paths {
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		m := t.dirs[sk]
		if m == nil {
			m = map[string]time.Time{}
			t.dirs[sk] = m
		}
		old, seen := m[p]
		if seen && !start.Before(old) {
			continue
		}
		if !seen && len(m) >= maxSessionDirs {
			oldest := ""
			for q, st := range m {
				if oldest == "" || st.Before(m[oldest]) || st.Equal(m[oldest]) && q < oldest {
					oldest = q
				}
			}
			delete(m, oldest)
		}
		m[p] = start
		t.newDirs = append(t.newDirs, dirMark{path: p, start: start})
	}
}

// readOnlyTools never change files themselves (a subagent's own calls
// arrive as their own events).
var readOnlyTools = map[string]bool{
	"Read": true, "Glob": true, "Grep": true, "LS": true, "WebFetch": true, "WebSearch": true,
	"TodoWrite": true, "Task": true, "Agent": true, "NotebookRead": true, "BashOutput": true,
	"ExitPlanMode": true, "ToolSearch": true, "AskUserQuestion": true, "update_plan": true,
	"view_image": true, "web_search": true,
}

// call records what a tool call says about files: reported changes of a
// completed file call, or a possible unreported write.
func (t *Tracker) call(ref TurnRef, e Event) {
	var paths []string
	for _, p := range e.Paths {
		if p.Path != "" {
			paths = append(paths, filepath.Clean(p.Path))
			if e.Status == StatusCompleted {
				t.marks = append(t.marks, mark{ref: ref, path: filepath.Clean(p.Path), deleted: p.Op == OpDelete, from: e.Start(), to: e.RecvAt})
			}
		}
		if p.From != "" {
			paths = append(paths, filepath.Clean(p.From))
			if e.Status == StatusCompleted {
				t.marks = append(t.marks, mark{ref: ref, path: filepath.Clean(p.From), deleted: true, from: e.Start(), to: e.RecvAt})
			}
		}
	}
	switch {
	case len(paths) > 0 && e.Status == StatusCompleted:
		return
	case len(paths) == 0 && readOnlyTools[e.Tool]:
		return
	}
	// A failed or unfinished file call proves no change but may have made
	// part of one; anything else may have written any file.
	t.writers = append(t.writers, writer{ref: ref, paths: paths, from: e.Start(), to: e.RecvAt, exact: e.Duration > 0,
		open: e.Status == StatusInterrupted || e.Status == StatusUnknown || e.Status == ""})
}

// gitCommit matches a shell command that runs `git … commit`.
var gitCommit = regexp.MustCompile(`(^|[\s;&|(])git\s[^;&|]*?\bcommit\b`)

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Observe attributes a new observation seen at now; ok is false when it
// stays observed (it is still re-evaluated by Recheck for Recent). The
// caller acknowledges a verdict with Ack once recorded; until then Recheck
// offers it again.
func (t *Tracker) Observe(o Observation, now time.Time) (Verdict, bool) {
	o.Checkout = filepath.Clean(o.Checkout)
	none := Verdict{ID: o.ID, Attribution: AttrObserved}
	tr := &tracked{o: o, seen: now, acked: none, offered: none}
	t.recent = append(t.recent, tr)
	t.byID[o.ID] = append(t.byID[o.ID], tr)
	if len(t.recent) > maxRecent {
		t.forget(t.recent[0])
		t.recent = t.recent[1:]
	}
	v := t.evaluate(o)
	if !better(v, tr.acked) {
		return Verdict{}, false
	}
	tr.offered = v
	return v, true
}

// Ack records that verdicts were stored: they are not offered again.
func (t *Tracker) Ack(vs []Verdict) {
	for _, v := range vs {
		for _, tr := range t.byID[v.ID] {
			if better(v, tr.acked) {
				tr.acked = v
			}
		}
	}
}

// maxRecent bounds the observations kept for re-evaluation; past it the
// oldest is forgotten (it keeps its recorded verdict).
const maxRecent = 4096

// forget drops tr from the id index.
func (t *Tracker) forget(tr *tracked) {
	list := slices.DeleteFunc(t.byID[tr.o.ID], func(x *tracked) bool { return x == tr })
	if len(list) == 0 {
		delete(t.byID, tr.o.ID)
	} else {
		t.byID[tr.o.ID] = list
	}
}

// Recheck closes idle turns, re-evaluates the observations of the last
// Recent (and older ones that records received in time, or an
// unacknowledged verdict, concern), then forgets old state. It returns the
// verdicts better than the acknowledged ones.
func (t *Tracker) Recheck(now time.Time) []Verdict {
	t.closeIdle(now)
	horizon := now.Add(-Recent)
	var out []Verdict
	for _, tr := range t.recent {
		late := !t.firstRecv.IsZero() && !t.firstRecv.After(tr.seen.Add(Recent))
		fresh := !tr.stale && (!tr.seen.Before(horizon) || late || tr.pending())
		tr.stale = !fresh
		if !fresh && !t.newDirIn(tr.o) {
			continue
		}
		v := t.evaluate(tr.o)
		if !fresh && v.Attribution == AttrReported {
			// Only the session's new tie to the checkout is news: it never
			// makes an old change reported.
			v.Attribution = AttrDuringTurn
		}
		if better(v, tr.acked) {
			tr.offered = v
			out = append(out, v)
		}
	}
	t.firstRecv, t.newDirs = time.Time{}, nil
	t.expire(now)
	return out
}

// better reports whether v adds to last: a higher level, or more turns at
// the same level above observed.
func better(v, last Verdict) bool {
	if attrRank[v.Attribution] != attrRank[last.Attribution] {
		return attrRank[v.Attribution] > attrRank[last.Attribution]
	}
	return v.Attribution != AttrObserved && (len(v.Turns) > len(last.Turns) || len(v.Reported) > len(last.Reported))
}

func (t *Tracker) closeIdle(now time.Time) {
	for _, w := range t.windows {
		if w.end.IsZero() && now.Sub(w.last) >= IdleClose {
			w.end = w.last.Add(Slack)
			t.closed = append(t.closed, TurnClose{w.ref, w.end})
		}
	}
}

// newDirIn reports whether a shell command recorded since the last Recheck
// ties a session to o's checkout from a command that started (less Slack)
// by the time o ended: o is re-checked whatever its age.
func (t *Tracker) newDirIn(o Observation) bool {
	for _, d := range t.newDirs {
		if inside(o.Checkout, d.path) && !o.End.Before(d.start.Add(-Slack)) {
			return true
		}
	}
	return false
}

func (t *Tracker) expire(now time.Time) {
	old := now.Add(-keep)
	// Observations are kept for keep: a shell command that ends late can
	// still tie its session to their checkout (see newDirIn).
	t.recent = slices.DeleteFunc(t.recent, func(tr *tracked) bool {
		if tr.seen.Before(old) {
			t.forget(tr)
			return true
		}
		return false
	})
	// Keep agent state an observation seen now could still need: the
	// oldest observation start is bounded by its age in git, so keep an
	// hour of closed turns and marks.
	for ref, w := range t.windows {
		if !w.end.IsZero() && w.end.Before(old) {
			delete(t.windows, ref)
		}
	}
	t.marks = slices.DeleteFunc(t.marks, func(m mark) bool { return m.to.Before(old) })
	t.writers = slices.DeleteFunc(t.writers, func(w writer) bool {
		return t.windows[w.ref] == nil || t.writerEnd(w).Before(old)
	})
	live := map[sessionKey]bool{}
	for ref := range t.windows {
		live[sessionKey{ref.Provider, ref.SessionID}] = true
	}
	for sk := range t.dirs {
		if !live[sk] {
			delete(t.dirs, sk)
		}
	}
}

func (t *Tracker) evaluate(o Observation) Verdict {
	v := Verdict{ID: o.ID, Attribution: AttrObserved}
	overlapping := t.overlapping(o)
	switch o.Kind {
	case ObsCommit:
		var turns []*window
		for _, w := range overlapping {
			if w.gitCommit {
				turns = append(turns, w)
			}
		}
		if len(turns) > 0 {
			v.Attribution = AttrDuringTurn
			v.Source, v.Turns = sourceOf(turns), refsOf(turns)
		}
		return v
	case ObsChange:
		r, ok, involved := t.reported(o, &v)
		if ok {
			v.Attribution, v.Source, v.Turns = AttrReported, string(r[0].Provider), r
			return v
		}
		// Ambiguous evidence (competing reports, later writes) links the
		// turns involved without claiming the change.
		refs := refsOf(overlapping)
		for _, r := range involved {
			if !slices.Contains(refs, r) {
				refs = append(refs, r)
			}
		}
		if len(refs) > 0 {
			t.sortRefs(refs)
			v.Attribution, v.Source, v.Turns = AttrDuringTurn, sourceOfRefs(refs), refs
		}
		return v
	}
	if len(overlapping) > 0 {
		v.Attribution = AttrDuringTurn
		v.Source, v.Turns = sourceOf(overlapping), refsOf(overlapping)
	}
	return v
}

// reported finds the one session that reported every file of o with
// unambiguous evidence. v.Reported lists the files with such evidence;
// involved names the turns of ambiguous evidence.
func (t *Tracker) reported(o Observation, v *Verdict) (refs []TurnRef, ok bool, involved []TurnRef) {
	if len(o.Files) == 0 {
		return nil, false, nil
	}
	lower := o.Since
	if lower.IsZero() {
		lower = o.Start.Add(-Slack)
	}
	upper := o.End.Add(Slack)
	addRef := func(list *[]TurnRef, r TurnRef) {
		if !slices.Contains(*list, r) {
			*list = append(*list, r)
		}
	}
	var only *sessionKey // the session every clean file came from
	clean := 0
	for _, f := range o.Files {
		abs := filepath.Join(o.Checkout, filepath.FromSlash(f))
		// The calls that reported f since the previous scan, by session.
		latest := map[sessionKey]mark{}
		for _, m := range t.marks {
			if m.path != abs || m.to.Before(lower) || m.from.After(upper) {
				continue
			}
			sk := sessionKey{m.ref.Provider, m.ref.SessionID}
			if cur, seen := latest[sk]; !seen || !m.to.Before(cur.to) {
				latest[sk] = m
			}
		}
		if len(latest) == 0 {
			continue
		}
		var m mark
		for _, lm := range latest {
			m = lm
			addRef(&involved, lm.ref)
		}
		ambiguous := len(latest) > 1 || m.deleted != slices.Contains(o.Deleted, f)
		for _, w := range t.writers {
			if t.wrote(w, abs, o.Checkout, m.from, lower, o.End) {
				ambiguous = true
				addRef(&involved, w.ref)
			}
		}
		if ambiguous {
			continue
		}
		sk := sessionKey{m.ref.Provider, m.ref.SessionID}
		v.Reported = append(v.Reported, f)
		addRef(&refs, m.ref)
		if only == nil {
			only = &sk
		} else if *only != sk {
			only = &sessionKey{} // two sessions: none reported everything
		}
		clean++
	}
	if clean != len(o.Files) || only == nil || only.id == "" {
		return nil, false, involved
	}
	// Link every turn of the session that reported a file of o.
	for _, f := range o.Files {
		abs := filepath.Join(o.Checkout, filepath.FromSlash(f))
		for _, m := range t.marks {
			if m.path == abs && m.ref.Provider == only.provider && m.ref.SessionID == only.id &&
				!m.to.Before(lower) && !m.from.After(upper) {
				addRef(&refs, m.ref)
			}
		}
	}
	t.sortRefs(refs)
	return refs, true, nil
}

// wrote reports whether writer w may have changed path (in checkout) after
// a report made at after, before the scan at end: it ran past after and
// past the previous scan, and started by end.
func (t *Tracker) wrote(w writer, path, checkout string, after, since, end time.Time) bool {
	if w.paths != nil && !slices.Contains(w.paths, path) {
		return false
	}
	if win := t.windows[w.ref]; win == nil || (w.paths == nil && !t.relevant(win, checkout, t.writerEnd(w))) {
		return false
	}
	to := t.writerEnd(w)
	if to.Before(after) || to.Before(since) {
		return false
	}
	if !w.exact {
		end = end.Add(Slack) // started up to its receipt: allow for the hook's delay
	}
	return !w.from.After(end)
}

// writerEnd is when w stopped running: its receipt, or for an unfinished
// call the end of its turn (far ahead while the turn is open).
func (t *Tracker) writerEnd(w writer) time.Time {
	if !w.open {
		return w.to
	}
	if win := t.windows[w.ref]; win != nil && !win.end.IsZero() {
		return maxTime(w.to, win.end)
	}
	return w.to.Add(100 * 365 * 24 * time.Hour)
}

// overlapping lists the windows of sessions working in o's checkout that
// overlap it, by start.
func (t *Tracker) overlapping(o Observation) []*window {
	var out []*window
	for _, w := range t.windows {
		if w.start.After(o.End) || (!w.end.IsZero() && w.end.Before(o.Start)) {
			continue
		}
		if t.relevant(w, o.Checkout, o.End) {
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return lessWindow(out[i], out[j]) })
	return out
}

func lessWindow(a, b *window) bool {
	if !a.start.Equal(b.start) {
		return a.start.Before(b.start)
	}
	if a.ref.SessionID != b.ref.SessionID {
		return a.ref.SessionID < b.ref.SessionID
	}
	return a.ref.TurnKey < b.ref.TurnKey
}

func (t *Tracker) sortRefs(refs []TurnRef) {
	sort.SliceStable(refs, func(i, j int) bool {
		a, b := t.windows[refs[i]], t.windows[refs[j]]
		if a == nil || b == nil {
			return a != nil
		}
		return lessWindow(a, b)
	})
}

// relevant: the turn's session works in the checkout at `at` (its cwd is
// inside it, or contains it, or a shell command of the session that
// started by then, less Slack, and by the turn's end worked in it or
// created it), or the turn reported a file in it.
func (t *Tracker) relevant(w *window, checkout string, at time.Time) bool {
	cwd := w.cwd
	if s := t.sessions[sessionKey{w.ref.Provider, w.ref.SessionID}]; cwd == "" && s != nil {
		cwd = s.cwd
	}
	if cwd != "" && (inside(checkout, cwd) || inside(cwd, checkout)) {
		return true
	}
	for _, m := range t.marks {
		if m.ref == w.ref && inside(checkout, m.path) {
			return true
		}
	}
	for path, start := range t.dirs[sessionKey{w.ref.Provider, w.ref.SessionID}] {
		if !inside(checkout, path) || (!w.end.IsZero() && start.After(w.end)) {
			continue
		}
		if !at.Before(maxTime(w.start, start).Add(-Slack)) {
			return true
		}
	}
	return false
}

func sourceOf(ws []*window) string {
	p := ws[0].ref.Provider
	for _, w := range ws[1:] {
		if w.ref.Provider != p {
			return "unknown"
		}
	}
	return string(p)
}

func sourceOfRefs(refs []TurnRef) string {
	p := refs[0].Provider
	for _, r := range refs[1:] {
		if r.Provider != p {
			return "unknown"
		}
	}
	return string(p)
}

func refsOf(ws []*window) []TurnRef {
	out := make([]TurnRef, len(ws))
	for i, w := range ws {
		out[i] = w.ref
	}
	return out
}
