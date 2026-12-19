package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/snapshot"
)

// `repolens ingest` is the agent hook command. It turns one hook payload
// (or a Codex exec --json stream) into sanitized events and appends them
// to the spool in the data dir. It never opens the database or the
// monitor lock, never fails the agent (always exit 0) and logs only
// problems, never payloads, to <data dir>/ingest.log.

const (
	maxHookPayload = 8 << 20 // bytes read from stdin for one hook payload
	maxIngestLog   = 1 << 20 // ingest.log rotates to ingest.log.1 beyond this
	ingestLogName  = "ingest.log"
)

var newExecStream = agent.NewCodexExecStream

// ingestArgs are ingest's flags, parsed leniently: a hook command written
// by an older or newer RepoLens must still exit 0.
type ingestArgs struct {
	client, db, cwd string
	tee             bool
	unknown         []string
}

func parseIngestArgs(args []string) ingestArgs {
	var a ingestArgs
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if !strings.HasPrefix(args[i], "-") {
			a.unknown = append(a.unknown, args[i])
			continue
		}
		takeValue := func() string {
			if hasValue {
				return value
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch name {
		case "client":
			a.client = takeValue()
		case "db":
			a.db = takeValue()
		case "cwd":
			a.cwd = takeValue()
		case "tee":
			a.tee = !hasValue || value == "true" || value == "1"
		default:
			a.unknown = append(a.unknown, args[i])
		}
	}
	return a
}

// ingest always returns 0.
func (c cli) ingest(args []string) (code int) {
	recv := c.clock() // first: the event's time
	a := parseIngestArgs(args)
	var log ingestLog
	defer func() {
		if p := recover(); p != nil {
			log.printf("panic: %v\n%s", p, debug.Stack())
			if a.tee {
				io.Copy(c.stdout, c.stdin) // keep the pipeline flowing
			}
		}
		code = 0
	}()
	dbPath, err := c.dbPath(a.db)
	if err != nil {
		if a.tee {
			io.Copy(c.stdout, c.stdin)
		}
		return 0 // no data dir: nowhere to log either
	}
	dataDir := filepath.Dir(dbPath)
	log = ingestLog{file: filepath.Join(dataDir, ingestLogName), client: a.client}
	if len(a.unknown) > 0 {
		log.printf("ignored arguments %q", a.unknown)
	}
	in := ingestInput{client: a.client, recv: recv, now: c.clock, spool: agent.SpoolIn(dataDir), log: &log,
		rootsFile: filepath.Join(dataDir, agent.RootsFile)}
	in.loadRoots()
	in.policy = c.ingestPolicy(&log)
	switch a.client {
	case "claude", "codex":
		in.hook(c.stdin, a.client)
	case "codex-exec":
		cwd := a.cwd
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		in.execStream(c.stdin, c.stdout, a.tee, cwd)
	default:
		log.printf("unknown --client %q", a.client)
		if a.tee {
			io.Copy(c.stdout, c.stdin)
		}
	}
	return 0
}

// loadRoots reads roots.json; rootsKnown false means it is missing or
// unreadable (events are then dropped and counted).
func (in *ingestInput) loadRoots() {
	in.rootsStamp = stampOf(in.rootsFile)
	roots, err := agent.LoadRoots(in.rootsFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			in.log.printf("roots: %v", err)
		}
		in.roots, in.rootsKnown = nil, false
		return
	}
	in.roots, in.rootsKnown = roots, true
}

// rootsRecheck is how often a running exec stream looks for roots.json
// changes (agent-text off, repository removed).
var rootsRecheck = 500 * time.Millisecond

// reloadRoots rereads roots.json when it changed since it was read,
// reporting whether it did.
func (in *ingestInput) reloadRoots() bool {
	if sameFile(stampOf(in.rootsFile), in.rootsStamp) {
		return false
	}
	in.loadRoots()
	return true
}

// stampOf is the file's metadata; nil when it is missing.
func stampOf(path string) os.FileInfo {
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	return fi
}

// sameFile reports whether two stamps are the same, unchanged file: an
// atomic rewrite is a new file (inode), an in-place one a new size or
// modification time.
func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// ingestPolicy is the snapshot exclusion policy of the user config.
func (c cli) ingestPolicy(log *ingestLog) snapshot.Policy {
	cfg, err := c.loadConfig()
	if err != nil {
		log.printf("%v (using defaults)", err)
		cfg = snapshot.Defaults()
	}
	return cfg.Policy()
}

type ingestInput struct {
	client     string
	recv       time.Time
	now        func() time.Time // exec stream lines: when each arrives
	spool      agent.Spool
	log        *ingestLog
	roots      agent.Roots
	rootsKnown bool
	rootsFile  string
	rootsStamp os.FileInfo
	policy     snapshot.Policy
}

