package gitsrc

import (
	"context"
	"errors"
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
