package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/store"
)

// Every test here uses the harness's temporary HOME (and CODEX_HOME): the
// user's real hook configs are never touched.

const herdrClaude = `{
  "model": "opus",
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "bash \"$HOME/.claude/herdr.sh\" 2>/dev/null \u0026\u0026 echo ok \/x"
          }
        ]
      }
    ]
  }
}
`

// hooksHarness is a harness whose hook commands run a binary named
// repolens (the test binary is not one: entries would not count as ours).
func hooksHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	exe := filepath.Join(h.env["HOME"], "bin", "repolens")
	writeFile(t, exe, "#!/bin/sh\n")
	original := ingestExecutable
	t.Cleanup(func() { ingestExecutable = original })
	ingestExecutable = func() (string, error) { return exe, nil }
	return h
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHooksInstallClaudeUser(t *testing.T) {
	h := hooksHarness(t)
	file := filepath.Join(h.env["HOME"], ".claude", "settings.json")
	writeFile(t, file, herdrClaude)
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}

	// Dry run: a summary, nothing written.
	if code := h.run("hooks", "install", "--client", "claude", "--dry-run"); code != 0 {
		t.Fatalf("dry run: %d %s", code, h.stderr.String())
	}
	if out := h.stdout.String(); !strings.Contains(out, "would install") || !strings.Contains(out, "+ SessionStart") || !strings.Contains(out, "+ Interrupt") {
		t.Fatalf("dry run output:\n%s", out)
	}
	if readText(t, file) != herdrClaude || exists(file+".repolens.bak") {
		t.Fatal("dry run wrote")
	}
	roots := filepath.Join(h.dataDir(), agent.RootsFile)
	if exists(roots) {
		t.Fatal("dry run wrote roots.json")
	}

	if code := h.run("hooks", "install", "--client", "claude"); code != 0 {
		t.Fatalf("install: %d %s", code, h.stderr.String())
	}
	if _, err := agent.LoadRoots(roots); err != nil { // ingest fails closed without it
		t.Fatalf("install did not write roots.json: %v", err)
	}
	got := readText(t, file)
	if !strings.Contains(got, `"bash \"$HOME/.claude/herdr.sh\" 2>/dev/null \u0026\u0026 echo ok \/x"`) || !strings.Contains(got, `"model": "opus"`) {
		t.Fatalf("existing settings not kept verbatim:\n%s", got)
	}
	if strings.Index(got, "herdr.sh") > strings.Index(got, "ingest --client claude") {
		t.Fatal("RepoLens entry not appended after the existing one")
	}
	if n := strings.Count(got, "ingest --client claude"); n != 10 {
		t.Fatalf("%d RepoLens entries, want 10", n)
	}
	if readText(t, file+".repolens.bak") != herdrClaude {
		t.Fatal("backup is not the previous file")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v, want 0640", fi.Mode().Perm())
	}

	// Idempotent.
	if code := h.run("hooks", "install", "--client", "claude"); code != 0 || !strings.Contains(h.stdout.String(), "already installed") {
		t.Fatalf("second install: %d %s", code, h.stdout.String())
	}
	if readText(t, file) != got {
		t.Fatal("second install changed the file")
	}

	// Remove: only ours.
	if code := h.run("hooks", "remove", "--client", "claude"); code != 0 {
		t.Fatalf("remove: %d %s", code, h.stderr.String())
	}
	after := readText(t, file)
	if strings.Contains(after, "repolens") || !strings.Contains(after, `\u0026\u0026 echo ok \/x`) {
		t.Fatalf("after remove:\n%s", after)
	}
	if !strings.Contains(h.stdout.String(), "- SessionStart") {
		t.Fatalf("remove summary:\n%s", h.stdout.String())
	}
}

