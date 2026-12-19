package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/psfranchi/repolens/internal/model"
)

// Git operations a shell command runs, classified by effect, read from the
// raw command (like ShellDirs) before it is redacted or cut: can it lose
// work or change existing commits (rewrite, discard), else does it add or
// share commits (history), else plain. Verbs come from a fixed vocabulary,
// so nothing the command names (branches, paths, messages) is kept.

// gitVerbs are the git subcommands recorded; others are not git
// operations RepoLens names (aliases included).
var gitVerbs = map[string]bool{
	"add": true, "stage": true, "rm": true, "mv": true, "restore": true, "reset": true, "checkout": true,
	"switch": true, "commit": true, "merge": true, "rebase": true, "cherry-pick": true, "revert": true,
	"am": true, "tag": true, "push": true, "pull": true, "fetch": true, "stash": true, "branch": true,
	"worktree": true, "clean": true, "filter-branch": true, "filter-repo": true, "reflog": true, "gc": true,
	"status": true, "log": true, "diff": true, "show": true, "blame": true, "init": true, "clone": true,
	"remote": true, "config": true, "prune": true, "submodule": true, "apply": true, "bisect": true, "update-ref": true,
	"notes": true, "describe": true, "rev-parse": true, "ls-files": true, "grep": true, "shortlog": true,
}

// ghPRMerge is the gh verb recorded: merging a pull request adds history.
const ghPRMerge = "pr merge"

// ValidGitOp reports an operation a parser can produce.
func ValidGitOp(op model.GitOp) bool {
	if op == (model.GitOp{}) {
		return true
	}
	return (gitVerbs[op.Verb] || op.Verb == ghPRMerge) && op.Class.Severity() > 0
}

// GitOps reads the git operations of a shell command and returns the most
// severe (discard, then rewrite, history, plain; the first of equal
// severity); zero when it runs none. It reads the commands walkShell
// yields (chains, pipes, wrappers, keywords, xargs, `bash -c` payloads,
// substitutions; heredoc bodies skipped) and git's -C directory. cwd is
// where the command starts ("" when unknown): a single operand of `git
// checkout` / `git reset` is told from a revision by whether it exists as
// a path there (by its shape when that cannot be checked).
func GitOps(cmd, cwd string) model.GitOp {
	var best model.GitOp
	checks := maxPathChecks
	walkShell(cmd, cwd, func(c shellCmd) {
		var op model.GitOp
		switch base := filepath.Base(c.words[0]); {
		case base == "git":
			op = gitOp(c.dir, c.words[1:], &checks)
		case base == "gh" && len(c.words) > 2 && c.words[1] == "pr" && c.words[2] == "merge":
			op = model.GitOp{Verb: ghPRMerge, Class: model.GitHistory}
		}
		if op.Class.Severity() > best.Class.Severity() {
			best = op
		}
	})
	return best
}

// gitGlobal are git's global options that take a separate value.
var gitGlobal = optSet("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env",
	"--exec-path", "--list-cmds")

// gitGlobals reads git's global options (args after `git`): the directory
// git runs in (cur with each -C applied; "" when unknown), whether
// --git-dir / --work-tree name the work tree elsewhere, and the index of
// the subcommand (len(args) when there is none).
func gitGlobals(cur string, args []string) (dir string, moved bool, verb int) {
	dir = cur
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		a := args[i]
		name, _, _ := strings.Cut(a, "=")
		moved = moved || name == "--git-dir" || name == "--work-tree"
		if !gitGlobal[a] {
			continue
		}
		if a == "-C" && i+1 < len(args) {
			dir, _ = resolveWord(dir, args[i+1])
		}
		i++
	}
	return dir, moved, i
}

// maxPathChecks bounds the operands one command's GitOps checks on disk.
const maxPathChecks = 8

// gitOp classifies one git command's arguments (after `git`) run in cur.
func gitOp(cur string, args []string, checks *int) model.GitOp {
	dir, moved, i := gitGlobals(cur, args)
	if i >= len(args) || !gitVerbs[args[i]] {
		return model.GitOp{}
	}
	if moved {
		dir = "" // paths are relative to another work tree
	}
	verb := args[i]
	return model.GitOp{Verb: verb, Class: gitClass(verb, args[i+1:], pathProbe{dir, checks})}
}

// pathProbe tells path operands from revisions on disk, from dir.
type pathProbe struct {
	dir  string
	left *int
}

// exists reports whether w names an existing file or directory; known is
// false when that cannot be told (dir unknown or missing, a word the shell
// expands, the budget spent): the caller goes by the word's shape.
func (p pathProbe) exists(w string) (exists, known bool) {
	if p.dir == "" || p.left == nil || *p.left <= 0 {
		return false, false
	}
	path, ok := resolveWord(p.dir, w)
	if !ok {
		return false, false
	}
	*p.left--
	if fi, err := os.Stat(p.dir); err != nil || !fi.IsDir() {
		return false, false
	}
	_, err := os.Lstat(path)
	return err == nil, true
}

