package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The spool is how `repolens ingest` hands events to the monitor without
// opening the database: <data dir>/spool/events.jsonl, one Record per
// line, appended under an exclusive flock in a single write. The monitor
// drains it by renaming the file aside, then reading it.
const (
	SpoolDir  = "spool"
	SpoolFile = "events.jsonl"
	// MaxRecord bounds one spool line; larger events lose their text,
	// then are dropped.
	MaxRecord = 64 << 10
	// MaxSpool bounds the spool file; appends beyond it are dropped and
	// counted.
	MaxSpool = 32 << 20

	dropsFile   = "dropped"
	drainPrefix = "drain-"
	failsSuffix = ".fails" // next to a drain file: drains that failed on it in a row

	// QuarantineDir (under the spool dir, 0700) holds drain files that
	// cannot be drained, so they never block the events behind them.
	QuarantineDir = "quarantine"
	// DrainAttempts is how many drains in a row may fail on one drain file
	// before it is quarantined.
	DrainAttempts = 3
	// RecordVersion is the spool record format.
	RecordVersion = 1
)

// Record is one spool line.
type Record struct {
	V      int    `json:"v"`
	RecvNS int64  `json:"recv_ns"`
	Client string `json:"client"` // claude, codex or codex-exec
	Event  Event  `json:"event"`
	// Scoped: ingest already dropped the event's paths outside the roots
	// (see Roots.Resolve), so the drain keeps it as is. Records without it
	// (older builds, written by hand) are scoped again when drained.
	Scoped bool `json:"scoped,omitempty"`
}

// NewRecord wraps an event received by client.
func NewRecord(client string, ev Event) Record {
	return Record{V: RecordVersion, RecvNS: ev.RecvAt.UnixNano(), Client: client, Event: ev}
}

// maxPending bounds the drain files waiting in the spool dir (oldest go
// to quarantine); maxQuarantine bounds the quarantine (oldest removed).
var (
	maxPending    int64 = 64 << 20
	maxQuarantine int64 = 64 << 20
)

// Spool is the spool directory of a data dir.
type Spool struct{ Dir string }

// SpoolIn is the spool of the data dir dataDir.
func SpoolIn(dataDir string) Spool { return Spool{Dir: filepath.Join(dataDir, SpoolDir)} }

func (s Spool) file() string { return filepath.Join(s.Dir, SpoolFile) }

// Append writes recs in one locked append and returns how many it
// dropped: oversized records, or all of them when the spool is full.
// Drops are also added to the spool's drop counter.
func (s Spool) Append(recs []Record) (dropped int, err error) {
	var buf bytes.Buffer
	for _, r := range recs {
		line, err := encodeRecord(r)
		if err != nil {
			dropped++
			continue
		}
		buf.Write(line)
	}
	if buf.Len() == 0 {
		return dropped, s.addDrops(dropped)
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return dropped, err
	}
	f, err := openLockedAppend(s.file())
	if err != nil {
		return dropped, err
	}
	defer closeLocked(f)
	fi, err := f.Stat()
	if err != nil {
		return dropped, err
	}
	if fi.Size()+int64(buf.Len()) > MaxSpool {
		dropped = len(recs)
		return dropped, s.addDropsLocked(dropped)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		return dropped, err
	}
	return dropped, s.addDropsLocked(dropped)
}

// encodeRecord is one JSON line of at most MaxRecord bytes: text goes
// first, then the record is refused.
func encodeRecord(r Record) ([]byte, error) {
	b, err := json.Marshal(r)
	if err == nil && len(b)+1 > MaxRecord {
		r.Event.Prompt, r.Event.Response = "", ""
		b, err = json.Marshal(r)
	}
	if err != nil {
		return nil, err
	}
	if len(b)+1 > MaxRecord {
		return nil, fmt.Errorf("record of %d bytes exceeds %d", len(b), MaxRecord)
	}
	return append(b, '\n'), nil
}

// CountDrops adds n events dropped before reaching the spool to the drop
// counter.
func (s Spool) CountDrops(n int) error { return s.addDrops(n) }

