package store

import "errors"

// SQLite primary result codes of a refused value.
const (
	sqliteTooBig     = 18
	sqliteConstraint = 19
	sqliteMismatch   = 20
)

// IsDataError reports whether err is SQLite refusing the data itself (a
// constraint, a type mismatch, a value too big): retrying the same data
// cannot succeed. A busy or locked database, a canceled context or an I/O
// error is not.
func IsDataError(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() & 0xff {
	case sqliteTooBig, sqliteConstraint, sqliteMismatch:
		return true
	}
	return false
}
