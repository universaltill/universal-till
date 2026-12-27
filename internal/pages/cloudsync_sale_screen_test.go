package pages

import (
	"context"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Quick buttons, missing SKUs and the modifier in-use rule from my. (ut-docs#8963).

func saleScreenItem(t *testing.T, d *common.Deps, id, name, sku string) {
	t.Helper()
	if _, err := d.Db.Exec(`INSERT INTO items (id, name, sku, base_price, is_active) VALUES (?, ?, NULLIF(?, ''), 100, 1)`, id, name, sku); err != nil {
		t.Fatal(err)
	}
}

func saleScreenTile(t *testing.T, d *common.Deps, id string) (shown bool) {
	t.Helper()
	tiles, err := cloudButtonStore(d).LoadAllActive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range tiles {
		shown = shown || b.ItemID == id
	}
	return shown
}

func TestSaleScreen8963_HideRemoveAndAddBack(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	ctx := t.Context()
	saleScreenItem(t, d, "it-8963", "Flat white", "FW1")
	for _, step := range []struct {
		state string
		shown bool
	}{{"hidden", false}, {"visible", true}, {"removed", false}, {"removed", false}, {"visible", true}} {
		if _, err := cloudSetSellScreen(ctx, d, cloudsync.ShopSetupPayload{"item_id": "it-8963", "state": step.state}); err != nil {
			t.Fatalf("%s: %v", step.state, err)
		}
		if got := saleScreenTile(t, d, "it-8963"); got != step.shown {
			t.Errorf("after %s the tile shows = %v, want %v", step.state, got, step.shown)
		}
	}
	// Off the sale screen is never off the catalogue.
	if _, found, err := data.NewCatalogRepo(d.Db).GetItem(ctx, "it-8963"); err != nil || !found {
		t.Errorf("the item is gone: %v %v", found, err)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'cloud_sell_screen_set'`).Scan(&n); err != nil || n != 5 {
		t.Errorf("audit rows %d %v, want 5", n, err)
	}
	for name, p := range map[string]cloudsync.ShopSetupPayload{
		sellScreenItemGone: {"item_id": "nope", "state": "hidden"}, sellScreenInvalid: {"item_id": "it-8963", "state": "gone"},
	} {
		var re *cloudsync.ReasonError
		if _, err := cloudSetSellScreen(ctx, d, p); !errors.As(err, &re) || re.Key != name {
			t.Errorf("%v: %v, want %s", p, err, name)
		}
	}
}

func TestSaleScreen8963_GenerateMissingSKUs(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	ctx := t.Context()
	saleScreenItem(t, d, "it-a", "Cake", "")
	saleScreenItem(t, d, "it-b", "Tea", "KEEP")
	msg, err := cloudGenerateMissingSKUs(ctx, d, nil)
	if err != nil || msg != "1" {
		t.Fatalf("%q %v, want 1 item", msg, err)
	}
	var a, b string
	if err := d.Db.QueryRow(`SELECT (SELECT sku FROM items WHERE id = 'it-a'), (SELECT sku FROM items WHERE id = 'it-b')`).Scan(&a, &b); err != nil || a == "" || b != "KEEP" {
		t.Errorf("skus %q %q %v", a, b, err)
	}
	if msg, err := cloudGenerateMissingSKUs(ctx, d, nil); err != nil || msg != "0" {
		t.Errorf("second run %q %v", msg, err)
	}
}

func TestSaleScreen8963_ReplicaRefuses(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudGenerateMissingSKUs(t.Context(), d, nil); err == nil {
		t.Error("an extra till generated SKUs")
	}
	if _, err := cloudSetSellScreen(t.Context(), d, cloudsync.ShopSetupPayload{"item_id": "x", "state": "hidden"}); err == nil {
		t.Error("an extra till changed the quick buttons")
	}
}

// ut-docs#3318: the hook the till wires for only_unused refuses a group an
// item still offers, on the real schema.
func TestSaleScreen8963_ModifierGroupInUseIsRefused(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	d.Db = db
	for _, q := range []string{
		`INSERT INTO items (id, name, base_price, is_active) VALUES ('i1', 'Latte', 300, 1)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g-used', 'Milk'), ('g-free', 'Syrup')`,
		`INSERT INTO item_modifier_group_links (item_id, group_id) VALUES ('i1', 'g-used')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	unused := buildCloudHooks(d, func(context.Context) {}).ModifierGroupUnused
	var re *cloudsync.ReasonError
	if err := unused(t.Context(), "g-used"); !errors.As(err, &re) || re.Key != modifierGroupInUse {
		t.Errorf("used group: %v, want %s", err, modifierGroupInUse)
	}
	if err := unused(t.Context(), "g-free"); err != nil {
		t.Errorf("free group: %v", err)
	}
}
