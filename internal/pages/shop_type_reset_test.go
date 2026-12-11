package pages

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// "Reset settings to this shop type's defaults" (ut-docs#8121) must undo what
// the shop itself hid or brought back in the Menu, not only the seeded values.

func TestShopTypeReset_PutsBackAHiddenMenuTileAndUndoHidesItAgain(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service") // accept the type: the template is active
	stSet(t, d, shoptemplate.UndoKey, "")
	const tile = "/customers"
	stSet(t, d, common.MenuUserHiddenKeysSetting, `["`+tile+`"]`)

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
	if rec.Code != 204 || stGet(t, d, common.MenuUserHiddenKeysSetting) != `["`+tile+`"]` || stGet(t, d, shoptemplate.UndoKey) != "" {
		t.Fatalf("an empty reset must change nothing: %d hidden=%q undo=%q", rec.Code, stGet(t, d, common.MenuUserHiddenKeysSetting), stGet(t, d, shoptemplate.UndoKey))
	}
}

func TestShopTypeReset_TickedTileReappearsAndUndoRestoresTheHide(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service")
	stSet(t, d, shoptemplate.UndoKey, "")
	const tile = "/customers"
	stSet(t, d, common.MenuUserHiddenKeysSetting, `["`+tile+`"]`)
	rec := postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}, "apply_values[]": {"menu.hide:" + tile}}, &mgrUser)
	if rec.Code != 204 {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
	if got := stGet(t, d, common.MenuUserHiddenKeysSetting); got != "[]" {
		t.Fatalf("the shop's own hide must be removed, got %q", got)
	}
	if body := getAs(mux, "/api/settings/shop-type/panel", &mgrUser).Body.String(); !strings.Contains(body, "Reset settings to this shop type") {
		t.Errorf("the reset button stays on the card")
	}
	if rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser); rec.Code != 204 {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	if got := stGet(t, d, common.MenuUserHiddenKeysSetting); got != `["`+tile+`"]` {
		t.Fatalf("undo must hide the tile again, got %q", got)
	}
}

func TestShopTypeReset_NothingOfferedFromTheFormThePlanDoesNotOffer(t *testing.T) {
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service")
	stSet(t, d, shoptemplate.UndoKey, "")
	stSet(t, d, common.MenuUserHiddenKeysSetting, "[]")
	postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}, "apply_values[]": {"menu.hide:/customers", common.MenuUserHiddenKeysSetting}}, &mgrUser)
	if got := stGet(t, d, shoptemplate.UndoKey); got != "" {
		t.Fatalf("a tile the shop never hid is not offered, so no undo record: %q", got)
	}
}

// Every setting a manager can change from the Menu / layout screens must be
// covered by the reset or listed here as intentionally excluded, so a new one
// is decided on purpose (owner bug 2026-12-11: a hidden tile survived a reset).
var resetCoveredMenuKeys = map[string]string{
	common.MenuUserHiddenKeysSetting: "reset removes the shop's own hides (menu.hide:<tile>)",
	common.MenuRestoredKeysSetting:   "reset removes the shop's restores of tiles the shop type hides (menu.restore:<tile>)",
}

var resetExcludedMenuKeys = map[string]string{}

func TestShopTypeReset_EveryMenuLayoutSettingIsCoveredOrExcluded(t *testing.T) {
	re := regexp.MustCompile(`(?m)^\s*(?:const\s+)?\w*(?:Setting|Key)\w*\s*=\s*"((?:menu|layout)\.[a-z_]+)"`)
	found := map[string]bool{}
	_, thisFile, _, _ := runtime.Caller(0) // the package dir: other tests may change the working directory
	pkgDir := filepath.Dir(thisFile)
	for _, dir := range []string{pkgDir, filepath.Join(pkgDir, "common")} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				found[m[1]] = true
			}
		}
	}
	if len(found) < 2 {
		t.Fatalf("the scan found %v: it no longer sees the menu.* constants", found)
	}
	for k := range found {
		_, covered := resetCoveredMenuKeys[k]
		reason, excluded := resetExcludedMenuKeys[k]
		if !covered && !excluded {
			t.Errorf("%s is a Menu/layout setting a manager can change: cover it in the shop type reset (planMenuReset) or list it in resetExcludedMenuKeys with a reason", k)
		}
		if excluded && strings.TrimSpace(reason) == "" {
			t.Errorf("%s is excluded without a reason", k)
		}
	}
	for k := range resetCoveredMenuKeys {
		if !found[k] {
			t.Errorf("%s is listed as covered but is no longer a Menu setting constant", k)
		}
	}
}

// The card promises a shop type never changes payments, tax, staff or PINs:
// nothing a reset writes may be in a denied family.
func TestShopTypeReset_WritesNothingInADeniedFamily(t *testing.T) {
	for k := range resetCoveredMenuKeys {
		if shoptemplate.IsDeniedSeedKey(k) {
			t.Errorf("%s is in a denied family", k)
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
	stSet(t, d, common.MenuRestoredKeysSetting, `["`+tile+`"]`)
	body := getAs(mux, "/api/settings/shop-type/preview?to=service&reapply=1", &mgrUser).Body.String()
	for _, want := range []string{"Menu tile you brought back:", "Now: shown. Default: hidden by the shop type.", `value="menu.restore:` + tile + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("reset page lacks %q", want)
		}
	}
	postForm(mux, "/api/settings/shop-type", url.Values{"to": {"service"}, "reapply": {"1"}, "apply_values[]": {"menu.restore:" + tile}}, &mgrUser)
	if got := stGet(t, d, common.MenuRestoredKeysSetting); got != "[]" {
		t.Fatalf("restore must be removed, got %q", got)
	}
}
