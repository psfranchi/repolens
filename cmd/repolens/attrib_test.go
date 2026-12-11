package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/store"
)

// fakeAgentStore records what the attributor writes.
type fakeAgentStore struct {
	mu        sync.Mutex
	ingested  []agent.Record
	attrib    []store.AttributionUpdate
	problems  []string
	failNext  error
	closed    []store.TurnEnd
	attribErr error         // the next Attribute fails with it
	got       chan struct{} // signalled on every ingest
	turns     []store.TurnRef
	health    model.AgentHealth
	sessions  []agent.SessionState // AgentSessions answers these
	stuck     []store.TurnRef      // ReconcileTurns answers these
}

func newFakeAgentStore() *fakeAgentStore { return &fakeAgentStore{got: make(chan struct{}, 16)} }

func (f *fakeAgentStore) IngestEvents(_ context.Context, recs []agent.Record) (store.IngestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failNext; err != nil {
		f.failNext = nil
		return store.IngestResult{}, err
	}
	f.ingested = append(f.ingested, recs...)
	select {
	case f.got <- struct{}{}:
	default:
	}
	return store.IngestResult{Inserted: len(recs)}, nil
}

func (f *fakeAgentStore) Attribute(_ context.Context, ups []store.AttributionUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.attribErr; err != nil {
		f.attribErr = nil
		return err
	}
	f.attrib = append(f.attrib, ups...)
	return nil
}

func (f *fakeAgentStore) CloseTurns(_ context.Context, ends []store.TurnEnd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, ends...)
	return nil
}

func (f *fakeAgentStore) RecordIngestProblem(_ context.Context, client string, drops int64, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.problems = append(f.problems, msg)
	return nil
}

// AgentTurns answers one agent activity per ref.
func (f *fakeAgentStore) AgentTurns(_ context.Context, refs []store.TurnRef) ([]model.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns = append(f.turns, refs...)
	var out []model.Event
	if f.health == nil {
		return nil, nil // the plain attribution test: no turn events
	}
	for _, r := range refs {
		it := model.Interaction{ID: model.InteractionID(model.Source(r.Provider), r.SessionID, r.TurnKey)}
		out = append(out, model.Event{Interaction: &it, Activity: model.Activity{ID: "agent-" + r.TurnKey, Type: model.ActivityAgent}})
	}
	return out, nil
}

func (f *fakeAgentStore) AgentHealth(context.Context) (model.AgentHealth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.health), nil
}

func (f *fakeAgentStore) AgentSessions(context.Context) ([]agent.SessionState, error) {
	return f.sessions, nil
}

func (f *fakeAgentStore) ReconcileTurns(context.Context) ([]store.TurnRef, error) {
	return f.stuck, nil
}

func claudeRecord(kind agent.Kind, at time.Time, paths ...string) agent.Record {
	e := agent.Event{Provider: agent.Claude, SessionID: "s1", TurnKey: "p1", Kind: kind, Cwd: "/work/repo", RecvAt: at}
	for _, p := range paths {
		e.Tool, e.Status = "Write", agent.StatusCompleted
		e.Paths = append(e.Paths, agent.PathChange{Path: p, Op: agent.OpUpdate})
	}
	return agent.NewRecord("claude", e)
}

type sent struct {
	mu   sync.Mutex
	msgs []any
}

func (s *sent) send(m any) { s.mu.Lock(); s.msgs = append(s.msgs, m); s.mu.Unlock() }

