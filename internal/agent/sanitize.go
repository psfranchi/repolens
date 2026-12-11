package agent

import (
	"path/filepath"
	"regexp"
	"strings"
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

// secretPatterns are best-effort: well-known token shapes, secret-looking
// names given a value (`=`, `:`, flags) and credentials in URLs and
// headers. Order matters: headers before the bare bearer rule.
var secretPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	// Private key blocks: the rest of the text after BEGIN when no END.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), redacted},
	{regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{5,}\.eyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]*`), redacted}, // JWT
	{regexp.MustCompile(`sk-[A-Za-z0-9_\-]{8,}`), redacted},
	{regexp.MustCompile(`\b[sr]k_(?:live|test)_[A-Za-z0-9]{8,}`), redacted},
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{16,}`), redacted},
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{16,}`), redacted},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{16,}`), redacted},
	{regexp.MustCompile(`\bnpm_[A-Za-z0-9]{20,}`), redacted},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{30,}`), redacted},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}`), redacted},
	{regexp.MustCompile(`xox[bpas]-[A-Za-z0-9\-]+`), redacted},
	// Authorization: <scheme> <credentials>, then a bare bearer token.
	{regexp.MustCompile(`(?i)(authorization\s*:\s*)((?:basic|bearer|token|digest|negotiate)\s+)?[A-Za-z0-9._~+/=\-]+`), "${1}${2}" + redacted},
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=\-]+`), "${1}" + redacted},
	// --token X, --api-key=X, --password X ...
	{regexp.MustCompile(`(?i)(--(?:[a-z0-9]+[_-])*(?:token|api[_-]?key|secret|password|passwd|auth)(?:=|\s+))("[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redacted},
	// mysql -pSECRET, docker login -p SECRET (-P is a port).
	{regexp.MustCompile(`(\b(?:mysql|mariadb|mysqldump|mysqladmin)\b[^|;&]*?\s-p)([^\s|;&]+)`), "${1}" + redacted},
	{regexp.MustCompile(`(\bdocker\s+login\b[^|;&]*?\s-p\s*)([^\s|;&]+)`), "${1}" + redacted},
	// curl -u user:pass, --user user:pass (the user stays).
	{regexp.MustCompile(`((?:^|\s)(?:-u|--user)(?:=|\s*))([^\s:'"]+):([^\s'"]+)`), "${1}${2}:" + redacted},
	// NAME=value, NAME: value, "name": "value".
	{regexp.MustCompile(`(\b[A-Za-z0-9_.\-]*` + secretNames + `["']?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s"',;]+)`), "${1}" + redacted},
	// URL userinfo, up to the last @ before the path.
	{regexp.MustCompile(`(://)[^/\s@]*:[^/\s]*@`), "${1}" + redacted + "@"},
}

// Redact replaces secret-looking substrings.
func Redact(s string) string {
	for _, p := range secretPatterns {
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

// Command is a shell command or error as an event keeps it: its first
// line only, up to a heredoc (`<<`: what follows is file content), no
// control characters, redacted, at most MaxCommand runes.
func Command(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, "<<"); i >= 0 {
		s = s[:i]
	}
	return truncateRunes(Redact(oneLine(s)), MaxCommand)
}

// leadingCd matches a command's leading `cd <dir> &&`: agents prefix
// commands with the directory they already run in.
var leadingCd = regexp.MustCompile(`^\s*cd\s+("[^"]*"|'[^']*'|\S+)\s*&&\s*`)

// ShellSummary is a shell command as a tool summary: without a leading
// `cd <dir> &&`, paths under cwd relative, then as Command keeps it.
func ShellSummary(cmd, cwd string) string {
	return relative(Command(leadingCd.ReplaceAllString(cmd, "")), cwd)
}

// Description is an agent's own description of a tool call (metadata, not
// file content) as a summary: one line, redacted, paths under cwd
// relative, at most MaxDescription runes.
func Description(s, cwd string) string {
	return truncateRunes(relative(Redact(oneLine(s)), cwd), MaxDescription)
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
// (on a rune boundary).
func Text(s string) string {
	s = Redact(stripControls(s, true))
	if len(s) <= MaxText {
		return s
	}
	cut := MaxText - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// cleanEvent strips control characters from every string field of a
// parsed event (summary and text are already clean), bounds identifiers
// and maps an unexpected status to unknown: the event as the spool may
// carry it.
func cleanEvent(ev Event) Event {
	for _, f := range []*string{&ev.SessionID, &ev.TurnKey, &ev.Name, &ev.Tool, &ev.ToolUseID, &ev.AgentID, &ev.AgentType, &ev.Launched} {
		*f = truncateBytes(stripControls(*f, false), maxIdent)
	}
	ev.Cwd = stripControls(ev.Cwd, false)
	for i := range ev.Background {
		ev.Background[i] = truncateBytes(stripControls(ev.Background[i], false), maxIdent)
	}
	for i := range ev.Paths {
		ev.Paths[i].Path = stripControls(ev.Paths[i].Path, false)
		ev.Paths[i].From = stripControls(ev.Paths[i].From, false)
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

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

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
