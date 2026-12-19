package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RootsFile is the name of the roots list in the data dir.
const RootsFile = "roots.json"

// Root is a monitored checkout: events whose cwd is inside it are kept.
type Root struct {
	Path      string `json:"path"`
	AgentText bool   `json:"agent_text,omitempty"` // prompt/response text opted in
	// LivePID is the monitor watching this checkout now (a path given to
	// `repolens <path>` or a worktree it enrolled), 0 for a registry entry.
	// Other writers keep the entry while that process runs.
	LivePID int `json:"live_pid,omitempty"`
}

// Roots is the list `repolens ingest` filters events with.
type Roots []Root

// LoadRoots reads the roots file. A missing file is os.ErrNotExist.
func LoadRoots(file string) (Roots, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var r Roots
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}

// Match returns the root containing dir (the longest one when roots
// nest); see Resolve.
func (r Roots) Match(dir string) (Root, bool) {
	root, _, ok := r.Resolve(dir)
	return root, ok
}

// Resolve returns the root containing p and p spelled under that root's
// path. p may name the root through another path: a symlink (on either
// side; both are resolved with EvalSymlinks as far as they exist) or a
// different case on a case-insensitive file system (an ancestor of p is
// the root's directory, by file identity). Containment is physical: a
// path lexically inside a root that resolves, through a symlink, outside
// it is judged by where it resolves.
func (r Roots) Resolve(p string) (Root, string, bool) {
	if p == "" {
		return Root{}, "", false
	}
	p = filepath.Clean(p)
	cp, ok := canonical(p)
	if !ok {
		return Root{}, "", false // a symlink loop: nothing there
	}
	if root, _, ok := r.longest(p, func(root Root) string { return filepath.Clean(root.Path) }); ok && inside(canonicalOr(root.Path), cp) {
		return root, p, true
	}
	if root, rp, ok := r.longest(cp, func(root Root) string { return canonicalOr(root.Path) }); ok {
		return root, under(root.Path, cp[len(rp):]), true
	}
	return r.sameDir(cp)
}

// longest is the longest root whose path, as spell spells it (rp), holds p.
func (r Roots) longest(p string, spell func(Root) string) (best Root, rp string, found bool) {
	for _, root := range r {
		if root.Path == "" {
			continue
		}
		if sp := spell(root); inside(sp, p) && (!found || len(sp) > len(rp)) {
			best, rp, found = root, sp, true
			best.Path = filepath.Clean(root.Path)
		}
	}
	return best, rp, found
}

// sameDir finds the deepest existing ancestor of p (p included) that is a
// root's directory by file identity.
func (r Roots) sameDir(p string) (Root, string, bool) {
	stats := make([]os.FileInfo, len(r))
	for i, root := range r {
		if root.Path != "" {
			stats[i], _ = os.Stat(root.Path)
		}
	}
	for a := p; ; a = filepath.Dir(a) {
		if fi, err := os.Stat(a); err == nil {
			for i, root := range r {
				if stats[i] != nil && os.SameFile(fi, stats[i]) {
					found := root
					found.Path = filepath.Clean(root.Path)
					return found, under(root.Path, p[len(a):]), true
				}
			}
		}
		if filepath.Dir(a) == a {
			return Root{}, "", false
		}
	}
}

// under is rest (empty or starting with a separator) below root.
func under(root, rest string) string {
	return filepath.Clean(root + string(filepath.Separator) + rest)
}

// maxLinks bounds the symlinks canonical follows for one path, like the
// kernel's limit: past it the path does not resolve (ELOOP).
const maxLinks = 40

// canonical is p with symlinks resolved as far as it exists: one forward
// walk that resolves each existing component (at most maxLinks links in
// all) and appends the rest from the first missing one (a deleted file's
// path still resolves). ok is false when p takes more links than that (a
// loop): it names nothing the shell could enter. A relative p is cleaned
// only.
func canonical(p string) (string, bool) {
	p = filepath.Clean(p)
	vol := filepath.VolumeName(p)
	if !filepath.IsAbs(p) {
		return p, true
	}
	sep := string(filepath.Separator)
	resolved := vol + sep
	rest := splitPath(p[len(vol):])
	links := 0
	for len(rest) > 0 {
		c := rest[0]
		rest = rest[1:]
		if c == ".." {
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, c)
		fi, err := os.Lstat(next)
		if err != nil { // missing (or unreadable): the rest is lexical
			return filepath.Join(append([]string{next}, rest...)...), true
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > maxLinks {
			return "", false
		}
		target, err := os.Readlink(next)
		if err != nil {
			return filepath.Join(append([]string{next}, rest...)...), true
		}
		if filepath.IsAbs(target) {
			v := filepath.VolumeName(target)
			resolved, target = v+sep, target[len(v):]
		}
		rest = append(splitPath(target), rest...)
	}
	return resolved, true
}

// splitPath is p's components without empty or "." ones.
func splitPath(p string) []string {
	var out []string
	for _, c := range strings.FieldsFunc(p, func(r rune) bool { return os.IsPathSeparator(uint8(r)) }) {
		if c != "." {
			out = append(out, c)
		}
	}
	return out
}

// canonicalOr is canonical(p), or p cleaned when it does not resolve.
func canonicalOr(p string) string {
	if c, ok := canonical(p); ok {
		return c
	}
	return filepath.Clean(p)
}

// inside reports whether dir is root or below it.
func inside(root, dir string) bool {
	if dir == root {
		return true
	}
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator)
	}
	return strings.HasPrefix(dir, root)
}

// WriteRoots replaces the roots file atomically (0600): sorted, one entry
// per path, agent text on if any duplicate had it, the first live pid of
// its duplicates.
func WriteRoots(file string, roots Roots) error {
	byPath := map[string]Root{}
	for _, r := range roots {
		if r.Path == "" {
			continue
		}
		p := filepath.Clean(r.Path)
		e := byPath[p]
		e.Path, e.AgentText = p, e.AgentText || r.AgentText
		if e.LivePID == 0 {
			e.LivePID = r.LivePID
		}
		byPath[p] = e
	}
	out := make(Roots, 0, len(byPath))
	for _, e := range byPath {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(file, append(b, '\n'))
}

// writeAtomic writes data to a private temp file next to file, then
// renames it over file.
func writeAtomic(file string, data []byte) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	err = errors.Join(werr, tmp.Chmod(0o600), tmp.Sync(), tmp.Close())
	if err == nil {
		err = os.Rename(name, file)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// Canonical is p with its symlinks resolved as far as it exists (see
// canonical); false for a symlink loop.
func Canonical(p string) (string, bool) { return canonical(p) }
