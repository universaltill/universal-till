package data

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/universaltill/universal-till/internal/shopoverrides"
)

func overridesRepo(t *testing.T) *SettingsRepo {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	return NewSettingsRepo(db)
}

func overridesOf(t *testing.T, r *SettingsRepo) shopoverrides.Doc {
	t.Helper()
	raw, _, err := r.Get(context.Background(), shopoverrides.Key)
	if err != nil {
		t.Fatal(err)
	}
	return shopoverrides.Parse(raw)
}

func TestSettingsWrite_KeepsOverridesInStep(t *testing.T) {
	ctx := context.Background()
	r := overridesRepo(t)
	ledger := `{"id":"service","version":1,"seeded":{"sale.browsing_mode":"category_tabs"}}`
	if err := r.SetMany(ctx, map[string]string{shopoverrides.LedgerKey: ledger, "sale.browsing_mode": "category_tabs"}); err != nil {
		t.Fatal(err)
	}
	if overridesOf(t, r).Len() != 0 {
		t.Fatal("applying the template's own value must create no override")
	}
	if err := r.Set(ctx, "sale.browsing_mode", "strip_overflow"); err != nil {
		t.Fatal(err)
	}
	if v, ok := overridesOf(t, r).Get(shopoverrides.KindSetting, "sale.browsing_mode"); !ok || v != "strip_overflow" {
		t.Fatalf("a shop's own value must be recorded as an override, got %q %v", v, ok)
	}
	if err := r.Set(ctx, "sale.browsing_mode", "category_tabs"); err != nil {
		t.Fatal(err)
	}
	if overridesOf(t, r).Len() != 0 {
		t.Fatal("going back to the template's value must drop the override")
	}
	// An ordinary key never creates one.
	if err := r.Set(ctx, "store.name", "Shop"); err != nil {
		t.Fatal(err)
	}
	if overridesOf(t, r).Len() != 0 {
		t.Fatal("an ordinary setting created an override")
	}
}

func TestSettingsWrite_AdditionalTillNeverEditsTheDocument(t *testing.T) {
	ctx := context.Background()
	r := overridesRepo(t)
	_ = r.SetMany(ctx, map[string]string{shopoverrides.LedgerKey: `{"seeded":{}}`, "sync.primary_url": "http://main"})
	if err := r.Set(ctx, "sell.ask_staff", "true"); err != nil {
		t.Fatal(err)
	}
	if overridesOf(t, r).Len() != 0 {
		t.Fatal("an additional till wrote the shop's overrides document")
	}
}
