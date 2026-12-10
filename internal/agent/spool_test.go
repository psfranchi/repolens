package agent

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func rec(session string, i int) Record {
	return NewRecord("claude", Event{Provider: Claude, SessionID: session, Kind: KindTool, RecvAt: recv.Add(time.Duration(i))})
}

func drainAll(t *testing.T, s Spool) ([]Record, DrainStats) {
	t.Helper()
	var got []Record
	st, err := s.Drain(time.Now(), func(r []Record) error { got = append(got, r...); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return got, st
}

func TestSpoolRoundTrip(t *testing.T) {
	s := SpoolIn(t.TempDir())
	if got, _ := drainAll(t, s); len(got) != 0 {
		t.Fatalf("empty spool drained %d", len(got))
	}
	if n, err := s.Append([]Record{rec("a", 1), rec("a", 2)}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := s.Append([]Record{rec("b", 3)}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{s.Dir, filepath.Join(s.Dir, SpoolFile)} {
			fi, _ := os.Stat(p)
			if want := map[bool]os.FileMode{true: 0o700, false: 0o600}[fi.IsDir()]; fi.Mode().Perm() != want {
				t.Errorf("%s mode %v, want %v", p, fi.Mode().Perm(), want)
			}
		}
	}
	if s.Size() == 0 {
		t.Error("size 0 with records waiting")
	}
	got, st := drainAll(t, s)
	if len(got) != 3 || st.Records != 3 || st.Malformed != 0 {
		t.Fatalf("drained %d (%+v)", len(got), st)
	}
	if got[0].V != RecordVersion || got[0].Client != "claude" || got[2].Event.SessionID != "b" || got[1].RecvNS != recv.Add(2).UnixNano() || !got[1].Event.RecvAt.Equal(recv.Add(2)) {
		t.Errorf("records %+v", got)
	}
	if s.Size() != 0 {
		t.Errorf("size %d after drain", s.Size())
	}
	if got, _ := drainAll(t, s); len(got) != 0 {
		t.Errorf("drained twice: %d", len(got))
	}
}

func TestSpoolOversizedRecord(t *testing.T) {
	s := SpoolIn(t.TempDir())
	big := rec("a", 1)
	big.Event.Prompt = strings.Repeat("p", MaxRecord)
	huge := rec("a", 2)
	for range MaxRecord / 20 {
		huge.Event.Paths = append(huge.Event.Paths, PathChange{Path: "/work/repo/0123456789", Op: OpUpdate})
	}
	n, err := s.Append([]Record{big, huge, rec("a", 3)})
	if n != 1 || err != nil {
		t.Fatalf("dropped %d, %v; want 1 (the record still too large without text)", n, err)
	}
	got, _ := drainAll(t, s)
	if len(got) != 2 || got[0].Event.Prompt != "" || got[1].Event.SessionID != "a" {
		t.Fatalf("got %d records, prompt %d bytes", len(got), len(got[0].Event.Prompt))
	}
	if s.Drops() != 1 {
		t.Errorf("drops = %d, want 1", s.Drops())
	}
}

func TestSpoolFullDropsAndCounts(t *testing.T) {
	s := SpoolIn(t.TempDir())
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, SpoolFile), make([]byte, MaxSpool-10), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if n, err := s.Append([]Record{rec("a", 1), rec("a", 2)}); n != 2 || err != nil {
			t.Fatalf("dropped %d, %v", n, err)
		}
	}
	if s.Drops() != 4 {
		t.Errorf("drops = %d, want 4", s.Drops())
	}
	if fi, _ := os.Stat(filepath.Join(s.Dir, SpoolFile)); fi.Size() != MaxSpool-10 {
		t.Errorf("full spool grew to %d", fi.Size())
	}
}

func TestSpoolDrainFailureKeepsBatch(t *testing.T) {
	s := SpoolIn(t.TempDir())
	s.Append([]Record{rec("a", 1)})
	boom := errors.New("db busy")
	at := time.Unix(0, 1000) // same drain name both times: the kept batch must survive
	if _, err := s.Drain(at, func([]Record) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	s.Append([]Record{rec("b", 2)}) // a new spool file meanwhile
	var batches [][]Record
	if _, err := s.Drain(at, func(r []Record) error { batches = append(batches, r); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 || batches[0][0].Event.SessionID != "a" || batches[1][0].Event.SessionID != "b" {
		t.Fatalf("batches %+v, want the kept batch first", batches)
	}
}

func TestSpoolMalformedLines(t *testing.T) {
	s := SpoolIn(t.TempDir())
	s.Append([]Record{rec("a", 1)})
	f, _ := os.OpenFile(filepath.Join(s.Dir, SpoolFile), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("garbage\n{\"v\":99,\"event\":{}}\n\n")
	f.Close()
	s.Append([]Record{rec("a", 2)})
	f, _ = os.OpenFile(filepath.Join(s.Dir, SpoolFile), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"v":1,"recv_ns":5,"client":"claude","event":{"kind":"tool"}}`) // torn: no newline
	f.Close()
	got, st := drainAll(t, s)
	if len(got) != 2 || st.Malformed != 3 {
		t.Fatalf("got %d records, %d malformed; want 2, 3", len(got), st.Malformed)
	}
}

// TestSpoolConcurrentAppendDrain: appends racing drains lose nothing.
func TestSpoolConcurrentAppendDrain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no flock")
	}
	s := SpoolIn(t.TempDir())
	const writers, each = 8, 50
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if _, err := s.Append([]Record{rec(string(rune('a'+w)), i)}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	total := 0
	var mu sync.Mutex
	drain := func() {
		_, err := s.Drain(time.Now(), func(r []Record) error { mu.Lock(); total += len(r); mu.Unlock(); return nil })
		if err != nil {
			t.Error(err)
		}
	}
	go func() {
		defer close(done)
		for range 200 {
			drain()
		}
	}()
	wg.Wait()
	<-done
	drain()
	if total != writers*each {
		t.Fatalf("drained %d records, want %d", total, writers*each)
	}
}
