//go:build !linux

package gitsrc

// newFSSource: only inotify is supported; kqueue and others would hold a
// descriptor per file. Checkouts poll instead.
func newFSSource() (eventSource, error) { return nil, errNoWatcher }
