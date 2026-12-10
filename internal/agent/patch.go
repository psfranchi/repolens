package agent

import "strings"

// PatchPaths lists the files a Codex apply_patch envelope changes, from
// its headers only (the hunks are never kept):
//
//	*** Add File: <path>
//	*** Update File: <path>
//	*** Move to: <new path>     (after an Update: a rename)
//	*** Delete File: <path>
//
// Relative paths are resolved against cwd. A path listed twice keeps its
// last operation.
func PatchPaths(patch, cwd string, opt Options) []PathChange {
	var out []PathChange
	index := map[string]int{}
	put := func(c PathChange) {
		if i, ok := index[c.Path]; ok {
			out[i] = c
			return
		}
		index[c.Path] = len(out)
		out = append(out, c)
	}
	last := -1 // index in out of the latest Update, for a following Move to
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimRight(line, "\r")
		header, arg, ok := patchHeader(line)
		if !ok {
			continue
		}
		p := absPath(arg, cwd)
		switch header {
		case "Add File":
			put(change(p, "", OpAdd, opt))
			last = -1
		case "Delete File":
			put(change(p, "", OpDelete, opt))
			last = -1
		case "Update File":
			put(change(p, "", OpUpdate, opt))
			last = index[p]
		case "Move to":
			if last < 0 {
				continue
			}
			from := out[last].Path
			delete(index, from)
			out[last] = change(p, from, OpRename, opt)
			index[p] = last
			last = -1
		}
	}
	return out
}

// patchHeader splits "*** <header>: <arg>"; arg must be non-empty.
func patchHeader(line string) (header, arg string, ok bool) {
	rest, ok := strings.CutPrefix(line, "*** ")
	if !ok {
		return "", "", false
	}
	header, arg, ok = strings.Cut(rest, ":")
	arg = strings.TrimSpace(arg)
	if !ok || arg == "" {
		return "", "", false
	}
	switch header {
	case "Add File", "Delete File", "Update File", "Move to":
		return header, arg, true
	}
	return "", "", false
}