// clock is when an exec stream line arrives.
func (in ingestInput) clock() time.Time {
	if in.now != nil {
		return in.now()
	}
	return time.Now()
}

// admit decides whether events from dir are kept and with text: outside
// the roots they are dropped. Without a readable roots file nothing is
// known to be monitored, so they are dropped too (fail closed; the
// caller counts those drops).
func (in ingestInput) admit(dir string) (keep, text bool) {
	if !in.rootsKnown {
		return false, false
	}
	root, ok := in.roots.Match(dir)
	return ok, ok && root.AgentText
}

// countUnrooted counts n events dropped because roots.json is missing or
// unreadable, so health shows that ingest is not set up.
func (in ingestInput) countUnrooted(n int) {
	if in.rootsKnown || n == 0 {
		return
	}
	if err := in.spool.CountDrops(n); err != nil {
		in.log.printf("spool: %v", err)
	}
}

// scope drops the reported paths that lie in no monitored checkout
// (~/.ssh/config, /tmp/x): they are never stored. A rename from outside
// keeps its new path, as an add. The cwd and kept paths are spelled under
// their checkout's registered path (a symlinked alias becomes the path the
// monitor knows). Returns how many paths it dropped.
func (in ingestInput) scope(ev *agent.Event) int { return scopeEvent(in.roots, ev) }

// scopeBudget bounds the time one event's scoping takes: past it the
// paths and directories not resolved yet are dropped, and the event is
// still written (its tool call and git operation are always recorded).
var scopeBudget = 100 * time.Millisecond

// scopeEvent is scope against roots.
func scopeEvent(roots agent.Roots, ev *agent.Event) int {
	deadline := time.Now().Add(scopeBudget)
	late := func() bool { return !time.Now().Before(deadline) }
	if _, cwd, ok := roots.Resolve(ev.Cwd); ok {
		ev.Cwd = cwd
	}
	kept, dropped := ev.Paths[:0], 0
	for _, p := range ev.Paths {
		if late() {
			dropped++
			continue
		}
		_, path, ok := roots.Resolve(p.Path)
		if !ok {
			dropped++
			continue
		}
		p.Path = path
		if p.From != "" {
			if _, from, ok := roots.Resolve(p.From); ok {
				p.From = from
			} else {
				p.From, p.Op = "", agent.OpAdd
			}
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		kept = nil
	}
	ev.Paths = kept
	scopeDirs(roots, ev, late)
	return dropped
}

// scopeDirs keeps the shell directories inside a monitored checkout, and
// the worktrees a command created from one (`git worktree add` in a
// monitored checkout makes a worktree of its repository, monitored once
// listed); the rest, those out of bounds (agent.DirInBounds) and those
// left when late reports the budget spent, are dropped. Kept ones are
// spelled under their root; a new worktree outside the roots is spelled
// with its symlinks resolved.
func scopeDirs(roots agent.Roots, ev *agent.Event, late func() bool) {
	var dirs []string
	for _, d := range ev.Dirs {
		if !agent.DirInBounds(d) || late() {
			continue
		}
		if _, p, ok := roots.Resolve(d); ok {
			dirs = append(dirs, p)
		}
	}
	ev.Dirs = dirs
	var adds []agent.WorktreeAdd
	for _, a := range ev.NewWorktrees {
		if !agent.DirInBounds(a.Path) || !agent.DirInBounds(a.From) || late() {
			continue
		}
		if _, p, ok := roots.Resolve(a.Path); ok {
			adds = append(adds, agent.WorktreeAdd{Path: p})
		} else if _, from, ok := roots.Resolve(a.From); ok {
			if real, ok := agent.Canonical(a.Path); ok {
				adds = append(adds, agent.WorktreeAdd{Path: real, From: from})
			}
		}
	}
	ev.NewWorktrees = adds
}

// scoped applies scope to evs and logs the count (never the paths).
func (in ingestInput) scoped(evs []agent.Event) []agent.Event {
	n := 0
	for i := range evs {
		n += in.scope(&evs[i])
	}
	if n > 0 {
		in.log.printf("dropped %d reported paths outside the monitored checkouts", n)
	}
	return evs
}

// hook ingests one hook payload.
func (in ingestInput) hook(stdin io.Reader, client string) {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxHookPayload+1))
	if err != nil {
		in.log.printf("read stdin: %v", err)
		return
	}
	parse := agent.ParseClaude
	if client == "codex" {
		parse = agent.ParseCodexHook
	}
	if len(raw) > maxHookPayload {
		io.Copy(io.Discard, stdin)
		in.log.printf("payload over %d bytes ignored", maxHookPayload)
		raw = nil // an unknown event: counted, nothing kept
	}
	opt := agent.Options{Policy: in.policy}
	ev := parse(raw, in.recv, opt)
	if ev.Kind == agent.KindUnknown && ev.Name == "" {
		in.log.printf("unreadable payload (%d bytes)", len(raw))
	}
	keep, text := in.admit(ev.Cwd)
	if !keep {
		in.countUnrooted(1)
		return
	}
	if text {
		opt.Text = true
		ev = parse(raw, in.recv, opt)
	}
	if client == "claude" && ev.Kind == agent.KindStop && ev.Model == "" {
		// Claude hooks do not name the model: the turn's last assistant
		// message in the transcript does (its model field only).
		ev.Model = agent.ClaudeStopModel(raw)
	}
	in.append(in.scoped([]agent.Event{ev}))
}

