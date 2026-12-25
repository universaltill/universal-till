package pages

import (
	"context"
	"fmt"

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
