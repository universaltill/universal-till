package pos

import (
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// A line with options added for a staff member carries that staff, and does
// not merge into the same item + options done by someone else (ut-docs#7941).
func TestAddLineWithModifiersStaff(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, mapResolver{})
	base := BasketLine{SKU: "CUT", Name: "Haircut", PriceCents: money.FromMinor(1500)}
	mods := []data.SelectedModifier{{OptionName: "Hair wax", PriceDeltaMinor: 500}}

	s.AddLineWithModifiersStaff(base, 1, mods, LineStaff{ID: "a", Name: "Alex"})
	s.AddLineWithModifiersStaff(base, 1, mods, LineStaff{ID: "s", Name: "Sam"})
	b := s.AddLineWithModifiersStaff(base, 1, mods, LineStaff{ID: "a", Name: "Alex"})

	if len(b.Lines) != 2 {
		t.Fatalf("want 2 lines (Alex merged, Sam separate), got %d", len(b.Lines))
	}
	got := map[string]float64{}
	for _, l := range b.Lines {
		got[l.StaffName] = l.Qty
	}
	if got["Alex"] != 2 || got["Sam"] != 1 {
		t.Errorf("quantities by staff = %v, want Alex 2, Sam 1", got)
	}
}

func TestAddLineWithModifiersWithoutStaffUnchanged(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, mapResolver{})
	base := BasketLine{SKU: "CUT", Name: "Haircut", PriceCents: money.FromMinor(1500)}
	b := s.AddLineWithModifiers(base, 1, nil)
	b = s.AddLineWithModifiers(base, 1, nil)
	if len(b.Lines) != 1 || b.Lines[0].Qty != 2 || b.Lines[0].StaffID != "" {
		t.Errorf("plain adds must merge with no staff, got %+v", b.Lines)
	}
}
