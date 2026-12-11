package gitsrc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Output limits: a diff preview is capped at maxDiffBytes; status of a huge
// checkout still has to parse whole.
const maxStatusBytes = 32 << 20

// gitError is a failed git call: its message is the first stderr line, or
// "timed out".
type gitError struct {
	msg  string
	code int // exit code, -1 when git did not exit normally
}

func (e *gitError) Error() string { return e.msg }

// exitCode returns the exit code of a failed git call, -1 for other errors.
func exitCode(err error) int {
	var ge *gitError
	if errors.As(err, &ge) {
		return ge.code
	}
	return -1
}

// capped keeps the first limit bytes written and drops the rest, so a huge
// output never blocks the child nor fills memory.
type capped struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); room < len(p) {
		c.truncated = true
		c.buf.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return c.buf.Write(p)
}

// git runs `git -C dir args...` with no optional locks, no pager, no
// color, raw paths, no prompts and the C locale, plus the trust-boundary
// config: baseConfig, then the checkout's guard arguments. It returns stdout
// (at most limit bytes) and whether it was cut.
func git(ctx context.Context, dir string, guard []string, limit int, args ...string) ([]byte, bool, error) {
	return runGit(ctx, gitCall{dir: dir, guard: guard, limit: limit}, args...)
}

// gitCall is one git invocation: where, under which guard, how much output
// to keep, what to feed on stdin and extra environment.
type gitCall struct {
	dir   string
	guard []string
	limit int
	stdin []byte
	env   []string
}

// runGit is git with a stdin and extra environment.
func runGit(ctx context.Context, c gitCall, args ...string) ([]byte, bool, error) {
	full := []string{"--no-pager", "--no-optional-locks"}
	full = append(full, baseConfig...)
	full = append(full, c.guard...)
	full = append(append(full, "-C", c.dir), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = callEnv(c.env)
	cmd.WaitDelay = 2 * time.Second
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	limit := c.limit
	stdout := &capped{limit: limit}
	stderr := &capped{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if err == nil {
		return stdout.buf.Bytes(), stdout.truncated, nil
	}
	if ctx.Err() != nil {
		return nil, false, &gitError{msg: "timed out", code: -1}
	}
	code := -1
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	msg := firstLine(stderr.buf.String())
	if msg == "" {
		msg = err.Error()
	}
	return stdout.buf.Bytes(), stdout.truncated, &gitError{msg: msg, code: code}
}

// callEnv is the environment of one git call: gitEnv plus the fixed
// settings and the call's extra variables. GIT_NO_LAZY_FETCH=1 (git 2.44+,
// ignored by older git) stops a partial clone from fetching a missing object
// from its promisor remote while RepoLens reads it: RepoLens makes no network
// calls of its own.
func callEnv(extra []string) []string {
	env := append(gitEnv(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_PAGER=cat", "GIT_NO_LAZY_FETCH=1")
	return append(env, extra...)
}

// gitEnv is the environment minus variables that make git run programs, and
// minus inherited repository and config overrides (RepoLens may be started
// from a git hook or an agent's shell): those would point a scan at another
// repository or inject config. GIT_CONFIG_GLOBAL and GIT_CONFIG_NOSYSTEM
// only choose the user's own config files and are kept.
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GIT_EXTERNAL_DIFF", "GIT_ASKPASS", "SSH_ASKPASS", "GIT_PAGER", "PAGER",
			"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE",
			"GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_NO_LAZY_FETCH":
			continue
		}
		if strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}