// addDrops adds n to the drop counter under the spool lock.
func (s Spool) addDrops(n int) error {
	if n == 0 {
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	f, err := openLockedAppend(s.file())
	if err != nil {
		return err
	}
	defer closeLocked(f)
	return s.addDropsLocked(n)
}

// addDropsLocked adds n to the drop counter; the caller holds the lock.
func (s Spool) addDropsLocked(n int) error {
	if n == 0 {
		return nil
	}
	total := s.Drops() + int64(n)
	return writeAtomic(filepath.Join(s.Dir, dropsFile), []byte(strconv.FormatInt(total, 10)+"\n"))
}

// Drops is how many records were dropped since the spool was created.
func (s Spool) Drops() int64 {
	b, err := os.ReadFile(filepath.Join(s.Dir, dropsFile))
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

// Size is the bytes waiting in the spool.
func (s Spool) Size() int64 {
	var n int64
	for _, f := range s.pending() {
		if fi, err := os.Stat(f); err == nil {
			n += fi.Size()
		}
	}
	if fi, err := os.Stat(s.file()); err == nil {
		n += fi.Size()
	}
	return n
}

// pending lists drain files left by an earlier drain, oldest first.
func (s Spool) pending() []string {
	files, _ := filepath.Glob(filepath.Join(s.Dir, drainPrefix+"*.jsonl"))
	sort.Strings(files) // fixed-width nanosecond names sort by time
	return files
}

// DrainStats reports one drain.
type DrainStats struct {
	Records   int // handed to the callback
	Malformed int // lines that were not a readable record of this version
	// Quarantined drain files (moved to QuarantineDir): not regular files,
	// failed DrainAttempts times in a row, or beyond the pending cap.
	Quarantined int
	// Deleted drain files: they had to leave the spool but could not be
	// moved to QuarantineDir. Their lines count as drops.
	Deleted int
}

// ErrBadBatch marks a callback error caused by the batch itself (a value
// the store refuses, a record it cannot decode): only those, and drain
// files that cannot be read, count toward quarantine.
var ErrBadBatch = errors.New("bad spool batch")

// BadBatch marks err as caused by the batch (see ErrBadBatch).
func BadBatch(err error) error { return fmt.Errorf("%w: %w", ErrBadBatch, err) }

// Drain hands every spooled record to fn, oldest first, one batch per
// spool file. A batch fn accepts (nil error) is deleted; on an error the
// file stays for the next drain and Drain stops, unless the file is to
// blame (it cannot be read, or fn's error is ErrBadBatch) and has now
// failed DrainAttempts drains in a row: then it is quarantined and the
// drain goes on. Other errors (a busy database, a canceled context) never
// count against the file. Pending files beyond maxPending are quarantined
// only after the drain, oldest first, so healthy batches go in first.
// now names the drain file.
func (s Spool) Drain(now time.Time, fn func([]Record) error) (st DrainStats, err error) {
	if err := s.rotate(now); err != nil {
		return st, err
	}
	defer func() {
		s.capPending(s.pending(), &st)
		s.trimQuarantine()
	}()
	for _, file := range s.pending() {
		recs, bad, err := readDrainFile(file)
		blame := err != nil // a file that cannot be read is to blame
		if err == nil && len(recs) > 0 {
			err = fn(recs)
			blame = errors.Is(err, ErrBadBatch) && !errors.Is(err, context.Canceled) &&
				!errors.Is(err, context.DeadlineExceeded)
		}
		if err != nil {
			if blame && s.failed(file, err, &st) {
				continue
			}
			return st, err
		}
		st.Malformed += bad
		st.Records += len(recs)
		if err := os.Remove(file); err != nil {
			return st, err
		}
		os.Remove(file + failsSuffix)
	}
	return st, nil
}

// rotate renames the spool file aside as a drain file named after now, so
// appends go to a new file.
func (s Spool) rotate(now time.Time) error {
	if _, err := os.Lstat(s.file()); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	ns := now.UnixNano()
	aside := ""
	for { // never rename over a batch still pending
		aside = filepath.Join(s.Dir, fmt.Sprintf("%s%020d.jsonl", drainPrefix, ns))
		if _, err := os.Lstat(aside); errors.Is(err, os.ErrNotExist) {
			break
		}
		ns++
	}
	return os.Rename(s.file(), aside)
}

// PurgeStats reports what Purge deleted, or would delete.
type PurgeStats struct {
	Files   int // spool, drain and quarantined files
	Records int // their lines: queued agent events
}

// Purge deletes every queued event: the spool file, the drain files and
// the quarantine. Producers may keep appending: the spool file is renamed
// aside first, and each drain file is deleted once its lock is free, so an
// append in progress ends first (and lands in what is deleted); later
// appends start a new spool. Without apply it only counts. The drop counter stays (it
// holds no event content).
func (s Spool) Purge(now time.Time, apply bool) (PurgeStats, error) {
	var st PurgeStats
	if apply {
		if err := s.rotate(now); err != nil {
			return st, err
		}
	} else if fi, err := os.Lstat(s.file()); err == nil {
		st.Files++
		if fi.Mode().IsRegular() {
			st.Records += countLines(s.file())
		}
	}
	for _, file := range s.pending() {
		if apply {
			// Wait for an append that opened the file before the rename;
			// later ones never pick a renamed file.
			if f, err := openLocked(file); err == nil { // a link or directory has no appender
				closeLocked(f)
			}
		}
		st.Files++
		st.Records += countLines(file)
		if apply {
			if err := os.RemoveAll(file); err != nil {
				return st, err
			}
			os.Remove(file + failsSuffix)
		}
	}
	dir := filepath.Join(s.Dir, QuarantineDir)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return st, err
	}
	for _, e := range entries {
		file := filepath.Join(dir, e.Name())
		st.Files++
		st.Records += countLines(file)
		if apply {
			if err := os.RemoveAll(file); err != nil {
				return st, err
			}
		}
	}
	return st, nil
}

// errNotRegular: a drain file that is a symlink, directory or device.
var errNotRegular = errors.New("not a regular file")

// failed counts a failed drain of file and reports whether it left the
// spool (counted in st): at once when it is not a regular file, else at
// the DrainAttempts-th failure in a row.
func (s Spool) failed(file string, err error, st *DrainStats) bool {
	n := DrainAttempts
	if !errors.Is(err, errNotRegular) {
		b, _ := os.ReadFile(file + failsSuffix)
		prev, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		n = prev + 1
	}
	if n < DrainAttempts {
		writeAtomic(file+failsSuffix, []byte(strconv.Itoa(n)+"\n"))
		return false
	}
	s.evict(file, st)
	return true
}

// evict takes file out of the spool and counts it in st: moved to
// QuarantineDir, or deleted when that is not possible (the spool must not
// stay blocked), its lines then counted as drops. It holds the file's
// lock meanwhile, so an append that opened the file before the drain
// renamed it ends first.
func (s Spool) evict(file string, st *DrainStats) {
	os.Remove(file + failsSuffix)
	if f, err := openLocked(file); err == nil { // a link or directory has no appender
		defer closeLocked(f)
	}
	if s.quarantine(file) {
		st.Quarantined++
		return
	}
	lines := countLines(file)
	if os.RemoveAll(file) == nil {
		st.Deleted++
		s.addDrops(lines)
	}
}

// quarantine moves file into QuarantineDir and reports whether it did.
func (s Spool) quarantine(file string) bool {
	dir := filepath.Join(s.Dir, QuarantineDir)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return false
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return false
	}
	return os.Rename(file, filepath.Join(dir, filepath.Base(file))) == nil
}

