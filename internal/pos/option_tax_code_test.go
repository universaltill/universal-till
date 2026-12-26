package pos

import (
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// milkTaxAsker is a tax plugin's rule: the tax code "milk" is 7 % for
// takeaway; every other question gets no answer (the code's own rate).
type milkTaxAsker struct{}

func (milkTaxAsker) AskTaxRateBP(l BasketLine, orderType string) (int, bool, bool) {
	if l.TaxCodeID == "milk" && orderType == OrderTypeTakeaway {
		return 700, true, false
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
	plain := flatWhite()
	plain.TaxCodeID, plain.TaxRateBP = "", 0
	for name, base := range map[string]BasketLine{"size": size, "no code": plain} {
		s := cafeBasket(OrderTypeTakeaway)
		s.AddLineWithModifiers(base, 1, []data.SelectedModifier{taxOption("cow", "milk", 1900)})
		if got := s.Basket().Lines[0]; got.TaxCodeID != "milk" {
			t.Errorf("%s: tax code %q, want the option's", name, got.TaxCodeID)
		}
		wantTax(t, s, 700, 400, 26)
	}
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
