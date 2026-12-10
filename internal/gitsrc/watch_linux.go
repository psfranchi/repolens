//go:build linux

package gitsrc

import "github.com/fsnotify/fsnotify"

// fsSource is an inotify watcher.
type fsSource struct{ w *fsnotify.Watcher }

func newFSSource() (eventSource, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return fsSource{w}, nil
}

func (s fsSource) Add(path string) error         { return s.w.Add(path) }
func (s fsSource) Remove(path string) error      { return s.w.Remove(path) }
func (s fsSource) Events() <-chan fsnotify.Event { return s.w.Events }
func (s fsSource) Errors() <-chan error          { return s.w.Errors }
func (s fsSource) Close() error                  { return s.w.Close() }
