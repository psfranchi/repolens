package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/store"
)

// Agent attribution in a live session. One attributor goroutine owns the
// agent.Tracker: it drains the spool `repolens ingest` appends to (woken
// by filesystem events, debounced, with a fallback poll), records the
// events in the store, and upgrades the attribution of git observations
// that agent turns explain. Observations reach it from the collector
// through attribJournal, which wraps the store's journal (gitsrc does not
// know about agents).

// Drainer timing.
const (
	spoolDebounce = 20 * time.Millisecond
	spoolPoll     = 5 * time.Second
)

// agentStore is what the attributor needs of the store.
type agentStore interface {
	IngestEvents(ctx context.Context, recs []agent.Record) (store.IngestResult, error)
	Attribute(ctx context.Context, ups []store.AttributionUpdate) error
	CloseTurns(ctx context.Context, ends []store.TurnEnd) error
	RecordIngestProblem(ctx context.Context, client string, drops int64, errMsg string) error
	AgentTurns(ctx context.Context, refs []store.TurnRef) ([]model.Event, error)
	AgentHealth(ctx context.Context) (model.AgentHealth, error)
	AgentSessions(ctx context.Context) ([]agent.SessionState, error)
	ReconcileTurns(ctx context.Context) ([]store.TurnRef, error)
}

type attributor struct {
	store   agentStore
	spool   agent.Spool
	tracker *agent.Tracker
	now     func() time.Time
	send    func(msg any) // to the UI: model events and notices
	obs     chan agent.Observation
	onPoll  func()                     // nil, or run at every fallback poll (retries)
	roots   func() (agent.Roots, bool) // nil, or the current roots: drained paths outside them are dropped

	debounce, poll time.Duration
	drops          int64             // spool drops already recorded
	lastErr        string            // last problem shown, so it is not repeated
	health         model.AgentHealth // last health sent to the UI
	closing        []store.TurnEnd   // turns closed without a Stop, not stored yet
}

func newAttributor(s agentStore, spool agent.Spool, send func(any)) *attributor {
	return &attributor{store: s, spool: spool, tracker: agent.NewTracker(), now: time.Now, send: send,
		obs: make(chan agent.Observation, 256), debounce: spoolDebounce, poll: spoolPoll}
}

// observe hands a git observation to the attributor; it waits for room
// only as long as ctx lasts.
func (a *attributor) observe(ctx context.Context, o agent.Observation) {
	select {
	case a.obs <- o:
	case <-ctx.Done():
	}
}

// run works until ctx ends. The spool's backlog (events spooled while no
// monitor ran) is recorded first, without attributing: the observations it
// could explain were recorded long ago.
func (a *attributor) run(ctx context.Context) {
	a.restore(ctx)
	a.drain(ctx, false)
	var events <-chan fsnotify.Event
	var errs <-chan error
	if err := os.MkdirAll(a.spool.Dir, 0o700); err == nil {
		if w, err := fsnotify.NewWatcher(); err == nil {
			defer w.Close()
			if w.Add(a.spool.Dir) == nil {
				events, errs = w.Events, w.Errors
			}
		}
	}
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	defer debounce.Stop()
	poll := time.NewTicker(a.poll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-a.obs:
			a.observed(ctx, o)
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if filepath.Base(ev.Name) == agent.SpoolFile && ev.Op&(fsnotify.Write|fsnotify.Create) != 0 {
				debounce.Reset(a.debounce)
			}
		case _, ok := <-errs:
			if !ok {
				errs = nil
			}
		case <-debounce.C:
			a.drain(ctx, true)
		case <-poll.C:
			if a.onPoll != nil {
				a.onPoll()
			}
			a.drain(ctx, true)
		}
	}
}

// observed attributes one git observation as soon as it is recorded.
func (a *attributor) observed(ctx context.Context, o agent.Observation) {
	if v, ok := a.tracker.Observe(o, a.now()); ok {
		a.apply(ctx, []agent.Verdict{v})
	}
}

