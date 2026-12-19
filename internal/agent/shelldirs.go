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
// creates (adds). Relative paths are resolved against cwd as the command
// moves through it; targets the shell would expand ($VAR, ~, globs,
// command substitution) are skipped. It reads at most scanLimit bytes,
// up to a heredoc.
func ShellDirs(cmd, cwd string) (dirs []string, adds []WorktreeAdd) {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return nil, nil
	}
	cur := filepath.Clean(cwd)
	addDir := func(d string) {
		if len(dirs)+len(adds) < maxDirs && len(d) <= maxPath && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	for _, words := range shellCommands(scanPrefix(cmd)) {
		for len(words) > 0 && isAssignment(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd", "pushd":
			if len(words) > 1 {
				if d, ok := resolveWord(cur, words[1]); ok {
					cur = d
					addDir(d)
				}
			}
		case "git":
			dir, add, ok := gitDirs(cur, words[1:])
			if !ok {
				continue
			}
			if dir != cur {
				addDir(dir)
			}
			if add != "" && len(dirs)+len(adds) < maxDirs && len(add) <= maxPath {
				adds = append(adds, WorktreeAdd{Path: add, From: dir})
			}
		}
	}
	return dirs, adds
}

// gitDirs reads a git command's arguments: the directory it runs in (its
// -C options applied to cur) and, for `worktree add`, the checkout it
// creates. ok is false when an argument needed cannot be resolved.
func gitDirs(cur string, args []string) (dir, add string, ok bool) {
	dir = cur
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			d, ok := resolveWord(dir, args[i+1])
			if !ok {
				return "", "", false
			}
			dir = d
			i++
		case a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace":
			i++ // takes a value
		}
	}
	if i+1 >= len(args) || args[i] != "worktree" || args[i+1] != "add" {
		return dir, "", true
	}
	valued := map[string]bool{"-b": true, "-B": true, "--orphan": true, "--reason": true}
	for j := i + 2; j < len(args); j++ {
		a := args[j]
		switch {
		case a == "--":
			if j+1 < len(args) {
				p, ok := resolveWord(dir, args[j+1])
				return dir, p, ok
			}
			return dir, "", true
		case valued[a]:
			j++
		case strings.HasPrefix(a, "-"):
		default:
			p, ok := resolveWord(dir, a)
			if !ok {
				return dir, "", true
			}
			return dir, p, true
		}
	}
	return dir, "", true
}

// resolveWord is a path word as an absolute, clean path from cur; false
// for a word the shell would expand or an option.
func resolveWord(cur, w string) (string, bool) {
	if w == "" || w == "-" || strings.HasPrefix(w, "-") || strings.HasPrefix(w, "~") || strings.ContainsAny(w, "$`*?[{") {
		return "", false
	}
	if !filepath.IsAbs(w) {
		w = filepath.Join(cur, w)
	}
	w = filepath.Clean(w)
	return w, DirInBounds(w)
}

// isAssignment reports a leading `NAME=value` word.
func isAssignment(w string) bool {
	i := strings.IndexByte(w, '=')
	if i <= 0 {
		return false
	}
	for _, r := range w[:i] {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// shellCommands splits a command line into simple commands (at ;, &, |,
// newlines and parentheses) of words, with quotes and backslashes
// removed. It stops at a heredoc (`<<`): what follows is file content.
func shellCommands(s string) [][]string {
	var cmds [][]string
	var words []string
	var word strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(words) > 0 {
			cmds = append(cmds, words)
			words = nil
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return cmds // unterminated: nothing reliable follows
			}
			word.WriteString(s[i+1 : i+1+j])
			inWord = true
			i += j + 1
		case c == '"':
			j := i + 1
			for ; j < len(s) && s[j] != '"'; j++ {
				if s[j] == '\\' && j+1 < len(s) {
					j++
				}
				word.WriteByte(s[j])
			}
			if j >= len(s) {
				return cmds
			}
			inWord = true
			i = j
		case c == '\\' && i+1 < len(s):
			i++
			if s[i] != '\n' {
				word.WriteByte(s[i])
				inWord = true
			}
		case c == '<' && strings.HasPrefix(s[i:], "<<"):
			endCmd()
			return cmds
		case c == ';' || c == '&' || c == '|' || c == '\n' || c == '(' || c == ')':
			endCmd()
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCmd()
	return cmds
}
