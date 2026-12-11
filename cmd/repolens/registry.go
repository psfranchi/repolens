package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/snapshot"
	"github.com/psfranchi/repolens/internal/store"
)

// dbPath resolves the history database: --db, else
// $REPOLENS_DATA_DIR/repolens.db, else $XDG_DATA_HOME/repolens/repolens.db,
// else ~/.local/share/repolens/repolens.db.
func (c cli) dbPath(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	if d := c.env("REPOLENS_DATA_DIR"); d != "" {
		return filepath.Abs(filepath.Join(d, "repolens.db"))
	}
	if d := c.env("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "repolens", "repolens.db"), nil
	}
	home := c.env("HOME")
	if home == "" {
		return "", errors.New("cannot locate the data dir: set HOME, XDG_DATA_HOME or REPOLENS_DATA_DIR, or pass --db")
	}
	return filepath.Join(home, ".local", "share", "repolens", "repolens.db"), nil
}

// configPath is the user config: $XDG_CONFIG_HOME/repolens/config.json,
// else ~/.config/repolens/config.json ("" when neither can be located, which
// means defaults). It is never read from a monitored repository.
func (c cli) configPath() string {
	if d := c.env("XDG_CONFIG_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "repolens", "config.json")
	}
	if home := c.env("HOME"); home != "" {
		return filepath.Join(home, ".config", "repolens", "config.json")
	}
	return ""
}

