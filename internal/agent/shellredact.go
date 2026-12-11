package agent

import (
	"path"
	"regexp"
	"strings"
)

// Shell-aware redaction of one command line. The line is split into words
// the way a POSIX shell would (quotes, backslash escapes), so a sensitive
// value is masked whole however it is quoted, and short options count
// only for the executable that owns them (`curl -u` is a credential,
// `rsync -u` is not).

// shellWord is one word of a command line: its bytes in the line and its
// value with quotes and escapes removed. op marks a control operator
// (`|`, `&`, `;`, `(`, `)`), which ends a simple command.
type shellWord struct {
	start, end int
	val        string
	op         bool
}

// shellWords splits line into words and control operators. An unclosed
// quote runs to the end of the line.
func shellWords(line string) []shellWord {
	var words []shellWord
	var val strings.Builder
	start := -1
	flush := func(end int) {
		if start >= 0 {
			words = append(words, shellWord{start: start, end: end, val: val.String()})
			start = -1
			val.Reset()
		}
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			flush(i)
			continue
		case c == '|' || c == '&' || c == ';' || c == '(' || c == ')':
			flush(i)
			words = append(words, shellWord{start: i, end: i + 1, val: string(c), op: true})
			continue
		case c == '<' || c == '>':
			flush(i)
			continue
		}
		if start < 0 {
			start = i
		}
		switch c {
		case '\\':
			if i+1 < len(line) {
				i++
				val.WriteByte(line[i])
			}
		case '\'':
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				j = len(line) - i - 1
			}
			val.WriteString(line[i+1 : i+1+j])
			i += j + 1
		case '"':
			i++
			for ; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' && i+1 < len(line) && strings.IndexByte("\"\\$`", line[i+1]) >= 0 {
					i++
				}
				val.WriteByte(line[i])
			}
		default:
			val.WriteByte(c)
		}
	}
	flush(len(line))
	return words
}

