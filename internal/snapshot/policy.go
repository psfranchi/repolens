package snapshot

import (
	"bytes"
	"path"
	"strings"
)

type Outcome string

const (
	Stored   Outcome = "stored"
	Excluded Outcome = "excluded"
	Binary   Outcome = "binary"
	TooLarge Outcome = "too_large"
)

type Policy struct {
	MaxFileBytes int64
	Exclude      []string
}

var DefaultExclude = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks",
	"*.keystore", "*.kdbx", "id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*",
	".netrc", ".npmrc", ".pypirc", "*credentials*", "*.tfstate", "*.tfvars",
	"**/secrets/**", "**/.secrets/**", "**/.ssh/**", "**/.aws/**",
	".envrc", "*.tfstate.*", "*.tfvars.json", ".pgpass", ".htpasswd", "*.ovpn",
	"kubeconfig", "**/.kube/**", "**/.docker/config.json", "**/.gnupg/**",
	"*secret*.json", "*secret*.yml", "*secret*.yaml", "*secret*.toml",
	"*secret*.env", "*.gpg",
}

// Classify matches exclusions case-insensitively: checkouts on macOS and
// Windows usually are, and .ENV is as sensitive as .env.
func (p Policy) Classify(name string, size int64, head []byte) (Outcome, string) {
	lower := strings.ToLower(name)
	for _, pattern := range p.Exclude {
		if matchGlob(strings.ToLower(pattern), lower) {
			return Excluded, pattern
		}
	}
	if size > p.MaxFileBytes {
		return TooLarge, ""
	}
	if bytes.IndexByte(head[:min(len(head), 8000)], 0) >= 0 {
		return Binary, ""
	}
	return Stored, ""
}

// Quote syntax that path.Match supports beyond * and ?.
var literalGlob = strings.NewReplacer(`\`, `\\`, "[", `\[`)

func matchSegment(pattern, name string) bool {
	matched, _ := path.Match(literalGlob.Replace(pattern), name)
	return matched
}

func matchGlob(pattern, name string) bool {
	if !strings.Contains(pattern, "/") {
		return matchSegment(pattern, path.Base(name))
	}

	segments := strings.Split(name, "/")
	// matched[i] tracks whether the pattern so far matches the first i segments.
	matched := make([]bool, len(segments)+1)
	matched[0] = true
	for _, part := range strings.Split(pattern, "/") {
		if part == "**" {
			for i := 1; i < len(matched); i++ {
				matched[i] = matched[i] || matched[i-1]
			}
			continue
		}
		for i := len(segments); i > 0; i-- {
			matched[i] = matched[i-1] && matchSegment(part, segments[i-1])
		}
		matched[0] = false
	}
	return matched[len(segments)]
}
