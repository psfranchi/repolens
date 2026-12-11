package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// fake builds a token-shaped string at run time, so the source holds no
// secret-looking literal.
func fake(prefix string, n int) string { return prefix + strings.Repeat("Q7x2", n)[:n] }

// TestRedactShapes: one case per secret shape the security review (F4)
// found stored unredacted, plus look-alikes that must stay.
func TestRedactShapes(t *testing.T) {
	pass := "S3cret" + "Pass"
	b64 := fake("", 20)
	jwt := "ey" + "J" + fake("", 20) + ".ey" + "J" + fake("", 24) + "." + fake("", 30)
	pem := "-----BEGIN " + "OPENSSH PRIVATE KEY-----"
	for _, tc := range []struct{ in, want string }{
		// Secret names: any case, `=` or `:`, more names.
		{`curl -H "X-Api-Key: ` + b64 + `" x`, `curl -H "X-Api-Key: [REDACTED]" x`},
		{"export api_key=" + b64, "export api_key=[REDACTED]"},
		{"aws_secret_access_key=" + b64, "aws_secret_access_key=[REDACTED]"},
		{"AWS_SECRET_ACCESS_KEY: " + b64, "AWS_SECRET_ACCESS_KEY: [REDACTED]"},
		{"DB_PASS=" + pass + " run", "DB_PASS=[REDACTED] run"},
		{"MYSQL_PWD=" + pass + " mysql", "MYSQL_PWD=[REDACTED] mysql"},
		{"GOOGLE_CREDENTIALS=" + b64, "GOOGLE_CREDENTIALS=[REDACTED]"},
		{"NPM_AUTH=" + b64, "NPM_AUTH=[REDACTED]"},
		{"SSH_PRIVATE=" + b64, "SSH_PRIVATE=[REDACTED]"},
		{"client_secret=" + b64, "client_secret=[REDACTED]"},
		{`{"password": "` + pass + `", "user": "bob"}`, `{"password": [REDACTED], "user": "bob"}`},
		{`{"client_secret":"` + b64 + `"}`, `{"client_secret":[REDACTED]}`},
		// Flags.
		{"tool --token " + b64 + " go", "tool --token [REDACTED] go"},
		{"tool --api-key=" + b64, "tool --api-key=[REDACTED]"},
		{"tool --client-secret " + b64, "tool --client-secret [REDACTED]"},
		{"mysql -u root -p" + pass + " db", "mysql -u root -p[REDACTED] db"},
		{"mariadb -p" + pass, "mariadb -p[REDACTED]"},
		{"mysql -P 3306 -p db", "mysql -P 3306 -p db"}, // port, and -p alone prompts
		{"docker login -u bob -p " + pass + " reg", "docker login -u bob -p [REDACTED] reg"},
		{"curl -u admin:" + pass + " https://x", "curl -u [REDACTED] https://x"}, // the whole value
		{"curl --user admin:" + pass + " x", "curl --user [REDACTED] x"},
		// Headers and token shapes.
		{"curl -H 'Authorization: Basic " + b64 + "' x", "curl -H 'Authorization: Basic [REDACTED]' x"},
		{"curl -H 'authorization: token " + b64 + "' x", "curl -H 'authorization: token [REDACTED]' x"},
		{"curl -H 'Authorization: Bearer " + b64 + "' x", "curl -H 'Authorization: Bearer [REDACTED]' x"},
		{"echo " + jwt, "echo [REDACTED]"},
		{"echo '" + pem + "' more", "echo '[REDACTED]"}, // no END: the rest goes
		{"a\n" + pem + "\n" + b64 + "\n-----END " + "OPENSSH PRIVATE KEY-----\nb", "a\n[REDACTED]\nb"},
		{"npm i " + fake("npm_", 36), "npm i [REDACTED]"},
		{"x " + fake("glpat-", 20), "x [REDACTED]"},
		{"x " + fake("AI"+"za", 39), "x [REDACTED]"},
		{"x " + fake("sk_"+"live_", 24), "x [REDACTED]"},
		{"x " + fake("sk_"+"test_", 24), "x [REDACTED]"},
		{"x " + fake("rk_"+"live_", 24), "x [REDACTED]"},
		// Prefixes inside a word are not tokens.
		{"<task-notification> ask-for-approval", "<task-notification> ask-for-approval"},
		{"desk-reservations-2026 kiosk-maintenance", "desk-reservations-2026 kiosk-maintenance"},
		{"bash_ghp_" + fake("", 19) + " xnpm_" + fake("", 24), "bash_ghp_" + fake("", 19) + " xnpm_" + fake("", 24)},
		{"mygithub_pat_" + fake("", 19) + " slackxoxb-1234", "mygithub_pat_" + fake("", 19) + " slackxoxb-1234"},
		{"xglpat-" + fake("", 19) + " xAI" + "za" + fake("", 35), "xglpat-" + fake("", 19) + " xAI" + "za" + fake("", 35)},
		// ... unless the token is long enough to be unambiguous (see TestRedactSeparators).
		{"bash_ghp_" + fake("", 20), "bash_[REDACTED]"},
		{"xglpat-" + fake("", 20), "x[REDACTED]"},
		{"x=" + fake("sk-", 24) + " (" + fake("gh"+"p_", 24) + ")", "x=[REDACTED] ([REDACTED])"},
		// URL userinfo up to the last @ before the path.
		{"psql postgresql://user:p@ss@db/x", "psql postgresql://[REDACTED]@db/x"},
		{"git clone https://u:" + b64 + "@h.example/r.git", "git clone https://[REDACTED]@h.example/r.git"},
		// Look-alikes stay.
		{"monkey=banana go test ./...", "monkey=banana go test ./..."},
		{"git log --author=bob", "git log --author=bob"},
		{"ssh git@github.com", "ssh git@github.com"},
		{"go test -p 4 ./...", "go test -p 4 ./..."},
	} {
		if got := Redact(tc.in); got != tc.want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

// TestCommandCutsHeredocAndLines: what follows `<<` or a newline is file
// content or more commands, never kept.
func TestCommandCutsHeredocAndLines(t *testing.T) {
	val := fake("", 16)
	for _, tc := range []struct{ in, want string }{
		{"cat <<EOF > .env\nOPENAI_API_KEY=" + val + "\nDB_PASS=hunter2\nEOF", "cat"},
		{"python3 - <<'PY'\nprint(1)\nPY", "python3 -"},
		{"echo one\necho " + val, "echo one"},
		{"go test ./...", "go test ./..."},
	} {
		if got := Command(tc.in); got != tc.want {
			t.Errorf("Command(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestControlCharsStripped: terminal escapes and bidi overrides never
// reach an event (security review F7).
func TestControlCharsStripped(t *testing.T) {
	osc52 := "\x1b]52;c;aGVsbG8=\a"
	bidi := "‮" + "gpj.exe" + "⁦"
	if got := Command("echo " + osc52 + " \x1b[2J pwned\u009b"); got != "echo ]52;c;aGVsbG8= [2J pwned" {
		t.Errorf("Command = %q", got)
	}
	if got := Text("line1\n\tline2" + osc52 + bidi); got != "line1\n\tline2]52;c;aGVsbG8=gpj.exe" {
		t.Errorf("Text = %q", got)
	}
	if got := Description("Run "+osc52+"tests", ""); got != "Run ]52;c;aGVsbG8=tests" {
		t.Errorf("Description = %q", got)
	}

	// Every string field of a parsed event.
	esc := "\x1b[31m"
	raw, _ := json.Marshal(map[string]any{
		"session_id": "s" + esc, "cwd": "/w" + esc, "hook_event_name": "PostToolUse", "prompt_id": "p" + esc,
		"agent_id": "a" + esc, "agent_type": "t" + bidi, "tool_name": "Write", "tool_use_id": "u" + esc,
		"tool_input": map[string]any{"file_path": "/w/f" + esc + ".go"},
	})
	ev := ParseClaude(raw, time.Unix(0, 0), Options{})
	for name, v := range map[string]string{"session": ev.SessionID, "turn": ev.TurnKey,
		"agent": ev.AgentID, "type": ev.AgentType, "use": ev.ToolUseID, "name": ev.Name} {
		if strings.ContainsAny(v, "\x1b‮⁦") {
			t.Errorf("%s = %q", name, v)
		}
	}
	// The cwd and file paths keep their identity (review round 2 #7): the
	// UI escapes them when it shows them.
	if ev.Cwd != "/w"+esc || len(ev.Paths) != 1 || ev.Paths[0].Path != "/w/f"+esc+".go" {
		t.Errorf("cwd %q paths %#v", ev.Cwd, ev.Paths)
	}
	hook, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": "/w", "hook_event_name": "PostToolUse",
		"turn_id": "t", "tool_name": "shell" + esc, "tool_use_id": "u", "tool_input": map[string]any{"command": "ls " + osc52}})
	if ev := ParseCodexHook(hook, time.Unix(0, 0), Options{}); strings.ContainsAny(ev.Tool+ev.Summary, "\x1b\a") {
		t.Errorf("codex hook %+v", ev)
	}
	st := NewCodexExecStream("/w", Options{})
	st.Line([]byte(`{"type":"thread.started","thread_id":"th\u001b"}`), time.Unix(0, 0))
	st.Line([]byte(`{"type":"turn.started"}`), time.Unix(0, 0))
	for _, ev := range st.Line([]byte(`{"type":"item.completed","item":{"id":"i","type":"command_execution","command":"ls \u001b[2J","status":"completed","exit_code":0}}`), time.Unix(0, 0)) {
		if strings.Contains(ev.SessionID+ev.Summary+ev.TurnKey, "\x1b") {
			t.Errorf("exec %+v", ev)
		}
	}
}

// TestToolFailureErrorSummary: a failed tool's error keeps its first line,
// at most MaxError runes, redacted (security review F8).
func TestToolFailureErrorSummary(t *testing.T) {
	secret := "TOKEN=" + fake("", 20)
	raw, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": "/w", "hook_event_name": "PostToolUseFailure",
		"tool_name": "Read", "tool_use_id": "u", "tool_input": map[string]any{"file_path": "/w/a"},
		"error": "cannot read " + secret + " " + strings.Repeat("x", 200) + "\nfile body line"})
	ev := ParseClaude(raw, time.Unix(0, 0), Options{})
	if n := len([]rune(ev.Summary)); n > MaxError || strings.Contains(ev.Summary, "body") || strings.Contains(ev.Summary, fake("", 20)) {
		t.Errorf("summary %q (%d runes)", ev.Summary, n)
	}
	if !strings.HasPrefix(ev.Summary, "cannot read TOKEN=[REDACTED]") {
		t.Errorf("summary %q", ev.Summary)
	}
}

// TestRedactSeparators: a distinctive token shape is masked whatever
// precedes it: a separator, an underscore, a letter or a digit (security
// review: an in-word prefix suppressed the match). Word parts that merely
// contain a prefix stay.
func TestRedactSeparators(t *testing.T) {
	tokens := map[string]string{
		"ghp":        fake("gh"+"p_", 36),
		"github_pat": fake("github"+"_pat_", 40),
		"sk-ant":     fake("sk-"+"ant-", 40),
		"xoxb":       fake("xo"+"xb-", 30),
		"xoxp":       fake("xo"+"xp-", 30),
		"glpat":      fake("gl"+"pat-", 20),
		"akia":       "AK" + "IA" + strings.Repeat("Z7", 8),
	}
	for name, tok := range tokens {
		for _, sep := range []string{"", " ", `"`, "'", "=", ":", "/", "@", "(", "_", "a", "Q", "7", "MY_TOKEN_"} {
			in := "x" + sep + tok + " end"
			for _, got := range []string{Redact(in), Command(in)} {
				if strings.Contains(got, tok[len(tok)-8:]) || !strings.Contains(got, "[REDACTED]") || !strings.HasSuffix(got, " end") {
					t.Errorf("%s after %q: %q", name, sep, got)
				}
			}
		}
	}
	for _, keep := range []string{
		"<task-notification> ask-for-approval",
		"desk-reservations kiosk-maintenance",
		"mask-anthology-notes",
		"BACKIAX MAKIAZZ",
		"CONSTAKIA" + strings.Repeat("Z", 20) + "_NAME",
		"x_ghp_" + fake("", 12),
		"slackxoxb-1234",
	} {
		if got := Redact(keep); got != keep {
			t.Errorf("Redact(%q) = %q, want unchanged", keep, got)
		}
	}
}
