package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8465 (we are live, money): cash handed over above the total gives
// change, on every tender path, so takings equal the sale total and the
// receipt shows Cash and Change. The basket is one ABC: 1.00 + 20% = 1.20.
func TestTender_CashOverTender_RecordsChange_8465(t *testing.T) {
	cases := []struct {
		name       string
		post       func(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder
		wantAmount int64
		wantChange int64
	}{
		{"split leg cash 30.00, change box left at 0", func(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder {
			return postTender(t, mux, `{"payments":[{"method":"cash","amount":3000}]}`)
		}, 3000, 2880},
		{"split leg cash 5.00 with change 0 typed", func(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder {
			return postTender(t, mux, `{"payments":[{"method":"cash","amount":500,"change":0}]}`)
		}, 500, 380},
		{"Cash given panel: 5.00 handed over", func(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder {
			return postTenderForm(t, mux, url.Values{"method": {"cash"}, "amount": {"500"}}.Encode())
		}, 500, 380},
		{"one-tap exact cash: no change", func(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder {
			return postTenderForm(t, mux, url.Values{"method": {"cash"}, "amount": {"0"}}.Encode())
		}, 120, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			rec := tc.post(t, mux)
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
				t.Fatalf("sales = %d, want 1 (%d: %s)", n, rec.Code, rec.Body.String())
			}
			var amount, change, takings int64
			if err := dp.Db.QueryRow(`SELECT amount, change_given, amount - change_given - tip_amount FROM payments`).Scan(&amount, &change, &takings); err != nil {
				t.Fatal(err)
			}
			if amount != tc.wantAmount || change != tc.wantChange {
				t.Fatalf("payment amount/change = %d/%d, want %d/%d", amount, change, tc.wantAmount, tc.wantChange)
			}
			// Takings (what reports, the drawer and Z read) equal the sale total.
			if takings != 120 {
				t.Fatalf("takings = %d, want the sale total 120", takings)
			}
			body := rec.Body.String()
			if tc.wantChange > 0 && !strings.Contains(body, "Change") {
				t.Fatalf("receipt must show the change line: %s", body)
			}
		})
	}
}

// A card has no change to give: a card leg above the total is refused before
// any charge, whatever the dark flag says (owner 2026-12-16).
func TestTender_CardOverTender_Refused_8465(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	_, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":5000}]}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 || len(authIDs()) != 0 {
		t.Fatalf("card over-tender: sales=%d authorize=%d, want 0/0 (%d: %s)", n, len(authIDs()), rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "more than the amount still due") {
		t.Fatalf("want the pos.toast.noncash_overtender toast, got %d: %s", rec.Code, rec.Body.String())
	}
	// Card 1.00 + cash 5.00: the cash leg gives 4.80 back.
	rec = postTender(t, mux, `{"payments":[{"method":"demopay","amount":100},{"method":"cash","amount":500}]}`)
	var change int64
	if err := dp.Db.QueryRow(`SELECT change_given FROM payments WHERE method_id = 'cash'`).Scan(&change); err != nil {
		t.Fatalf("card+cash: %v (%d: %s)", err, rec.Code, rec.Body.String())
	}
	if change != 480 {
		t.Fatalf("card+cash change = %d, want 480", change)
	}
}

// Cash given with a tip: the amount named is what was handed over and already
// holds the tip, so change is handed-over - total - tip (5.00 - 1.20 - 0.30).
func TestTender_CashGivenWithTip_ChangeExcludesTip_8465(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), common.KeyTipsEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTenderForm(t, mux, url.Values{"method": {"cash"}, "amount": {"500"}, "tip": {"30"}}.Encode())
	var amount, change, tip int64
	if err := dp.Db.QueryRow(`SELECT amount, change_given, tip_amount FROM payments`).Scan(&amount, &change, &tip); err != nil {
		t.Fatalf("%v (%d: %s)", err, rec.Code, rec.Body.String())
	}
	if amount != 500 || tip != 30 || change != 350 {
		t.Fatalf("amount/tip/change = %d/%d/%d, want 500/30/350", amount, tip, change)
	}
}
