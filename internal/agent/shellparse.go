package agent

import (
	"path/filepath"
	"strings"
)

// The shell front-end GitOps and ShellDirs share: a command line split
// into simple commands, the wrappers that run another command dropped
// (sudo, timeout, xargs, `if`/`do` keywords, `bash -c '…'` payloads), and
// the directory each runs in tracked through cd. It reads text only: no
// command is run and nothing the shell would expand is resolved.

// shellCmd is one simple command as it runs: its words with wrappers
// dropped, the directory it runs in ("" when unknown) and, for a cd /
// pushd, the directory it enters ("" when unknown).
type shellCmd struct {
	words []string
	dir   string
	cd    string
}

// walkShell calls fn for each simple command of cmd (at most scanLimit
// bytes), in order. cwd is where the command starts (ignored unless
// absolute); `bash -c` payloads are followed two levels deep, from the
// directory they start in.
func walkShell(cmd, cwd string, fn func(shellCmd)) {
	cur := ""
	if filepath.IsAbs(cwd) {
		cur = filepath.Clean(cwd)
	}
	walkShellIn(scanPrefix(cmd), &cur, 0, fn)
}

func walkShellIn(s string, cur *string, depth int, fn func(shellCmd)) {
	for _, words := range shellCommands(s) {
		words = unwrap(words)
		if len(words) == 0 {
			continue
		}
		if payload, ok := shellPayload(words); ok {
			if depth < 2 {
				inner := *cur // a child shell: its cd stays there
				walkShellIn(payload, &inner, depth+1, fn)
			}
			continue
		}
		c := shellCmd{words: words, dir: *cur}
		switch words[0] {
		case "cd", "pushd":
			d, ok := resolveWord(*cur, cdTarget(words[1:]))
			if ok {
				c.cd = d
			}
			*cur = c.cd // unknown after an unresolved cd ($VAR, ~, -, too deep)
		case "popd":
			*cur = ""
		}
		fn(c)
	}
}

// cdTarget is the directory word of cd / pushd arguments ("" for none).
func cdTarget(args []string) string {
	for i, a := range args {
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case len(a) > 1 && a[0] == '-':
		default:
			return a
		}
	}
	return ""
}

// shellKeywords start or continue a compound command: what follows them
// in the same simple command is a command.
var shellKeywords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "do": true,
	"while": true, "until": true, "!": true, "{": true, "}": true}

// shellHeaders are words whose simple command runs none: its words are
// loop variables or patterns.
var shellHeaders = map[string]bool{"for": true, "case": true, "select": true, "function": true}

// wrapper is a command that runs the command after its options: the
// options that take a separate value, and how many operands come first
// (timeout's duration).
type wrapper struct {
	valued   map[string]bool
	operands int
}

func optSet(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

var wrappers = map[string]wrapper{
	"sudo": {valued: optSet("-u", "-g", "-C", "-D", "-p", "-r", "-t", "-U", "-T", "-R", "--user", "--group",
		"--chdir", "--prompt", "--role", "--type", "--other-user", "--host", "--close-from", "--command-timeout")},
	"doas":    {valued: optSet("-u", "-C")},
	"env":     {valued: optSet("-u", "-C", "-S", "--unset", "--chdir", "--split-string")},
	"timeout": {valued: optSet("-s", "-k", "--signal", "--kill-after"), operands: 1},
	"nice":    {valued: optSet("-n", "--adjustment")},
	"ionice":  {valued: optSet("-c", "-n", "-p", "-P", "-u", "--class", "--classdata")},
	"stdbuf":  {valued: optSet("-i", "-o", "-e", "--input", "--output", "--error")},
	"xargs": {valued: optSet("-I", "-L", "-n", "-P", "-s", "-d", "-E", "-a", "--max-args", "--max-procs",
		"--max-chars", "--delimiter", "--arg-file", "--max-lines", "--process-slot-var")},
	"command": {}, "builtin": {}, "nohup": {}, "time": {}, "chronic": {},
	"exec": {valued: optSet("-a")},
}

// unwrap drops what runs the real command: leading `NAME=value` words,
// shell keywords, and wrappers with their options and operands. A loop or
// case header runs nothing (nil).
func unwrap(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		if isAssignment(w) || shellKeywords[w] {
			words = words[1:]
			continue
		}
		if shellHeaders[w] {
			return nil
		}
		spec, ok := wrappers[filepath.Base(w)]
		if !ok {
			return words
		}
		i := 1
		for i < len(words) {
			a := words[i]
			if a == "--" {
				i++
				break
			}
			if len(a) < 2 || a[0] != '-' {
				break
			}
			if spec.valued[a] {
				i++
			}
			i++
		}
		i += spec.operands
		if i >= len(words) {
			return nil
		}
		words = words[i:]
	}
	return words
}