// restore picks up where the previous monitor left: it repairs stored
// turns left running by subagent events filed under the wrong turn (and
// shows them again), then tells the tracker which turn launched each
// subagent of the active sessions, so their later events keep going there.
func (a *attributor) restore(ctx context.Context) {
	refs, err := a.store.ReconcileTurns(ctx)
	if err != nil && ctx.Err() == nil {
		a.problem("agent turns: " + err.Error())
	}
	a.showTurns(ctx, refs, true)
	states, err := a.store.AgentSessions(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.problem("agent sessions: " + err.Error())
		}
		return
	}
	a.tracker.Restore(states)
}

// errRootsUnreadable defers a batch holding records ingest did not scope
// while roots.json cannot be read: they stay in the spool, never stored
// unfiltered.
var errRootsUnreadable = errors.New("roots.json unreadable: spooled events wait until it is")

// scope drops reported paths outside the current roots, as ingest does, in
// records ingest did not scope (spooled by an older build or by hand).
// Records marked scoped are kept as ingest wrote them: a later roots
// rewrite must not strip their paths.
func (a *attributor) scope(recs []agent.Record) error {
	if a.roots == nil {
		return nil
	}
	var roots agent.Roots
	loaded := false
	for i := range recs {
		if recs[i].Scoped {
			continue
		}
		if !loaded {
			rs, ok := a.roots()
			if !ok {
				return errRootsUnreadable
			}
			roots, loaded = rs, true
		}
		scopeEvent(roots, &recs[i].Event)
	}
	return nil
}

// drain records spooled events, feeds them to the tracker, shows the turns
// they touched and the adapter health and, when attribute is set, applies
// what recent observations gained. Backlog turns (attribute unset) arrive
// as restored history: they never count as new.
func (a *attributor) drain(ctx context.Context, attribute bool) {
	var refs []store.TurnRef
	st, err := a.spool.Drain(a.now(), func(recs []agent.Record) error {
		if err := a.scope(recs); err != nil {
			return err
		}
		recs = a.tracker.Normalize(recs) // store and tracker agree on turns
		if _, err := a.store.IngestEvents(ctx, recs); err != nil {
			if store.IsDataError(err) { // only the batch's own fault counts toward quarantine
				return agent.BadBatch(err)
			}
			return err
		}
		a.tracker.Add(recs)
		refs = append(refs, turnRefs(recs)...)
		return nil
	})
	stopping := ctx.Err() != nil
	if stopping && st.Quarantined+st.Deleted == 0 {
		return
	}
	if stopping { // shutting down: still report the files that left the spool
		ctx, err = context.WithoutCancel(ctx), nil
	}
	msg := ""
	switch {
	case err != nil:
		msg = "agent events: " + err.Error()
	case st.Quarantined+st.Deleted > 0:
		msg = fmt.Sprintf("agent events: %d spool files could not be drained", st.Quarantined+st.Deleted)
		if st.Quarantined > 0 {
			msg += fmt.Sprintf("; %d moved to %s", st.Quarantined, filepath.Join(a.spool.Dir, agent.QuarantineDir))
		}
		if st.Deleted > 0 {
			msg += fmt.Sprintf("; %d deleted (their events counted as dropped)", st.Deleted)
		}
	case st.Malformed > 0:
		msg = fmt.Sprintf("agent events: %d unreadable spool lines skipped", st.Malformed)
	}
	if drops := a.spool.Drops(); drops != a.drops || msg != "" {
		if a.store.RecordIngestProblem(ctx, "spool", drops, msg) == nil {
			a.drops = drops
		}
	}
	a.problem(msg)
	if stopping {
		return
	}
	if attribute {
		a.apply(ctx, a.tracker.Recheck(a.now()))
	}
	refs = append(refs, a.closeTurns(ctx)...)
	a.showTurns(ctx, refs, !attribute)
	a.showHealth(ctx)
}