func TestAttributorDrainAttributesRecentObservations(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	var out sent
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, out.send)
	a.now = func() time.Time { return now }
	ctx := context.Background()

	// Backlog: recorded and tracked, never attributed.
	if _, err := spool.Append([]agent.Record{claudeRecord(agent.KindStop, now.Add(-time.Hour))}); err != nil {
		t.Fatal(err)
	}
	a.drain(ctx, false)
	if len(fs.ingested) != 1 || len(fs.attrib) != 0 {
		t.Fatalf("backlog: ingested %d, attributed %d", len(fs.ingested), len(fs.attrib))
	}

	// A save observed before its agent event arrives.
	if v, ok := a.tracker.Observe(agent.Observation{ID: "wt#7", Checkout: "/work/repo", Files: []string{"a.txt"},
		Kind: agent.ObsChange, Start: now, End: now}, now); ok {
		t.Fatalf("no event yet: %+v", v)
	}
	spool.Append([]agent.Record{
		claudeRecord(agent.KindPrompt, now.Add(-5*time.Second)),
		claudeRecord(agent.KindTool, now.Add(-200*time.Millisecond), "/work/repo/a.txt"),
	})
	now = now.Add(time.Second)
	a.drain(ctx, true)
	want := []store.AttributionUpdate{{Observation: "wt#7", Attribution: store.Reported, Source: "claude",
		Turns: []store.TurnRef{{Provider: "claude", SessionID: "s1", TurnKey: "p1"}}}}
	if !reflect.DeepEqual(fs.attrib, want) {
		t.Fatalf("attributed %+v, want %+v", fs.attrib, want)
	}
	wantMsg := model.Event{Reattribute: &model.Reattribution{Activity: "wt#7", Source: model.SourceClaude, Attribution: model.AttributionReported,
		Turns: []string{"claude/s1/p1"}}}
	if len(out.msgs) != 1 || !reflect.DeepEqual(out.msgs[0], wantMsg) {
		t.Fatalf("sent %#v", out.msgs)
	}

	// A failed ingest keeps the batch for the next drain and says so once.
	spool.Append([]agent.Record{claudeRecord(agent.KindStop, now)})
	fs.failNext = errors.New("disk full")
	a.drain(ctx, true)
	a.drain(ctx, true)
	if n := len(fs.ingested); n != 4 {
		t.Fatalf("retried batch: ingested %d records, want 4", n)
	}
	notices := 0
	for _, m := range out.msgs {
		if _, ok := m.(model.Notice); ok {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("notices %d, want 1: %#v", notices, out.msgs)
	}
}

func TestAttributorWakesOnSpoolWrites(t *testing.T) {
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	a.poll = time.Hour // only the filesystem event can wake it
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.After(5 * time.Second)
	for {
		// The watcher may not be in place yet: append until a drain sees it.
		spool.Append([]agent.Record{claudeRecord(agent.KindPrompt, time.Now())})
		select {
		case <-fs.got:
			return
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			t.Fatal("spool write not drained")
		}
	}
}

// fakeJournal is a journal recording nothing.
type fakeJournal struct {
	gitsrc.Journal
	err     error
	retired []string
}

func (f *fakeJournal) Enroll(_ context.Context, _ gitsrc.Repo, w model.Worktree) (gitsrc.Resume, error) {
	return gitsrc.Resume{ID: w.ID + "#g2"}, nil
}
func (f *fakeJournal) Record(context.Context, gitsrc.Batch) error { return f.err }
func (f *fakeJournal) Retire(_ context.Context, id string) error {
	f.retired = append(f.retired, id)
	return nil
}

func TestAttribJournalHandsOverRecordedObservations(t *testing.T) {
	inner := &fakeJournal{}
	var got []agent.Observation
	var enrolled []string
	j := newAttribJournal(inner, func(_ context.Context, o agent.Observation) { got = append(got, o) },
		func(p string) { enrolled = append(enrolled, p) })
	ctx := context.Background()
	r, err := j.Enroll(ctx, gitsrc.Repo{}, model.Worktree{ID: "wt", Path: "/work/repo"})
	if err != nil || r.ID != "wt#g2" || !reflect.DeepEqual(enrolled, []string{"/work/repo"}) {
		t.Fatalf("enroll: %+v %v %v", r, err, enrolled)
	}
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	prev := at.Add(-time.Second)
	b := gitsrc.Batch{Worktree: "wt#g2", Since: prev, Versions: []gitsrc.VersionRecord{
		{Version: model.FileVersion{ID: "v1", Path: "a.txt"}, X: '.', Y: 'M'},
		{Version: model.FileVersion{ID: "v2", Path: "b.txt"}, X: '.', Y: 'D'},
		{Version: model.FileVersion{ID: "v3", Path: "c.txt"}, X: 'D', Y: '.'},
		{Version: model.FileVersion{ID: "v4", Path: "d.txt"}, X: 'D', Y: '.', Untracked: true},
	}, Observations: []gitsrc.Observation{
		{Kind: gitsrc.KindSave, Activity: model.Activity{ID: "wt#g2#1", Files: []string{"a.txt", "b.txt", "c.txt", "d.txt"},
			VersionIDs: []string{"v1", "v2", "v3", "v4"}, Start: at, End: at}},
		{Kind: gitsrc.KindHead, Activity: model.Activity{ID: "wt#g2#2"}},
		{Kind: gitsrc.KindCommit, Activity: model.Activity{ID: "wt#g2#3", Start: at, End: at}},
	}}
	if err := j.Record(ctx, b); err != nil {
		t.Fatal(err)
	}
	want := []agent.Observation{
		{ID: "wt#g2#1", Checkout: "/work/repo", Files: []string{"a.txt", "b.txt", "c.txt", "d.txt"}, Kind: agent.ObsChange,
			Start: at, End: at, Since: prev, Deleted: []string{"b.txt", "c.txt"}},
		{ID: "wt#g2#3", Checkout: "/work/repo", Kind: agent.ObsCommit, Start: at, End: at, Since: prev},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("observed %+v", got)
	}
	// Not recorded: nothing to attribute. Recorded with a follow-up error: attributed.
	got = nil
	inner.err = errors.New("disk full")
	if j.Record(ctx, b) == nil || len(got) != 0 {
		t.Fatalf("failed record handed over %d observations", len(got))
	}
	inner.err = gitsrc.ErrRecorded
	if !errors.Is(j.Record(ctx, b), gitsrc.ErrRecorded) || len(got) != 2 {
		t.Fatalf("recorded batch: %d observations", len(got))
	}
	// A retired checkout's batches are not attributed.
	got = nil
	j.Retire(ctx, "wt#g2")
	inner.err = nil
	if j.Record(ctx, b); len(got) != 0 || !reflect.DeepEqual(inner.retired, []string{"wt#g2"}) {
		t.Fatalf("retired: %d observations, retired %v", len(got), inner.retired)
	}
}

