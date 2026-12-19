package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// forge appends raw lines to the active spool file, as any same-user
// process could.
func forge(t *testing.T, s Spool, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, SpoolFile), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		f.WriteString(l + "\n")
	}
}

// TestSpoolRejectsForgedValues: records with values no parser produces
// are malformed, not handed to the store (security review F6).
func TestSpoolRejectsForgedValues(t *testing.T) {
	s := SpoolIn(t.TempDir())
	ev := `"provider":"claude","session_id":"S","recv_at":"2026-01-01T00:00:00Z"`
	long := strings.Repeat("x", 5000)
	forge(t, s,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","paths":[{"path":"/a","op":"chmod"}]}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"explode"}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","status":"weird"}}`,
		`{"v":1,"recv_ns":1,"client":"evil","event":{`+ev+`,"kind":"tool"}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{"provider":"gpt","session_id":"S","kind":"tool"}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","summary":"`+long+`"}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","tool":"`+long+`"}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","paths":[{"path":"/`+long+`","op":"add"}]}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","paths":[{"path":"/a","op":"rename"}]}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"kind":"tool","paths":[{"path":"/a","op":"update"}]}}`,
	)
	got, st := drainAll(t, s)
	if len(got) != 2 || st.Malformed != 8 {
		t.Fatalf("got %d records, %d malformed; want 2, 8", len(got), st.Malformed)
	}
}

// TestSpoolQuarantinesPoisonedFile: a drain file the callback keeps
// refusing is moved aside after drainAttempts tries, so later events
// flow again.
func TestSpoolQuarantinesPoisonedFile(t *testing.T) {
	s := SpoolIn(t.TempDir())
	s.Append([]Record{rec("poison", 1)})
	boom := errors.New("CHECK constraint failed")
	fn := func(r []Record) error {
		for _, x := range r {
			if x.Event.SessionID == "poison" {
				return BadBatch(boom)
			}
		}
		return nil
	}
	var st DrainStats
	var err error
	for i := range DrainAttempts {
		st, err = s.Drain(time.Unix(0, int64(1000+i)), fn)
		if i < DrainAttempts-1 && !errors.Is(err, boom) {
			t.Fatalf("drain %d: err = %v", i, err)
		}
	}
	if err != nil || st.Quarantined != 1 {
		t.Fatalf("last drain: %+v, %v; want 1 quarantined", st, err)
	}
	if q, _ := filepath.Glob(filepath.Join(s.Dir, QuarantineDir, drainPrefix+"*")); len(q) != 1 {
		t.Fatalf("quarantine holds %v", q)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(s.Dir, QuarantineDir)); fi.Mode().Perm() != 0o700 {
			t.Errorf("quarantine mode %v", fi.Mode().Perm())
		}
	}
	s.Append([]Record{rec("good", 2)})
	got, _ := drainAll(t, s)
	if len(got) != 1 || got[0].Event.SessionID != "good" {
		t.Fatalf("after quarantine drained %+v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "*")); len(left) != 1 { // quarantine/ only
		t.Errorf("spool dir holds %v", left)
	}
}

// TestSpoolQuarantinesSymlinkDrainFile: a planted symlink drain file
// cannot be read (O_NOFOLLOW) and would block every drain.
func TestSpoolQuarantinesSymlinkDrainFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	s := SpoolIn(t.TempDir())
	os.MkdirAll(s.Dir, 0o700)
	target := filepath.Join(t.TempDir(), "x")
	os.WriteFile(target, []byte("{}\n"), 0o600)
	if err := os.Symlink(target, filepath.Join(s.Dir, drainPrefix+"00000000000000000001.jsonl")); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(s.Dir, drainPrefix+"00000000000000000002.jsonl"), 0o700) // not a file either
	s.Append([]Record{rec("good", 1)})
	got, st := drainAll(t, s)
	if len(got) != 1 || st.Quarantined != 2 {
		t.Fatalf("drained %d, %+v; want 1 record, 2 quarantined", len(got), st)
	}
	if b, _ := os.ReadFile(target); string(b) != "{}\n" {
		t.Error("symlink target touched")
	}
}

// pendingFile writes a drain file of n records named by i.
func pendingFile(t *testing.T, s Spool, i, n int) string {
	t.Helper()
	os.MkdirAll(s.Dir, 0o700)
	var b strings.Builder
	for j := range n {
		line, _ := encodeRecord(rec(fmt.Sprintf("s%d", i), j))
		b.Write(line)
	}
	name := filepath.Join(s.Dir, fmt.Sprintf("%s%020d.jsonl", drainPrefix, i))
	if err := os.WriteFile(name, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// TestSpoolTransientErrorsNeverQuarantine: a busy database or a canceled
// drain is not the batch's fault, however often it happens (security
// review round 2 #4).
func TestSpoolTransientErrorsNeverQuarantine(t *testing.T) {
	s := SpoolIn(t.TempDir())
	s.Append([]Record{rec("good", 1)})
	for i, fail := range []error{
		errors.New("database is locked (5) (SQLITE_BUSY)"), errors.New("database table is locked (6)"),
		context.Canceled, fmt.Errorf("ingest: %w", context.DeadlineExceeded), BadBatch(context.Canceled),
		errors.New("disk I/O error"),
	} {
		st, err := s.Drain(time.Unix(0, int64(10+i)), func([]Record) error { return fail })
		if !errors.Is(err, fail) || st.Quarantined+st.Deleted != 0 {
			t.Fatalf("drain %d (%v): %+v, %v", i, fail, st, err)
		}
	}
	if q, _ := filepath.Glob(filepath.Join(s.Dir, QuarantineDir, "*")); len(q) != 0 {
		t.Fatalf("quarantined %v", q)
	}
	if got, _ := drainAll(t, s); len(got) != 1 {
		t.Fatalf("drained %d records after recovery, want 1", len(got))
	}
}

// TestSpoolDrainsBeforeCapping: healthy batches over the pending cap are
// drained, not evicted (security review round 2 #5).
func TestSpoolDrainsBeforeCapping(t *testing.T) {
	defer func(p int64) { maxPending = p }(maxPending)
	maxPending = 1000
	s := SpoolIn(t.TempDir())
	for i := 1; i <= 3; i++ {
		pendingFile(t, s, i, 8) // well over 1000 bytes together
	}
	got, st := drainAll(t, s)
	if len(got) != 24 || st.Quarantined+st.Deleted != 0 {
		t.Fatalf("drained %d, %+v; want all 24, nothing evicted", len(got), st)
	}
}

// TestSpoolCapsPendingDrainFiles: when batches cannot be drained, pending
// drain files beyond maxPending are quarantined oldest first, and the
// quarantine keeps at most maxQuarantine bytes; what it deletes counts as
// drops.
func TestSpoolCapsPendingDrainFiles(t *testing.T) {
	defer func(p, q int64) { maxPending, maxQuarantine = p, q }(maxPending, maxQuarantine)
	s := SpoolIn(t.TempDir())
	var names []string
	for i := 1; i <= 3; i++ {
		names = append(names, pendingFile(t, s, i, 4))
	}
	fi, _ := os.Stat(names[0])
	maxPending, maxQuarantine = 2*fi.Size(), fi.Size()+1 // room for two pending files, one quarantined
	busy := errors.New("database is locked")
	st, err := s.Drain(time.Now(), func([]Record) error { return busy })
	if !errors.Is(err, busy) || st.Quarantined != 1 {
		t.Fatalf("%+v, %v; want the oldest file quarantined", st, err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, QuarantineDir, filepath.Base(names[0]))); err != nil {
		t.Errorf("oldest not quarantined: %v", err)
	}
	for i := 4; i <= 6; i++ {
		pendingFile(t, s, i, 4)
	}
	drops := s.Drops()
	if st, _ := s.Drain(time.Now(), func([]Record) error { return busy }); st.Quarantined != 3 {
		t.Fatalf("second drain %+v", st)
	}
	q, _ := filepath.Glob(filepath.Join(s.Dir, QuarantineDir, "*"))
	if len(q) != 1 {
		t.Errorf("quarantine holds %v, want one file", q)
	}
	if got := s.Drops() - drops; got != 12 { // three trimmed files of 4 records
		t.Errorf("trim counted %d drops, want 12", got)
	}
}

// TestSpoolEvictionDeletesWhenQuarantineFails: a file that cannot be
// moved is deleted, reported as deleted, and its records count as drops.
func TestSpoolEvictionDeletesWhenQuarantineFails(t *testing.T) {
	defer func(p int64) { maxPending = p }(maxPending)
	maxPending = 1
	s := SpoolIn(t.TempDir())
	pendingFile(t, s, 1, 5)
	os.WriteFile(filepath.Join(s.Dir, QuarantineDir), []byte("not a dir"), 0o600)
	st, _ := s.Drain(time.Now(), func([]Record) error { return errors.New("database is locked") })
	if st.Quarantined != 0 || st.Deleted != 1 || s.Drops() != 5 {
		t.Fatalf("%+v, %d drops; want 1 deleted, 5 drops", st, s.Drops())
	}
}

// TestSpoolEvictionWaitsForAppender: an append holding a drain file's
// lock finishes before the file is evicted (security review round 2 #5).
func TestSpoolEvictionWaitsForAppender(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no flock")
	}
	defer func(p int64) { maxPending = p }(maxPending)
	maxPending = 1
	s := SpoolIn(t.TempDir())
	name := pendingFile(t, s, 1, 1)
	f, err := openLocked(name)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan DrainStats)
	go func() {
		st, _ := s.Drain(time.Now(), func([]Record) error { return nil })
		done <- st
	}()
	select {
	case st := <-done:
		t.Fatalf("drain ran past a held lock: %+v", st)
	case <-time.After(50 * time.Millisecond):
	}
	closeLocked(f)
	if st := <-done; st.Records != 1 {
		t.Fatalf("%+v", st)
	}
}

// TestSpoolDegradesNewerFields: a record from a newer version (a git verb
// or class this one does not know, more shell directories than it keeps)
// is kept with those fields cut, not dropped (review v0.1.2 #10). Shell
// directories must be absolute and clean: others are dropped, the record
// kept (security review v0.1.2 H1).
func TestSpoolDegradesNewerFields(t *testing.T) {
	s := SpoolIn(t.TempDir())
	ev := `"provider":"claude","session_id":"S","recv_at":"2026-01-01T00:00:00Z","kind":"tool"`
	var many []string
	for i := range maxDirs + 4 {
		many = append(many, fmt.Sprintf(`"/w/d%d"`, i))
	}
	forge(t, s,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"git_op":{"verb":"frobnicate","class":"plain"}}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"git_op":{"verb":"push","class":"obliterate"}}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"dirs":[`+strings.Join(many, ",")+`],"new_worktrees":[{"path":"/w/x","from":"/w"}]}}`,
		`{"v":1,"recv_ns":1,"client":"claude","event":{`+ev+`,"dirs":["rel/dir","/w/a/../b","","/w/ok","/`+strings.Repeat("x", 5000)+`"],`+
			`"new_worktrees":[{"path":"wt","from":"/w"},{"path":"/w/wt","from":"rel"},{"path":"/w/wt2","from":""},{"path":"/w/wt3","from":"/w"}]}}`,
	)
	got, st := drainAll(t, s)
	if len(got) != 4 || st.Malformed != 0 {
		t.Fatalf("got %d records, %d malformed; want 4, 0", len(got), st.Malformed)
	}
	for i, r := range got[:2] {
		if r.Event.GitOp != (model.GitOp{}) {
			t.Errorf("record %d: git op %+v kept", i, r.Event.GitOp)
		}
	}
	if e := got[2].Event; len(e.Dirs) != maxDirs || e.NewWorktrees != nil {
		t.Errorf("capped: %d dirs, worktrees %+v", len(e.Dirs), e.NewWorktrees)
	}
	e := got[3].Event
	if !slices.Equal(e.Dirs, []string{"/w/ok"}) ||
		!reflect.DeepEqual(e.NewWorktrees, []WorktreeAdd{{Path: "/w/wt2"}, {Path: "/w/wt3", From: "/w"}}) {
		t.Errorf("dirs %q, worktrees %+v", e.Dirs, e.NewWorktrees)
	}
}
