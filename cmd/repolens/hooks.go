package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/hookcfg"
	"github.com/psfranchi/repolens/internal/store"
)

// `repolens hooks install|remove|status` manages the RepoLens entries in
// Claude Code and Codex hook configs. Entries are appended at the end of
// each event's list; everything else in the file is kept as written. A
// changed file is backed up to <file>.repolens.bak first.

const hooksUsage = "(install|remove|status) [--client claude|codex] [--user|--project] [--dry-run] [--db file]"

// hookTarget is one hook config file.
type hookTarget struct {
	client  hookcfg.Client
	scope   string // "user" or "project"
	file    string
	project string // project scope: the checkout
}

func (c cli) hooks(db string, args []string) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(c.stderr, "usage: repolens hooks %s\n", hooksUsage)
		return 2
	}
	action := args[0]
	var client string
	var user, project, dry bool
	fset, dbPath, code, ok := c.subFlags("hooks "+action, hooksUsage[strings.Index(hooksUsage, " ")+1:], db, args[1:], func(fs *flag.FlagSet) {
		fs.StringVar(&client, "client", "", "claude or codex (status: both when omitted)")
		fs.BoolVar(&user, "user", false, "the user's config (default): ~/.claude/settings.json, $CODEX_HOME/hooks.json or ~/.codex/hooks.json")
		fs.BoolVar(&project, "project", false, "this checkout's config: .claude/settings.local.json or .codex/hooks.json")
		fs.BoolVar(&dry, "dry-run", false, "install/remove: show what would change, write nothing")
	})
	if !ok {
		return code
	}
	if fset.NArg() != 0 || (user && project) {
		fset.Usage()
		return 2
	}
	var clients []hookcfg.Client
	switch client {
	case "claude", "codex":
		clients = []hookcfg.Client{hookcfg.Client(client)}
	case "":
		if action != "status" {
			return c.fail(errors.New("hooks " + action + ": --client claude or --client codex is required"))
		}
		clients = []hookcfg.Client{hookcfg.Claude, hookcfg.Codex}
	default:
		return c.fail(fmt.Errorf("hooks: unknown --client %q (claude or codex)", client))
	}
	dbArg := ""
	fset.Visit(func(f *flag.Flag) {
		if f.Name == "db" {
			dbArg = dbPath
		}
	})
	if db != "" {
		dbArg = dbPath
	}
	scopes := []string{"user"}
	switch {
	case project:
		scopes = []string{"project"}
	case !user && action == "status":
		scopes = []string{"user", "project"}
	}
	var targets []hookTarget
	for _, cl := range clients {
		for _, sc := range scopes {
			t, err := c.hookTarget(cl, sc)
			if err != nil {
				if action == "status" && !project {
					continue // no checkout here: user scope only
				}
				return c.fail(err)
			}
			targets = append(targets, t)
		}
	}
	switch action {
	case "install", "remove":
		exe, err := ingestExecutable()
		if err != nil {
			return c.fail(err)
		}
		for _, t := range targets {
			if code := c.changeHooks(t, action, exe, dbArg, dry); code != 0 {
				return code
			}
		}
		return 0
	case "status":
		return c.hooksStatus(targets, dbPath)
	}
	return c.fail(fmt.Errorf("hooks: unknown action %q (install, remove or status)", action))
}

// hookTarget locates a client's config file in a scope.
func (c cli) hookTarget(client hookcfg.Client, scope string) (hookTarget, error) {
	t := hookTarget{client: client, scope: scope}
	if scope == "project" {
		top, err := checkoutTop(".")
		if err != nil {
			return t, fmt.Errorf("hooks --project: %w", err)
		}
		t.project = top
		if client == hookcfg.Claude {
			t.file = filepath.Join(top, ".claude", "settings.local.json")
		} else {
			t.file = filepath.Join(top, ".codex", "hooks.json")
		}
		return t, nil
	}
	home := c.env("HOME")
	switch {
	case client == hookcfg.Codex && filepath.IsAbs(c.env("CODEX_HOME")):
		t.file = filepath.Join(c.env("CODEX_HOME"), "hooks.json")
	case home == "":
		return t, errors.New("hooks: cannot locate the user config: HOME is not set")
	case client == hookcfg.Claude:
		t.file = filepath.Join(home, ".claude", "settings.json")
	default:
		t.file = filepath.Join(home, ".codex", "hooks.json")
	}
	return t, nil
}

// checkoutTop is the top of the git checkout containing dir.
func checkoutTop(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", errors.New("not inside a git checkout")
	}
	return filepath.Clean(strings.TrimSpace(string(out))), nil
}

