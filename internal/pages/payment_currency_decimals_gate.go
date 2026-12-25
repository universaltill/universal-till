package pages

import (
	"context"
	"fmt"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// pluginPaymentDecimalsKey is the cashier's message when a payment plugin's
// method is used on a till whose currency has more than two decimals.
const pluginPaymentDecimalsKey = "pos.toast.payment_plugin_three_decimals"

// pluginPaymentDecimalsGate refuses a tender that would hand an amount to a
// payment plugin on a till whose currency is written with more than two
// decimals (BHD, JOD, KWD, LYD, OMR, TND). A plugin receives the amount in
// minor units and the currency code only; a plugin written for 100 minor
// units to the major one would charge ten times off, and a plugin manifest
// has no way yet to say it handles three decimals. So no plugin is asked:
// the whole tender is refused before any leg, nothing is charged, the basket
// is kept. Cash and the till's own methods are not affected. The decimals
// are the ones in force on this till, so a till that keeps an earlier
// build's two decimals for the same code is asked as before.
//
// A failed plugin-list read refuses the tender, as the authorize gate itself
// does (blockingPaymentEventDispatch, ut-docs#2278).
func pluginPaymentDecimalsGate(ctx context.Context, d *common.Deps, payments []pos.PaymentInput) error {
	if httpx.ActiveCurrency().Decimals <= 2 {
		return nil
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return fmt.Errorf("payment gate: payment-entries lookup for the currency decimals check: %w", err)
	}
	plugin := make(map[string]bool, len(entries))
	for _, e := range entries {
		plugin[e.EntryKey] = true
	}
	for _, p := range payments {
		if plugin[p.MethodID] {
			return &paymentDeclinedError{Method: p.MethodID, MessageKey: pluginPaymentDecimalsKey}
		}
	}
	return nil
}

// pluginRefundDecimalsKey is the refund screen's message for the same rule.
const pluginRefundDecimalsKey = "refund.error.plugin_three_decimals"

// pluginRefundRefusedForDecimals is the refund side of the rule. A refund is
// in the SALE's currency, so the sale's currency decides, not the till's
// present one: a payment plugin is asked to refund only when the sale's
// currency is written with at most two decimals (saleCurrencyDecimals).
// refused is true when method is a plugin payment entry and the sale's
// currency has more; a failed plugin-list read is returned as an error and
// the caller refuses.
func pluginRefundRefusedForDecimals(ctx context.Context, d *common.Deps, saleCurrency, method string) (refused bool, err error) {
	if saleCurrencyDecimals(saleCurrency) <= 2 {
		return false, nil
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return false, fmt.Errorf("refund gate: payment-entries lookup for the currency decimals check: %w", err)
	}
	for _, e := range entries {
		if e.EntryKey == method {
			return true, nil
		}
	}
	return false, nil
}

// saleCurrencyDecimals is how many decimals a sale's amounts are written
// with. A sale in the till's own currency (or with no currency recorded) has
// the decimals in force on this till, so a till that keeps an earlier
// build's two decimals for its code is a two-decimal till. A sale in another
// currency (the shop changed currency since) has that currency's decimals
// from the data file; a code the file does not offer has two.
func saleCurrencyDecimals(code string) int {
	cur := httpx.ActiveCurrency()
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" || code == cur.Code {
		return cur.Decimals
	}
	return httpx.CurrencyDecimalsOnFile(code)
}
