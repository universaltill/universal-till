package data

import (
	"context"
	"errors"
	"testing"
)

// ut-docs#7595: closing is a compare-and-set on closed_at IS NULL, so a
// second close (a double tap, two tills) changes nothing and says so.
func TestUpdateShiftClose_SecondCloseAffectsNothing(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	if err := dbx.repo.InsertShift(ctx, nil, "s1", "reg1", "user1", 10000, "2026-01-01T08:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := dbx.repo.UpdateShiftClose(ctx, nil, "s1", 10000, 10000, 6000, "first", "", "2026-01-01T18:00:00Z"); err != nil {
		t.Fatalf("first close: %v", err)
	}
	err := dbx.repo.UpdateShiftClose(ctx, nil, "s1", 99999, 1, 2, "second", "", "2026-01-01T19:00:00Z")
	if !errors.Is(err, ErrShiftNotOpen) {
		t.Fatalf("second close err = %v, want ErrShiftNotOpen", err)
	}
	var closing int64
	var note string
	if err := dbx.d.DB.QueryRow(`SELECT closing_cash, note FROM shifts WHERE id='s1'`).Scan(&closing, &note); err != nil {
		t.Fatal(err)
	}
	if closing != 10000 || note != "first" {
		t.Fatalf("the first close must stand, got closing=%d note=%q", closing, note)
	}
	if _, _, _, _, err := dbx.repo.LoadShiftForClose(ctx, nil, "s1"); !errors.Is(err, ErrShiftNotOpen) {
		t.Fatalf("LoadShiftForClose on a closed shift err = %v, want ErrShiftNotOpen", err)
	}
}
