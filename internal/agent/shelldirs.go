package agent

import (
	"path/filepath"
	"slices"
	"strings"
)

// Directories a shell command works in, read from the raw command before
// it is redacted or cut for its summary. A session started in one checkout
// that `cd`s into another (or creates one with `git worktree add`) changes
// files there with shell commands only: these directories tie its turns to
// that checkout (observed during the turn, never reported).

// WorktreeAdd is the checkout a `git worktree add` command creates: Path,
// and From, the directory git ran in (the repository it belongs to).
type WorktreeAdd struct {
	Path string `json:"path"`
	From string `json:"from"`
}

// maxDirs bounds the directories kept of one command.
const maxDirs = 16

// Bounds of a shell directory: a deeper or longer one is dropped (and the
// command's later relative paths with it), so resolving it stays cheap.
const (
	maxDirBytes = 1024
	maxDirDepth = 64
)

// DirInBounds reports a shell directory short enough to resolve: at most
// maxDirBytes long and maxDirDepth components deep.
func DirInBounds(p string) bool {
	return len(p) <= maxDirBytes && strings.Count(filepath.ToSlash(p), "/") <= maxDirDepth
}

// ShellDirs reads the directories cmd works in: `cd` / `pushd` targets and
// `git -C` directories (dirs), and the checkouts `git worktree add`
// creates (adds). It reads the commands walkShell yields (wrappers and
// `bash -c` payloads followed, heredoc bodies skipped). Relative paths are
// resolved against cwd as the command moves through it; targets the shell
// would expand ($VAR, ~, globs, command substitution) are skipped, and
// after a cd to one the directory is unknown until an absolute one.
func ShellDirs(cmd, cwd string) (dirs []string, adds []WorktreeAdd) {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return nil, nil
	}
	room := func() bool { return len(dirs)+len(adds) < maxDirs }
	addDir := func(d string) {
		if room() && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	walkShell(cmd, cwd, func(c shellCmd) {
		switch {
		case c.cd != "":
			addDir(c.cd)
		case filepath.Base(c.words[0]) == "git":
			dir, add := gitDirs(c.dir, c.words[1:])
			if dir == "" {
				return
			}
			if dir != c.dir {
				addDir(dir)
			}
			if add != "" && room() {
				adds = append(adds, WorktreeAdd{Path: add, From: dir})
			}
		}
	})
	return dirs, adds
}

// gitDirs reads a git command's arguments: the directory it runs in (its
// -C options applied to cur; "" when unknown) and, for `worktree add`,
// the checkout it creates ("" when it cannot be resolved).
func gitDirs(cur string, args []string) (dir, add string) {
	dir, _, i := gitGlobals(cur, args)
	if dir == "" || i+1 >= len(args) || args[i] != "worktree" || args[i+1] != "add" {
		return dir, ""
	}
	valued := gitValued["worktree"]
	for j := i + 2; j < len(args); j++ {
		a := args[j]
		switch {
		case a == "--":
			if j+1 < len(args) {
				p, _ := resolveWord(dir, args[j+1])
				return dir, p
			}
			return dir, ""
		case valued[a]:
			j++
		case strings.HasPrefix(a, "-"):
		default:
			p, _ := resolveWord(dir, a)
			return dir, p
		}
	}
	return dir, ""
}

// resolveWord is a path word as an absolute, clean path from cur (""
// when unknown: only an absolute word resolves); false for a word the
// shell would expand, an option, or a path out of bounds (DirInBounds).
func resolveWord(cur, w string) (string, bool) {
	if w == "" || w == "-" || strings.HasPrefix(w, "-") || strings.HasPrefix(w, "~") || strings.ContainsAny(w, "$`*?[{") {
		return "", false
	}
	if !filepath.IsAbs(w) {
		if cur == "" {
			return "", false
		}
		w = filepath.Join(cur, w)
	}
	if w = filepath.Clean(w); !DirInBounds(w) {
		return "", false
	}
	return w, true
}
