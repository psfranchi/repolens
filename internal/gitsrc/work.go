package gitsrc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Working content identity. Hashing is done in Go: `git hash-object` would
// run the checkout's clean filters.
const (
	maxHashBytes = 8 << 20  // larger files are identified by their metadata
	rehashEvery  = 10       // polls between re-hashes of files whose metadata did not change
	rehashBudget = 64 << 20 // bytes a periodic re-hash may read per poll
)

// workCache remembers the content identity of each dirty path with the
// metadata it was computed for.
type workCache map[string]workEntry

type workEntry struct{ stat, id string }

// workIDs returns the content identity of every path in paths. A path is
// re-hashed when its metadata changed, and on periodic polls (rehash) while
// the budget lasts, which catches same-size rewrites that kept the mtime.
// The returned cache holds exactly paths.
func workIDs(dir string, paths []string, old workCache, rehash bool) (map[string]string, workCache) {
	ids := make(map[string]string, len(paths))
	cache := make(workCache, len(paths))
	budget := int64(rehashBudget)
	for _, p := range paths {
		fi, err := os.Lstat(filepath.Join(dir, p))
		if err != nil {
			ids[p] = "absent"
			continue
		}
		st := statOf(fi)
		prev, ok := old[p]
		// A "stat:" identity (restored, content not persisted) is never
		// re-hashed while the metadata holds: that would invent a change.
		if ok && prev.stat == st && (!rehash || budget < fi.Size() || strings.HasPrefix(prev.id, statPrefix)) {
			ids[p], cache[p] = prev.id, prev
			continue
		}
		if ok && prev.stat == st {
			budget -= fi.Size()
		}
		id := contentID(dir, p, fi)
		ids[p], cache[p] = id, workEntry{st, id}
	}
	return ids, cache
}

// statPrefix marks an identity standing for metadata only (see statID).
const statPrefix = "stat:"

// statID is the identity restored for a path whose content identity was
// not persisted: it matches while the file's metadata is unchanged.
func statID(stat string) string { return statPrefix + stat }

// statOf is the metadata string the work cache compares.
func statOf(fi os.FileInfo) string {
	return fmt.Sprintf("%d:%d:%v", fi.ModTime().UnixNano(), fi.Size(), fi.Mode())
}

// contentID identifies a file's content: a hash of its bytes (or of a
// symlink's target), or its metadata for directories, large or unreadable
// files.
func contentID(dir, rel string, fi os.FileInfo) string {
	id, _ := readContent(dir, rel, fi, -1)
	return id
}

// readContent is contentID that also returns the bytes it hashed when the
// file is a regular one of at most keep bytes (keep < 0: never).
func readContent(dir, rel string, fi os.FileInfo, keep int64) (string, []byte) {
	path := filepath.Join(dir, rel)
	meta := fmt.Sprintf("meta:%d:%d:%v", fi.ModTime().UnixNano(), fi.Size(), fi.Mode())
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return meta, nil
		}
		return "link:" + target, nil
	case !fi.Mode().IsRegular() || fi.Size() > maxHashBytes:
		return meta, nil
	}
	// The path may have been swapped since fi was read: never follow a
	// symlink nor wait on a FIFO, and hash only the regular file fi listed.
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return meta, nil
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !now.Mode().IsRegular() || !os.SameFile(fi, now) {
		return meta, nil
	}
	h := sha256.New()
	var data *bytes.Buffer
	var w io.Writer = h
	if keep >= 0 && fi.Size() <= keep {
		data = &bytes.Buffer{}
		w = io.MultiWriter(h, data)
	}
	if _, err := io.Copy(w, io.LimitReader(f, maxHashBytes+1)); err != nil {
		return meta, nil
	}
	if !stillInside(dir, rel, f) {
		return meta, nil // read through a parent swapped for a symlink
	}
	id := fmt.Sprintf("sha256:%s:%o", hex.EncodeToString(h.Sum(nil)), fi.Mode().Perm())
	if data == nil || int64(data.Len()) > keep {
		return id, nil // grew past keep while reading
	}
	return id, data.Bytes()
}

// stillInside reports whether f, opened at dir/rel, is the file at that
// path inside dir: checked after reading, no component between dir and the
// file is a symlink and the path still names f. O_NOFOLLOW covers only
// the last component; a parent swapped for a link (and back) is caught
// here.
func stillInside(dir, rel string, f *os.File) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := dir
	for _, p := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, p)
		fi, err := os.Lstat(cur)
		if err != nil || !fi.IsDir() {
			return false
		}
	}
	now, err := os.Lstat(filepath.Join(dir, rel))
	if err != nil {
		return false
	}
	opened, err := f.Stat()
	return err == nil && os.SameFile(now, opened)
}

// readWork reads a working file's bytes (at most keep) only if its current
// content identity is want: the stored bytes then are exactly the version's.
func readWork(dir, path, want string, keep int64) ([]byte, int64, bool) {
	fi, err := os.Lstat(filepath.Join(dir, path))
	if err != nil {
		return nil, 0, false
	}
	id, data := readContent(dir, path, fi, keep)
	if id != want {
		return nil, fi.Size(), false
	}
	return data, fi.Size(), true
}

// workMatches reports whether a path still has the content identity want;
// a restored "stat:" identity compares the metadata.
func workMatches(dir, path, want string) bool {
	if strings.HasPrefix(want, statPrefix) {
		fi, err := os.Lstat(filepath.Join(dir, path))
		return err == nil && statID(statOf(fi)) == want
	}
	return workIDOf(dir, path) == want
}

// workIDOf identifies one path's current content, uncached.
func workIDOf(dir, path string) string {
	ids, _ := workIDs(dir, []string{path}, nil, false)
	return ids[path]
}
