package pages

import (
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

// signedNoSale signs a sale on a proven account and then fails to store it.
func signedNoSale(t *testing.T, e *recordEnv, id, outcome string) {
	t.Helper()
	e.sign = outcome
	in := pos.SaleInput{SaleID: id, SaleType: "sale", Currency: "EUR", TaxInclusive: true,
		Lines:    []pos.SaleLineInput{{Name: "Tea", Qty: 1, UnitPrice: money.FromMinor(120), TaxRateBasisPoints: 1900}},
		Payments: []pos.PaymentInput{{MethodID: "cash", Amount: money.FromMinor(120)}}}
	res := dispatchFiscalSignAsk(t.Context(), e.dp, &in, "system", true)
	recordFiscalSignedNoSale(t.Context(), e.dp, in, res, "system", errors.New("disk full"))
}

func newCancelEnv(t *testing.T) *recordEnv {
	t.Helper()
	e := newRecordEnv(t)
	e.connect(t, cnAccountID, "sandbox")
	if e.proof(t).StartReceiptAt == "" {
		t.Fatal("the test signer has no start receipt")
	}
	return e
}

func (e *recordEnv) journalState(t *testing.T, id string) string {
	t.Helper()
	row, ok, err := data.NewFiscalSignJournalRepo(e.dp.Db).Get(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("no journal row: %v", err)
	}
	return row.State
}

// ADR-0044 amendment (Proposed): a sale that was signed and not stored is
// cancelled in the signed records, with the same request until it got through.
func TestSignedNoSale_IsCancelledAtTheSigner(t *testing.T) {
	e := newCancelEnv(t)
	e.answer = `{"status":"unreachable"}`
	signedNoSale(t, e, "s-1", signedAnswer)
	now := time.Now()
	cancelSignedNoSales(t.Context(), e.dp, now)
	cancelSignedNoSales(t.Context(), e.dp, now.Add(time.Minute))
	if len(e.asked) != 1 || e.journalState(t, "s-1") != data.FiscalSignSignedNoSale || !logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix+"s-1") {
		t.Fatalf("asked %d times, state %s", len(e.asked), e.journalState(t, "s-1"))
	}
	e.answer = `{"status":"recorded"}`
	cancelSignedNoSales(t.Context(), e.dp, now.Add(20*time.Minute))
	cancelSignedNoSales(t.Context(), e.dp, now.Add(40*time.Minute))
	if len(e.asked) != 2 {
		t.Fatalf("asked %d times, want 2", len(e.asked))
	}
	a, b := e.asked[0], e.asked[1]
	if a["kind"] != "sale_cancel" || a["record_id"] != "s-1" || a["at"] != b["at"] {
		t.Errorf("asked %v, then %v", a, b)
	}
	if s, _ := a["sale"].(map[string]any); s["sale_id"] != "s-1" || s["total"] != float64(120) {
		t.Errorf("the signed content is missing: %v", a["sale"])
	}
	if e.journalState(t, "s-1") != data.FiscalSignHandled || e.audited(t, "fiscal_signed_no_sale_cancelled") != 1 || logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix+"s-1") {
		t.Errorf("state %s, %d audit rows", e.journalState(t, "s-1"), e.audited(t, "fiscal_signed_no_sale_cancelled"))
	}
}

func TestSignedNoSale_WhatStaysWithTheManager(t *testing.T) {
	for name, c := range map[string]struct {
		signed, answer string
		asked          int
		later          time.Duration
	}{
		"nobody knows whether it was signed": {`{"status":"unreachable"}`, `{"status":"recorded"}`, 0, 0},
		"the signer cannot cancel":           {signedAnswer, `{"status":"not-supported"}`, 1, 0},
		"older than two days":                {signedAnswer, `{"status":"recorded"}`, 0, 49 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			e := newCancelEnv(t)
			e.answer = c.answer
			signedNoSale(t, e, "s-1", c.signed)
			cancelSignedNoSales(t.Context(), e.dp, time.Now().Add(c.later))
			if len(e.asked) != c.asked || e.journalState(t, "s-1") != data.FiscalSignSignedNoSale || !logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix+"s-1") {
				t.Errorf("asked %d times, state %s", len(e.asked), e.journalState(t, "s-1"))
			}
		})
	}
}

// The store step can report an error although the sale was saved. A sale the till
// has is never cancelled.
func TestSignedNoSale_AStoredSaleIsNotCancelled(t *testing.T) {
	e := newCancelEnv(t)
	e.answer = `{"status":"recorded"}`
	signedNoSale(t, e, "s-1", signedAnswer)
	if _, err := e.dp.Db.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s-1', 'R-1', 101, 120)`); err != nil {
		t.Fatal(err)
	}
	cancelSignedNoSales(t.Context(), e.dp, time.Now())
	if len(e.asked) != 0 || e.journalState(t, "s-1") != data.FiscalSignHandled || logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix+"s-1") {
		t.Errorf("asked %d times, state %s", len(e.asked), e.journalState(t, "s-1"))
	}
}

// One cancellation that never gets through does not hold back the others.
func TestSignedNoSale_TheNextOneIsAskedToo(t *testing.T) {
	e := newCancelEnv(t)
	e.answer = `{"status":"unreachable"}`
	for _, id := range []string{"s-1", "s-2", "s-3", "s-4"} {
		signedNoSale(t, e, id, signedAnswer)
	}
	cancelSignedNoSales(t.Context(), e.dp, time.Now())
	if len(e.asked) != fiscalCancelMisses {
		t.Errorf("asked %d times, want %d", len(e.asked), fiscalCancelMisses)
	}
}
