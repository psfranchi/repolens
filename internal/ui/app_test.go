package ui

import (
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// openBucketV1 navigates from the start screen to the diff of the grouped
// bucket.go saves (version 1).
func openBucketV1(t *testing.T, m *Model) {
	t.Helper()
	press(m, "j", "enter", "j", "enter")
	top := m.stack[len(m.stack)-1]
	if top.kind != screenDiff || top.files[top.idx] != scenario.VersionID(scenario.APIRateLimit, scenario.BucketPath, 1) {
		t.Fatalf("expected bucket.go v1 diff, got %+v", top)
	}
}

// body drops the header (clock) and the two status lines, and trailing
// padding.
func body(m *Model) string {
	lines := strings.Split(screenText(m), "\n")
	lines = lines[1 : len(lines)-2]
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// Esc from a detail screen restores the list as it was.
func TestEscRestoresSelectionAndScroll(t *testing.T) {
	m := newJourney(t, 80, 9) // timeline shows 4 of 5 entries: it must scroll
	press(m, "j", "enter", "j", "j", "j", "j")
	p := *m.pos(scenario.APIRateLimit)
	if p.top == m.st.Timeline(scenario.APIRateLimit)[0].ID {
		t.Fatal("setup: timeline did not scroll")
	}
	for _, step := range [][]string{{}, {"k"}} { // a commit, then a diff
		press(m, step...)
		before, pos := screenText(m), *m.pos(scenario.APIRateLimit)
		press(m, "enter")
		if len(m.stack) != 1 {
			t.Fatalf("enter did not open a detail screen")
		}
		press(m, "j", "esc")
		if got := screenText(m); got != before {
			t.Errorf("after esc screen differs:\n--- before\n%s\n--- after\n%s", before, got)
		}
		if *m.pos(scenario.APIRateLimit) != pos {
			t.Errorf("position %+v, want %+v", *m.pos(scenario.APIRateLimit), pos)
		}
	}
}

func TestEventWhileReadingDiffKeepsDiffAndCursor(t *testing.T) {
	m := newJourney(t, 80, 24)
	openBucketV1(t, m)
	press(m, "j") // scroll a little
	before, top, cursor := body(m), m.stack[0], *m.pos(scenario.APIRateLimit)

	press(m, ".")
	if len(m.unacked) != 1 || !strings.Contains(screenText(m), "1 new") {
		t.Fatalf("counter after one event: unacked=%d\n%s", len(m.unacked), screenText(m))
	}
	press(m, ".")
	if got := stripNewer(body(m)); got != before {
		t.Errorf("diff moved (only a [newer v2 unread] label may appear):\n--- before\n%s\n--- after\n%s", before, got)
	}
	if !strings.Contains(screenText(m), "2 new") {
		t.Errorf("status lacks 2 new:\n%s", screenText(m))
	}
	if m.stack[0].scroll != top.scroll || m.stack[0].idx != top.idx {
		t.Errorf("diff screen state changed: %+v → %+v", top, m.stack[0])
	}
	if *m.pos(scenario.APIRateLimit) != cursor {
		t.Errorf("timeline cursor moved: %+v → %+v", cursor, *m.pos(scenario.APIRateLimit))
	}
}

func stripNewer(s string) string { return strings.Replace(s, " [newer v2 unread]", "", 1) }

func TestReviewedV1LeavesV2Unread(t *testing.T) {
	m := newJourney(t, 80, 24)
	openBucketV1(t, m)
	press(m, "r")
	mustContain(t, m, "[reviewed]", "marked internal/ratelimit/bucket.go v1 reviewed")
	if n := m.st.UnreadCount(scenario.APIRateLimit); n != 2 {
		t.Fatalf("unread after reviewing v1 = %d, want 2", n)
	}
	press(m, ".", ".")
	mustContain(t, m, "[newer v2 unread]")
	v2, _ := m.st.LatestVersion(scenario.APIRateLimit, scenario.BucketPath)
	if v2.Seq != 2 || m.st.IsReviewed(v2) {
		t.Fatalf("latest = %s reviewed=%v, want v2 unread", v2.Label(), m.st.IsReviewed(v2))
	}
	press(m, "esc", "esc")
	mustContain(t, m, "feat/rate-limit  3 to review")
}

func TestOpenWebCommitShowsPatchAndTReturnsToTimeline(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, ".", ".", "j", "j")
	mustContain(t, m, "[unseen commit]")
	press(m, "enter", "enter")
	mustContain(t, m, "COMMIT a1b2c3d · web / main", "fix: validate postcode before submit",
		"+ export function isValidPostcode(value: string): boolean {", "src/lib/postcode.test.ts")
	press(m, "n")
	mustContain(t, m, `+     expect(isValidPostcode("SW1A 1AA")).toBe(true);`)

	press(m, "t")
	if len(m.stack) != 0 || m.focus != paneTimeline || m.overview != scenario.WebMain {
		t.Fatalf("after t: stack=%d focus=%d overview=%s", len(m.stack), m.focus, m.overview)
	}
	if a, _ := m.st.Activity(m.pos(scenario.WebMain).cursor); a.CommitSHA != scenario.CodexCommitSHA {
		t.Fatalf("cursor on %q, want the codex commit", a.ID)
	}
	mustContain(t, m, "● TIMELINE web / main")
	w, _ := m.st.Worktree(scenario.WebMain)
	if len(w.UnseenCommits) != 0 {
		t.Errorf("commit still unseen after opening it")
	}
}

func TestMergeCommitLabelsParentComparison(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, "enter", "enter")
	mustContain(t, m, "COMMIT 4e5f6a7", "[merge: compared with first parent 2d3e4f5]")
}

