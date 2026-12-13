package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/recovery"
	"github.com/universaltill/universal-till/internal/server"
)

// ut-docs#8028: only "this build is older than the data" can mean a
// half-finished update; every other failure kind leaves selfupdate alone.
func TestNoteBootFailure_OnlyForAppOlderThanData(t *testing.T) {
	orig := noteNewerDataAtBoot
	t.Cleanup(func() { noteNewerDataAtBoot = orig })
	for _, k := range []recovery.Kind{recovery.KindMigration, recovery.KindDBOpen, recovery.KindDiskFull, recovery.KindAppOlderThanData} {
		calls := 0
		noteNewerDataAtBoot = func() bool { calls++; return true }
		noteBootFailure(recovery.Failure{Kind: k})
		want := 0
		if k == recovery.KindAppOlderThanData {
			want = 1
		}
		if calls != want {
			t.Errorf("kind %s: hook called %d times, want %d", k, calls, want)
		}
	}
}

// ut-docs#8028: Run itself tells selfupdate about a newer database before
// recovery mode takes over (the unit test above only covers the filter).
func TestRun_NotesNewerDataBeforeRecovery(t *testing.T) {
	dataDir, _ := bootEnv(t)
	d, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		t.Fatal(err)
	}
	var max int
	if err := d.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&max); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO schema_migrations(version, name, checksum) VALUES (?, ?, ?)`, max+1, "future.sql", "x"); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	origNote, origServe := noteNewerDataAtBoot, recoveryServe
	t.Cleanup(func() { noteNewerDataAtBoot, recoveryServe = origNote, origServe })
	calls := 0
	noteNewerDataAtBoot = func() bool { calls++; return true }
	callsAtRecovery := -1
	var kind recovery.Kind
	recoveryServe = func(ctx context.Context, cfg *config.Config, failure recovery.Failure) (recovery.Result, error) {
		callsAtRecovery, kind = calls, failure.Kind
		return recovery.Shutdown, nil
	}
	_ = Run(context.Background())
	if kind != recovery.KindAppOlderThanData {
		t.Fatalf("recovery kind = %q, want %q", kind, recovery.KindAppOlderThanData)
	}
	if callsAtRecovery != 1 {
		t.Fatalf("noteNewerDataAtBoot called %d times before recovery mode, want 1", callsAtRecovery)
	}
}

// ut-docs#8150: a refused migration for lack of room raises the existing
// disk.low Problem; any other failure does not.
func TestRaiseBootDiskProblem_OnlyForMigrationDiskLow(t *testing.T) {
	logging.ResolveProblems(server.ProblemKeyDiskLow)
	t.Cleanup(func() { logging.ResolveProblems(server.ProblemKeyDiskLow) })
	raiseBootDiskProblem(errors.New("run migrations: exec migration 3: boom"))
	if logging.HasOpenProblem(server.ProblemKeyDiskLow) {
		t.Fatal("unrelated failure raised disk.low")
	}
	raiseBootDiskProblem(fmt.Errorf("run migrations: %w", db.ErrMigrationDiskLow))
	if !logging.HasOpenProblem(server.ProblemKeyDiskLow) {
		t.Fatal("ErrMigrationDiskLow did not raise disk.low")
	}
}

// ut-docs#8150 review m2: every Retry fails the same way; one disk.low entry
// per episode, not one per Retry.
func TestRaiseBootDiskProblem_OneEntryPerEpisode(t *testing.T) {
	logging.ResolveProblems(server.ProblemKeyDiskLow)
	t.Cleanup(func() { logging.ResolveProblems(server.ProblemKeyDiskLow) })
	err := fmt.Errorf("run migrations: %w", db.ErrMigrationDiskLow)
	for i := 0; i < 3; i++ {
		raiseBootDiskProblem(err)
	}
	n := 0
	for _, p := range logging.OpenProblems(time.Now(), 0) {
		if p.Key == server.ProblemKeyDiskLow {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("open disk.low entries after 3 Retries = %d, want 1", n)
	}
}
