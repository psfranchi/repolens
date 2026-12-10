package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Migrations are forward-only: migrations/NNNN_name.sql, applied in order,
// each in its own transaction that also sets PRAGMA user_version = NNNN.
// Before migrating a database that already has a schema, it is copied to
// <db>.bak-v<N> (VACUUM INTO); rolling back means restoring that copy. The
// copy holds every stored snapshot, so it is deleted once the migrated
// database passes PRAGMA integrity_check, and kept only on failure. Purge
// deletes any left over.
//
//go:embed migrations/*.sql
var embedded embed.FS

var migrations = mustSub(embedded, "migrations")

func mustSub(f fs.FS, dir string) fs.FS {
	s, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return s
}

// NewerError reports a database written by a newer RepoLens.
type NewerError struct{ Version, Latest int }

func (e *NewerError) Error() string {
	return fmt.Sprintf("database is from a newer RepoLens (v%d)", e.Version)
}

type migration struct {
	version int
	name    string
	sql     string
}

// loadMigrations reads NNNN_*.sql files; versions must run 1..N without gaps.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []migration
	for i, n := range names {
		num, _, ok := strings.Cut(n, "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || v != i+1 {
			return nil, fmt.Errorf("migration %s: want version %04d", n, i+1)
		}
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: path.Base(n), sql: string(b)})
	}
	return out, nil
}

func userVersion(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
	return v, err
}

// migrate brings the database at dbPath (open as db) to the latest version
// in fsys.
func migrate(ctx context.Context, db *sql.DB, dbPath string, fsys fs.FS) error {
	ms, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	latest := len(ms)
	cur, err := userVersion(ctx, db)
	if err != nil {
		return err
	}
	if cur > latest {
		return &NewerError{Version: cur, Latest: latest}
	}
	if cur == latest {
		return nil
	}
	bak := ""
	if cur > 0 {
		bak = fmt.Sprintf("%s.bak-v%d", dbPath, cur)
		if err := backup(ctx, db, bak); err != nil {
			return fmt.Errorf("backup before migrating: %w", err)
		}
	}
	for _, m := range ms[cur:] {
		if err := apply(ctx, db, m); err != nil {
			return err
		}
	}
	if bak == "" {
		return nil
	}
	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		return fmt.Errorf("integrity check after migrating failed (%q, %v); backup kept at %s", check, err, bak)
	}
	return os.Remove(bak)
}

// backupFiles lists the migration backups of the database at dbPath.
func backupFiles(dbPath string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Dir(dbPath))
	if err != nil {
		return nil, err
	}
	var out []string
	prefix := filepath.Base(dbPath) + ".bak-v"
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix) && !e.IsDir() {
			out = append(out, filepath.Join(filepath.Dir(dbPath), e.Name()))
		}
	}
	return out, nil
}

// apply runs one migration in a transaction, unless another process applied
// it meanwhile.
func apply(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cur, err := userVersion(ctx, tx)
	if err != nil {
		return err
	}
	if cur >= m.version {
		return nil
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
		return err
	}
	return tx.Commit()
}

// backup copies the database to file (0600), replacing an earlier copy.
func backup(ctx context.Context, db *sql.DB, file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", file)
	return err
}
