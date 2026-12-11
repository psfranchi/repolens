package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// TestMeasureDrainDelay measures how long an agent event takes from
// ingest receiving it to the model event the UI gets: spool append,
// fsnotify wakeup, debounce, drain, store, turn load. Real clock, real
// attributor loop. Run with REPOLENS_MEASURE=1 (docs/execution-plan.md,
// M4 measurements).
func TestMeasureDrainDelay(t *testing.T) {
	if os.Getenv("REPOLENS_MEASURE") == "" {
		t.Skip("measurement: set REPOLENS_MEASURE=1")
	}
	r := newRig(t, &fakeClock{t: time.Now()}, itRepo(t), t.TempDir())
	r.attr.now = time.Now
	arrived := make(chan model.Interaction, 16)
	r.attr.send = func(m any) {
		if e, ok := m.(model.Event); ok && e.Interaction != nil {
			arrived <- *e.Interaction
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.attr.run(ctx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(100 * time.Millisecond) // the watcher is up

	const runs = 100
	var took []time.Duration
	for i := range runs {
		key := fmt.Sprintf("prompt-%d", i)
		var recv time.Time
		c := cli{stdin: bytes.NewReader(claudeHook(r.repo, "sess-measure", key, "UserPromptSubmit", map[string]any{"prompt": "x"})),
			stdout: os.Stderr, stderr: os.Stderr, env: func(string) string { return "" },
			now: func() time.Time { recv = time.Now(); return recv }}
		c.ingest([]string{"--client", "claude", "--db", r.db})
		deadline := time.After(10 * time.Second)
	wait:
		for {
			select {
			case it := <-arrived:
				if it.ID == model.InteractionID(model.SourceClaude, "sess-measure", key) {
					took = append(took, time.Since(recv))
					break wait
				}
			case <-deadline:
				t.Fatalf("turn %d never reached the UI", i)
			}
		}
		time.Sleep(50 * time.Millisecond) // separate wakeups
	}
	slices.Sort(took)
	t.Logf("drain delay over %d events: p50 %v p95 %v max %v (debounce %v, poll %v)",
		runs, took[runs/2], took[runs*95/100], took[runs-1], spoolDebounce, spoolPoll)
}
