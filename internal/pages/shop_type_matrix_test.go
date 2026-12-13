package pages

import (
	"net/url"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopoverrides"
)

// Owner 2026-12-13: the template is one fixed key set; a type change moves
// every key the shop does not own to the new type's value, the shop's own
// values stay, and Undo puts everything back.
func TestShopTypeChange_MatrixMovesOnlyUnownedKeysAndUndoRestores(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	stChange(t, mux, "cafe")
	// The shop owns one value: a browsing mode it chose itself.
	stSet(t, d, "sale.browsing_mode", "category_tabs")
	stChange(t, mux, "service")
	for k, want := range map[string]string{
		"sale.order_type_prompt":       "off",
		"pos.allow_negative_inventory": "true",
		"sell.ask_staff":               "true",
		"customers.cashier_quick_add":  "true",
	} {
		if got := stGet(t, d, k); got != want {
			t.Errorf("service: %s = %q, want %q", k, got, want)
		}
	}
	if got := stGet(t, d, "sale.browsing_mode"); got != "category_tabs" {
		t.Fatalf("the shop's own value was overwritten: %q", got)
	}
	// Service to retail: the service-only switches go back to the code default,
	// retail's own unit-price value arrives, the own value stays.
	stChange(t, mux, "retail")
	for k, want := range map[string]string{
		"pos.allow_negative_inventory":        "false",
		"sell.ask_staff":                      "false",
		"catalog_pre_pack_unit_price_enabled": "1",
		"sale.order_type_prompt":              "off",
		"sale.browsing_mode":                  "category_tabs",
	} {
		if got := stGet(t, d, k); got != want {
			t.Errorf("retail: %s = %q, want %q", k, got, want)
		}
	}
	// One undo takes the whole change back.
	rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser)
	if rec.Code != 204 {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	if got := stGet(t, d, common.KeyShopType); got != "service" {
		t.Fatalf("shop.type after undo = %q", got)
	}
	if got := stGet(t, d, "pos.allow_negative_inventory"); got != "true" {
		t.Fatalf("undo did not restore the service value: %q", got)
	}
	if got := stGet(t, d, "catalog_pre_pack_unit_price_enabled"); got == "1" {
		t.Fatalf("undo left the retail unit price on")
	}
}

// A key in the shop's override document is the shop's own even when the stored
// value happens to equal what the old type wrote.
func TestShopTypeChange_OverrideDocumentKeyIsNeverMoved(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	stChange(t, mux, "service") // writes sell.ask_staff=true
	doc := common.OverridesDoc(t.Context(), d.Settings)
	_ = doc.Set(shopoverrides.KindSetting, "sell.ask_staff", "true", time.Now())
	stSet(t, d, shopoverrides.Key, doc.Encode())
	stChange(t, mux, "retail")
	if got := stGet(t, d, "sell.ask_staff"); got != "true" {
		t.Fatalf("an overridden key moved: %q", got)
	}
	if got := stGet(t, d, "customers.cashier_quick_add"); got != "false" {
		t.Fatalf("an unowned key did not move: %q", got)
	}
}

// A type the template does not know changes the label only, no value.
func TestShopTypeChange_UnknownTypeMovesNoValue(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	stChange(t, mux, "service")
	before := stGet(t, d, "sell.ask_staff")
	rec := postForm(mux, "/api/settings/shop-type", url.Values{"to": {"barber"}}, &mgrUser)
	if rec.Code != 204 && rec.Code != 400 {
		t.Fatalf("unknown type: %d", rec.Code)
	}
	if got := stGet(t, d, "sell.ask_staff"); got != before {
		t.Fatalf("an unknown type moved a value: %q -> %q", before, got)
	}
	_ = data.ShopTypeKey
}

// A type chosen in my. arrives at check-in and re-syncs exactly like the
// Settings change; an unknown or unchanged type is a quiet no-op; one undo
// restores it.
func TestShopTypeFromCloud_ResyncsLikeSettingsAndUnknownIsNoOp(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	ctx := t.Context()
	stChange(t, mux, "cafe")
	if changed, err := applyShopTypeFromCloud(ctx, d, "no_such_type"); changed || err != nil {
		t.Fatalf("unknown type: changed=%v err=%v, want a no-op", changed, err)
	}
	if changed, err := applyShopTypeFromCloud(ctx, d, "cafe"); changed || err != nil {
		t.Fatalf("same type: changed=%v err=%v", changed, err)
	}
	if changed, err := applyShopTypeFromCloud(ctx, d, "service"); !changed || err != nil {
		t.Fatalf("service from my.: changed=%v err=%v", changed, err)
	}
	if got := stGet(t, d, common.KeyShopType); got != "service" {
		t.Fatalf("shop.type = %q", got)
	}
	if got := stGet(t, d, "customers.cashier_quick_add"); got != "true" {
		t.Fatalf("the service value did not arrive: %q", got)
	}
	rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser)
	if rec.Code != 204 {
		t.Fatalf("undo: %d", rec.Code)
	}
	if got := stGet(t, d, common.KeyShopType); got != "cafe" {
		t.Fatalf("after undo shop.type = %q", got)
	}
}
