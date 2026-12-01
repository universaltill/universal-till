package plugindb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func arMigs(n int) []Migration {
	all := []Migration{
		{Version: 1, Name: "one", SQL: "CREATE TABLE a(id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "two", SQL: "CREATE TABLE b(id INTEGER PRIMARY KEY);"},
		{Version: 3, Name: "three", SQL: "CREATE TABLE c(id INTEGER PRIMARY KEY);"},
	}
	return all[:n]
}

// arSeed creates plugin id's database with the first n migrations applied
// and closes it.
func arSeed(t *testing.T, m *Manager, id string, n int) {
	t.Helper()
	if _, err := m.Open(context.Background(), id, Options{Migrations: arMigs(n)}); err != nil {
		t.Fatalf("seed %s at %d: %v", id, n, err)
	}
	if err := m.Close(id); err != nil {
		t.Fatal(err)
	}
}

func TestAppliedMigrationsCountsLedger_7238(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	m := NewManager(root, nil)

	// Database at migration 1, the artifact carries 1..3.
	arSeed(t, m, "p-old", 1)
	applied, exists, err := m.AppliedMigrations(ctx, "p-old", arMigs(3))
	if err != nil || !exists || applied != 1 {
		t.Fatalf("AppliedMigrations(at 1 of 3) = %d, %v, %v; want 1, true, nil", applied, exists, err)
	}

	// Fully migrated.
	arSeed(t, m, "p-cur", 3)
	applied, exists, err = m.AppliedMigrations(ctx, "p-cur", arMigs(3))
	if err != nil || !exists || applied != 3 {
		t.Fatalf("AppliedMigrations(at 3 of 3) = %d, %v, %v; want 3, true, nil", applied, exists, err)
	}

	// No file, and nothing is created by asking.
	applied, exists, err = m.AppliedMigrations(ctx, "p-none", arMigs(3))
	if err != nil || exists || applied != 0 {
		t.Fatalf("AppliedMigrations(no file) = %d, %v, %v; want 0, false, nil", applied, exists, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "p-none")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("asking must not create the plugin's directory (lstat err = %v)", err)
	}

	// A zero-byte file is "no database".
	if err := os.MkdirAll(filepath.Join(root, "p-empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "p-empty", DBFileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	applied, exists, err = m.AppliedMigrations(ctx, "p-empty", arMigs(3))
	if err != nil || exists || applied != 0 {
		t.Fatalf("AppliedMigrations(zero-byte file) = %d, %v, %v; want 0, false, nil", applied, exists, err)
	}

	// Ledger at 3, the artifact carries only 1..2: the database is newer.
	arSeed(t, m, "p-new", 3)
	before, _ := os.ReadFile(filepath.Join(root, "p-new", DBFileName))
	_, _, err = m.AppliedMigrations(ctx, "p-new", arMigs(2))
	if !errors.Is(err, ErrMigrationBehind) {
		t.Fatalf("AppliedMigrations(at 3 of 2) err = %v, want ErrMigrationBehind", err)
	}
	after, _ := os.ReadFile(filepath.Join(root, "p-new", DBFileName))
	if string(before) != string(after) {
		t.Fatal("reading the ledger changed the database file")
	}

	// An invalid id is refused.
	if _, _, err := m.AppliedMigrations(ctx, "../x", arMigs(1)); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("AppliedMigrations(bad id) err = %v, want ErrInvalidID", err)
	}
}
