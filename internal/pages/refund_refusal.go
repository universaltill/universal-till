package pages

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Fail safe for refunds (ADR-0136 D9.8 amendment 2026-12-24): a refund that was
// handed to a plugin is refused only when the plugin names a definite reason.
// Every other end (another code, no code, an unreadable answer, a stopped or
// crashed handler) is UNKNOWN: the refund stays open under its id, because a
// second refund under a new id could pay the customer twice.

// definiteRefundRefusals are the reasons that prove this call moved no money.
// The list is part of payment-provider-contract.md; add a code there first.
// Left out on purpose: network_error, provider_unavailable, timeout, no_reply,
// and refund_failed, which a released plugin also sends for a provider's 5xx.
var definiteRefundRefusals = map[string]bool{
	// The provider looked at the refund and refused it.
	"refund_denied": true, "declined": true, "card_declined": true, "insufficient_funds": true,
	"charge_already_refunded": true, "charge_disputed": true, "refund_disputed_payment": true,
	"balance_insufficient": true, "amount_too_large": true, "amount_too_small": true, "resource_missing": true, "rate_limit": true,
	"cancelled": true, "cancelled_on_terminal": true,
	// The plugin did not send it: the request itself is not possible.
	"refund_not_sent": true, "refund_storage_error": true, "unknown_original_payment": true, "too_many_original_payments": true,
	"invalid_refund_amount": true, "invalid_amount": true, "currency_mismatch": true, "currency_unsupported": true,
	// The plugin did not send it: setup, sign-in or the card machine.
	declineCodeNoSecretKey: true, declineCodeInvalidSecretKey: true, declineCodeInvalidHostCred: true, "no_api_key": true,
	"api_key_expired": true, "no_merchant_code": true, declineCodeAuthFailed: true, "not_configured": true, declineCodeNotOnboarded: true,
	"disabled": true, "device_role_forbidden": true, "mode_mismatch": true, "not_permitted": true, "invalid_password": true,
	"registration_failed": true, declineCodeNoReader: true, declineCodeNoReaderChosen: true, declineCodeReaderNotBound: true,
	declineCodeInvalidReader: true, declineCodeReaderModeMismatch: true, declineCodeReaderOffline: true, declineCodeReaderBusy: true,
	"terminal_busy": true, "terminal_unreachable": true,
	// The card payment was not cancelled (ut-docs#8965).
	declineCodeVoidNotPossible: true,
}

// alreadyRefundedOrDisputed: this call moved no money, but the customer has it
// back, or claims it, some other way. "Choose another method" would pay twice.
var alreadyRefundedOrDisputed = map[string]bool{"charge_already_refunded": true, "charge_disputed": true, "refund_disputed_payment": true}

// errRepeatNotAsked: a payment of unknown outcome was repeated, but its plugin
// was switched off or removed meanwhile, so nobody was asked.
var errRepeatNotAsked = errors.New("payment of unknown outcome repeated, but its plugin is switched off")

const refundNotSentText = "refund.error.not_sent_check_first"

// refundRefusedText: the terminal or provider looked at the refund and refused
// it (a girocard, for example). Asking again does not help; staff check first and
// then pay once in cash (ut-docs#9007).
const refundRefusedText = "refund.error.refused_check_then_cash"

// refundDeclineKey picks the operator text for a refund hook that did not
// approve, and with it the journal state: outcome_unknown and
// partial are unknown, all others are refusals. delivered: a plugin was asked at all. wasUnknown: this
// is a repeat of a refund whose outcome is not known; a refusal of the repeat
// says nothing about the first call, so only an approval or a manager closes
// it. The code is only ever compared, never shown.
func refundDeclineKey(err error, delivered, wasUnknown bool) string {
	code := ""
	var exitErr *plugins.HandlerExitError
	if errors.As(err, &exitErr) {
		code = exitErr.DeclineCode()
	}
	switch {
	case code == declineCodeRefundPartial:
		return "refund.error.partial"
	case wasUnknown:
		return "refund.error.outcome_unknown"
	case alreadyRefundedOrDisputed[code] && !errors.Is(err, plugins.ErrHandlerKilled):
		return "refund.error.provider_already_refunded"
	case delivered && code == declineCodeVoidNotPossible && !errors.Is(err, plugins.ErrHandlerKilled):
		return refundVoidNotPossibleText
	case delivered && code == "refund_not_sent" && !errors.Is(err, plugins.ErrHandlerKilled):
		// The plugin or its provider may know of an earlier refund the till does
		// not (another till, the provider's dashboard): never point to cash.
		return refundNotSentText
	case delivered && isCurrencyDecline(code) && definiteRefundRefusals[code] && !errors.Is(err, plugins.ErrHandlerKilled):
		return "refund.error.currency" // refused before any call: trying again cannot help (ut-docs#8548)
	case delivered && code == "refund_denied" && !errors.Is(err, plugins.ErrHandlerKilled):
		return refundRefusedText
	case !delivered, definiteRefundRefusals[code] && !errors.Is(err, plugins.ErrHandlerKilled):
		return "refund.error.provider_declined"
	}
	return "refund.error.outcome_unknown"
}

// attentionLegs is the manager's list: the legs to settle, plus the refunds of
// unknown outcome and the ones an older till version closed without saying what
// happened (ut-docs#8587); both block every other refund of their sale. (A sale
// leg of unknown outcome is not listed: its sale is still open at the till.)
// Never cut to a page: a sale whose blocking refund is not listed stays closed.
func attentionLegs(ctx context.Context, d *common.Deps) ([]data.LegEntry, error) {
	repo := data.NewPaymentLegJournalRepo(d.Db)
	rows, err := repo.ListCurrent(ctx, append(slices.Clone(legAttentionStates), data.LegUnknown), 0)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(e data.LegEntry) bool { return e.State == data.LegUnknown && !isOpenRefundLeg(e) })
	undecided, err := repo.UndecidedRefundLegs(ctx)
	if err != nil {
		return nil, err
	}
	return append(rows, undecided...), nil
}

// isOpenRefundLeg: the provider did not confirm this refund and the till has not
// restarted since.
func isOpenRefundLeg(e data.LegEntry) bool {
	_, isRefund := data.RefundLegOriginalSale(e.RequestID)
	return isRefund && e.State == data.LegUnknown
}

// refundResolveLockWait is how long a manager's decision waits for a refund of
// the same sale that is running: a provider call must not hold up the manager.
const refundResolveLockWait = 500 * time.Millisecond