// ingestExecutable is the binary hook entries run: this one.
func ingestExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("hooks: cannot locate the repolens binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

// changeHooks installs or removes RepoLens entries in one file.
func (c cli) changeHooks(t hookTarget, action, exe, db string, dry bool) int {
	old, mode, err := readConfig(t.file)
	if err != nil {
		return c.fail(err)
	}
	var next []byte
	var changed bool
	if action == "install" {
		next, changed, err = hookcfg.Merge(old, t.client, hookcfg.Entries(t.client, exe, db))
	} else {
		next, changed, err = hookcfg.Remove(old, t.client)
	}
	if err != nil {
		return c.fail(fmt.Errorf("%s: %w (file left unchanged)", t.file, err))
	}
	label := fmt.Sprintf("%s hooks (%s) in %s", t.client, t.scope, t.file)
	if !changed {
		if action == "install" {
			fmt.Fprintf(c.stdout, "%s: already installed\n", label)
		} else {
			fmt.Fprintf(c.stdout, "%s: none installed\n", label)
		}
		return 0
	}
	if action == "install" && t.client == hookcfg.Codex && t.scope == "project" && agenticBase(t.project) {
		fmt.Fprintf(c.stderr, "repolens: warning: %s is generated by scripts/agentic_sync.py from .agents/: the next sync may drop the RepoLens entries; prefer --user\n", t.file)
	}
	if dry {
		fmt.Fprintf(c.stdout, "%s: would %s (dry run, nothing written)\n", label, action)
		c.printHookDiff(old, next, t.client)
		return 0
	}
	backup := ""
	if old != nil {
		backup = t.file + ".repolens.bak"
		if err := writeFileAtomic(backup, old, mode); err != nil {
			return c.fail(fmt.Errorf("backup %s: %w", backup, err))
		}
	}
	if err := os.MkdirAll(filepath.Dir(t.file), 0o700); err != nil {
		return c.fail(err)
	}
	if err := writeFileAtomic(t.file, next, mode); err != nil {
		return c.fail(err)
	}
	verb := map[string]string{"install": "installed", "remove": "removed"}[action]
	fmt.Fprintf(c.stdout, "%s: %s\n", label, verb)
	c.printHookDiff(old, next, t.client)
	if backup != "" {
		fmt.Fprintf(c.stdout, "  backup: %s\n", backup)
	}
	if action == "install" {
		if strings.Contains(exe, string(filepath.Separator)+"go-build") {
			fmt.Fprintf(c.stderr, "repolens: warning: %s is a temporary `go run` binary; install a built repolens and run this again\n", exe)
		}
		switch {
		case t.client == hookcfg.Codex:
			fmt.Fprintln(c.stdout, "  Codex runs new or changed hooks only once trusted: start Codex, run /hooks and trust the RepoLens entries (codex exec cannot ask).")
		case t.scope == "project":
			fmt.Fprintln(c.stdout, "  .claude/settings.local.json is personal: keep it out of commits.")
		}
	}
	return 0
}

// agenticBase reports whether the checkout uses the agentic_base template,
// whose sync regenerates .codex/hooks.json.
func agenticBase(top string) bool {
	return exists(filepath.Join(top, "scripts", "agentic_sync.py")) || exists(filepath.Join(top, ".agents"))
}

// printHookDiff summarizes which events gain, change or lose RepoLens
// entries.
func (c cli) printHookDiff(old, next []byte, client hookcfg.Client) {
	before, _ := hookcfg.Status(old, client)
	after, _ := hookcfg.Status(next, client)
	was := map[string]hookcfg.EventStatus{}
	for _, e := range before.Events {
		was[e.Event] = e
	}
	seen := map[string]bool{}
	for _, e := range after.Events {
		seen[e.Event] = true
		b := was[e.Event]
		switch {
		case e.Present && !b.Present:
			fmt.Fprintf(c.stdout, "  + %s\n", e.Event)
		case e.Present && b.Command != e.Command:
			fmt.Fprintf(c.stdout, "  ~ %s (command updated)\n", e.Event)
		case !e.Present && b.Present:
			fmt.Fprintf(c.stdout, "  - %s\n", e.Event)
		}
	}
	for _, b := range before.Events {
		if b.Present && !seen[b.Event] {
			fmt.Fprintf(c.stdout, "  - %s\n", b.Event)
		}
	}
}

// readConfig reads a hook config: nil and mode 0600 when it does not exist.
func readConfig(file string) ([]byte, fs.FileMode, error) {
	fi, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", file)
	}
	data, err := os.ReadFile(file)
	return data, fi.Mode().Perm(), err
}

