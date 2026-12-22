package pos

import (
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#8465 (we are live, money): cash handed over above what is due gives
// change. The change is recorded on the cash leg (payments.change_given), so
// takings (amount - change - tip) equal the sale total, the drawer expects the
// right cash and the receipt prints Cash + Change. A non-cash over-tender has
// no change to give and is refused.
func TestAssignCashChange(t *testing.T) {
	// One 22.00 line: the tester's £22 haircut.
	lines := []SaleLineInput{{ItemID: "itm1", SKU: "SKU1", Name: "Skin fade", Qty: 1, UnitPrice: 2200, LocationID: "loc1"}}
	cash := map[string]bool{"cash": true, "cash_eur_drawer": true}
	type leg struct {
		method                  string
		amount, change, tip     int64
		voucher                 string
		wantChange, wantApplied int64
	}
	cases := []struct {
		name    string
		legs    []leg
		wantErr error
	}{
		{"exact cash: no change", []leg{{method: "cash", amount: 2200, wantApplied: 2200}}, nil},
		{"cash 30.00 for 22.00: change 8.00", []leg{{method: "cash", amount: 3000, wantChange: 800, wantApplied: 2200}}, nil},
		{"cash with the right change typed stays", []leg{{method: "cash", amount: 3000, change: 800, wantChange: 800, wantApplied: 2200}}, nil},
		{"cash with too little change typed: topped up", []leg{{method: "cash", amount: 3000, change: 500, wantChange: 800, wantApplied: 2200}}, nil},
		{"card 10.00 then cash 20.00: change 8.00 on the cash leg", []leg{
			{method: "card", amount: 1000, wantApplied: 1000},
			{method: "cash", amount: 2000, wantChange: 800, wantApplied: 1200},
		}, nil},
		{"cash 10.00 then card 12.00: exact, no change", []leg{
			{method: "cash", amount: 1000, wantApplied: 1000},
			{method: "card", amount: 1200, wantApplied: 1200},
		}, nil},
		{"two cash legs over by 3.00: the last one gives it", []leg{
			{method: "cash", amount: 1500, wantApplied: 1500},
			{method: "cash", amount: 1000, wantChange: 300, wantApplied: 700},
		}, nil},
		{"over by more than the last cash leg: spills to the earlier cash leg", []leg{
			{method: "cash", amount: 2000, wantChange: 1000, wantApplied: 1000},
			{method: "cash", amount: 1200, wantChange: 1200, wantApplied: 0},
			{method: "card", amount: 1200, wantApplied: 1200},
		}, nil},
		{"any cash-type method gives change", []leg{{method: "cash_eur_drawer", amount: 5000, wantChange: 2800, wantApplied: 2200}}, nil},
		{"cash tip is kept, change is the rest", []leg{{method: "cash", amount: 3000, tip: 200, wantChange: 600, wantApplied: 2200}}, nil},
		{"card over-tender: refused", []leg{{method: "card", amount: 3000}}, ErrNonCashOvertender},
		{"card 30.00 with change typed: change on a card is never cash", []leg{{method: "card", amount: 3000, change: 800, wantChange: 800, wantApplied: 2200}}, nil},
		{"short: left for the coverage check", []leg{{method: "cash", amount: 1000, wantApplied: 1000}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ps []PaymentInput
			for _, l := range tc.legs {
				ps = append(ps, PaymentInput{MethodID: l.method, Amount: money.FromMinor(l.amount), ChangeGiven: money.FromMinor(l.change), TipAmount: money.FromMinor(l.tip), VoucherID: l.voucher})
			}
			in := SaleInput{SaleType: "sale", Currency: "GBP", Lines: lines, Payments: ps}
			got, err := AssignCashChange(in, cash)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("want %v, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tc.legs) {
				t.Fatalf("legs = %d, want %d", len(got), len(tc.legs))
			}
			for i, l := range tc.legs {
				if got[i].ChangeGiven.Minor() != l.wantChange {
					t.Errorf("leg %d (%s): change = %d, want %d", i, l.method, got[i].ChangeGiven.Minor(), l.wantChange)
				}
				if a := got[i].Amount.Sub(got[i].ChangeGiven).Sub(got[i].TipAmount).Minor(); a != l.wantApplied {
					t.Errorf("leg %d (%s): applied = %d, want %d", i, l.method, a, l.wantApplied)
				}
				if got[i].Amount.Minor() != l.amount {
					t.Errorf("leg %d: tendered amount changed to %d, want %d (cash handed over is kept)", i, got[i].Amount.Minor(), l.amount)
				}
			}
			// The caller's slice is never written.
			if in.Payments[0].ChangeGiven.Minor() != tc.legs[0].change {
				t.Fatalf("input payments were mutated")
			}
		})
	}
}
