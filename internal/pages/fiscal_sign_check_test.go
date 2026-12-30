package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8926: a sale of the sandbox run was signed and then refused, because
// its voucher number was too long. What the till can refuse it refuses first.
func TestTender_WhatCannotBeStoredIsNotSigned(t *testing.T) {
	for name, c := range map[string]struct{ setup, body string }{
		"voucher number too long": {"", `{"payments":[{"method":"cash","amount":10120}],"issue_vouchers":[{"amount":10000,"code":"` + strings.Repeat("9", 65) + `"}]}`},
		"unknown voucher":         {"", `{"payments":[{"method":"voucher","amount":120,"voucher_id":"GS-NONE"}]}`},
		"a table that is broken":  {`ALTER TABLE payments RENAME COLUMN voucher_id TO voucher_id_disabled`, `{"payments":[{"method":"cash","amount":120}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			asked := 0
			subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-check", func(context.Context, plugins.Event) (json.RawMessage, error) {
				asked++
				return json.RawMessage(signedAnswer), nil
			})
			if c.setup != "" {
				if _, err := dp.Db.Exec(c.setup); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			rec := postTender(t, mux, c.body)
			if asked != 0 {
				t.Errorf("the signer was asked %d times: %s", asked, rec.Body.String())
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
				t.Errorf("%d sales stored", n)
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM fiscal_sign_journal"); n != 0 {
				t.Errorf("%d journal rows for something that was never asked", n)
			}
		})
	}
}

func TestRefund_WhatCannotBeStoredIsNotSigned(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newRefundTestDeps(t)
	t.Cleanup(func() { plugins.SharedBus(dp.Db).ResetSubscribers() })
	asked := 0
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-check-refund", func(context.Context, plugins.Event) (json.RawMessage, error) {
		asked++
		return json.RawMessage(signedAnswer), nil
	})
	_, receiptNo := seedCompletedSaleForRefund(t, dp)
	if _, err := dp.Db.Exec(`DROP TABLE stock_movements`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader("receipt="+receiptNo+"&qty_0=2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || asked != 0 {
		t.Errorf("%d, asked %d times: %s", rec.Code, asked, rec.Body.String())
	}
}