func TestHooksInstallCodexHomeAndStatus(t *testing.T) {
	h := hooksHarness(t)
	codexHome := filepath.Join(h.env["HOME"], "codex-home")
	h.env["CODEX_HOME"] = codexHome
	if code := h.run("hooks", "install", "--client", "codex"); code != 0 {
		t.Fatalf("install: %d %s", code, h.stderr.String())
	}
	file := filepath.Join(codexHome, "hooks.json")
	if n := strings.Count(readText(t, file), "ingest --client codex"); n != 8 {
		t.Fatalf("%d entries in %s", n, file)
	}
	if !strings.Contains(h.stdout.String(), "/hooks") {
		t.Fatalf("no trust instruction:\n%s", h.stdout.String())
	}
	if exists(filepath.Join(h.env["HOME"], ".codex")) {
		t.Fatal("wrote ~/.codex although CODEX_HOME is set")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Fatalf("new file mode %v", fi.Mode().Perm())
	}

	// One entry trusted; the hash must never be printed.
	writeFile(t, filepath.Join(codexHome, "config.toml"),
		"[hooks.state.\""+file+":session_start:0:0\"]\ntrusted_hash = \"sha256:feedface\"\n")
	// Agent events recorded by an earlier monitor.
	s, err := store.Open(h.defaultDB(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ev := agent.Event{Provider: agent.Claude, SessionID: "s", Kind: agent.KindSessionStart, RecvAt: time.Now().Add(-90 * time.Second)}
	if _, err := s.IngestEvents(context.Background(), []agent.Record{agent.NewRecord("claude", ev)}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	agent.SpoolIn(h.dataDir()).Append([]agent.Record{agent.NewRecord("codex", ev)})

	if code := h.run("hooks", "status", "--user"); code != 0 {
		t.Fatalf("status: %d %s", code, h.stderr.String())
	}
	out := h.stdout.String()
	for _, want := range []string{
		"claude (user): " + filepath.Join(h.env["HOME"], ".claude", "settings.json"), "not installed (no such file)",
		"codex (user): " + file, "events: 8 of 8 installed", "(ok)", "trust: 1 of 8 entries reviewed",
		"events claude: last 1m ago · 1 recorded", "events codex: last never", "spool: ", "0 dropped",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "feedface") {
		t.Fatalf("status printed a trust hash:\n%s", out)
	}
}

func TestHooksProject(t *testing.T) {
	h := hooksHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "r"))
	if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(repo))
	if code := h.run("hooks", "install", "--client", "claude", "--project"); code != 0 {
		t.Fatalf("claude project: %d %s", code, h.stderr.String())
	}
	if !exists(filepath.Join(repo, ".claude", "settings.local.json")) || exists(filepath.Join(repo, ".claude", "settings.json")) {
		t.Fatal("claude --project must write .claude/settings.local.json only")
	}
	if code := h.run("hooks", "install", "--client", "codex", "--project"); code != 0 {
		t.Fatalf("codex project: %d %s", code, h.stderr.String())
	}
	if !exists(filepath.Join(repo, ".codex", "hooks.json")) || !strings.Contains(h.stderr.String(), "agentic_sync.py") {
		t.Fatalf("codex project: warning %q", h.stderr.String())
	}
	if exists(filepath.Join(h.env["HOME"], ".claude")) || exists(filepath.Join(h.env["HOME"], ".codex")) {
		t.Fatal("--project wrote user configs")
	}
}

