package shoptemplate

import (
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/uislot"
)

// ADR-0190 amendment 6 (ut-docs#7429): a template may class the two
// demotable Items rows advanced. Loader rules, shipped content and the
// preview diff. Expected values are named.

const itemsBoth = `"items":{"/modifiers":"advanced","/catalog/option-sets":"advanced"}`

func TestLoadAcceptsItemsDemotionOfTheTwoRows(t *testing.T) {
	s := mustLoad(t, map[string]string{"retail": tmpl("retail", []string{"retail"}, itemsBoth)})
	r := s.ForType("retail")
	for _, key := range []string{"/modifiers", "/catalog/option-sets"} {
		if got := r.ClassFor(KindItems, key, uislot.ClassCommon); got != uislot.ClassAdvanced {
			t.Errorf("ClassFor(items, %s) = %q, want advanced", key, got)
		}
	}
	// A class filter, not a hide: the template emits no Items amendment.
	if am := r.Amendments(uislot.ItemsSlot); len(am) != 0 {
		t.Fatalf("Items amendments = %+v, want none (a class never becomes an amendment on this slot)", am)
	}
}

func TestLoadRejectsClassOnFixedItemsRow(t *testing.T) {
	for _, key := range []string{"/catalog", "/categories", "/inventory"} {
		for _, class := range []string{"advanced", "common"} {
			err := loadErr(t, map[string]string{"retail": tmpl("retail", []string{"retail"}, `"items":{"`+key+`":"`+class+`"}`)})
			wantErrContains(t, err, "fixed-class")
		}
	}
}

func TestLoadRejectsEssentialOnItemsRow(t *testing.T) {
	err := loadErr(t, map[string]string{"retail": tmpl("retail", []string{"retail"}, `"items":{"/modifiers":"essential"}`)})
	wantErrContains(t, err, "only be common or advanced")
}

// common stays legal so a child template can undo its parent's demotion.
func TestLoadAllowsCommonOnADemotableItemsRow(t *testing.T) {
	s := mustLoad(t, map[string]string{
		"cafe":        tmpl("cafe", []string{"cafe"}, itemsBoth),
		"hospitality": tmpl("hospitality", []string{"hospitality"}, `"extends":"cafe","items":{"/modifiers":"common"}`),
	})
	r := s.ForType("hospitality")
	if got := r.ClassFor(KindItems, "/modifiers", uislot.ClassCommon); got != uislot.ClassCommon {
		t.Errorf("child /modifiers = %q, want common (the child undid the parent's demotion)", got)
	}
	if got := r.ClassFor(KindItems, "/catalog/option-sets", uislot.ClassCommon); got != uislot.ClassAdvanced {
		t.Errorf("child /catalog/option-sets = %q, want advanced (inherited)", got)
	}
}

// Shipped content: retail and market_stall class exactly the two rows
// advanced; the other four class no Items row; no version was raised.
func TestShippedItemsClassesPerShopType(t *testing.T) {
	s := loadReal(t)
	both := map[string]uislot.Class{"/modifiers": uislot.ClassAdvanced, "/catalog/option-sets": uislot.ClassAdvanced}
	want := map[string]map[string]uislot.Class{
		"retail": both, "market_stall": both,
		"cafe": {}, "hospitality": {}, "service": {}, "other": {},
	}
	for id, w := range want {
		r := s.ForType(id)
		if got := r.ExplicitClasses(KindItems); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: Items classes = %v, want %v", id, got, w)
		}
		if r.Version() != 1 {
			t.Errorf("%s: version = %d, want 1 (the generated classes file carries it; Items classes do not raise it)", id, r.Version())
		}
		if am := r.Amendments(uislot.ItemsSlot); id != "service" && len(am) != 0 {
			t.Errorf("%s: Items amendments = %+v, want none", id, am)
		}
	}
}

// Every Items key a shipped template classes is a real, non-fixed core row.
func TestShippedItemsClassesNameDemotableCoreRows(t *testing.T) {
	s := loadReal(t)
	for _, id := range []string{"retail", "cafe", "hospitality", "service", "market_stall", "other"} {
		for key := range s.ForType(id).ExplicitClasses(KindItems) {
			if _, ok := uislot.CoreItemsEntry(key); !ok {
				t.Errorf("%s: classes Items key %q which is not a core row", id, key)
			}
			if uislot.FixedClassFor(uislot.KindItems, key) {
				t.Errorf("%s: classes fixed Items row %q", id, key)
			}
		}
	}
}

func itemKeys(items []PreviewItem) []string {
	var out []string
	for _, i := range items {
		if i.Kind == KindItems {
			out = append(out, i.Key)
		}
	}
	return out
}

var shippedTypes = []string{"retail", "cafe", "hospitality", "service", "market_stall", "other"}

