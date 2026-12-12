package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/recovery"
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
