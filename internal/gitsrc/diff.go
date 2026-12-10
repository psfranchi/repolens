package gitsrc

import (
	"bytes"

	"github.com/psfranchi/repolens/internal/model"
)

// maxDiffBytes caps a diff preview; larger output is reported, not shown.
const maxDiffBytes = 1 << 20

// ClassifyDiff turns `git diff`/`git show` output into a model.Diff: hunks,
// or the reason no preview is available. size is the file size reported with
// an unavailable preview.
func ClassifyDiff(out []byte, truncated bool, size int64) model.Diff {
	switch {
	case truncated:
		return model.Diff{Unavailable: "diff over the 1 MB preview limit", Size: size}
	case isBinaryDiff(out):
		return model.Diff{Unavailable: "binary file", Size: size}
	}
	return model.Diff{Hunks: model.ParseHunks(string(out)), Size: size}
}

func isBinaryDiff(out []byte) bool {
	for _, line := range bytes.Split(out, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("@@")) {
			return false // text hunks start before any binary marker could
		}
		if bytes.HasPrefix(line, []byte("Binary files ")) && bytes.HasSuffix(line, []byte(" differ")) ||
			bytes.Equal(line, []byte("GIT binary patch")) {
			return true
		}
	}
	return false
}