// countLines is how many lines (records) a regular file holds; 0 for
// anything else.
func countLines(file string) int {
	if fi, err := os.Lstat(file); err != nil || !fi.Mode().IsRegular() {
		return 0
	}
	f, err := os.Open(file)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			n++
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return n
		}
	}
}

// capPending evicts the oldest drain files while they hold more than
// maxPending bytes.
func (s Spool) capPending(files []string, st *DrainStats) {
	var total int64
	sizes := make([]int64, len(files))
	for i, f := range files {
		if fi, err := os.Lstat(f); err == nil {
			sizes[i] = fi.Size()
			total += sizes[i]
		}
	}
	for len(files) > 0 && total > maxPending {
		s.evict(files[0], st)
		total -= sizes[0]
		files, sizes = files[1:], sizes[1:]
	}
}

// trimQuarantine removes the oldest quarantined files while they hold
// more than maxQuarantine bytes; their lines count as drops.
func (s Spool) trimQuarantine() {
	dir := filepath.Join(s.Dir, QuarantineDir)
	entries, err := os.ReadDir(dir) // sorted by name: drain names sort by time
	if err != nil {
		return
	}
	var total int64
	sizes := make([]int64, len(entries))
	for i, e := range entries {
		if fi, err := e.Info(); err == nil {
			sizes[i] = fi.Size()
			total += sizes[i]
		}
	}
	dropped := 0
	for i := 0; i < len(entries) && total > maxQuarantine; i++ {
		file := filepath.Join(dir, entries[i].Name())
		lines := countLines(file)
		if os.RemoveAll(file) == nil {
			total -= sizes[i]
			dropped += lines
		}
	}
	s.addDrops(dropped)
}

// readDrainFile reads a renamed spool file under its lock, so a writer
// that opened it before the rename has finished its append.
func readDrainFile(file string) ([]Record, int, error) {
	fi, err := os.Lstat(file)
	if err != nil {
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("drain file %s: %w", filepath.Base(file), errNotRegular)
	}
	f, err := openLocked(file)
	if err != nil {
		return nil, 0, err
	}
	defer closeLocked(f)
	return readRecords(f)
}

func readRecords(r io.Reader) ([]Record, int, error) {
	var out []Record
	bad := 0
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var rec Record
			if len(line) > MaxRecord || json.Unmarshal(line, &rec) != nil || rec.V != RecordVersion ||
				line[len(line)-1] != '\n' || !validRecord(&rec) {
				bad++ // includes a torn last line and forged values
			} else {
				rec.Event.RecvAt = time.Unix(0, rec.RecvNS)
				out = append(out, rec)
			}
		}
		if errors.Is(err, io.EOF) {
			return out, bad, nil
		}
		if err != nil {
			return out, bad, err
		}
	}
}
