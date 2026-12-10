//go:build !unix

package store

import "os"

func checkDir(string) error { return nil }

func openPrivate(path string, flag int) (*os.File, error) {
	return os.OpenFile(path, flag|os.O_CREATE, 0o600)
}
