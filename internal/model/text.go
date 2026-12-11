package model

import (
	"fmt"
	"strings"
)

// StripControls drops C0 and C1 control characters (keeping newline and
// tab when keepLines is set) and bidi overrides and marks, so text an
// agent or a file name supplied can never drive the terminal it is shown
// in. It returns s itself when there is nothing to drop.
func StripControls(s string, keepLines bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case keepLines && (r == '\n' || r == '\t'):
			return r
		case isControl(r):
			return -1
		}
		return r
	}, s)
}

// isControl: r is a C0 or C1 control character or a bidi override or mark.
func isControl(r rune) bool {
	return r < 0x20 || r >= 0x7f && r <= 0x9f || r == 0x061c || r == 0x200e || r == 0x200f ||
		r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

// EscapeControls shows the characters StripControls drops as escapes
// (`\x0a`, `\u202e`) instead: for a file name, whose identity must
// survive (`a\nb.go` and `ab.go` are different files), when it is
// displayed. It returns s itself when there is nothing to escape.
func EscapeControls(s string) string {
	if strings.IndexFunc(s, isControl) < 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case !isControl(r):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}
