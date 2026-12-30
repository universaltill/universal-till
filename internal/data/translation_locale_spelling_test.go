package data

import (
	"testing"
)

// ut-docs#8880: an override is one per language and key, however the
// language tag was spelled when it was saved.
func TestTranslationOverrideLocaleSpelling(t *testing.T) {
	db := newTranslationTestDB(t)
	ctx := t.Context()
	r := NewTranslationRepo(db)
	// Rows as an earlier build saved them: raw spellings.
	for _, q := range []string{
		`INSERT INTO translation_overrides (locale,key,value,updated_at,updated_by) VALUES ('ar_QA','k','older','2020-01-01T00:00:00Z','')`,
		`INSERT INTO translation_overrides (locale,key,value,updated_at,updated_by) VALUES ('ar-QA','k','newer','2021-01-01T00:00:00Z','')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.ListOverrides(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["ar-qa"]["k"] != "newer" {
		t.Fatalf("ListOverrides = %v, want ar-qa/k=newer", got)
	}
	if err := r.SetOverride(ctx, "ar-qa", "k", "saved", "", "2022-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM translation_overrides`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after save = %d (%v), want 1", n, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE translation_overrides SET locale='ar-QA'`); err != nil {
		t.Fatal(err)
	}
	cleared, err := r.ClearOverride(ctx, "ar-qa", "k")
	if err != nil || !cleared {
		t.Fatalf("ClearOverride = %v, %v", cleared, err)
	}
}
