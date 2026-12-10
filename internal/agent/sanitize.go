package agent

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/psfranchi/repolens/internal/snapshot"
)

// Limits of what an event keeps.
const (
	MaxCommand = 200     // runes of a shell command or error summary
	MaxText    = 4 << 10 // bytes of prompt or response text
	redacted   = "[REDACTED]"
)

// Options configure parsing.
type Options struct {
	// Text keeps prompt and response text (redacted, capped at MaxText).
	Text bool
	// Policy flags reported paths matching its exclusions.
	Policy snapshot.Policy
}

// secretPatterns are best-effort: well-known token shapes and
// assignments to secret-looking names.
var secretPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`sk-[A-Za-z0-9_\-]{8,}`), redacted},
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{16,}`), redacted},
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{16,}`), redacted},
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), redacted},
	{regexp.MustCompile(`xox[bpas]-[A-Za-z0-9\-]+`), redacted},
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=\-]+`), "${1}" + redacted},
	{regexp.MustCompile(`(?i)(--password[= ]\s*)\S+`), "${1}" + redacted},
	{regexp.MustCompile(`(\b[A-Z0-9_]*(?:TOKEN|SECRET|KEY|PASSWORD|PASSWD)\s*=\s*)("[^"]*"|'[^']*'|\S+)`), "${1}" + redacted},
	{regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`), "${1}" + redacted + "@"}, // URL userinfo
}

// Redact replaces secret-looking substrings.
func Redact(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}

// Command is a shell command or error as an event keeps it: one line,
// redacted, at most MaxCommand runes.
func Command(s string) string {
	s = strings.Join(strings.Fields(Redact(s)), " ")
	return truncateRunes(s, MaxCommand)
}

// Text is prompt or response text as an event keeps it: redacted, at most
// MaxText bytes (on a rune boundary).
func Text(s string) string {
	s = Redact(s)
	if len(s) <= MaxText {
		return s
	}
	cut := MaxText - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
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
