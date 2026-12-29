package pages

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pos"
)

// Contract 1.26.0: the signer hears a number for the cashier, always the same
// one, and never the name. The shop sees on its users page whose number it is.
func TestFiscalSignAsk_CashierNumberNeverTheName(t *testing.T) {
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	if _, err := e.dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES
		('u-a','anna.login','Anna Secretname','cashier',1), ('u-b','ben.login','Ben Secretname','cashier',1), ('u-c','cem.login','Cem Secretname','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	e.onPayload = func(raw json.RawMessage) {
		got = nil
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
		if s := string(raw); strings.Contains(s, "Secretname") || strings.Contains(s, ".login") || strings.Contains(s, "u-a") {
			t.Errorf("the signer heard who it is: %s", s)
		}
	}
	ask := func(cashier string) any {
		in := pos.SaleInput{SaleID: "c-1", SaleType: "sale", Currency: "EUR", TaxInclusive: true, CashierID: cashier}
		dispatchFiscalSignAsk(context.Background(), e.dp, &in, "", false)
		return got["cashier_no"]
	}
	if a, b, again := ask("u-a"), ask("u-b"), ask("u-a"); a != float64(1) || b != float64(2) || again != float64(1) {
		t.Errorf("numbers %v %v %v", a, b, again)
	}
	// Nobody, or somebody the shop does not have: no number, and still asked.
	for _, id := range []string{"", "made-up"} {
		if n := ask(id); n != nil || got["sale_id"] != "c-1" {
			t.Errorf("%q: %v %v", id, n, got)
		}
	}
	// A number is never given to somebody else.
	if _, err := e.dp.Db.Exec(`DELETE FROM users WHERE id = 'u-b'`); err != nil {
		t.Fatal(err)
	}
	if n := ask("u-c"); n != float64(3) {
		t.Errorf("after a user is gone: %v", n)
	}
	registerUsers(e.mux, e.dp, auth.NewService(e.dp.Db))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest("GET", "/users", nil), auth.User{ID: "mgr", Role: "manager"}))
	if b := rec.Body.String(); !strings.Contains(b, "Cashier number 1<") || !strings.Contains(b, "Cashier number 3<") || strings.Contains(b, "Cashier number 2<") {
		t.Errorf("users page: %d", rec.Code)
	}
}
