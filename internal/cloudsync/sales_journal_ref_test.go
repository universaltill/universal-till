package cloudsync

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0286: a card payment travels with the provider's payment id, so my. can
// compare it with the provider's own list. Nothing else of the card does.
func TestPushSalesJournal_CarriesTheProvidersPaymentID(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "journal-ref.db")
	aggExec(t, f.db, `UPDATE payments SET reference = 'REF-SECRET', masked_pan = 'VISA **** 1111', auth_code = 'AUTH-SECRET',
  terminal_id = 'TID-SECRET', trace_id = 'pay_3Qabc-1' WHERE sale_id = 's-today'`)

	pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)

	posts := cloud.all()
	if len(posts) == 0 {
		t.Fatal("nothing posted")
	}
	raw := string(posts[0].raw)
	if strings.Count(raw, `"transaction_ref":"pay_3Qabc-1"`) != 1 || strings.Count(raw, "transaction_ref") != 1 {
		t.Fatalf("want exactly one transaction_ref, on the card payment: %s", raw)
	}
	for _, leak := range []string{"REF-SECRET", "AUTH-SECRET", "TID-SECRET", "VISA", "trace_id"} {
		if strings.Contains(raw, leak) {
			t.Errorf("wire carries %q", leak)
		}
	}
}

func TestJournalTransactionRefIsAnIDAndNeverACardNumber(t *testing.T) {
	for in, want := range map[string]string{
		"pi_3QabcDEF": "pi_3QabcDEF", "6b425463-3e1b-431d-83fa-1e51c2925e99": "6b425463-3e1b-431d-83fa-1e51c2925e99", " 000123 ": "000123",
		"": "", "4111111111111111": "", "4111-1111-1111-1111": "", "two words": "", "line\nbreak": "", strings.Repeat("a", 129): "",
	} {
		if got := journalTransactionRef(in); got != want {
			t.Errorf("journalTransactionRef(%q) = %q, want %q", in, got, want)
		}
	}
}

// A payment without an id encodes as before the field existed, so a sale the
// cloud already holds is not sent again.
func TestJournalPaymentWithoutAnIDIsUnchangedOnTheWire(t *testing.T) {
	row := journalSaleOf(data.SaleDetail{Payments: []data.SaleDetailPayment{{Method: "cash", Amount: 5}}}, data.SaleProvenance{}, data.SalesJournalExtras{})
	b, err := json.Marshal(row.Payments)
	if err != nil || string(b) != `[{"method":"cash","amount_minor":5,"change_given_minor":0,"tip_minor":0}]` {
		t.Fatalf("%s, %v", b, err)
	}
}
