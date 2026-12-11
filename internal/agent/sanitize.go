package agent

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/snapshot"
)

// Limits of what an event keeps.
const (
	MaxCommand     = 200     // runes of a shell command summary
	MaxError       = 80      // runes of an error summary
	MaxDescription = 120     // runes of an agent's description of a command
	MaxText        = 4 << 10 // bytes of prompt or response text
	redacted       = "[REDACTED]"
)

// Options configure parsing.
type Options struct {
	// Text keeps prompt and response text (redacted, capped at MaxText).
	Text bool
	// Policy flags reported paths matching its exclusions.
	Policy snapshot.Policy
}

// secretNames end a variable, key or header name whose value is secret
// (any case). A bare "key" counts only after `_`/`-` or in upper case, so
// monkey=banana stays.
const secretNames = `(?:(?i:token|secret|passwd|password|pass|pwd|credentials?|auth|private|api[_-]?key|access[_-]?key|client[_-]?secret|[_-]key)|KEY)`

type secretPattern struct {
	re   *regexp.Regexp
	repl string
}

// shapePatterns are well-known token shapes and URL credentials, masked
// anywhere (commit messages included).
var shapePatterns = []secretPattern{
	// Private key blocks: the rest of the text after BEGIN when no END.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), redacted},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.eyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]*`), redacted}, // JWT
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}`), redacted},
	{regexp.MustCompile(`\b[sr]k_(?:live|test)_[A-Za-z0-9]{8,}`), redacted},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`), redacted},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}`), redacted},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{16,}`), redacted},
	{regexp.MustCompile(`\bnpm_[A-Za-z0-9]{20,}`), redacted},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{30,}`), redacted},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}`), redacted},
	{regexp.MustCompile(`\bxox[bpas]-[A-Za-z0-9\-]+`), redacted},
	// The most distinctive prefixes also inside a word (after `_`, a letter
	// or a digit: MY_TOKEN_ghp_…), with a token body long enough (20+) to be
	// unambiguous; word parts such as task-notification never match.
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`), redacted},
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`), redacted},
	{regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{20,}`), redacted},
	{regexp.MustCompile(`xox[bp]-[A-Za-z0-9\-]{20,}`), redacted},
	{regexp.MustCompile(`glpat-[A-Za-z0-9_\-]{20,}`), redacted},
	{regexp.MustCompile(`(?:AKIA|ASIA)[0-9A-Z]{16}([^0-9A-Z]|$)`), redacted + "${1}"},
	// URL userinfo, up to the last @ before the path.
	{regexp.MustCompile(`(://)[^/\s@]*:[^/\s]*@`), "${1}" + redacted + "@"},
}

// bearer is a bare bearer token.
var bearer = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=\-]+`)

// quotedValue is a shell value: quoted, or a run of non-space characters
// and backslash escapes.
const quotedValue = `("[^"]*"|'[^']*'|(?:\\.|[^\s"'|;&])+)`

// textPatterns are best-effort, for free text (prompts, responses,
// descriptions): secret-looking names given a value (`=`, `:`, flags),
// credentials of well-known commands and headers. Commands go through the
// shell-aware redactCommand instead. Order matters: headers before the
// bare bearer rule.
var textPatterns = []secretPattern{
	// Authorization: <scheme> <credentials>, the whole value (Digest has
	// several fields), then a bare bearer token.
	{regexp.MustCompile(`(?i)(authorization\s*:\s*)((?:basic|bearer|token|digest|negotiate|ntlm)\s+)?[^\s'"](?:[^\n'"]|['"][^\s'"])*`), "${1}${2}" + redacted},
	{bearer, "${1}" + redacted},
	// --token X, --api-key=X, --password X ...
	{regexp.MustCompile(`(?i)(--(?:[a-z0-9]+[_-])*(?:token|api[_-]?key|secret|password|passwd|auth)(?:=|\s+))` + quotedValue), "${1}" + redacted},
	// mysql -pSECRET, docker login -p SECRET, curl -u user:pass (-P is a port).
	{regexp.MustCompile(`(\b(?:mysql|mariadb|mysqldump|mysqladmin)\b[^|;&\n]*?\s-p)` + quotedValue), "${1}" + redacted},
	{regexp.MustCompile(`(\bdocker\s+login\b[^|;&\n]*?\s-p\s*)` + quotedValue), "${1}" + redacted},
	{regexp.MustCompile(`(\b(?:curl|wget)\b[^|;&\n]*?\s(?:-u|--user)(?:=|\s*))` + quotedValue), "${1}" + redacted},
	// NAME=value, NAME: value, "name": "value".
	{regexp.MustCompile(`(\b[A-Za-z0-9_.\-]*` + secretNames + `["']?\s*[:=]\s*)` + quotedValue), "${1}" + redacted},
}

