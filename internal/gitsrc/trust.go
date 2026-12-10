package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Trust boundary: the configuration of a monitored checkout (its local and
// per-worktree config, and anything they include) is untrusted. Git can run
// programs named there (fsmonitor hooks, clean/smudge filters, diff drivers,
// signature checks), so every call disables what it can globally (baseConfig)
// and the drivers a checkout names are blanked per call (guard). Global and
// system config belong to the user and are trusted.

// baseConfig is passed to every git call.
var baseConfig = []string{
	"-c", "color.ui=never",
	"-c", "core.quotepath=off",
	"-c", "core.fsmonitor=false",
	"-c", "core.pager=cat",
	"-c", "log.showSignature=false",
	// Submodule diffs and summaries would run git inside the submodule,
	// under its own config, which no guard has read.
	"-c", "diff.submodule=short",
	"-c", "status.submoduleSummary=false",
}

// guard neutralises the program-running drivers a checkout's own config
// defines. It is read again before every poll and every diff: config can
// change or become active at any time (an includeIf for a branch the
// checkout switches to, an include target created later, a rewrite that
// keeps size and mtime), and no file metadata reliably says so.
type guard struct {
	args     []string // extra -c arguments for every call in the checkout
	disabled bool     // some helper was neutralised: status may differ from plain git
}

// untrustedScope reports whether a --show-scope value names checkout config.
func untrustedScope(scope string) bool { return scope == "local" || scope == "worktree" }

// readGuard reads the checkout's config without running anything (listing
// config never invokes helpers) and builds its guard.
func readGuard(ctx context.Context, dir string) (*guard, error) {
	out, truncated, err := git(ctx, dir, nil, 4<<20, "config", "--list", "--show-scope", "--show-origin", "-z")
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, errors.New("config over 4 MB")
	}
	g := &guard{}
	filters, diffs, lfs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		scope, kv := fields[i], fields[i+2] // fields[i+1] is the origin
		if !untrustedScope(scope) {
			continue
		}
		key, val, _ := strings.Cut(kv, "\n")
		section, rest, _ := strings.Cut(key, ".")
		sub, name := "", rest
		if j := strings.LastIndex(rest, "."); j >= 0 {
			sub, name = rest[:j], rest[j+1:]
		}
		switch {
		case section == "filter" && sub != "" && (name == "clean" || name == "smudge" || name == "process"):
			filters[sub] = true
		case section == "diff" && sub != "" && (name == "command" || name == "textconv"):
			diffs[sub] = true
		case isLFSProgram(section, sub, name):
			lfs[key] = true
		case key == "diff.external", key == "core.fsmonitor" && !isFalse(val):
			g.disabled = true // overridden by --no-ext-diff and baseConfig
		}
	}
	for _, n := range sorted(filters) {
		if strings.ContainsAny(n, "=\n") {
			return nil, fmt.Errorf("refusing filter name %q: it cannot be neutralised", n)
		}
		g.args = append(g.args, "-c", "filter."+n+".clean=", "-c", "filter."+n+".smudge=",
			"-c", "filter."+n+".process=", "-c", "filter."+n+".required=false")
	}
	for _, n := range sorted(diffs) {
		if strings.ContainsAny(n, "=\n") {
			return nil, fmt.Errorf("refusing diff driver name %q: it cannot be neutralised", n)
		}
		// An empty command fails closed: a call missing --no-ext-diff or
		// --no-textconv errors instead of running anything.
		g.args = append(g.args, "-c", "diff."+n+".command=", "-c", "diff."+n+".textconv=")
	}
	for _, k := range sorted(lfs) {
		if strings.ContainsAny(k, "=\n") {
			return nil, fmt.Errorf("refusing key %q: it cannot be neutralised", k)
		}
		g.args = append(g.args, "-c", k+"=")
	}
	g.disabled = g.disabled || len(filters)+len(diffs)+len(lfs) > 0
	return g, nil
}

// isLFSProgram reports whether a config key names a program git-lfs runs
// (when a trusted, global lfs filter is invoked on the checkout's files):
// lfs.extension.<name>.clean/smudge and lfs.customtransfer.<name>.path.
func isLFSProgram(section, sub, name string) bool {
	if section != "lfs" {
		return false
	}
	switch {
	case strings.HasPrefix(sub, "extension."):
		return name == "clean" || name == "smudge"
	case strings.HasPrefix(sub, "customtransfer."):
		return name == "path"
	}
	return false
}

func isFalse(v string) bool {
	switch strings.ToLower(v) {
	case "false", "no", "off", "0":
		return true
	}
	return false
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