// Patterns on a single word's value.
var (
	assignName  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=`)
	secretName  = regexp.MustCompile(`^[A-Za-z0-9_.\-]*` + secretNames + `$`)
	secretFlag  = regexp.MustCompile(`(?i)^--(?:[a-z0-9]+[_-])*(?:token|api[_-]?key|secret|password|passwd|auth)$`)
	headerWord  = regexp.MustCompile(`(?s)^\s*([A-Za-z0-9_\-]+)\s*:(\s*)(.*)$`)
	authScheme  = regexp.MustCompile(`(?i)^(?:basic|bearer|token|digest|negotiate|ntlm|aws4-hmac-sha256)\s+`)
	tokenShaped = regexp.MustCompile(`^[A-Za-z0-9._~+/=\-]{16,}$`)
	// NAME=value or "name": "value" inside a word (form data, JSON), after
	// a separator; a `:` pair needs a space or a token-shaped value, so
	// `/tmp/token:fixture` (a path) stays.
	wordKV = regexp.MustCompile(`(^|[\s{,;&?/])(["']?[A-Za-z0-9_.\-]*` + secretNames + `["']?\s*([:=])(\s*))("[^"]*"|'[^']*'|[^"',;&}]+)`)
)

// Short options that take a secret, by owning executable. "attached"
// options are secret only with the value in the same word (`mysql -pX`:
// a bare `-p` prompts and the next word is the database).
var secretShort = map[string]struct {
	next, attached string // option letters
}{
	"curl":         {next: "uU", attached: "uU"},
	"wget":         {next: "u", attached: "u"},
	"mysql":        {attached: "p"},
	"mariadb":      {attached: "p"},
	"mysqldump":    {attached: "p"},
	"mysqladmin":   {attached: "p"},
	"docker login": {next: "p", attached: "p"},
	"podman login": {next: "p", attached: "p"},
	"sshpass":      {next: "p", attached: "p"},
	"redis-cli":    {next: "a", attached: "a"},
}

// secretLong are long options of an executable that take a secret but do
// not end in a secret-looking name.
var secretLong = map[string][]string{
	"curl": {"--user", "--proxy-user"},
	"wget": {"--user"},
}

// owners are the executables whose options are interpreted.
var owners = map[string]bool{"curl": true, "wget": true, "mysql": true, "mariadb": true, "mysqldump": true,
	"mysqladmin": true, "docker": true, "podman": true, "sshpass": true, "redis-cli": true, "git": true}

// redactCommand masks secret values in one command line: values of
// secret-looking assignments, options and headers, then well-known token
// shapes anywhere. A git commit message (`-m`) keeps its words: only
// token shapes are masked in it.
func redactCommand(line string) string {
	words := shellWords(line)
	var b strings.Builder
	last, owner := 0, ""
	next := 0 // 1: the next word is a secret, 2: it is a message
	for _, w := range words {
		if w.op {
			owner, next = "", 0
			continue
		}
		masked, ok := "", false
		switch next {
		case 1: // the value of a secret option
			masked, ok, next = redacted, true, 0
		case 2: // a commit message: token shapes only
			next = 0
		default:
			masked, ok, next = redactWord(w.val, owner)
			if !ok && next == 0 {
				owner = nextOwner(owner, w.val)
			}
		}
		if ok {
			b.WriteString(line[last:w.start])
			b.WriteString(requote(line[w.start:w.end], masked))
			last = w.end
		}
	}
	b.WriteString(line[last:])
	return redactShapes(b.String())
}

// nextOwner is the executable whose options follow word: word itself
// when it names one (by base name), `docker login` after `login`.
func nextOwner(owner, word string) string {
	if base := path.Base(word); owners[base] {
		return base
	}
	if (owner == "docker" || owner == "podman") && word == "login" {
		return owner + " login"
	}
	return owner
}

// requote is val quoted the way raw (the word it replaces) starts.
func requote(raw, val string) string {
	if q := raw[0]; q == '\'' || q == '"' {
		return string(q) + val + string(q)
	}
	return val
}

// redactWord is the word val with its secret masked (ok: something was)
// and what the next word is: 0 an ordinary word, 1 a secret, 2 a message.
func redactWord(val, owner string) (masked string, ok bool, next int) {
	short := secretShort[owner]
	if owner == "git" {
		switch {
		case val == "--message" || isCluster(val, "m"):
			return "", false, 2
		case strings.HasPrefix(val, "--message="), strings.HasPrefix(val, "-m"):
			return "", false, 0
		}
	}
	if m := assignName.FindStringSubmatch(val); m != nil && secretName.MatchString(m[1]) {
		return m[0] + redacted, true, 0
	}
	if strings.HasPrefix(val, "--") {
		name, value, hasValue := strings.Cut(val, "=")
		secret := secretFlag.MatchString(name)
		for _, f := range secretLong[owner] {
			secret = secret || name == f
		}
		switch {
		case secret && hasValue:
			return name + "=" + redacted, true, 0
		case secret:
			return "", false, 1
		case name == "--header" && hasValue:
			if h, ok := redactHeader(value); ok {
				return name + "=" + h, true, 0
			}
		}
		return "", false, 0
	}
	if len(val) >= 2 && val[0] == '-' && val[1] != '-' {
		switch {
		case isCluster(val, short.next):
			return "", false, 1
		case len(val) > 2 && strings.IndexByte(short.attached, val[1]) >= 0:
			return val[:2] + redacted, true, 0
		case strings.HasPrefix(val, "-H") && len(val) > 2:
			if h, ok := redactHeader(val[2:]); ok {
				return "-H" + h, true, 0
			}
		}
		return "", false, 0
	}
	if h, ok := redactHeader(val); ok {
		return h, true, 0
	}
	if out := redactKV(val); out != val {
		return out, true, 0
	}
	if !strings.Contains(strings.ToLower(val), "bearer") { // cheap checks first: words can be long
		return "", false, 0
	}
	if out := bearer.ReplaceAllString(val, "${1}"+redacted); out != val {
		return out, true, 0
	}
	return "", false, 0
}

// isCluster: val is short options ending in one of letters (`-u`, `-su`).
func isCluster(val, letters string) bool {
	if letters == "" || len(val) < 2 || val[0] != '-' || val[1] == '-' || strings.IndexByte(letters, val[len(val)-1]) < 0 {
		return false
	}
	for _, c := range val[1:] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// redactHeader masks the whole value of an Authorization header (its
// scheme stays) or of a header with a secret-looking name. A secret name
// with a value glued to the colon (`token:x`, often a path) counts only
// when the value is token shaped.
func redactHeader(val string) (string, bool) {
	if !strings.Contains(val, ":") {
		return "", false
	}
	m := headerWord.FindStringSubmatch(val)
	if m == nil {
		return "", false
	}
	name, space, value := m[1], m[2], m[3]
	prefix := val[:len(val)-len(value)]
	if n := strings.ToLower(name); n == "authorization" || n == "proxy-authorization" {
		return prefix + authScheme.FindString(value) + redacted, true
	}
	if !secretName.MatchString(name) || value == "" || (space == "" && !tokenLike(value)) {
		return "", false
	}
	return prefix + redacted, true
}

// tokenLike: v looks like a credential (long, one word, with a digit).
func tokenLike(v string) bool {
	return tokenShaped.MatchString(v) && strings.ContainsAny(v, "0123456789")
}

// redactKV masks secret-looking key/value pairs inside a word; a `:` pair
// needs a space or a token-shaped value, as in redactHeader.
func redactKV(val string) string {
	if !strings.ContainsAny(val, "=:") {
		return val
	}
	return wordKV.ReplaceAllStringFunc(val, func(m string) string {
		s := wordKV.FindStringSubmatch(m)
		if s[3] == ":" && s[4] == "" && !tokenLike(strings.Trim(s[5], `"'`)) {
			return m
		}
		return s[1] + s[2] + redacted
	})
}
