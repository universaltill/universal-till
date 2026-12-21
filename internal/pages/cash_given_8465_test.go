package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8465: the Cash given panel offers the next round amounts above
// what is due (the notes a customer usually hands over), in any currency.
func TestCashQuickAmounts(t *testing.T) {
	cases := []struct {
		name     string
		due      int64
		decimals int
		want     []int64
	}{
		{"22.00 GBP", 2200, 2, []int64{2500, 3000, 4000, 5000}},
		{"3.04 GBP", 304, 2, []int64{400, 500, 1000}},
		{"19.00 GBP", 1900, 2, []int64{2000, 5000}},
		{"20.00 exactly: amounts above it", 2000, 2, []int64{2200, 2500, 3000, 4000}},
		{"0.50", 50, 2, []int64{100, 200}},
		{"1,500,000 IRR (no decimals)", 1500000, 0, []int64{1600000, 2000000, 5000000}},
		{"zero due: nothing", 0, 2, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []int64
			for _, m := range cashQuickAmounts(money.FromMinor(tc.due), tc.decimals) {
				got = append(got, m.Minor())
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("cashQuickAmounts(%d, %d) = %v, want %v", tc.due, tc.decimals, got, tc.want)
			}
		})
	}
}

// The panel shows what is due, an Exact button (one tap, amount 0) and the
// quick amounts with the change each gives; a typed amount posts `given`.
func TestCashGivenPanel_Renders_8465(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	if _, err := dp.Engine.Scan("ABC"); err != nil { // 1.20
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/ui/pos/cash-given", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`data-testid="cash-given-panel"`,
		`data-testid="cash-given-exact"`,
		`&#34;amount&#34;:0`,   // exact: the one-tap path
		`&#34;amount&#34;:200`, // 2.00, change 0.80
		`data-testid="cash-given-input"`,
		`name="given"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel misses %q:\n%s", want, body)
		}
	}
}

// A typed amount ("given", major units in the shop's grammar) is the cash
// handed over: change is worked out and recorded.
func TestTender_FormGivenMajor_8465(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTenderForm(t, mux, url.Values{"method": {"cash"}, "given": {"10,00"}}.Encode())
	var amount, change int64
	if err := dp.Db.QueryRow(`SELECT amount, change_given FROM payments`).Scan(&amount, &change); err != nil {
		t.Fatalf("%v (%d: %s)", err, rec.Code, rec.Body.String())
	}
	if amount != 1000 || change != 880 {
		t.Fatalf("amount/change = %d/%d, want 1000/880", amount, change)
	}
	// Too little cash is refused, nothing recorded; garbage is a 400.
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec = postTenderForm(t, mux, url.Values{"method": {"cash"}, "given": {"1.00"}}.Encode())
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("short cash: sales = %d, want still 1 (%d)", n, rec.Code)
	}
	rec = postTenderForm(t, mux, url.Values{"method": {"cash"}, "given": {"1e3"}}.Encode())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("given=1e3: status %d, want 400", rec.Code)
	}
}
