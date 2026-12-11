package ui

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
)

// withLongSaves adds saves whose file lists overflow any row: one observed,
// one during two sessions' turns.
func withLongSaves(m *Model) {
	var files []string
	for i := 0; i < 14; i++ {
		files = append(files, fmt.Sprintf(".cursor/agents/role-with-a-long-name-%02d.md", i))
	}
	m.st.Activities = append(m.st.Activities,
		model.Activity{ID: "long-observed", Worktree: scenario.ShopCart, Type: model.ActivitySave,
			Start: fixedNow, End: fixedNow, Files: files, Attribution: model.AttributionObserved},
		model.Activity{ID: "long-during", Worktree: scenario.ShopCart, Type: model.ActivitySave, Source: model.SourceClaude,
			Start: fixedNow, End: fixedNow, Files: files, Attribution: model.AttributionDuringTurn,
			Turns: []string{scenario.ClaudeTurn, scenario.CodexTurn}})
}

// No rendered line is wider than the terminal, and every timeline row's
// source tag is shown whole however long its summary (only a pane too
// narrow for the head, one summary cell and the tag cuts it).
func TestLinesFitAndTagsIntact(t *testing.T) {
	screens := []struct {
		name string
		keys []string
	}{
		{"overview", nil},
		{"timeline", []string{"j", "enter"}},
		{"expanded", []string{"j", "enter", "j", "space"}},
		{"interaction", []string{"j", "enter", "j", "enter"}},
	}
	for w := 40; w <= 260; w++ {
		for _, sc := range screens {
			m := newAgents(t, w, 30)
			withLongSaves(m)
			press(m, sc.keys...)
			for n, l := range screenLines(m) {
				if got := ansi.StringWidth(l); got > w {
					t.Errorf("%s w=%d: line %d is %d cells: %q", sc.name, w, n, got, l)
				}
			}
			if sc.name != "timeline" {
				continue
			}
			_, right := m.paneWidths()
			for _, a := range m.visible() {
				tag, _ := m.sourceTag(a)
				// The row keeps its 24-cell head and one cell of summary;
				// a pane narrower than that and the tag cuts the tag.
				if tag == "" || 24+2+ansi.StringWidth("("+tag+")") > right {
					continue
				}
				for _, it := range m.timelineItems(right) {
					if it.id == a.ID && !strings.HasSuffix(strings.TrimRight(ansi.Strip(it.lines[0]), " "), "("+tag+")") {
						t.Errorf("w=%d: row %s cuts its tag (%s): %q", w, a.ID, tag, ansi.Strip(it.lines[0]))
					}
				}
			}
		}
	}
}

// A save of several files counts them and pairs each with its version;
// expanded, each file line carries its version.
func TestMultiFileSaveRow(t *testing.T) {
	m := newAgents(t, 230, 30)
	var vids []string
	for i, p := range []string{"docs/chat-handoff.md", "docs/workflow.md"} {
		v := model.FileVersion{ID: fmt.Sprintf("mf-%d", i), Worktree: scenario.ShopCart, Path: p, Seq: 1 + i, ObservedAt: fixedNow}
		m.st.Versions[v.ID] = v
		vids = append(vids, v.ID)
	}
	m.st.Activities = append(m.st.Activities, model.Activity{ID: "multi", Worktree: scenario.ShopCart, Type: model.ActivitySave,
		Start: fixedNow, End: fixedNow, Saves: []time.Time{fixedNow}, Files: []string{"docs/chat-handoff.md", "docs/workflow.md"},
		VersionIDs: vids, Attribution: model.AttributionObserved})
	press(m, "j", "enter")
	if r := row(t, m, "multi"); !strings.Contains(r, "save    2 files: docs/chat-handoff.md v1, docs/workflow.md v2 ") {
		t.Errorf("row: %q", r)
	}
	// Narrower: base names, then cut at the end; the count stays.
	for room, want := range map[int]string{45: "2 files: chat-handoff.md v1, workflow.md v2", 30: "2 files: chat-handoff.md v1, …"} {
		if got := ansi.Strip(ansi.Truncate(m.activityWhat(m.visible()[0], room), room, "…")); got != want {
			t.Errorf("room %d: %q, want %q", room, got, want)
		}
	}
	press(m, "space")
	mustContain(t, m, "├── file     docs/chat-handoff.md v1", "└── file     docs/workflow.md v2")
	if strings.Contains(screenText(m), "version  v1 of") {
		t.Errorf("version children repeat the files:\n%s", screenText(m))
	}
}

// Base names that two files share keep the directories that tell them apart.
func TestUniqueTails(t *testing.T) {
	got := uniqueTails([]string{".agents/skills/qd/SKILL.md", ".claude/skills/qd/SKILL.md", ".cursor/skills/x/SKILL.md", "AGENTS.md", "docs/AGENTS.md"})
	want := map[string]string{".agents/skills/qd/SKILL.md": ".agents/skills/qd/SKILL.md", ".claude/skills/qd/SKILL.md": ".claude/skills/qd/SKILL.md",
		".cursor/skills/x/SKILL.md": "x/SKILL.md", "AGENTS.md": "AGENTS.md", "docs/AGENTS.md": "docs/AGENTS.md"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}