func TestOlderRowEventsBumpCounterThenCatchUp(t *testing.T) {
	m := newJourney(t, 140, 40)
	press(m, "j", "enter", "j")
	cursor := m.pos(scenario.APIRateLimit).cursor
	press(m, ".", ".")
	if m.pos(scenario.APIRateLimit).cursor != cursor {
		t.Fatal("older row: cursor moved")
	}
	// The new entry sits above, out of view; the web commit is elsewhere.
	mustContain(t, m, "↑ 1 new · g newest", "↑ 1 new · 1 new elsewhere", "[1 new]", "↑1 more")
	press(m, "f")
	if len(m.unacked) != 1 || m.pos(scenario.APIRateLimit).cursor != "rl-bucket-v2" {
		t.Fatalf("catch up: unacked=%d cursor=%s", len(m.unacked), m.pos(scenario.APIRateLimit).cursor)
	}
	mustContain(t, m, "● LIVE", "LIVE · 1 new elsewhere")
}

func TestFollowingMovesCursorOnSelectedWorktree(t *testing.T) {
	m := newJourney(t, 140, 40)
	press(m, "j", "enter", ".")
	if len(m.unacked) != 1 {
		t.Fatalf("event in another worktree: unacked=%d, want 1", len(m.unacked))
	}
	press(m, ".")
	if m.pos(scenario.APIRateLimit).cursor != "rl-bucket-v2" || len(m.unacked) != 1 {
		t.Fatalf("follow: cursor=%s unacked=%d", m.pos(scenario.APIRateLimit).cursor, len(m.unacked))
	}
}

func TestFiltersAndExpand(t *testing.T) {
	m := newJourney(t, 140, 40)
	press(m, "j", "enter", "3")
	for _, a := range m.visible() {
		if a.Type != model.ActivityCommit {
			t.Fatalf("commits filter shows %s", a.Type)
		}
	}
	press(m, "4")
	mustContain(t, m, "Edit bucket_test.go", "filter: agent")
	press(m, "1", "j", "space")
	mustContain(t, m, "└── saves    14:08:10 14:08:18 14:08:26 14:08:34 14:08:42 14:08:50")
	press(m, "2", "2")
	if m.filter != filterAll {
		t.Errorf("pressing a filter twice = %s, want all", m.filter)
	}
}

func TestContextExpansion(t *testing.T) {
	m := newJourney(t, 80, 40)
	openBucketV1(t, m)
	mustContain(t, m, "context 3", "// Bucket is a token bucket")
	press(m, "-", "-")
	mustContain(t, m, "context 0")
	if strings.Contains(screenText(m), "// Bucket is a token bucket") {
		t.Error("context 0 still shows unchanged lines")
	}
	press(m, "+", "+", "+")
	mustContain(t, m, "context 9", `"sync"`)
}

