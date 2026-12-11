package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestCommandMasksWholeShellValues: quoted and escaped credentials are
// masked whole (security review round 2 #3).
func TestCommandMasksWholeShellValues(t *testing.T) {
	tok := fake("", 20)
	gh := fake("ghp_", 36)
	for _, tc := range []struct{ in, want string }{
		{"curl -u 'alice:fake-pass' https://example.invalid", "curl -u '[REDACTED]' https://example.invalid"},
		{`curl -u "alice:fake pass" x`, `curl -u "[REDACTED]" x`},
		{"curl -sSu alice:pw x", "curl -sSu [REDACTED] x"},
		{"curl -ualice:pw x", "curl -u[REDACTED] x"},
		{"curl --user=alice:pw x", "curl --user=[REDACTED] x"},
		{"curl --proxy-user alice:pw x", "curl --proxy-user [REDACTED] x"},
		{"wget -u alice:pw x", "wget -u [REDACTED] x"},
		{"docker login -p 'fake pass' reg", "docker login -p '[REDACTED]' reg"},
		{"docker login -u bob -p fake\\ pass reg", "docker login -u bob -p [REDACTED] reg"},
		{"podman login -pfakepass reg", "podman login -p[REDACTED] reg"},
		{"mysql -u root -p'fake pass' db", "mysql -u root -p[REDACTED] db"},
		{"sudo -u root mysql -pfake db", "sudo -u root mysql -p[REDACTED] db"},
		{"sshpass -p 'a b' ssh host", "sshpass -p '[REDACTED]' ssh host"},
		{"TOKEN=fake\\ value make", "TOKEN=[REDACTED] make"},
		{`export DB_PASSWORD="two words" && run`, "export DB_PASSWORD=[REDACTED] && run"},
		{"env API_KEY='a b' SECRET=x\\ y cmd", "env API_KEY=[REDACTED] SECRET=[REDACTED] cmd"},
		{"tool --token 'a b' go", "tool --token '[REDACTED]' go"},
		{"tool --password=a\\ b go", "tool --password=[REDACTED] go"},
		{`curl -H 'Authorization: Digest username="a", realm="r", nonce="n", response="` + tok + `"' x`,
			"curl -H 'Authorization: Digest [REDACTED]' x"},
		{`curl -H "Authorization: Basic ` + tok + `" x`, `curl -H "Authorization: Basic [REDACTED]" x`},
		{`curl -H "authorization:` + tok + `" x`, `curl -H "authorization:[REDACTED]" x`},
		{`curl -H "X-Api-Key: two words" x`, `curl -H "X-Api-Key: [REDACTED]" x`},
		{`curl --header='X-Auth-Token: ` + tok + `' x`, `curl --header=X-Auth-Token: [REDACTED] x`},
		{`curl -d 'user=bob&password=fake pw' x`, `curl -d 'user=bob&password=[REDACTED]' x`},
		{`curl -d '{"password": "fake pw", "user": "bob"}' x`, `curl -d '{"password": [REDACTED], "user": "bob"}' x`},
		{"cat /tmp/token:" + tok, "cat /tmp/token:[REDACTED]"},
		{"git commit -m 'use " + gh + "'", "git commit -m 'use [REDACTED]'"},
		{"git push https://u:" + tok + "@h.example/r.git", "git push https://[REDACTED]@h.example/r.git"},
	} {
		if got := Command(tc.in); got != tc.want {
			t.Errorf("Command(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

// TestCommandKeepsOrdinaryText: short options of other executables,
// commit messages and paths keep their words (security review round 2 #8).
func TestCommandKeepsOrdinaryText(t *testing.T) {
	for _, in := range []string{
		"rsync -u host:/src /dst",
		"go test -p 4 ./...",
		"ls -la",
		"grep -i password docs/",
		"git commit -m 'fix secret: parsing'",
		`git commit -m "rotate TOKEN=handling"`,
		"git commit -am 'bearer parsing'",
		"git commit --message='password: prompt'",
		"git -C repo commit -m 'auth: x'",
		"ls /tmp/token:fixture",
		"ls token:fixture",
		"mysql -P 3306 -p db",
		"ssh -p 2222 host",
		"docker run -p 8080:80 img",
		"git log --author=bob",
		"monkey=banana go test ./...",
		"echo secret: rotation",
		"curl -o out.json https://example.invalid/api",
	} {
		if got := Command(in); got != in {
			t.Errorf("Command(%q) = %q, want it unchanged", in, got)
		}
	}
}

// TestRedactTextWholeValues: free text masks escaped values and the whole
// Authorization value too.
func TestRedactTextWholeValues(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"run TOKEN=fake\\ value now", "run TOKEN=[REDACTED] now"},
		{"send Authorization: Digest username=\"a\", response=\"b\"\nnext", "send Authorization: Digest [REDACTED]\"\nnext"}, // up to the closing quote,
		{"docker login -p 'fake pass' reg", "docker login -p [REDACTED] reg"},
		{"rsync -u host:/src /dst", "rsync -u host:/src /dst"},
	} {
		if got := Redact(tc.in); got != tc.want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

// TestCommandScanIsBounded: only a bounded prefix is looked at; a secret
// crossing the bound is not kept in part (security review round 2 #9).
func TestCommandScanIsBounded(t *testing.T) {
	pad := strings.Repeat("a ", (scanLimit-10)/2)
	got := Command(pad + "x" + fake("ghp_", 36)) // the token straddles scanLimit
	if strings.Contains(got, "ghp_") || strings.Contains(got, "Q7x2") {
		t.Errorf("partial token kept: %q", got[len(got)-30:])
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("no cut marker: %q", got[len(got)-10:])
	}

	huge := "echo " + strings.Repeat("x", 8<<20)
	cdHuge, secretHuge := "cd /w && "+huge, "TOKEN="+huge
	for name, f := range map[string]func(){
		"Command":      func() { Command(huge) },
		"ShellSummary": func() { ShellSummary(cdHuge, "/w") },
		"Description":  func() { Description(huge, "/w") },
		"Text":         func() { Text(huge) },
		"secret":       func() { Command(secretHuge) },
	} {
		start := time.Now()
		f()
		if d := time.Since(start); d > hookBudget {
			t.Errorf("%s of 8 MiB took %v", name, d)
		}
	}
}

// hookBudget is the most a summary of a huge command may take: well under
// the 20 ms a hook has; the race detector slows regexp work about tenfold.
var hookBudget = map[bool]time.Duration{false: 5 * time.Millisecond, true: 50 * time.Millisecond}[raceEnabled]

func BenchmarkCommand8MiB(b *testing.B) {
	for _, tc := range []struct{ name, in string }{
		{"plain", "echo " + strings.Repeat("x", 8<<20)},
		{"secret", "curl -u " + strings.Repeat("y", 8<<20)},
		{"words", strings.Repeat("TOKEN=a ", 1<<20)},
		{"kv", "echo a=" + strings.Repeat("x", 8<<20)},
		{"header", "echo a: " + strings.Repeat("x", 8<<20)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				ShellSummary(tc.in, "/w")
			}
		})
	}
}

// TestSummaryCutKeepsGraphemes: a cut summary never splits an accent, a
// joined emoji or a flag from its base (security review round 2 #7).
func TestSummaryCutKeepsGraphemes(t *testing.T) {
	for _, unit := range []string{"e\u0301", "👨\u200d👩\u200d👧", "🇫🇷", "👍🏽", "❤\ufe0f"} {
		for pad := 0; pad < 4; pad++ {
			got := Command("echo " + strings.Repeat("x", pad) + strings.Repeat(unit, MaxCommand))
			body := strings.TrimSuffix(got, "…")
			if body == got || utf8.RuneCountInString(got) > MaxCommand {
				t.Fatalf("%q: not cut: %d runes", unit, utf8.RuneCountInString(got))
			}
			tail := strings.TrimLeft(strings.TrimPrefix(body, "echo "), "x")
			if strings.Repeat(unit, strings.Count(tail, unit)) != tail {
				t.Errorf("%q pad %d: split cluster at the cut: %q", unit, pad, tail[max(len(tail)-12, 0):])
			}
		}
	}
	text := Text(strings.Repeat("e\u0301", MaxText))
	if !strings.HasSuffix(strings.TrimSuffix(text, "…"), "e\u0301") {
		t.Errorf("Text split a cluster: %q", text[max(len(text)-8, 0):])
	}
}

// TestPathsKeepIdentity: a file name with a newline is not the name
// without it (security review round 2 #7).
func TestPathsKeepIdentity(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": "/w", "hook_event_name": "PostToolUse",
		"tool_name": "Write", "tool_use_id": "u", "tool_input": map[string]any{"file_path": "/w/a\nb.go"}})
	ev := ParseClaude(raw, time.Unix(0, 0), Options{})
	if len(ev.Paths) != 1 || ev.Paths[0].Path != "/w/a\nb.go" {
		t.Errorf("paths %#v", ev.Paths)
	}
}