func TestRootsRefresherAddsEnrolledCheckouts(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "repolens.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var notices []string
	r := newRootsRefresher(s, []string{"/work/repo"}, func(n string) { notices = append(notices, n) })
	r.enrolled("/work/repo") // known: roots.json untouched
	if exists(filepath.Join(dir, agent.RootsFile)) {
		t.Fatal("known checkout rewrote roots")
	}
	r.enrolled("/work/repo-feature")
	roots, err := agent.LoadRoots(filepath.Join(dir, agent.RootsFile))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, root := range roots {
		paths = append(paths, root.Path)
	}
	if !reflect.DeepEqual(paths, []string{"/work/repo", "/work/repo-feature"}) || len(notices) != 0 {
		t.Fatalf("roots %v, notices %v", paths, notices)
	}
}

// A failed roots.json write is retried, by the next enrollment or the
// periodic retry, and reported once (S9).
func TestRootsRefresherRetriesFailedWrites(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "repolens.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rootsFile := filepath.Join(dir, agent.RootsFile)
	if err := os.MkdirAll(filepath.Join(rootsFile, "blocker"), 0o700); err != nil { // the rename fails
		t.Fatal(err)
	}
	var notices []string
	r := newRootsRefresher(s, []string{"/work/repo"}, func(n string) { notices = append(notices, n) })
	r.enrolled("/work/repo-feature")
	r.enrolled("/work/repo-feature")
	r.retry()
	if len(notices) != 1 {
		t.Fatalf("notices %v, want the failure once", notices)
	}
	os.RemoveAll(rootsFile)
	r.retry()
	roots, err := agent.LoadRoots(rootsFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := roots.Match("/work/repo-feature"); !ok {
		t.Fatalf("roots %+v miss the checkout whose write failed", roots)
	}
	os.Remove(rootsFile)
	r.retry() // nothing pending: no write
	if exists(rootsFile) {
		t.Fatal("retry rewrote roots with nothing pending")
	}
}

// Drained turns reach the UI (backlog ones as restored history), and the
// adapter health whenever it changes.
func TestAttributorShowsTurnsAndHealth(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	fs.health = model.AgentHealth{{Client: "claude", LastEvent: now, Events: 1}}
	var out sent
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, out.send)
	a.now = func() time.Time { return now }
	ctx := context.Background()

	end := agent.NewRecord("claude", agent.Event{Provider: agent.Claude, SessionID: "s1", Kind: agent.KindSessionEnd, RecvAt: now})
	spool.Append([]agent.Record{claudeRecord(agent.KindPrompt, now), claudeRecord(agent.KindStop, now), end})
	a.drain(ctx, false)
	wantRefs := []store.TurnRef{{Provider: "claude", SessionID: "s1", TurnKey: "p1"}, {Provider: "claude", SessionID: "s1"}}
	if !reflect.DeepEqual(fs.turns, wantRefs) {
		t.Fatalf("turns asked %+v, want %+v", fs.turns, wantRefs)
	}
	var events, health int
	for _, m := range out.msgs {
		switch m := m.(type) {
		case model.Event:
			events++
			if !m.Restored || m.Interaction == nil {
				t.Errorf("backlog turn event %+v, want restored with its interaction", m)
			}
		case model.AgentHealth:
			health++
		}
	}
	if events != 2 || health != 1 {
		t.Fatalf("sent %d turn events, %d health, want 2 and 1: %#v", events, health, out.msgs)
	}

	out.msgs = nil
	spool.Append([]agent.Record{claudeRecord(agent.KindTool, now)})
	a.drain(ctx, true)
	if len(out.msgs) != 1 || out.msgs[0].(model.Event).Restored {
		t.Fatalf("live drain sent %#v, want one live turn event and no unchanged health", out.msgs)
	}
	fs.health[0].Drops = 3
	a.drain(ctx, true)
	if len(out.msgs) != 2 {
		t.Fatalf("changed health not sent: %#v", out.msgs)
	}
}

