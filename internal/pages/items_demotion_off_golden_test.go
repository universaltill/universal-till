package pages

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// Items row demotion (ADR-0190 amendment 6, ut-docs#7429) ships dark behind
// shop.items_demotion. The goldens under testdata/items_demotion_off were
// captured from origin/main BEFORE any line of the feature existed; with the
// switch absent or off, a retail / market_stall shop with an Active template
// must render the same bytes. Regenerate ONLY from a build without the
// feature (UPDATE_ITEMS_DEMOTION_GOLDEN=1); a diff here means the dark path
// changed, which is a bug in the change, not a golden to refresh.
//
// 0.49.0 (owner decision, 2026-12-29): refreshed on purpose. The differences are
// the shared page scripts (progress box, back office menu) and explanations
// that moved behind "?"; no Items row was added, moved or hidden.
// 2026-12-31: again for the one update popup in base.html (its dialog, and the
// old update scripts gone).
// 2027-01-01: again for the item editor in catalog.html: the photo script and
// preview label (ut-docs#9078) and the late-answer check (ut-docs#9079).

const itemsDemotionGoldenDir = "internal/pages/testdata/items_demotion_off"

// itemsDemotionSwitch is the literal key on purpose: this file compiled and
// produced its goldens on a build that had no constant for it.
const itemsDemotionSwitch = "shop.items_demotion"

// itemsDemotionTill is a till with the Items pages registered and the real
// shipped templates loaded. shopType "" = no type; ledger true = the template
// was accepted (Active), false = legacy. sw nil leaves the switch absent.
func itemsDemotionTill(t *testing.T, shopType string, ledger bool, sw *string) (*http.ServeMux, *common.Deps) {
	t.Helper()
	isolatePluginDir(t)
	mux, dp := newMenuPageTestDeps(t, baseMenu)
	catalog.Register(mux, dp)
	registerItemsPage(mux, dp)
	prevAvail := httpx.UpdateAvailable
	httpx.UpdateAvailable = func() bool { return false }
	t.Cleanup(func() { httpx.UpdateAvailable = prevAvail })
	dp.BaseMenu = baseMenu
	if shopType != "" {
		stSet(t, dp, common.KeyShopType, shopType)
	}
	if ledger {
		stSet(t, dp, shoptemplate.LedgerKey, `{"id":"`+shopType+`","version":1,"seeded":{},"at":"`+time.Now().UTC().Format(time.RFC3339)+`"}`)
	}
	if sw != nil {
		stSet(t, dp, itemsDemotionSwitch, *sw)
	}
	useRealShopTemplates(t, dp)
	if err := dp.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}
	return mux, dp
}

// itemsGet GETs path as user (nil = no session); frag sends the htmx header.
func itemsGet(mux *http.ServeMux, path string, user *auth.User, frag bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if frag {
		req.Header.Set("HX-Request", "true")
	}
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// itemsVolatileRE: the catalogue row's updated_at stamp (seeded with
// datetime('now')) is the one per-run value in the embedded panel.
var itemsVolatileRE = regexp.MustCompile(`data-updated-at="[^"]*"`)

func itemsStable(s string) string {
	return itemsVolatileRE.ReplaceAllString(salonStable(s), `data-updated-at="X"`)
}

func itemsDemotionGolden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join(itemsDemotionGoldenDir, name)
	if os.Getenv("UPDATE_ITEMS_DEMOTION_GOLDEN") == "1" {
		if err := os.MkdirAll(itemsDemotionGoldenDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read golden %s: %v", p, err)
	}
	if got != string(want) {
		dir, _ := os.MkdirTemp("", "items-demotion-got-")
		gotPath := filepath.Join(dir, name)
		_ = os.WriteFile(gotPath, []byte(got), 0o644)
		t.Errorf("%s differs from the origin/main golden: the switched-off path is no longer byte-identical; got saved to %s", name, gotPath)
	}
}

func TestItemsRail_SwitchOffIsByteIdenticalToMain(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	off := "0"
	for _, shopType := range []string{"retail", "market_stall"} {
		for _, sw := range []struct {
			name string
			val  *string
		}{{"absent", nil}, {"0", &off}} {
			t.Run(shopType+"/switch "+sw.name, func(t *testing.T) {
				mux, _ := itemsDemotionTill(t, shopType, true, sw.val)
				for name, req := range map[string]struct {
					path string
					frag bool
				}{
					"items":            {"/items", false},
					"modifiers_frag":   {"/modifiers", true},
					"option_sets_frag": {"/catalog/option-sets", true},
				} {
					rec := itemsGet(mux, req.path, &mgrUser, req.frag)
					if rec.Code != http.StatusOK {
						t.Fatalf("GET %s = %d: %s", req.path, rec.Code, rec.Body.String())
					}
					itemsDemotionGolden(t, shopType+"_"+name+".html", itemsStable(rec.Body.String()))
				}
			})
		}
	}
}

// Switch off: the cafe -> retail preview is the bytes origin/main rendered
// (no Items block, the old "hidden" list untouched).
func TestShopTypePreview_SwitchOffIsByteIdenticalToMain(t *testing.T) {
	off := "0"
	for _, sw := range []*string{nil, &off} {
		mux, _, d := newFullAuthDeps(t)
		useRealShopTemplates(t, d)
		stChange(t, mux, "cafe")
		if sw != nil {
			stSet(t, d, itemsDemotionSwitch, *sw)
		}
		rec := getAs(mux, "/api/settings/shop-type/preview?to=retail", &mgrUser)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
		}
		itemsDemotionGolden(t, "preview_cafe_to_retail.html", rec.Body.String())
	}
}
