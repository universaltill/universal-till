package common

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/shoptemplate"
	"github.com/universaltill/universal-till/internal/shoptemplate/shoptemplatetest"
	"github.com/universaltill/universal-till/internal/uislot"
)

// ADR-0190 amendment 6 (ut-docs#7429): which /items rows are tucked away for
// one render. The templates below mirror the shipped Items content (retail
// and market_stall class the two rows advanced, the other four class none;
// service relabels /catalog); the shipped files themselves are pinned in
// internal/shoptemplate and driven through the handlers in internal/pages.

var itemsBothAdvanced = map[string]shoptemplate.Value{
	"/modifiers":           {Class: uislot.ClassAdvanced},
	"/catalog/option-sets": {Class: uislot.ClassAdvanced},
}

func itemsTemplates(t *testing.T) *shoptemplate.Set {
	t.Helper()
	return shoptemplatetest.TestSet(t,
		&shoptemplate.Template{Schema: 1, ID: "retail", Version: 1, ShopTypes: []string{"retail"}, Items: itemsBothAdvanced},
		&shoptemplate.Template{Schema: 1, ID: "market_stall", Version: 1, ShopTypes: []string{"market_stall"}, Items: itemsBothAdvanced},
		&shoptemplate.Template{Schema: 1, ID: "cafe", Version: 1, ShopTypes: []string{"cafe"}},
		&shoptemplate.Template{Schema: 1, ID: "hospitality", Version: 1, ShopTypes: []string{"hospitality"}, Extends: "cafe"},
		&shoptemplate.Template{Schema: 1, ID: "service", Version: 1, ShopTypes: []string{"service"},
			Items: map[string]shoptemplate.Value{"/catalog": {LabelKey: "tmpl.services", Order: ip(50)}}},
		&shoptemplate.Template{Schema: 1, ID: "other", Version: 1, ShopTypes: []string{"other"}},
	)
}

// itemsDeps is a till with a real migrated DB. sw "" leaves the switch absent.
func itemsDeps(t *testing.T, shopType string, ledger bool, sw string) *Deps {
	t.Helper()
	ctx := context.Background()
	db := openMigratedDB(t, "items-demotion.db")
	d := &Deps{Db: db.DB, Settings: settings.NewStore(db.DB), ShopTemplates: itemsTemplates(t)}
	set := func(k, v string) {
		if err := d.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if shopType != "" {
		set(KeyShopType, shopType)
	}
	if ledger {
		set(shoptemplate.LedgerKey, `{"id":"`+shopType+`","version":1}`)
	}
	if sw != "" {
		set(shoptemplate.ItemsDemotionKey, sw)
	}
	return d
}

// demotedKeys is the set of core Items rows the predicate tucks away, in
// core order; nil for a nil predicate.
func demotedKeys(pred func(string) bool) []string {
	if pred == nil {
		return nil
	}
	out := []string{}
	for _, e := range uislot.CoreItems {
		if pred(e.Key) {
			out = append(out, e.Key)
		}
	}
	return out
}

func TestItemsDemoted_Matrix(t *testing.T) {
	both := []string{"/modifiers", "/catalog/option-sets"}
	for _, tc := range []struct {
		name, shopType string
		ledger         bool
		sw             string
		want           []string // nil = a nil predicate (nothing tucked away)
	}{
		{"switch absent, retail active", "retail", true, "", nil},
		{"switch absent, market_stall active", "market_stall", true, "", nil},
		{"switch 0, retail active", "retail", true, "0", nil},
		{"switch 0, market_stall active", "market_stall", true, "0", nil},
		{"switch true (not 1), retail active", "retail", true, "true", nil},
		{"switch on, retail active", "retail", true, "1", both},
		{"switch on, market_stall active", "market_stall", true, "1", both},
		{"switch on, cafe active", "cafe", true, "1", nil},
		{"switch on, hospitality active", "hospitality", true, "1", nil},
		{"switch on, service active", "service", true, "1", nil},
		{"switch on, other active", "other", true, "1", nil},
		{"switch on, no shop type", "", false, "1", nil},
		{"switch on, unknown shop type", "spaceship", true, "1", nil},
		{"switch on, retail legacy (no ledger)", "retail", false, "1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := itemsDeps(t, tc.shopType, tc.ledger, tc.sw)
			pred := d.ItemsDemoted(context.Background())
			if tc.want == nil {
				if pred != nil {
					t.Fatalf("predicate tucks %v, want nil (nothing tucked away)", demotedKeys(pred))
				}
				return
			}
			if got := demotedKeys(pred); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("tucked rows = %v, want %v", got, tc.want)
			}
		})
	}
	var nilDeps *Deps
	if nilDeps.ItemsDemoted(context.Background()) != nil || (&Deps{}).ItemsDemoted(context.Background()) != nil {
		t.Fatal("a nil or bare Deps tucks nothing away")
	}
}