// The store records Codex hook events the way the tracker sees them: tool
// calls in the exec turn, no hook lifecycle (S5).
func TestAttributorStoresNormalizedCodexEvents(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	a.now = func() time.Time { return now }
	codex := func(client, turn string, kind agent.Kind, ms int) agent.Record {
		return agent.NewRecord(client, agent.Event{Provider: agent.Codex, SessionID: "thr", TurnKey: turn, Kind: kind,
			Cwd: "/work/repo", RecvAt: now.Add(time.Duration(ms) * time.Millisecond)})
	}
	spool.Append([]agent.Record{
		codex("codex-exec", "thr#x#1", agent.KindPrompt, 0),
		codex("codex", "turn-abc", agent.KindPrompt, 10),
		codex("codex", "turn-abc", agent.KindTool, 20),
		codex("codex", "turn-abc", agent.KindStop, 30),
	})
	a.drain(context.Background(), true)
	var got []string
	for _, r := range fs.ingested {
		got = append(got, r.Client+":"+string(r.Event.Kind)+":"+r.Event.TurnKey)
	}
	if want := []string{"codex-exec:prompt:thr#x#1", "codex:tool:thr#x#1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
}

// A failed attribution write is retried at the next drain; the UI hears of
// it only once it is stored (S7).
func TestAttributorRetriesFailedAttribution(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	var out sent
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, out.send)
	a.now = func() time.Time { return now }
	ctx := context.Background()
	spool.Append([]agent.Record{
		claudeRecord(agent.KindPrompt, now.Add(-5*time.Second)),
		claudeRecord(agent.KindTool, now.Add(-200*time.Millisecond), "/work/repo/a.txt"),
	})
	a.drain(ctx, true)
	fs.attribErr = errors.New("database is locked")
	if v, ok := a.tracker.Observe(agent.Observation{ID: "wt#7", Checkout: "/work/repo", Files: []string{"a.txt"},
		Kind: agent.ObsChange, Start: now, End: now}, now); ok {
		a.apply(ctx, []agent.Verdict{v})
	}
	if len(fs.attrib) != 0 {
		t.Fatalf("failed write recorded %+v", fs.attrib)
	}
	now = now.Add(spoolPoll)
	a.drain(ctx, true)
	if len(fs.attrib) != 1 || fs.attrib[0].Attribution != store.Reported {
		t.Fatalf("retry wrote %+v", fs.attrib)
	}
	now = now.Add(spoolPoll)
	a.drain(ctx, true)
	if len(fs.attrib) != 1 {
		t.Fatalf("acknowledged verdict written again: %+v", fs.attrib)
	}
	var reattributed int
	for _, m := range out.msgs {
		if e, ok := m.(model.Event); ok && e.Reattribute != nil {
			reattributed++
		}
	}
	if reattributed != 1 {
		t.Errorf("UI got %d reattributions, want 1 (after the stored retry)", reattributed)
	}
}

// A turn the tracker closes without its Stop (here: idle) is ended in the
// store and re-sent to the UI, which otherwise shows it running forever.
func TestAttributorSendsTurnsClosedWithoutStop(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	fs.health = model.AgentHealth{{Client: "claude"}}
	var out sent
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, out.send)
	a.now = func() time.Time { return now }
	ctx := context.Background()
	spool.Append([]agent.Record{claudeRecord(agent.KindPrompt, now)})
	a.drain(ctx, true)
	fs.turns = nil
	now = now.Add(agent.IdleClose + time.Minute)
	a.drain(ctx, true)
	ref := store.TurnRef{Provider: "claude", SessionID: "s1", TurnKey: "p1"}
	if len(fs.closed) != 1 || fs.closed[0].Ref != ref {
		t.Fatalf("closed %+v", fs.closed)
	}
	if !reflect.DeepEqual(fs.turns, []store.TurnRef{ref}) {
		t.Fatalf("UI not sent the closed turn: asked %+v", fs.turns)
	}
}