func TestHooksUsageErrors(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"hooks"},
		{"hooks", "install"},
		{"hooks", "install", "--client", "cursor"},
		{"hooks", "install", "--client", "claude", "--user", "--project"},
		{"hooks", "frobnicate", "--client", "claude"},
	} {
		if code := h.run(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if exists(filepath.Join(h.env["HOME"], ".claude")) {
		t.Fatal("a refused command wrote")
	}
}

func TestHooksRefuseMalformedConfig(t *testing.T) {
	h := hooksHarness(t)
	file := filepath.Join(h.env["HOME"], ".claude", "settings.json")
	writeFile(t, file, `{"hooks": [`)
	if code := h.run("hooks", "install", "--client", "claude"); code != 2 {
		t.Fatalf("exit %d", code)
	}
	if readText(t, file) != `{"hooks": [` || exists(file+".repolens.bak") {
		t.Fatal("malformed config touched")
	}
}

func TestCommandBinary(t *testing.T) {
	for cmd, want := range map[string]string{
		`'/opt/it'\''s here/repolens' ingest --client claude || true`: "/opt/it's here/repolens",
		`/usr/bin/repolens ingest --client codex`:                     "/usr/bin/repolens",
		`'unterminated`: "",
	} {
		if got := commandBinary(cmd); got != want {
			t.Errorf("%q: %q, want %q", cmd, got, want)
		}
	}
}

func TestAgentTextCommand(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "r"))
	other := gitRepo(t, filepath.Join(t.TempDir(), "o"))
	if code := h.run("add", repo); code != 0 {
		t.Fatalf("add: %s", h.stderr.String())
	}
	if code := h.run("add", "--agent-text", other); code != 0 || !strings.Contains(h.stdout.String(), "agent text on") {
		t.Fatalf("add --agent-text: %d %s", code, h.stderr.String())
	}
	textOf := func() map[string]bool {
		roots, err := agent.LoadRoots(filepath.Join(h.dataDir(), agent.RootsFile))
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, r := range roots {
			m[r.Path] = r.AgentText
		}
		return m
	}
	if got := textOf(); got[resolve(repo)] || !got[resolve(other)] {
		t.Fatalf("roots after add: %v", got)
	}
	if code := h.run("agent-text", repo, "on"); code != 0 {
		t.Fatalf("agent-text on: %d %s", code, h.stderr.String())
	}
	if !textOf()[resolve(repo)] {
		t.Fatal("agent-text on not in roots")
	}
	if code := h.run("agent-text", repo, "off"); code != 0 || !strings.Contains(h.stdout.String(), "stays until purged") {
		t.Fatalf("agent-text off: %d %s", code, h.stdout.String())
	}
	if textOf()[resolve(repo)] {
		t.Fatal("agent-text off not in roots")
	}
	if code := h.run("agent-text", repo, "maybe"); code != 2 {
		t.Fatalf("bad value: exit %d", code)
	}
}

// A symlinked config (dotfiles) is refused unless --follow-symlink, which
// edits the link's target in place and keeps the link (C3).
func TestHooksSymlinkedConfig(t *testing.T) {
	h := hooksHarness(t)
	target := filepath.Join(h.env["HOME"], "dotfiles", "claude-settings.json")
	writeFile(t, target, herdrClaude)
	link := filepath.Join(h.env["HOME"], ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if code := h.run("hooks", "install", "--client", "claude"); code == 0 {
		t.Fatal("installed through a symlink without --follow-symlink")
	}
	if msg := h.stderr.String(); !strings.Contains(msg, target) || !strings.Contains(msg, "--follow-symlink") {
		t.Fatalf("refusal does not point at the target: %q", msg)
	}
	if readText(t, target) != herdrClaude || exists(link+".repolens.bak") {
		t.Fatal("refused install wrote")
	}
	for _, action := range []string{"install", "remove"} {
		if code := h.run("hooks", action, "--client", "claude", "--follow-symlink"); code != 0 {
			t.Fatalf("%s --follow-symlink: %d %s", action, code, h.stderr.String())
		}
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s replaced the link: %v %v", action, fi, err)
		}
	}
	if readText(t, target) != herdrClaude {
		t.Fatalf("install + remove through the link did not round trip:\n%s", readText(t, target))
	}
}

