package shopoverrides

import (
	"context"
	"testing"
	"time"
)

var t0 = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) // fixed-date:ok pure value test, no clock read

func TestEffective_OverrideThenBaselineThenDefault(t *testing.T) {
	var d Doc
	base := map[string]string{"sale.browsing_mode": "category_tabs"}
	if got := Effective(d, base, "sale.browsing_mode", "all_filter_chips"); got != "category_tabs" {
		t.Fatalf("no override: got %q, want the baseline category_tabs", got)
	}
	if got := Effective(d, nil, "sale.browsing_mode", "all_filter_chips"); got != "all_filter_chips" {
		t.Fatalf("no baseline: got %q, want the registry default all_filter_chips", got)
	}
	_ = d.Set(KindSetting, "sale.browsing_mode", "strip_overflow", t0)
	if got := Effective(d, base, "sale.browsing_mode", "all_filter_chips"); got != "strip_overflow" {
		t.Fatalf("override: got %q, want strip_overflow", got)
	}
}

func TestDoc_RoundTripBoundsAndEmpty(t *testing.T) {
	var d Doc
	if err := d.Set(KindMenu, "/tables", TileHidden, t0); err != nil {
		t.Fatal(err)
	}
	back := Parse(d.Encode())
	if v, ok := back.Get(KindMenu, "/tables"); !ok || v != TileHidden {
		t.Fatalf("round trip lost the override: %q %v", v, ok)
	}
	if got := (Doc{}).Encode(); got != "" {
		t.Fatalf("empty document encodes to %q, want empty", got)
	}
	if got := Parse("not json"); got.Len() != 0 {
		t.Fatalf("garbage parsed to %d entries, want 0", got.Len())
	}
	if err := d.Set(KindSetting, "k", string(make([]byte, MaxValueLen+1)), t0); err == nil {
		t.Fatal("a value over 256 characters was accepted")
	}
	full := Doc{}
	for i := 0; i < MaxEntries; i++ {
		_ = full.Set(KindMenu, "/t"+string(rune('a'+i%26))+string(rune('a'+i/26)), TileHidden, t0)
	}
	if full.Len() != MaxEntries {
		t.Fatalf("filled %d entries, want %d", full.Len(), MaxEntries)
	}
	if err := full.Set(KindMenu, "/one-more", TileHidden, t0); err != ErrTooMany {
		t.Fatalf("301st entry: err = %v, want ErrTooMany", err)
	}
}

func TestApplyValueChanges(t *testing.T) {
	base := map[string]string{"sale.order_type_prompt": "at_pay"}
	var d Doc
	ApplyValueChanges(&d, true, base, map[string]string{"sale.order_type_prompt": "top"}, t0)
	if v, _ := d.Get(KindSetting, "sale.order_type_prompt"); v != "top" {
		t.Fatalf("a value off the baseline must become an override, got %q", v)
	}
	ApplyValueChanges(&d, true, base, map[string]string{"sale.order_type_prompt": "at_pay"}, t0)
	if d.Len() != 0 {
		t.Fatalf("back at the baseline must drop the override, %d left", d.Len())
	}
	ApplyValueChanges(&d, false, base, map[string]string{"sale.order_type_prompt": "top"}, t0)
	if d.Len() != 0 {
		t.Fatal("a legacy shop (no ledger) must get no value overrides")
	}
	ApplyValueChanges(&d, true, base, map[string]string{"payments.provider": "x", "store.name": "y"}, t0)
	if d.Len() != 0 {
		t.Fatal("a key outside the template-default set must never become an override")
	}
}

type memStore map[string]string

func (m memStore) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := m[k]
	return v, ok, nil
}
func (m memStore) SetMany(_ context.Context, kv map[string]string) error {
	for k, v := range kv {
		m[k] = v
	}
	return nil
}
func (m memStore) Delete(_ context.Context, k string) error { delete(m, k); return nil }

func TestMigrate_FromOldKeys(t *testing.T) {
	ctx := context.Background()
	st := memStore{
		LedgerKey:               `{"id":"service","version":1,"seeded":{"sale.browsing_mode":"category_tabs","sell.ask_staff":"true"}}`,
		"sale.browsing_mode":    "strip_overflow", // changed by the shop
		"sell.ask_staff":        "true",           // untouched
		"menu.user_hidden_keys": `["/reports"]`,
		"menu.restored_keys":    `["/tables"]`,
	}
	n, err := Migrate(ctx, st, t0)
	if err != nil || n != 3 {
		t.Fatalf("Migrate = %d, %v; want 3 overrides (1 value, 1 hidden, 1 shown)", n, err)
	}
	d := Parse(st[Key])
	if v, _ := d.Get(KindSetting, "sale.browsing_mode"); v != "strip_overflow" {
		t.Fatalf("browsing_mode override = %q, want strip_overflow", v)
	}
	if _, has := d.Get(KindSetting, "sell.ask_staff"); has {
		t.Fatal("an untouched seeded value must not become an override")
	}
	if !d.Tiles(TileHidden)["/reports"] || !d.Tiles(TileShown)["/tables"] {
		t.Fatalf("tiles not migrated: hidden=%v shown=%v", d.Tiles(TileHidden), d.Tiles(TileShown))
	}
	if _, left := st["menu.user_hidden_keys"]; left {
		t.Fatal("the old hidden key must be removed")
	}
	if _, left := st["menu.restored_keys"]; left {
		t.Fatal("the old restored key must be removed")
	}
	before := st[Key]
	if n, err := Migrate(ctx, st, t0.Add(time.Hour)); err != nil || n != 0 || st[Key] != before {
		t.Fatalf("second run = %d, %v, changed=%v; want a no-op", n, err, st[Key] != before)
	}
}

func TestMigrate_LegacyShopNoLedgerStillMigratesTiles(t *testing.T) {
	st := memStore{"menu.user_hidden_keys": `["/reports"]`, "sale.browsing_mode": "strip_overflow"}
	if n, err := Migrate(context.Background(), st, t0); err != nil || n != 1 {
		t.Fatalf("Migrate = %d, %v; want 1 (the hide only, no value overrides without a ledger)", n, err)
	}
}
