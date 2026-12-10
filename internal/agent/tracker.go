package agent

import (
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
//     (Write/Edit/apply_patch… calls that completed) within Slack of the
//     observation;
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
}

// Verdict is an attribution better than observed.
type Verdict struct {
	ID          string
	Attribution Attribution
	// Source is the provider, or "unknown" when the turns involved belong
	// to different providers.
	Source string
	Turns  []TurnRef // ordered by turn start
	// Reported lists the observation's files some session reported
	// changing (all of them when Attribution is AttrReported).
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
}

type window struct {
	ref        TurnRef
	client     string
	cwd        string
	start, end time.Time // end zero: open
	last       time.Time // latest event
	stopped    bool
	pending    map[string]bool // background tasks still running
	gitCommit  bool            // ran `git commit`
}

type mark struct {
	ref      TurnRef
	path     string // absolute, cleaned
	from, to time.Time
}

type tracked struct {
	o    Observation
	seen time.Time // when the Tracker got it
	last Verdict   // last verdict returned
}

// Tracker attributes observations to agent turns. It is not safe for
// concurrent use.
type Tracker struct {
	sessions map[sessionKey]*session
	windows  map[TurnRef]*window
	marks    []mark
	recent   []*tracked
}

// NewTracker returns an empty Tracker.
func NewTracker() *Tracker {
	return &Tracker{sessions: map[sessionKey]*session{}, windows: map[TurnRef]*window{}}
}