// gitClass is a subcommand's class given its arguments. `pull --rebase`
// stays history: it replays only local commits not pushed yet.
func gitClass(verb string, args []string, probe pathProbe) model.GitClass {
	a := splitArgs(verb, args)
	opts, operands := a.opts, a.operands
	has := func(names ...string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return slices.Contains(opts, n) })
	}
	switch verb {
	case "commit":
		if has("--amend") {
			return model.GitRewrite
		}
		return model.GitHistory
	case "merge", "pull":
		if has("--abort", "--quit") {
			return model.GitPlain
		}
		return model.GitHistory
	case "cherry-pick", "revert", "am":
		if has("--abort", "--quit", "--skip") {
			return model.GitPlain
		}
		return model.GitHistory
	case "tag":
		switch {
		case has("-d", "--delete"):
			return model.GitDiscard
		case has("-f", "--force"):
			return model.GitRewrite
		case has("-l", "--list", "-v", "--verify") || len(operands) == 0:
			return model.GitPlain
		}
		return model.GitHistory
	case "push":
		switch {
		case has("-d", "--delete", "--prune", "--mirror"):
			return model.GitDiscard
		case has("-f", "--force", "--force-with-lease", "--force-if-includes"):
			return model.GitRewrite
		case slices.ContainsFunc(operands, func(o string) bool { return strings.HasPrefix(o, "+") }):
			return model.GitRewrite
		case slices.ContainsFunc(operands, func(o string) bool { return strings.HasPrefix(o, ":") }):
			return model.GitDiscard // ":branch" deletes the remote branch
		}
		return model.GitHistory
	case "rebase":
		if has("--abort", "--quit", "--edit-todo", "--show-current-patch") {
			return model.GitPlain
		}
		return model.GitRewrite
	case "reset":
		switch {
		case has("--hard", "--merge", "--keep"):
			return model.GitDiscard
		case has("--soft", "--mixed"):
			return model.GitRewrite
		case a.paths || len(operands) != 1 || operands[0] == "HEAD" || operands[0] == "@":
			return model.GitPlain // unstages paths (or everything); HEAD stays
		}
		if path, known := probe.exists(operands[0]); known {
			if path {
				return model.GitPlain
			}
			return model.GitRewrite // a revision: moves the branch
		}
		if revisionLike(operands[0]) {
			return model.GitRewrite
		}
		return model.GitPlain
	case "checkout":
		switch {
		case has("-b", "--orphan"):
			return model.GitPlain
		case has("-B"):
			return model.GitRewrite // resets an existing branch
		case has("-f", "--force", "-p", "--patch", "--ours", "--theirs"),
			a.paths, slices.Contains(operands, "."), len(operands) > 1:
			return model.GitDiscard // overwrites files in the worktree
		case len(operands) == 1:
			if path, known := probe.exists(operands[0]); known && path || !known && fileLike(operands[0]) {
				return model.GitDiscard // restores that path from the index
			}
		}
		return model.GitPlain
	case "switch":
		switch {
		case has("-f", "--force", "--discard-changes"):
			return model.GitDiscard
		case has("-C", "--force-create"):
			return model.GitRewrite // resets an existing branch
		}
		return model.GitPlain
	case "restore":
		if has("-S", "--staged") && !has("-W", "--worktree") {
			return model.GitPlain // unstages
		}
		return model.GitDiscard
	case "clean", "prune":
		if has("-n", "--dry-run") {
			return model.GitPlain
		}
		return model.GitDiscard
	case "stash":
		if len(operands) > 0 && (operands[0] == "drop" || operands[0] == "clear") {
			return model.GitDiscard
		}
		return model.GitPlain
	case "branch":
		switch {
		case has("-d", "-D", "--delete"):
			return model.GitDiscard
		case has("-f", "--force") && len(operands) > 0:
			return model.GitRewrite // moves an existing branch
		}
		return model.GitPlain
	case "worktree":
		if len(operands) > 0 && operands[0] == "remove" && has("-f", "--force") {
			return model.GitDiscard
		}
		return model.GitPlain
	case "rm":
		if has("-f", "--force") {
			return model.GitDiscard
		}
		return model.GitPlain
	case "filter-branch", "filter-repo":
		return model.GitRewrite
	case "reflog":
		if len(operands) > 0 && (operands[0] == "expire" || operands[0] == "delete") {
			return model.GitDiscard
		}
		return model.GitPlain
	case "gc":
		if slices.ContainsFunc(opts, func(o string) bool { return strings.HasPrefix(o, "--prune") }) {
			return model.GitDiscard
		}
		return model.GitPlain
	case "update-ref":
		if has("-d") {
			return model.GitDiscard
		}
		return model.GitRewrite
	}
	return model.GitPlain
}

