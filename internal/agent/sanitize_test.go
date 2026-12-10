package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/snapshot"
)

func TestRedact(t *testing.T) {
	// Token shapes are built at run time so the source holds no
	// secret-looking literals.
	tok := func(prefix string, n int) string { return prefix + strings.Repeat("a1B2", n)[:n] }
	for _, tc := range []struct{ in, want string }{
		{"curl -H 'Authorization: Bearer " + tok("", 24) + "' x", "curl -H 'Authorization: Bearer [REDACTED]' x"},
		{"export OPENAI_API_KEY=" + tok("sk-", 30), "export OPENAI_API_KEY=[REDACTED]"},
		{"echo " + tok("sk-proj-", 20), "echo [REDACTED]"},
		{"git clone https://user:" + tok("", 12) + "@example.com/r.git", "git clone https://[REDACTED]@example.com/r.git"},
		{"gh auth " + tok("ghp_", 36), "gh auth [REDACTED]"},
		{"x " + tok("github_pat_", 30), "x [REDACTED]"},
		{"aws " + "AKIA" + strings.Repeat("Z", 16), "aws [REDACTED]"},
		{"slack " + tok("xoxb-", 20), "slack [REDACTED]"},
		{"mysql --password=hunter2 db", "mysql --password=[REDACTED] db"},
		{"mysql --password hunter2 db", "mysql --password [REDACTED] db"},
		{`DB_PASSWORD="two words" run`, "DB_PASSWORD=[REDACTED] run"},
		{"GITHUB_TOKEN=abc SECRET=x make", "GITHUB_TOKEN=[REDACTED] SECRET=[REDACTED] make"},
		{"monkey=banana go test ./...", "monkey=banana go test ./..."}, // lower-case names are not env secrets
		{"git status --porcelain", "git status --porcelain"},
	} {
		if got := Redact(tc.in); got != tc.want {
			t.Errorf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCommandAndText(t *testing.T) {
	long := strings.Repeat("é", 300)
	if got := Command("echo   a\t\tb " + long + "\nnext"); len([]rune(got)) != MaxCommand || !strings.HasPrefix(got, "echo a b é") || !strings.HasSuffix(got, "…") {
		t.Errorf("Command: %d runes %q", len([]rune(got)), got[:20])
	}
	if got := Command("short"); got != "short" {
		t.Errorf("Command(short) = %q", got)
	}
	// A secret straddling the cut is redacted before truncation.
	secret := strings.Repeat("x", MaxCommand-10) + " TOKEN=" + strings.Repeat("s", 50)
	if got := Command(secret); strings.Contains(got, "sss") {
		t.Errorf("secret survived truncation: %q", got)
	}
	text := Text(strings.Repeat("ü", MaxText))
	if len(text) > MaxText || !strings.HasSuffix(text, "…") || !utf8Valid(text) {
		t.Errorf("Text: %d bytes", len(text))
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "?") == s }

func TestExcludedPaths(t *testing.T) {
	cfg := snapshot.Defaults()
	opt := Options{Policy: cfg.Policy()}
	for p, want := range map[string]bool{
		"/work/repo/.env":                true,
		"/work/repo/config/secrets/a.go": true,
		"/work/repo/tls/server.PEM":      true,
		"/work/repo/main.go":             false,
	} {
		if got := change(p, "", OpUpdate, opt).Excluded; got != want {
			t.Errorf("%s excluded = %v, want %v", p, got, want)
		}
	}
	if !change("/work/repo/new.txt", "/work/repo/.env", OpRename, opt).Excluded {
		t.Error("rename from an excluded path is excluded")
	}
}

func TestPatchPaths(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		want        []PathChange
	}{
		{"empty", "", nil},
		{"headers only, hunks ignored", "*** Begin Patch\n*** Add File: a.txt\n+*** Delete File: fake\n*** Update File: /abs/b.go\n@@\n-x\n+y\n*** End Patch",
			[]PathChange{{Path: "/w/a.txt", Op: OpAdd}, {Path: "/abs/b.go", Op: OpUpdate}}},
		{"rename", "*** Update File: old.go\r\n*** Move to: dir/new.go\r\n@@\n",
			[]PathChange{{Path: "/w/dir/new.go", Op: OpRename, From: "/w/old.go"}}},
		{"move without update ignored", "*** Move to: x.go\n*** Delete File: gone.txt\n",
			[]PathChange{{Path: "/w/gone.txt", Op: OpDelete}}},
		{"last op wins", "*** Add File: a\n*** Delete File: a\n",
			[]PathChange{{Path: "/w/a", Op: OpDelete}}},
		{"bad headers", "*** Add File:\n*** Frobnicate File: x\n** Add File: y\n", nil},
		{"dot segments cleaned", "*** Update File: ./src/../main.go\n", []PathChange{{Path: "/w/main.go", Op: OpUpdate}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("unix paths")
			}
			if got := PatchPaths(tc.patch, "/w", Options{}); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRoots(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "sub", RootsFile)
	if _, err := LoadRoots(file); !os.IsNotExist(err) {
		t.Fatalf("missing roots: %v", err)
	}
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "a", "nested")
	if err := WriteRoots(file, Roots{{Path: b}, {Path: a}, {Path: a + string(filepath.Separator), AgentText: true}, {Path: ""}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(file); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("roots file: %v %v", fi, err)
	}
	r, err := LoadRoots(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Roots{{Path: a, AgentText: true}, {Path: b}}); !reflect.DeepEqual(r, want) {
		t.Fatalf("roots = %+v, want %+v", r, want)
	}
	for _, tc := range []struct {
		dir  string
		want string
	}{
		{a, a},
		{filepath.Join(a, "src"), a},
		{filepath.Join(b, "x"), b},
		{a + "bc", ""}, // a prefix of the name is not inside
		{dir, ""},
		{"", ""},
	} {
		got, ok := r.Match(tc.dir)
		if got.Path != tc.want || ok != (tc.want != "") {
			t.Errorf("Match(%q) = %q %v, want %q", tc.dir, got.Path, ok, tc.want)
		}
	}
	os.WriteFile(file, []byte("{"), 0o600)
	if _, err := LoadRoots(file); err == nil {
		t.Error("corrupt roots file read without error")
	}
	if ents, _ := os.ReadDir(filepath.Dir(file)); len(ents) != 1 {
		t.Errorf("temp files left: %v", ents)
	}
}
