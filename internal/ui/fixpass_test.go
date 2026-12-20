package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

func TestFollowingFilteredOutEventKeepsCursorAndCounts(t *testing.T) {
	m := newJourney(t, 140, 40)
	press(m, "j", "enter", "3") // API rate-limit, commits filter
	cursor := m.pos(scenario.APIRateLimit).cursor
	press(m, ".", ".") // web commit, then the API save (hidden by the filter)
	if got := m.pos(scenario.APIRateLimit).cursor; got != cursor {
		t.Errorf("cursor moved to %q, want %q", got, cursor)
	}
	if m.unacked["rl-bucket-v2"] == "" {
		t.Errorf("filtered-out save not counted as new: %v", m.unacked)
	}
}

func TestExpandedActivityRendersPartiallyInShortTimeline(t *testing.T) {
	m := newJourney(t, 80, 9) // four timeline body rows
	press(m, "j", "enter", "j", "space", "k")
	mustContain(t, m, "»     14:10:20  agent", "14:08:50  save×6", "├── file     internal/ratelimit/bucket.go")
	press(m, "j")
	mustContain(t, m, "»     14:08:50  save×6")
}

// pushManyFileCommit adds a 12-file commit to the API main worktree and opens
// it. The fixture lives only in this test, not in the journey scenario.
func pushManyFileCommit(m *Model) []string {
	c := model.Commit{SHA: "c0ffee1", Worktree: scenario.APIMain, Subject: "chore: touch many files",
		Author: "Dana Ruiz", Time: fixedNow, Parents: []string{"4e5f6a7"}}
	var paths []string
	for i := 1; i <= 12; i++ {
		p := fmt.Sprintf("internal/pkg%02d/file%02d.go", i, i)
		paths = append(paths, p)
		c.Files = append(c.Files, model.FilePatch{Path: p, Diff: model.Diff{Hunks: []model.Hunk{{
			Header: fmt.Sprintf("@@ -1 +1 @@ hunk-%02d", i),
			Lines:  []model.DiffLine{{Kind: '-', Text: "old"}, {Kind: '+', Text: "new"}},
		}}}})
	}
	m.st.Commits[c.SHA] = c
	m.stack = append(m.stack, screen{kind: screenCommit, worktree: c.Worktree, sha: c.SHA, context: defaultContext})
	m.sync()
	return paths
}

func TestManyFileCommitKeepsPatchReachable(t *testing.T) {
	m := newJourney(t, 60, 20)
	paths := pushManyFileCommit(m)
	seen := map[string]bool{}
	for i := range paths {
		if i > 0 {
			press(m, "n")
		}
		got := screenText(m)
		if hunk := fmt.Sprintf("hunk-%02d", i+1); !strings.Contains(got, hunk) {
			t.Fatalf("file %d: patch %s not visible:\n%s", i+1, hunk, got)
		}
		for _, q := range paths {
			if strings.Contains(got, q) {
				seen[q] = true
			}
		}
	}
	if len(seen) != len(paths) {
		t.Errorf("only %d of %d paths ever shown", len(seen), len(paths))
	}
	press(m, "p", "p", "p", "p", "p", "p", "p", "p", "p", "p", "p")
	mustContain(t, m, "▸ internal/pkg01/file01.go", "more")
}

