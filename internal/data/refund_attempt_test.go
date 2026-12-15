package data_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/universaltill/universal-till/internal/data"

	_ "modernc.org/sqlite"
)

// ut-docs#7846: lookup and in-tx insert of the committed refund attempts.
func TestRefundAttemptCommitted_Lookup(t *testing.T) {
	// Absolute: another test in this package os.Chdir's and leaks its cwd.
	_, thisFile, _, _ := runtime.Caller(0)
	d, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	t.Cleanup(func() { d.Close() })
	mig, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "db", "migrations", "142_refund_attempts.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(string(mig)); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(d)
	ctx := context.Background()
	if _, ok, err := repo.RefundAttemptCommitted(ctx, "s1", "a1"); err != nil || ok {
		t.Fatalf("miss = %v %v", ok, err)
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertRefundAttemptTx(ctx, tx, "s1", "a1", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertRefundAttemptTx(ctx, tx, "s1", "a1", "r2"); !errors.Is(err, data.ErrRefundAttemptCommitted) {
		t.Fatalf("duplicate = %v, want ErrRefundAttemptCommitted", err)
	}
	if err := repo.InsertRefundAttemptTx(ctx, tx, "s1", "", "r3"); err != nil {
		t.Fatalf("empty id = %v, want nil", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	id, ok, err := repo.RefundAttemptCommitted(ctx, "s1", "a1")
	if err != nil || !ok || id != "r1" {
		t.Fatalf("hit = %q %v %v", id, ok, err)
	}
	if _, ok, _ := repo.RefundAttemptCommitted(ctx, "s2", "a1"); ok {
		t.Error("same attempt on another sale reported committed")
	}
}
