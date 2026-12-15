package pos

import (
	"context"
	"errors"
	"testing"
)

// ut-docs#7597 (FS-2a): CompleteSale refusals that depend only on the input
// carry ErrInvalidSaleInput so LAN-sync replay can quarantine the one entry.

func invalidInputBase() SaleInput {
	return SaleInput{
		SaleType: "sale", CashierID: "user1", Currency: "GBP",
		Lines: []SaleLineInput{{
			ItemID: "itm1", SKU: "SKU1", Name: "Apple", Qty: 1,
			UnitPrice: 500, TaxRateBasisPoints: 2000, LocationID: "loc1",
		}},
		Payments: []PaymentInput{{MethodID: "cash", Amount: 600, Currency: "GBP"}},
	}
}

func TestCompleteSale_ValidationErrorsAreInvalidSaleInput_7597(t *testing.T) {
	ctx := context.Background()
	db := setupSaleDB(t)
	defer db.Close()
	_, _ = db.Exec(`INSERT INTO stock_locations(id,name) VALUES('loc1','Main')`)
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, base_price, is_active) VALUES('itm1','SKU1','Apple', 500, 1)`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv1','itm1',NULL,'loc1',5,datetime('now'))`)
	_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('cash','Cash','cash',1)`)

	cases := map[string]func(in *SaleInput){
		"no lines or vouchers": func(in *SaleInput) { in.Lines = nil },
		"payment no method":    func(in *SaleInput) { in.Payments[0].MethodID = "" },
		"payment amount zero":  func(in *SaleInput) { in.Payments[0].Amount = 0 },
		"change over amount":   func(in *SaleInput) { in.Payments[0].ChangeGiven = 700 },
		"negative tip":         func(in *SaleInput) { in.Payments[0].TipAmount = -1 },
		"negative charge": func(in *SaleInput) {
			in.Charges = []ChargeInput{{Key: ServiceChargeKey, Amount: -5}}
		},
		"voucher id too long": func(in *SaleInput) {
			long := make([]byte, 300)
			for i := range long {
				long[i] = 'a'
			}
			in.Payments[0].MethodID = "voucher"
			in.Payments[0].VoucherID = string(long)
		},
		"voucher issue zero amount": func(in *SaleInput) {
			in.VoucherIssues = []VoucherIssueInput{{VoucherID: "GS-1", Amount: 0}}
		},
		"voucher issue unknown purpose": func(in *SaleInput) {
			in.VoucherIssues = []VoucherIssueInput{{VoucherID: "GS-1", Amount: 500, Purpose: "bogus"}}
		},
		"return issues voucher": func(in *SaleInput) {
			in.SaleType = "return"
			in.VoucherIssues = []VoucherIssueInput{{VoucherID: "GS-1", Amount: 500}}
		},
		"return redeems voucher": func(in *SaleInput) {
			in.SaleType = "return"
			in.Payments[0].MethodID = "voucher"
			in.Payments[0].VoucherID = "GS-9"
		},
		"top-up without number": func(in *SaleInput) {
			in.VoucherIssues = []VoucherIssueInput{{TopUp: true, Amount: 500}}
		},
		"self redeem": func(in *SaleInput) {
			in.VoucherIssues = []VoucherIssueInput{{VoucherID: "GS-1", Amount: 500}}
			in.Payments[0].MethodID = "voucher"
			in.Payments[0].VoucherID = "GS-1"
		},
		"bad age verification": func(in *SaleInput) {
			in.AgeVerifications = []AgeCheck{{Outcome: "nonsense"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := invalidInputBase()
			mutate(&in)
			_, err := CompleteSale(ctx, db, in)
			if err == nil {
				t.Fatal("expected a refusal")
			}
			if !errors.Is(err, ErrInvalidSaleInput) {
				t.Fatalf("err = %v, want errors.Is ErrInvalidSaleInput", err)
			}
		})
	}
}

func TestCompleteSale_InvalidSaleInputKeepsMessage_7597(t *testing.T) {
	ctx := context.Background()
	db := setupSaleDB(t)
	defer db.Close()
	for _, c := range []struct {
		mutate func(in *SaleInput)
		want   string
	}{
		{func(in *SaleInput) { in.Lines = nil }, "sale requires at least one line or voucher issue"},
		{func(in *SaleInput) { in.Payments[0].Amount = 0 }, "payment 1 amount must be > 0"},
		{func(in *SaleInput) { in.Payments[0].Amount = 100 }, "payments (100) do not cover total (600)"},
	} {
		in := invalidInputBase()
		c.mutate(&in)
		_, err := CompleteSale(ctx, db, in)
		if err == nil || err.Error() != c.want {
			t.Fatalf("err = %v, want text %q", err, c.want)
		}
	}
}

func TestCompleteSale_NonValidationErrorsAreNotInvalidSaleInput_7597(t *testing.T) {
	ctx := context.Background()
	db := setupSaleDB(t)
	_, _ = db.Exec(`INSERT INTO stock_locations(id,name) VALUES('loc1','Main')`)
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, base_price, is_active) VALUES('itm1','SKU1','Apple', 500, 1)`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv1','itm1',NULL,'loc1',0,datetime('now'))`)
	_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('cash','Cash','cash',1)`)
	_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('voucher','Voucher','voucher',1)`)

	// Insufficient stock (gate on).
	in := invalidInputBase()
	_, err := CompleteSale(ctx, db, in)
	if err == nil || errors.Is(err, ErrInvalidSaleInput) {
		t.Fatalf("insufficient stock: err = %v, want a non-ErrInvalidSaleInput error", err)
	}

	// A coverage shortfall compares the main till's re-derived total, so it is
	// NOT input-invalid (F1): it is a typed PaymentsShortError.
	in = invalidInputBase()
	in.Payments[0].Amount = 100
	_, err = CompleteSale(ctx, db, in)
	var ps PaymentsShortError
	if err == nil || errors.Is(err, ErrInvalidSaleInput) || !errors.As(err, &ps) ||
		ps.NetPaid != 100 || ps.Total != 600 || err.Error() != "payments (100) do not cover total (600)" {
		t.Fatalf("payments short: err = %v (%+v)", err, ps)
	}

	// No payment on a nonzero re-derived total depends on that total too.
	in = invalidInputBase()
	in.Payments = nil
	_, err = CompleteSale(ctx, db, in)
	var np NoPaymentsError
	if err == nil || errors.Is(err, ErrInvalidSaleInput) || !errors.As(err, &np) ||
		err.Error() != "sale requires at least one payment" {
		t.Fatalf("no payments: err = %v", err)
	}

	// Voucher over-tender keeps its own sentinel and is not input-invalid.
	in = invalidInputBase()
	in.Payments = []PaymentInput{{MethodID: "voucher", VoucherID: "GS-X", Amount: 900, Currency: "GBP"}}
	_, err = CompleteSale(ctx, db, in)
	if !errors.Is(err, ErrVoucherOvertender) || errors.Is(err, ErrInvalidSaleInput) {
		t.Fatalf("over-tender: err = %v", err)
	}

	// Duplicate voucher payment likewise.
	in = invalidInputBase()
	in.Payments = []PaymentInput{
		{MethodID: "voucher", VoucherID: "GS-X", Amount: 300, Currency: "GBP"},
		{MethodID: "voucher", VoucherID: "GS-X", Amount: 300, Currency: "GBP"},
	}
	_, err = CompleteSale(ctx, db, in)
	if !errors.Is(err, ErrDuplicateVoucherPayment) || errors.Is(err, ErrInvalidSaleInput) {
		t.Fatalf("duplicate voucher payment: err = %v", err)
	}

	// A closed database.
	db.Close()
	in = invalidInputBase()
	in.AllowNegativeInventory = true
	_, err = CompleteSale(ctx, db, in)
	if err == nil || errors.Is(err, ErrInvalidSaleInput) {
		t.Fatalf("closed db: err = %v, want a non-ErrInvalidSaleInput error", err)
	}
}
