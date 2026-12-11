package pages

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// "Reset settings to this shop type's defaults" (ut-docs#8121) must undo what
// the shop itself hid or brought back in the Menu, not only the seeded values.

func TestShopTypeReset_PutsBackAHiddenMenuTileAndUndoHidesItAgain(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service") // accept the type: the template is active
	stSet(t, d, shoptemplate.UndoKey, "")
	const tile = "/customers"
	stOverrideTile(t, d, tile, shopoverrides.TileHidden)

	body := getAs(mux, "/api/settings/shop-type/preview?to=service&reapply=1", &mgrUser).Body.String()
	if strings.Contains(body, "nothing to reset") {
		t.Fatalf("a hidden tile is something to reset:\n%s", body)
	}
	for _, want := range []string{"Menu tile you hid:", "Now: hidden. Default: shown.", `value="menu.hide:` + tile + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("reset page lacks %q", want)
		}
	}

	// Nothing ticked: nothing changes and no undo record is written.
	rec := postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}}, &mgrUser)
	if rec.Code != 204 || !hasTileOverride(t, d, tile, shopoverrides.TileHidden) || stGet(t, d, shoptemplate.UndoKey) != "" {
		t.Fatalf("an empty reset must change nothing: %d hidden=%v undo=%q", rec.Code, hasTileOverride(t, d, tile, shopoverrides.TileHidden), stGet(t, d, shoptemplate.UndoKey))
	}
}

func TestShopTypeReset_TickedTileReappearsAndUndoRestoresTheHide(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service")
	stSet(t, d, shoptemplate.UndoKey, "")
	const tile = "/customers"
	stOverrideTile(t, d, tile, shopoverrides.TileHidden)
	rec := postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}, "apply_values[]": {"menu.hide:" + tile}}, &mgrUser)
	if rec.Code != 204 {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
	if hasTileOverride(t, d, tile, shopoverrides.TileHidden) {
		t.Fatal("the shop's own hide must be removed")
	}
	if body := getAs(mux, "/api/settings/shop-type/panel", &mgrUser).Body.String(); !strings.Contains(body, "Reset settings to this shop type") {
		t.Errorf("the reset button stays on the card")
	}
	if rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser); rec.Code != 204 {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	if !hasTileOverride(t, d, tile, shopoverrides.TileHidden) {
		t.Fatal("undo must hide the tile again")
	}
}

func TestShopTypeReset_NothingOfferedFromTheFormThePlanDoesNotOffer(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service")
	stSet(t, d, shoptemplate.UndoKey, "")
	stSet(t, d, shopoverrides.Key, "")
	postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}, "apply_values[]": {"menu.hide:/customers", shopoverrides.Key}}, &mgrUser)
	if got := stGet(t, d, shoptemplate.UndoKey); got != "" {
		t.Fatalf("a tile the shop never hid is not offered, so no undo record: %q", got)
	}
}

// Every deviation a manager can make on the Menu lives in shop.overrides, so a
// reset (which clears overrides) cannot miss one (ADR-0254; the owner bug of
// 2026-12-11: a hidden tile survived a reset). The two old keys must be gone
// from the code except the one-time migration (no leftovers).
func TestShopTypeReset_NoOldMenuKeysLeftInCode(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(thisFile), "..")
	var hits []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "shopoverrides") {
			return nil
		}
		b, _ := os.ReadFile(path)
		for _, k := range []string{"menu.user_hidden_keys", "menu.restored_keys"} {
			if strings.Contains(string(b), `"`+k+`"`) {
				hits = append(hits, path+": "+k)
			}
		}
		return nil
	})
	if len(hits) > 0 {
		t.Fatalf("old Menu keys still named in code (use shop.overrides): %v", hits)
	}
}

// The card promises a shop type never changes payments, tax, staff or PINs:
// nothing a reset writes may be in a denied family.
func TestShopTypeReset_WritesNothingInADeniedFamily(t *testing.T) {
	if shoptemplate.IsDeniedSeedKey(shopoverrides.Key) {
		t.Errorf("%s is in a denied family", shopoverrides.Key)
	}
	for _, k := range shopoverrides.TemplateDefaultKeys() {
		if shoptemplate.IsDeniedSeedKey(k) || !shoptemplate.IsSeedable(k) {
			t.Errorf("%s may carry an override but is denied or not seedable", k)
		}
	}
	for _, k := range []string{"payment.x", "tax.x", "staff.x", "pin.x", "auth.x"} {
		if !shoptemplate.IsDeniedSeedKey(k) {
			t.Errorf("%s should be denied", k)
		}
	}
}

func TestShopTypeReset_HidesAgainATileTheShopBroughtBack(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service")
	stSet(t, d, shoptemplate.UndoKey, "")
	const tile = "/tables" // the service template tucks it away
	stOverrideTile(t, d, tile, shopoverrides.TileShown)
	body := getAs(mux, "/api/settings/shop-type/preview?to=service&reapply=1", &mgrUser).Body.String()
	for _, want := range []string{"Menu tile you brought back:", "Now: shown. Default: hidden by the shop type.", `value="menu.restore:` + tile + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("reset page lacks %q", want)
		}
	}
	postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}, "apply_values[]": {"menu.restore:" + tile}}, &mgrUser)
	if hasTileOverride(t, d, tile, shopoverrides.TileShown) {
		t.Fatal("restore must be removed")
	}
}

func stOverrideTile(t *testing.T, d *common.Deps, tile, state string) {
	t.Helper()
	doc := common.OverridesDoc(t.Context(), d.Settings)
	if err := doc.Set(shopoverrides.KindMenu, tile, state, time.Now()); err != nil {
		t.Fatal(err)
	}
	stSet(t, d, shopoverrides.Key, doc.Encode())
}

func hasTileOverride(t *testing.T, d *common.Deps, tile, state string) bool {
	t.Helper()
	return common.OverridesDoc(t.Context(), d.Settings).Tiles(state)[tile]
}