// Redact replaces secret-looking substrings of free text.
func Redact(s string) string {
	for _, p := range textPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return redactShapes(s)
}

// redactShapes masks well-known token shapes and URL credentials.
func redactShapes(s string) string {
	for _, p := range shapePatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}

// stripControls drops control characters and bidi overrides (see
// model.StripControls).
func stripControls(s string, keepLines bool) string { return model.StripControls(s, keepLines) }

// oneLine joins s's words with single spaces and drops the control
// characters left.
func oneLine(s string) string {
	return stripControls(strings.Join(strings.Fields(s), " "), false)
}

// scanLimit bounds the bytes of a command any summary looks at: a summary
// keeps MaxCommand runes, so the rest is never shown (an 8 MiB one-line
// command costs no more than its first bytes).
const scanLimit = 4 << 10

// scanPrefix is s cut to at most scanLimit bytes (on a rune boundary).
func scanPrefix(s string) string { return truncateBytes(s, scanLimit) }

// commandLine is what a summary keeps of a command: its first line, up to
// a heredoc (`<<`: what follows is file content), within scanLimit bytes.
// cut reports that the limit cut it: then its last, partial word is
// dropped, so a secret crossing the limit is not kept in part.
func commandLine(s string) (line string, cut bool) {
	line = scanPrefix(s)
	cut = len(line) < len(s)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line, cut = line[:i], false
	}
	if i := strings.Index(line, "<<"); i >= 0 {
		line, cut = line[:i], false
	}
	if cut {
		line = dropTail(line)
	}
	return line, cut
}

// Command is a shell command or error as an event keeps it: its first
// line only, up to a heredoc, no control characters, redacted (shell
// aware), at most MaxCommand runes.
func Command(s string) string {
	line, cut := commandLine(s)
	return summarize(line, cut)
}

// summarize is a command line redacted, on one line, at most MaxCommand
// runes; cut marks a line cut short.
func summarize(line string, cut bool) string {
	out := oneLine(redactCommand(line))
	if cut {
		out = strings.TrimSpace(out + " …")
	}
	return truncateRunes(out, MaxCommand)
}

// leadingCd matches a command's leading `cd <dir> &&`: agents prefix
// commands with the directory they already run in.
var leadingCd = regexp.MustCompile(`^\s*cd\s+("[^"]*"|'[^']*'|\S+)\s*&&\s*`)

// ShellSummary is a shell command as a tool summary: without a leading
// `cd <dir> &&`, paths under cwd relative, then as Command keeps it.
func ShellSummary(cmd, cwd string) string {
	line, cut := commandLine(cmd)
	return relative(summarize(leadingCd.ReplaceAllString(line, ""), cut), cwd)
}

// Description is an agent's own description of a tool call (metadata, not
// file content) as a summary: one line, redacted, paths under cwd
// relative, at most MaxDescription runes.
func Description(s, cwd string) string {
	return truncateRunes(relative(Redact(oneLine(dropPartialWord(s, scanLimit))), cwd), MaxDescription)
}

// dropPartialWord is s cut to at most n bytes; when cut, without its last
// (partial) word, so a secret crossing the cut is not kept in part.
func dropPartialWord(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return dropTail(truncateBytes(s, n)) + " …"
}

// tailBytes bounds the partial word dropTail drops: longer than any token
// shape it must not leave in part, short enough to keep text without
// spaces (Chinese, Japanese) readable.
const tailBytes = 256

// dropTail is s (cut by a byte limit) without its last word, which the
// cut may have split: up to the last space when there is one within
// tailBytes, else without the last tailBytes.
func dropTail(s string) string {
	if i := strings.LastIndexAny(s, " \t\n"); i >= len(s)-tailBytes {
		return s[:max(i, 0)]
	}
	return truncateBytes(s, len(s)-tailBytes)
}

// relative drops cwd + "/" from paths in s (the checkout reads as relative
// paths); cwd itself alone becomes ".".
func relative(s, cwd string) string {
	if cwd == "" || cwd == "/" || !filepath.IsAbs(cwd) {
		return s
	}
	re := regexp.MustCompile(regexp.QuoteMeta(filepath.ToSlash(cwd)) + `(/|$|[\s"';|&)])`)
	return re.ReplaceAllStringFunc(s, func(m string) string {
		switch next := m[len(m)-len(strings.TrimPrefix(m, filepath.ToSlash(cwd))):]; next {
		case "/":
			return ""
		default:
			return "." + next
		}
	})
}

