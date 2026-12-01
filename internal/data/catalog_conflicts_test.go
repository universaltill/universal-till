package data

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// ut-docs#7452: the till-local count of uploaded catalogue changes the cloud
// answered "conflict", kept in the settings table under cloudsync.* keys.

func newConflictsRepo(t *testing.T) (*SettingsRepo, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatalf("create settings: %v", err)
	}
	return NewSettingsRepo(db), db
}

func addConflicts(t *testing.T, r *SettingsRepo, db *sql.DB, n int, at time.Time, commit bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := r.AddCatalogConflictsTx(ctx, tx, n, at); err != nil {
		_ = tx.Rollback()
		t.Fatalf("AddCatalogConflictsTx: %v", err)
	}
	if !commit {
		if err := tx.Rollback(); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		return
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func TestCatalogConflicts_AddsAcrossTxsAndStampsLatest(t *testing.T) {
	r, db := newConflictsRepo(t)
	ctx := context.Background()
	first := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	second := time.Now().UTC().Truncate(time.Second)
	addConflicts(t, r, db, 3, first, true)
	addConflicts(t, r, db, 2, second, true)
	n, at, err := r.CatalogConflicts(ctx)
	if err != nil || n != 5 || !at.Equal(second) {
		t.Fatalf("CatalogConflicts = %d, %v, %v; want 5, %v", n, at, err, second)
	}
}

func TestCatalogConflicts_RollbackLeavesCountUnchanged(t *testing.T) {
	r, db := newConflictsRepo(t)
	addConflicts(t, r, db, 4, time.Now(), false)
	n, at, err := r.CatalogConflicts(context.Background())
	if err != nil || n != 0 || !at.IsZero() {
		t.Fatalf("after rollback = %d, %v, %v; want 0, zero", n, at, err)
	}
}

func TestCatalogConflicts_ZeroWritesNothing(t *testing.T) {
	r, db := newConflictsRepo(t)
	addConflicts(t, r, db, 0, time.Now(), true)
	var c int
	if err := db.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&c); err != nil || c != 0 {
		t.Fatalf("settings rows = %d, %v; want none", c, err)
	}
}

func TestCatalogConflicts_ClearThenFreshCount(t *testing.T) {
	r, db := newConflictsRepo(t)
	ctx := context.Background()
	addConflicts(t, r, db, 3, time.Now(), true)
	if err := r.ClearCatalogConflicts(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n, at, err := r.CatalogConflicts(ctx); err != nil || n != 0 || !at.IsZero() {
		t.Fatalf("after clear = %d, %v, %v", n, at, err)
	}
	addConflicts(t, r, db, 1, time.Now(), true)
	if n, _, err := r.CatalogConflicts(ctx); err != nil || n != 1 {
		t.Fatalf("after clear + 1 = %d, %v; want 1", n, err)
	}
}

func TestCatalogConflicts_KeysArePerTill(t *testing.T) {
	for _, k := range []string{CatalogConflictsUnseenKey, CatalogConflictLastAtKey} {
		if !perTillSetting(k) {
			t.Errorf("%s must be per-till (never LAN-synced)", k)
		}
	}
}

// S1: a dismiss clears both rows only when the stored last_at is the one the
// chip was drawn with, in one transaction.
func TestClearCatalogConflictsIfLastAt(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC) // fixed-date:ok no real-clock check reads it
	seen := at.Format(time.RFC3339)
	t.Run("match clears both", func(t *testing.T) {
		r, db := newConflictsRepo(t)
		addConflicts(t, r, db, 2, at, true)
		ok, err := r.ClearCatalogConflictsIfLastAt(ctx, seen)
		if err != nil || !ok {
			t.Fatalf("clear = %v, %v", ok, err)
		}
		var n int
		_ = db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'cloudsync.catalog.%'`).Scan(&n)
		if n != 0 {
			t.Fatalf("%d rows left", n)
		}
	})
	t.Run("mismatch keeps both", func(t *testing.T) {
		r, db := newConflictsRepo(t)
		addConflicts(t, r, db, 2, at, true)
		ok, err := r.ClearCatalogConflictsIfLastAt(ctx, at.Add(-time.Hour).Format(time.RFC3339))
		if err != nil || ok {
			t.Fatalf("clear = %v, %v, want false", ok, err)
		}
		if n, _, _ := r.CatalogConflicts(ctx); n != 2 {
			t.Fatalf("count = %d, want 2", n)
		}
	})
	t.Run("blank keeps both", func(t *testing.T) {
		r, db := newConflictsRepo(t)
		addConflicts(t, r, db, 2, at, true)
		for _, blank := range []string{"", "  "} {
			if ok, err := r.ClearCatalogConflictsIfLastAt(ctx, blank); err != nil || ok {
				t.Fatalf("blank %q: %v, %v", blank, ok, err)
			}
		}
		if n, _, _ := r.CatalogConflicts(ctx); n != 2 {
			t.Fatalf("count = %d, want 2", n)
		}
	})
	t.Run("nothing stored: false", func(t *testing.T) {
		r, _ := newConflictsRepo(t)
		if ok, err := r.ClearCatalogConflictsIfLastAt(ctx, seen); err != nil || ok {
			t.Fatalf("clear = %v, %v", ok, err)
		}
	})
}