func TestHiddenSelectionDoesNotSelectIncomingMatch(t *testing.T) {
	m := newJourney(t, 140, 40)
	press(m, "j", "j", "enter", "j", "4") // web, an older row, agent filter (empty)
	selected := m.pos(scenario.WebMain).cursor
	if len(m.visible()) != 0 {
		t.Fatalf("setup: web agent timeline not empty: %d", len(m.visible()))
	}
	press(m, ".") // the codex commit arrives in web
	if len(m.visible()) != 1 {
		t.Fatalf("setup: codex commit not visible under agent filter")
	}
	if i := activityIndex(m.visible(), m.pos(scenario.WebMain).cursor); i >= 0 {
		t.Errorf("hidden selection: incoming activity got selected")
	}
	if strings.Contains(screenText(m), "▸ NEW") || strings.Contains(screenText(m), "» NEW") {
		t.Errorf("hidden selection: incoming activity rendered selected:\n%s", screenText(m))
	}
	press(m, "1") // the hidden row comes back selected
	if m.pos(scenario.WebMain).cursor != selected {
		t.Errorf("filter all: cursor = %q, want %q", m.pos(scenario.WebMain).cursor, selected)
	}
	press(m, "4", "j") // navigation initializes the cursor
	if m.pos(scenario.WebMain).cursor != "web-codex-commit" {
		t.Errorf("j: cursor = %q, want web-codex-commit", m.pos(scenario.WebMain).cursor)
	}
}

func TestResizeUnderDetailKeepsReturnScroll(t *testing.T) {
	m := newJourney(t, 80, 9)
	press(m, "j", "enter", "j", "j", "j", "j") // an older row: esc restores
	before, pos := screenText(m), *m.pos(scenario.APIRateLimit)
	press(m, "enter")
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 6}) // shrink while reading
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 9}) // restore
	press(m, "esc")
	if got := *m.pos(scenario.APIRateLimit); got != pos {
		t.Errorf("position %+v, want %+v", got, pos)
	}
	if got := screenText(m); got != before {
		t.Errorf("after esc screen differs:\n--- before\n%s\n--- after\n%s", before, got)
	}
}

func TestWideBranchNameKeepsReviewCountAndElapsed(t *testing.T) {
	for _, w := range []int{60, 80} {
		m := newJourney(t, w, 24)
		wt, _ := m.st.Worktree(scenario.APIRateLimit)
		wt.Branch = "feat/" + strings.Repeat("速率限制功能", 8)
		m.sync()
		var line string
		for _, l := range strings.Split(screenText(m), "\n") {
			if strings.Contains(l, "feat/速率") {
				line = l
			}
		}
		if !strings.Contains(line, "3 to review") || !strings.Contains(line, "m ago") {
			t.Errorf("width %d: branch line hides review count or elapsed: %q", w, line)
		}
		if lw := ansi.StringWidth(line); lw != w {
			t.Errorf("width %d: line is %d cells", w, lw)
		}
	}
}

func TestHintBarDropsHintsInsteadOfCutting(t *testing.T) {
	screens := map[string][]string{
		"overview": nil,
		"timeline": {"j", "enter"},
		"diff":     {"j", "enter", "j", "enter"},
		"commit":   {"enter", "enter"},
	}
	for name, keys := range screens {
		for _, w := range []int{40, 60, 80} {
			m := newJourney(t, w, 24)
			press(m, keys...)
			lines := strings.Split(screenText(m), "\n")
			bar := strings.TrimRight(lines[len(lines)-1], " ")
			if strings.Contains(bar, "…") || !strings.HasSuffix(bar, "? help") && !strings.Contains(bar, "? help  ") {
				t.Errorf("%s at %d: hint bar %q cut or lacks \"? help\"", name, w, bar)
			}
		}
	}
}

func TestShortenPathKeepsBaseNameStart(t *testing.T) {
	for _, tc := range []struct {
		w    int
		want string
	}{
		{200, scenario.LongPath},
		{50, "src/…/__tests__/SubscriptionRenewalBanner.test.tsx"},
		{40, "src/…/SubscriptionRenewalBanner.test.tsx"},
		{36, "…/SubscriptionRenewalBanner.test.tsx"},
		{34, "SubscriptionRenewalBanner.test.tsx"},
		{20, "SubscriptionRenewal…"},
	} {
		if got := shortenPath(scenario.LongPath, tc.w); got != tc.want {
			t.Errorf("shortenPath(%d) = %q, want %q", tc.w, got, tc.want)
		}
	}
	m := newJourney(t, 60, 20)
	press(m, "j", "j", "enter")
	mustContain(t, m, "save    SubscriptionRenewal") // base name start kept
}
