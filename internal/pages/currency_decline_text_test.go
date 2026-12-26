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
	}
	// A refund is refused only for a reason on the contract's fixed list
	// (definiteRefundRefusals): currency_unsupported is on it and gets its own
	// text. The two other spellings are not in the contract, so a refund that
	// answers with them stays open, as every unlisted code does.
	for code, want := range map[string]string{
		"currency_unsupported": "refund.error.currency",
		"unsupported_currency": "refund.error.outcome_unknown",
		"unsupported_decimals": "refund.error.outcome_unknown",
	} {
		if got := refundDeclineKey(exit(code), true, false); got != want {
			t.Errorf("refund %s: got %q, want %q", code, got, want)
		}
		if got := refundDeclineKey(exit(code), true, true); got != "refund.error.outcome_unknown" {
			t.Errorf("repeat of an unknown refund, %s: got %q", code, got)
		}
	}
	for _, key := range []string{"pos.toast.payment_declined_currency", "refund.error.currency"} {
		txt := httpx.T("en-US", key)
		if txt == key || !strings.Contains(txt, "Nothing was") || !strings.Contains(txt, "currency") {
			t.Errorf("%s: %q", key, txt)
		}
	}
}

// ut-docs#8548 review: a refused card refund in such a currency (an original
// the provider counts in a different unit for refunds) can still be made in
// the provider's own portal; the text says so, without naming a provider.
func TestCurrencyDeclineRefundText_PointsToTheProviderPortal(t *testing.T) {
	txt := httpx.T("en-US", "refund.error.currency")
	if !strings.Contains(txt, "Nothing was refunded") || !strings.Contains(txt, "card provider's own portal") {
		t.Fatalf("%q", txt)
	}
}
