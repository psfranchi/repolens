package store

import (
	"context"
	"fmt"
	"testing"
)

type codedErr int

func (c codedErr) Error() string { return fmt.Sprintf("sqlite %d", int(c)) }
func (c codedErr) Code() int     { return int(c) }

func TestIsDataError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{codedErr(19), true},
		{fmt.Errorf("ingest: %w", codedErr(19|(2<<8))), true}, // SQLITE_CONSTRAINT_CHECK
		{codedErr(20), true},
		{codedErr(18), true},
		{codedErr(5), false},            // SQLITE_BUSY
		{codedErr(6), false},            // SQLITE_LOCKED
		{codedErr(5 | (1 << 8)), false}, // SQLITE_BUSY_RECOVERY
		{codedErr(10), false},           // SQLITE_IOERR
		{context.Canceled, false},
		{fmt.Errorf("x"), false},
	} {
		if got := IsDataError(tc.err); got != tc.want {
			t.Errorf("IsDataError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