// loadConfig reads the user config, defaults when it does not exist.
func (c cli) loadConfig() (snapshot.Config, error) {
	path := c.configPath()
	cfg, err := snapshot.LoadConfig(path) // "" does not exist either: defaults
	if err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// maintain applies retention and the snapshot budget at monitor startup;
// failures only warn, history keeps being recorded.
func (c cli) maintain(ctx context.Context, s *store.Store, cfg snapshot.Config) {
	if _, err := s.Retention(ctx, s.Now(), cfg.RetentionDays); err != nil {
		fmt.Fprintln(c.stderr, "repolens: retention:", err)
	}
	res, err := s.EnforceBudget(ctx, cfg.Snapshots.BudgetBytes)
	if err != nil {
		fmt.Fprintln(c.stderr, "repolens: snapshot budget:", err)
	} else if res.LatestEvicted {
		fmt.Fprintln(c.stderr, "repolens: snapshot budget reached: some latest versions lost their stored content (raise snapshots.budget_bytes)")
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func ensureDataDir(dbPath string) error {
	return os.MkdirAll(filepath.Dir(dbPath), 0o700)
}

// checkoutsOf lists each repository's checkout paths by common dir, main
// checkout first.
func checkoutsOf(ctx context.Context, repos []gitsrc.Repo) (map[string][]string, error) {
	out := map[string][]string{}
	for _, r := range repos {
		ws, err := r.Worktrees(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", r.Name, err)
		}
		for _, w := range ws {
			out[r.CommonDir] = append(out[r.CommonDir], w.Path)
		}
		if len(out[r.CommonDir]) == 0 {
			out[r.CommonDir] = []string{r.Dir}
		}
	}
	return out, nil
}

// dataDirOutside refuses a data dir inside a monitored checkout: the
// database would show up as untracked changes and could be committed.
func dataDirOutside(dbPath string, checkouts map[string][]string) error {
	dir := resolve(filepath.Dir(dbPath))
	for _, paths := range checkouts {
		for _, p := range paths {
			if within(resolve(p), dir) || sameOrBelow(dir, p) {
				return fmt.Errorf("data dir %s is inside monitored checkout %s; pass --db or set REPOLENS_DATA_DIR to keep history outside repositories", filepath.Dir(dbPath), p)
			}
		}
	}
	return nil
}

// sameOrBelow reports whether dir is root or below it by file identity
// (device and inode), walking up from dir: path strings miss it on
// case-insensitive filesystems.
func sameOrBelow(dir, root string) bool {
	rfi, err := os.Stat(root)
	if err != nil {
		return false
	}
	for d := dir; ; {
		if fi, err := os.Stat(d); err == nil && os.SameFile(fi, rfi) {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

// resolve follows symlinks in the longest existing prefix of path.
func resolve(path string) string {
	path = filepath.Clean(path)
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), filepath.Base(path))
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// subFlags parses a subcommand's flags; every subcommand takes --db.
func (c cli) subFlags(name, usage string, db string, args []string, more func(*flag.FlagSet)) (*flag.FlagSet, string, int, bool) {
	fs := flag.NewFlagSet("repolens "+name, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: repolens %s %s\n\n", name, usage)
		fs.PrintDefaults()
	}
	dbFlag := fs.String("db", db, "history database file")
	if more != nil {
		more(fs)
	}
	if err := fs.Parse(args); err != nil {
		return nil, "", parseStatus(err), false
	}
	path, err := c.dbPath(*dbFlag)
	if err != nil {
		return nil, "", c.fail(err), false
	}
	return fs, path, 0, true
}

// add registers repositories for a bare `repolens` to monitor.
func (c cli) add(db string, args []string) int {
	var text bool
	fs, dbPath, code, ok := c.subFlags("add", "[--db file] [--agent-text] <path>...", db, args, func(fs *flag.FlagSet) {
		fs.BoolVar(&text, "agent-text", false, "also store agent prompt/response text for these repositories (repolens agent-text)")
	})
	if !ok {
		return code
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	ctx := context.Background()
	repos, err := gitsrc.Discover(ctx, fs.Args())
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
	s, err := store.Open(dbPath, store.Options{})
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()
	for _, r := range repos {
		top := checkouts[r.CommonDir][0]
		id, err := s.UpsertRepo(ctx, r.CommonDir, r.Name, top, true)
		if err != nil {
			return c.fail(err)
		}
		if text {
			if err := s.SetAgentText(ctx, id, true); err != nil {
				return c.fail(err)
			}
		}
		fmt.Fprintf(c.stdout, "added %s (%s)\n", r.Name, top)
	}
	if text {
		fmt.Fprintln(c.stdout, agentTextOn)
	}
	c.writeRoots(ctx, s, nil)
	return 0
}

const (
	agentTextOn  = "agent text on: prompts and final responses of agent turns are stored (redacted, at most 4 KiB each)"
	agentTextOff = "agent text off: new turns keep metadata only; text already stored stays until purged (repolens purge)"
)

// agentText turns stored prompt/response text on or off for a repository.
func (c cli) agentText(db string, args []string) int {
	fs, dbPath, code, ok := c.subFlags("agent-text", "[--db file] <path|name> on|off", db, args, nil)
	if !ok {
		return code
	}
	if fs.NArg() != 2 || (fs.Arg(1) != "on" && fs.Arg(1) != "off") {
		fs.Usage()
		return 2
	}
	if !exists(dbPath) {
		return c.fail(fmt.Errorf("no repositories registered in %s", dbPath))
	}
	ctx := context.Background()
	s, err := store.Open(dbPath, store.Options{})
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()
	r, err := findRepo(ctx, s, fs.Arg(0), false)
	if err != nil {
		return c.fail(err)
	}
	on := fs.Arg(1) == "on"
	if err := s.SetAgentText(ctx, r.ID, on); err != nil {
		return c.fail(err)
	}
	c.writeRoots(ctx, s, nil)
	msg := agentTextOff
	if on {
		msg = agentTextOn
	}
	fmt.Fprintf(c.stdout, "%s: %s\n", r.Name, msg)
	return 0
}

// remove unregisters a repository named by a path inside it or its name.
// History stays until purged; with --purge it is deleted along with the
// registry row (a dry run unless --yes).
func (c cli) remove(db string, args []string) int {
	var purge, yes bool
	fs, dbPath, code, ok := c.subFlags("remove", "[--db file] [--purge [--yes]] <path|name>", db, args, func(fs *flag.FlagSet) {
		fs.BoolVar(&purge, "purge", false, "also delete its stored history")
		fs.BoolVar(&yes, "yes", false, "with --purge: apply (default: show what would be deleted)")
	})
	if !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	if yes && !purge {
		return c.fail(errors.New("remove: --yes applies to --purge only"))
	}
	if !exists(dbPath) {
		return c.fail(fmt.Errorf("no repositories registered in %s", dbPath))
	}
	if purge {
		lock, err := c.purgeLock(dbPath)
		if err != nil {
			return c.fail(err)
		}
		defer lock.Release()
	}
	ctx := context.Background()
	s, err := store.Open(dbPath, store.Options{Locked: purge})
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()
	r, err := findRepo(ctx, s, fs.Arg(0), !purge)
	if err != nil {
		return c.fail(err)
	}
	if purge {
		code := c.applyPurge(ctx, s, store.PurgeScope{RepoID: r.ID, Registry: true}, yes)
		if yes && code == 0 {
			c.writeRoots(ctx, s, nil)
		}
		return code
	}
	if err := s.Unregister(ctx, r.ID); err != nil {
		return c.fail(err)
	}
	c.writeRoots(ctx, s, nil)
	fmt.Fprintf(c.stdout, "removed %s (%s); history kept (repolens purge to delete it)\n", r.Name, r.Toplevel)
	return 0
}

// findRepo finds the recorded repository named by target: a path inside
// it, or its name. registeredOnly skips repositories not registered.
func findRepo(ctx context.Context, s *store.Store, target string, registeredOnly bool) (store.Repo, error) {
	repos, err := s.Repos(ctx)
	if err != nil {
		return store.Repo{}, err
	}
	match := func(r store.Repo) bool { return r.Name == target }
	if exists(target) {
		found, err := gitsrc.Discover(ctx, []string{target})
		if err != nil {
			return store.Repo{}, err
		}
		match = func(r store.Repo) bool { return r.CommonDir == found[0].CommonDir }
	}
	for _, r := range repos {
		if (r.Registered || !registeredOnly) && match(r) {
			return r, nil
		}
	}
	if registeredOnly {
		return store.Repo{}, fmt.Errorf("no registered repository matches %q (repolens list)", target)
	}
	return store.Repo{}, fmt.Errorf("no recorded repository matches %q", target)
}

// list prints the registered repositories and where history is stored.
func (c cli) list(db string, args []string) int {
	fs, dbPath, code, ok := c.subFlags("list", "[--db file]", db, args, nil)
	if !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	if !exists(dbPath) {
		fmt.Fprintln(c.stdout, "no repositories registered (repolens add <path>)")
		return 0
	}
	s, err := store.Open(dbPath, store.Options{})
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()
	repos, err := s.Repos(context.Background())
	if err != nil {
		return c.fail(err)
	}
	tw := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	n := 0
	for _, r := range repos {
		if !r.Registered {
			continue
		}
		if n == 0 {
			fmt.Fprintln(tw, "NAME\tPATH\tWORKTREES\tLAST SEEN")
		}
		n++
		last := "not yet scanned"
		if !r.LastSeen.IsZero() {
			last = r.LastSeen.Local().Format(time.DateTime[:16])
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", r.Name, r.Toplevel, r.Worktrees, last)
	}
	tw.Flush()
	if n == 0 {
		fmt.Fprintln(c.stdout, "no repositories registered (repolens add <path>)")
	}
	fmt.Fprintf(c.stdout, "database: %s (%s)\n", s.Path(), humanBytes(s.Size()))
	return 0
}

// purge deletes stored history: a dry-run summary unless --yes. It holds
// the monitor lock while it works, so it refuses while a monitor runs.
func (c cli) purge(db string, args []string) int {
	var olderThan, repo string
	var snapshotsOnly, all, registry, yes bool
	fs, dbPath, code, ok := c.subFlags("purge", "[--db file] (--all | --older-than D | --repo <path|name>) [--snapshots-only] [--include-registry] [--yes]", db, args, func(fs *flag.FlagSet) {
		fs.StringVar(&olderThan, "older-than", "", "only history older than this age (e.g. 30d, 12h)")
		fs.StringVar(&repo, "repo", "", "only this repository (path inside it, or its name)")
		fs.BoolVar(&snapshotsOnly, "snapshots-only", false, "evict content snapshots, keep the history rows")
		fs.BoolVar(&all, "all", false, "all history of every repository, and agent events still queued in the spool")
		fs.BoolVar(&registry, "include-registry", false, "with --all or --repo: also forget the repositories")
		fs.BoolVar(&yes, "yes", false, "apply (default: show what would be deleted)")
	})
	if !ok {
		return code
	}
	switch {
	case fs.NArg() != 0:
		fs.Usage()
		return 2
	case all && (olderThan != "" || repo != ""):
		return c.fail(errors.New("purge: --all does not combine with --older-than or --repo"))
	case !all && olderThan == "" && repo == "":
		return c.fail(errors.New("purge: say what to delete: --all, --older-than D or --repo <path|name>"))
	case registry && (olderThan != "" || snapshotsOnly):
		return c.fail(errors.New("purge: --include-registry needs the whole history (no --older-than or --snapshots-only)"))
	}
	scope := store.PurgeScope{SnapshotsOnly: snapshotsOnly, Registry: registry}
	if olderThan != "" {
		age, err := parseAge(olderThan)
		if err != nil {
			return c.fail(fmt.Errorf("--older-than: %w", err))
		}
		scope.Before = time.Now().Add(-age)
	}
	if !exists(dbPath) {
		fmt.Fprintf(c.stdout, "nothing to purge: no database at %s\n", dbPath)
		return 0
	}
	lock, err := c.purgeLock(dbPath)
	if err != nil {
		return c.fail(err)
	}
	defer lock.Release()
	ctx := context.Background()
	s, err := store.Open(dbPath, store.Options{Locked: true})
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()
	if repo != "" {
		r, err := findRepo(ctx, s, repo, false)
		if err != nil {
			return c.fail(err)
		}
		scope.RepoID = r.ID
	}
	code = c.applyPurge(ctx, s, scope, yes)
	if code == 0 && all && !snapshotsOnly {
		code = c.purgeSpool(filepath.Dir(dbPath), yes)
	}
	if yes && registry && code == 0 {
		c.writeRoots(ctx, s, nil)
	}
	return code
}

// purgeSpool deletes (counts, without apply) the agent events queued in
// the spool, its drain files and quarantine: purge --all must not leave
// text to be stored at the next monitor start. The caller holds the
// monitor lock; hooks may keep appending (see agent.Spool.Purge).
func (c cli) purgeSpool(dataDir string, apply bool) int {
	st, err := agent.SpoolIn(dataDir).Purge(time.Now(), apply)
	if err != nil {
		return c.fail(fmt.Errorf("queued agent events: %w", err))
	}
	if st.Files == 0 {
		return 0
	}
	verb := "would delete"
	if apply {
		verb = "deleted"
	}
	fmt.Fprintf(c.stdout, "%s queued agent events: %d events in %d spool files\n", verb, st.Records, st.Files)
	return 0
}

// purgeLock takes the monitor lock for a purge: no monitor may write while
// history is deleted.
func (c cli) purgeLock(dbPath string) (*store.Lock, error) {
	lock, err := store.AcquireLock(dbPath)
	var le *store.LockedError
	if errors.As(err, &le) {
		return nil, fmt.Errorf("database in use by a running monitor (pid %d); quit it first", le.PID)
	}
	return lock, err
}

// applyPurge prints what the purge deletes; with apply it deletes it and
// compacts the database so the bytes leave the files.
func (c cli) applyPurge(ctx context.Context, s *store.Store, scope store.PurgeScope, apply bool) int {
	sizeBefore := s.Size()
	sum, err := s.Purge(ctx, scope, apply)
	if err != nil {
		return c.fail(err)
	}
	verb := "would delete"
	if apply {
		verb = "deleted"
	}
	parts := []string{}
	for _, p := range []struct {
		n    int64
		what string
	}{
		{sum.Repos, "repositories"}, {sum.Worktrees, "worktrees"}, {sum.Observations, "activities"},
		{sum.Versions, "file versions"}, {sum.Commits, "commits"},
		{sum.Sessions, "agent sessions"}, {sum.Turns, "agent turns"}, {sum.AgentEvents, "agent events"},
		{sum.Evicted, "evicted snapshots"},
		{sum.Backups, "migration backups"},
	} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
		}
	}
	parts = append(parts, fmt.Sprintf("%d snapshot blobs (%s)", sum.Blobs, humanBytes(sum.BlobBytes)))
	fmt.Fprintf(c.stdout, "%s: %s\n", verb, strings.Join(parts, ", "))
	if !apply {
		fmt.Fprintln(c.stdout, "dry run: nothing changed; rerun with --yes to apply")
		return 0
	}
	if err := s.Compact(ctx); err != nil {
		return c.fail(fmt.Errorf("history deleted but not compacted: %w", err))
	}
	fmt.Fprintf(c.stdout, "database: %s (%s → %s)\n", s.Path(), humanBytes(sizeBefore), humanBytes(s.Size()))
	return 0
}

// parseAge reads an age: whole days as "30d", or a Go duration ("12h").
func parseAge(s string) (time.Duration, error) {
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("invalid age %q", s)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("invalid age %q (use e.g. 30d or 12h)", s)
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("age must be > 0, got %q", s)
	}
	return d, nil
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
