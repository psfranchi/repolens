package gitsrc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// failingEnroll fails Enroll, after resolving the durable ID when id is set.
type failingEnroll struct {
	nopJournal
	id string
}

func (f *failingEnroll) Enroll(context.Context, Repo, model.Worktree) (Resume, error) {
	return Resume{ID: f.id}, errors.New("database is locked")
}

// A failed enrollment gives the unrecorded tracker an ID of its own: its
// v1, v2 ... must not collide with the durable generation's versions,
// whether or not the journal resolved that generation.
func TestEnrollFailureKeepsIDsApart(t *testing.T) {
	w := model.Worktree{ID: "p@/w", Project: "p", Path: "/w"}
	for _, durable := range []string{"", "p@/w", "p@/w\x003"} {
		c := NewWith(nil, time.Second, func(context.Context, any) {}, Options{Journal: &failingEnroll{id: durable}})
		co := c.add(context.Background(), Repo{}, w)
		if id := co.tr.ident.ID; id == w.ID || id == durable || co.record {
			t.Fatalf("durable %q: tracker ID %q record %v", durable, id, co.record)
		}
	}
}

type beatCounter struct {
	nopJournal
	beats int
}

func (b *beatCounter) Enroll(ctx context.Context, r Repo, w model.Worktree) (Resume, error) {
	return b.nopJournal.Enroll(ctx, r, w)
}
func (b *beatCounter) Heartbeat(context.Context, string) error { b.beats++; return nil }

// A heartbeat after a suspend must not extend coverage over the time
// asleep: the loop polls instead (and the poll records the gap).
func TestHeartbeatAfterSuspendPollsInstead(t *testing.T) {
	j := &beatCounter{}
	t0 := time.Date(2026, 12, 10, 14, 0, 0, 0, time.Local)
	c := NewWith(nil, time.Second, func(context.Context, any) {}, Options{Journal: j, Clock: func() time.Time { return t0 }})
	co := c.add(context.Background(), Repo{}, model.Worktree{ID: "p@/w", Project: "p", Path: "/w"})
	co.lastWake, co.lastBeat, co.cadence = t0, t0, time.Second
	if !c.beat(context.Background(), co, t0.Add(time.Hour)) || j.beats != 0 {
		t.Fatalf("beat after an hour asleep: heartbeats %d, want a poll and none", j.beats)
	}
	co.lastWake = t0
	if c.beat(context.Background(), co, t0.Add(heartbeatEvery)) || j.beats != 1 {
		t.Fatalf("regular beat: heartbeats %d, want 1 and no poll", j.beats)
	}
}

// A worktree added while running is checked like the initial ones: one
// that contains the data dir is refused (a notice), never monitored.
func TestNewWorktreeRefusedByAllow(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "one\n"})
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	feat := filepath.Join(filepath.Dir(dir), "feat")
	msgs := make(chan any, 1024)
	c := NewWith(repos, 20*time.Millisecond, func(ctx context.Context, m any) { sendTo(ctx, msgs, m) },
		Options{Allow: func(path string) error {
			if path == feat {
				return errors.New("data dir inside")
			}
			return nil
		}})
	if _, err := c.Initial(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.Start(ctx)
	t.Cleanup(func() { cancel(); c.Close() })
	gitT(t, dir, "worktree", "add", "-q", "-b", "feat", feat)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-msgs:
			switch m := m.(type) {
			case model.Notice:
				if strings.Contains(m.Text, "data dir inside") {
					return
				}
			case model.Update:
				if m.Worktree.Path == feat {
					t.Fatalf("refused worktree monitored: %+v", m.Worktree)
				}
			}
		case <-deadline:
			t.Fatal("no refusal notice")
		}
	}
}

// A parent directory swapped for a symlink after git status listed the
// path must not make RepoLens hash or store a file outside the checkout.
func TestWorkReadStaysInsideCheckout(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x"), []byte("outside secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	id := workIDOf(root, "sub/x")
	if strings.HasPrefix(id, "sha256:") {
		t.Fatalf("hashed a file through a symlinked parent: %s", id)
	}
	if data, _, ok := readWork(root, "sub/x", id, 1<<20); ok && data != nil {
		t.Fatalf("read %q through a symlinked parent", data)
	}
}

// A worktree added while running is new (its first content is a baseline,
// not dirty at start); the initial checkouts are not.
func TestWorktreeAddedWhileRunningIsNew(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "one\n"})
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	feat := filepath.Join(filepath.Dir(dir), "feat")
	msgs := make(chan any, 1024)
	c := NewWith(repos, 20*time.Millisecond, func(ctx context.Context, m any) { sendTo(ctx, msgs, m) }, Options{})
	ups, err := c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ups) != 1 || ups[0].Worktree.New {
		t.Fatalf("initial: %+v", ups)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.Start(ctx)
	t.Cleanup(func() { cancel(); c.Close() })
	gitT(t, dir, "worktree", "add", "-q", "-b", "feat", feat)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-msgs:
			u, ok := m.(model.Update)
			if !ok {
				continue
			}
			if u.Worktree.Path == feat {
				if !u.Worktree.New {
					t.Fatalf("worktree added while running: %+v", u.Worktree)
				}
				return
			}
			if u.Worktree.New {
				t.Fatalf("initial checkout marked new: %+v", u.Worktree)
			}
		case <-deadline:
			t.Fatal("no update for the added worktree")
		}
	}
}
