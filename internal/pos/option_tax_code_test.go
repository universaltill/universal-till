package pos

import (
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// milkTaxAsker is a tax plugin's rule: the tax code "milk" is 7 % for
// takeaway and "flip" 25 %; every other question gets no answer (the code's own rate).
type milkTaxAsker struct{}

func (milkTaxAsker) AskTaxRateBP(l BasketLine, orderType string) (int, bool, bool) {
	if l.TaxCodeID == "milk" && orderType == OrderTypeTakeaway {
		return 700, true, false
	}
	if l.TaxCodeID == "flip" && orderType == OrderTypeTakeaway {
		return 2500, true, false
	}
	return 0, false, false
}

func taxOption(id, code string, rateBP int) data.SelectedModifier {
	return data.SelectedModifier{GroupID: "g-" + id, OptionID: id, GroupName: id, OptionName: id, TaxCodeID: code, TaxRateBP: rateBP}
}

// flatWhite costs 4.00 with the tax inside; its own code is "milk".
func flatWhite() BasketLine {
	return BasketLine{SKU: "FW", ItemID: "i-fw", Name: "Flat white", PriceCents: 400, TaxCodeID: "milk", TaxRateBP: 1900}
}

func cafeBasket(orderType string) *Service {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 1900, TaxInclusive: true}, mapResolver{})
	s.SetTaxRateAsker(milkTaxAsker{})
	s.SetOrderType(orderType)
	return s
}

func wantTax(t *testing.T, s *Service, rateBP int, total, tax int64) {
	t.Helper()
	b := s.Basket()
	if len(b.Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(b.Lines))
	}
	if got, _ := s.EffectiveLineTaxRateBP(b.Lines[0]); got != rateBP {
		t.Errorf("rate = %d, want %d", got, rateBP)
	}
	if b.Total.Minor() != total || b.Tax.Minor() != tax {
		t.Errorf("total %d tax %d, want %d and %d", b.Total.Minor(), b.Tax.Minor(), total, tax)
	}
}

func TestOptionTaxCodeChangesTheLinesTax(t *testing.T) {
	oat := taxOption("oat", "std", 1900)
	for _, tc := range []struct {
		name, orderType string
		mods            []data.SelectedModifier
		rate            int
		tax             int64
	}{
		{"cow's milk, takeaway", OrderTypeTakeaway, nil, 700, 26},
		{"cow's milk option without a code, takeaway", OrderTypeTakeaway, []data.SelectedModifier{taxOption("cow", "", 0)}, 700, 26},
		{"oat, takeaway", OrderTypeTakeaway, []data.SelectedModifier{oat}, 1900, 64},
		{"cow's milk, on the premises", "", nil, 1900, 64},
		{"oat, on the premises", "", []data.SelectedModifier{oat}, 1900, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := cafeBasket(tc.orderType)
			s.AddLineWithModifiers(flatWhite(), 1, tc.mods)
			wantTax(t, s, tc.rate, 400, tc.tax) // the price stays the same
		})
	}
}

func TestOptionTaxCodeAppliesToASizeAndToAnItemWithoutACode(t *testing.T) {
	size := flatWhite()
	size.VariantID = "large"
	plain := flatWhite() // no code of its own: the shop's default rate, 19 %
	plain.TaxCodeID, plain.TaxRateBP = "", 0
	for _, tc := range []struct {
		name   string
		base   BasketLine
		option data.SelectedModifier
		code   string
	}{
		{"size", size, taxOption("oat", "std", 1900), "std"},
		{"no code", plain, taxOption("cow", "milk", 1900), ""},
	} {
		s := cafeBasket(OrderTypeTakeaway)
		s.AddLineWithModifiers(tc.base, 1, []data.SelectedModifier{tc.option})
		if got := s.Basket().Lines[0]; got.TaxCodeID != tc.code {
			t.Errorf("%s: tax code %q, want %q", tc.name, got.TaxCodeID, tc.code)
		}
		wantTax(t, s, 1900, 400, 64)
	}
}

// An option can raise the rate of the item, never lower it.
func TestOptionTaxCodeNeverLowersTheItemsRate(t *testing.T) {
	coffee := flatWhite()
	coffee.TaxCodeID = "std"
	milk, oat := taxOption("cow", "milk", 1900), taxOption("oat", "std", 1900)
	for _, tc := range []struct {
		name string
		base BasketLine
		mods []data.SelectedModifier
		rate int
		tax  int64
	}{
		{"item 19, option 7", coffee, []data.SelectedModifier{milk}, 1900, 64},
		{"item 7, option 19", flatWhite(), []data.SelectedModifier{oat}, 1900, 64},
		{"item 7, options 7 and 19", flatWhite(), []data.SelectedModifier{milk, oat}, 1900, 64},
		{"item 7, options 19 and 7", flatWhite(), []data.SelectedModifier{oat, milk}, 1900, 64},
		{"item 7, option 7", flatWhite(), []data.SelectedModifier{milk}, 700, 26},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := cafeBasket(OrderTypeTakeaway)
			s.AddLineWithModifiers(tc.base, 1, tc.mods)
			wantTax(t, s, tc.rate, 400, tc.tax)
		})
	}
}

