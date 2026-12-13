package data

import (
	"context"
	"testing"
)

// Layers, lowest to highest: the code seed, the cached table (the cloud's
// version), the baseline the type gave, the shop's own override.
func TestEffectiveValue_LayersCodeSeedTableBaselineOverride(t *testing.T) {
	r, db := historyRepo(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.Set(ctx, ShopTypeKey, "service"))
	// Layer 1: no table row at all -> the code seed (a service shop sells without tracking stock).
	if v, ok, _ := r.EffectiveValue(ctx, "pos.allow_negative_inventory"); !ok || v != "true" {
		t.Fatalf("code seed layer = %q %v, want true", v, ok)
	}
	// Get stays the stored row only (the effective value is materialised into it).
	if _, ok, _ := r.Get(ctx, "pos.allow_negative_inventory"); ok {
		t.Fatal("Get must not invent a row")
	}
	// The template is the full matrix: every type carries every key, so even a
	// key the service seeds never touch has its explicit code default.
	if v, ok, _ := r.EffectiveValue(ctx, "sale.display_no_scheme"); !ok || v != "trading_period_reset" {
		t.Fatalf("service display_no_scheme = %q %v, want the explicit code default", v, ok)
	}
	// A key outside the template has no layer at all.
	if _, ok, _ := r.EffectiveValue(ctx, "store.name"); ok {
		t.Fatal("a non-template key has no default")
	}
	// Layer 2: the seeded table, then a cloud version above it.
	must(r.SeedShopTypeDefaults(ctx))
	must(r.SeedShopTypeDefaults(ctx)) // idempotent
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM shop_type_default WHERE shop_type='service' AND version=0`).Scan(&n)
	if n == 0 {
		t.Fatal("the code seed lands in the table at version 0")
	}
	must(r.Set(ctx, ShopTypeKey, "retail"))
	if v, _, _ := r.EffectiveValue(ctx, "sale.browsing_mode"); v != "strip_overflow" {
		t.Fatalf("retail table default = %q", v)
	}
	got, err := r.ReplaceCloudShopTypeDefaults(ctx, []ShopTypeDefault{
		{ShopType: "retail", Key: "sale.browsing_mode", Value: "category_tabs", Version: 2},
		{ShopType: "retail", Key: "payment.default_method", Value: "cash", Version: 2},  // denied family: ignored
		{ShopType: "retail", Key: "sale.order_type_prompt", Value: "bogus", Version: 3}, // value not allowed: ignored
		{ShopType: "retail", Key: "theme", Value: "dark", Version: 1},                   // per-till key: ignored
	})
	if err != nil || got != 1 {
		t.Fatalf("kept %d, %v; want only the valid row", got, err)
	}
	if v, _, _ := r.EffectiveValue(ctx, "sale.browsing_mode"); v != "category_tabs" {
		t.Fatalf("cloud version layer = %q, want category_tabs", v)
	}
	// The cloud's snapshot is the whole truth: a default the admin removed falls back to the code seed.
	if n, err := r.ReplaceCloudShopTypeDefaults(ctx, nil); err != nil || n != 0 {
		t.Fatalf("empty snapshot: %d %v", n, err)
	}
	if v, _, _ := r.EffectiveValue(ctx, "sale.browsing_mode"); v != "strip_overflow" {
		t.Fatalf("after the admin removed it the code seed shows again, got %q", v)
	}
	if _, err := r.ReplaceCloudShopTypeDefaults(ctx, []ShopTypeDefault{{ShopType: "retail", Key: "sale.browsing_mode", Value: "category_tabs", Version: 2}}); err != nil {
		t.Fatal(err)
	}
	// The seed at the next boot never overwrites the cloud's row.
	must(r.SeedShopTypeDefaults(ctx))
	if v, _, _ := r.EffectiveValue(ctx, "sale.browsing_mode"); v != "category_tabs" {
		t.Fatalf("a re-seed overwrote the cloud row: %q", v)
	}
	// Layer 3: the baseline the shop got when its type was first applied beats a later default change.
	must(r.Set(ctx, "shop.template_applied", `{"id":"retail","version":1,"seeded":{"sale.browsing_mode":"all_filter_chips"}}`))
	if v, _, _ := r.EffectiveValue(ctx, "sale.browsing_mode"); v != "all_filter_chips" {
		t.Fatalf("baseline layer = %q", v)
	}
	// Layer 4: the shop's own override wins over everything.
	must(r.Set(ctx, "shop.overrides", `{"v":1,"o":{"setting:sale.browsing_mode":{"v":"strip_overflow","at":"2026-12-12T10:00:00Z"}}}`))
	if v, _, _ := r.EffectiveValue(ctx, "sale.browsing_mode"); v != "strip_overflow" {
		t.Fatalf("override layer = %q", v)
	}
	// A stored row is what Get returns (materialised value), unchanged.
	must(r.Set(ctx, "sale.browsing_mode", "all_filter_chips"))
	if v, _, _ := r.Get(ctx, "sale.browsing_mode"); v == "" {
		t.Fatal("stored row lost")
	}
}

func TestHistoryOrigin_FollowsTheSourceAndCanBeNamed(t *testing.T) {
	for src, want := range map[string]string{ChangeSourceUser: OriginShop, ChangeSourceUndo: OriginShop, ChangeSourceShopTypeApply: OriginDefault, ChangeSourceReset: OriginDefault, ChangeSourceMigration: OriginDefault, "remote": OriginCloud} {
		if got := OriginForSource(src); got != want {
			t.Errorf("OriginForSource(%q) = %q, want %q", src, got, want)
		}
	}
	r, db := historyRepo(t)
	ctx := WithChange(context.Background(), ChangeContext{Source: ChangeSourceUser, ActorRole: "admin", Origin: OriginAdmin})
	if err := r.Set(ctx, "sale.browsing_mode", "all_filter_chips"); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(WithChange(context.Background(), ChangeContext{Source: ChangeSourceUser, ActorRole: "manager"}), "sale.order_type_prompt", "top"); err != nil {
		t.Fatal(err)
	}
	var admin, shop int
	_ = db.QueryRow(`SELECT COUNT(*) FROM setting_change_log WHERE origin='admin'`).Scan(&admin)
	_ = db.QueryRow(`SELECT COUNT(*) FROM setting_change_log WHERE origin='shop'`).Scan(&shop)
	if admin != 1 || shop != 1 {
		t.Fatalf("origin admin=%d shop=%d, want 1 and 1", admin, shop)
	}
}
