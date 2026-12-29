package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7021: the manager's "Signed, no sale" list and Mark as handled.

func seedSignedNoSale(t *testing.T, e *legEnv, id, saleType string) {
	t.Helper()
	repo := data.NewFiscalSignJournalRepo(e.dp.Db)
	ctx := context.Background()
	if err := repo.Begin(ctx, data.FiscalSignEntry{SaleID: id, SaleType: saleType, AmountMinor: 1250, Currency: "EUR", ActorID: "u1", AskedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkSignedNoSale(ctx, data.FiscalSignEntry{SaleID: id, Outcome: "approved", Reason: "tender.error.generic",
		EvidenceJSON: `{"transaction_number":77,"signature_counter":1234}`}); err != nil {
		t.Fatal(err)
	}
	raiseFiscalSignedNoSale(data.FiscalSignEntry{SaleID: id, SaleType: saleType, Outcome: "approved"})
}

func TestFiscalSignAttention_ListManagerOnly(t *testing.T) {
	e := legRig(t)
	seedSignedNoSale(t, e, "sale-aaa", "sale")
	seedSignedNoSale(t, e, "ret-bbb", "return")
	// an asked row and a handled row are not listed
	repo := data.NewFiscalSignJournalRepo(e.dp.Db)
	if err := repo.Begin(context.Background(), data.FiscalSignEntry{SaleID: "inflight", SaleType: "sale", AmountMinor: 1, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}

	frag := e.do(t, e.manager, http.MethodGet, "/ui/settings/fiscal-sign-attention", nil)
	body := bodyText(frag)
	if frag.Code != 200 || !strings.Contains(body, `data-testid="fiscal-sign-attention"`) ||
		!strings.Contains(body, "sale-aaa") || !strings.Contains(body, "ret-bbb") || strings.Contains(body, "inflight") ||
		!strings.Contains(body, httpx.FormatMoneyInDisplay(1250, "EUR", "en")) || !strings.Contains(body, "1234") {
		t.Fatalf("fragment = %d %s", frag.Code, body)
	}
	e.wantText(t, frag, "pay.signedns.title", "pay.signedns.state", "pay.signedns.type.sale", "pay.signedns.type.return", "pay.signedns.explain.signed")
	if cashier := e.do(t, e.cashier, http.MethodGet, "/ui/settings/fiscal-sign-attention", nil); cashier.Code != 200 || strings.TrimSpace(cashier.Body.String()) != "" {
		t.Fatalf("cashier fragment = %d %q, want 200 and empty", cashier.Code, cashier.Body.String())
	}
}

func TestFiscalSignAttention_EmptyIsEmptyFragment(t *testing.T) {
	e := legRig(t)
	if frag := e.do(t, e.manager, http.MethodGet, "/ui/settings/fiscal-sign-attention", nil); frag.Code != 200 || strings.TrimSpace(frag.Body.String()) != "" {
		t.Fatalf("empty fragment = %d %q", frag.Code, frag.Body.String())
	}
}

func TestFiscalSignAttention_HandledNeedsPinAndLeavesList(t *testing.T) {
	e := legRig(t)
	seedSignedNoSale(t, e, "sale-aaa", "sale")
	rec := e.do(t, e.manager, http.MethodPost, "/api/fiscal/sign-journal/handled", url.Values{"sale_id": {"sale-aaa"}})
	e.wantElevationPrompt(t, rec)
	if got, _, _ := data.NewFiscalSignJournalRepo(e.dp.Db).Get(context.Background(), "sale-aaa"); got.State != data.FiscalSignSignedNoSale {
		t.Fatalf("a PIN-less post changed the row: %s", got.State)
	}
	if !logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix + "sale-aaa") {
		t.Fatal("the Problems item must stay open until handled")
	}

	if rec := e.do(t, e.cashier, http.MethodPost, "/api/fiscal/sign-journal/handled", url.Values{"sale_id": {"sale-aaa"}, "override_pin": {dataAPITestManagerPIN}}); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d, want 403", rec.Code)
	}

	rec = e.do(t, e.manager, http.MethodPost, "/api/fiscal/sign-journal/handled", url.Values{"sale_id": {"sale-aaa"}, "override_pin": {dataAPITestManagerPIN}, "note": {"written down"}})
	if rec.Code != 200 {
		t.Fatalf("handled = %d %s", rec.Code, rec.Body.String())
	}
	if got, _, _ := data.NewFiscalSignJournalRepo(e.dp.Db).Get(context.Background(), "sale-aaa"); got.State != data.FiscalSignHandled {
		t.Fatalf("state = %s, want handled", got.State)
	}
	if logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix + "sale-aaa") {
		t.Fatal("the Problems item must be resolved")
	}
	if a := e.audit(t, "fiscal_signed_no_sale_handled"); len(a) != 1 || a[0]["note"] != "written down" {
		t.Fatalf("audit = %+v, want one row with the note", a)
	}
	if frag := e.do(t, e.manager, http.MethodGet, "/ui/settings/fiscal-sign-attention", nil); strings.TrimSpace(frag.Body.String()) != "" {
		t.Fatalf("a handled entry must leave the list: %s", frag.Body.String())
	}
	// a second post finds nothing to close: no second audit row
	rec = e.do(t, e.manager, http.MethodPost, "/api/fiscal/sign-journal/handled", url.Values{"sale_id": {"sale-aaa"}, "override_pin": {dataAPITestManagerPIN}})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("second handled = %d, want 404", rec.Code)
	}
	if a := e.audit(t, "fiscal_signed_no_sale_handled"); len(a) != 1 {
		t.Fatalf("audit rows = %d, want still 1", len(a))
	}
}

// A cannot-sign answer means nothing was signed: the asked row must be closed,
// not left for the boot pass to turn into a false "may have been signed".
func TestRecordFiscalSignedNoSale_CannotSignClosesAskedRow(t *testing.T) {
	e := legRig(t)
	repo := data.NewFiscalSignJournalRepo(e.dp.Db)
	ctx := context.Background()
	if err := repo.Begin(ctx, data.FiscalSignEntry{SaleID: "ret-cs", SaleType: "return", AmountMinor: 500, Currency: "EUR", ActorID: "u1", AskedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	recordFiscalSignedNoSale(ctx, e.dp, pos.SaleInput{SaleID: "ret-cs"}, fiscalSignResult{Asked: true, Outcome: fiscalSignCannotSign}, "u1", errors.New("boom"))
	if _, ok, err := repo.Get(ctx, "ret-cs"); err != nil || ok {
		t.Fatalf("asked row after cannot-sign: ok=%v err=%v, want removed", ok, err)
	}
	if logging.HasOpenProblem(fiscalSignedNoSaleProblemPrefix + "ret-cs") {
		t.Fatal("cannot-sign must not raise a signed-no-sale problem")
	}
}

// The amount is money, not a count of cents (ut-docs#7021).
func TestFiscalSignedNoSale_ProblemShowsMoney(t *testing.T) {
	for want, e := range map[string]data.FiscalSignEntry{
		"€1.20": {SaleID: "s-eur", SaleType: "sale", Outcome: "approved", AmountMinor: 120, Currency: "EUR"},
		"¥120":  {SaleID: "s-jpy", SaleType: "sale", Outcome: "approved", AmountMinor: 120, Currency: "JPY"},
	} {
		raiseFiscalSignedNoSale(e)
		var text string
		for _, p := range logging.OpenProblems(time.Now(), time.Hour) {
			if strings.Contains(p.Msg, e.SaleID) {
				text = p.Msg
			}
		}
		if !strings.Contains(text, want) {
			t.Errorf("want %s in %q", want, text)
		}
	}
}
