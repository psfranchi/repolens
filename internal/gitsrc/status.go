// Package gitsrc is the live Git source: it polls registered repositories
// and their worktrees with the git CLI (machine-readable output only) and
// turns what it sees into model updates for the UI.
package gitsrc

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/psfranchi/repolens/internal/model"
)

// Snapshot is one parsed `git status --porcelain=v2 -z --branch`.
type Snapshot struct {
	OID      string // full HEAD SHA, empty when Unborn
	Unborn   bool
	Branch   string // empty when Detached
	Detached bool
	Upstream string
	Ahead    int
	Behind   int
	Files    []model.FileStatus
	IndexOID map[string]string // path → index blob SHA (ordinary and renamed entries)
}

// ParseStatus parses porcelain v2 -z status output. Unknown headers are
// ignored; a malformed or truncated entry is an error.
func ParseStatus(out []byte) (Snapshot, error) {
	s := Snapshot{IndexOID: map[string]string{}}
	if len(out) == 0 {
		return s, nil
	}
	if out[len(out)-1] != 0 {
		return s, errors.New("status: truncated output")
	}
	fields := strings.Split(string(out[:len(out)-1]), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			return s, errors.New("status: empty entry")
		}
		switch f[0] {
		case '#':
			s.header(f)
		case '1':
			p := strings.SplitN(f, " ", 9)
			if len(p) != 9 || len(p[1]) != 2 {
				return s, fmt.Errorf("status: malformed entry %q", f)
			}
			s.add(model.FileStatus{Path: p[8], X: p[1][0], Y: p[1][1]}, p[7])
		case '2':
			p := strings.SplitN(f, " ", 10)
			if len(p) != 10 || len(p[1]) != 2 || i+1 >= len(fields) {
				return s, fmt.Errorf("status: malformed rename %q", f)
			}
			i++
			s.add(model.FileStatus{Path: p[9], OrigPath: fields[i], X: p[1][0], Y: p[1][1]}, p[7])
		case 'u':
			p := strings.SplitN(f, " ", 11)
			if len(p) != 11 || len(p[1]) != 2 {
				return s, fmt.Errorf("status: malformed unmerged entry %q", f)
			}
			s.add(model.FileStatus{Path: p[10], X: p[1][0], Y: p[1][1], Conflict: true}, "")
		case '?':
			if len(f) < 3 {
				return s, fmt.Errorf("status: malformed untracked entry %q", f)
			}
			s.add(model.FileStatus{Path: f[2:], X: '?', Y: '?', Untracked: true}, "")
		case '!': // ignored files are not requested; skip if present
		default:
			return s, fmt.Errorf("status: unknown entry %q", f)
		}
	}
	return s, nil
}

func (s *Snapshot) add(f model.FileStatus, indexOID string) {
	s.Files = append(s.Files, f)
	if indexOID != "" {
		s.IndexOID[f.Path] = indexOID
	}
}

func (s *Snapshot) header(h string) {
	key, val, _ := strings.Cut(strings.TrimPrefix(h, "# "), " ")
	switch key {
	case "branch.oid":
		if val == "(initial)" {
			s.Unborn = true
		} else {
			s.OID = val
		}
	case "branch.head":
		if val == "(detached)" {
			s.Detached = true
		} else {
			s.Branch = val
		}
	case "branch.upstream":
		s.Upstream = val
	case "branch.ab":
		a, b, _ := strings.Cut(val, " ")
		s.Ahead, _ = strconv.Atoi(strings.TrimPrefix(a, "+"))
		s.Behind, _ = strconv.Atoi(strings.TrimPrefix(b, "-"))
	}
}