// shells run their -c argument as a command line.
var shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true}

// shellPayload is the command line of `bash -c '…'` (sh, zsh, a path to
// one; -c anywhere among the options, clustered as in -lc or after -e,
// --login, -o pipefail). ok is false for any other command.
func shellPayload(words []string) (string, bool) {
	if !shells[filepath.Base(words[0])] {
		return "", false
	}
	c := false
	for i := 1; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "--":
			if c && i+1 < len(words) {
				return strings.Join(words[i+1:], " "), true
			}
			return "", false
		case strings.HasPrefix(w, "--"):
			if w == "--rcfile" || w == "--init-file" {
				i++
			}
		case len(w) > 1 && (w[0] == '-' || w[0] == '+'):
			if w[0] == '-' && strings.Contains(w[1:], "c") {
				c = true
			}
			if strings.ContainsAny(w[1:], "oO") {
				i++ // -o pipefail
			}
		default:
			if c { // the rest too: an argv joined unquoted (Codex) splits it
				return strings.Join(words[i:], " "), true
			}
			return "", false
		}
	}
	return "", false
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

// shellCommands splits a command line into simple commands of words, with
// quotes and backslashes removed. Commands end at ;, &, |, newlines and
// parentheses. The commands of $( … ) and `…` substitutions (they run
// too) come before the command holding them, which keeps a `$` word in
// their place; quoting inside them nests within double quotes. Heredoc
// bodies, here-strings, other redirect targets and comments are skipped.
// An unterminated quote, substitution or heredoc ends the scan: nothing
// reliable follows.
func shellCommands(s string) [][]string {
	sc := &shellScanner{s: s}
	sc.list(false)
	return sc.cmds
}

type shellScanner struct {
	s    string
	i    int
	cmds [][]string
	docs []heredoc // started on this line: their bodies follow its newline
	stop bool
}

type heredoc struct {
	delim string
	tabs  bool // <<-: the body's leading tabs are stripped
}

