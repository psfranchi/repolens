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
// nest).
func (r Roots) Match(dir string) (Root, bool) {
	if dir == "" {
		return Root{}, false
	}
	dir = filepath.Clean(dir)
	best, found := Root{}, false
	for _, root := range r {
		p := filepath.Clean(root.Path)
		if !inside(p, dir) {
			continue
		}
		if !found || len(p) > len(best.Path) {
			best, found = Root{Path: p, AgentText: root.AgentText}, true
		}
	}
	return best, found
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
// per path, agent text on if any duplicate had it.
func WriteRoots(file string, roots Roots) error {
	byPath := map[string]bool{}
	for _, r := range roots {
		if r.Path == "" {
			continue
		}
		p := filepath.Clean(r.Path)
		byPath[p] = byPath[p] || r.AgentText
	}
	out := make(Roots, 0, len(byPath))
	for p, text := range byPath {
		out = append(out, Root{Path: p, AgentText: text})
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
