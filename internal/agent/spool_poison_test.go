package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
				return boom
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

// TestSpoolCapsPendingDrainFiles: pending drain files beyond maxPending
// are quarantined oldest first, and the quarantine keeps at most
// maxQuarantine bytes.
func TestSpoolCapsPendingDrainFiles(t *testing.T) {
	defer func(p, q int64) { maxPending, maxQuarantine = p, q }(maxPending, maxQuarantine)
	maxPending, maxQuarantine = 1000, 500
	s := SpoolIn(t.TempDir())
	os.MkdirAll(s.Dir, 0o700)
	name := func(i int) string { return fmt.Sprintf("%s%020d.jsonl", drainPrefix, i) }
	for i := 1; i <= 3; i++ { // 1200 bytes of junk lines
		os.WriteFile(filepath.Join(s.Dir, name(i)), []byte(strings.Repeat("x", 399)+"\n"), 0o600)
	}
	s.Append([]Record{rec("good", 1)})
	var seen int
	st, err := s.Drain(time.Now(), func(r []Record) error { seen += len(r); return nil })
	if err != nil || seen != 1 || st.Quarantined != 1 {
		t.Fatalf("seen %d, %+v, %v; want 1 record, oldest file quarantined", seen, st, err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, QuarantineDir, name(1))); err != nil {
		t.Errorf("oldest not quarantined: %v", err)
	}
	// Quarantine over maxQuarantine: the oldest files go.
	for i := 4; i <= 7; i++ { // 1600 bytes: 4 and 5 go to quarantine
		os.WriteFile(filepath.Join(s.Dir, name(i)), []byte(strings.Repeat("x", 399)+"\n"), 0o600)
	}
	if st, _ := s.Drain(time.Now(), func([]Record) error { return nil }); st.Quarantined != 2 {
		t.Fatalf("second drain %+v", st)
	}
	q, _ := filepath.Glob(filepath.Join(s.Dir, QuarantineDir, "*"))
	if len(q) != 1 || filepath.Base(q[0]) != name(5) {
		t.Errorf("quarantine holds %v, want only %s", q, name(5))
	}
}