// The item's own code is still asked after the order type changed, although
// an option was dearer when the line was added; also in a parked sale.
func TestItemsOwnTaxCodeCountsAgainAfterTheOrderTypeChanges(t *testing.T) {
	coffee := flatWhite()
	coffee.TaxCodeID = "std"
	s := cafeBasket(OrderTypeTakeaway)
	s.AddLineWithModifiers(coffee, 1, []data.SelectedModifier{taxOption("x", "flip", 500)})
	wantTax(t, s, 2500, 400, 80)
	raw, err := json.Marshal(s.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	s.SetOrderType("")
	wantTax(t, s, 1900, 400, 64)

	var snap BasketSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	back := cafeBasket(OrderTypeTakeaway)
	back.RestoreHeld(snap, HeldOrigin{})
	back.SetOrderType("")
	wantTax(t, back, 1900, 400, 64)

	// A line that carried the option, added again without it.
	line := s.Basket().Lines[0]
	line.Modifiers = nil
	again := cafeBasket(OrderTypeTakeaway)
	again.AddLineWithModifiers(line, 1, nil)
	wantTax(t, again, 1900, 400, 64)
}

// Two options with different codes: the line is charged the higher of their
// rates, in either order, and again after the order type changes.
func TestOptionTaxCodesThatDisagreeChargeTheHigherRate(t *testing.T) {
	milk, syrup := taxOption("cow", "milk", 1900), taxOption("syrup", "std", 1900)
	for name, mods := range map[string][]data.SelectedModifier{"milk first": {milk, syrup}, "syrup first": {syrup, milk}} {
		t.Run(name, func(t *testing.T) {
			s := cafeBasket("")
			s.AddLineWithModifiers(flatWhite(), 1, mods)
			wantTax(t, s, 1900, 400, 64)
			// An older till that re-parks this sale knows only the line's own
			// code: it must be the one that is never cheaper.
			if got := s.Basket().Lines[0].TaxCodeID; got != "std" {
				t.Errorf("line tax code %q, want std", got)
			}
			s.SetOrderType(OrderTypeTakeaway)
			wantTax(t, s, 1900, 400, 64)
		})
	}
}

func TestOptionTaxCodesThatAgreeUseThatCode(t *testing.T) {
	s := cafeBasket(OrderTypeTakeaway)
	s.AddLineWithModifiers(flatWhite(), 1, []data.SelectedModifier{taxOption("cow", "milk", 1900), taxOption("foam", "milk", 1900)})
	wantTax(t, s, 700, 400, 26)
}

// A tax plugin that is broken blocks the sale, also for a line whose options
// disagree.
func TestOptionTaxCodesKeepTheBlockedSignal(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 1900, TaxInclusive: true}, mapResolver{})
	s.SetTaxRateAsker(blockedTaxAsker{})
	s.AddLineWithModifiers(flatWhite(), 1, []data.SelectedModifier{taxOption("cow", "milk", 1900), taxOption("syrup", "std", 1900)})
	if _, blocked := s.EffectiveLineTaxRateBP(s.Basket().Lines[0]); !blocked {
		t.Fatal("a broken tax plugin must block the line")
	}
}

func TestSwitchingOrderTypeRetaxesAnOptionLine(t *testing.T) {
	s := cafeBasket("")
	s.AddLineWithModifiers(flatWhite(), 1, []data.SelectedModifier{taxOption("cow", "milk", 1900)})
	wantTax(t, s, 1900, 400, 64)
	s.SetOrderType(OrderTypeTakeaway)
	wantTax(t, s, 700, 400, 26)
	s.SetOrderType("")
	wantTax(t, s, 1900, 400, 64)
}

// Taking the option off is a new line without it: the item's own code is back,
// also when the base handed in is a line that carried the option.
func TestOptionTaxCodeGoesWithTheOption(t *testing.T) {
	s := cafeBasket(OrderTypeTakeaway)
	base := flatWhite()
	s.AddLineWithModifiers(base, 1, []data.SelectedModifier{taxOption("oat", "std", 1900)})
	s.RemoveLine(s.Basket().Lines[0].LineKey)
	s.AddLineWithModifiers(base, 1, nil)
	wantTax(t, s, 700, 400, 26)
}

