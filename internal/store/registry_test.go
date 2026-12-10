package store

import (
	"context"
	"strings"
	"testing"
)

func TestRepoRegistry(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, err := s.UpsertRepo(ctx, "/r/a/.git", "a", "/r/a", true)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.UpsertRepo(ctx, "/r/b/.git", "b", "/r/b", false)
	if again, _ := s.UpsertRepo(ctx, "/r/a/.git", "a2", "/r/a", false); again != a {
		t.Errorf("re-upsert id = %d, want %d", again, a)
	}
	rs, err := s.Repos(ctx)
	if err != nil || len(rs) != 2 {
		t.Fatalf("Repos = %v, %v", rs, err)
	}
	if rs[0].ID != a || !rs[0].Registered || rs[0].Name != "a2" {
		t.Errorf("a = %+v; watching must not unregister, name updates", rs[0])
	}
	if rs[1].ID != b || rs[1].Registered {
		t.Errorf("b = %+v, want unregistered", rs[1])
	}
	if err := s.Unregister(ctx, a); err != nil {
		t.Fatal(err)
	}
	rs, _ = s.Repos(ctx)
	if rs[0].Registered {
		t.Error("still registered after Unregister")
	}
	if err := s.Unregister(ctx, 999); err == nil {
		t.Error("Unregister of unknown repo succeeded")
	}
}

func TestEnrollWorktreeGenerations(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	repo, _ := s.UpsertRepo(ctx, "/r/a/.git", "a", "/r/a", true)
	e1, err := s.EnrollWorktree(ctx, repo, "/r/a-wt", "a@/r/a-wt")
	if err != nil {
		t.Fatal(err)
	}
	if e1.Gen != 1 || !e1.First || e1.Key != "a@/r/a-wt" {
		t.Errorf("first enroll = %+v", e1)
	}
	again, _ := s.EnrollWorktree(ctx, repo, "/r/a-wt", "a@/r/a-wt")
	if again.ID != e1.ID || again.Gen != 1 || again.First || again.Key != e1.Key {
		t.Errorf("restart enroll = %+v, want same generation, not first", again)
	}
	if err := s.RetireWorktree(ctx, e1.ID); err != nil {
		t.Fatal(err)
	}
	e2, _ := s.EnrollWorktree(ctx, repo, "/r/a-wt", "a@/r/a-wt")
	if e2.Gen != 2 || !e2.First || e2.ID == e1.ID || e2.Key != "a@/r/a-wt\x002" {
		t.Errorf("re-added enroll = %+v", e2)
	}
	rs, _ := s.Repos(ctx)
	if rs[0].Worktrees != 1 || !rs[0].LastSeen.Equal(t0) {
		t.Errorf("repo summary = %+v, want 1 worktree last seen %v", rs[0], t0)
	}
}

func TestAgentRoots(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a, _ := s.UpsertRepo(ctx, "/r/a/.git", "a", "/r/a", true)
	b, _ := s.UpsertRepo(ctx, "/r/b/.git", "b", "/r/b", false) // watched only
	s.EnrollWorktree(ctx, a, "/r/a", "a:main")
	wt, _ := s.EnrollWorktree(ctx, a, "/r/a-feat", "a:feat")
	gone, _ := s.EnrollWorktree(ctx, a, "/r/a-old", "a:old")
	s.RetireWorktree(ctx, gone.ID)
	s.EnrollWorktree(ctx, b, "/r/b", "b:main")
	roots, err := s.AgentRoots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range roots {
		paths = append(paths, r.Path)
	}
	if want := "/r/a /r/a-feat"; strings.Join(paths, " ") != want {
		t.Errorf("roots %v, want %s (registered, live worktrees)", paths, want)
	}
	s.RetireWorktree(ctx, wt.ID)
	s.Unregister(ctx, a)
	if roots, _ := s.AgentRoots(ctx); len(roots) != 0 {
		t.Errorf("roots after unregister: %v", roots)
	}
}
