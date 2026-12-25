package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8548 (currency review): a card plugin refuses, before any call to
// its provider, a currency the provider does not take or a shop currency
// without 2 decimals. The cashier gets a clear text for it (nothing was
// charged; another method is needed, trying again will not help), not the
// generic "try again". Codes: the Teya plugin's currency_unsupported and the
// Stripe/SumUp plugins' unsupported_currency and unsupported_decimals.
func TestCurrencyDeclineCodes_HaveTheirOwnCashierText(t *testing.T) {
	exit := func(code string) *plugins.HandlerExitError {
		return &plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(`{"decline_code":"` + code + `"}`)}
	}
	for _, code := range []string{"currency_unsupported", "unsupported_currency", "unsupported_decimals"} {
		if got := tenderDeclineKey(exit(code)); got != "pos.toast.payment_declined_currency" {
			t.Errorf("sale %s: got %q", code, got)
		}
		if got := refundDeclineKey(exit(code)); got != "refund.error.currency" {
			t.Errorf("refund %s: got %q", code, got)
		}
	}
	for _, key := range []string{"pos.toast.payment_declined_currency", "refund.error.currency"} {
		txt := httpx.T("en-US", key)
		if txt == key || !strings.Contains(txt, "Nothing was") || !strings.Contains(txt, "currency") {
			t.Errorf("%s: %q", key, txt)
		}
	}
}
