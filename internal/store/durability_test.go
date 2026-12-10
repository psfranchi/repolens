package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/psfranchi/repolens/internal/gitsrc"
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
