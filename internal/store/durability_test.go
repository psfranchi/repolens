package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
)

// flakyJournal fails the next fail Record calls (rolled back, nothing
// written) and, with afterCommit, reports an error after a committed write.
type flakyJournal struct {
	gitsrc.Journal
	mu          sync.Mutex
	fail        int
	afterCommit bool
	records     int
}

func (f *flakyJournal) Record(ctx context.Context, b gitsrc.Batch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records++
	if f.fail > 0 {
		f.fail--
		return errors.New("disk I/O error")
	}
	if err := f.Journal.Record(ctx, b); err != nil {
		return err
	}
	if f.afterCommit {
		return fmt.Errorf("%w: snapshot budget: boom", gitsrc.ErrRecorded)
	}
	return nil
}

// A failed write keeps the poll's batch and retries it, in order, before
// later ones: history is not lost and a restart is not a first enrollment.
func TestGateFailedWriteIsRetried(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	writeFile(t, dir, "a.txt", "two\n")
	g := newGate(t, dir)
	fj := &flakyJournal{fail: 1}
	g.wrap = func(j gitsrc.Journal) gitsrc.Journal { fj.Journal = j; return fj }
	g.start()
	if n := g.count(`SELECT count(*) FROM file_versions`); n != 0 {
		t.Fatalf("%d versions after a failed write", n)
	}
	writeFile(t, dir, "a.txt", "three\n")
	g.poll()
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = 'a.txt'`); n != 2 {
		t.Fatalf("%d versions of a.txt, want v1 (retried) and v2", n)
	}
	if n := g.count(`SELECT count(*) FROM tracker_state`); n != 1 {
		t.Fatalf("tracker_state rows = %d", n)
	}
	g.stop()
	g.wrap = nil
	g.start()
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = 'a.txt'`); n != 2 {
		t.Fatalf("%d versions of a.txt after restart", n)
	}
	if v := g.latest("a.txt"); v.Seq != 2 {
		t.Fatalf("latest after restart = v%d, want v2", v.Seq)
	}
}

// An error after the write committed (snapshot budget) is reported but the
// batch is not written again.
func TestGatePostCommitErrorNotRetried(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	writeFile(t, dir, "a.txt", "two\n")
	g := newGate(t, dir)
	fj := &flakyJournal{afterCommit: true}
	g.wrap = func(j gitsrc.Journal) gitsrc.Journal { fj.Journal = j; return fj }
	g.start()
	calls := fj.records
	g.poll() // idle
	if fj.records != calls {
		t.Fatalf("idle poll after a committed write called Record %d more times", fj.records-calls)
	}
}

// A restored path shows its real latest version: a resolved v2 outside the
// window must not leave the reviewed v1 (loaded through its pointer) as
// the latest, pending again.
func TestGateRestoreLoadsLatestVersionOfPath(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	g := newGate(t, dir)
	g.cfg.BackfillCommits = 0
	g.start()
	writeFile(t, dir, "a.txt", "two\n")
	g.poll()
	v1 := g.latest("a.txt")
	if err := g.s.SetReviewed(context.Background(), v1.ID); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "a.txt", "three\n")
	g.poll()
	gitIn(t, dir, "checkout", "--", "a.txt")
	g.poll()
	g.stop()
	g.clk.advance(15 * 24 * time.Hour)
	g.start()
	v, ok := g.st.LatestVersion(g.id, "a.txt")
	if ok && (v.Seq != 2 || v.State != model.Resolved) {
		t.Fatalf("latest a.txt after restart = v%d %v, want v2 resolved", v.Seq, v.State)
	}
	if r := g.st.ToReview(g.id); len(r) != 0 {
		t.Fatalf("to review = %+v", r)
	}
}

// The offline gap starts where the most recent run ended, not at the
// latest last_seen ever written: a run under a clock that was ahead must
// not hide the next offline stretch after the clock is set back.
func TestGateGapAfterBackwardClockStep(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	g := newGate(t, dir)
	g.clk.advance(time.Hour) // clock an hour ahead: 15:00
	g.start()
	g.stop()
	g.clk.advance(-time.Hour) // corrected: 14:00
	g.start()
	g.clk.advance(5 * time.Minute)
	g.poll()
	g.stop()
	g.clk.advance(3 * time.Hour) // 17:05
	ups := g.start()
	var gaps []string
	for _, e := range ups[0].Events {
		if e.Activity.Type == model.ActivityGap {
			gaps = append(gaps, e.Activity.Summary)
		}
	}
	if len(gaps) != 1 || gaps[0] != "RepoLens was not running 14:05–17:05" {
		t.Fatalf("gaps = %q", gaps)
	}
}