// Per row, on the next call, with no cache and no restart.
func TestItemsDemoted_InUsePerRow(t *testing.T) {
	ctx := context.Background()
	d := itemsDeps(t, "retail", true, "1")
	sets := data.NewOptionSetRepo(d.Db)
	name := "Size"
	vals := []data.OptionSetValueInput{{ID: "v-s", Value: "S"}}
	if _, err := sets.SaveOptionSet(ctx, data.OptionSetSave{ID: "set-1", Create: true, Name: &name, Values: &vals}); err != nil {
		t.Fatal(err)
	}
	if got, want := demotedKeys(d.ItemsDemoted(ctx)), []string{"/modifiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("1 option set, 0 groups: tucked = %v, want %v", got, want)
	}
	if got, want := d.ItemsInUse(ctx), map[string]bool{"/modifiers": false, "/catalog/option-sets": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ItemsInUse = %v, want %v", got, want)
	}

	mods := data.NewModifierRepo(d.Db)
	if _, err := mods.CreateGroup(ctx, "grp-1", "Gift wrap", false, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
	if pred := d.ItemsDemoted(ctx); pred != nil {
		t.Fatalf("both in use: tucked = %v, want nil", demotedKeys(pred))
	}
	if err := mods.DeleteGroup(ctx, "grp-1"); err != nil {
		t.Fatal(err)
	}
	if got, want := demotedKeys(d.ItemsDemoted(ctx)), []string{"/modifiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("last group deleted: tucked = %v, want %v", got, want)
	}
}

// Template < plugin (ADR-0190 decision 3): a row a layout plugin amends is
// never tucked away; the template's own amendments do not count as a plugin.
func TestItemsDemoted_PluginAmendmentWins(t *testing.T) {
	ctx := context.Background()
	d := itemsDeps(t, "retail", true, "1")
	d.ItemsAmendments = []uislot.Amendment{
		{PluginID: shoptemplate.PluginID, Slot: uislot.ItemsSlot, Key: "/catalog/option-sets", Order: ip(450)},
		{PluginID: "com.example.layout", Slot: uislot.ItemsSlot, Key: "/modifiers", LabelKey: "plugin.example.extras"},
	}
	if got, want := demotedKeys(d.ItemsDemoted(ctx)), []string{"/catalog/option-sets"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tucked = %v, want %v (the plugin-amended row stays)", got, want)
	}
}

// On doubt, show: a failed usage read tucks nothing away.
func TestItemsDemoted_UsageErrorFailsOpen(t *testing.T) {
	ctx := context.Background()
	d := itemsDeps(t, "retail", true, "1")
	closed := openMigratedDB(t, "items-demotion-closed.db")
	if err := closed.DB.Close(); err != nil {
		t.Fatal(err)
	}
	d.Db = closed.DB
	if pred := d.ItemsDemoted(ctx); pred != nil {
		t.Fatalf("usage read failed: tucked = %v, want nil (every row shown)", demotedKeys(pred))
	}
	if got, want := d.ItemsInUse(ctx), map[string]bool{"/modifiers": true, "/catalog/option-sets": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ItemsInUse on error = %v, want %v (treated as in use)", got, want)
	}
}

// A new non-fixed Items row needs an in-use probe, or it is never tucked.
func TestItemsDemoted_EveryDemotableRowHasAProbe(t *testing.T) {
	var demotable, probed []string
	for _, e := range uislot.CoreItems {
		if !uislot.FixedClassFor(uislot.KindItems, e.Key) {
			demotable = append(demotable, e.Key)
		}
	}
	for k := range itemsUsageProbes {
		probed = append(probed, k)
	}
	sort.Strings(demotable)
	sort.Strings(probed)
	want := []string{"/catalog/option-sets", "/modifiers"}
	if !reflect.DeepEqual(demotable, want) || !reflect.DeepEqual(probed, want) {
		t.Fatalf("demotable rows = %v, probed rows = %v, want both %v", demotable, probed, want)
	}
}

// Satellite-safe: reading the rows writes no setting.
func TestItemsDemoted_WritesNothing(t *testing.T) {
	ctx := context.Background()
	d := itemsDeps(t, "retail", true, "1")
	repo := data.NewSettingsRepo(d.Db)
	before, err := repo.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := demotedKeys(d.ItemsDemoted(ctx)); len(got) != 2 {
		t.Fatalf("tucked = %v, want both rows", got)
	}
	_ = d.ItemsInUse(ctx)
	after, err := repo.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("settings changed by a read:\nbefore %v\nafter  %v", before, after)
	}
}

// The shop-type preview must not announce a move the Items page will not
// make: a row a layout plugin amends stays in the main list (reviewer,
// ut-docs#7429), so it counts as staying, like a row in use.
func TestItemsStayInMain_PluginAmendedRowStays(t *testing.T) {
	ctx := context.Background()
	d := itemsDeps(t, "retail", true, "1")
	d.ItemsAmendments = []uislot.Amendment{
		{PluginID: shoptemplate.PluginID, Slot: uislot.ItemsSlot, Key: "/catalog/option-sets", Order: ip(450)},
		{PluginID: "com.example.layout", Slot: uislot.ItemsSlot, Key: "/modifiers", LabelKey: "plugin.example.extras"},
	}
	if got, want := d.ItemsStayInMain(ctx), map[string]bool{"/modifiers": true, "/catalog/option-sets": false}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ItemsStayInMain = %v, want %v", got, want)
	}
}
