// Command repolens is a local-first terminal monitor for Git repositories,
// worktrees and coding-agent activity. Without arguments it watches the
// registered repositories (or plays a demo fixture when none are); with
// paths it watches those repositories; `add`, `remove`, `list` and `purge`
// manage the registry and stored history.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
	"github.com/psfranchi/repolens/internal/snapshot"
	"github.com/psfranchi/repolens/internal/store"
	"github.com/psfranchi/repolens/internal/ui"
)

// demoHeader labels the fixture shown when no repository is registered.
const demoHeader = "demo: journey · repolens add <path> to monitor"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

// run is the whole command: it parses args, picks a mode and returns the
// exit status (0 ok, 1 runtime failure of the UI, 2 usage or setup error).
func run(args []string, stdout, stderr io.Writer, env func(string) string) int {
	return cli{stdin: os.Stdin, stdout: stdout, stderr: stderr, env: env, fixture: runFixture, live: runLive}.run(args)
}

// fixtureRun is what a fixture session needs: the scenario, already built.
type fixtureRun struct {
	Scenario scenario.Scenario
	Speed    float64
	Demo     bool // shown because nothing is registered: header says how to start
	NoColor  bool // NO_COLOR is set: no escape sequences in the view
}

// liveRun is what a live session needs.
type liveRun struct {
	Repos    []gitsrc.Repo
	Interval time.Duration
	Store    *store.Store // history
	Config   snapshot.Config
	DataDir  string   // private (0700), outside every checkout: frozen diff files and the agent spool
	Watched  []string // checkout paths listed in roots.json at startup
	NoColor  bool     // NO_COLOR is set: no escape sequences in the view
}

// cli carries run's environment; tests replace fixture and live so no
// terminal program starts.
type cli struct {
	stdin          io.Reader // ingest only
	stdout, stderr io.Writer
	env            func(string) string
	fixture        func(fixtureRun) error
	live           func(liveRun) error
	now            func() time.Time // when ingest receives events; nil means time.Now
}

// noColor reports NO_COLOR set to a non-empty value (no-color.org).
func (c cli) noColor() bool { return c.env("NO_COLOR") != "" }

// clock is when ingest receives an event.
func (c cli) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

var subcommands = map[string]func(c cli, db string, args []string) int{
	"add":        cli.add,
	"remove":     cli.remove,
	"list":       cli.list,
	"purge":      cli.purge,
	"hooks":      cli.hooks,
	"agent-text": cli.agentText,
	"version": func(c cli, _ string, args []string) int {
		if len(args) > 0 {
			return c.fail(fmt.Errorf("version takes no arguments"))
		}
		return c.printVersion()
	},
	"ingest": func(c cli, db string, args []string) int {
		if db != "" {
			args = append([]string{"--db", db}, args...)
		}
		return c.ingest(args)
	},
}