func TestParkedOrderKeepsTheOptionTaxCode(t *testing.T) {
	mods := []data.SelectedModifier{taxOption("cow", "milk", 1900), taxOption("syrup", "std", 1900)}
	s := cafeBasket("")
	s.AddLineWithModifiers(flatWhite(), 1, mods)
	raw, err := json.Marshal(s.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var snap BasketSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	back := cafeBasket("")
	back.RestoreHeld(snap, HeldOrigin{})
	back.SetOrderType(OrderTypeTakeaway)
	wantTax(t, back, 1900, 400, 64)

	// Re-parked by an older till: the options lost their codes, the line did not.
	for i := range snap.Lines[0].Modifiers {
		snap.Lines[0].Modifiers[i].TaxCodeID, snap.Lines[0].Modifiers[i].TaxRateBP = "", 0
	}
	back = cafeBasket("")
	back.RestoreHeld(snap, HeldOrigin{})
	back.SetOrderType(OrderTypeTakeaway)
	wantTax(t, back, 1900, 400, 64)
}

// An option without a code writes nothing new into a parked sale.
func TestParkedOrderWithoutOptionTaxCodesIsUnchanged(t *testing.T) {
	raw, err := json.Marshal(taxOption("cow", "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"GroupID":"g-cow","OptionID":"cow","GroupName":"cow","OptionName":"cow","PriceDeltaMinor":0}`; string(raw) != want {
		t.Fatalf("%s, want %s", raw, want)
	}
}

// milkBlockedAsker cannot answer for the item's own code only.
type milkBlockedAsker struct{}

func (milkBlockedAsker) AskTaxRateBP(l BasketLine, _ string) (int, bool, bool) {
	return 0, false, l.TaxCodeID == "milk"
}

// One option with a code is enough: a plugin that cannot answer for the
// item's own code blocks the line although the option's code has an answer.
func TestItemsOwnTaxCodeBlocksTheLineToo(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 1900, TaxInclusive: true}, mapResolver{})
	s.SetTaxRateAsker(milkBlockedAsker{})
	s.AddLineWithModifiers(flatWhite(), 1, []data.SelectedModifier{taxOption("oat", "std", 2000)})
	if _, blocked := s.EffectiveLineTaxRateBP(s.Basket().Lines[0]); !blocked {
		t.Fatal("no answer for the item's own code must block the line")
	}
}

// The same drink added to a sale that an older till parked: the line gets the
// tax codes back and neither item is charged less.
func TestAddingToALineAnOlderTillParkedKeepsTheRate(t *testing.T) {
	oat := []data.SelectedModifier{taxOption("oat", "std", 1900)}
	s := cafeBasket(OrderTypeTakeaway)
	s.AddLineWithModifiers(flatWhite(), 1, oat)
	snap := s.Snapshot()
	snap.Lines[0].ItemTax = nil
	mods := append([]data.SelectedModifier(nil), snap.Lines[0].Modifiers...)
	mods[0].TaxCodeID, mods[0].TaxRateBP = "", 0
	snap.Lines[0].Modifiers = mods
	back := cafeBasket(OrderTypeTakeaway)
	back.RestoreHeld(snap, HeldOrigin{})
	wantTax(t, back, 1900, 400, 64)
	back.AddLineWithModifiers(flatWhite(), 1, oat)
	wantTax(t, back, 1900, 800, 128)
	back.SetOrderType("")
	back.SetOrderType(OrderTypeTakeaway)
	wantTax(t, back, 1900, 800, 128)
}

// As above with an option that is dearer for takeaway only: the drink added
// again brings the item's own code back, so on the premises its rate counts.
func TestAddingToALineAnOlderTillParkedBringsTheItemsCodeBack(t *testing.T) {
	coffee := flatWhite()
	coffee.TaxCodeID = "std"
	flip := []data.SelectedModifier{taxOption("x", "flip", 500)}
	s := cafeBasket(OrderTypeTakeaway)
	s.AddLineWithModifiers(coffee, 1, flip)
	snap := s.Snapshot()
	snap.Lines[0].ItemTax = nil
	mods := append([]data.SelectedModifier(nil), snap.Lines[0].Modifiers...)
	mods[0].TaxCodeID, mods[0].TaxRateBP = "", 0
	snap.Lines[0].Modifiers = mods
	back := cafeBasket(OrderTypeTakeaway)
	back.RestoreHeld(snap, HeldOrigin{})
	back.AddLineWithModifiers(coffee, 1, flip)
	back.SetOrderType("")
	wantTax(t, back, 1900, 800, 128)
}
