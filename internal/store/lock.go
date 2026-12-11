package store

import "fmt"

// LockedError reports that another RepoLens monitor holds the database.
type LockedError struct{ PID int }

func (e *LockedError) Error() string {
	return fmt.Sprintf("already running (pid %d) on this history database; quit it, or pass a different --db for a separate history", e.PID)
}

// LockPath is the lock file guarding the database at dbPath: one monitor per
// database. Registry commands (add, remove, list) do not take it.
func LockPath(dbPath string) string { return dbPath + ".lock" }
