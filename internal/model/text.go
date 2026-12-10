package model

import "strings"

// StripControls drops C0 and C1 control characters (keeping newline and
// tab when keepLines is set) and bidi overrides and marks, so text an
// agent or a file name supplied can never drive the terminal it is shown
// in. It returns s itself when there is nothing to drop.
func StripControls(s string, keepLines bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case keepLines && (r == '\n' || r == '\t'):
			return r
		case r < 0x20, r >= 0x7f && r <= 0x9f, r == 0x061c, r == 0x200e, r == 0x200f,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, s)
}