// closeTurns ends, in the store, the turns the tracker closed without a
// Stop (next prompt, session end, idle) and names them so the UI stops
// showing them running. A failed write is retried at the next drain.
func (a *attributor) closeTurns(ctx context.Context) []store.TurnRef {
	for _, c := range a.tracker.Closed() {
		a.closing = append(a.closing, store.TurnEnd{At: c.At,
			Ref: store.TurnRef{Provider: string(c.Ref.Provider), SessionID: c.Ref.SessionID, TurnKey: c.Ref.TurnKey}})
	}
	if len(a.closing) == 0 {
		return nil
	}
	if err := a.store.CloseTurns(ctx, a.closing); err != nil {
		if ctx.Err() == nil {
			a.problem("agent turns: " + err.Error())
		}
		return nil
	}
	var refs []store.TurnRef
	for _, c := range a.closing {
		if !slices.Contains(refs, c.Ref) {
			refs = append(refs, c.Ref)
		}
	}
	a.closing = nil
	return refs
}

// turnRefs names the turns records touched, once each; a session end
// names its session (its latest turn).
func turnRefs(recs []agent.Record) []store.TurnRef {
	var out []store.TurnRef
	for _, r := range recs {
		e := r.Event
		if e.SessionID == "" || (e.TurnKey == "" && e.Kind != agent.KindSessionEnd) {
			continue
		}
		ref := store.TurnRef{Provider: string(e.Provider), SessionID: e.SessionID, TurnKey: e.TurnKey}
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// showTurns sends the named turns (interaction and agent activities).
func (a *attributor) showTurns(ctx context.Context, refs []store.TurnRef, restored bool) {
	if len(refs) == 0 {
		return
	}
	evs, err := a.store.AgentTurns(ctx, refs)
	if err != nil {
		if ctx.Err() == nil {
			a.problem("agent turns: " + err.Error())
		}
		return
	}
	for _, e := range evs {
		e.Restored = restored
		a.send(e)
	}
}

// showHealth sends the adapter health when it changed.
func (a *attributor) showHealth(ctx context.Context) {
	h, err := a.store.AgentHealth(ctx)
	if err != nil || slices.Equal(h, a.health) {
		return
	}
	a.health = h
	a.send(h)
}

// apply records verdicts and tells the UI. Only stored verdicts are
// acknowledged: the tracker offers the others again at the next drain.
func (a *attributor) apply(ctx context.Context, vs []agent.Verdict) {
	if len(vs) == 0 {
		return
	}
	ups := make([]store.AttributionUpdate, len(vs))
	for i, v := range vs {
		ups[i] = store.AttributionUpdate{Observation: v.ID, Attribution: store.Attribution(v.Attribution), Source: v.Source}
		for _, t := range v.Turns {
			ups[i].Turns = append(ups[i].Turns, store.TurnRef{Provider: string(t.Provider), SessionID: t.SessionID, TurnKey: t.TurnKey})
		}
	}
	if err := a.store.Attribute(ctx, ups); err != nil {
		if ctx.Err() == nil {
			a.problem("agent attribution: " + err.Error())
		}
		return
	}
	a.tracker.Ack(vs)
	for _, v := range vs {
		r := &model.Reattribution{Activity: v.ID, Source: modelSource(v.Source), Attribution: model.Attribution(v.Attribution)}
		for _, t := range v.Turns {
			r.Turns = append(r.Turns, model.InteractionID(modelSource(string(t.Provider)), t.SessionID, t.TurnKey))
		}
		a.send(model.Event{Reattribute: r})
	}
}

func modelSource(s string) model.Source {
	switch s {
	case string(agent.Claude):
		return model.SourceClaude
	case string(agent.Codex):
		return model.SourceCodex
	}
	return model.SourceUnknown
}

// problem shows a drain or attribution problem once (until it changes).
func (a *attributor) problem(msg string) {
	if msg == a.lastErr {
		return
	}
	a.lastErr = msg
	if msg != "" {
		a.send(model.Notice{Text: msg})
	}
}

// obsKinds maps the git observations agents can explain.
var obsKinds = map[string]agent.ObsKind{
	gitsrc.KindSave:   agent.ObsChange,
	gitsrc.KindStage:  agent.ObsStage,
	gitsrc.KindCommit: agent.ObsCommit,
}

// attribJournal is the collector's journal in a live session: it passes
// every call to the store's journal, then hands recorded observations to
// the attributor and reports newly enrolled checkouts.
type attribJournal struct {
	gitsrc.Journal
	observe  func(context.Context, agent.Observation)
	enrolled func(path string) // nil: nothing to do

	mu    sync.Mutex
	paths map[string]string // worktree ID → checkout path
}

func newAttribJournal(j gitsrc.Journal, observe func(context.Context, agent.Observation), enrolled func(string)) *attribJournal {
	return &attribJournal{Journal: j, observe: observe, enrolled: enrolled, paths: map[string]string{}}
}

func (j *attribJournal) Enroll(ctx context.Context, repo gitsrc.Repo, w model.Worktree) (gitsrc.Resume, error) {
	r, err := j.Journal.Enroll(ctx, repo, w)
	if err != nil {
		return r, err
	}
	j.mu.Lock()
	j.paths[r.ID] = w.Path
	j.mu.Unlock()
	if j.enrolled != nil {
		j.enrolled(w.Path)
	}
	return r, nil
}

func (j *attribJournal) Record(ctx context.Context, b gitsrc.Batch) error {
	err := j.Journal.Record(ctx, b)
	if err != nil && !errors.Is(err, gitsrc.ErrRecorded) {
		return err // not recorded: nothing to attribute
	}
	j.mu.Lock()
	path := j.paths[b.Worktree]
	j.mu.Unlock()
	if path == "" {
		return err
	}
	gone := map[string]bool{} // version ID → its working file is deleted
	for _, v := range b.Versions {
		if v.Y == 'D' || (v.X == 'D' && v.Y == '.' && !v.Untracked) {
			gone[v.Version.ID] = true
		}
	}
	for _, o := range b.Observations {
		kind, ok := obsKinds[o.Kind]
		if !ok {
			continue
		}
		a := o.Activity
		ob := agent.Observation{ID: a.ID, Checkout: path, Files: a.Files, Kind: kind, Start: a.Start, End: a.End, Since: b.Since}
		for i, id := range a.VersionIDs {
			if gone[id] && i < len(a.Files) {
				ob.Deleted = append(ob.Deleted, a.Files[i])
			}
		}
		j.observe(ctx, ob)
	}
	return err
}

func (j *attribJournal) Retire(ctx context.Context, worktree string) error {
	j.mu.Lock()
	delete(j.paths, worktree)
	j.mu.Unlock()
	return j.Journal.Retire(ctx, worktree)
}

// rootsRefresher rewrites roots.json when a checkout not listed yet is
// enrolled (a worktree created while monitoring), so ingest keeps its
// agent events. A failed write is retried by the next enrollment or retry.
type rootsRefresher struct {
	store  *store.Store
	notice func(string)

	mu      sync.Mutex
	known   map[string]bool // written to roots.json
	pending map[string]bool // enrolled, not written yet
	failing bool            // the failure was shown: not again until a write works
}

func newRootsRefresher(s *store.Store, watched []string, notice func(string)) *rootsRefresher {
	r := &rootsRefresher{store: s, notice: notice, known: map[string]bool{}, pending: map[string]bool{}}
	for _, p := range watched {
		r.known[filepath.Clean(p)] = true
	}
	return r
}

func (r *rootsRefresher) enrolled(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	path = filepath.Clean(path)
	if r.known[path] {
		return
	}
	r.pending[path] = true
	r.flush()
}

// retry writes the checkouts a failed write left out.
func (r *rootsRefresher) retry() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) > 0 {
		r.flush()
	}
}

func (r *rootsRefresher) flush() {
	all := make([]string, 0, len(r.known)+len(r.pending))
	for p := range r.known {
		all = append(all, p)
	}
	for p := range r.pending {
		all = append(all, p)
	}
	if err := writeRootsFile(context.Background(), r.store, all); err != nil {
		if !r.failing {
			r.failing = true
			r.notice("agent roots: " + err.Error())
		}
		return
	}
	for p := range r.pending {
		r.known[p] = true
	}
	clear(r.pending)
	r.failing = false
}
