package agent

import (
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
	"remote": true, "config": true, "submodule": true, "apply": true, "bisect": true, "update-ref": true,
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
// severe (the first of equal severity); zero when it runs none. It follows
// `;`, `&&`, pipes, `git -C <dir>`, leading `NAME=value` words and `bash
// -c '…'` payloads, and reads at most scanLimit bytes, up to a heredoc.
func GitOps(cmd string) model.GitOp {
	return gitOps(cmd, 0)
}

func gitOps(cmd string, depth int) model.GitOp {
	var best model.GitOp
	for _, words := range shellCommands(scanPrefix(cmd)) {
		var op model.GitOp
		words = unwrap(words)
		switch {
		case len(words) == 0:
			continue
		case shellC(words) && depth < 2:
			op = gitOps(strings.Join(words[2:], " "), depth+1) // an argv joined unquoted: the rest
		case filepath.Base(words[0]) == "git":
			op = gitOp(words[1:])
		case words[0] == "gh" && len(words) > 2 && words[1] == "pr" && words[2] == "merge":
			op = model.GitOp{Verb: ghPRMerge, Class: model.GitHistory}
		}
		if op.Class.Severity() > best.Class.Severity() {
			best = op
		}
	}
	return best
}

// shellC reports `bash -c '…'` (also sh, zsh, a path to one, and
// clustered options such as -lc): words[2] is a command line.
func shellC(words []string) bool {
	if len(words) < 3 || !slices.Contains([]string{"bash", "sh", "zsh"}, filepath.Base(words[0])) {
		return false
	}
	o := words[1]
	return strings.HasPrefix(o, "-") && !strings.HasPrefix(o, "--") && strings.Contains(o, "c")
}

// unwrap drops leading assignments and command wrappers (`sudo`, `env`,
// `command`, `exec`, `time`, `nohup`) without options of their own.
func unwrap(words []string) []string {
	for len(words) > 0 {
		switch w := words[0]; {
		case isAssignment(w), w == "sudo", w == "env", w == "command", w == "exec", w == "time", w == "nohup":
			words = words[1:]
		default:
			return words
		}
	}
	return words
}

// gitValued are git's global options that take a separate value.
var gitValued = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--super-prefix": true, "--config-env": true}

// gitOp classifies one git command's arguments (after `git`).
func gitOp(args []string) model.GitOp {
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		if gitValued[args[i]] {
			i++
		}
	}
	if i >= len(args) || !gitVerbs[args[i]] {
		return model.GitOp{}
	}
	verb, rest := args[i], args[i+1:]
	return model.GitOp{Verb: verb, Class: gitClass(verb, rest)}
}

// gitClass is a subcommand's class given its arguments.
func gitClass(verb string, args []string) model.GitClass {
	opts, operands := splitArgs(args)
	has := func(names ...string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return hasOpt(opts, n) })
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
		case slices.Contains(args, "--") || len(operands) != 1 || !revisionLike(operands[0]),
			operands[0] == "HEAD", operands[0] == "@":
			return model.GitPlain // unstages paths (or everything); HEAD stays
		}
		return model.GitRewrite
	case "checkout":
		switch {
		case has("-b", "-B", "--orphan"):
			return model.GitPlain
		case has("-f", "--force", "-p", "--patch", "--ours", "--theirs"),
			slices.Contains(args, "--"), slices.Contains(operands, "."), len(operands) > 1:
			return model.GitDiscard // overwrites files in the worktree
		}
		return model.GitPlain
	case "switch":
		if has("-f", "--force", "--discard-changes") {
			return model.GitDiscard
		}
		return model.GitPlain
	case "restore":
		if has("-S", "--staged") && !has("-W", "--worktree") {
			return model.GitPlain // unstages
		}
		return model.GitDiscard
	case "clean":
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
		case has("-f", "--force") && len(operands) > 1:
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

// gitArgValued are subcommand options whose value is a separate word, so
// it is not read as an operand.
var gitArgValued = map[string]bool{"-m": true, "-F": true, "-C": true, "-c": true, "-b": true, "-B": true,
	"-o": true, "--onto": true, "-s": true, "-X": true, "--strategy": true, "--orphan": true, "--reason": true,
	"--source": true, "--author": true, "--date": true, "--message": true, "--file": true, "--repo": true}

// splitArgs separates options from operands; everything after `--` is an
// operand. Clustered short options ("-fd") are split into each letter.
func splitArgs(args []string) (opts, operands []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return opts, append(operands, args[i+1:]...)
		case strings.HasPrefix(a, "--"):
			name, _, _ := strings.Cut(a, "=")
			opts = append(opts, name)
			if gitArgValued[a] {
				i++
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if gitArgValued[a] {
				opts = append(opts, a)
				i++
				continue
			}
			for _, c := range a[1:] {
				opts = append(opts, "-"+string(c))
			}
		default:
			operands = append(operands, a)
		}
	}
	return opts, operands
}

func hasOpt(opts []string, name string) bool { return slices.Contains(opts, name) }

// revisionRE matches words that name a commit rather than a path: HEAD
// and @ forms, ORIG_HEAD-style refs, ~/^ suffixes and abbreviated ids.
var revisionRE = regexp.MustCompile(`^(HEAD|@|[A-Z_]+_HEAD)([~^].*)?$|[~^][0-9]*$|^[0-9a-f]{7,40}$|^(origin|upstream)/`)

// revisionLike reports a reset operand that names a commit.
func revisionLike(w string) bool { return revisionRE.MatchString(w) }
