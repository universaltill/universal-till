package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#7598: the boot number jump rotates the main till's journal epoch
// and writes the cut (the last activity in the restored data).

func TestJumpRotatesJournalEpochAndStoresCut_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	saleAt := now.Add(-3 * time.Hour)
	zAt := now.Add(-2 * time.Hour)
	seedRestoreSale(t, dbx, "000000001", saleAt)
	seedRestoreZ(t, dbx, "eod", 1, zAt)
	setRestoreSetting(t, dbx, JournalEpochKey, "old-epoch")
	if _, err := dbx.repo.JumpNumbersAfterRestore(ctx, now, "tok"); err != nil {
		t.Fatal(err)
	}
	e1 := epochGetSetting(t, dbx, JournalEpochKey)
	if e1 == "" || e1 == "old-epoch" {
		t.Fatalf("epoch %q was not rotated", e1)
	}
	if cut := epochGetSetting(t, dbx, JournalEpochCutKey); cut != zAt.Format(time.RFC3339) {
		t.Fatalf("cut %q, want the later of sale and Z %q", cut, zAt.Format(time.RFC3339))
	}
	if r, err := dbx.repo.JumpNumbersAfterRestore(ctx, now, "tok"); err != nil || !r.AlreadyApplied {
		t.Fatalf("second jump: %+v %v", r, err)
	}
	if e2 := epochGetSetting(t, dbx, JournalEpochKey); e2 != e1 {
		t.Fatalf("a repeated jump rotated the epoch again: %q -> %q", e1, e2)
	}
}

func TestCutClampedToRestoredAt_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedRestoreSale(t, dbx, "000000001", now.Add(48*time.Hour))
	if _, err := dbx.repo.JumpNumbersAfterRestore(context.Background(), now, "tok"); err != nil {
		t.Fatal(err)
	}
	if cut := epochGetSetting(t, dbx, JournalEpochCutKey); cut != now.Format(time.RFC3339) {
		t.Fatalf("cut %q, want clamped to %q", cut, now.Format(time.RFC3339))
	}
}

func TestCutForBackupWithNoActivity_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	if _, err := dbx.repo.JumpNumbersAfterRestore(context.Background(), time.Now(), "tok"); err != nil {
		t.Fatal(err)
	}
	if cut := epochGetSetting(t, dbx, JournalEpochCutKey); cut != JournalEpochCutNoActivity {
		t.Fatalf("cut %q, want %q", cut, JournalEpochCutNoActivity)
	}
	if epochGetSetting(t, dbx, JournalEpochKey) == "" {
		t.Fatal("no epoch minted")
	}
}