// items == nil is the switched-off path: no Items row in any preview, and
// the menu/settings output is what a diff with Items rows also returns.
func TestDiff_ItemsNilIsTodaysOutput(t *testing.T) {
	s := loadReal(t)
	for _, from := range shippedTypes {
		for _, to := range shippedTypes {
			off := Diff(s.ForType(from), s.ForType(to), Ledger{}, nil, nil, nil)
			if got := itemKeys(append(off.Shown, off.Hidden...)); len(got) != 0 {
				t.Errorf("%s -> %s with items nil lists Items rows %v, want none", from, to, got)
			}
			on := Diff(s.ForType(from), s.ForType(to), Ledger{}, nil, nil, &ItemsDiff{})
			strip := func(in []PreviewItem) []PreviewItem {
				var out []PreviewItem
				for _, i := range in {
					if i.Kind != KindItems {
						out = append(out, i)
					}
				}
				return out
			}
			if !reflect.DeepEqual(strip(on.Shown), off.Shown) || !reflect.DeepEqual(strip(on.Hidden), off.Hidden) {
				t.Errorf("%s -> %s: the Items input changed a menu/settings row", from, to)
			}
		}
	}
}

func TestDiff_Items_CafeToRetail(t *testing.T) {
	s := loadReal(t)
	p := Diff(s.ForType("cafe"), s.ForType("retail"), Ledger{}, nil, nil, &ItemsDiff{})
	if got, want := itemKeys(p.Hidden), []string{"/catalog/option-sets", "/modifiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Hidden Items rows = %v, want %v", got, want)
	}
	if got := itemKeys(p.Shown); len(got) != 0 {
		t.Fatalf("Shown Items rows = %v, want none", got)
	}
}

func TestDiff_Items_RetailToCafe(t *testing.T) {
	s := loadReal(t)
	p := Diff(s.ForType("retail"), s.ForType("cafe"), Ledger{}, nil, nil, &ItemsDiff{})
	if got, want := itemKeys(p.Shown), []string{"/catalog/option-sets", "/modifiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Shown Items rows = %v, want %v", got, want)
	}
	if got := itemKeys(p.Hidden); len(got) != 0 {
		t.Fatalf("Hidden Items rows = %v, want none", got)
	}
}

func TestDiff_Items_RetailToMarketStall(t *testing.T) {
	s := loadReal(t)
	p := Diff(s.ForType("retail"), s.ForType("market_stall"), Ledger{}, nil, nil, &ItemsDiff{})
	if got := itemKeys(append(p.Shown, p.Hidden...)); len(got) != 0 {
		t.Fatalf("Items rows = %v, want none (both types tuck the same two rows)", got)
	}
}

func TestDiff_Items_InUseRowNotListed(t *testing.T) {
	s := loadReal(t)
	p := Diff(s.ForType("cafe"), s.ForType("retail"), Ledger{}, nil, nil,
		&ItemsDiff{InUse: map[string]bool{"/catalog/option-sets": true}})
	if got, want := itemKeys(p.Hidden), []string{"/modifiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Hidden Items rows = %v, want %v (a row in use stays and is not listed)", got, want)
	}
}

func TestDiff_Items_OnlyItemsMoveIsNotLabelOnly(t *testing.T) {
	s := testSet(t,
		&Template{Schema: 1, ID: "plain", Version: 1, ShopTypes: []string{"cafe"}},
		&Template{Schema: 1, ID: "tidy", Version: 1, ShopTypes: []string{"retail"},
			Items: map[string]Value{"/modifiers": {Class: uislot.ClassAdvanced}}},
	)
	if p := Diff(s.ForType("cafe"), s.ForType("retail"), Ledger{}, nil, nil, &ItemsDiff{}); p.LabelOnly() {
		t.Fatalf("only an Items row moves: LabelOnly() = true, want false (%+v)", p)
	}
	if p := Diff(s.ForType("cafe"), s.ForType("retail"), Ledger{}, nil, nil, nil); !p.LabelOnly() {
		t.Fatalf("switch off (items nil): LabelOnly() = false, want true (%+v)", p)
	}
}

// A shop that predates templates accepting its own type (old = nil).
func TestDiff_Items_LegacyToRetail(t *testing.T) {
	s := loadReal(t)
	p := Diff(nil, s.ForType("retail"), Ledger{}, nil, nil, &ItemsDiff{})
	if got, want := itemKeys(p.Hidden), []string{"/catalog/option-sets", "/modifiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Hidden Items rows = %v, want %v", got, want)
	}
}

func TestItemsDemotionOn(t *testing.T) {
	if ItemsDemotionKey != "shop.items_demotion" {
		t.Fatalf("ItemsDemotionKey = %q, want shop.items_demotion (shop-wide through the shop. prefix)", ItemsDemotionKey)
	}
	for v, want := range map[string]bool{"1": true, "": false, "0": false, "true": false, "on": false, " 1": false} {
		if got := ItemsDemotionOn(v); got != want {
			t.Errorf("ItemsDemotionOn(%q) = %v, want %v", v, got, want)
		}
	}
	if IsSeedable(ItemsDemotionKey) {
		t.Error("the dark switch must never be a template seed")
	}
}