func TestBinaryAndOversizePlaceholders(t *testing.T) {
	m := newJourney(t, 80, 24)
	press(m, "j", "j", "enter", "enter") // web: newest save is the generated file
	mustContain(t, m, "Preview unavailable", "path:   src/generated/api-client.ts",
		"size:   2.3 MB (2457600 bytes)", "reason: generated file over the 1 MB preview limit")
	press(m, "p")
	mustContain(t, m, "SubscriptionRenewalBanner.test.tsx")
	press(m, "p")
	mustContain(t, m, "At startup (dirty) → observed 13:55:00", "[dirty at start]")
	press(m, "p")
	mustContain(t, m, "public/logo.png", "reason: binary file (PNG image)", "47.1 KB (48213 bytes)")
}

// TestJourneyWalk follows the plan's example user journey end to end.
func TestJourneyWalk(t *testing.T) {
	m := newJourney(t, 100, 30)
	// Overview: the active project and the dirty web file.
	mustContain(t, m, "feat/rate-limit  3 to review", "[active]", "[dirty at start]", "[idle]", "[unseen commit]")

	// Inspect an API diff while an agent commits to web and edits bucket.go.
	press(m, "j", "enter", "j", "enter")
	if top := m.stack[len(m.stack)-1]; top.kind != screenDiff || top.files[top.idx] != scenario.VersionID(scenario.APIRateLimit, scenario.BucketPath, 1) {
		t.Fatalf("expected bucket.go v1 diff, got %+v", top)
	}
	diffBefore := body(m)
	press(m, ".", ".")
	if got := stripNewer(body(m)); got != diffBefore {
		t.Fatalf("current diff changed while reading:\n%s", got)
	}

	// On return the overview shows the new web commit and newer API version.
	press(m, "esc", "esc")
	mustContain(t, m, "[1 new] [unseen commit]", "[dirty at start]", "↑ 1 new · 1 new elsewhere")
	press(m, "j")
	mustContain(t, m, "NEW ", "a1b2c3d fix: validate")

	// Opening the commit reveals its actual patch.
	press(m, "enter", "enter")
	mustContain(t, m, "+ const UK_POSTCODE")

	// Marking the first API version reviewed leaves the newer one unread.
	press(m, "esc", "esc", "k", "enter", "enter")
	mustContain(t, m, "HEAD 9f8e7d6 → observed 14:08:50", "[newer v2 unread]")
	press(m, "r")
	press(m, "esc", "k", "k", "enter")
	mustContain(t, m, "Reviewed v1 → observed 14:20:45", "[v2] [unread]")
	if m.st.UnreadCount(scenario.APIRateLimit) != 3 {
		t.Errorf("unread = %d, want 3 (bucket.go v2 still unread)", m.st.UnreadCount(scenario.APIRateLimit))
	}
}

func TestWrapPathBreaksAtSlashes(t *testing.T) {
	got := wrapPath(scenario.LongPath, 40)
	for _, l := range got {
		if len([]rune(l)) > 40 {
			t.Errorf("line %q wider than 40", l)
		}
	}
	if strings.Join(got, "") != scenario.LongPath || got[len(got)-1] != "SubscriptionRenewalBanner.test.tsx" {
		t.Errorf("wrapPath = %q", got)
	}
}

// A checkout first seen while its repository was monitored (a new
// worktree) labels its baseline [new worktree], in the overview and the diff;
// [dirty at start] stays for checkouts dirty when monitoring started.
func TestNewCheckoutLabel(t *testing.T) {
	m := newJourney(t, 80, 24)
	w, _ := m.st.Worktree(scenario.WebMain)
	w.New = true
	if got := screenText(m); strings.Contains(got, "[dirty at start]") || !strings.Contains(got, "[new worktree]") {
		t.Fatalf("overview:\n%s", got)
	}
	press(m, "j", "j", "enter", "enter", "p", "p")
	mustContain(t, m, "At startup (dirty) → observed 13:55:00", "[new worktree]")
	if strings.Contains(screenText(m), "[dirty at start]") {
		t.Errorf("diff still says dirty at start:\n%s", screenText(m))
	}
}