// A config changed by someone else while RepoLens edits it is left alone
// (C3).
func TestHooksAbortOnConcurrentChange(t *testing.T) {
	h := hooksHarness(t)
	file := filepath.Join(h.env["HOME"], ".claude", "settings.json")
	writeFile(t, file, herdrClaude)
	theirs := strings.Replace(herdrClaude, `"opus"`, `"sonnet"`, 1)
	original := hooksBeforePublish
	t.Cleanup(func() { hooksBeforePublish = original })
	hooksBeforePublish = func(path string) {
		if err := os.WriteFile(path, []byte(theirs), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := h.run("hooks", "install", "--client", "claude"); code == 0 {
		t.Fatal("install overwrote a concurrent change")
	}
	if !strings.Contains(h.stderr.String(), "changed while") {
		t.Errorf("message %q", h.stderr.String())
	}
	if readText(t, file) != theirs {
		t.Fatalf("concurrent change lost:\n%s", readText(t, file))
	}
}

// Removing RepoLens entries placed before other Codex hooks warns that
// those need /hooks trust again (C4).
func TestHooksCodexRemoveWarnsAboutTrustShifts(t *testing.T) {
	h := hooksHarness(t)
	codexHome := filepath.Join(h.env["HOME"], "codex-home")
	h.env["CODEX_HOME"] = codexHome
	file := filepath.Join(codexHome, "hooks.json")
	exe, _ := ingestExecutable()
	ours := `{"hooks": [{"type": "command", "command": "'` + exe + `' ingest --client codex || true", "timeout": 5}]}`
	writeFile(t, file, `{"hooks": {"Stop": [`+ours+`, {"hooks": [{"type": "command", "command": "herdr hook stop"}]}]}}`)
	if code := h.run("hooks", "remove", "--client", "codex"); code != 0 {
		t.Fatalf("remove: %d %s", code, h.stderr.String())
	}
	if msg := h.stderr.String(); !strings.Contains(msg, "/hooks") || !strings.Contains(msg, file+":stop:1:0 -> 0:0") {
		t.Fatalf("no trust warning: %q", msg)
	}
	if got := readText(t, file); !strings.Contains(got, "herdr hook stop") || strings.Contains(got, "ingest") {
		t.Fatalf("remove result:\n%s", got)
	}
}

// A binary not named repolens (a release download used as is) would write
// entries that status, a later install and remove do not recognise as ours.
func TestHooksInstallRefusesBinaryNotNamedRepolens(t *testing.T) {
	h := newHarness(t)
	exe := filepath.Join(h.env["HOME"], "Downloads", "repolens_v0.1.0_linux_amd64")
	writeFile(t, exe, "#!/bin/sh\n")
	original := ingestExecutable
	t.Cleanup(func() { ingestExecutable = original })
	ingestExecutable = func() (string, error) { return exe, nil }
	file := filepath.Join(h.env["HOME"], ".claude", "settings.json")

	for _, args := range [][]string{{"hooks", "install", "--client", "claude"}, {"hooks", "install", "--client", "codex", "--dry-run"}} {
		if code := h.run(args...); code != 2 || !strings.Contains(h.stderr.String(), "install it as repolens") {
			t.Fatalf("%v: code %d stderr %q", args, code, h.stderr.String())
		}
	}
	if exists(file) {
		t.Fatal("install wrote a config")
	}
	// remove and status do not run the binary's name: still allowed.
	if code := h.run("hooks", "remove", "--client", "claude"); code != 0 {
		t.Fatalf("remove: %d %s", code, h.stderr.String())
	}
}

// A versioned binary run through a symlink named repolens installs hooks
// that run the symlink; a symlink named repolens to another binary, or a
// bare name not on PATH, does not count (release review #7).
func TestPickExecutableSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "repolens_v0.1.0_linux_amd64")
	other := filepath.Join(dir, "other")
	for _, f := range []string{real, other} {
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	link := filepath.Join(bin, "repolens")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks:", err)
	}
	wrong := filepath.Join(dir, "wrong", "repolens")
	os.Mkdir(filepath.Dir(wrong), 0o755)
	if err := os.Symlink(other, wrong); err != nil {
		t.Fatal(err)
	}
	exe := func() (string, error) { return real, nil }
	t.Setenv("PATH", bin)
	for _, tc := range []struct{ arg0, want string }{
		{link, link},
		{"repolens", link},
		{wrong, real},
		{real, real},
		{"", real},
	} {
		if got, err := pickExecutable(tc.arg0, exe); err != nil || got != tc.want {
			t.Errorf("pickExecutable(%q) = %q, %v; want %q", tc.arg0, got, err, tc.want)
		}
	}
	named := filepath.Join(dir, "repolens")
	os.WriteFile(named, []byte("#!/bin/sh\n"), 0o755)
	if got, _ := pickExecutable(link, func() (string, error) { return named, nil }); got != named {
		t.Errorf("binary named repolens: %q", got)
	}
}
