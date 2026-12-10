package scenario

import (
	"reflect"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

var now = time.Date(2026, 12, 10, 14, 20, 0, 0, time.UTC)

func TestJourneyStableProjectOrder(t *testing.T) {
	want := []string{APIMain, APIRateLimit, WebMain, DocsMain, InfraMain}
	for i := 0; i < 3; i++ {
		if got := Journey(now).State.WorktreeIDs(); !reflect.DeepEqual(got, want) {
			t.Fatalf("run %d: worktrees = %v, want %v", i, got, want)
		}
	}
}

func TestJourneyRapidSavesAreOneGroupedChange(t *testing.T) {
	s := Journey(now).State
	var bursts []model.Activity
	for _, a := range s.Timeline(APIRateLimit) {
		if a.Type == model.ActivitySave && len(a.Files) == 1 && a.Files[0] == BucketPath {
			bursts = append(bursts, a)
		}
	}
	if len(bursts) != 1 {
		t.Fatalf("bucket.go save activities = %d, want 1", len(bursts))
	}
	b := bursts[0]
	if len(b.Saves) != 6 || b.End.Sub(b.Start) != 40*time.Second {
		t.Fatalf("burst = %d saves over %s, want 6 over 40s", len(b.Saves), b.End.Sub(b.Start))
	}
}

func TestJourneyFixtureCoverage(t *testing.T) {
	s := Journey(now).State
	infra, _ := s.Worktree(InfraMain)
	if len(infra.UnseenCommits) != 1 || s.UnreadCount(InfraMain) != 0 {
		t.Errorf("infra: unseen=%v unread=%d, want one unseen commit and a clean tree", infra.UnseenCommits, s.UnreadCount(InfraMain))
	}
	web, _ := s.Worktree(WebMain)
	if !reflect.DeepEqual(web.DirtyAtStart, []string{CheckoutFormPath}) {
		t.Errorf("web dirty at start = %v", web.DirtyAtStart)
	}
	if last, _ := s.LastActivity(DocsMain); now.Sub(last.End) < 72*time.Hour {
		t.Errorf("docs last activity %s ago, want idle ≥ 3 days", now.Sub(last.End))
	}
	if _, ok := s.LatestVersion(WebMain, LongPath); !ok {
		t.Error("long path version missing")
	}
	var binary, oversize bool
	for _, v := range s.Versions {
		if v.Diff.Unavailable != "" && v.Diff.Size > 1<<20 {
			oversize = true
		} else if v.Diff.Unavailable != "" {
			binary = true
		}
		if v.Diff.Unavailable == "" && len(v.Diff.Hunks) == 0 {
			t.Errorf("version %s has no hunks", v.ID)
		}
	}
	if !binary || !oversize {
		t.Errorf("binary=%v oversize=%v, want both", binary, oversize)
	}
}

func TestJourneyScript(t *testing.T) {
	sc := Journey(now)
	if len(sc.Script) != 2 {
		t.Fatalf("script events = %d, want 2", len(sc.Script))
	}
	for i := 1; i < len(sc.Script); i++ {
		if sc.Script[i].At <= sc.Script[i-1].At {
			t.Fatalf("script not ascending at %d", i)
		}
	}
	if c := sc.Script[0].Commit; c == nil || c.SHA != CodexCommitSHA || c.Worktree != WebMain {
		t.Errorf("first event = %+v, want codex web commit", sc.Script[0])
	}
	if v := sc.Script[1].Version; v == nil || v.Path != BucketPath || v.Seq != 2 {
		t.Errorf("second event = %+v, want bucket.go v2", sc.Script[1])
	}
	for _, e := range sc.Script {
		if !e.Activity.End.Equal(now.Add(e.At)) {
			t.Errorf("event %s at %s, want now+%s", e.Activity.ID, e.Activity.End, e.At)
		}
	}
}

func TestByName(t *testing.T) {
	if _, err := ByName("journey", now); err != nil {
		t.Fatal(err)
	}
	if _, err := ByName("nope", now); err == nil {
		t.Fatal("ByName(nope) succeeded")
	}
}
