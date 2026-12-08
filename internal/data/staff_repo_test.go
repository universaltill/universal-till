package data

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// ut-docs#7941: the staff roster (names only, not till users).

func TestStaffRepo_CreateNormalisesAndRefusesCaseInsensitiveDuplicate(t *testing.T) {
	d := b8OpenDB(t, "staff-dup.db")
	repo := NewStaffRepo(d.DB)
	ctx := t.Context()

	s, err := repo.Create(ctx, "  Alex   Smith ")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Alex Smith" || !s.Active {
		t.Fatalf("created %+v, want name %q active", s, "Alex Smith")
	}
	if _, err := repo.Create(ctx, "alex smith"); !errors.Is(err, ErrStaffNameTaken) {
		t.Fatalf("same name in another case: err = %v, want ErrStaffNameTaken", err)
	}
	if _, err := repo.Create(ctx, "   "); !errors.Is(err, ErrStaffNameEmpty) {
		t.Fatalf("blank name: err = %v, want ErrStaffNameEmpty", err)
	}
	if _, err := repo.Create(ctx, strings.Repeat("é", MaxStaffNameRunes+1)); !errors.Is(err, ErrStaffNameTooLong) {
		t.Fatalf("41-rune name: err = %v, want ErrStaffNameTooLong", err)
	}
	if _, err := repo.Create(ctx, strings.Repeat("é", MaxStaffNameRunes)); err != nil {
		t.Fatalf("40-rune name (multi-byte) must fit: %v", err)
	}
}

func TestStaffRepo_RosterCapOf60(t *testing.T) {
	d := b8OpenDB(t, "staff-cap.db")
	repo := NewStaffRepo(d.DB)
	ctx := t.Context()
	for i := 1; i <= 60; i++ {
		if _, err := repo.Create(ctx, fmt.Sprintf("Staff %d", i)); err != nil {
			t.Fatalf("staff %d of 60: %v", i, err)
		}
	}
	if _, err := repo.Create(ctx, "Staff 61"); !errors.Is(err, ErrStaffRosterFull) {
		t.Fatalf("61st staff: err = %v, want ErrStaffRosterFull", err)
	}
	// Deactivated staff still count: nothing is ever deleted.
	rows, err := repo.List(ctx, false)
	if err != nil || len(rows) != 60 {
		t.Fatalf("List = %d rows, err %v; want 60", len(rows), err)
	}
	if err := repo.SetActive(ctx, rows[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, "Staff 61"); !errors.Is(err, ErrStaffRosterFull) {
		t.Fatalf("61st staff after one deactivation: err = %v, want ErrStaffRosterFull", err)
	}
}

func TestStaffRepo_Rename(t *testing.T) {
	d := b8OpenDB(t, "staff-rename.db")
	repo := NewStaffRepo(d.DB)
	ctx := t.Context()
	alex, _ := repo.Create(ctx, "Alex")
	if _, err := repo.Create(ctx, "Sam"); err != nil {
		t.Fatal(err)
	}

	if err := repo.Rename(ctx, alex.ID, "ALEX"); err != nil {
		t.Fatalf("renaming to a case change of its own name: %v", err)
	}
	if got, _ := repo.Get(ctx, alex.ID); got.Name != "ALEX" {
		t.Fatalf("name after rename = %q, want ALEX", got.Name)
	}
	if err := repo.Rename(ctx, alex.ID, "sam"); !errors.Is(err, ErrStaffNameTaken) {
		t.Fatalf("rename onto another's name: err = %v, want ErrStaffNameTaken", err)
	}
	if err := repo.Rename(ctx, "no-such-id", "Jo"); !errors.Is(err, ErrStaffNotFound) {
		t.Fatalf("rename unknown id: err = %v, want ErrStaffNotFound", err)
	}
	if err := repo.Rename(ctx, alex.ID, " "); !errors.Is(err, ErrStaffNameEmpty) {
		t.Fatalf("rename to blank: err = %v, want ErrStaffNameEmpty", err)
	}
}

func TestStaffRepo_DeactivateHidesFromPickerKeepsRow(t *testing.T) {
	d := b8OpenDB(t, "staff-active.db")
	repo := NewStaffRepo(d.DB)
	ctx := t.Context()
	alex, _ := repo.Create(ctx, "Alex")
	sam, _ := repo.Create(ctx, "Sam")

	if err := repo.SetActive(ctx, alex.ID, false); err != nil {
		t.Fatal(err)
	}
	active, err := repo.List(ctx, true)
	if err != nil || len(active) != 1 || active[0].ID != sam.ID {
		t.Fatalf("active list = %+v, err %v; want only Sam", active, err)
	}
	all, err := repo.List(ctx, false)
	if err != nil || len(all) != 2 {
		t.Fatalf("full list = %+v, err %v; want both", all, err)
	}
	if got, err := repo.Get(ctx, alex.ID); err != nil || got.Active {
		t.Fatalf("Get deactivated = %+v, err %v; want the row, inactive", got, err)
	}
	if err := repo.SetActive(ctx, alex.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Get(ctx, alex.ID); !got.Active {
		t.Fatal("Add back must reactivate")
	}
	if err := repo.SetActive(ctx, "no-such-id", true); !errors.Is(err, ErrStaffNotFound) {
		t.Fatalf("SetActive unknown id: err = %v, want ErrStaffNotFound", err)
	}
	if _, err := repo.Get(ctx, "no-such-id"); !errors.Is(err, ErrStaffNotFound) {
		t.Fatalf("Get unknown id: err = %v, want ErrStaffNotFound", err)
	}
}

func TestShouldAskStaff(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name     string
		override *bool
		shop     bool
		active   int
		want     bool
	}{
		{"shop on, follows", nil, true, 2, true},
		{"shop off, follows", nil, false, 2, false},
		{"item always beats shop off", &yes, false, 2, true},
		{"item never beats shop on", &no, true, 2, false},
		{"no active staff never asks", &yes, true, 0, false},
	}
	for _, c := range cases {
		if got := ShouldAskStaff(c.override, c.shop, c.active); got != c.want {
			t.Errorf("%s: ShouldAskStaff = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestItemAskStaff_RoundTrip(t *testing.T) {
	d := b8OpenDB(t, "staff-item.db")
	b8Item(t, d, "cut", 1500, nil, 1)
	repo := NewStaffRepo(d.DB)
	ctx := t.Context()
	if v, err := repo.ItemAskStaff(ctx, "cut"); err != nil || v != nil {
		t.Fatalf("fresh item override = %v, err %v; want nil (follow shop)", v, err)
	}
	no := false
	if err := repo.SetItemAskStaff(ctx, "cut", &no); err != nil {
		t.Fatal(err)
	}
	if v, _ := repo.ItemAskStaff(ctx, "cut"); v == nil || *v {
		t.Fatalf("override after never = %v, want false", v)
	}
	if err := repo.SetItemAskStaff(ctx, "cut", nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := repo.ItemAskStaff(ctx, "cut"); v != nil {
		t.Fatalf("override after clear = %v, want nil", *v)
	}
	if v, err := repo.ItemAskStaff(ctx, "missing"); err != nil || v != nil {
		t.Fatalf("unknown item = %v, err %v; want nil", v, err)
	}
}
