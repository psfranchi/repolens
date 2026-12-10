package snapshot

import (
	"bytes"
	"testing"
)

func TestDefaultExclude(t *testing.T) {
	tests := []struct{ pattern, positive, negative string }{
		{".env", "app/.env", "app/.envrc"},
		{".env.*", "app/.env.local", "app/environment.go"},
		{"*.pem", "app/cert.pem", "app/cert.pem.go"},
		{"*.key", "app/private.key", "src/key.go"},
		{"*.p12", "app/cert.p12", "app/cert.p12.go"},
		{"*.pfx", "app/cert.pfx", "app/cert.pfx.go"},
		{"*.jks", "app/cert.jks", "app/cert.jks.go"},
		{"*.keystore", "app/cert.keystore", "app/cert.keystore.go"},
		{"*.kdbx", "app/passwords.kdbx", "app/passwords.kdbx.go"},
		{"id_rsa*", "app/id_rsa.pub", "app/id_test.go"},
		{"id_dsa*", "app/id_dsa", "app/my_id_dsa"},
		{"id_ecdsa*", "app/id_ecdsa.pub", "app/my_id_ecdsa"},
		{"id_ed25519*", "app/id_ed25519", "app/my_id_ed25519"},
		{".netrc", "app/.netrc", "app/.netrc.go"},
		{".npmrc", "app/.npmrc", "app/.npmrc.go"},
		{".pypirc", "app/.pypirc", "app/.pypirc.go"},
		{"*credentials*", "app/my_credentials.json", "credentials/readme.md"},
		{"*.tfstate", "app/main.tfstate", "app/main.tfstate.go"},
		{"*.tfvars", "app/main.tfvars", "app/main.tfvars.go"},
		{"**/secrets/**", "app/secrets/deep/file", "app/secrets.go"},
		{"**/.secrets/**", ".secrets/file", "app/.secrets.go"},
		{"**/.ssh/**", "app/.ssh/deep/file", "app/ssh/file"},
		{"**/.aws/**", ".aws/file", "app/aws/file"},
		{".envrc", "app/.envrc", "app/envrc.go"},
		{"*.tfstate.*", "app/terraform.tfstate.backup", "app/tfstate.go"},
		{"*.tfvars.json", "app/x.tfvars.json", "app/tfvars.json"},
		{".pgpass", "app/.pgpass", "app/pgpass.go"},
		{".htpasswd", "app/.htpasswd", "app/htpasswd.go"},
		{"*.ovpn", "app/client.ovpn", "app/ovpn.go"},
		{"kubeconfig", "app/kubeconfig", "app/kubeconfig.go"},
		{"**/.kube/**", ".kube/config", "app/kube/config"},
		{"**/.docker/config.json", ".docker/config.json", "app/docker/config.json"},
		{"**/.gnupg/**", "home/.gnupg/pubring.kbx", "app/gnupg.go"},
		{"*secret*.json", "app/sa-secret.json", "app/secret_santa.go"},
		{"*secret*.yml", "config/secrets.yml", "app/secrets.go"},
		{"*secret*.yaml", "config/client-secret.yaml", "app/secretary.go"},
		{"*secret*.toml", "config/secrets.toml", "app/secret.go"},
		{"*secret*.env", "app/secrets.env", "app/secrets.go"},
		{"*.gpg", "app/backup.gpg", "app/gpg.go"},
	}
	if len(tests) != len(DefaultExclude) {
		t.Fatalf("covered %d of %d default patterns", len(tests), len(DefaultExclude))
	}
	policy := Policy{Exclude: DefaultExclude}
	for i, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			if DefaultExclude[i] != tt.pattern {
				t.Fatalf("default pattern = %q, want %q", DefaultExclude[i], tt.pattern)
			}
			if !matchGlob(tt.pattern, tt.positive) || matchGlob(tt.pattern, tt.negative) {
				t.Fatalf("want match for %q and no match for %q", tt.positive, tt.negative)
			}
		})
	}
	for _, name := range []string{"id_test.go", "environment.go", "keys.go", "src/key.go", "secrets.go", "secret_santa.go", "kube.go", "docker/config.json"} {
		if outcome, pattern := policy.Classify(name, 0, nil); outcome != Stored {
			t.Errorf("%q classified as %q by %q", name, outcome, pattern)
		}
	}
}

// Exclusion must not depend on case: macOS and Windows checkouts are usually
// case-insensitive, and .ENV is as secret as .env.
func TestDefaultExcludeIgnoresCase(t *testing.T) {
	policy := Policy{MaxFileBytes: 10, Exclude: DefaultExclude}
	for _, name := range []string{
		".ENV", ".Env.local", "Prod.PEM", "ID_RSA", "Credentials.json",
		"aws/CREDENTIALS", ".SSH/id", "Secrets/a.txt", "app/.AWS/config",
		"KubeConfig", ".Docker/Config.JSON", "x.TFVARS.json", "Terraform.TFState.backup",
	} {
		if outcome, _ := policy.Classify(name, 1, []byte("x")); outcome != Excluded {
			t.Errorf("%q classified as %q, want excluded", name, outcome)
		}
	}
	if outcome, _ := (Policy{MaxFileBytes: 10, Exclude: []string{"Private/**"}}).Classify("private/a", 1, nil); outcome != Excluded {
		t.Errorf("user pattern case: got %q", outcome)
	}
}

func TestMatchGlob(t *testing.T) {
	for _, tt := range []struct {
		pattern, name string
		want          bool
	}{
		{"**/file", "file", true},
		{"**/file", "a/b/file", true},
		{"a/**/file", "a/file", true},
		{"a/**/file", "a/b/c/file", true},
		{"a/**/file", "x/a/b/file", false},
		{"a/**", "a", true},
		{"a/**", "a/b/c", true},
		{"a/**", "ab/c", false},
		{"a/*/file", "a/b/c/file", false},
		{"a/?/file", "a/b/c/file", false},
		{"a/?/file", "a/b/file", true},
		{"file?", "a/b/file1", true},
		{"file?", "a/file12", false},
		{"a/[ab]", "a/[ab]", true},
		{"a/[ab]", "a/b", false},
	} {
		t.Run(tt.pattern+"/"+tt.name, func(t *testing.T) {
			if got := matchGlob(tt.pattern, tt.name); got != tt.want {
				t.Errorf("matchGlob(%q, %q) = %t, want %t", tt.pattern, tt.name, got, tt.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	p := Policy{MaxFileBytes: 9000, Exclude: []string{".env", ".env*"}}
	head := bytes.Repeat([]byte{'a'}, 8001)
	for _, tt := range []struct {
		name, path string
		size       int64
		nul        int
		want       Outcome
		pattern    string
	}{
		{"exclude before size and binary", "app/.env", 9001, 0, Excluded, ".env"},
		{"size before binary", "file", 9001, 0, TooLarge, ""},
		{"last inspected byte", "file", 9000, 7999, Binary, ""},
		{"first skipped byte", "file", 9000, 8000, Stored, ""},
		{"empty head", "file", 0, -1, Stored, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var data []byte
			if tt.nul >= 0 {
				data = bytes.Clone(head)
				data[tt.nul] = 0
			}
			got, pattern := p.Classify(tt.path, tt.size, data)
			if got != tt.want || pattern != tt.pattern {
				t.Errorf("Classify = (%q, %q), want (%q, %q)", got, pattern, tt.want, tt.pattern)
			}
		})
	}
}
