package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/psfranchi/repolens/internal/gitsrc"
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
			if within(resolve(p), dir) {
				return fmt.Errorf("data dir %s is inside monitored checkout %s; pass --db or set REPOLENS_DATA_DIR to keep history outside repositories", filepath.Dir(dbPath), p)
			}
		}
	}
	return nil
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
	fs, dbPath, code, ok := c.subFlags("add", "[--db file] <path>...", db, args, nil)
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
		if _, err := s.UpsertRepo(ctx, r.CommonDir, r.Name, top, true); err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.stdout, "added %s (%s)\n", r.Name, top)
	}
	return 0
}

// remove unregisters a repository named by a path inside it or its name.
// History stays until purged.
func (c cli) remove(db string, args []string) int {
	var purge, yes bool
	fs, dbPath, code, ok := c.subFlags("remove", "[--db file] <path|name>", db, args, func(fs *flag.FlagSet) {
		fs.BoolVar(&purge, "purge", false, "also delete its stored history")
		fs.BoolVar(&yes, "yes", false, "with --purge: apply without asking")
	})
	if !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	if purge {
		return c.fail(errors.New("remove --purge: not implemented yet (M3 phase 8)"))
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
	repos, err := s.Repos(ctx)
	if err != nil {
		return c.fail(err)
	}
	target := fs.Arg(0)
	match := func(r store.Repo) bool { return r.Name == target }
	if exists(target) {
		found, err := gitsrc.Discover(ctx, []string{target})
		if err != nil {
			return c.fail(err)
		}
		match = func(r store.Repo) bool { return r.CommonDir == found[0].CommonDir }
	}
	for _, r := range repos {
		if r.Registered && match(r) {
			if err := s.Unregister(ctx, r.ID); err != nil {
				return c.fail(err)
			}
			fmt.Fprintf(c.stdout, "removed %s (%s); history kept (repolens purge to delete it)\n", r.Name, r.Toplevel)
			return 0
		}
	}
	return c.fail(fmt.Errorf("no registered repository matches %q (repolens list)", target))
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
		last := "never"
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

// purge will delete stored history (M3 phase 8). It already refuses while a
// monitor holds the database.
func (c cli) purge(db string, args []string) int {
	_, dbPath, code, ok := c.subFlags("purge", "[--db file]", db, args, nil)
	if !ok {
		return code
	}
	if pid, held, err := store.Held(dbPath); err != nil {
		return c.fail(err)
	} else if held {
		return c.fail(fmt.Errorf("database in use by a running monitor (pid %d); quit it first", pid))
	}
	return c.fail(errors.New("purge: not implemented yet (M3 phase 8)"))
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