// Text is prompt or response text as an event keeps it: without control
// characters other than newline and tab, redacted, at most MaxText bytes
// (cut at a character boundary). Only its first MaxText+tailBytes bytes
// are looked at.
func Text(s string) string {
	s = Redact(stripControls(dropPartialWord(s, MaxText+tailBytes), true))
	if len(s) <= MaxText {
		return s
	}
	cut := MaxText - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:graphemeCut(s, cut)] + "…"
}

// cleanEvent strips control characters from every string field of a
// parsed event (summary and text are already clean) but the cwd and file
// paths, bounds identifiers and maps an unexpected status to unknown: the
// event as the spool may carry it. Paths keep their identity (`a\nb.go`
// is not `ab.go`) for matching and storage; the UI escapes them when it
// shows them.
func cleanEvent(ev Event) Event {
	for _, f := range []*string{&ev.SessionID, &ev.TurnKey, &ev.Name, &ev.Tool, &ev.ToolUseID, &ev.AgentID, &ev.AgentType, &ev.Launched} {
		*f = truncateBytes(stripControls(*f, false), maxIdent)
	}
	for i := range ev.Background {
		ev.Background[i] = truncateBytes(stripControls(ev.Background[i], false), maxIdent)
	}
	if !validStatus[ev.Status] {
		ev.Status = StatusUnknown
	}
	return ev
}

func cleanEvents(evs []Event) []Event {
	for i := range evs {
		evs[i] = cleanEvent(evs[i])
	}
	return evs
}

// truncateBytes cuts s to at most n bytes on a rune boundary.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// truncateRunes cuts s to at most n runes, the last one "…", at a
// grapheme cluster boundary (an accent or a joined emoji is never split),
// without converting all of s.
func truncateRunes(s string, n int) string {
	i, count := 0, 0
	for i < len(s) && count < n {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		count++
	}
	if i == len(s) {
		return s
	}
	i = 0
	for count = 0; count < n-1; count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:graphemeCut(s, i)] + "…"
}

// graphemeCut moves the cut i in s back to a boundary between visible
// characters: never before a combining mark, variation selector, emoji
// modifier or joiner, never after a joiner, never inside a flag (a pair of
// regional indicators). Stdlib only, an approximation of UAX #29.
func graphemeCut(s string, i int) int {
	for i > 0 {
		next, _ := utf8.DecodeRuneInString(s[i:])
		prev, _ := utf8.DecodeLastRuneInString(s[:i])
		if !(i < len(s) && extends(next)) && prev != zwj {
			break
		}
		i -= utf8.RuneLen(prev)
	}
	if i < len(s) {
		if next, _ := utf8.DecodeRuneInString(s[i:]); isRegional(next) {
			k := 0
			for j := i; j > 0; k++ {
				r, size := utf8.DecodeLastRuneInString(s[:j])
				if !isRegional(r) {
					break
				}
				j -= size
			}
			if k%2 == 1 {
				i -= utf8.RuneLen('\U0001F1E6')
			}
		}
	}
	return i
}

const zwj = '\u200d'

// extends: r belongs to the character before it.
func extends(r rune) bool {
	return r == zwj || unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc) || r >= 0x1f3fb && r <= 0x1f3ff
}

func isRegional(r rune) bool { return r >= 0x1f1e6 && r <= 0x1f1ff }

// absPath makes p absolute against cwd and cleans it ("" stays "").
func absPath(p, cwd string) string {
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) && cwd != "" {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

// change builds a PathChange, flagged when the policy excludes it.
func change(p, from string, op Op, opt Options) PathChange {
	c := PathChange{Path: p, Op: op, From: from}
	c.Excluded = excluded(opt.Policy, p) || (from != "" && excluded(opt.Policy, from))
	return c
}

// excluded matches the whole absolute path, so both "*.pem" (base name)
// and "**/secrets/**" (any directory) patterns apply.
func excluded(p snapshot.Policy, path string) bool {
	if len(p.Exclude) == 0 {
		return false
	}
	name := strings.TrimPrefix(filepath.ToSlash(path), "/")
	out, _ := p.Classify(name, 0, nil)
	return out == snapshot.Excluded
}
