package gitsrc

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/snapshot"
)

// maxCatFileBytes caps the output of one poll's `git cat-file --batch`.
const maxCatFileBytes = 64 << 20

// excluded reports whether the snapshot policy keeps path's content out of
// history (sensitive paths).
func (c *Collector) excluded(path string) bool {
	out, _ := c.policy.Classify(path, 0, nil)
	return out == snapshot.Excluded
}

// sensitive reports whether a stored version's content must not be shown
// as a snapshot: it, its path or its rename source is excluded.
func (c *Collector) sensitive(v StoredVersion) bool {
	return v.Snapshot == SnapExcluded || c.excluded(v.Path) || (v.OrigPath != "" && c.excluded(v.OrigPath))
}

// capture adds content to the new versions the last reconcile recorded:
// the working file, read again only if it still has the content identity
// the version was created with (so the stored bytes and the fingerprint
// agree), and the index blob, read with one `git cat-file --batch` for
// blobs history does not hold yet. The HEAD side is the version's HEAD blob
// OID only: it lives in a commit. Sensitive, binary and oversized content
// is recorded as metadata only.
func (c *Collector) capture(ctx context.Context, co *checkout, guard []string, u *model.Update) {
	recs := co.tr.rec.versions
	var oids []string
	for i := range recs {
		r := &recs[i]
		if !r.New {
			continue
		}
		path := r.Version.Path
		if c.excluded(path) || (r.Version.OrigPath != "" && c.excluded(r.Version.OrigPath)) {
			r.Snapshot = SnapExcluded
			if fi, err := os.Lstat(filepath.Join(co.path, path)); err == nil {
				r.Size = fi.Size()
			}
			continue
		}
		r.Snapshot, r.Size, r.Work = c.captureWork(co.path, path, co.tr.fp[path].Work)
		if hasBlob(r.IndexOID) && !contains(oids, r.IndexOID) {
			oids = append(oids, r.IndexOID)
		}
	}
	if len(oids) > 0 {
		c.captureIndex(ctx, co, guard, oids, recs)
	}
	snaps := map[string]string{}
	for _, r := range recs {
		if r.New {
			snaps[r.Version.ID] = r.Snapshot
		}
	}
	for _, e := range u.Events {
		if e.Version != nil {
			if s, ok := snaps[e.Version.ID]; ok {
				e.Version.Snapshot = s
			}
		}
	}
}

// captureWork classifies (and, when stored, reads) a working file whose
// content identity is want.
func (c *Collector) captureWork(dir, path, want string) (string, int64, []byte) {
	if want == "absent" {
		return SnapAbsent, 0, nil
	}
	fi, err := os.Lstat(filepath.Join(dir, path))
	if err != nil {
		return SnapAbsent, 0, nil
	}
	size := fi.Size()
	switch {
	case !fi.Mode().IsRegular() || !strings.HasPrefix(want, "sha256:"):
		if fi.Mode().IsRegular() && size > c.policy.MaxFileBytes {
			return SnapTooLarge, size, nil
		}
		return SnapNone, size, nil
	case size > c.policy.MaxFileBytes:
		return SnapTooLarge, size, nil
	}
	data, size, ok := readWork(dir, path, want, c.policy.MaxFileBytes)
	if !ok || data == nil {
		return SnapNone, size, nil // changed since the poll: the next one records it
	}
	switch out, _ := c.policy.Classify(path, int64(len(data)), data); out {
	case snapshot.Stored:
		return SnapStored, size, data
	case snapshot.Binary:
		return SnapBinary, size, nil
	case snapshot.TooLarge:
		return SnapTooLarge, size, nil
	}
	return SnapExcluded, size, nil
}

// captureIndex attaches index blob content to the versions naming oids.
func (c *Collector) captureIndex(ctx context.Context, co *checkout, guard []string, oids []string, recs []VersionRecord) {
	known, err := c.journal.KnownGitBlobs(ctx, co.tr.ident.ID, oids)
	if err != nil {
		known = nil
	}
	var missing []string
	for _, o := range oids {
		if !known[o] {
			missing = append(missing, o)
		}
	}
	data := map[string][]byte{}
	if len(missing) > 0 {
		data = catBlobs(ctx, co.path, guard, missing, c.policy.MaxFileBytes)
	}
	for i := range recs {
		r := &recs[i]
		if !r.New || r.Snapshot == SnapExcluded || !hasBlob(r.IndexOID) {
			continue
		}
		b, read := data[r.IndexOID]
		switch {
		case known[r.IndexOID]:
			r.IndexStored = true
		case read:
			out, _ := c.policy.Classify(r.Version.Path, int64(len(b)), b)
			if out == snapshot.Stored {
				r.Index = b
			}
			if r.Snapshot == SnapAbsent && out != snapshot.Stored {
				r.Snapshot = string(out)
			}
		}
	}
}

// hasBlob reports whether a status blob OID names a blob (not all zeros).
func hasBlob(oid string) bool { return strings.Trim(oid, "0") != "" }

// catBlobs reads blobs with one `git cat-file --batch`. Blobs over maxEach
// bytes, missing ones and any past the output cap are left out.
func catBlobs(ctx context.Context, dir string, guard []string, oids []string, maxEach int64) map[string][]byte {
	var in bytes.Buffer
	for _, o := range oids {
		fmt.Fprintln(&in, o)
	}
	limit := min(int64(maxCatFileBytes), int64(len(oids))*(maxEach+128))
	out, _, err := runGit(ctx, gitCall{dir: dir, guard: guard, limit: int(limit), stdin: in.Bytes()}, "cat-file", "--batch")
	if err != nil {
		return nil
	}
	return parseCatFile(out, maxEach)
}

// parseCatFile parses `git cat-file --batch` output: "<oid> <type> <size>\n
// <content>\n" or "<oid> missing\n" per object. A truncated tail is dropped.
func parseCatFile(out []byte, maxEach int64) map[string][]byte {
	blobs := map[string][]byte{}
	for len(out) > 0 {
		nl := bytes.IndexByte(out, '\n')
		if nl < 0 {
			break
		}
		f := strings.Fields(string(out[:nl]))
		out = out[nl+1:]
		if len(f) != 3 {
			continue // "<oid> missing"
		}
		n, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || int64(len(out)) < n+1 {
			break
		}
		if f[1] == "blob" && n <= maxEach {
			blobs[f[0]] = append([]byte{}, out[:n]...)
		}
		out = out[n+1:]
	}
	return blobs
}