// At start the attributor repairs stuck turns (shown as restored history)
// and restores the subagent owners: a subagent launched before the
// restart keeps its launching turn (D11).
func TestAttributorRestoresSubagentOwners(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	fs.health = model.AgentHealth{}
	fs.stuck = []store.TurnRef{{Provider: "claude", SessionID: "s1", TurnKey: "p0"}}
	fs.sessions = []agent.SessionState{{Provider: agent.Claude, SessionID: "s1", Current: "p2",
		Runs: []agent.AgentRun{{ID: "ag1", TurnKey: "p1"}}}}
	var out sent
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, out.send)
	a.now = func() time.Time { return now }
	ctx := context.Background()
	a.restore(ctx)
	if !reflect.DeepEqual(fs.turns, fs.stuck) || len(out.msgs) != 1 || !out.msgs[0].(model.Event).Restored {
		t.Fatalf("reconciled turns asked %+v, sent %#v", fs.turns, out.msgs)
	}
	r := claudeRecord(agent.KindTool, now, "/work/repo/a.txt")
	r.Event.TurnKey, r.Event.AgentID = "p3", "ag1"
	spool.Append([]agent.Record{r})
	a.drain(ctx, false)
	if len(fs.ingested) != 1 || fs.ingested[0].Event.TurnKey != "p1" {
		t.Fatalf("stored %+v, want the subagent's tool in its launching turn p1", fs.ingested)
	}
}

// Spool lines written before ingest scoped paths (or by hand) can still
// carry paths outside every checkout: the drain drops them too, so they are
// never stored (security review F5, defence in depth).
func TestAttributorDropsPathsOutsideRoots(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	a.now = func() time.Time { return now }
	a.roots = func() (agent.Roots, bool) { return agent.Roots{{Path: "/work/repo"}}, true }
	spool.Append([]agent.Record{agent.NewRecord("claude", agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: "t",
		Kind: agent.KindTool, Cwd: "/work/repo", RecvAt: now, Paths: []agent.PathChange{
			{Path: "/work/repo/a.go", Op: agent.OpUpdate},
			{Path: "/tmp/scratch/e2.py", Op: agent.OpAdd},
			{Path: "/work/repo/b.go", Op: agent.OpRename, From: "/elsewhere/b.go"},
		}})})
	a.drain(context.Background(), true)
	if len(fs.ingested) != 1 {
		t.Fatalf("ingested %d records", len(fs.ingested))
	}
	want := []agent.PathChange{{Path: "/work/repo/a.go", Op: agent.OpUpdate}, {Path: "/work/repo/b.go", Op: agent.OpAdd}}
	if got := fs.ingested[0].Event.Paths; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths %+v, want %+v", got, want)
	}
}

// Without readable roots a drain cannot scope legacy (unscoped) records:
// their batch waits in the spool, nothing is stored unfiltered, and it is
// stored, scoped, once roots are readable again.
func TestAttributorDefersUnscopedWithoutRoots(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	a.now = func() time.Time { return now }
	readable := false
	a.roots = func() (agent.Roots, bool) { return agent.Roots{{Path: "/work/repo"}}, readable }
	spool.Append([]agent.Record{claudeRecord(agent.KindTool, now, "/work/repo/a.go", "/home/u/.ssh/config")})
	a.drain(context.Background(), true)
	if len(fs.ingested) != 0 {
		t.Fatalf("stored %+v without roots", fs.ingested)
	}
	if q, _ := filepath.Glob(filepath.Join(spool.Dir, agent.QuarantineDir, "*")); len(q) != 0 {
		t.Fatalf("deferred batch quarantined: %v", q)
	}
	readable = true
	a.drain(context.Background(), true)
	if len(fs.ingested) != 1 || len(fs.ingested[0].Event.Paths) != 1 || fs.ingested[0].Event.Paths[0].Path != "/work/repo/a.go" {
		t.Fatalf("stored %+v, want the batch scoped once roots are back", fs.ingested)
	}
}

// Records ingest already scoped are stored as written, whatever roots.json
// says at drain time.
func TestAttributorKeepsScopedRecords(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	a.now = func() time.Time { return now }
	a.roots = func() (agent.Roots, bool) { return nil, false }
	r := claudeRecord(agent.KindTool, now, "/work/wt/a.go")
	r.Scoped = true
	spool.Append([]agent.Record{r})
	a.drain(context.Background(), true)
	if len(fs.ingested) != 1 || len(fs.ingested[0].Event.Paths) != 1 {
		t.Fatalf("stored %+v, want the scoped record as written", fs.ingested)
	}
}
