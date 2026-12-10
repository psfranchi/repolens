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

// newExecStream builds the Codex exec --json parser; nil until it exists,
// then `ingest --client codex-exec` only passes the stream through.
var newExecStream func(cwd string, opt agent.Options) agent.StreamParser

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
	recv := time.Now() // first: the event's time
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
	in := ingestInput{client: a.client, recv: recv, spool: agent.SpoolIn(dataDir), log: &log}
	in.roots, in.rootsKnown = c.loadRoots(dataDir, &log)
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

// loadRoots reads roots.json; ok false means it is missing or unreadable
// (events are then kept, as metadata only).
func (c cli) loadRoots(dataDir string, log *ingestLog) (agent.Roots, bool) {
	roots, err := agent.LoadRoots(filepath.Join(dataDir, agent.RootsFile))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.printf("roots: %v", err)
		}
		return nil, false
	}
	return roots, true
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
	spool      agent.Spool
	log        *ingestLog
	roots      agent.Roots
	rootsKnown bool
	policy     snapshot.Policy
}

// admit decides whether events from dir are kept and with text: outside
// the roots they are dropped; without a roots file they are kept as
// metadata only.
func (in ingestInput) admit(dir string) (keep, text bool) {
	if !in.rootsKnown {
		return true, false
	}
	root, ok := in.roots.Match(dir)
	return ok, ok && root.AgentText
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
	keep, text := in.admit(ev.Cwd)
	if !keep {
		return
	}
	if text {
		opt.Text = true
		ev = parse(raw, in.recv, opt)
	}
	if ev.Kind == agent.KindUnknown && ev.Name == "" {
		in.log.printf("unreadable payload (%d bytes)", len(raw))
	}
	in.append([]agent.Event{ev})
}

// execStream ingests a Codex exec --json stream line by line, copying it
// to stdout first when tee is set.
func (in ingestInput) execStream(stdin io.Reader, stdout io.Writer, tee bool, cwd string) {
	keep, text := in.admit(cwd)
	var parser agent.StreamParser
	if keep && newExecStream != nil {
		parser = newExecStream(cwd, agent.Options{Text: text, Policy: in.policy})
	} else if keep {
		in.log.printf("codex-exec events not parsed by this build")
	}
	if !tee && parser == nil {
		io.Copy(io.Discard, stdin)
		return
	}
	br := bufio.NewReaderSize(stdin, 64<<10)
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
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
			in.append(parser.Line(line, time.Now()))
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
		in.append(parser.End(time.Now()))
	}
}

func (in ingestInput) append(evs []agent.Event) {
	if len(evs) == 0 {
		return
	}
	recs := make([]agent.Record, len(evs))
	for i, ev := range evs {
		recs[i] = agent.NewRecord(in.client, ev)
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