// gitValued are each subcommand's options whose value may be the next
// word (so it is not read as an operand or as options): -s is a merge
// strategy for merge but a sign-off for commit, -m a message for commit
// but a mainline for cherry-pick.
var gitValued = map[string]map[string]bool{
	"commit": optSet("-m", "-F", "-C", "-c", "-t", "--author", "--date", "--message", "--file", "--template",
		"--reuse-message", "--reedit-message", "--fixup", "--squash", "--trailer", "--cleanup", "--pathspec-from-file"),
	"merge": optSet("-m", "-F", "-s", "-X", "--strategy", "--strategy-option", "--message", "--file", "--into-name"),
	"pull": optSet("-s", "-X", "--strategy", "--strategy-option", "--depth", "--deepen", "--shallow-since",
		"--shallow-exclude", "--upload-pack", "-j", "--jobs"),
	"rebase":      optSet("-s", "-X", "--strategy", "--strategy-option", "--onto", "-x", "--exec", "-C"),
	"tag":         optSet("-m", "-F", "-u", "--local-user", "--message", "--file", "--cleanup", "--sort", "--format", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at"),
	"push":        optSet("-o", "--push-option", "--repo", "--receive-pack", "--exec"),
	"checkout":    optSet("-b", "-B", "--orphan", "--conflict", "--pathspec-from-file"),
	"switch":      optSet("-c", "-C", "--create", "--force-create", "--orphan", "--conflict"),
	"worktree":    optSet("-b", "-B", "--orphan", "--reason"),
	"stash":       optSet("-m", "--message", "--pathspec-from-file"),
	"cherry-pick": optSet("-m", "--mainline", "-X", "--strategy", "--strategy-option"),
	"revert":      optSet("-m", "--mainline", "-X", "--strategy", "--strategy-option"),
	"restore":     optSet("-s", "--source", "--conflict", "--pathspec-from-file"),
	"branch":      optSet("-u", "--set-upstream-to", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--sort", "--format"),
	"clean":       optSet("-e", "--exclude"),
	"update-ref":  optSet("-m"),
	"notes":       optSet("-m", "-F", "-C", "-c", "--ref"),
	"reset":       optSet("--pathspec-from-file"),
	"fetch":       optSet("--depth", "--deepen", "--shallow-since", "--shallow-exclude", "-j", "--jobs", "--upload-pack"),
	"am":          optSet("-C", "-p", "--directory", "--exclude", "--include"),
}

// gitArgs are a subcommand's arguments split: option names (clusters such
// as -fd split into each letter), operands, and whether `--` came (its
// operands are paths).
type gitArgs struct {
	opts, operands []string
	paths          bool
}

// splitArgs separates verb's options from its operands.
func splitArgs(verb string, args []string) gitArgs {
	valued := gitValued[verb]
	var a gitArgs
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case w == "--":
			a.operands = append(a.operands, args[i+1:]...)
			a.paths = true
			return a
		case strings.HasPrefix(w, "--"):
			name, _, eq := strings.Cut(w, "=")
			a.opts = append(a.opts, name)
			if valued[w] && !eq {
				i++
			}
		case strings.HasPrefix(w, "-") && len(w) > 1:
			for j := 1; j < len(w); j++ {
				o := "-" + string(w[j])
				a.opts = append(a.opts, o)
				if valued[o] {
					if j == len(w)-1 {
						i++ // the value is the next word
					}
					break // or the rest of this one
				}
			}
		default:
			a.operands = append(a.operands, w)
		}
	}
	return a
}

// revisionRE matches words that name a commit rather than a path: HEAD,
// @ and @{…} forms, ORIG_HEAD-style refs, ~/^ suffixes and abbreviated
// ids.
var revisionRE = regexp.MustCompile(`^(HEAD|@|[A-Z_]+_HEAD)([~^].*)?$|@\{|[~^][0-9]*$|^[0-9a-f]{7,40}$|^(origin|upstream)/`)

// revisionLike reports a reset operand that looks like a commit: an
// editor backup (`file.txt~`) is a path.
func revisionLike(w string) bool {
	if strings.HasSuffix(w, "~") && fileLike(strings.TrimSuffix(w, "~")) {
		return false
	}
	return revisionRE.MatchString(w)
}

// fileLike reports a word shaped like a path, when the file system cannot
// tell: a trailing slash or a file extension with a letter (v1.2 is not
// one).
func fileLike(w string) bool {
	if strings.HasSuffix(w, "/") {
		return true
	}
	ext := filepath.Ext(w)
	return len(ext) > 1 && strings.IndexFunc(ext[1:], func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
	}) >= 0
}
