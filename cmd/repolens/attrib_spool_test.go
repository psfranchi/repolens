package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
)

// sqliteErr carries a SQLite result code, as the driver's errors do.
type sqliteErr int

func (e sqliteErr) Error() string { return fmt.Sprintf("sqlite error %d", int(e)) }
func (e sqliteErr) Code() int     { return int(e) }

// A busy database never quarantines a healthy batch, however often it
// happens; a refused value does after agent.DrainAttempts drains
// (security review round 2 #4).
func TestAttributorQuarantinesOnlyBadBatches(t *testing.T) {
	ctx := context.Background()
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	spool.Append([]agent.Record{claudeRecord(agent.KindPrompt, time.Now())})
	for range agent.DrainAttempts + 2 {
		fs.failNext = sqliteErr(5) // SQLITE_BUSY
		a.drain(ctx, true)
	}
	if q, _ := filepath.Glob(filepath.Join(spool.Dir, agent.QuarantineDir, "*")); len(q) != 0 {
		t.Fatalf("busy database quarantined %v", q)
	}
	for range agent.DrainAttempts {
		fs.failNext = sqliteErr(19) // SQLITE_CONSTRAINT
		a.drain(ctx, true)
	}
	if q, _ := filepath.Glob(filepath.Join(spool.Dir, agent.QuarantineDir, "*")); len(q) != 1 {
		t.Fatalf("refused batch not quarantined: %v", q)
	}
}

// A drain cut short by shutdown still reports the files it quarantined
// (security review round 2 #4).
func TestAttributorReportsQuarantineOnShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	fs := newFakeAgentStore()
	spool := agent.SpoolIn(t.TempDir())
	a := newAttributor(fs, spool, func(any) {})
	os.MkdirAll(spool.Dir, 0o700)
	if err := os.Symlink(t.TempDir(), filepath.Join(spool.Dir, "drain-00000000000000000001.jsonl")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.drain(ctx, true)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.problems) != 1 || !strings.Contains(fs.problems[0], "1 moved to") {
		t.Fatalf("problems %q", fs.problems)
	}
}