// writeFileAtomic replaces file with data (same directory temp file, then
// rename), with mode.
func writeFileAtomic(file string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after a successful rename: nothing to remove
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// hooksStatus reports installed entries per target, then what arrived.
func (c cli) hooksStatus(targets []hookTarget, dbPath string) int {
	for _, t := range targets {
		data, _, err := readConfig(t.file)
		fmt.Fprintf(c.stdout, "%s (%s): %s\n", t.client, t.scope, t.file)
		if err != nil {
			fmt.Fprintf(c.stdout, "  unreadable: %v\n", err)
			continue
		}
		if data == nil {
			fmt.Fprintln(c.stdout, "  not installed (no such file)")
			continue
		}
		rep, err := hookcfg.Status(data, t.client)
		if err != nil {
			fmt.Fprintf(c.stdout, "  unreadable: %v\n", err)
			continue
		}
		var present, missing []string
		command := ""
		for _, e := range rep.Events {
			if e.Present {
				present = append(present, e.Event)
				if command == "" {
					command = e.Command
				}
			} else {
				missing = append(missing, e.Event)
			}
		}
		if len(present) == 0 {
			fmt.Fprintln(c.stdout, "  not installed")
			continue
		}
		fmt.Fprintf(c.stdout, "  events: %d of %d installed", len(present), len(rep.Events))
		if len(missing) > 0 {
			fmt.Fprintf(c.stdout, " (missing: %s)", strings.Join(missing, ", "))
		}
		fmt.Fprintln(c.stdout)
		if bin := commandBinary(command); bin != "" {
			state := "ok"
			if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
				state = "MISSING: reinstall the hooks"
			}
			fmt.Fprintf(c.stdout, "  binary: %s (%s)\n", bin, state)
		}
		if t.client == hookcfg.Codex {
			c.codexTrust(t, data)
		}
	}
	c.agentHealth(dbPath)
	return 0
}

// codexTrust reports, best effort, how many RepoLens entries Codex has a
// trust record for. Only key presence is checked; hashes are never read
// out or printed.
func (c cli) codexTrust(t hookTarget, data []byte) {
	keys, err := hookcfg.CodexTrustKeys(t.file, data, t.client)
	if err != nil || len(keys) == 0 {
		return
	}
	dir := c.env("CODEX_HOME")
	if !filepath.IsAbs(dir) {
		if c.env("HOME") == "" {
			return
		}
		dir = filepath.Join(c.env("HOME"), ".codex")
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		fmt.Fprintln(c.stdout, "  trust: unknown (no Codex config.toml); run /hooks in Codex")
		return
	}
	n := 0
	for _, k := range keys {
		if bytes.Contains(cfg, []byte(`"`+k+`"`)) {
			n++
		}
	}
	hint := ""
	if n < len(keys) {
		hint = "; run /hooks in Codex to trust the rest"
	}
	fmt.Fprintf(c.stdout, "  trust: %d of %d entries reviewed (best effort; changed entries need a new review%s)\n", n, len(keys), hint)
}

// agentHealth prints the last event per ingest client and the spool state.
// The database is opened read-only; when it cannot be, that part is
// skipped.
func (c cli) agentHealth(dbPath string) {
	spool := agent.SpoolIn(filepath.Dir(dbPath))
	fmt.Fprintf(c.stdout, "spool: %s waiting, %d dropped\n", humanBytes(spool.Size()), spool.Drops())
	if !exists(dbPath) {
		fmt.Fprintln(c.stdout, "events: none recorded yet (no database)")
		return
	}
	s, err := store.OpenReadOnly(dbPath)
	if err != nil {
		fmt.Fprintf(c.stdout, "events: skipped (%v)\n", err)
		return
	}
	defer s.Close()
	health, err := s.AdapterHealth(context.Background())
	if err != nil {
		fmt.Fprintf(c.stdout, "events: skipped (%v)\n", err)
		return
	}
	byClient := map[string]store.AdapterHealth{}
	for _, h := range health {
		byClient[h.Client] = h
	}
	for _, client := range []string{"claude", "codex", "codex-exec"} {
		h, ok := byClient[client]
		last := "never"
		if ok && !h.LastEvent.IsZero() {
			last = humanAge(time.Since(h.LastEvent)) + " ago"
		}
		fmt.Fprintf(c.stdout, "events %s: last %s", client, last)
		if ok {
			fmt.Fprintf(c.stdout, " · %d recorded, %d unknown, %d duplicate", h.Events, h.Unknown, h.Duplicates)
		}
		fmt.Fprintln(c.stdout)
	}
	if h, ok := byClient["spool"]; ok && (h.Errors > 0 || h.LastError != "") {
		fmt.Fprintf(c.stdout, "drain problems: %d (last: %s)\n", h.Errors, h.LastError)
	}
	fmt.Fprintln(c.stdout, "(events are recorded while a monitor runs; the spool holds them until then)")
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// commandBinary is the program a hook command runs: its first word, shell
// single quotes undone.
func commandBinary(command string) string {
	command = strings.TrimSpace(command)
	if !strings.HasPrefix(command, "'") {
		word, _, _ := strings.Cut(command, " ")
		return word
	}
	var b strings.Builder
	for i := 1; i < len(command); i++ {
		if command[i] != '\'' {
			b.WriteByte(command[i])
			continue
		}
		if strings.HasPrefix(command[i:], `'\''`) {
			b.WriteByte('\'')
			i += 3
			continue
		}
		return b.String()
	}
	return ""
}
