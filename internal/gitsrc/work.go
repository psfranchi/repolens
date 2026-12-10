package gitsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
		st := fmt.Sprintf("%d:%d:%v", fi.ModTime().UnixNano(), fi.Size(), fi.Mode())
		prev, ok := old[p]
		if ok && prev.stat == st && (!rehash || budget < fi.Size()) {
			ids[p], cache[p] = prev.id, prev
			continue
		}
		if ok && prev.stat == st {
			budget -= fi.Size()
		}
		id := contentID(filepath.Join(dir, p), fi)
		ids[p], cache[p] = id, workEntry{st, id}
	}
	return ids, cache
}

// contentID identifies a file's content: a hash of its bytes (or of a
// symlink's target), or its metadata for directories, large or unreadable
// files.
func contentID(path string, fi os.FileInfo) string {
	meta := fmt.Sprintf("meta:%d:%d:%v", fi.ModTime().UnixNano(), fi.Size(), fi.Mode())
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return meta
		}
		return "link:" + target
	case !fi.Mode().IsRegular() || fi.Size() > maxHashBytes:
		return meta
	}
	// The path may have been swapped since fi was read: never follow a
	// symlink nor wait on a FIFO, and hash only the regular file fi listed.
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return meta
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !now.Mode().IsRegular() || !os.SameFile(fi, now) {
		return meta
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxHashBytes+1)); err != nil {
		return meta
	}
	return fmt.Sprintf("sha256:%s:%o", hex.EncodeToString(h.Sum(nil)), fi.Mode().Perm())
}

// workIDOf identifies one path's current content, uncached.
func workIDOf(dir, path string) string {
	ids, _ := workIDs(dir, []string{path}, nil, false)
	return ids[path]
}