func (c cli) run(args []string) int {
	if len(args) > 0 && args[0] == "ingest" {
		return c.ingest(args[1:]) // a hook: no global flag errors, always 0
	}
	fs := flag.NewFlagSet("repolens", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: repolens [flags] [path...]
       repolens add [--agent-text] <path>...
                                       register repositories to monitor
       repolens remove <path|name>     stop monitoring (history is kept)
       repolens list                   registered repositories
       repolens purge (--all | --older-than D | --repo X) [--yes]
                                       delete stored history (dry run without --yes)
       repolens hooks install|remove|status [--client claude|codex] [--user|--project] [--dry-run]
                                       manage the agent hook entries in Claude Code / Codex configs
       repolens agent-text <path|name> on|off
                                       store agent prompt/response text for a repository (off by default)
       repolens ingest --client claude|codex|codex-exec [--db file] [--cwd dir] [--tee]
                                       agent hook command: spool one event (always exits 0)
       repolens version                print the version (same as --version)

Without paths, watch the registered repositories (or play a demo when none
are registered); with paths, watch those repositories now without
registering them.

`)
		fs.PrintDefaults()
	}
	name := fs.String("scenario", "journey", "fixture scenario to load (no paths only)")
	clock := fs.String("clock", "2026-12-10T14:20", "fixture: fixed \"now\" (YYYY-MM-DDTHH:MM, local time) so elapsed times are deterministic")
	speed := fs.Float64("speed", 1, "fixture: playback speed of scripted events (0 = only the '.' key steps them)")
	interval := fs.Duration("interval", time.Second, "live: how often each checkout is polled when filesystem events are off or unavailable")
	db := fs.String("db", "", "history database file (default $REPOLENS_DATA_DIR/repolens.db, else $XDG_DATA_HOME/repolens/repolens.db)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	rest := fs.Args()
	if *showVersion {
		if len(set) > 1 || len(rest) > 0 {
			return c.fail(fmt.Errorf("--version takes no other flags or arguments"))
		}
		return c.printVersion()
	}

	if len(rest) > 0 {
		if sub, ok := subcommands[rest[0]]; ok {
			for _, f := range []string{"scenario", "clock", "speed", "interval"} {
				if set[f] {
					return c.fail(fmt.Errorf("--%s does not apply to %s", f, rest[0]))
				}
			}
			return sub(c, *db, rest[1:])
		}
		for _, f := range []string{"scenario", "clock", "speed"} {
			if set[f] {
				return c.fail(fmt.Errorf("--%s applies to the fixture scenario only, not to live paths", f))
			}
		}
		if *interval <= 0 {
			return c.fail(fmt.Errorf("--interval must be > 0"))
		}
		return c.watchPaths(*db, rest, *interval)
	}

	if set["scenario"] || set["clock"] || set["speed"] {
		if set["interval"] {
			return c.fail(fmt.Errorf("--interval applies to live paths only"))
		}
		return c.playFixture(*name, *clock, *speed, false)
	}
	return c.watchRegistered(*db, *interval, set["interval"])
}

// parseStatus maps a flag parse error to an exit status (the flag package
// has already printed it).
func parseStatus(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

func (c cli) printVersion() int {
	fmt.Fprintln(c.stdout, "repolens", version)
	return 0
}

func (c cli) fail(err error) int {
	fmt.Fprintln(c.stderr, "repolens:", err)
	return 2
}

func (c cli) playFixture(name, clock string, speed float64, demo bool) int {
	now, err := time.ParseInLocation("2006-01-02T15:04", clock, time.Local)
	if err != nil {
		return c.fail(fmt.Errorf("--clock: %w", err))
	}
	if speed < 0 {
		return c.fail(fmt.Errorf("--speed must be ≥ 0"))
	}
	sc, err := scenario.ByName(name, now)
	if err != nil {
		return c.fail(err)
	}
	if err := c.fixture(fixtureRun{Scenario: sc, Speed: speed, Demo: demo, NoColor: c.noColor()}); err != nil {
		fmt.Fprintln(c.stderr, "repolens:", err)
		return 1
	}
	return 0
}

// watchRegistered is the bare `repolens`: live on the registered
// repositories, or the demo fixture when there are none.
func (c cli) watchRegistered(dbFlag string, interval time.Duration, intervalSet bool) int {
	dbPath, err := c.dbPath(dbFlag)
	if err != nil {
		return c.fail(err)
	}
	var registered []store.Repo
	if exists(dbPath) {
		s, err := store.Open(dbPath, store.Options{})
		if err != nil {
			return c.fail(err)
		}
		repos, err := s.Repos(context.Background())
		s.Close()
		if err != nil {
			return c.fail(err)
		}
		for _, r := range repos {
			if r.Registered {
				registered = append(registered, r)
			}
		}
	}
	if len(registered) == 0 {
		if intervalSet {
			return c.fail(fmt.Errorf("--interval applies to live paths only"))
		}
		return c.playFixture("journey", "2026-12-10T14:20", 1, true)
	}
	if interval <= 0 {
		return c.fail(fmt.Errorf("--interval must be > 0"))
	}
	var paths []string
	for _, r := range registered {
		if !exists(r.Toplevel) {
			fmt.Fprintf(c.stderr, "repolens: skipping %s: %s is gone\n", r.Name, r.Toplevel)
			continue
		}
		paths = append(paths, r.Toplevel)
	}
	if len(paths) == 0 {
		return c.fail(fmt.Errorf("no registered repository could be opened (repolens list)"))
	}
	return c.watch(dbPath, paths, interval, false)
}

// watchPaths is `repolens <path>...`: live now, recorded but not registered.
func (c cli) watchPaths(dbFlag string, paths []string, interval time.Duration) int {
	dbPath, err := c.dbPath(dbFlag)
	if err != nil {
		return c.fail(err)
	}
	return c.watch(dbPath, paths, interval, true)
}

// watch takes the monitor lock, opens the history and runs the live UI on
// the repositories at paths. record notes them in the store (unregistered).
func (c cli) watch(dbPath string, paths []string, interval time.Duration, record bool) int {
	ctx := context.Background()
	repos, err := gitsrc.Discover(ctx, paths)
	if err != nil {
		return c.fail(err)
	}
	checkouts, err := checkoutsOf(ctx, repos)
	if err != nil {
		return c.fail(err)
	}
	if err := dataDirOutside(dbPath, checkouts); err != nil {
		return c.fail(err)
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return c.fail(err)
	}
	if err := ensureDataDir(dbPath); err != nil {
		return c.fail(err)
	}
	lock, err := store.AcquireLock(dbPath)
	if err != nil {
		return c.fail(err)
	}
	defer lock.Release()
	s, err := store.Open(dbPath, store.Options{Locked: true})
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()
	c.maintain(ctx, s, cfg) // again hourly while monitoring (runLive)
	if record {
		for _, r := range repos {
			if _, err := s.UpsertRepo(ctx, r.CommonDir, r.Name, checkouts[r.CommonDir][0], false); err != nil {
				return c.fail(err)
			}
		}
	}
	var watched []string
	for _, paths := range checkouts {
		watched = append(watched, paths...)
	}
	c.writeRoots(ctx, s, watched)
	if err := c.live(liveRun{Repos: repos, Interval: interval, Store: s, Config: cfg, DataDir: filepath.Dir(dbPath), Watched: watched,
		NoColor: c.noColor()}); err != nil {
		fmt.Fprintln(c.stderr, "repolens:", err)
		return 1
	}
	return 0
}

func runFixture(r fixtureRun) error {
	sc := r.Scenario
	cfg := ui.Config{State: sc.State, Script: sc.Script, Now: sc.Now, Speed: r.Speed, Name: sc.Name, NoColor: r.NoColor}
	if r.Demo {
		cfg.Name, cfg.Source = "", demoHeader
	}
	_, err := tea.NewProgram(ui.New(cfg)).Run()
	return err
}

// version is printed by --version and recorded with each monitor run. Release
// builds set it with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

// maintainEvery is how often a live session applies retention and the
// snapshot budget.
const maintainEvery = time.Hour

// watchOptions turns the watch config into collector options. LoadConfig
// has validated the rescan duration; 0 means the default.
func watchOptions(w snapshot.WatchConfig) gitsrc.WatchOptions {
	rescan, _ := time.ParseDuration(w.Rescan)
	return gitsrc.WatchOptions{Enabled: w.Enabled, Rescan: rescan, MaxWatches: w.MaxWatches}
}

func runLive(r liveRun) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := newOutbox()
	j, err := r.Store.StartJournal(ctx, store.JournalOptions{PID: os.Getpid(), Version: version,
		BudgetBytes: r.Config.Snapshots.BudgetBytes, Notify: func(t string) { out.send(ctx, model.Notice{Text: t}) }})
	if err != nil {
		return err
	}
	defer j.Close(context.Background())
	notice := func(t string) { out.send(ctx, model.Notice{Text: t}) }
	attrib := newAttributor(r.Store, agent.SpoolIn(r.DataDir), func(msg any) { out.send(ctx, msg) })
	roots := newRootsRefresher(r.Store, r.Watched, notice)
	attrib.onPoll = roots.retry
	rootsFile := filepath.Join(filepath.Dir(r.Store.Path()), agent.RootsFile)
	attrib.roots = func() (agent.Roots, bool) {
		rs, err := agent.LoadRoots(rootsFile)
		return rs, err == nil
	}
	var agents sync.WaitGroup
	agents.Add(1)
	go func() {
		defer agents.Done()
		attrib.run(ctx)
	}()
	defer func() { cancel(); agents.Wait() }()
	journal := newAttribJournal(j, attrib.observe, roots.enrolled)
	c := gitsrc.NewWith(r.Repos, r.Interval, func(ctx context.Context, msg any) { out.send(ctx, msg) },
		gitsrc.Options{Journal: journal, Snapshots: r.Config, Watch: watchOptions(r.Config.Watch), TempDir: r.DataDir,
			Allow: func(path string) error {
				return dataDirOutside(filepath.Join(r.DataDir, "x"), map[string][]string{"": {path}})
			}})
	var dirs []string
	for _, repo := range r.Repos {
		dirs = append(dirs, repo.CommonDir)
	}
	// History first: the first poll records what it sees, which must not
	// come back as restored events too.
	loaded, err := r.Store.LoadState(ctx, store.LoadOptions{Window: restoreWindow, MaxActivities: restoreMax, CommonDirs: dirs})
	if err != nil {
		return err
	}
	updates, err := c.Initial(ctx)
	if err != nil {
		return err
	}
	st := restoredState(ctx, loaded, updates, journal)
	var writes sync.WaitGroup
	defer writes.Wait()
	record := func(what string, fn func(context.Context) error) {
		writes.Add(1)
		go func() {
			defer writes.Done()
			if err := fn(context.Background()); err != nil {
				out.send(ctx, model.Notice{Text: what + " not saved: " + err.Error()})
			}
		}()
	}
	onReviewed := func(id string) {
		record("review", func(ctx context.Context) error { return r.Store.SetReviewed(ctx, id) })
	}
	onSeen := func(wt, sha string) {
		record("seen commit", func(ctx context.Context) error { return r.Store.MarkCommitSeen(ctx, wt, sha) })
	}
	source := fmt.Sprintf("live: %d repo", len(r.Repos))
	if len(r.Repos) != 1 {
		source += "s"
	}
	m := ui.New(ui.Config{State: st, Now: time.Now(), Live: true, LoadDiff: c.LoadDiff, Source: source, Interval: r.Interval,
		OnReviewed: onReviewed, OnCommitSeen: onSeen, NoColor: r.NoColor})
	p := tea.NewProgram(m)
	out.attach(p)
	c.Start(ctx)
	var maint sync.WaitGroup
	maint.Add(1)
	go func() {
		defer maint.Done()
		maintainLoop(ctx, r.Store, r.Config, out)
	}()
	_, err = p.Run()
	cancel() // Send no longer blocks once the program is done; stop polling first
	c.Close()
	maint.Wait()
	agents.Wait()
	out.close()
	return err
}

// What a live session restores from history.
const (
	restoreWindow = 14 * 24 * time.Hour
	restoreMax    = 1000 // activities per worktree
)

// restoredState builds the starting state: restored history of the
// worktrees the first poll found (others are gone: retired), their review
// pointers, then the first poll's updates.
func restoredState(ctx context.Context, loaded store.Loaded, updates []model.Update, j gitsrc.Journal) *model.State {
	st := model.NewState()
	live, livePath := map[string]bool{}, map[string]bool{}
	for _, u := range updates {
		live[u.Worktree.ID] = true
		livePath[u.Worktree.Path] = true
	}
	for _, u := range loaded.Updates {
		switch {
		case live[u.Worktree.ID]:
			st.ApplyUpdate(u)
		case livePath[u.Worktree.Path]:
			// The checkout is there but monitored under another ID (its
			// enrollment failed): its generation is not gone.
		default:
			j.Retire(ctx, u.Worktree.ID)
		}
	}
	for _, rv := range loaded.Reviews {
		if live[rv.Worktree] {
			st.RestoreReview(rv.Worktree, rv.Path, rv.Version)
		}
	}
	for _, u := range updates {
		st.ApplyUpdate(u)
	}
	return st
}

// maintainLoop applies retention and the snapshot budget every
// maintainEvery until ctx ends; problems become notices.
func maintainLoop(ctx context.Context, s *store.Store, cfg snapshot.Config, out *outbox) {
	tick := time.NewTicker(maintainEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if _, err := s.Retention(ctx, s.Now(), cfg.RetentionDays); err != nil && ctx.Err() == nil {
			out.send(ctx, model.Notice{Text: "retention: " + err.Error()})
		}
		res, err := s.EnforceBudget(ctx, cfg.Snapshots.BudgetBytes)
		switch {
		case err != nil && ctx.Err() == nil:
			out.send(ctx, model.Notice{Text: "snapshot budget: " + err.Error()})
		case err == nil && res.LatestEvicted:
			out.send(ctx, model.Notice{Text: "snapshot budget reached: some latest versions lost their stored content"})
		}
	}
}

// outbox delivers messages to the program once it exists; earlier ones
// wait for it. One dispatcher goroutine hands them to the program in
// order; a sender waits for it only as long as its context lasts, so a
// cancelled worktree loop never blocks on a program that is not reading.
type outbox struct {
	mu       sync.Mutex
	pending  []any // sent before attach
	attached bool
	ch       chan any
	quit     chan struct{}
	wg       sync.WaitGroup
	once     sync.Once
}

// program is what the outbox needs of a tea.Program.
type program interface{ Send(tea.Msg) }

func newOutbox() *outbox { return &outbox{ch: make(chan any), quit: make(chan struct{})} }

// attach starts delivering to p: first what was sent before, then the rest.
func (o *outbox) attach(p program) {
	o.mu.Lock()
	pending := o.pending
	o.pending = nil
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		for _, m := range pending {
			p.Send(m)
		}
		for {
			select {
			case <-o.quit:
				return
			case m := <-o.ch:
				p.Send(m) // returns once the program took it or has exited
			}
		}
	}()
	o.pending = nil
	o.attached = true
	o.mu.Unlock()
}

// send delivers msg, or queues it until attach; it gives up when ctx ends
// or the outbox is closed.
func (o *outbox) send(ctx context.Context, msg any) {
	o.mu.Lock()
	if !o.attached {
		o.pending = append(o.pending, msg)
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()
	select {
	case o.ch <- msg:
	case <-ctx.Done():
	case <-o.quit:
	}
}

// close stops delivery and waits for the dispatcher (the program must have
// exited, or be reading, for an in-flight Send to return).
func (o *outbox) close() {
	o.once.Do(func() { close(o.quit) })
	o.wg.Wait()
}
