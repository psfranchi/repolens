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