// Add feeds spooled agent records, in receive order.
func (t *Tracker) Add(recs []Record) {
	sorted := slices.Clone(recs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].RecvNS < sorted[j].RecvNS })
	for _, r := range sorted {
		t.add(r)
	}
}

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
	turnKey := e.TurnKey
	// Codex hooks and a `codex exec --json` stream can describe the same
	// thread, with different turn keys (turn_id vs exec sequence). The
	// exec stream then owns the turn lifecycle; hook tool events still
	// report files, attached to the exec stream's current turn.
	// TODO(m45 phase 0 Codex capture): this assumes a hook session_id
	// equals the exec thread_id; confirm with a real trusted capture.
	if e.Provider == Codex {
		switch {
		case r.Client == "codex-exec" && !s.exec:
			s.exec = true
			for ref, w := range t.windows {
				if ref.Provider == Codex && ref.SessionID == e.SessionID && w.client != "codex-exec" {
					delete(t.windows, ref)
				}
			}
		case r.Client != "codex-exec" && s.exec:
			if lifecycle[e.Kind] {
				return
			}
			turnKey = s.current
		}
	}
	if e.Kind == KindSessionEnd {
		for ref, w := range t.windows {
			if ref.Provider == e.Provider && ref.SessionID == e.SessionID && w.end.IsZero() {
				w.end = at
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
		}
		s.current = turnKey
	}
	w := t.windows[ref]
	if w == nil {
		w = &window{ref: ref, client: r.Client, start: e.Start(), cwd: s.cwd, pending: map[string]bool{}}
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
		if gitCommit.MatchString(e.Summary) {
			w.gitCommit = true
		}
		if e.Status != StatusCompleted {
			break // a failed or unfinished call proves no change
		}
		for _, p := range e.Paths {
			for _, path := range []string{p.Path, p.From} {
				if path != "" {
					t.marks = append(t.marks, mark{ref: ref, path: filepath.Clean(path), from: e.Start().Add(-Slack), to: at.Add(Slack)})
				}
			}
		}
	case KindStop, KindStopFailure, KindInterrupt:
		w.stopped = true
		for _, id := range e.Background {
			w.pending[id] = true
		}
		if len(w.pending) == 0 || e.Kind == KindInterrupt {
			w.end = maxTime(w.end, at.Add(Slack))
		} else {
			w.end = time.Time{}
		}
	case KindSubagentStop:
		delete(w.pending, e.AgentID)
		if w.stopped && len(w.pending) == 0 {
			w.end = maxTime(w.end, at.Add(Slack))
		}
	}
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
// stays observed (it is still re-evaluated by Recheck for Recent).
func (t *Tracker) Observe(o Observation, now time.Time) (Verdict, bool) {
	o.Checkout = filepath.Clean(o.Checkout)
	tr := &tracked{o: o, seen: now, last: Verdict{ID: o.ID, Attribution: AttrObserved}}
	t.recent = append(t.recent, tr)
	v := t.evaluate(o)
	if !better(v, tr.last) {
		return Verdict{}, false
	}
	tr.last = v
	return v, true
}

// Recheck closes idle turns, forgets old state and re-evaluates the
// observations of the last Recent: it returns those that improved.
func (t *Tracker) Recheck(now time.Time) []Verdict {
	t.expire(now)
	var out []Verdict
	for _, tr := range t.recent {
		v := t.evaluate(tr.o)
		if better(v, tr.last) {
			tr.last = v
			out = append(out, v)
		}
	}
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

func (t *Tracker) expire(now time.Time) {
	for _, w := range t.windows {
		if w.end.IsZero() && now.Sub(w.last) >= IdleClose {
			w.end = w.last.Add(Slack)
		}
	}
	horizon := now.Add(-Recent)
	t.recent = slices.DeleteFunc(t.recent, func(tr *tracked) bool { return tr.seen.Before(horizon) })
	// Keep agent state an observation seen now could still need: the
	// oldest observation start is bounded by its age in git, so keep an
	// hour of closed turns and marks.
	old := now.Add(-time.Hour)
	for ref, w := range t.windows {
		if !w.end.IsZero() && w.end.Before(old) {
			delete(t.windows, ref)
		}
	}
	t.marks = slices.DeleteFunc(t.marks, func(m mark) bool { return m.to.Before(old) })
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
		if r, ok := t.reported(o, &v); ok {
			v.Attribution, v.Source, v.Turns = AttrReported, string(r[0].Provider), r
			return v
		}
	}
	if len(overlapping) > 0 {
		v.Attribution = AttrDuringTurn
		v.Source, v.Turns = sourceOf(overlapping), refsOf(overlapping)
	}
	return v
}

// reported finds a session that reported every file of o; it fills
// v.Reported with every file any session reported.
func (t *Tracker) reported(o Observation, v *Verdict) ([]TurnRef, bool) {
	if len(o.Files) == 0 {
		return nil, false
	}
	bySession := map[sessionKey]map[string][]TurnRef{} // session → file → turns
	seen := map[string]bool{}
	for _, f := range o.Files {
		abs := filepath.Join(o.Checkout, filepath.FromSlash(f))
		for _, m := range t.marks {
			if m.path != abs || m.to.Before(o.Start) || m.from.After(o.End) {
				continue
			}
			sk := sessionKey{m.ref.Provider, m.ref.SessionID}
			if bySession[sk] == nil {
				bySession[sk] = map[string][]TurnRef{}
			}
			if !slices.Contains(bySession[sk][f], m.ref) {
				bySession[sk][f] = append(bySession[sk][f], m.ref)
			}
			seen[f] = true
		}
	}
	for _, f := range o.Files {
		if seen[f] {
			v.Reported = append(v.Reported, f)
		}
	}
	keys := make([]sessionKey, 0, len(bySession))
	for sk := range bySession {
		keys = append(keys, sk)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].provider != keys[j].provider {
			return keys[i].provider < keys[j].provider
		}
		return keys[i].id < keys[j].id
	})
	for _, sk := range keys {
		files := bySession[sk]
		if len(files) != len(o.Files) {
			continue
		}
		var refs []TurnRef
		for _, f := range o.Files {
			for _, r := range files[f] {
				if !slices.Contains(refs, r) {
					refs = append(refs, r)
				}
			}
		}
		t.sortRefs(refs)
		return refs, true
	}
	return nil, false
}

// overlapping lists the windows of sessions working in o's checkout that
// overlap it, by start.
func (t *Tracker) overlapping(o Observation) []*window {
	var out []*window
	for _, w := range t.windows {
		if w.start.After(o.End) || (!w.end.IsZero() && w.end.Before(o.Start)) {
			continue
		}
		if t.relevant(w, o.Checkout) {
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

// relevant: the turn's session works in the checkout (its cwd is inside
// it, or contains it), or the turn reported a file in it.
func (t *Tracker) relevant(w *window, checkout string) bool {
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

func refsOf(ws []*window) []TurnRef {
	out := make([]TurnRef, len(ws))
	for i, w := range ws {
		out[i] = w.ref
	}
	return out
}