// list scans commands from sc.i to the end, or with sub to the `)` that
// closes a $( (sc.i is left on it).
func (sc *shellScanner) list(sub bool) {
	var words []string
	var word strings.Builder
	inWord, redirect, depth := false, false, 0
	endWord := func() {
		if inWord {
			if !redirect {
				words = append(words, word.String())
			}
			redirect = false
			word.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		redirect = false
		if len(words) > 0 {
			sc.cmds = append(sc.cmds, words)
			words = nil
		}
	}
	// fd drops a file-descriptor word right before a redirect (2>&1).
	fd := func() {
		if inWord && strings.Trim(word.String(), "0123456789") == "" {
			word.Reset()
			inWord = false
		}
		endWord()
	}
	for ; sc.i < len(sc.s) && !sc.stop; sc.i++ {
		c := sc.s[sc.i]
		switch {
		case c == '\'':
			j := strings.IndexByte(sc.s[sc.i+1:], '\'')
			if j < 0 {
				sc.stop = true
				return
			}
			word.WriteString(sc.s[sc.i+1 : sc.i+1+j])
			inWord = true
			sc.i += j + 1
		case c == '"':
			sc.i++
			if !sc.dquote(&word) {
				sc.stop = true
				return
			}
			inWord = true
		case c == '\\' && sc.i+1 < len(sc.s):
			sc.i++
			if sc.s[sc.i] != '\n' {
				word.WriteByte(sc.s[sc.i])
				inWord = true
			}
		case c == '$' && strings.HasPrefix(sc.s[sc.i:], "$("):
			sc.i += 2
			sc.list(true)
			word.WriteByte('$')
			inWord = true
		case c == '`':
			if !sc.backtick() {
				return
			}
			word.WriteByte('$')
			inWord = true
		case c == '#' && !inWord:
			for sc.i+1 < len(sc.s) && sc.s[sc.i+1] != '\n' {
				sc.i++
			}
		case strings.HasPrefix(sc.s[sc.i:], "<<<"):
			fd()
			sc.i += 2
			redirect = true // the here-string is one word
		case strings.HasPrefix(sc.s[sc.i:], "<<"):
			fd()
			sc.i += 2
			sc.heredocStart()
		case c == '<' || c == '>' || (c == '&' && strings.HasPrefix(sc.s[sc.i:], "&>")):
			fd()
			for sc.i+1 < len(sc.s) && strings.IndexByte("<>&|", sc.s[sc.i+1]) >= 0 {
				sc.i++
			}
			redirect = true
		case c == '\n':
			endCmd()
			sc.bodies()
		case c == '(':
			endCmd()
			depth++
		case c == ')':
			endCmd()
			if depth == 0 && sub {
				return
			}
			depth = max(depth-1, 0)
		case c == ';' || c == '&' || c == '|':
			endCmd()
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCmd()
	if sub {
		sc.stop = true // no closing parenthesis
	}
}

// dquote reads a double-quoted string from sc.i (after the quote) into
// word, nesting $( … ) and `…`; false when it is unterminated.
func (sc *shellScanner) dquote(word *strings.Builder) bool {
	for ; sc.i < len(sc.s) && !sc.stop; sc.i++ {
		switch c := sc.s[sc.i]; {
		case c == '"':
			return true
		case c == '\\' && sc.i+1 < len(sc.s):
			sc.i++
			word.WriteByte(sc.s[sc.i])
		case c == '$' && strings.HasPrefix(sc.s[sc.i:], "$("):
			sc.i += 2
			sc.list(true)
			word.WriteByte('$')
		case c == '`':
			if !sc.backtick() {
				return false
			}
			word.WriteByte('$')
		default:
			word.WriteByte(c)
		}
	}
	return false
}

// backtick scans a `…` substitution at sc.i, leaving sc.i on its closing
// backtick; its commands are added. False (and the scan stops) when it is
// unterminated.
func (sc *shellScanner) backtick() bool {
	j := sc.i + 1
	for ; j < len(sc.s) && sc.s[j] != '`'; j++ {
		if sc.s[j] == '\\' {
			j++
		}
	}
	if j >= len(sc.s) {
		sc.stop = true
		return false
	}
	sc.cmds = append(sc.cmds, shellCommands(sc.s[sc.i+1:j])...)
	sc.i = j
	return true
}

// heredocStart reads a heredoc's delimiter word from sc.i (after <<),
// leaving sc.i on its last byte; the body is skipped at the newline.
func (sc *shellScanner) heredocStart() {
	d := heredoc{}
	if sc.i < len(sc.s) && sc.s[sc.i] == '-' {
		d.tabs = true
		sc.i++
	}
	for sc.i < len(sc.s) && (sc.s[sc.i] == ' ' || sc.s[sc.i] == '\t') {
		sc.i++
	}
	var b strings.Builder
	for ; sc.i < len(sc.s); sc.i++ {
		c := sc.s[sc.i]
		if strings.IndexByte(" \t\r\n;&|<>()", c) >= 0 {
			break
		}
		switch c {
		case '\'', '"':
			j := strings.IndexByte(sc.s[sc.i+1:], c)
			if j < 0 {
				sc.stop = true
				return
			}
			b.WriteString(sc.s[sc.i+1 : sc.i+1+j])
			sc.i += j + 1
		case '\\':
			if sc.i+1 < len(sc.s) {
				sc.i++
				b.WriteByte(sc.s[sc.i])
			}
		default:
			b.WriteByte(c)
		}
	}
	sc.i-- // the loop's increment moves past the delimiter
	if d.delim = b.String(); d.delim == "" {
		sc.stop = true
		return
	}
	sc.docs = append(sc.docs, d)
}

// bodies skips the bodies of the heredocs started on the line that ends
// at sc.i (a newline), one after another, leaving sc.i before the last
// delimiter line's newline. A body without its delimiter runs to the end:
// the scan stops.
func (sc *shellScanner) bodies() {
	start := sc.i + 1
	for _, d := range sc.docs {
		found := false
		for start <= len(sc.s) {
			end := strings.IndexByte(sc.s[start:], '\n')
			if end < 0 {
				end = len(sc.s)
			} else {
				end += start
			}
			line := sc.s[start:end]
			if d.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			start = end + 1
			if strings.TrimSuffix(line, "\r") == d.delim {
				found = true
				break
			}
		}
		if !found {
			sc.docs, sc.stop = nil, true
			return
		}
	}
	if len(sc.docs) > 0 {
		sc.i = start - 2 // the loop's increment lands on that newline
	}
	sc.docs = nil
}
