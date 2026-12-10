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

// git runs `git -C dir args...` with no optional locks, no color, raw paths,
// no prompts and the C locale. It returns stdout (at most limit bytes) and
// whether it was cut.
func git(ctx context.Context, dir string, limit int, args ...string) ([]byte, bool, error) {
	full := append([]string{"--no-optional-locks", "-c", "color.ui=never", "-c", "core.quotepath=off", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	cmd.WaitDelay = 2 * time.Second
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

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}