// execStream ingests a Codex exec --json stream line by line, copying it
// to stdout first when tee is set.
//
// The stream can run for long: roots.json is reread when it changes, so
// events stop (repository removed) and text is dropped (agent-text off)
// from then on, and a stream started before its checkout was monitored (a
// new linked worktree) starts keeping events once it is: its parser is
// made at the first line admitted.
func (in ingestInput) execStream(stdin io.Reader, stdout io.Writer, tee bool, cwd string) {
	keep, text := in.admit(cwd)
	checked := time.Now()
	recheck := func() {
		if now := time.Now(); now.Sub(checked) >= rootsRecheck {
			checked = now
			if in.reloadRoots() {
				var nowText bool
				keep, nowText = in.admit(cwd)
				text = text && nowText // turning text on mid-stream does not apply
			}
		}
	}
	emit := func(evs []agent.Event) {
		recheck()
		if !keep {
			in.countUnrooted(len(evs))
			return
		}
		if !text {
			for i := range evs {
				evs[i].Prompt, evs[i].Response = "", ""
			}
		}
		in.append(in.scoped(evs))
	}
	var parser agent.StreamParser
	if newExecStream == nil {
		if keep {
			in.log.printf("codex-exec events not parsed by this build")
		}
		if !tee {
			io.Copy(io.Discard, stdin)
			return
		}
	}
	br := bufio.NewReaderSize(stdin, 64<<10)
	var line []byte
	for lineStart := true; ; {
		chunk, err := br.ReadSlice('\n')
		if parser == nil && newExecStream != nil && lineStart {
			if !keep {
				recheck()
			}
			if keep {
				parser = newExecStream(cwd, agent.Options{Text: text, Policy: in.policy})
			}
		}
		lineStart = !errors.Is(err, bufio.ErrBufferFull)
		if tee {
			if _, werr := stdout.Write(chunk); werr != nil {
				tee = false // the reader went away; keep ingesting
			}
		}
		if parser != nil && len(line) <= maxHookPayload {
			line = append(line, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if parser != nil && len(bytes.TrimSpace(line)) > 0 {
			if len(line) > maxHookPayload {
				line = nil // over the cap: parsed as unreadable
			}
			emit(parser.Line(line, in.clock()))
		}
		line = nil
		if err != nil {
			if !errors.Is(err, io.EOF) {
				in.log.printf("read stdin: %v", err)
			}
			break
		}
	}
	if parser != nil {
		emit(parser.End(in.clock()))
	}
}

func (in ingestInput) append(evs []agent.Event) {
	if len(evs) == 0 {
		return
	}
	recs := make([]agent.Record, len(evs))
	for i, ev := range evs {
		recs[i] = agent.NewRecord(in.client, ev)
		recs[i].Scoped = true // every caller passes scoped events
	}
	dropped, err := in.spool.Append(recs)
	if err != nil {
		in.log.printf("spool: %v", err)
	}
	if dropped > 0 {
		in.log.printf("dropped %d events (spool full or record too large)", dropped)
	}
}

// ingestLog appends problem lines to ingest.log (0600), rotating it to
// ingest.log.1 past maxIngestLog. It never logs payload content.
type ingestLog struct {
	file   string
	client string
}

func (l *ingestLog) printf(format string, args ...any) {
	if l == nil || l.file == "" {
		return
	}
	if fi, err := os.Stat(l.file); err == nil && fi.Size() > maxIngestLog {
		os.Rename(l.file, l.file+".1")
	}
	if err := os.MkdirAll(filepath.Dir(l.file), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(l.file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	msg := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", "\n\t")
	fmt.Fprintf(f, "%s pid %d client %q: %s\n", time.Now().UTC().Format(time.RFC3339), os.Getpid(), l.client, msg)
}
