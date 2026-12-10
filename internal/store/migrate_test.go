package store

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

var update = flag.Bool("update", false, "rewrite golden files")

func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMigrateFreshAndReopen(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	ms, _ := loadMigrations(migrations)
	if v, _ := userVersion(ctx, s.r); v != len(ms) || v < 1 {
		t.Fatalf("user_version = %d, want %d", v, len(ms))
	}
	path := s.Path()
	s.Close()
	s2, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err := os.Stat(path + ".bak-v1"); !errors.Is(err, os.ErrNotExist) {
		t.Error("reopening an up-to-date database made a backup")
	}
}

func TestMigrateRefusesNewer(t *testing.T) {
	s := openTest(t)
	path := s.Path()
	s.Close()
	db := rawDB(t, path)
	if _, err := db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, err := Open(path, Options{})
	var ne *NewerError
	if !errors.As(err, &ne) || ne.Version != 99 {
		t.Fatalf("err = %v, want NewerError v99", err)
	}
	if err.Error() != "database is from a newer RepoLens (v99)" {
		t.Errorf("message = %q", err)
	}
}

func TestMigrateBackupAndBrokenRollsBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "x.db")
	db := rawDB(t, path)
	v1 := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a(x INTEGER); INSERT INTO a VALUES (7);")}}
	if err := migrate(ctx, db, path, v1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".bak-v0"); err == nil {
		t.Error("fresh database was backed up")
	}
	broken := fstest.MapFS{
		"0001_a.sql": v1["0001_a.sql"],
		"0002_b.sql": {Data: []byte("CREATE TABLE b(y INTEGER); INSERT INTO nope VALUES (1);")},
	}
	err := migrate(ctx, db, path, broken)
	if err == nil || !strings.Contains(err.Error(), "0002_b.sql") {
		t.Fatalf("err = %v, want failure naming 0002_b.sql", err)
	}
	if v, _ := userVersion(ctx, db); v != 1 {
		t.Errorf("user_version = %d after failed migration, want 1", v)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'b'`).Scan(&n)
	if n != 0 {
		t.Error("table b survived a failed migration")
	}
	fi, err := os.Stat(path + ".bak-v1")
	if err != nil {
		t.Fatalf("no backup: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %o", fi.Mode().Perm())
	}
	bak := rawDB(t, path+".bak-v1")
	var x int
	if err := bak.QueryRow(`SELECT x FROM a`).Scan(&x); err != nil || x != 7 {
		t.Errorf("backup content = %d, %v", x, err)
	}
	fixed := fstest.MapFS{"0001_a.sql": v1["0001_a.sql"], "0002_b.sql": {Data: []byte("CREATE TABLE b(y INTEGER);")}}
	if err := migrate(ctx, db, path, fixed); err != nil {
		t.Fatal(err)
	}
	if v, _ := userVersion(ctx, db); v != 2 {
		t.Errorf("user_version = %d, want 2", v)
	}
	// A verified migration leaves no full copy of the history behind.
	if _, err := os.Stat(path + ".bak-v1"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup kept after a successful migration: %v", err)
	}
}

func TestMigrationsNumbering(t *testing.T) {
	_, err := loadMigrations(fstest.MapFS{"0001_a.sql": {}, "0003_c.sql": {}})
	if err == nil {
		t.Error("gap in migration numbers accepted")
	}
}

func TestSchemaGolden(t *testing.T) {
	s := openTest(t)
	rows, err := s.r.Query(`SELECT type, name, coalesce(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var typ, name, q string
		if err := rows.Scan(&typ, &name, &q); err != nil {
			t.Fatal(err)
		}
		b.WriteString("-- " + typ + " " + name + "\n" + q + ";\n\n")
	}
	golden := filepath.Join("testdata", "schema.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("schema differs from %s (run go test ./internal/store -run SchemaGolden -update after adding a migration)", golden)
	}
}

// Migrations run only under the monitor lock: a database a running monitor
// holds is not migrated under it by another command.
func TestOpenMigratesOnlyUnderLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repolens.db")
	lock, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, Options{}); err == nil {
		s.Close()
		t.Fatal("migrated a database whose lock another holder has")
	}
	s, err := Open(path, Options{Locked: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	lock.Release()
	// Up to date: opening needs no lock.
	lock, _ = AcquireLock(path)
	defer lock.Release()
	if s, err := Open(path, Options{}); err != nil {
		t.Fatalf("up-to-date database refused: %v", err)
	} else {
		s.Close()
	}
}
