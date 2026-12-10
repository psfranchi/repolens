package scenario

import (
	"testing"

	"github.com/psfranchi/repolens/internal/model"
)

// Every link in the agents scenario resolves: turns, versions, commits.
func TestAgentsScenarioIsConsistent(t *testing.T) {
	sc, err := ByName("agents", now)
	if err != nil {
		t.Fatal(err)
	}
	s := sc.State
	for _, a := range s.Activities {
		if _, ok := s.Worktree(a.Worktree); !ok {
			t.Errorf("%s: unknown worktree %s", a.ID, a.Worktree)
		}
		for _, id := range a.Turns {
			if _, ok := s.Interaction(id); !ok {
				t.Errorf("%s: unknown turn %s", a.ID, id)
			}
		}
		for _, v := range a.VersionIDs {
			if _, ok := s.Versions[v]; !ok {
				t.Errorf("%s: unknown version %s", a.ID, v)
			}
		}
		if a.CommitSHA != "" {
			if _, ok := s.Commits[a.CommitSHA]; !ok {
				t.Errorf("%s: unknown commit %s", a.ID, a.CommitSHA)
			}
		}
	}
	for _, it := range s.Interactions {
		for _, f := range it.Reported {
			if _, ok := s.LatestVersion(f.Worktree, f.Path); !ok {
				t.Errorf("%s: reported %s has no version", it.ID, f.Path)
			}
		}
	}
	if s.Sessions(mustActivity(t, sc, "cart-gosum")) != 2 {
		t.Error("go.sum change should overlap two sessions")
	}
}

func mustActivity(t *testing.T, sc Scenario, id string) model.Activity {
	t.Helper()
	a, ok := sc.State.Activity(id)
	if !ok {
		t.Fatalf("no activity %s", id)
	}
	return a
}
