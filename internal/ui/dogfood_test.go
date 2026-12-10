package ui

import (
	"strings"
	"testing"
)

// Dogfood pass 1 regressions (D1–D10): live UI findings on a real repo.

// D2: backfilled commit rows recorded by older versions carry a "before
// monitoring: " summary prefix; the row shows the subject and [pre] only.
func TestBackfilledRowDropsLegacyPrefix(t *testing.T) {
	m := newAgents(t, 160, 24)
	for i, a := range m.st.Activities {
		if a.ID == "main-pre" {
			m.st.Activities[i].Summary = "before monitoring: " + a.Summary
		}
	}
	press(m, "enter")
	got := screenText(m)
	if strings.Contains(got, "before monitoring") || !strings.Contains(got, "7a8b9c0 chore: initial layout [pre]") {
		t.Fatalf("backfilled row:\n%s", got)
	}
}
