package pages

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/numtext"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/ui"
)

// paymentDeclinedError signals that a plugin's blocking payment.<method>.authorize
// hook rejected the tender — distinct from other CompleteSale errors so callers
// can map it to its own HTTP status instead of a generic 400.
type paymentDeclinedError struct {
	Method string
	// Tap: a tap payment the plugin itself declined (ut-docs#6458, ux 2.1).
	// PinRequired: the card needs a PIN this phone cannot take
	// (offline_pin_required). The decline code itself is never shown to the
	// cashier, so it is not kept.
	Tap, PinRequired bool
	// MessageKey is the en.json key of the specific message a reader-setup
	// decline code maps to (ut-docs#6962); empty means the generic decline.
	MessageKey string
}

func (e *paymentDeclinedError) Error() string {
	return "payment declined: " + e.Method
}

// paymentOutcomeUnknownError (ut-docs#6600): the card plugin could not tell
// whether the customer was charged (exit non-zero, decline_code
// outcome_unknown). Not a decline: the basket stays locked on that tender
// until it settles, and no other payment may be taken meanwhile.
type paymentOutcomeUnknownError struct {
	Method string
	// RequestChanged: a retry of a locked sale that would be a new request
	// (its reference or another payload field changed); refused unasked.
	RequestChanged bool
	// NoAnswer: the plugin gave no answer when asked what happened, so another
	// Pay cannot settle it (payment_status.go).
	NoAnswer bool
}

// legIndexOf reads i from a leg request id "<attemptID>:<i>:<digest>".
func legIndexOf(requestID, attemptID string) (int, bool) {
	rest, ok := strings.CutPrefix(requestID, attemptID+":")
	if !ok {
		return 0, false
	}
	n, _, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(n)
	return i, err == nil && i >= 0
}

func (e *paymentOutcomeUnknownError) Error() string {
	return "payment outcome unknown: " + e.Method
}

// declineCodeOutcomeUnknown is the decline_code a card plugin prints (exit 2)
// when it cannot tell whether the customer was charged.
const declineCodeOutcomeUnknown = "outcome_unknown"

// Provider-neutral decline_code values a card plugin may print (exit 2) so the
// cashier sees a specific message (ut-docs#6962; docs/plugin_guidelines.md).
const (
	declineCodeNoReader      = "no_reader"
	declineCodeReaderOffline = "reader_offline"
	declineCodeReaderBusy    = "reader_busy"
	declineCodeAuthFailed    = "auth_failed"
	// Configuration / connectivity codes a card plugin prints when the
	// payment never reached the card: not a card decline, so the cashier is
	// not told the customer's card was declined.
	declineCodeNoSecretKey      = "no_secret_key"
	declineCodeInvalidSecretKey = "invalid_secret_key"
	declineCodeNetworkError     = "network_error"
	// Device refusals before any payment existed (internal/plugins
	// tapDeclineWithReason): the reader could not start, is not in front, the
	// shop is not set up for card payments, or this device is not confirmed.
	declineCodeReaderNotReady      = "reader_not_ready"
	declineCodeReaderNotForeground = "reader_not_foreground"
	declineCodeNotOnboarded        = "not_onboarded"
	declineCodeNotEnrolled         = "not_enrolled"
	// ADR-0260 (card #8204): the reader choice or the provider app connection
	// was refused before any payment existed.
	declineCodeNoReaderChosen     = "no_reader_chosen"
	declineCodeInvalidReader      = "invalid_reader"
	declineCodeReaderModeMismatch = "reader_mode_mismatch"
	declineCodeInvalidHostCred    = "invalid_host_credential"
	// The plugin got a sale with no machine bound to it (this till has no
	// reader for the method yet): a setup gap, never the customer's card.
	declineCodeReaderNotBound = "reader_not_bound"
	// ut-docs#8740: how a payment that reached the card machine ended without
	// a charge. The card was refused (one text, whatever the reason), nobody
	// finished in time and the machine stopped the request, or the machine
	// reported a failure that was not the card's.
	declineCodeCardDeclined      = "card_declined"
	declineCodeInsufficientFunds = "insufficient_funds"
	declineCodeExpiredCard       = "expired_card"
	declineCodePinRequired       = "pin_required"
	declineCodeReaderTimeout     = "reader_timeout"
	declineCodePaymentFailed     = "payment_failed"
	// ut-docs#8548: the plugin refused the sale's currency before any call
	// (the provider does not take it, or the shop's currency does not have the
	// 2 decimals the plugin sends): nothing was charged and trying again will
	// not help. Three spellings are in use across plugins.
	declineCodeCurrencyUnsupported = "currency_unsupported"
	declineCodeUnsupportedCurrency = "unsupported_currency"
	declineCodeUnsupportedDecimals = "unsupported_decimals"
)

// isCurrencyDecline is a plugin's currency refusal (any of its spellings).
func isCurrencyDecline(code string) bool {
	switch code {
	case declineCodeCurrencyUnsupported, declineCodeUnsupportedCurrency, declineCodeUnsupportedDecimals:
		return true
	}
	return false
}

// tenderDeclineKey maps a plugin decline to the message key shown to the
// cashier. The code is compared, never shown; unknown or absent codes (and a
// nil error) give the generic decline.
func tenderDeclineKey(exitErr *plugins.HandlerExitError) string {
	if exitErr != nil {
		switch exitErr.DeclineCode() {
		case declineCodeNoReader:
			return "pos.toast.payment_declined_no_reader"
		// The names of a card machine on the shop network (ut-docs#8965).
		case declineCodeReaderOffline, "terminal_unreachable", "no_reply":
			return "pos.toast.payment_declined_reader_offline"
		case declineCodeReaderBusy, "terminal_busy":
			return "pos.toast.payment_declined_reader_busy"
		case declineCodeAuthFailed, "registration_failed", "invalid_password":
			return "pos.toast.payment_declined_auth_failed"
		case declineCodeNoSecretKey:
			return "pos.toast.payment_declined_key_missing"
		case declineCodeInvalidSecretKey:
			return "pos.toast.payment_declined_key_rejected"
		case declineCodeNetworkError:
			return "pos.toast.payment_declined_network"
		case declineCodeReaderNotReady:
			return "pos.toast.payment_declined_reader_not_ready"
		case declineCodeReaderNotForeground:
			return "pos.toast.payment_declined_reader_not_foreground"
		case declineCodeNotOnboarded:
			return "pos.toast.payment_declined_not_onboarded"
		case declineCodeNotEnrolled:
			return "pos.toast.payment_declined_not_enrolled"
		case declineCodeNoReaderChosen:
			return "pos.toast.payment_declined_no_reader_chosen"
		case declineCodeReaderNotBound:
			return "pos.toast.payment_declined_reader_not_bound"
		case declineCodeInvalidReader:
			return "pos.toast.payment_declined_invalid_reader"
		case declineCodeReaderModeMismatch:
			return "pos.toast.payment_declined_reader_mode_mismatch"
		case declineCodeInvalidHostCred:
			return "pos.toast.payment_declined_connection_refresh"
		case declineCodeCancelled, "cancelled_on_terminal":
			return "pos.toast.payment_cancelled"
		case declineCodeCardDeclined, declineCodeInsufficientFunds, declineCodeExpiredCard, declineCodePinRequired:
			// One text for every refusal of the card itself: the cashier is
			// not told why the customer's card was refused.
			return "pos.toast.payment_card_declined"
		case declineCodeReaderTimeout:
			return "pos.toast.payment_timed_out"
		case declineCodePaymentFailed:
			if exitErr.NotCharged() {
				return "pos.toast.payment_failed_not_charged"
			}
			return "pos.toast.payment_failed_on_reader"
		case declineCodeCurrencyUnsupported, declineCodeUnsupportedCurrency, declineCodeUnsupportedDecimals:
			return "pos.toast.payment_declined_currency"
		}
		// A provider's own code: say that nothing was charged only with its proof.
		if exitErr.NotCharged() {
			return "pos.toast.payment_failed_not_charged"
		}
	}
	return "pos.toast.payment_declined"
}

// tenderSignature identifies a tender by method and amount per leg.
func tenderSignature(payments []pos.PaymentInput) string {
	var b strings.Builder
	for _, p := range payments {
		if p.ReaderRowID != "" {
			// ut-docs#6566: a different reader is a different tender, so a
			// locked tender (outcome unknown) cannot be retried elsewhere.
			fmt.Fprintf(&b, "%s:%d:%s;", p.MethodID, p.Amount.Minor(), p.ReaderRowID)
			continue
		}
		fmt.Fprintf(&b, "%s:%d;", p.MethodID, p.Amount.Minor())
	}
	return b.String()
}

// lockedOn reports whether the sale is locked on requestID: its outcome is
// unknown and this tender asks for the very same payment again.
func lockedOn(engine *pos.Service, requestID string) bool {
	if engine.TenderLock() == "" {
		return false
	}
	for _, u := range engine.PendingTender().Unknown {
		if u.RequestID == requestID {
			return true
		}
	}
	return false
}

// fiscalDeviceNoReceiptError signals the ut-docs#1779 fail-closed backstop:
// a fiscal-device payment method (fiscal.MethodKeyOKC) approved the tender
// but its answer carried no valid `fiscal_device` receipt. Distinct from
// paymentDeclinedError on purpose — the device plugin may already have
// taken the customer's money before answering, so the operator must be
// told to check the device rather than simply "declined, try another
// method" (which invites a double charge); each tender surface maps this
// to its own, more specific copy.
type fiscalDeviceNoReceiptError struct {
	Method string
}

func (e *fiscalDeviceNoReceiptError) Error() string {
	return "fiscal device approved with no receipt evidence: " + e.Method
}

// fiscalDeviceRequiredError signals ut-docs#1768's per-sale backstop: a
// shop in a fiscal.RequiresPerSaleDeviceReceipt market (Turkey today) that
// is system-of-record with its signing device confirmed AND healthy
// (fiscal.Allowed) declared no payment leg keyed fiscal.MethodKeyOKC at
// all. RequiresHardGate's posture flag proves the device has EVER printed
// a receipt, not that THIS sale would go through it — Law No. 3100
// requires a mali fiş per sale, cash included, not once per till
// (reference/turkey-compliance.md §1, §8's tracked gap). Deliberately NOT
// raised for BlockedNeverConfigured/BlockedTSEFailing (enforceFiscalGate
// already refused those sales earlier) or for AllowedWithOverride (that
// posture already gets its own honestly-distinguishing audit marker below,
// the sale/unsigned_override entry, unconditioned on country). Reuses the
// #1779 toast copy at both tender surfaces rather than adding a new i18n
// key across every locale/plugin pack for what is, to the operator, the
// same instruction: route the sale through the fiscal device.
type fiscalDeviceRequiredError struct{}

func (e *fiscalDeviceRequiredError) Error() string {
	return "fiscal gate: system-of-record sale declared no fiscal-device payment leg"
}

// tenderAbandonedError (ut-docs#6602 review M1): the basket was cleared,
// parked or replaced while this tender was still waiting on a payment
// plugin. The sale is not completed; legs this tender captured are sent back.
type tenderAbandonedError struct{}

func (e *tenderAbandonedError) Error() string {
	return "tender abandoned: the basket was cleared, parked or replaced while the payment was in progress"
}

// fiscalCannotSignError signals ADR-0136 (ut-docs#3309): the installed
// fiscal signer answered fiscal.sign.ask with "cannot-sign" — THIS sale's
// own data (an unreconciled tip, discount or rate) admits no correct Beleg
// — so the tender is refused outright: no sale row, no journal entry, and
// any payment leg already captured is reversed before this is returned.
// Same shape as paymentDeclinedError, and deliberately carries no
// plugin-originated text (never leaked verbatim, ut-docs#921/#2278); each
// tender surface maps it to its own localized copy and keeps the basket so
// the cashier can fix the sale or void it.
type fiscalCannotSignError struct{}

func (e *fiscalCannotSignError) Error() string {
	return "fiscal signing: sale cannot be signed as presented"
}

// fiscalNeverConfiguredError signals the ADR-0048 hard block: a shop in a
// hard-gated market (fiscal.RequiresHardGate — Germany and, since
// ut-docs#1208, Turkey) declared itself system-of-record without a
// fiscal-signing device configured. There is deliberately NO override path
// for this state — same error shape as paymentDeclinedError so each tender
// surface maps it at its own call site, with no sale row created.
type fiscalNeverConfiguredError struct {
	// additionalTill: this till can never sign, its main till can.
	additionalTill bool
	// signingOff: the cloud's switch for real signing is not on for this shop
	// (ut-docs#8924).
	signingOff bool
	// first is set while the shop's new account waits for its first signed
	// sale (firstSale* in fiscal_provider_proof.go).
	first firstSaleState
	// waiting: only that first signed sale is missing.
	waiting bool
}

// saleKey and refundKey are the texts that say what to do.
func (e *fiscalNeverConfiguredError) saleKey() string {
	if e.additionalTill {
		return "pos.toast.fiscal_additional_till"
	}
	if e.signingOff {
		return "pos.toast.fiscal_real_signing_off"
	}
	switch e.first {
	case firstSaleCashOnly:
		return "pos.toast.fiscal_first_sale_cash"
	case firstSaleNotSigned:
		return "pos.toast.fiscal_first_sale_not_signed"
	case firstSaleTip:
		return "pos.toast.fiscal_first_sale_tip"
	case firstSaleVoucher:
		return "pos.toast.fiscal_first_sale_voucher"
	}
	return "pos.toast.fiscal_never_configured"
}

func (e *fiscalNeverConfiguredError) refundKey() string {
	if e.additionalTill {
		return "refund.error.fiscal_additional_till"
	}
	if e.signingOff {
		return "refund.error.fiscal_real_signing_off"
	}
	if e.waiting {
		return "refund.error.fiscal_first_sale"
	}
	return "refund.error.fiscal_never_configured"
}

func (e *fiscalNeverConfiguredError) Error() string {
	return "fiscal gate: shop is system of record but no fiscal-signing device is configured"
}

// fiscalTSEFailingError signals the ADR-0048 configured-but-failing block:
// the shop's configured fiscal-signing device (Germany's TSE, or the
// equivalent for the next hard-gated market) is known-failing and no owner
// override window is currently active. Unlike fiscalNeverConfiguredError, an
// admin can lift this via POST /api/fiscal/signing-override (fiscal_api.go).
type fiscalTSEFailingError struct{}

func (e *fiscalTSEFailingError) Error() string {
	return "fiscal gate: fiscal-signing device is failing and no owner override is active"
}

// fiscalDeviceBusyError signals that the hardware signing card is held by an
// export or admin action. It surfaces as the in-place tender toast with
// fiscal.device.blocked.export_running and offers no override.
type fiscalDeviceBusyError struct{}

func (e *fiscalDeviceBusyError) Error() string {
	return "fiscal gate: the signing device is busy with an export or admin action"
}

// fiscalSettingsReader resolves the settings source the gate reads —
// d.Settings when wired (production), a repo over d.Db otherwise (bare-Deps
// tests). Never reads d.Engine/d.KioskEngine (ADR-0020 kiosk isolation).
func fiscalSettingsReader(d *common.Deps) fiscal.SettingsReader {
	if d.Settings != nil {
		return d.Settings
	}
	return data.NewSettingsRepo(d.Db)
}

// formFlagTruthy reports whether a form checkbox/flag value spells "true"
// ("1"/"true"/"yes"/"on", case-insensitive) — the till's convention for the
// offline flag the cashier tender path and the self-order kiosk checkout
// both thread into SaleInput.Offline.
func formFlagTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// evaluateFiscalGate runs ADR-0048's policy for the shop's configured
// country against wall-clock now. For any non-gated country (everything but
// DE today) it returns Allowed without touching the settings store.
func evaluateFiscalGate(ctx context.Context, d *common.Deps) (fiscal.Gate, error) {
	return fiscal.EvaluateGate(ctx, fiscalSettingsReader(d), d.CurrentState().Country, time.Now())
}

// enforceFiscalGate evaluates the ADR-0048 DE+TR fiscal-signing-device hard gate (fiscal.RequiresHardGate) and turns a
// blocking decision into the sentinel errors callers already switch on
// (fiscalNeverConfiguredError / fiscalTSEFailingError). Shared by every
// money-moving completion path, not just completeTender's own sale/kiosk
// tender: a refund moves real money and is aufzeichnungspflichtig under
// KassenSichV the same as a sale (ut-docs#731, decided 2026-08-18), so the
// refund page routes through this exact check rather than a
// separately maintained copy that could silently drift from it. The
// returned Gate is valid even on a nil error so a caller can still inspect
// gate.Decision == fiscal.AllowedWithOverride to write its own per-completion
// audit marker, mirroring completeTender's own unsigned_override marker
// below.
func enforceFiscalGate(ctx context.Context, d *common.Deps) (fiscal.Gate, error) {
	gate, err := evaluateFiscalGate(ctx, d)
	if err != nil {
		return gate, err
	}
	// An export or other admin action holds the signing card: refuse before
	// tender. No override: it ends by itself (design 1.1).
	if signingdevice.Default().Blocker() != "" {
		return gate, &fiscalDeviceBusyError{}
	}
	switch gate.Decision {
	case fiscal.BlockedNeverConfigured:
		// Hard block, unconditionally — no override path exists for this
		// branch, by design (ADR-0048 Decision 2.2).
		allowed, aerr := fiscal.RealSalesAllowed(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
		closed := &fiscalNeverConfiguredError{additionalTill: cloudSignerOnMainTill(ctx, d), signingOff: aerr == nil && !allowed}
		closed.waiting = !closed.additionalTill && !closed.signingOff && waitsForFirstSale(ctx, d)
		return gate, closed
	case fiscal.BlockedTSEFailing:
		return gate, &fiscalTSEFailingError{}
	}
	return gate, nil
}

// releaseTableClaim drops the live basket's claim on tableID (ut-docs#1390)
// at every point the basket stops occupying it — cleared, moved off,
// tendered, reset, or switched to Takeaway. Parking the order is
// deliberately NOT one of these since ut-docs#1704: hold_api.go's hold
// handler now keeps the claim alive through the whole park (it's what makes
// a parked order's occupancy visible cross-till), and its held/table move
// handler is the one place that releases a held order's claim, when the
// table itself changes. A "" tableID (no table was assigned) is the common
// case and a no-op; a DB failure is logged, never surfaced — the basket-side
// state change it accompanies has already happened (or is about to, and
// must not be blocked by bookkeeping), and a lingering claim is the lesser
// evil versus a sale that can't complete. Shared by the cashier handlers
// here and the hold/resume/move handlers in hold_api.go so the release rule
// lives in exactly one place. The bool it returns (primary-release success,
// see releaseTableClaimWriteThrough) is ignorable — every call site here
// does, on purpose, matching the fire-and-forget stance described above;
// hold_api.go's held/table move handler is the one caller that checks it.
func releaseTableClaim(ctx context.Context, d *common.Deps, repo *data.POSRepo, tableID string) bool {
	return releaseTableClaimWriteThrough(ctx, d, repo, tableID)
}

// tenderCommittedHook (tests only, ut-docs#6923) runs inside the commit span,
// after the sale row is written and before the basket is reset. Nil in
// production.
var tenderCommittedHook func(engine *pos.Service)

// tenderBeforeFiscalSignHook (tests only, ut-docs#6910) runs immediately
// before the last-cancellable-point pre-check ahead of fiscal.sign.ask, so a
// test can make the client leave at exactly that instant.
var tenderBeforeFiscalSignHook func()

// completeTender runs the money-critical authorize -> complete -> publish
// pipeline shared by every till-mode's tender path (cashier and self-order
// kiosk alike): payment authorization gate, CompleteSale, basket reset via
// `engine` (the basket the tendered sale was rung on), plugin trigger_event
// fan-out, ERP/inventory mirroring, and silent receipt/kitchen printing. It
// must behave identically regardless of the caller, so it lives in exactly
// one place rather than being duplicated per surface. actorID is attributed
// on printed receipts/tickets. The cashier tender path passes d.Engine; the
// kiosk checkout passes d.KioskEngine (ut-docs#449: an anonymous kiosk
// checkout must never reset the cashier's live basket, and vice versa).
func completeTender(ctx context.Context, d *common.Deps, engine *pos.Service, repo *data.POSRepo, saleInput pos.SaleInput, payments []pos.PaymentInput, actorID string, kitchenFilter kitchenLineFilter) (string, error) {
	// ut-docs#2703: a basket resumed from a kiosk pay-at-counter order
	// carries the order number the customer is holding ("C-12") -- it
	// becomes this sale's display_no, so the receipt, the kitchen ticket
	// and the order board all show the same number. And the kitchen print
	// below sends only what the kitchen does not have yet: a table-QR
	// order whose ticket printed at checkout carries, per line, how much
	// was sent (BasketLine.KitchenSentQty), so items the cashier added
	// after recalling it still print, and nothing prints twice. The number
	// is read before engine.Reset() below clears the basket. kitchenFilter
	// is the CALLER's kitchenDeltaFilter over the very slice it built
	// saleInput.Lines from -- never a second engine.Lines() read here, which
	// could see a different basket than the sale records. "" / a nil filter
	// for every basket rung up on the till and for the kiosk card checkout.
	if saleInput.DisplayNo == "" {
		saleInput.DisplayNo = engine.OrderDisplayNo()
	}
	// ut-docs#4206: the same resumed order may carry the customer's
	// order-tracking token (placed on a Shop-plan till); read before
	// engine.Reset() below, handed to the sale once it is committed.
	trackingToken := engine.OrderTrackingToken()
	resumedOrderID := engine.HeldOrigin().ID
	// ut-docs#4705: a self-order customer's language pick (the kiosk's own
	// basket, or a pay-at-counter order resumed here) — only their printed
	// receipt uses it. Read before engine.Reset() below, like the token.
	customerLocale := engine.CustomerLocale()
	// ADR-0138 D2 (ut-docs#3310): carry the held order this basket was
	// resumed from — read off THIS engine (the kiosk's own engine on a kiosk
	// checkout, never d.Engine), before engine.Reset() below clears it — so
	// the fiscal.sign.start/fiscal.sign.ask dispatches can echo the order's
	// fiscal.order.start capture as order_id. A held/table order and a
	// recalled pay-at-counter order both land here through resumeHeldSale's
	// RestoreHeld, with HeldOrigin.ID = the order's own id.
	if saleInput.HeldOriginID == "" {
		saleInput.HeldOriginID = engine.HeldOrigin().ID
	}
	// ut-docs#4416: on an additional till a top-up line was vetted against
	// the MAIN till's row when it was added (POST /vouchers/{id}/top-up), so
	// this till's sale books it onto its local mirror whatever the mirror
	// looks like (stale, void, over the ceiling) — the main till force-
	// credits the journaled sale the same way. Only that gated POST can put
	// a top-up in a sale (the request body's own top_up is refused).
	if d.SyncPrimaryURL(ctx) != "" {
		saleInput.ForceVoucherTopUps = true
	}
	// DE+TR fiscal-signing-device hard gate (ADR-0048, ut-docs#715, fiscal.RequiresHardGate) — evaluated BEFORE the
	// payment.<key>.authorize loop: "never configured" needs no plugin
	// round trip, just local settings reads (never the network — a till
	// that is merely offline is NOT a failing TSE, and checkout must never
	// block on connectivity, ADR-0003). Expiry of an override window is
	// enforced right here by re-evaluating against wall-clock time on every
	// tender — no background job; blocking resumes on the next attempt.
	gate, err := enforceFiscalGate(ctx, d)
	proving := false
	if err != nil {
		if proving, err = beginFirstSale(ctx, d, engine, saleInput, payments, actorID, err); err != nil {
			return "", err
		}
	}

	// ut-docs#1768: RequiresHardGate's posture flag proves the shop's
	// signing device has EVER printed, not that THIS sale routed through
	// it — fiscal.RequiresPerSaleDeviceReceipt names the markets (Turkey
	// today) where every sale, cash included, must go through the device
	// itself. Checked on the DECLARED payment methods, before any
	// plugin round trip: presence of a fiscal.MethodKeyOKC leg is fully
	// knowable from `payments` alone, so a shop lacking one is refused
	// before any OTHER plugin (e.g. a card terminal) captures the
	// customer's money — unlike ut-docs#1779's per-leg evidence check
	// below, which can only know an OKC leg's own answer after asking it.
	// Gating on LEG IDENTITY here, never on the sale-wide deviceEvidence
	// accumulator computed in the loop below: at the time this check was
	// written, that accumulator took evidence from ANY method's response
	// with no MethodID check of its own, so a non-OKC plugin returning a
	// forged `fiscal_device` object would otherwise launder a sale that
	// used no OKC leg at all — confirmed exploitable against an
	// evidence-based version of this same check (independent review).
	// pickDeviceEvidence has since gained its own MethodID check
	// (ut-docs#1794), but this check still deliberately doesn't depend on
	// it: presence of an OKC leg is knowable from `payments` alone, before
	// any plugin round trip, which is strictly earlier than an
	// accumulator built from plugin responses can ever be.
	// Scoped to gate.Decision == Allowed specifically: BlockedNeverConfigured/
	// BlockedTSEFailing already refused the sale above (enforceFiscalGate),
	// and AllowedWithOverride already gets its own honestly-distinguishing
	// audit marker below (the sale/unsigned_override entry), unconditioned
	// on country — verified that marker still fires with no OKC leg present.
	// Deliberately checks PRESENCE only, never leg amounts: whether an OKC
	// leg must cover the sale's whole total (web/help/*/fiscal-device.md's
	// "a split between the device and another method is refused") is
	// plugin-owned validation (plugins/tax-tr/okc/protocol.go's
	// ErrSplitTender, surfaced as an ordinary decline) — a separate
	// concern from this card's own scope, which is only "did ANY leg use
	// the device at all".
	if fiscal.RequiresPerSaleDeviceReceipt(d.CurrentState().Country) && gate.Decision == fiscal.Allowed {
		systemOfRecord, err := fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d))
		if err != nil {
			return "", err
		}
		if systemOfRecord {
			hasOKCLeg := false
			for _, p := range payments {
				if p.MethodID == fiscal.MethodKeyOKC {
					hasOKCLeg = true
					break
				}
			}
			if !hasOKCLeg {
				log.Printf("tender rejected: %s system-of-record sale declared no fiscal.MethodKeyOKC payment leg (ut-docs#1768 fail-closed)", d.CurrentState().Country)
				return "", &fiscalDeviceRequiredError{}
			}
		}
	}

	// fiscal.sign.start (ADR-0077 Decision 1, ut-docs#1519): fires HERE,
	// immediately after the ADR-0048 gate has allowed the sale to proceed
	// and before the payment.<key>.authorize loop below — so it runs in
	// parallel with that loop's own latency rather than adding to it. Never
	// blocks: the actual dispatch happens on a goroutine this call doesn't
	// wait for. saleInput is mutated (SaleID minted if empty) so this
	// dispatch and the fiscal.sign.ask dispatch further down share an id.
	// ut-docs#2975: refuse a tender whose requested legs can't cover the
	// total BEFORE any payment.<key>.authorize below charges a card —
	// CompleteSale would otherwise refuse the sale only after the money was
	// taken. Same rule CompleteSale applies (pos.CheckPaymentCoverage: a
	// tip never covers sale money); a tip a reader adds on authorize grows
	// Amount and TipAmount equally, so it cannot change this answer.
	coverage := saleInput
	coverage.Payments = payments
	if err := pos.CheckPaymentCoverage(coverage); err != nil {
		return "", err
	}
	// Owner bug 2026-12-23: a sale the "refuse negative stock" rule refuses is
	// refused HERE, before any reader, fiscal start, voucher or authorize, so
	// the cashier reads "not enough stock" at Pay and no card is charged then
	// refunded. CompleteSale keeps its own check inside the transaction (stock
	// can change while the customer is at the card machine); that late refusal
	// is still compensated by the captured-leg reversal below. Skipped while
	// the basket is locked on a possibly-charged tender: that retry must reach
	// the provider to settle, and then be recorded or reversed.
	if engine.TenderLock() == "" {
		if err := pos.CheckStockAvailable(ctx, d.Db, saleInput); err != nil {
			return "", err
		}
	}
	// ut-docs#8465 (owner 2026-12-16, we are live): cash handed over above the
	// total gives change on every tender path (Split, Cash given, kiosk, API):
	// the excess becomes change_given on the cash legs, so takings equal the
	// sale total and the receipt prints Cash + Change. An excess no cash leg
	// can give back (a card over-tender) is refused here, before any charge,
	// flag or no flag. An unreadable cash-method list refuses (server error).
	{
		cashIDs, err := data.NewPOSRepo(d.Db).CashMethodIDs(ctx)
		if err != nil {
			return "", err
		}
		adjusted, err := pos.AssignCashChange(coverage, cashIDs)
		if err != nil {
			return "", err
		}
		// Written into the caller's own slice (like the reader/terminal
		// fields below), so the receipt the caller renders shows the change.
		for i := range payments {
			payments[i].ChangeGiven = adjusted[i].ChangeGiven
		}
	}
	// ut-docs#7590 (dark flag payments.refuse_noncash_overtender): a card or
	// other non-cash leg may not exceed what is still due, so a reader is
	// never asked to charge more than the sale. Cash gives change and is
	// exempt; an unreadable cash-method list refuses (server error).
	if shopFlagOn(ctx, d, refuseNonCashOvertenderKey) {
		cashIDs, err := data.NewPOSRepo(d.Db).CashMethodIDs(ctx)
		if err != nil {
			return "", err
		}
		// Only the fiscal device nets change out of what it is asked to take.
		if err := pos.CheckNonCashOvertender(coverage, cashIDs, map[string]bool{fiscal.MethodKeyOKC: true}); err != nil {
			return "", err
		}
	}

	// ut-docs#8655: in a tender that also has a card (or other non-cash) leg, a
	// tracked voucher leg the sale would refuse (unknown, void, spent, balance
	// below the leg) is refused HERE, before any reader, fiscal start or
	// authorize, so a voucher + card split never charges the card and then
	// sends it back. Read-only; the reservation on the main till and
	// CompleteSale's own debit still decide at commit, and that late refusal is
	// compensated by the captured-leg reversal below. Skipped while the basket
	// is locked on a possibly-charged tender: that retry must reach the
	// provider to settle, and then be recorded or reversed.
	if engine.TenderLock() == "" {
		if err := voucherTenderPrecheck(ctx, d, data.NewPOSRepo(d.Db), payments); err != nil {
			return "", err
		}
	}

	// ut-docs#6795: refused before any reader, fiscal start or authorize:
	// nothing is started or charged.
	if err := tapAttentionGate(ctx, d, engine, payments); err != nil {
		return "", err
	}

	// ut-docs#6566: which registry reader each card leg is paid on is decided
	// (and refused) here, before any fiscal dispatch or authorize, so a
	// missing/invalid/busy reader never has moved money. The in-flight marks
	// are held until this tender ends.
	readerSource := readerSourcePOS
	if actorID == "kiosk" {
		readerSource = readerSourceKiosk
	}
	// ut-docs#6455 G-6: no tap entry from a kiosk, satellite, additional till
	// or a sale declared offline.
	payMethodIDs := make([]string, 0, len(payments))
	for _, p := range payments {
		payMethodIDs = append(payMethodIDs, p.MethodID)
	}
	// ut-docs#7093 (ux round 2 R2.1): on the reader app no record-only card
	// leg; a no-op on every other build.
	if err := readerCardGate(ctx, d, payMethodIDs); err != nil {
		return "", err
	}
	// ut-docs#8985: no plain card leg beside a connected card terminal.
	if err := plainCardGate(ctx, d, payMethodIDs, actorID == "kiosk"); err != nil {
		return "", err
	}
	if err := tapOfferGate(ctx, d, readerSource, saleInput.Offline, payMethodIDs); err != nil {
		return "", err
	}
	releaseReaders, err := resolveReaderLegs(ctx, d, payments, readerSource)
	if err != nil {
		return "", err
	}
	defer releaseReaders()

	// ut-docs#6755 (ADR-0205 §7): a card_external leg is only ever recorded
	// against an external registry row; its terminal_id is that row's ref.
	var externalLegs []pos.PaymentInput
	for i := range payments {
		if payments[i].MethodID != data.PaymentMethodCardExternal {
			continue
		}
		if payments[i].ReaderKind != data.CardReaderKindExternal {
			return "", &cardReaderError{Status: http.StatusConflict, Code: readerCodeRequired, Method: data.PaymentMethodCardExternal}
		}
		payments[i].TerminalID = payments[i].ReaderRef
		externalLegs = append(externalLegs, payments[i])
	}

	dispatchFiscalSignStart(ctx, d, &saleInput)

	// Payment authorization (docs: wasm-runtime.md): a plugin method
	// whose plugin hooks `payment.<key>.authorize` gets a BLOCKING call
	// BEFORE the sale completes — a declined card must stop the sale.
	// blockingPaymentEventWithResponse (refund_page.go) is the same gate the
	// refund flow uses for payment.<key>.refund; no subscriber = no gate
	// (back-compat with post-settle-only plugins like qrpay).
	// Additive basket fields for a fiscal-DEVICE payment plugin (Turkey's
	// YN ÖKC, fiscal_device_hook.go): the device prints the legal receipt
	// itself, so it needs the lines and VAT rates, not just an amount.
	// Computed once per tender, but merged ONLY into the fiscal-device
	// plugin's own payment leg (fiscal.MethodKeyOKC) — every other payment
	// plugin (card terminal, QR, demo) only ever asked for method/amount/
	// reference, and merging it unconditionally into every plugin's
	// payload regardless of MethodID handed the whole basket (every line,
	// quantity and price) to every payment plugin in every country, a
	// least-privilege regression with no visible interface change
	// (ut-docs#1766).
	deviceExtras := deviceAuthorizePayloadExtras(saleInput, payments)
	// attemptID anchors this tender attempt's idempotency identity
	// (ut-docs#1762): stable for as long as the operator is retrying THIS
	// basket (e.g. re-tapping Pay after a device timeout/decline).
	// engine.Reset() (a completed sale, or the basket being cleared) mints
	// a new one for whatever basket comes next — this must never be reused
	// across two different sales.
	//
	// attemptID alone is NOT enough, though (independent review finding,
	// ut-docs#1762): nothing clears it on an in-place basket EDIT (Scan,
	// Remove, discount, …), only on Reset. A declined/timed-out tender
	// followed by the operator changing the basket before retrying — or,
	// on the kiosk engine, a second customer picking up where a first
	// customer's timed-out tender left off — would otherwise resend the
	// SAME key for a now-DIFFERENT payment, and the device's own dedup
	// (keyed on request_id alone, ut-docs#1762's whole point) would hand
	// back the FIRST attempt's memoized approval for the wrong amount,
	// unnoticed. So the per-payment key below also folds in a hash of
	// this payment's actual authorize payload (amount/method/reference
	// plus the fiscal-device line/tax extras): identical content on a
	// genuine retry keeps the same key (still dedupes correctly); changed
	// content mints a distinct key (a real new request, never confused
	// with the old one). i (the payment's position in this tender) keeps
	// a split tender's separate legs distinct even when two legs happen
	// to carry identical content.
	attemptID := engine.TenderAttemptID()
	// ut-docs#6600: a possibly-charged card tender locks the basket to that
	// exact tender; anything else is refused before any plugin is asked.
	tenderSig := tenderSignature(payments)
	if lock := engine.TenderLock(); lock != "" && lock != tenderSig {
		return "", &paymentOutcomeUnknownError{}
	}
	// ut-docs#6602: a duplicate voucher leg is refused BEFORE any authorize,
	// so no money is taken for a sale that can never complete (the check
	// reads only VoucherIDs, which the authorize loop does not change).
	if err := pos.DuplicateVoucherPaymentError(saleInput.Payments); err != nil {
		return "", err
	}
	// A three-decimal currency never reaches a payment plugin: refused here,
	// before any leg is authorized (pluginPaymentDecimalsGate).
	if err := pluginPaymentDecimalsGate(ctx, d, payments); err != nil {
		return "", err
	}
	// ut-docs#6805: detached keeps the request's values (session, locale,
	// paybroker binding) without its cancellation. Authorize dispatch, every
	// compensating action (reversals, voucher release) and everything after
	// the sale commits run on it, so a client that disconnects once the
	// provider may have charged cannot lose the record or the reversal.
	// Bounded by the plugin's own call deadline (WasmRuntime.callDeadline:
	// 30 s for a card leg, 120 s for tap, up to 285 s for an entry that
	// declares its own wait, ut-docs#8740). Pre-authorize gates stay on ctx.
	detached := context.WithoutCancel(ctx)
	var deviceEvidence *fiscal.DeviceEvidence
	// capturedLegs records every leg whose payment.<key>.authorize actually
	// reached a plugin and approved, with that leg's own idempotency key —
	// what a refused cannot-sign tender must reverse (ADR-0136 Decision 2).
	var capturedLegs []pos.CapturedLeg
	// ut-docs#6602: one defer reverses every captured leg on ANY error return
	// after capture, so a new failure path cannot forget it. asked = request
	// ids dispatched this attempt; ownCaptured goes false once the legs are
	// stashed on the engine (unknown outcome) or the sale is saved.
	asked := map[string]bool{}
	ownCaptured := true
	why := "tender refused (the sale could not be completed)"
	defer func() {
		if ownCaptured && len(capturedLegs) > 0 {
			// Legs a concurrent reset already handed to the abandon handler
			// are reversed there; never send one back twice (review M1).
			reversePaymentLegs(detached, d, engine.NotHandedOff(capturedLegs), why)
			engine.RotateTenderAttemptIDIf(attemptID)
		}
	}()
	// abandonedUnder: a clear/park/resume replaced this basket while a plugin
	// call was in flight. The sale must not complete (review M1).
	abandonedUnder := func() bool { return !engine.TenderAttemptIs(attemptID) }
	// legRequestIDs[i] is leg i's authorize event id when that authorize was
	// dispatched to a plugin, "" otherwise; the settle event carries it so a
	// plugin can match its own approval exactly (ut-docs#6438).
	legRequestIDs := make([]string, len(payments))
	// ut-docs#6653 (ADR-0136 Decision 8): the durable journal of these legs.
	journal := newLegJournalTracker(d)
	// legRequest builds leg i's authorize payload and its request id (the
	// payload digest). Also used before any dispatch to check a locked retry.
	legRequest := func(i int, p pos.PaymentInput) (payload map[string]any, amount money.Money, payCurrency, requestID string, err error) {
		amount = p.Amount
		if p.MethodID == fiscal.MethodKeyOKC {
			// ut-docs#1764: the device must be told the actual sale amount,
			// not the gross cash handed over -- net out change here so this
			// leg's "amount" stays equal to deviceExtras' "total" below
			// (both net of change), matching plugins/tax-tr/okc/bridge.go's
			// Amount==Total invariant for a normal, non-split tender.
			amount = amount.Sub(p.ChangeGiven)
		}
		payload = map[string]any{
			"method":    p.MethodID,
			"amount":    amount.Minor(),
			"reference": p.Reference,
		}
		// ut-docs#5033: the sale's currency, so a payment plugin need not read
		// it from view:shop. The kiosk path sets it per payment only, hence
		// the fallback; a malformed value is omitted, never forwarded.
		payCurrency = saleInput.Currency
		if payCurrency == "" {
			payCurrency = p.Currency
		}
		if isISO4217Code(payCurrency) {
			payload["currency"] = payCurrency
		}
		// The tip already inside amount (core's one convention: amount
		// includes the tip), minor units. Sent only when above 0: the payload
		// feeds the request-id digest below, so a no-tip sale keeps the id it
		// always had (a retry across an update still dedupes); an absent key
		// reads as 0 on the plugin side.
		if tip := authorizeTipMinor(p); tip > 0 {
			payload["tip"] = tip
		}
		if p.MethodID == fiscal.MethodKeyOKC {
			for k, v := range deviceExtras {
				payload[k] = v
			}
		}
		// ut-docs#6566: the registry reader the cashier chose, for a plugin
		// that declared payment.<key>.readers. Added BEFORE the digest below,
		// so a different reader is a different request id. The name is display
		// only and never sent.
		if p.ReaderRef != "" {
			payload["reader_id"] = p.ReaderRef
			payload["reader_kind"] = p.ReaderKind
		}
		// json.Marshal sorts map keys, so this hash is stable regardless
		// of map iteration/insertion order. payload is built entirely from
		// plain strings/numbers above, so a marshal error here can only
		// mean a future caller broke that invariant — fail loudly rather
		// than silently falling back to a less-safe key.
		payloadBytes, err := json.Marshal(payload)
		if err != nil {
			return nil, money.FromMinor(0), "", "", fmt.Errorf("marshal authorize payload for idempotency key: %w", err)
		}
		payloadDigest := sha256.Sum256(payloadBytes)
		requestID = fmt.Sprintf("%s:%d:%x", attemptID, i, payloadDigest[:8])
		return payload, amount, payCurrency, requestID, nil
	}
	// Review 2026-12-24: on a locked sale every leg already asked must be asked
	// again under its own request id. A changed reference (or anything else in
	// the payload) would be a new request the provider could charge a second
	// time, so it is refused before any plugin is asked; the sale stays locked.
	if engine.TenderLock() == tenderSig {
		pending := engine.PendingTender()
		byIndex := map[int]string{}
		for _, l := range pending.Captured {
			if idx, ok := legIndexOf(l.RequestID, attemptID); ok {
				byIndex[idx] = l.RequestID
			}
		}
		for _, l := range pending.Unknown {
			if idx, ok := legIndexOf(l.RequestID, attemptID); ok {
				byIndex[idx] = l.RequestID
			}
		}
		for i, p := range payments {
			_, _, _, rid, err := legRequest(i, p)
			if err != nil {
				return "", err
			}
			if want, ok := byIndex[i]; ok && want != rid {
				return "", &paymentOutcomeUnknownError{Method: p.MethodID, RequestChanged: true}
			}
		}
	}
	// stayLocked keeps a locked sale as it is when a retry stops at a leg that
	// moved no money while another payment is still unknown: that one may have
	// charged the card, so nothing is returned or freed until it is asked again
	// and settled. nil: no such payment is open. notAsked: this very leg was
	// not asked either, so on a locked sale something is always open.
	stayLocked := func(method, requestID, what string, notAsked bool) error {
		if engine.TenderLock() != tenderSig {
			return nil
		}
		open := unknownNotAsked(engine.PendingTender().Unknown, asked)
		if len(open) == 0 && !notAsked {
			return nil
		}
		unknown, unknownID := method, requestID
		if len(open) > 0 {
			unknown, unknownID = open[0].MethodID, open[0].RequestID
		}
		engine.LockTender(tenderSig, pos.PendingTender{Captured: capturedLegs})
		ownCaptured = false
		logging.L().Warnf("tender: method %q %s on a retry, but a payment of this sale is still of unknown outcome and was not asked again: the sale stays locked (first: authorize_request_id %s)", method, what, unknownID)
		return &paymentOutcomeUnknownError{Method: unknown}
	}
	for i, p := range payments {
		payload, amount, payCurrency, requestID, err := legRequest(i, p)
		if err != nil {
			return "", err
		}
		asked[requestID] = true
		// ut-docs#6455: a tap entry's dispatch is bound by this gate and its
		// "approved" confirmed with the broker; tapConf is non-nil only once
		// core itself confirmed the payment.
		legEntry := legBase(requestID, p.MethodID, amount, payCurrency, p.ReaderRef)
		legEntry.TipMinor = authorizeTipMinor(p) // inside amount; a later status question repeats it
		engine.MarkTenderLegSent()               // ut-docs#8076: this leg may reach a provider or reader
		resp, dispatched, tapConf, err := authorizeLeg(withLegJournal(detached, journal.hook(legEntry)), d, lockedOn(engine, requestID), abandonedUnder, legEntry, payload)
		var tapStart *tapStartFailedError
		var tapCancelled *tapCancelledError
		var tapPending *pos.PaymentPendingError
		var journalErr *paymentJournalError
		if errors.As(err, &journalErr) {
			// ut-docs#6653: the till could not record this leg, so it was never
			// asked and nothing moved. On a first try the earlier legs are
			// returned and the request id is spent, like a decline; nothing is
			// locked. A sale that was locked already stays locked.
			if abandonedUnder() {
				why = "tender refused (the basket was abandoned during authorize)"
				return "", &tenderAbandonedError{}
			}
			if held := stayLocked(p.MethodID, requestID, "could not be recorded", true); held != nil {
				return "", held
			}
			stash := engine.SettleTender()
			capturedLegs = unionCaptured(capturedLegs, stash.Captured)
			warnUnknownLegs(unknownNotAsked(stash.Unknown, asked), "payment could not be recorded")
			why = "tender refused (the payment journal is unavailable)"
			return "", journalErr
		}
		if errors.As(err, &tapCancelled) {
			// ut-docs#6538: the cashier cancelled and core confirmed nothing was
			// charged. The sale stays open, nothing is locked, the request id is
			// spent (a new tap is a new attempt); not worded as a decline.
			journal.note(detached, legEntry, data.LegDeclined)
			if abandonedUnder() {
				why = "tender refused (the basket was abandoned during authorize)"
				return "", &tenderAbandonedError{}
			}
			if held := stayLocked(p.MethodID, requestID, "was cancelled", false); held != nil {
				return "", held
			}
			stash := engine.SettleTender()
			capturedLegs = unionCaptured(capturedLegs, stash.Captured)
			warnUnknownLegs(unknownNotAsked(stash.Unknown, asked), "tap payment cancelled")
			why = "tender refused (the tap payment was cancelled)"
			return "", tapCancelled
		}
		if errors.As(err, &tapStart) {
			journal.note(detached, legEntry, data.LegDeclined)
			if abandonedUnder() {
				why = "tender refused (the basket was abandoned during authorize)"
				return "", &tenderAbandonedError{}
			}
			if held := stayLocked(p.MethodID, requestID, "could not start", false); held != nil {
				return "", held
			}
			// Nothing was charged and nothing is locked: the earlier legs are
			// returned and the request id is spent, like a definitive decline.
			stash := engine.SettleTender()
			capturedLegs = unionCaptured(capturedLegs, stash.Captured)
			warnUnknownLegs(unknownNotAsked(stash.Unknown, asked), "tap payment could not start")
			why = "tender refused (a tap payment could not start)"
			return "", tapStart
		}
		if err != nil {
			// ut-docs#2278 review finding: paymentDeclinedError carries no
			// detail to the operator by design (a plugin-originated decline
			// reason must never leak verbatim, same policy as the refund
			// gate's blocked-error handling) -- but that means a genuine
			// ListPaymentEntries DB error (as opposed to an actual plugin
			// decline) would otherwise leave zero server-side trace, making
			// a till that refuses every sale undiagnosable. Log it here,
			// the one place this error is still available.
			log.Printf("tender declined for method %q (attempt %s): %v", p.MethodID, requestID, err)
			var exitErr *plugins.HandlerExitError
			isUnknown := errors.As(err, &exitErr) && exitErr.DeclineCode() == declineCodeOutcomeUnknown
			// ut-docs#6455: a tap payment the broker did not confirm is as
			// unknown as the plugin saying so: the card may have been charged.
			isTapPending := errors.As(err, &tapPending)
			isTapLeg := isTapPending
			if !isTapLeg {
				_, isTapLeg = tapEntry(detached, d, p.MethodID)
			}
			if isTapPending {
				isUnknown = true
			}
			// While locked on this tender, only a real plugin decline (a
			// plugin answer that is not outcome_unknown) settles the question.
			// A timeout, an unloaded plugin, a DB or permission error says
			// nothing about the money, so the lock and request id stay.
			var ended *paymentEndedError
			errors.As(err, &ended)
			if !isUnknown && authorizeOutcomeUnknown(err, engine.TenderLock() == tenderSig && !paymentVerdict(err)) {
				isUnknown = true
			}
			// ADR-0258: a missing provider key is fetched from the cloud in the
			// background for the NEXT attempt; this sale never waits for it.
			// Also while the sale stays locked: the next Pay needs a working key.
			if exitErr != nil {
				kickKeyPullOnDecline(exitErr.DeclineCode())
				noteHostCredentialDecline(ctx, d, p.MethodID, exitErr.DeclineCode())
			}
			if isUnknown {
				journal.note(detached, legEntry, data.LegUnknown)
			} else {
				journal.note(detached, legEntry, data.LegDeclined)
			}
			if abandonedUnder() {
				// The basket was abandoned while this leg was in flight: do
				// not re-lock or settle the basket that replaced it.
				if isUnknown {
					left := []pos.UnknownLeg{{MethodID: p.MethodID, Currency: payCurrency, RequestID: requestID, Amount: amount, Tap: isTapLeg}}
					warnUnknownLegs(left, "tender abandoned during authorize")
					listUnknownLegs(detached, d, left)
				}
				why = "tender refused (the basket was abandoned during authorize)"
				return "", &tenderAbandonedError{}
			}
			if isUnknown {
				// The card may have been charged. Earlier legs stay captured
				// and the attempt id is kept: the retry re-asks every leg with
				// the same request id, so providers dedupe and settle.
				engine.LockTender(tenderSig, pos.PendingTender{
					Captured: capturedLegs,
					Unknown:  []pos.UnknownLeg{{MethodID: p.MethodID, Currency: payCurrency, RequestID: requestID, Amount: amount, ReaderRowID: p.ReaderRowID, Tap: isTapLeg, TapReason: tapPendingReason(tapPending)}},
				})
				ownCaptured = false
				logging.L().Warnf("payment outcome UNKNOWN — method %q, amount %s, authorize_request_id %s: the card may have been charged; the till is locked on this tender until it is retried and settled — check the provider before taking another payment", p.MethodID, httpx.FormatMoneyCode(amount.Minor(), payCurrency), requestID)
				var noAnswer *statusNoAnswerError
				return "", &paymentOutcomeUnknownError{Method: p.MethodID, NoAnswer: errors.As(err, &noAnswer)}
			}
			// Review 2026-12-24: also after a refusal.
			if held := stayLocked(p.MethodID, requestID, "was refused", false); held != nil {
				return "", held
			}
			// A definitive decline: earlier approved legs are returned and the
			// request ids are spent (ut-docs#6602).
			stash := engine.SettleTender()
			// a leg captured on an earlier attempt and not re-asked this time
			capturedLegs = unionCaptured(capturedLegs, stash.Captured)
			warnUnknownLegs(unknownNotAsked(stash.Unknown, asked), "tender declined")
			if ended != nil {
				engine.RotateTenderAttemptIDIf(attemptID)
			}
			why = "tender refused (a later leg was declined)"
			return "", &paymentDeclinedError{
				Method: p.MethodID, Tap: isTapLeg && exitErr != nil,
				PinRequired: isTapLeg && exitErr != nil && exitErr.DeclineCode() == declineCodeTapPinRequired,
				MessageKey:  tenderDeclineKey(exitErr),
			}
		}
		// ut-docs#1779: an independent, per-leg backstop. MethodKeyOKC's own
		// doc comment claims "fail-closed by construction, no override
		// path", but that only holds as long as every OKC plugin polices
		// itself — a plugin that exits 0 (approved) with no `fiscal_device`
		// object, or an invalid one, would otherwise let the sale complete
		// with zero fiscal evidence. This MUST gate on THIS LEG's own
		// parsed response, never the sale-wide deviceEvidence accumulator
		// below — independent review (ut-docs#1779) confirmed a
		// laundering bypass empirically for both a non-OKC leg preceding
		// an empty OKC leg, and a second OKC leg in a split tender.
		// pickDeviceEvidence has since gained its own MethodID check
		// (ut-docs#1794), which independently closes the non-OKC-leg case,
		// but the second-OKC-leg case is untouched by that fix — first-wins
		// means a first OKC leg's valid receipt would still cover a second
		// OKC leg that returned none if this per-leg gate were removed.
		if _, legValid := fiscal.ParseDeviceEvidence(resp); p.MethodID == fiscal.MethodKeyOKC && !legValid {
			log.Printf("tender rejected: fiscal device %q approved sale with no receipt evidence (attempt %s) (ut-docs#1779 fail-closed)", p.MethodID, requestID)
			why = "tender refused (the fiscal device confirmed no receipt)"
			return "", &fiscalDeviceNoReceiptError{Method: p.MethodID}
		}
		// A fiscal-device plugin's approved answer carries what the device
		// printed (`fiscal_device`); persisted against the sale below, once
		// the sale row exists. Absent for every other plugin.
		deviceEvidence = pickDeviceEvidence(deviceEvidence, p.MethodID, resp)
		// A card-terminal plugin (e.g. a reader that prompts the customer
		// for a tip) can report the tip it actually captured back on its
		// authorize response. The reader charged the requested amount plus
		// that tip, so it lands in Amount as well as TipAmount — core's one
		// convention, the same as a tip the tender request carries itself
		// (ut-docs#2571; see applyPluginReportedTip). An absent/malformed/
		// negative field is ignored, leaving the request's own tip
		// (typically zero) in place.
		// captured is exactly the money this leg's plugin took: the amount
		// the authorize payload asked for (already net of change for the
		// fiscal-device leg, gross for every other method — whatever was
		// SENT), plus the tip the reader reports having added on top. It is
		// recorded here, at the moment of capture, rather than recomputed
		// later from the mutated PaymentInput (independent review, ADR-0136):
		// a non-device leg's authorize does not net out ChangeGiven, so
		// "Amount - ChangeGiven" would under-reverse such a leg by its change.
		captured := amount
		if tip, ok := pluginReportedTipAmount(resp); ok {
			if applyPluginReportedTip(&payments[i], tip) {
				captured = captured.Add(money.FromMinor(tip))
			} else {
				log.Printf("tender: ignoring reader-reported tip %d for method %q (attempt %s): a voucher leg or an amount overflow", tip, p.MethodID, requestID)
			}
		}
		// ut-docs#6438: the provider reference a later refund needs lives on
		// the payment row (trace_id), not in plugin storage. Never auth_code:
		// that is printed on the customer receipt.
		if ref, ok := pluginReportedTransactionRef(resp); ok {
			if old := payments[i].TraceID; old != "" && old != ref {
				log.Printf("tender: plugin transaction_ref replaces trace_id for method %q (attempt %s)", p.MethodID, requestID)
			}
			payments[i].TraceID = ref
		} else if len(resp) > 0 && strings.Contains(string(resp), `"transaction_ref"`) {
			log.Printf("tender: ignoring malformed transaction_ref from method %q (attempt %s)", p.MethodID, requestID)
		}
		// A plugin's own slip text, kept with the payment and printed under the
		// tender lines. Never logged: it may carry card-present detail.
		if slip, ok := pluginReportedReceiptText(resp); ok {
			payments[i].ReceiptText = slip
		}
		if tapConf != nil && tapConf.PIID != "" {
			// ut-docs#6455: the PaymentIntent core confirmed with the broker
			// is the leg's provider reference (a later refund is bound to it),
			// whatever the plugin reported.
			payments[i].TraceID = tapConf.PIID
		}
		if dispatched {
			legRequestIDs[i] = requestID
			capturedEntry := legEntry
			capturedEntry.AmountMinor = captured.Minor()
			capturedEntry.TipMinor = payments[i].TipAmount.Minor()
			capturedEntry.TransactionRef = payments[i].TraceID
			journal.captured(detached, capturedEntry)
			capturedLegs = append(capturedLegs, pos.CapturedLeg{MethodID: p.MethodID, Currency: legCurrency(payments[i], saleInput.Currency), RequestID: requestID, Amount: captured, TransactionRef: payments[i].TraceID, TipAmount: payments[i].TipAmount, ReaderRef: p.ReaderRef})
			if p.ReaderRef != "" {
				// ut-docs#6566: the provider reader id lands on the payment
				// row (payments.terminal_id) so a refund and the journal know
				// it later; set server-side from the registry, never from the
				// client. It is a device id, not card data or a secret.
				payments[i].TerminalID = p.ReaderRef
				touchReaderLastUsed(detached, d, p.ReaderRowID)
			}
		}
		if abandonedUnder() {
			why = "tender refused (the basket was abandoned during authorize)"
			return "", &tenderAbandonedError{}
		}
	}

	// All legs approved: settle the lock. A retry whose request ids changed
	// (changed reference/currency) leaves an earlier capture superseded:
	// reverse it, or it would stand beside the new one (ut-docs#6602).
	if abandonedUnder() {
		why = "tender refused (the basket was abandoned during authorize)"
		return "", &tenderAbandonedError{}
	}
	{
		stash := engine.SettleTender()
		if stale := minusCaptured(stash.Captured, capturedLegs); len(stale) > 0 {
			reversePaymentLegs(detached, d, stale, "tender retried (an earlier capture was superseded)")
		}
		warnUnknownLegs(unknownNotAsked(stash.Unknown, asked), "tender retried")
	}

	// ut-docs#6805 (mirrors refund_page.go recordCtx): once a leg's authorize
	// really reached a plugin and approved (or a tap the broker confirmed),
	// the recording runs detached. Cash / hookless legs moved nothing, so
	// until fiscal.sign.ask is dispatched a gone client still records nothing;
	// once a signer has been asked the recording detaches too (ut-docs#6910).
	recordCtx := ctx
	if len(capturedLegs) > 0 {
		recordCtx = detached
	}

	// Tip recipient default (ADR-0061 Decision 3), decided HERE — the one
	// choke point every tender surface (cashier and kiosk) goes through,
	// right where a plugin-reported tip also lands: an installed country
	// plugin's charge.policy.ask answer supplies the market default
	// (tip_default_recipient); with no answer, "employee" — the one default
	// every researched market agrees on. Only fills payments that carry no
	// explicit recipient; pos.CompleteSale re-validates and re-defaults at
	// persistence as the backstop.
	tipRecipient := pos.TipRecipientEmployee
	if policy, ok := engine.ChargePolicy(); ok && policy.TipDefaultRecipient == pos.TipRecipientBusiness {
		tipRecipient = pos.TipRecipientBusiness
	}
	for i := range payments {
		if payments[i].TipRecipient == "" {
			payments[i].TipRecipient = tipRecipient
		}
	}
	// Both call sites happen to pass a `payments` slice that shares
	// `saleInput.Payments`'s backing array, so the mutation above already
	// reaches CompleteSale by aliasing — but relying on that silently is
	// fragile (a caller passing a defensive copy would drop every
	// plugin-reported tip with no compile error and no test failure).
	// Make it explicit instead.
	saleInput.Payments = payments

	// ut-docs#7019: from here to CompleteSale the order is: mint the sale id,
	// abandon check, cross-till voucher reservations, the tender commit point,
	// and only THEN fiscal.sign.ask. Every refusal that can end a tender
	// without a sale row (abandon, a definitive voucher refusal, a commit
	// refusal) is decided before a signer may have signed, so after a
	// dispatched ask the tender has two outcomes: recorded, or refused on
	// cannot-sign (ADR-0136). A failing CompleteSale after the ask keeps the
	// signer's answer as a "signed, no sale" journal row (ut-docs#7021).
	//
	// The sale id must exist BEFORE the first voucher reservation (it is the
	// idempotency key, see below) and pos.CompleteSale honours a pre-set id.
	if saleInput.SaleID == "" {
		saleInput.SaleID = uuid.NewString()
	}
	if abandonedUnder() {
		why = "tender refused (the basket was abandoned during authorize)"
		return "", &tenderAbandonedError{}
	}

	// Cross-till voucher redemption (ut-docs#1668, made atomic by ADR-0084 /
	// ut-docs#1716): for every tracked voucher payment, RESERVE the
	// redemption on the PRIMARY before this till's own local
	// DebitVoucherForRedemption ever runs (inside pos.CompleteSale below) —
	// a voucher issued at another till has no local vouchers row here at
	// all, so without this the local debit would fail closed with
	// ErrVoucherNotFound even though the voucher is perfectly good
	// shop-wide. On a replica with a reachable primary, the primary's
	// answer is authoritative AND serializing: /redeem runs the guarded
	// debit on the primary's database, so two tills racing for one balance
	// commit one after the other and the second is refused cleanly. A
	// definitive refusal (void / insufficient balance) aborts the tender
	// right here, with NO sale row ever attempted and (ut-docs#7019) before
	// any fiscal signer is asked.
	//
	// The reservation IS a debit on the primary (this is what #1668's
	// read-only design deliberately avoided, and what ADR-0084 makes safe):
	//   - It is keyed on saleInput.SaleID, the SAME id this sale is
	//     persisted under and journals up with, so the primary's eventual
	//     journal replay (pos.CompleteSale, VoucherRedemptionRecorded)
	//     recognizes the debit it already holds and does not apply it
	//     again. The id is minted above, before the first reservation.
	//   - Every reservation made in THIS attempt is tracked, and released
	//     on the primary (releaseReservedVouchers → POST .../release) by the
	//     defer below on every exit that does not persist the sale: a later
	//     payment refused, a client gone or an abandon before the ask, a
	//     fiscal cannot-sign answer (ut-docs#7019), or pos.CompleteSale
	//     failing — synchronously, in this request, before any local sale
	//     row exists, so no journal entry can ever be produced for a
	//     released attempt. (A crash in the window between a successful
	//     reservation and the local commit is the accepted residual risk,
	//     ADR-0084 Decision 4.) "Reservation made" includes a MERELY
	//     POSSIBLE one — voucherRedeemWriteThrough's maybeReserved, a
	//     transport failure after the request went out, or a 200 whose body
	//     was lost — tracked exactly like a confirmed one, since release is
	//     a safe no-op on a voucher that was never actually reserved.
	//   - Two legs against the SAME voucher in one sale are refused up
	//     front (pos.DuplicateVoucherPaymentError, checked before any authorize
	//     so no money is taken — the idempotency key is
	//     one redemption per voucher per sale), BEFORE anything is
	//     reserved, so an invalid sale never round-trips to the primary.
	// Not a replica, or the primary unreachable / 404: this payment is left
	// exactly as it always was, going through the normal local validation
	// next (offline-first, unchanged).
	var reservedVoucherIDs []string
	vouchersOwned := true
	defer func() {
		if vouchersOwned && len(reservedVoucherIDs) > 0 {
			releaseReservedVouchers(detached, d, reservedVoucherIDs, saleInput.SaleID)
		}
	}()
	for i := range saleInput.Payments {
		if saleInput.Payments[i].VoucherID == "" {
			continue
		}
		preauth, maybeReserved, err := voucherRedeemWriteThrough(recordCtx, d, repo, saleInput.Payments[i].VoucherID, saleInput.Payments[i].Amount.Minor(), saleInput.SaleID)
		if err != nil {
			why = "tender refused (a voucher could not be reserved)"
			return "", err
		}
		saleInput.Payments[i].VoucherPreauthorized = preauth
		// A confirmed reservation (preauth) and a merely POSSIBLE one
		// (maybeReserved — the primary may have committed before its
		// response was lost, reserveVoucherOnPrimary's own doc comment)
		// are tracked the same way here: release is idempotent-safe on a
		// voucher that was never actually reserved, so over-releasing on a
		// later failure costs nothing, while skipping a possible
		// reservation would leave exactly the orphaned-debit-with-no-sale
		// class ADR-0084 exists to close.
		if preauth || maybeReserved {
			reservedVoucherIDs = append(reservedVoucherIDs, saleInput.Payments[i].VoucherID)
		}
	}

	if !engine.BeginTenderCommit(attemptID) {
		why = "tender refused (the basket was abandoned during authorize)"
		return "", &tenderAbandonedError{}
	}
	// ut-docs#6923: the commit span runs from here to the basket reset below;
	// no clear/park/open is admitted inside it (ut-docs#7019: that now
	// includes the fiscal ask). Released on every exit path.
	commitHeld := true
	endCommit := func() {
		if commitHeld {
			commitHeld = false
			engine.EndTenderCommit()
		}
	}
	defer endCommit()

	// fiscal.sign.ask (ADR-0044 Decision 1, ut-docs#675): the tender-phase
	// fiscal signing point fires HERE — after payment.<key>.authorize has
	// resolved (the payable total, including any reader-reported tip above,
	// is final) and before CompleteSale persists the sale. This ordering is
	// load-bearing: signing concurrently with an in-flight authorize could
	// produce an irreversible TSE record for a sale that is then declined
	// and never persisted. Orthogonal to the ADR-0048 hard gate at the top
	// of this function — the gate decides whether a sale may START; this
	// point signs (or declares) every sale that actually completes, and
	// fires regardless of the gate's decision. A backend-level failure
	// (unreachable, timeout, known-offline) never refuses the sale — it
	// lands on the proceed-and-declare surface below. A "cannot-sign"
	// answer is the one exception (ADR-0136): see right below.
	// ut-docs#6910: last cancellable point; nothing irreversible has happened
	// yet on a non-detached path. Once the ask is sent a signer may have
	// signed, so the recording is detached (ADR-0044 D1).
	if tenderBeforeFiscalSignHook != nil {
		tenderBeforeFiscalSignHook()
	}
	if err := recordCtx.Err(); err != nil {
		why = "tender refused (the client disconnected before fiscal signing)"
		return "", fmt.Errorf("tender refused: client disconnected before fiscal signing: %w", err)
	}
	// ut-docs#6653: the legs' settled rows are written inside the sale's own
	// transaction (a leg with no journal row is skipped there).
	saleInput.LegRequestIDs = saleInput.LegRequestIDs[:0:0]
	for _, id := range legRequestIDs {
		if id != "" {
			saleInput.LegRequestIDs = append(saleInput.LegRequestIDs, id)
		}
	}
	if err := checkBeforeSigning(recordCtx, d, saleInput); err != nil {
		why = "tender refused (the sale cannot be stored, nothing was signed)"
		return "", err
	}
	// No abandonedUnder() / attempt check after the ask, and none may be
	// added (ut-docs#7019): the commit point is held, so BeginAbandon refuses
	// and no cashier or kiosk clear/park/resume/landing can rotate the
	// attempt; a check here would bring back the signed-but-unrecorded tender
	// this order removes.
	signingWith, signingKnown := signingAccount(recordCtx, d) // before the ask: a changed account must not inherit this sale (ut-docs#8922)
	signRes := dispatchFiscalSignAsk(recordCtx, d, &saleInput, actorID, true)
	if signRes.Asked {
		recordCtx = detached // a signer may have signed: record it (ADR-0044 D1)
	}

	// ADR-0136 (ut-docs#3309): "cannot-sign" means THIS sale's own data
	// admits no correct Beleg — not an outage — so it is refused right here,
	// before CompleteSale: no sale row, no audit marker, the basket kept for
	// the cashier to fix or void. (ut-docs#7019: the voucher reservations
	// and the commit point were taken before the ask, so the defers above
	// release them.) The authorize loop above has already run (ADR-0044
	// Decision 1's ordering: a reader's tip is only final on its authorize
	// answer), so every leg it captured is reversed first. A reversal that
	// fails does not change the outcome — signing never happened, so nothing
	// may be journaled as a sale — it becomes a named Problems-ring item for
	// a human instead.
	if signRes.Outcome == fiscalSignCannotSign {
		why = "tender refused (fiscal signer answered cannot-sign)"
		// Nothing was signed: drop the asked row, or boot would report a false
		// "signed by the TSE" item (ut-docs#7021).
		closeFiscalSignJournal(detached, d, saleInput.SaleID)
		// The reversed authorizes are spent: the kept basket's next tender
		// must mint fresh idempotency keys, or a provider deduping on the
		// old key could replay an approval whose money was just returned.
		engine.RotateTenderAttemptIDIf(attemptID)
		log.Printf("tender refused: fiscal signer answered cannot-sign (%s) — %d captured leg(s) being reversed (ADR-0136)", signRes.Reason, len(capturedLegs))
		return "", &fiscalCannotSignError{}
	}

	// ut-docs#7021: nothing was asked (the till could not journal the ask), so
	// nothing is signed: refuse like cannot-sign, legs reversed by the defers.
	if signRes.Outcome == fiscalSignJournalFailed {
		why = "tender refused (fiscal sign journal unavailable)"
		engine.RotateTenderAttemptIDIf(attemptID)
		log.Printf("tender refused: fiscal sign journal unavailable (%s) — %d captured leg(s) being reversed (ut-docs#7021)", signRes.Reason, len(capturedLegs))
		return "", fmt.Errorf("tender refused: fiscal sign journal unavailable: %s", signRes.Reason)
	}

	// ADR-0241 point 5(a): the first sale of a new account exists only when it
	// came back signed. Cash is handed back, so no leg has to be reversed.
	if proving && !provesAccount(detached, d, signingWith, signingKnown, signRes) {
		why = "tender refused (the first sale of a new signing account was not signed)"
		if signRes.Outcome == fiscalSignNoOpinion {
			closeFiscalSignJournal(detached, d, saleInput.SaleID) // it said that it signed nothing
		} else {
			recordFiscalSignedNoSale(detached, d, saleInput, signRes, actorID, errFirstSaleNotSigned)
		}
		engine.RotateTenderAttemptIDIf(attemptID)
		return "", &fiscalNeverConfiguredError{first: firstSaleNotSigned}
	}

	saleID, err := pos.CompleteSale(recordCtx, d.Db, saleInput)
	if err != nil {
		// ut-docs#6602: no sale row; the deferred reversal sends the
		// captured card legs back, and the voucher defer releases the
		// reservations (ut-docs#7019). ut-docs#7021: a signer that was asked
		// may have signed; keep its answer as a "signed, no sale" record.
		recordFiscalSignedNoSale(detached, d, saleInput, signRes, actorID, err)
		return "", err
	}
	if signRes.Asked {
		closeFiscalSignJournal(detached, d, saleID)
	}
	ownCaptured = false
	vouchersOwned = false // the sale row owns the reservations now
	if tenderCommittedHook != nil {
		tenderCommittedHook(engine)
	}
	ctx = detached // ut-docs#6805: the sale is committed; nothing after this may be lost to a gone client, cash included

	// What the fiscal device printed for this sale (Turkey's ÖKC), if a
	// device plugin took the tender: persisted now that the sale row
	// exists; the first receipt ever recorded also marks the device as
	// confirmed (fiscal_device_hook.go). Best-effort, never unwinds.
	recordFiscalDeviceEvidence(ctx, d, repo, saleID, actorID, deviceEvidence)

	// A preauthorized cross-till redemption's LOCAL debit (ut-docs#1668) can
	// still go negative: EnsureVoucherLocalRow only fills a genuinely
	// missing local row — a till that already had ITS OWN, possibly-stale
	// local copy keeps it untouched, and the local force=true debit runs
	// against THAT number, not the fresher one the primary just confirmed.
	// Same shape as applyJournal's own post-replay check (sync_sales.go),
	// just a different, accurate reason — surfaced as a Problem rather than
	// silently going negative with nobody told.
	for _, p := range saleInput.Payments {
		if p.VoucherPreauthorized {
			warnIfVoucherOverdrawnReason(ctx, repo, saleInput, "cross-till redemption (sale "+saleID+")",
				"this till's own local voucher balance was stale relative to the primary's (ut-docs#1668)")
			break
		}
	}

	// ut-docs#6755: one audit row per own-terminal card leg (an honour record,
	// ADR-0205 §7). Best effort, never unwinds the sale; never the last4 or
	// the auth code themselves.
	for _, p := range externalLegs {
		touchReaderLastUsed(ctx, d, p.ReaderRowID)
		if auditErr := repo.InsertAudit(ctx, nil, actorID, "sale", saleID, "external_card_tender", map[string]any{
			"amount_minor":  p.Amount.Minor(),
			"reader_row_id": p.ReaderRowID,
			"has_auth_code": p.AuthCode != "",
			"has_last4":     p.MaskedPAN != "",
		}, time.Now().UTC().Format(time.RFC3339), ""); auditErr != nil {
			log.Printf("external card tender: audit for sale %s failed: %v", saleID, auditErr)
		}
	}

	// Every sale completed during an active TSE-override window gets its
	// own audit marker (entity sale, action unsigned_override) — a per-sale
	// flag distinct from the one-time fiscal_override/grant entry, so the
	// journal shows exactly which sales were taken unsigned (ADR-0048
	// Decision 3). Best-effort after the fact: the sale itself is already
	// committed, so a failed marker write is logged, never unwinds a sale.
	if gate.Decision == fiscal.AllowedWithOverride {
		if auditErr := repo.InsertAudit(ctx, nil, actorID, "sale", saleID, "unsigned_override", map[string]any{
			"override_actor":  gate.OverrideActor,
			"override_reason": gate.OverrideReason,
			"override_until":  gate.OverrideUntil.UTC().Format(time.RFC3339),
		}, time.Now().UTC().Format(time.RFC3339), ""); auditErr != nil {
			log.Printf("fiscal gate: unsigned_override audit marker for sale %s failed: %v", saleID, auditErr)
		}
	}

	// fiscal.sign.ask proceed-and-declare (ADR-0044/ADR-0041 Decision E):
	// the sale is already committed — a failed (or known-offline-skipped)
	// signing dispatch is now DECLARED, never unwound (a cannot-sign answer
	// never gets here: it was refused above, ADR-0136): journal marker,
	// receipt outage notice (derived from that marker by both render
	// paths), operator Problem. The declaration is permanent — signing is
	// never re-attempted for a completed sale (ADR-0056, ut-docs#839).
	// Best-effort, log-only on failure, exactly like the unsigned_override
	// block above.
	if gap, unsigned := unsignedGap(ctx, d, signRes); unsigned {
		declareUnsignedFiscalSale(ctx, repo, saleID, actorID, gap)
		if signRes.Outcome != fiscalSignCannotSign {
			noteFiscalSigningFailed(ctx, d)
		}
	}
	// ut-docs#585 (contract v1.1.0): an approved answer that carried the §6
	// KassenSichV evidence gets it persisted against the sale so both
	// receipt render paths can show it. Best-effort, log-only on failure,
	// exactly like the two declare blocks above — never unwind a committed
	// sale over bookkeeping. Evidence is only ever non-nil on approved; a
	// bare approval (or a pre-1.1.0 signer) is a no-op here.
	if signRes.Outcome == fiscalSignApproved {
		recordFiscalTSEEvidence(ctx, repo, saleID, actorID, signRes.Evidence)
		recordFiscalReceiptEvidence(ctx, repo, saleID, actorID, signRes.Receipt)
		if signingKnown {
			noteSignedSale(ctx, d, signingWith, saleID, actorID, signRes)
		}
	}

	// The sale is committed: the table it was served at is free again.
	// Captured BEFORE Reset (which clears it) and released unconditionally
	// — regardless of the fiscal-signing outcome above (a declared-unsigned
	// sale is still a completed sale) — ut-docs#1390. Always "" for the
	// kiosk engine (no table picker there), so a no-op on that path.
	tableToRelease := engine.TableID()
	engine.Reset()
	endCommit()
	releaseTableClaim(ctx, d, repo, tableToRelease)

	// Plugin-provided tender methods: publish each entry's trigger_event so
	// the owning plugin can react (charge a terminal, show a QR, …).
	if entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx); err == nil && len(entries) > 0 {
		byMethod := map[string]data.PaymentEntryRow{}
		for _, e := range entries {
			byMethod[e.EntryKey] = e
		}
		bus := plugins.SharedBus(d.Db)
		for i, p := range payments {
			if e, ok := byMethod[p.MethodID]; ok && e.TriggerEvent != "" {
				settle := map[string]any{
					"sale_id":   saleID,
					"method":    p.MethodID,
					"amount":    p.Amount.Minor(),
					"reference": p.Reference,
					"plugin_id": e.PluginID,
				}
				// ut-docs#6438: the leg's authorize id, and the reference core
				// now holds. A plugin seeing transaction_ref writes nothing.
				if i < len(legRequestIDs) && legRequestIDs[i] != "" {
					settle["authorize_request_id"] = legRequestIDs[i]
				}
				if p.TraceID != "" {
					settle["transaction_ref"] = p.TraceID
				}
				if p.ReaderRef != "" {
					settle["reader_id"] = p.ReaderRef
				}
				_, _ = bus.Publish(ctx, e.TriggerEvent, settle)
			}
		}
	}

	// Mirror the completed sale to external systems: publish sale.completed
	// on the plugin event bus so integration plugins (ERP/accounting
	// connectors — SAP, Dynamics/LS Central) can push it upstream. Best-
	// effort and NON-BLOCKING (offline-first): a slow or absent connector
	// never delays or fails the tender.
	publishSaleCompleted(ctx, d, saleID)

	// Mirror the resulting stock movements to external systems: one
	// stock.adjusted per line so inventory connectors can sync levels.
	// Best-effort and NON-BLOCKING, same as sale.completed.
	publishStockAdjustedForSale(ctx, d, saleInput)

	// load receipt_no from DB for printing (subtotal/tax/total re-read
	// separately by HTML-rendering callers, which need locale-aware funcs
	// this function doesn't have)
	receiptNo, _, _, _, _ := repo.SaleTotals(ctx, saleID)
	if receiptNo == "" {
		receiptNo = saleID
	}

	// ut-docs#4206: a paid pay-at-counter order adopts the tracking token
	// its held order carried, so the QR the customer scanned at the kiosk
	// now shows this sale's status. Best-effort after the commit, exactly
	// like the evidence writes above: a failure (e.g. the token is somehow
	// already another sale's) only costs the customer's link and is
	// logged — never unwinds or fails the tender. No token in the log: it
	// is the customer's capability.
	if trackingToken != "" {
		if _, terr := repo.AdoptOrderTrackingToken(ctx, receiptNo, trackingToken); terr != nil {
			logging.L().Warnf("order tracking: sale %s could not adopt its order's tracking token: %v", receiptNo, terr)
		}
	}
	carryOnlineOrderStage(ctx, d, resumedOrderID, receiptNo, actorID)
	// On a replica the sale must hold its token before the push below.
	mintReplicaTrackingToken(ctx, d, receiptNo, saleInput.SaleType, engine != d.Engine)

	// Stock ownership is primary-only (ut-docs#404, ADR-0036): on the
	// primary — the till that owns stock — any resulting negative level
	// surfaces as a Problem, unconditionally: even with the gate ON, two
	// basket lines for the same item with different modifier signatures
	// don't merge (ADR-0020) and are each checked against the SAME
	// pre-sale figure, so a combination that individually passes the gate
	// per line can still land the item negative. On a replica the local
	// figure is only a cache — the primary re-derives the shop-wide level
	// from the arriving journal and surfaces any negative there instead —
	// so the completed sale nudges the journal-push loop for one
	// immediate attempt so the primary hears about it in seconds, not at
	// the next 30s tick. Non-blocking, best-effort: the tender never waits
	// on either (ADR-0003).
	if d.SyncPrimaryURL(ctx) == "" {
		warnIfStockNegative(ctx, repo, saleInput, "sale "+receiptNo)
	}
	// On a main till this is the `stock` nudge to its linked tills
	// (ADR-0114 §2; the push kick is a no-op there) — never gated on
	// being a replica, or the main till's own sales reach the others only
	// at their 5-min floor.
	d.RequestSyncPush()

	// Silent receipt print (docs: receipt-printing.md) — fired async,
	// never blocks or fails the tender.
	printReceiptAsync(d, receiptNo, actorID, customerLocale)
	// Kitchen ticket to the separate kitchen printer, if one is
	// configured (docs: arch/restaurant-phone-orders.md) — also async
	// and best-effort; a no-op when no kitchen printer is set.
	printKitchenAsync(d, receiptNo, actorID, kitchenFilter)

	return saleID, nil
}

// markAgeRestrictedFromDB is the age-restricted-sales backstop
// (ut-docs#3340): it reads the CURRENT items.age_restricted flag for every
// item in the cashier's basket, flags any line the resolver didn't
// (Service.MarkAgeRestricted — e.g. a line resumed from a held sale saved
// before the item was flagged), and returns the restricted set for
// pos.UnresolvedAgeRestrictedLine. Local DB only — never the network.
func markAgeRestrictedFromDB(ctx context.Context, d *common.Deps, repo *data.POSRepo) (map[string]bool, error) {
	lines := d.Engine.Lines()
	ids := make([]string, 0, len(lines))
	for _, l := range lines {
		ids = append(ids, l.ItemID)
	}
	restricted, err := repo.AgeRestrictedItemIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(restricted) > 0 {
		d.Engine.MarkAgeRestricted(restricted)
	}
	return restricted, nil
}

// classifyTenderError maps a completeTender/CompleteSale failure (declined
// payment and the fiscal hard gate are handled separately as typed errors
// before this is ever consulted — see completeTender's callers) to the
// locale key for its cashier-facing toast. Everything CompleteSale can
// still fail with is a plain error, not a typed one (insufficient stock,
// an underpayment, a lines/DB failure), so this matches on the message
// text the same way the pre-#921 insufficient-stock branch already did.
// Anything the switch doesn't specifically recognize gets the generic
// fallback key — mirroring the self-order kiosk tender handler's own
// default (self_order_shop.go's "selforder.checkout.failed") — so a
// failure mode nobody has named yet still renders as a localized message,
// never raw Go error text (ut-docs#921).
func classifyTenderError(err error) string {
	var abandoned *tenderAbandonedError
	switch {
	case errors.As(err, &abandoned):
		// Captured legs are being sent back; a failed reversal is in Problems.
		return "pos.toast.tender_abandoned_check_provider"
	case strings.Contains(err.Error(), "insufficient stock"):
		return "pos.toast.insufficient_stock"
	case strings.Contains(err.Error(), "do not cover total"):
		return "pos.toast.payment_insufficient"
	case errors.Is(err, pos.ErrNonCashOvertender):
		return "pos.toast.noncash_overtender"
	// Tracked voucher redemption failures (ut-docs#1008): matched with
	// errors.Is against the exported sentinels, not by message substring
	// (review minor F9) — CompleteSale returns the repo's wrapped error
	// unstringified (db.WithTx and completeTender both pass it through), so
	// the sentinel survives to here and a rewording of the error text can
	// no longer silently break the classification.
	// ut-docs#4252 review m1: a top-up line the voucher can no longer take
	// (voided, single-purpose, over the ceiling while the line sat in the
	// basket). Matched FIRST: these errors also wrap the redemption
	// sentinels below, whose wording ("can't be redeemed", "use Redeem")
	// would send the cashier the wrong way — the fix is removing the line.
	case errors.Is(err, data.ErrVoucherTopUpRefused):
		return "pos.toast.voucher_top_up_failed"
	case errors.Is(err, data.ErrVoucherInsufficientBalance):
		return "pos.toast.voucher_insufficient"
	case errors.Is(err, data.ErrVoucherNotFound), errors.Is(err, data.ErrVoucherNotActive):
		return "pos.toast.voucher_invalid"
	// ut-docs#1037: a single-purpose voucher tendered as payment — the
	// double-tax guard's refusal gets its own wording, because the fix is
	// a different action (Redeem, in the same panel), not a different code.
	case errors.Is(err, data.ErrVoucherNotMultiPurpose):
		return "pos.toast.voucher_single_purpose_tender"
	case errors.Is(err, pos.ErrVoucherOvertender):
		return "pos.toast.voucher_overtender"
	// ut-docs#1832 / #4214: the gift voucher popup lets an operator type a
	// preprinted card's code by hand, so a code already in use (a typo, or
	// a card sold twice) is a real, everyday path now — it gets its own
	// wording instead of the generic "could not be completed".
	case errors.Is(err, data.ErrVoucherIDExists):
		return "pos.toast.voucher_code_exists"
	// ADR-0084/ut-docs#1716: both reuse the existing generic "this voucher
	// can't be redeemed as given" key rather than adding a new one. The
	// duplicate-leg case IS reachable from the Split tab since ut-docs#1832
	// (an operator can add two voucher payments with the same code); the
	// generic wording still fits — the voucher can't be redeemed as given
	// — and the amount-mismatch sentinel stays unreachable from this
	// repo's own client.
	case errors.Is(err, pos.ErrDuplicateVoucherPayment), errors.Is(err, data.ErrVoucherRedemptionAmountMismatch):
		return "pos.toast.voucher_invalid"
	default:
		return "pos.toast.tender_failed"
	}
}

// tenderToastKey is classifyTenderError for the person at the till: a sale
// refused for stock also says what to do about it (ut-docs#9076), which
// differs for a person who may change settings and one who may not.
func tenderToastKey(d *common.Deps, r *http.Request, err error) string {
	key := classifyTenderError(err)
	if key != "pos.toast.insufficient_stock" {
		return key
	}
	if canPerform(d, r, "settings") {
		return "pos.toast.insufficient_stock_settings"
	}
	return "pos.toast.insufficient_stock_ask"
}

// applyPluginReportedTip folds a tip a payment plugin reported on its
// authorize response into p (ut-docs#2571). Core has ONE convention for
// tips: payments.amount includes the tip and tip_amount is the breakdown
// (InsertPayment, data.EODTip, the per-method tax-band queries' `amount -
// change_given - tip_amount`, the receipt's "Card 4.20 / Tip 0.50"). A
// reader prompts for the tip on top of the amount it was asked to charge,
// so the money actually taken is Amount + tip: both fields grow by it. A
// tip the request already carried is inside Amount and was part of what
// the reader was asked to charge, so the reader's tip adds to it rather
// than replacing it. Refuses (returns false, p untouched) a tip that would
// overflow Amount — only a broken or hostile plugin reports one — and any
// tip on a tracked voucher leg: a voucher can't carry a tip (CompleteSale
// refuses one), and inflating its Amount first would reserve the wrong
// debit on the primary before that refusal.
func applyPluginReportedTip(p *pos.PaymentInput, tip int64) bool {
	if p.VoucherID != "" || tip < 0 || tip > math.MaxInt64-p.Amount.Minor() || tip > math.MaxInt64-p.TipAmount.Minor() {
		return false
	}
	p.Amount = p.Amount.Add(money.FromMinor(tip))
	p.TipAmount = p.TipAmount.Add(money.FromMinor(tip))
	return true
}

// pluginReportedTipAmount extracts an optional `tip_amount` (integer minor
// units, same convention as pos_api's own `tip` tender field) from a
// payment.<key>.authorize plugin's response — e.g. a card-terminal plugin
// that read back a customer-selected tip from the reader. ok is false (tip
// left as the request sent it) when resp is empty, unparseable, missing the
// field, or the field is negative — a plugin bug here must never invent or
// corrupt a tip, only ever report a real non-negative one.
func pluginReportedTipAmount(resp json.RawMessage) (amount int64, ok bool) {
	if len(resp) == 0 {
		return 0, false
	}
	var parsed struct {
		TipAmount *int64 `json:"tip_amount"`
	}
	if err := json.Unmarshal(resp, &parsed); err != nil || parsed.TipAmount == nil || *parsed.TipAmount < 0 {
		return 0, false
	}
	return *parsed.TipAmount, true
}

// maxReceiptTextChars caps a payment plugin's slip text (characters).
const maxReceiptTextChars = 4096

// authorizeTipMinor is the tip core passes on the authorize request: the
// tender's own tip (minor units), never negative and never above the leg's
// amount (which includes it); anything else is sent as 0.
func authorizeTipMinor(p pos.PaymentInput) int64 {
	tip := p.TipAmount.Minor()
	if tip < 0 || tip > p.Amount.Minor() {
		return 0
	}
	return tip
}

// pluginReportedReceiptText extracts an optional plain-text `receipt_text`
// from a payment.<key>.authorize approve answer: the provider's own slip. It
// is kept with the payment and printed under the tender lines. Control
// characters other than newline are stripped (a tab becomes a space, CRLF
// becomes LF), trailing blank lines are trimmed, and a value over
// maxReceiptTextChars characters is ignored whole (never cut mid-slip). ok is
// false when absent, not a string, empty or over the cap; the sale is
// unaffected. The text is never logged.
func pluginReportedReceiptText(resp json.RawMessage) (string, bool) {
	if len(resp) == 0 {
		return "", false
	}
	var parsed struct {
		Text *string `json:"receipt_text"`
	}
	if err := json.Unmarshal(resp, &parsed); err != nil || parsed.Text == nil {
		return "", false
	}
	if utf8.RuneCountInString(*parsed.Text) > maxReceiptTextChars {
		return "", false
	}
	var b strings.Builder
	for _, r := range *parsed.Text {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r == '\t':
			b.WriteByte(' ')
		case r == '\r':
		case r == utf8.RuneError || unicode.IsControl(r):
		default:
			b.WriteRune(r)
		}
	}
	lines := strings.Split(b.String(), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	out := strings.Join(lines, "\n")
	if strings.TrimSpace(out) == "" {
		return "", false
	}
	return out, true
}

// pluginReportedTransactionRef extracts an optional `transaction_ref` from a
// payment.<key>.authorize answer: the provider reference (its payment or
// transaction id) a later refund needs. Core keeps it in the payment
// row's trace_id (ut-docs#6438, ADR-0196) and returns it on .refund as
// original_payments. Accepted only if, trimmed, 1..128 bytes of printable
// ASCII (0x21..0x7E); anything else is ignored and the sale is unaffected.
func pluginReportedTransactionRef(resp json.RawMessage) (string, bool) {
	if len(resp) == 0 {
		return "", false
	}
	var parsed struct {
		Ref *string `json:"transaction_ref"`
	}
	if err := json.Unmarshal(resp, &parsed); err != nil || parsed.Ref == nil {
		return "", false
	}
	ref := strings.TrimSpace(*parsed.Ref)
	if ref == "" || len(ref) > 128 {
		return "", false
	}
	for i := 0; i < len(ref); i++ {
		if ref[i] < 0x21 || ref[i] > 0x7E {
			return "", false
		}
	}
	return ref, true
}

// resolveReceiptScanDestination is the ut-docs#1818 scan-routing decision:
// given a code the caller has already confirmed is a real receipt number,
// it returns EITHER a redirect path (the scan should land there) OR a
// locale toast key (the scan should stay on the sale screen and say so),
// never both.
//
// There is deliberately no "already refunded" branch: a refund never sets
// sales.status to "refunded" -- it inserts a separate sale_type='return'
// row (refund_page.go) -- so that state is unreachable from real data; an
// earlier draft of this function carried one anyway (review finding,
// ut-docs#1818).
func resolveReceiptScanDestination(ctx context.Context, d *common.Deps, repo *data.POSRepo, code string) (redirectPath, toastKey string) {
	detail, found, err := repo.GetSaleDetail(ctx, code)
	if err != nil || !found {
		// ReceiptExists just said yes; a read failure or a miss right after
		// is a genuine DB hiccup, not a business fact about this sale -- say
		// so honestly rather than claim "not completed" for a sale whose
		// status was never actually read. Still never a hard error response
		// (ADR-0003: a scan must never block on this).
		return "", "pos.toast.receipt_read_error"
	}
	if detail.SaleType != "sale" || detail.Status != "completed" {
		return "", "pos.toast.receipt_not_completed"
	}
	status, tracked := latestOrderStatusForReceipt(ctx, d, repo, code)
	if !tracked {
		// No kitchen-status tracking on this sale -- today's behaviour.
		return "/refund/" + url.PathEscape(code), ""
	}
	switch status {
	case pos.OrderStatusCancelled:
		return "", "pos.toast.receipt_order_cancelled"
	case pos.OrderStatusCollected:
		return "/refund/" + url.PathEscape(code), ""
	default: // new, preparing, ready
		return "/orders/" + url.PathEscape(code), ""
	}
}

// tenderVoucherIssue is one voucher sold in a /api/pos/tender sale
// (ut-docs#1008): each becomes a 0% liability (vouchers +
// voucher_transactions rows), excluded from article revenue and VAT bands,
// included in the amount the customer owes. Code is the optional
// voucher number (generated by CompleteSale when empty); HolderLabel an
// optional free-text holder name. Purpose / VATRateBP (ut-docs#1037): "" or
// "multi_purpose" is the 0% liability; "single_purpose" is taxed at issue at
// vat_rate_bp (0..10000) and never becomes a liability. TopUp (ut-docs#4252)
// adds Amount to the EXISTING voucher Code instead: Code is then required,
// and the purpose must be multi with no rate.
type tenderVoucherIssue struct {
	Amount      int64  `json:"amount"`
	Code        string `json:"code,omitempty"`
	HolderLabel string `json:"holder_label,omitempty"`
	Purpose     string `json:"purpose,omitempty"`
	VATRateBP   int    `json:"vat_rate_bp,omitempty"`
	TopUp       bool   `json:"top_up,omitempty"`
}

func registerPOSAPI(mux *http.ServeMux, d *common.Deps) {
	wireAbandonedTenderReversal(d)
	registerCashGiven(mux, d) // ut-docs#8465: the Pay tab's Cash given step
	repo := data.NewPOSRepo(d.Db)
	scan := func(w http.ResponseWriter, r *http.Request) {
		in := struct {
			Code       string  `json:"code"`
			Qty        float64 `json:"qty"`
			CustomerID string  `json:"customerId,omitempty"`
			// Src is "tile" when a sale-screen tile posted this scan
			// (buttons.html's product-tile), see the item-not-found
			// fall-through at the end of this handler (ut-docs#2525).
			Src string `json:"src,omitempty"`
			// Kind (ut-docs#4344) is the kind the cashier picked on the
			// "this code is more than one thing" chooser: only that kind is
			// acted on. Empty = look the code up as every kind.
			Kind string `json:"kind,omitempty"`
			// StaffID / StaffSkip (ut-docs#7941): the staff member the
			// "who did it?" popup picked for this add, or the popup's Skip.
			StaffID   string `json:"staffId,omitempty"`
			StaffSkip bool   `json:"staffSkip,omitempty"`
		}{Qty: 1}

		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			_ = json.NewDecoder(r.Body).Decode(&in)
		} else {
			_ = r.ParseForm()
			in.Code = r.Form.Get("code")
			in.CustomerID = r.Form.Get("customerId")
			in.Src = r.Form.Get("src")
			in.Kind = r.Form.Get("kind")
			in.StaffID = strings.TrimSpace(r.Form.Get("staff_id"))
			in.StaffSkip = r.Form.Get("staff_skip") == "1"
			// ut-docs#9013: own digits too. A quantity that was typed and
			// cannot be read is refused, never replaced by the default 1.
			if q := r.Form.Get("qty"); q != "" {
				v, err := numtext.ParseQuantity(q)
				if err != nil || v <= 0 {
					http.Error(w, "invalid qty", http.StatusBadRequest)
					return
				}
				in.Qty = v
			}
		}
		code := strings.TrimSpace(in.Code)
		if in.Qty > 0 {
			if rQty, err := strconv.ParseFloat(fmt.Sprintf("%v", in.Qty), 64); err == nil {
				in.Qty = rQty
			}
		} else {
			in.Qty = 1
		}

		locale := httpx.ResolveLocale(w, r)
		funcs := httpx.FuncsFor(locale)
		basketView, _ := ui.NewBasketView(funcs)
		render := func(b *pos.Basket) {
			_ = basketView.Render(w, b)
		}

		// ut-docs#6909/#6919: a line added while a tender runs is saved by
		// neither the sale (lines were read before the authorize) nor kept
		// past its Reset. Refuse it visibly; the basket is unchanged. The
		// admission is atomic (BeginBasketEdit), so a tender that starts
		// after it waits for this scan to finish.
		if !d.Engine.BeginBasketEdit() {
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.tender.scan_refused")
			b.ToastLevel = "error"
			render(&b)
			return
		}
		if tillRestartRefusesEdit(d) { // ut-docs#8118: the scan would be lost by the restart
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.basket.till_restarting")
			b.ToastLevel = "error"
			render(&b)
			return
		}
		defer d.Engine.EndBasketEdit()

		if cid := strings.TrimSpace(in.CustomerID); cid != "" {
			d.Engine.SetCustomerID(cid)
		}

		if code == "" {
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.toast.scan_prompt")
			b.ToastLevel = "info"
			render(&b)
			return
		}

		// ut-docs#2227: a code that resolves to a PARENT item (VariantID
		// == "") with at least one sellable variant must never add at the
		// parent's base price on this endpoint — the suggestion strip and
		// manual code entry both post here, and neither goes through the
		// tile's own picker. Checked read-only, BEFORE the HasScanCache/
		// HasLine fast path below (review finding F1): that fast path adds
		// directly via ScanQtyWithResult with no variant awareness at all,
		// and a held sale resumed from before this fix can already carry a
		// parent-priced line/scan-cache entry for this exact code, which
		// would let a repeat scan slip past a guard placed any later.
		// ResolveBase's exact-match tiers return ok=false for a customer/
		// voucher/promo code; a name-substring fallback tier exists too and
		// could theoretically catch one, but that fallback is already
		// shadowed for every code this handler treats as a promo/receipt
		// candidate (see the item-resolution fast path below), so this is a
		// no-op in practice for every other branch. A scanned VARIANT's own
		// barcode carries VariantID != "" and is unaffected (ut-docs#744) —
		// unchanged, no extra prompt. An empty ItemID can't own a catalog
		// variant (item_variants is keyed by item_id) — real resolution
		// always sets it (ui.PriceResolverAdapter resolves through a real
		// catalog row), so that part only ever short-circuits a resolver
		// that doesn't model items at all.
		//
		// review finding, BLOCKER 1: a weight/price-embedded scale label
		// (QtyFromCode, ADR-0059 §3) must never be redirected here. The
		// picker always resolves the CHOSEN VARIANT's own plain code
		// (resolveAndValidateModifiers), which carries no decoded qty/price
		// at all — routing a scale-label scan through it silently replaces
		// the label's decoded weight with the submitted form qty (reproduced:
		// a 1.234kg cheese label re-priced as qty=1 once redirected). A
		// scale-label item choosing between variants has no correct answer
		// this diff can give it, so it stays exactly as before this fix
		// (added directly, unaffected) rather than silently mis-costing it.
		// ut-docs#2244: HasNoSellableVariants skips the ItemVariantsFor round
		// trip on a repeat scan of a code this guard already checked and
		// found variant-free this session — see its doc comment for why
		// that can never resurrect #2227 review finding F1 (it is only ever
		// populated by this same guard running live, never by a restored
		// snapshot, and is cleared with scanCache on every reset/restore).
		// ut-docs#4344: look the code up as every kind at once. One answer
		// acts exactly as before; two or more show the chooser in the basket
		// and nothing is added, applied or offered until the cashier picks
		// (the pick re-posts with kind=). A tile, a suggestion chip, the
		// identify pick and the gift-voucher popup's own submit (gv=1)
		// always mean the item. No answer at all falls through unchanged:
		// typed entry may still find an item by name, everything else says
		// not found. An ambiguous code asks every time, even when it is
		// already in the basket -- a remembered pick would be invisible
		// state, and a silent wrong pick is the bug this removes.
		kind := in.Kind
		if !isScanKind(kind) {
			kind = ""
		}
		if kind == "" && (in.Src == "tile" || r.Form.Get("gv") == "1") {
			kind = scanKindItem
		}
		var resolvedVoucher *data.Voucher
		var resolvedItem *pos.BasketLine
		// askedPrimary: resolveScanAnswers already ran (and, for a GS- code
		// nothing local answered, already asked the main till), so the
		// voucher branch below must not ask a second time.
		askedPrimary := kind == ""
		if kind == "" {
			answers := resolveScanAnswers(r.Context(), d, repo, locale, code)
			switch len(answers.choices) {
			case 0:
			case 1:
				kind = answers.choices[0].Kind
				resolvedVoucher = answers.voucher
				resolvedItem = answers.item
			default:
				b := d.Engine.Basket()
				b.ScanChoices = answers.choices
				b.ScanChoiceCode = code
				b.ScanChoiceQty = in.Qty
				b.ScanChoiceSrc = in.Src
				render(&b)
				return
			}
		}
		wants := func(k string) bool { return kind == "" || kind == k }

		// The item is resolved once: by resolveScanAnswers when it ran (an
		// exact match, so the device-scan rule below already holds), else
		// here. Not at all when another kind was picked or answered.
		var base pos.BasketLine
		var baseOK bool
		deviceScan := isDeviceScanSource(in.Src)
		switch {
		case !wants(scanKindItem):
		case resolvedItem != nil:
			base, baseOK = *resolvedItem, true
		default:
			base, baseOK = d.Engine.ResolveBase(code)
			// ut-docs#4342: a scanner or camera read is a code, never a
			// search term — it may only resolve to an item by exact code. A
			// partial read ("9" from a Bluetooth scanner's dropped
			// keystrokes) used to ring up whichever item's NAME contained
			// it, and an item named after a voucher number shadowed the
			// voucher. Typed entry (no src) keeps the name search.
			// Re-resolved only on a hit, so a miss costs nothing extra.
			if deviceScan && baseOK {
				base, baseOK = d.Engine.ResolveExact(code)
			}
		}
		itemAllowed := (!deviceScan || baseOK) && wants(scanKindItem)
		// ut-docs#4214: a gift_voucher item never adds goods — whether it was
		// tapped, typed or scanned, it opens the Gift voucher popup (and the
		// popup's own submit lands here too, with gv=1). Checked before the
		// variant guard and the scan-cache fast path below: the engine
		// refuses such an item as goods anyway (pos.scanQty), so nothing
		// past this point could add it.
		if baseOK && base.IsGiftVoucherItem() {
			handleGiftVoucherScan(w, r, d, repo, locale, code, in.Src, base, render)
			return
		}
		if baseOK && base.VariantID == "" && base.ItemID != "" && !base.QtyFromCode && !d.Engine.HasNoSellableVariants(base.ItemID) {
			// ut-docs#2228: this guard renders the SAME picker markup
			// (renderModifierPicker below) that GET /ui/pos/modifiers does,
			// so it needs the same price_history-aware fix — ItemVariantsFor
			// would show the suggestion-strip/manual-code-entry cashier the
			// variant's stale configured price instead of what the basket
			// actually charges (independent review, blocker 1).
			variants, err := data.NewCatalogRepo(d.Db).ItemVariantsForSale(r.Context(), base.ItemID)
			if err != nil {
				// Fail closed (ut-docs#2227 design note item 4): unlike
				// internal/ui/buttons.go's #2209 fallback (a whole grid
				// still needs to render), this query is scoped to the one
				// code being scanned, so failing closed blocks one add
				// with a retryable toast rather than risking a parent-price
				// add if the query is a transient error. Deliberately NOT
				// memoized as "no sellable variants" — a transient error
				// must stay retryable, not get cached as a false negative.
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "modifiers.variant_unavailable")
				b.ToastLevel = "error"
				render(&b)
				return
			}
			if sellable := sellableVariants(variants); len(sellable) > 0 {
				if _, viaPlugin := scanRefFrom(r.Context()); viaPlugin {
					// A plugin's line cannot open the variant picker: it
					// names one SKU and the operator picks nothing here.
					b := d.Engine.Basket()
					b.ToastMessage = httpx.T(locale, "pos.toast.plugin_line_needs_choice")
					b.ToastLevel = "error"
					render(&b)
					return
				}
				groups, err := data.NewModifierRepo(d.Db).ResolveGroupsForItem(r.Context(), base.ItemID)
				if err != nil {
					// Same fail-closed reasoning as above — checked BEFORE
					// any header is set (review finding, non-blocker 5): a
					// query error here must not leave a 500 that still
					// carries HX-Retarget/HX-Reswap/HX-Trigger-After-Swap.
					b := d.Engine.Basket()
					b.ToastMessage = httpx.T(locale, "modifiers.variant_unavailable")
					b.ToastLevel = "error"
					render(&b)
					return
				}
				w.Header().Set("HX-Retarget", "#modifier-modal")
				w.Header().Set("HX-Reswap", "innerHTML")
				w.Header().Set("HX-Trigger-After-Swap", "open-modifier-modal")
				renderModifierPicker(w, r, base.ItemID, code, base.Name, in.Qty, groups, variants)
				return
			}
			d.Engine.MarkNoSellableVariants(base.ItemID)
		}

		// ut-docs#7206: a plugin overlay pick adds its own NEW line, stamped
		// with its ref and never merged (pos.ScanRefLine), through the very
		// same scan rules; every other scan adds as ever.
		refIntent, hasRef := scanRefFrom(r.Context())

		// ut-docs#7941: "who did it?". When the shop or the item asks and no
		// staff member was chosen yet, show the picker instead of adding; the
		// pick (or Skip) re-posts this same add. A plugin-added line, a
		// scale-label line and a roster-less shop never ask, and a failed
		// lookup fails OPEN: a sale is never blocked by this.
		var lineStaff pos.LineStaff
		if !hasRef && itemAllowed && baseOK && !base.QtyFromCode {
			var asked bool
			lineStaff, asked = resolveLineStaff(r.Context(), d, base, in.StaffID, in.StaffSkip)
			if asked {
				if staff, err := data.NewStaffRepo(d.Db).List(r.Context(), true); err == nil && len(staff) > 0 {
					w.Header().Set("HX-Retarget", "#modifier-modal")
					w.Header().Set("HX-Reswap", "innerHTML")
					w.Header().Set("HX-Trigger-After-Swap", "open-modifier-modal")
					httpx.RenderPartial("ui/partials/staff_picker.html", map[string]any{
						"ItemName": base.Name, "Code": code, "Qty": in.Qty, "Src": in.Src, "Kind": in.Kind, "Staff": staff,
					})(w, r)
					return
				}
			}
		}
		addItem := func() (*pos.Basket, bool) {
			if hasRef {
				return d.Engine.ScanRefLine(code, in.Qty, refIntent.PluginID, refIntent.Ref)
			}
			if lineStaff.ID != "" {
				b, found, _ := d.Engine.ScanQtyStaff(code, in.Qty, lineStaff)
				return b, found
			}
			b, found, _ := d.Engine.ScanQtyWithResult(code, in.Qty)
			return b, found
		}
		if itemAllowed && (d.Engine.HasScanCache(code) || d.Engine.HasLine(code)) {
			b, _ := addItem()
			render(b)
			return
		}

		// If the scan is a customer barcode, attach and return current basket.
		// kind=customer still needs a customer code: LookupCustomer also
		// matches a phone number, which a scan never attached (ut-docs#4344).
		if (kind == scanKindCustomer || kind == "") && looksLikeCustomerCode(code) {
			if custID, custName, ok := repo.LookupCustomer(r.Context(), code); ok {
				d.Engine.SetCustomer(custID, custName)
				b := d.Engine.Basket()
				b.ToastMessage = fmt.Sprintf(httpx.T(locale, "pos.toast.customer_linked"), custName)
				b.ToastLevel = "success"
				render(&b)
				return
			}
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.toast.customer_not_found")
			b.ToastLevel = "error"
			render(&b)
			return
		}

		// If the scan is a Gutschein (voucher) barcode, resolve it and offer
		// its balance as tender -- no separate "voucher mode" (ut-docs#1833).
		// Checked here, before item resolution, so looksLikeVoucherCode's
		// "GS-" match is tried before any product/promo/refund path gets a
		// chance at the code (see its doc comment for why this ordering can
		// never collide with a real product or customer scan). All three
		// outcomes below return directly -- none of them may fall through to
		// the item/promo/refund branches further down.
		offerVoucher := func(v data.Voucher, found bool) {
			switch {
			case found && v.Purpose == data.VoucherPurposeSingle:
				// ut-docs#1037: a single-purpose voucher is never tender
				// (its VAT was declared at issue — the double-tax guard in
				// data.DebitVoucherForRedemption would refuse it at
				// checkout anyway), so it is not offered as a pay-grid
				// option; the toast points the cashier at the Split tab's
				// Check balance → Redeem hand-over instead.
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "pos.toast.voucher_single_purpose_tender")
				b.ToastLevel = "error"
				render(&b)
			case found && v.Status == "active" && v.BalanceMinor > 0:
				// Stash the pending voucher on the engine (internal/pos)
				// so the sale screen can offer its balance as a pay-grid
				// tender option -- cleared on sale completion/reset the
				// same way CustomerID is (pos.Service.resetLocked).
				d.Engine.SetPendingVoucher(v.ID, money.FromMinor(v.BalanceMinor))
				b := d.Engine.Basket()
				b.ToastMessage = fmt.Sprintf(httpx.T(locale, "pos.toast.voucher_scan_found"), v.ID, httpx.FormatMoney(v.BalanceMinor, locale))
				b.ToastLevel = "success"
				render(&b)
			case found:
				// A real voucher, but zero balance or not 'active' (already
				// redeemed, or voided) -- a distinct toast from both the
				// success and not-found cases, never a silent no-op.
				b := d.Engine.Basket()
				b.ToastMessage = fmt.Sprintf(httpx.T(locale, "pos.toast.voucher_scan_unusable"), v.ID)
				b.ToastLevel = "error"
				render(&b)
			default:
				// Neither the local DB nor (when this till is a replica) the
				// primary knows this id.
				b := d.Engine.Basket()
				b.ToastMessage = fmt.Sprintf(httpx.T(locale, "pos.toast.voucher_scan_not_found"), code)
				b.ToastLevel = "error"
				render(&b)
			}
		}
		if resolvedVoucher != nil {
			offerVoucher(*resolvedVoucher, true)
			return
		}
		if wants(scanKindVoucher) && looksLikeVoucherCode(code) {
			// Same two-step resolution GET /api/vouchers/{id} uses
			// (voucher_api.go): a local read first, then the cross-till
			// primary fallback (voucher_sync_proxy.go, ut-docs#1668) on a
			// genuine local miss -- offline-first and satellite-till-safe
			// for free, no new network path introduced here.
			v, err := repo.GetVoucherBalance(r.Context(), nil, code)
			found := err == nil
			if !found && !askedPrimary && errors.Is(err, data.ErrVoucherNotFound) {
				if primaryV, ok := fetchVoucherFromPrimary(r.Context(), d, voucherProxyClient, code); ok {
					v, found = primaryV, true
				}
			}
			offerVoucher(v, found)
			return
		}

		// Fast path: resolve item before any DB lookups to keep scan latency low.
		if itemAllowed {
			if b, found := addItem(); found {
				render(b)
				return
			}
		}

		// ut-docs#4214: a voucher number without the "GS-" prefix — a
		// pre-printed card, or the 13-digit number the till generates for a
		// gift voucher item — is offered as payment the same way, once no
		// item answers to the code. Local vouchers only: an item miss is
		// the common case for an unknown code, so it must not wait on the
		// main till (a GS- code still gets that fallback above).
		if wants(scanKindVoucher) {
			if v, err := repo.GetVoucherBalance(r.Context(), nil, code); err == nil {
				offerVoucher(v, true)
				return
			}
		}

		// Promo/discount codes checked only if item resolution fails.
		customerID := d.Engine.CustomerID()
		if promoType, value, ok := repo.FindActivePromo(r.Context(), customerID, code); ok && wants(scanKindPromo) {
			if promoType == "percent" {
				d.Engine.SetDiscountPercent(value)
			} else {
				d.Engine.SetDiscount(money.FromMinor(value))
			}
			b := d.Engine.Basket()
			b.ToastMessage = fmt.Sprintf(httpx.T(locale, "pos.toast.promo_applied"), code)
			b.ToastLevel = "success"
			render(&b)
			return
		}

		// Scan-to-refund / scan-to-collect (ut-docs#1818): a printed receipt
		// carries its number as a barcode. Where the scan now lands depends
		// on the order's own lifecycle status (internal/pos.OrderStatus*):
		// an uncollected tracked order goes to its own order view with a
		// one-tap Collect action; a collected or never-tracked completed
		// sale goes straight to refund exactly as before; anything else (a
		// cancelled order or a sale that never completed) says so plainly
		// instead of silently bouncing through /journal the way landing on
		// /refund for one of those would. See latestOrderStatusForReceipt
		// (order_status.go) for why this DOES need a primary-proxy call on
		// a replica, unlike voucher lookup's own local-only read.
		if exists, _ := repo.ReceiptExists(r.Context(), code); exists && wants(scanKindReceipt) {
			if redirectPath, toastKey := resolveReceiptScanDestination(r.Context(), d, repo, code); redirectPath != "" {
				w.Header().Set("HX-Redirect", redirectPath)
				w.WriteHeader(http.StatusOK)
			} else {
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, toastKey)
				// receipt_read_error is a genuine DB-read failure, same
				// severity as this handler's other miss-path toasts below;
				// the other two are plain status facts about a real,
				// successfully-read sale, not failures.
				if toastKey == "pos.toast.receipt_read_error" {
					b.ToastLevel = "error"
				} else {
					b.ToastLevel = "info"
				}
				render(&b)
			}
			return
		}

		b := d.Engine.Basket()
		if in.Src == "tile" {
			// ut-docs#2525: a tile is a snapshot of the catalog from when
			// the grid last rendered. A tile code that no longer resolves
			// means the catalog changed elsewhere while this screen stayed
			// open (another tab or device, a my. push, a main-till sync), so
			// every retry would fail the same way. Say so, and re-fetch the
			// grid via the same buttons-changed trigger its hx-trigger
			// already listens for.
			w.Header().Set("HX-Trigger", "buttons-changed")
			b.ToastMessage = httpx.T(locale, "pos.toast.tile_stale_refreshed")
			b.ToastLevel = "info"
			render(&b)
			return
		}
		b.ToastMessage = httpx.T(locale, "pos.toast.item_not_found")
		b.ToastLevel = "error"
		render(&b)
	}
	mux.HandleFunc("/api/pos/scan", scan)
	// The camera-identify seam's pick adds the line through this very
	// handler (ADR-0121 R2a, ut-docs#4006).
	mux.HandleFunc("POST /api/pos/identify/plugin/pick", func(w http.ResponseWriter, r *http.Request) {
		servePluginIdentifyPick(w, r, d, scan)
	})
	// A sell-screen overlay view's basket suggestion (ADR-0121 amendment
	// 2026-11-28, ut-docs#7206).
	mux.HandleFunc("POST /api/pos/plugin-view/pick", func(w http.ResponseWriter, r *http.Request) {
		servePluginViewPick(w, r, d, scan)
	})

	// Remove a line. Prefers the line-specific key (ADR-0020 — safe once an
	// item can have multiple modifier-distinct lines sharing one SKU);
	// falls back to the legacy SKU/code param for any caller that predates
	// LineKey.
	//
	// ut-docs#1465 (G41, structured void/comp/waste): removing a line whose
	// EXTENDED value (quantity × unit price) is non-zero now requires a
	// `reason` (void|comp|waste) and goes through checkOrElevate("void_comp_
	// waste") -- the exact pos_api.go/buttons_api.go pattern every other
	// checkOrElevate site already uses. A zero/free promotional line skips
	// this gate entirely and removes exactly as before: there's no loss to
	// categorize. This is deliberately PRE-tender only -- a completed sale's
	// return/void is refund_page.go's own G27 flow, untouched here.
	mux.HandleFunc("/api/pos/remove", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		key := strings.TrimSpace(r.Form.Get("key"))
		code := strings.TrimSpace(r.Form.Get("code"))
		if key == "" && code == "" {
			http.Error(w, "key or code required", http.StatusBadRequest)
			return
		}
		locale := httpx.ResolveLocale(w, r)

		// Snapshot the line(s) this request would remove BEFORE removing
		// them -- Remove(code) can match more than one line sharing a SKU
		// (NoMerge price-embedded labels), RemoveLine(key) always exactly
		// one. Needed for both the extended-value gate below and the
		// shrinkage event(s)/audit row this handler now writes on removal.
		var matched []pos.BasketLine
		for _, l := range d.Engine.Basket().Lines {
			if (key != "" && l.LineKey == key) || (key == "" && code != "" && l.SKU == code) {
				matched = append(matched, l)
			}
		}
		var extended money.Money
		for _, l := range matched {
			if l.GiftVoucher != nil {
				// ut-docs#4214: removing a gift voucher line just drops a
				// voucher that was never issued — nothing left the shop, so
				// no void/comp/waste reason and no shrinkage row.
				continue
			}
			extended = extended.Add(l.PriceCents.MulQty(l.Qty))
		}

		if !extended.IsZero() {
			reason := r.Form.Get("reason")
			if !pos.ValidShrinkageReason(reason) {
				http.Error(w, httpx.T(locale, "shrinkage.error.invalid_reason"), http.StatusBadRequest)
				return
			}
			hidden := []elevationHiddenField{{Name: "reason", Value: reason}}
			if key != "" {
				hidden = append(hidden, elevationHiddenField{Name: "key", Value: key})
			} else {
				hidden = append(hidden, elevationHiddenField{Name: "code", Value: code})
			}
			// ut-docs#7085: bind the reason, the target and a snapshot of every
			// priced line this removal drops, so the PIN cannot be reused for
			// another line, another reason or a line that has since changed.
			var snap []string
			for _, l := range matched {
				if l.GiftVoucher != nil {
					continue
				}
				snap = append(snap, l.LineKey+"|"+l.SKU+"|"+strconv.FormatFloat(l.Qty, 'f', -1, 64)+"|"+
					strconv.FormatInt(l.PriceCents.Minor(), 10))
			}
			snap = append(snap, strconv.FormatInt(extended.Minor(), 10))
			elev, tok := checkOrElevateBound(d, r, approvalBinding("/api/pos/remove", getSessionUserID(r),
				[]string{"void_comp_waste"}, hidden, snap...), "void_comp_waste")
			if elev.Outcome == needsElevation {
				hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
				renderElevationPrompt(w, r, "/api/pos/remove", "#shrinkage-hint",
					fmt.Sprintf(httpx.T(locale, "elevation.summary.void_comp_waste"), httpx.T(locale, "shrinkage.reason."+reason)),
					hidden, elev)
				return
			}

			now := time.Now().UTC().Format(time.RFC3339)
			registerID := tillRegisterIDBestEffort(r.Context(), d)
			auditEntityID := key
			if auditEntityID == "" {
				auditEntityID = code
			}
			for _, l := range matched {
				if l.GiftVoucher != nil {
					continue
				}
				lineExtended := l.PriceCents.MulQty(l.Qty)
				// A removal is final for a line instance, so its event id is
				// derived from the LineKey: a double tap whose twin request also
				// snapshotted the line is a no-op, not a second stock movement.
				if err := recordShrinkageRemoval(r.Context(), d, repo, "remove:"+l.LineKey, reason, l.ItemID, l.VariantID, l.Name, l.SKU, l.Qty,
					l.PriceCents, lineExtended, elev.ActorID, elev.ApproverID, l.OrderType, registerID, now); err != nil {
					logging.L().Errorf("insert shrinkage event: %v", err)
				}
			}
			if elev.Outcome == elevated {
				if err := repo.InsertAuditElevated(r.Context(), nil, elev.ApproverID, elev.ActorID, "pos_line", auditEntityID, reason,
					lineTargetDetail(key, code), now, ""); err != nil {
					logging.L().Errorf("insert elevated shrinkage audit: %v", err)
				}
			} else {
				if err := repo.InsertAudit(r.Context(), nil, elev.ActorID, "pos_line", auditEntityID, reason,
					lineTargetDetail(key, code), now, ""); err != nil {
					logging.L().Errorf("insert shrinkage audit: %v", err)
				}
			}
		}

		// The reason-picker sheet's buttons declare a small dedicated hint
		// target (#shrinkage-hint, innerHTML) so a needsElevation response
		// above doesn't blow away #basket's own id (same problem/fix
		// buttons_admin.html's #buttons-grid-wrap comment documents) --
		// override it back to the normal full-basket outerHTML swap for
		// the actual-removal response below.
		//
		// Set UNCONDITIONALLY, not just inside the non-zero branch above
		// (ut-docs#1465 review): basket.html picks the reason sheet on
		// `.PriceCents.IsZero`, i.e. the UNIT price, while this handler
		// gates on the EXTENDED value (money.MulQty rounds qty × unit
		// price). Those disagree for a line whose unit price is non-zero
		// but whose extended value rounds to zero -- a weighed line at a
		// near-zero decoded weight, say -- where the operator is shown the
		// sheet, taps a reason, and this handler takes the zero-value
		// path. Without the override that response's full-basket HTML is
		// innerHTML-swapped into #shrinkage-hint, which lives INSIDE
		// #basket: a nested duplicate basket. It is a no-op for the plain
		// zero-value ✕ button, which already targets #basket/outerHTML.
		w.Header().Set("HX-Retarget", "#basket")
		w.Header().Set("HX-Reswap", "outerHTML")

		if key != "" {
			// Voiding the last dine-in line clears the table (ADR-0073
			// D5) -- release its persisted claim too (ut-docs#1390).
			prevTable := d.Engine.TableID()
			d.Engine.RemoveLine(key)
			if prevTable != "" && d.Engine.TableID() == "" {
				releaseTableClaim(r.Context(), d, repo, prevTable)
			}
		} else {
			prevTable := d.Engine.TableID()
			d.Engine.Remove(code)
			if prevTable != "" && d.Engine.TableID() == "" {
				releaseTableClaim(r.Context(), d, repo, prevTable)
			}
		}
		funcs := httpx.FuncsFor(locale)
		basketView, _ := ui.NewBasketView(funcs)
		b := d.Engine.Basket()
		_ = basketView.Render(w, b)
	}))

	// Age-restricted sales (ut-docs#3340): the cashier records the ID-check
	// outcome for one restricted basket line (key) — "accepted" or
	// "refused" — from that line's non-modal sheet (basket.html's
	// .age-check-sheet). In-memory only (Service.RecordAgeCheck): the
	// age_verifications row is written later, inside the sale's own
	// transaction, by pos.CompleteSale — never before the sale exists. No
	// permission gate: checking ID is every cashier's job. A refusal
	// re-renders with that line's sheet still open, showing what to do next
	// (remove the item); an acceptance re-renders with it closed.
	mux.HandleFunc("POST /api/pos/age-check", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		key := strings.TrimSpace(r.Form.Get("key"))
		outcome := strings.TrimSpace(r.Form.Get("outcome"))
		if key == "" || !pos.ValidAgeVerificationOutcome(outcome) {
			http.Error(w, "invalid age check", http.StatusBadRequest)
			return
		}
		// Same DB backstop as the tender gate, so a line whose flag was lost
		// on an old held-sale snapshot can still be answered.
		if _, err := markAgeRestrictedFromDB(r.Context(), d, repo); err != nil {
			logging.L().Errorf("age check: read age-restricted items: %v", err)
			http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "pos.toast.tender_failed"), http.StatusInternalServerError)
			return
		}
		b, ok := d.Engine.RecordAgeCheck(key, pos.AgeVerificationOutcome(outcome), getSessionUserID(r))
		if !ok {
			http.Error(w, "invalid age check", http.StatusBadRequest)
			return
		}
		if outcome == string(pos.AgeVerificationRefused) {
			b.AgeCheckOpenKey = key
		}
		basketView, _ := ui.NewBasketView(httpx.FuncsFor(httpx.ResolveLocale(w, r)))
		w.Header().Set("Content-Type", "text/html")
		_ = basketView.Render(w, b)
	}))

	// Update line qty/discount (htmx-friendly). Same key/code preference as
	// /api/pos/remove above.
	mux.HandleFunc("/api/pos/line", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		key := strings.TrimSpace(r.Form.Get("key"))
		code := strings.TrimSpace(r.Form.Get("code"))
		if key == "" && code == "" {
			http.Error(w, "key or code required", http.StatusBadRequest)
			return
		}
		// ut-docs#2217: the +/- stepper buttons post a relative `delta`
		// (key-addressed only) so the template needs no client-side
		// arithmetic; delta wins over qty. An unparseable or non-finite
		// delta/qty (ut-docs#2383: ParseFloat accepts NaN/Inf) is a 400.
		//
		// ut-docs#5411 (universal-till#2191): the line being changed. A qty
		// that is absent or unparseable keeps the line's current qty (it
		// used to fall through to 0 and silently void the line), and any
		// REDUCTION of a priced line is a partial/full void that clears the
		// same void_comp_waste gate as /api/pos/remove, below.
		var cur *pos.BasketLine
		matches := 0
		for _, l := range d.Engine.Basket().Lines {
			if (key != "" && l.LineKey == key) || (key == "" && (l.SKU == code || l.ItemID == code || l.VariantID == code)) {
				matches++
				if cur == nil {
					l := l
					cur = &l
				}
			}
		}
		// A code (no key) that several lines share would make UpdateLine act
		// on one while qty 0 removes them all by SKU: refuse, key is required.
		if key == "" && matches > 1 {
			http.Error(w, "key required: several lines share this code", http.StatusBadRequest)
			return
		}
		// ut-docs#6113: an elevation retry replays from_qty, the qty the
		// approver saw in "Reduce X from <from_qty> to <qty>". If the line is no
		// longer at that qty (or is gone) the approval is for a different
		// reduction than the one now pending: refuse it as a changed line
		// BEFORE the elevation check, so a stale approval neither validates a
		// PIN into an action nor records shrinkage/audit. Absent on ordinary
		// stepper/qty posts, which are unaffected.
		staleFromQty := false
		if v := strings.TrimSpace(r.Form.Get("from_qty")); v != "" {
			fromQty, err := strconv.ParseFloat(v, 64)
			if err != nil || fromQty < 0 || math.IsNaN(fromQty) || math.IsInf(fromQty, 0) {
				http.Error(w, "invalid from_qty", http.StatusBadRequest)
				return
			}
			staleFromQty = cur == nil || cur.Qty != fromQty
		}
		// ut-docs#5416: the same replay guard for a discount raise: from_discount
		// is the line discount the approver saw in "Discount X from <old> to
		// <new>". A line whose discount moved since is a different approval.
		staleFromDiscount := false
		if v := strings.TrimSpace(r.Form.Get("from_discount")); v != "" {
			fromDisc, err := strconv.ParseInt(v, 10, 64)
			if err != nil || fromDisc < 0 {
				http.Error(w, "invalid from_discount", http.StatusBadRequest)
				return
			}
			staleFromDiscount = cur == nil || cur.LineDiscount.Minor() != fromDisc
		}
		stale := staleFromQty || staleFromDiscount
		qty := 0.0
		if cur != nil {
			qty = cur.Qty
		}
		if v := strings.TrimSpace(r.Form.Get("delta")); v != "" && key != "" {
			delta, err := strconv.ParseFloat(v, 64)
			if err != nil || math.IsNaN(delta) || math.IsInf(delta, 0) {
				http.Error(w, "invalid delta", http.StatusBadRequest)
				return
			}
			if cur != nil {
				qty = cur.Qty + delta
			}
			if qty < 0 {
				qty = 0
			}
		} else if v := strings.TrimSpace(r.Form.Get("qty")); v != "" {
			// Arabic and Persian digits too (ut-docs#9013); NaN and Inf are errors.
			f, err := numtext.ParseQuantity(v)
			if err != nil || f < 0 {
				refuseUnreadableLineNumber(w, r, d)
				return
			}
			qty = f
		}
		discount := int64(0)
		// ut-docs#9013: own digits too. An unreadable discount is refused --
		// read as 0 it would clear the discount the line already has.
		if v := r.Form.Get("discount"); v != "" {
			dVal, err := strconv.ParseInt(numtext.Latin(strings.TrimSpace(v), '.'), 10, 64)
			if err != nil || dVal < 0 {
				refuseUnreadableLineNumber(w, r, d)
				return
			}
			discount = dVal
		}
		if lineSnapshotTestHook != nil {
			lineSnapshotTestHook()
		}
		// ut-docs#5411: lowering a priced line's quantity (the − stepper, the
		// qty field, qty=0) takes value off the sale exactly like removing
		// it, so it goes through the same void_comp_waste gate, reason
		// (default "void": the steppers send none), shrinkage event and
		// audit row as /api/pos/remove. Raising a qty, or re-posting the same
		// qty with a changed discount, is not a reduction and stays free.
		// A zero-value line and a gift voucher line carry no loss: ungated.
		//
		// Gated on the UNIT price (not the rounded extended value): a
		// sub-half-minor-unit step must not slip through, and the recorded
		// loss is the line-total delta so micro-steps sum to the real loss.
		// A discount the engine will refuse (LineDiscountTooLargeError)
		// changes nothing, so it is neither gated nor recorded.
		reduction := !stale && cur != nil && cur.GiftVoucher == nil && qty < cur.Qty && !cur.PriceCents.IsZero() &&
			!(qty > 0 && pos.LineDiscountExceeds(cur.PriceCents, qty, money.FromMinor(discount)))
		// ut-docs#5416: raising a priced line's discount takes value off the
		// sale by hand, so it needs price_override (or a manager PIN); a
		// lowered, cleared or re-posted discount (the steppers re-send the
		// current one) stays free. Gift voucher and zero-price lines carry
		// no discount box. Raising it on a line that is going away (qty 0)
		// changes nothing, and a discount the engine refuses is neither
		// gated nor recorded.
		raise := !stale && cur != nil && cur.GiftVoucher == nil && !cur.PriceCents.IsZero() && qty > 0 &&
			discount > cur.LineDiscount.Minor() &&
			!pos.LineDiscountExceeds(cur.PriceCents, qty, money.FromMinor(discount))
		reason := r.Form.Get("reason")
		var elev elevationCheck
		if reduction {
			if reason == "" {
				reason = pos.ShrinkageReasonVoid
			}
			if !pos.ValidShrinkageReason(reason) {
				http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "shrinkage.error.invalid_reason"), http.StatusBadRequest)
				return
			}
		}
		if reduction || raise {
			locale := httpx.ResolveLocale(w, r)
			// Literal action names at each call (permission_groups_test.go's
			// gate scan reads them). A reduce-and-raise post checks both in
			// ONE PIN verification, so the approver must hold both and a
			// wrong PIN counts once.
			// A non-htmx client cannot answer the PIN prompt: refuse it before
			// the PIN is looked at, as /api/pos/discount (ut-docs#6858).
			if r.Header.Get("HX-Request") == "" {
				switch {
				case reduction && raise:
					if !canPerform(d, r, "void_comp_waste") || !canPerform(d, r, "price_override") {
						writeForbiddenJSON(w, locale, "common.error.manager_or_admin_required")
						return
					}
				case reduction:
					if !canPerform(d, r, "void_comp_waste") {
						writeForbiddenJSON(w, locale, "common.error.manager_or_admin_required")
						return
					}
				default:
					if !canPerform(d, r, "price_override") {
						writeForbiddenJSON(w, locale, "pos.error.discount_not_permitted")
						return
					}
				}
			}
			// ut-docs#7085: the replayed fields are built BEFORE the check so
			// the approval binds exactly what the prompt shows and the retry
			// applies (render and verify share one slice). Replay the ABSOLUTE
			// target qty (not delta): the approver confirms the exact result.
			hidden := []elevationHiddenField{
				{Name: "qty", Value: strconv.FormatFloat(qty, 'f', -1, 64)},
				// ut-docs#6113: also replay the qty the summary shows as the
				// starting point, so the retry is refused if the line moved.
				{Name: "from_qty", Value: strconv.FormatFloat(cur.Qty, 'f', -1, 64)},
				{Name: "discount", Value: strconv.FormatInt(discount, 10)},
				// ut-docs#5416: and the discount the summary starts from.
				{Name: "from_discount", Value: strconv.FormatInt(cur.LineDiscount.Minor(), 10)},
			}
			if reduction {
				hidden = append(hidden, elevationHiddenField{Name: "reason", Value: reason})
			}
			if key != "" {
				hidden = append(hidden, elevationHiddenField{Name: "key", Value: key})
			} else {
				hidden = append(hidden, elevationHiddenField{Name: "code", Value: code})
			}
			// ut-docs#7096: the line identity too, so a code-addressed post cannot
			// be approved and then land on a replaced line.
			lineExtras := []string{strconv.FormatInt(cur.PriceCents.Minor(), 10), cur.LineKey, cur.SKU}
			var tok string
			switch {
			case reduction && raise:
				elev, tok = checkOrElevateBound(d, r, approvalBinding("/api/pos/line", getSessionUserID(r),
					[]string{"void_comp_waste", "price_override"}, hidden, lineExtras...),
					"void_comp_waste", "price_override")
			case reduction:
				elev, tok = checkOrElevateBound(d, r, approvalBinding("/api/pos/line", getSessionUserID(r),
					[]string{"void_comp_waste"}, hidden, lineExtras...),
					"void_comp_waste")
			default:
				elev, tok = checkOrElevateBound(d, r, approvalBinding("/api/pos/line", getSessionUserID(r),
					[]string{"price_override"}, hidden, lineExtras...),
					"price_override")
			}
			if elev.Outcome == needsElevation {
				var summary []string
				if reduction {
					summary = append(summary, fmt.Sprintf(httpx.T(locale, "elevation.summary.reduce_line_qty"), cur.Name,
						strconv.FormatFloat(cur.Qty, 'f', -1, 64), strconv.FormatFloat(qty, 'f', -1, 64),
						httpx.T(locale, "shrinkage.reason."+reason)))
				}
				if raise {
					summary = append(summary, fmt.Sprintf(httpx.T(locale, "elevation.summary.line_discount"), cur.Name,
						httpx.FormatMoneyDisplay(cur.LineDiscount.Minor(), locale), httpx.FormatMoneyDisplay(discount, locale)))
				}
				hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
				// The stepper/qty field target #basket (outerHTML); the
				// prompt's hint must land in the small hint slot instead,
				// or it would replace the whole basket (as /api/pos/remove).
				w.Header().Set("HX-Retarget", "#shrinkage-hint")
				w.Header().Set("HX-Reswap", "innerHTML")
				// After settle (ut-docs#5417): the resync replaces #basket,
				// hint slot included; it must run once the hint is in the
				// DOM so app.js can carry it across.
				w.Header().Set("HX-Trigger-After-Settle", "ut-basket-resync")
				renderElevationPrompt(w, r, "/api/pos/line", "#shrinkage-hint", strings.Join(summary, " "), hidden, elev)
				return
			}
		}
		// The elevation dialog's retry may have targeted the hint slot; the
		// result (or a conflict) always goes back on the basket.
		w.Header().Set("HX-Retarget", "#basket")
		w.Header().Set("HX-Reswap", "outerHTML")
		// ut-docs#5417: compare-and-set against the qty the gate saw, so a
		// concurrent writer between the read above and this update cannot
		// turn the post into an ungated reduction. No lock is held across the
		// elevation round trip; the retry is a fresh request.
		var updateErr error
		if stale {
			// ut-docs#6113: nothing applied; same 409 + note as a lost CAS.
			updateErr = pos.ErrLineChanged
		} else if cur != nil {
			// qty→0 voids the line; if it was the last dine-in line the
			// table clears (ADR-0073 D5) and its claim must go (ut-docs#1390).
			prevTable := d.Engine.TableID()
			updateErr = d.Engine.UpdateLineByKeyIf(cur.LineKey, cur.Qty, cur.LineDiscount, qty, money.FromMinor(discount))
			if prevTable != "" && d.Engine.TableID() == "" {
				releaseTableClaim(r.Context(), d, repo, prevTable)
			}
		} else if key != "" {
			// ut-docs#5417 review R1: the keyed line was already gone when the
			// basket was read; say so instead of a silent no-op 200.
			updateErr = pos.ErrLineChanged
		}
		if reduction && updateErr == nil {
			// Record only a reduction the engine actually applied.
			reducedBy := cur.Qty - qty
			lost := pos.AmountForQuantity(cur.PriceCents, cur.Qty).Sub(pos.AmountForQuantity(cur.PriceCents, qty))
			now := time.Now().UTC().Format(time.RFC3339)
			registerID := tillRegisterIDBestEffort(r.Context(), d)
			if err := recordShrinkageRemoval(r.Context(), d, repo, "", reason, cur.ItemID, cur.VariantID, cur.Name, cur.SKU, reducedBy,
				cur.PriceCents, lost, elev.ActorID, elev.ApproverID, cur.OrderType, registerID, now); err != nil {
				logging.L().Errorf("insert shrinkage event: %v", err)
			}
			detail := lineTargetDetail(key, code)
			detail["from_qty"], detail["to_qty"] = cur.Qty, qty
			if elev.Outcome == elevated {
				if err := repo.InsertAuditElevated(r.Context(), nil, elev.ApproverID, elev.ActorID, "pos_line", cur.LineKey, reason, detail, now, ""); err != nil {
					logging.L().Errorf("insert elevated line-reduction audit: %v", err)
				}
			} else if err := repo.InsertAudit(r.Context(), nil, elev.ActorID, "pos_line", cur.LineKey, reason, detail, now, ""); err != nil {
				logging.L().Errorf("insert line-reduction audit: %v", err)
			}
		}
		// ut-docs#5416: a changed line discount (raised with approval, or
		// lowered/cleared freely) is audited. Not shrinkage: no stock moved.
		// A line that left (qty 0) or a voucher line carries no discount.
		if updateErr == nil && cur != nil && cur.GiftVoucher == nil && qty > 0 && discount != cur.LineDiscount.Minor() {
			auditValueGate(r.Context(), repo, r, elev, "pos_line", cur.LineKey, "line_discount",
				withDetail(lineTargetDetail(key, code), "from_discount", cur.LineDiscount.Minor(), "to_discount", discount))
		}
		funcs := httpx.FuncsFor(httpx.ResolveLocale(w, r))
		basketView, _ := ui.NewBasketView(funcs)
		b := d.Engine.Basket()
		// ut-docs#4627: a discount above the line's total (at the requested
		// qty) is refused on entry, not first at tender: the engine left the
		// line as it was, and the basket says why under it.
		var tooLarge *pos.LineDiscountTooLargeError
		if errors.As(updateErr, &tooLarge) {
			b.DiscountErrorKey = tooLarge.LineKey
			b.DiscountErrorLimit = tooLarge.Limit
		}
		// ut-docs#5417: the line changed (or went) since it was read, so the
		// edit was not applied: 409 with the current basket and a note.
		if errors.Is(updateErr, pos.ErrLineChanged) {
			b.LineChangedKey = key
			if cur != nil {
				b.LineChangedKey = cur.LineKey
			} else if key == "" {
				// ut-docs#6113 review F1: a code-addressed line that is gone
				// has no key; any non-line value renders the basket-level note.
				b.LineChangedKey = "code:" + code
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
		}
		_ = basketView.Render(w, b)
	}))

	// Apply sale-level discount (coupon/promotion) in minor units.
	mux.HandleFunc("/api/pos/discount", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		discount := int64(0)
		if v := r.Form.Get("discount"); v != "" {
			if dVal, err := strconv.ParseInt(v, 10, 64); err == nil && dVal >= 0 {
				discount = dVal
			}
		}
		// ut-docs#5416: raising the sale discount by hand needs price_override
		// or a manager PIN; lowering or clearing it is free. Promo/coupon
		// scans reach SetDiscount through /api/pos/scan, not here, and stay
		// ungated. The retry replays from_discount, the amount the approver
		// saw; a basket whose discount moved since is refused before the PIN
		// check, like a changed line.
		locale := httpx.ResolveLocale(w, r)
		from := d.Engine.SaleDiscount()
		to := money.FromMinor(discount)
		// Only the approval retry (posted from the elevation dialog, which
		// targets #shrinkage-hint) is steered back to the basket (ut-docs#6858,
		// as /api/pos/reset).
		if r.Form.Get("override_pin") != "" || r.Form.Get("from_discount") != "" {
			w.Header().Set("HX-Retarget", "#basket")
			w.Header().Set("HX-Reswap", "outerHTML")
		}
		saleChanged := func() {
			b := d.Engine.Basket()
			b.LineChangedKey = "sale"
			basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			_ = basketView.Render(w, b)
		}
		if v := strings.TrimSpace(r.Form.Get("from_discount")); v != "" {
			fromDisc, err := strconv.ParseInt(v, 10, 64)
			if err != nil || fromDisc < 0 {
				http.Error(w, "invalid from_discount", http.StatusBadRequest)
				return
			}
			if fromDisc != from.Minor() {
				saleChanged()
				return
			}
		}
		var elev elevationCheck
		if to.Minor() > from.Minor() {
			// A non-htmx client cannot answer the PIN prompt: refuse it as
			// the tender path does (JSON 403) rather than a 200 HTML prompt.
			if r.Header.Get("HX-Request") == "" && !canPerform(d, r, "price_override") {
				writeForbiddenJSON(w, locale, "pos.error.discount_not_permitted")
				return
			}
			// ut-docs#7085: the PIN approves exactly this to/from pair, once.
			hidden := []elevationHiddenField{
				{Name: "discount", Value: strconv.FormatInt(discount, 10)},
				{Name: "from_discount", Value: strconv.FormatInt(from.Minor(), 10)},
			}
			var tok string
			elev, tok = checkOrElevateBound(d, r, approvalBinding("/api/pos/discount", getSessionUserID(r),
				[]string{"price_override"}, hidden), "price_override")
			if elev.Outcome == needsElevation {
				w.Header().Set("HX-Retarget", "#shrinkage-hint")
				w.Header().Set("HX-Reswap", "innerHTML")
				hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
				renderElevationPrompt(w, r, "/api/pos/discount", "#shrinkage-hint",
					fmt.Sprintf(httpx.T(locale, "elevation.summary.sale_discount"),
						httpx.FormatMoneyDisplay(from.Minor(), locale), httpx.FormatMoneyDisplay(discount, locale)),
					hidden, elev)
				return
			}
		}
		if saleDiscountTestHook != nil {
			saleDiscountTestHook()
		}
		// Compare-and-set (ut-docs#6858): a promo scan that landed since the
		// read above is never silently overwritten, and nothing is audited.
		if err := d.Engine.SetDiscountIf(from, to); err != nil { // only ErrLineChanged
			saleChanged()
			return
		}
		if to != from {
			auditValueGate(r.Context(), repo, r, elev, "pos_discount", "sale", "sale_discount",
				map[string]any{"from": from.Minor(), "to": discount})
		}
		funcs := httpx.FuncsFor(locale)
		basketView, _ := ui.NewBasketView(funcs)
		b := d.Engine.Basket()
		_ = basketView.Render(w, b)
	}))

	// Dine-in/takeaway toggle (§12 UStG: some lines' VAT rate depends on
	// this — docs/germany-pos-parity-backlog.md). Any value other than
	// pos.OrderTypeTakeaway is treated as dine-in/standard, including "" —
	// this endpoint is also how a cashier switches BACK to dine-in.
	mux.HandleFunc("/api/pos/order-type", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		orderType := ""
		if r.Form.Get("order_type") == pos.OrderTypeTakeaway {
			orderType = pos.OrderTypeTakeaway
		}
		// ut-docs#3632: a shop with the order type switched off has no
		// takeaway to switch to -- refuse rather than silently putting a
		// takeaway rate on a shop that never sells to eat in. Dine-in ("")
		// stays accepted below (a harmless no-op on an all-"" basket).
		if orderType == pos.OrderTypeTakeaway && httpx.OrderTypeOff() {
			writeJSON(w, http.StatusConflict, map[string]any{"data": nil, "error": map[string]string{
				"code": "order_type_off", "message": httpx.T(httpx.ResolveLocale(w, r), "pos.error.order_type_off"),
			}})
			return
		}
		// Switching to Takeaway clears the basket's table inside
		// SetOrderType (ut-docs#1355); the persisted claim on it has to go
		// the same way or the table reads occupied with nothing on it
		// (ut-docs#1390). Compared before/after rather than keyed on the
		// order type so this stays correct however SetOrderType's own
		// clear rule evolves.
		prevTable := d.Engine.TableID()
		b := d.Engine.SetOrderType(orderType)
		if prevTable != "" && b.TableID == "" {
			releaseTableClaim(r.Context(), d, repo, prevTable)
		}
		funcs := httpx.FuncsFor(httpx.ResolveLocale(w, r))
		basketView, _ := ui.NewBasketView(funcs)
		_ = basketView.Render(w, *b)
	}))

	// ut-docs#2282/#2309 (product-owner scope change, outcome 1 taken): the
	// per-line order-type HTTP endpoint that used to live here
	// (POST /api/pos/line-order-type, ADR-0073 Decision 2) is REMOVED along
	// with the cashier-facing per-line control that was its only caller --
	// order type is sale-level only now (POST /api/pos/order-type above).
	// pos.Service.SetLineOrderType itself, and the sale_lines.order_type
	// COLUMN it writes through recomputeTotals, are UNCHANGED and still
	// covered by internal/pos/order_type_line_test.go -- kept for
	// history/reporting/DSFinV-K per the issue comment (a resumed held sale
	// or a synced legacy peer can still carry genuinely different per-line
	// values even with no cashier-facing way to create new ones).

	// Table assignment (ut-docs#820, ADR-0054): assign the current basket to
	// a dining table, or clear the assignment when table_id is empty. The
	// label is resolved SERVER-SIDE from the tables repo, never trusted from
	// the request -- the picker only ever POSTs an id, and an id that
	// doesn't resolve (deleted/garbage) degrades to "no table assigned"
	// rather than stamping a stale/bogus label onto the basket, same
	// fail-safe shape as order-type's own clamp-to-known-values above.
	//
	// ut-docs#1390: the pick is also PERSISTED as a table_claims row the
	// instant it's made -- the live basket's table used to be in-memory
	// only, invisible to IsTableFree/ListTablesWithState, so the next order
	// could take the same table with no rejection. Re-picking the basket's
	// own current table is the "owner" short-circuit (no DB call at all):
	// there is exactly one live basket per till, so that is the only case
	// where an existing claim on the requested table could be ours, and it
	// is what lets the claims table carry no owner column. Any other pick
	// must find the table free AND win the claim; on either failure the
	// basket keeps its current assignment and the operator gets an in-place
	// error toast (same surface as hold_api.go's renderBasket), never a
	// silent success. A table-to-table move claims the NEW table before
	// releasing the OLD one, deliberately: there is never a window where
	// the old table shows free while the new one is not yet confirmed.
	mux.HandleFunc("/api/pos/table", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		ctx := r.Context()
		locale := httpx.ResolveLocale(w, r)
		tableID := strings.TrimSpace(r.Form.Get("table_id"))
		current := d.Engine.TableID()
		var b *pos.Basket
		switch {
		case tableID == current:
			// Owner short-circuit: re-picking the assigned table (or
			// clearing an already-clear one) changes nothing.
			cur := d.Engine.Basket()
			b = &cur
		case tableID == "":
			releaseTableClaim(ctx, d, repo, current)
			b = d.Engine.ClearTable()
		default:
			tbl, ok, err := repo.GetTable(ctx, tableID)
			if err != nil || !ok {
				// Unknown id degrades to "no table" (pre-#1390 behaviour,
				// kept) -- and the basket stops occupying its old one.
				releaseTableClaim(ctx, d, repo, current)
				b = d.Engine.ClearTable()
				break
			}
			free, err := repo.IsTableFree(ctx, tableID, "")
			claimed := false
			if err == nil && free {
				// Race-free: INSERT OR IGNORE on the PK. IsTableFree above
				// is the cheap, held_sales-aware pre-check; losing here
				// means a concurrent claim landed in between -- same
				// "occupied" answer, no 500.
				claimed, err = claimTableWriteThrough(ctx, d, repo, tableID, false)
			}
			if err != nil {
				log.Printf("table claim: %s: %v", tableID, err)
			}
			if err != nil || !claimed {
				cur := d.Engine.Basket()
				cur.ToastMessage = httpx.T(locale, "basket.table.occupied")
				cur.ToastLevel = "error"
				b = &cur
				break
			}
			b = d.Engine.SetTable(tableID, tbl.Label)
			if b.TableID != tableID {
				// SetTable refused (a Takeaway basket, ut-docs#1355): undo
				// the claim we just took, or the table would read occupied
				// with nothing on it.
				releaseTableClaim(ctx, d, repo, tableID)
				break
			}
			// New claim confirmed -- only now let go of the old table.
			releaseTableClaim(ctx, d, repo, current)
		}
		funcs := httpx.FuncsFor(locale)
		basketView, _ := ui.NewBasketView(funcs)
		_ = basketView.Render(w, *b)
	}))

	// Reset basket for new customer. The table it had picked is free again
	// (ut-docs#1390) -- captured before Reset clears it.
	//
	// ut-docs#3582 (follow-up to #3423, which only audited the drop): a
	// resumed held/table/pay-at-counter order that still has lines (priced
	// or "add by hand") is RE-PARKED under its own identity instead of
	// dropped -- parkCurrentBasket, the same path a manual Hold and
	// resumeHeldSale's #1919 auto-park take, which also keeps its table
	// claim (the parked order's occupancy, ut-docs#1704), so nothing is
	// released here for it. Getting rid of an order is now the explicit,
	// permission-gated Cancel order (hold_api.go). A resumed order with
	// nothing in it has nothing to lose and is still just cleared. If the
	// re-park itself fails the order stays live in the basket with an error
	// toast rather than being lost.
	//
	// ut-docs#1122: any other basket with lines that New sale clears (no
	// tender, no re-park) is recorded in cleared_baskets for the Z report,
	// best-effort (recordClearedBasket).
	mux.HandleFunc("/api/pos/reset", abandonOp(d, func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		funcs := httpx.FuncsFor(locale)
		basketView, _ := ui.NewBasketView(funcs)
		if origin := d.Engine.HeldOrigin(); !origin.IsZero() && d.Engine.HasItemsOrByHand() {
			if err := parkCurrentBasket(r.Context(), d, data.NewHeldSalesRepo(d.Db), "", locale, false, false); err != nil {
				logging.L().Errorf("new sale: re-park resumed order %s: %v", origin.ID, err)
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "hold.error.failed")
				b.ToastLevel = "error"
				_ = basketView.Render(w, &b)
				return
			}
			w.Header().Set("HX-Trigger", "held-changed")
			b, _ := d.Engine.Scan("")
			b.ToastMessage = fmt.Sprintf(httpx.T(locale, "hold.toast.reparked"), origin.Label)
			b.ToastLevel = "success"
			// ut-docs#6602: a payment warning replaces "re-parked".
			if key, ok := abandonToastKey(d.Engine); ok {
				b.ToastMessage = httpx.T(locale, key)
				b.ToastLevel = "error"
			}
			_ = basketView.Render(w, b)
			return
		}
		// ut-docs#5416: clearing a basket that still holds priced value is a
		// whole-basket void, so it takes void_comp_waste or a manager PIN. An
		// empty or zero-value basket (the post-payment New customer) has
		// nothing to lose and stays free. The retry replays from_lines and
		// from_total, the basket the approver saw; a basket that changed since
		// is refused (409) and nothing is cleared.
		snap := d.Engine.Snapshot()
		lineCount := len(snap.Lines) + len(snap.AddByHand)
		_ = r.ParseForm()
		// Only the approval retry (posted from the elevation dialog's form,
		// which targets #shrinkage-hint) needs steering back to the basket; a
		// plain New sale already targets #basket, and any other caller keeps
		// the target it asked for.
		if r.Form.Get("override_pin") != "" || r.Form.Get("from_lines") != "" || r.Form.Get("from_total") != "" {
			w.Header().Set("HX-Retarget", "#basket")
			w.Header().Set("HX-Reswap", "outerHTML")
		}
		conflict := func() {
			b := d.Engine.Basket()
			b.LineChangedKey = "reset"
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			_ = basketView.Render(w, b)
		}
		if fl, ft := strings.TrimSpace(r.Form.Get("from_lines")), strings.TrimSpace(r.Form.Get("from_total")); fl != "" || ft != "" {
			wantLines, errL := strconv.Atoi(fl)
			wantTotal, errT := strconv.ParseInt(ft, 10, 64)
			if errL != nil || errT != nil {
				http.Error(w, "invalid from_lines/from_total", http.StatusBadRequest)
				return
			}
			if wantLines != lineCount || wantTotal != snap.Total.Minor() {
				conflict()
				return
			}
		}
		// Priced = any line has a non-zero unit price. The total is not the
		// test: a promo or sale discount (no PIN) can bring it to 0 while the
		// basket still holds value a clear would destroy.
		priced := false
		for _, l := range snap.Lines {
			if !l.PriceCents.IsZero() {
				priced = true
				break
			}
		}
		var elev elevationCheck
		if priced {
			// A non-htmx client cannot answer the PIN prompt: refuse it before
			// the PIN is looked at, as /api/pos/discount (ut-docs#6858).
			if r.Header.Get("HX-Request") == "" && !canPerform(d, r, "void_comp_waste") {
				writeForbiddenJSON(w, locale, "common.error.manager_or_admin_required")
				return
			}
			hidden := []elevationHiddenField{
				{Name: "from_lines", Value: strconv.Itoa(lineCount)},
				{Name: "from_total", Value: strconv.FormatInt(snap.Total.Minor(), 10)},
			}
			// ut-docs#7096: bind the whole basket the approver saw, not just its
			// count and total, so the PIN cannot clear a swapped basket or be replayed.
			var tok string
			elev, tok = checkOrElevateBound(d, r, approvalBinding("/api/pos/reset", getSessionUserID(r),
				[]string{"void_comp_waste"}, hidden, resetApprovalExtras(snap)...), "void_comp_waste")
			if elev.Outcome == needsElevation {
				hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
				w.Header().Set("HX-Retarget", "#shrinkage-hint")
				w.Header().Set("HX-Reswap", "innerHTML")
				renderElevationPrompt(w, r, "/api/pos/reset", "#shrinkage-hint",
					fmt.Sprintf(httpx.T(locale, "elevation.summary.clear_sale"), lineCount, httpx.FormatMoneyDisplay(snap.Total.Minor(), locale)),
					hidden, elev)
				return
			}
		}
		tableToRelease := d.Engine.TableID()
		// ut-docs#1122: a basket with lines cleared here (no tender, no
		// re-park) is recorded in cleared_baskets for the Z report. Read
		// and cleared under one lock; recorded best-effort after it. Always
		// the compare-and-set form (ut-docs#5416), so a scan landing after
		// the check above is never wiped without approval.
		cleared, err := d.Engine.ResetAndSnapshotIf(lineCount, snap.Total)
		if errors.Is(err, pos.ErrLineChanged) {
			conflict()
			return
		}
		recordClearedBasket(r.Context(), d, r, cleared)
		if priced {
			auditValueGate(r.Context(), repo, r, elev, "pos_reset", "basket", "clear_sale",
				map[string]any{"line_count": lineCount, "total": snap.Total.Minor()})
		}
		releaseTableClaim(r.Context(), d, repo, tableToRelease)
		b, _ := d.Engine.Scan("")
		if key, ok := abandonToastKey(d.Engine); ok {
			b.ToastMessage = httpx.T(locale, key)
			b.ToastLevel = "error"
		}
		_ = basketView.Render(w, b)
	}))

	mux.HandleFunc("/api/pos/tender", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#6909: one cashier tender at a time per engine. Before any
		// body read, authorize, reversal or engine state; the defer also runs
		// when the handler panics. The kiosk claims its own basket engine the
		// same way (ut-docs#6923).
		// ut-docs#8076 (ADR-0277): the client's request id; one the till has
		// already seen or answered "did not go through" for is refused here,
		// before anything is authorized, so that answer stays true.
		tenderReqID := validReqID(r.Header.Get("X-UT-Tender-Request"))
		if !d.Engine.TryBeginTenderFor(tenderReqID, getSessionUserID(r)) {
			// ut-docs#8740: a browser resends a POST by itself when its
			// connection drops. Tell the page this 409 answers the copy, so
			// it checks on its payment instead of forgetting it.
			if d.Engine.TenderResent(tenderReqID, getSessionUserID(r)) {
				w.Header().Set("X-UT-Tender-Resent", "1")
			}
			writeTenderInFlight(w, r)
			return
		}
		defer d.Engine.EndTender()
		type In struct {
			Payments []struct {
				Amount    int64  `json:"amount"`
				Method    string `json:"method"`
				Currency  string `json:"currency,omitempty"`
				Reference string `json:"reference,omitempty"`
				Change    int64  `json:"change,omitempty"`
				// Tip is gratuity captured alongside a card-terminal tender
				// (docs/germany-pos-parity-backlog.md tip-flow gap) -- set by
				// the caller (e.g. a card reader plugin reading the tip back
				// from its Cloud API transaction result), same shape as the
				// existing cash `change` field. Included in `amount`, the same
				// as a reader-reported tip (ut-docs#2571).
				Tip int64 `json:"tip,omitempty"`
				// VoucherID (ut-docs#1008) marks this payment as a TRACKED
				// voucher redemption against a real vouchers.id — method must
				// be "voucher", and the balance must cover the amount (a
				// shortfall rejects the tender). Empty keeps the generic,
				// untracked voucher payment exactly as before.
				VoucherID string `json:"voucher_id,omitempty"`
				// Reader (ut-docs#6566) is the card_readers row id the
				// cashier picked for this leg, never a provider reader id.
				Reader string `json:"reader,omitempty"`
			} `json:"payments"`
			// IssueVouchers (ut-docs#1008) sells vouchers in this sale —
			// see tenderVoucherIssue. Since ut-docs#4214 the till's own UI
			// sells a voucher through a gift_voucher item's basket line
			// (giftVoucherIssuesFromLines folds those lines in here); the
			// field stays as the API path for integrations and tests.
			IssueVouchers []tenderVoucherIssue `json:"issue_vouchers,omitempty"`
			Discount      int64                `json:"discount,omitempty"`
			RegisterID    string               `json:"registerId,omitempty"`
			CashierID     string               `json:"cashierId,omitempty"`
			CustomerID    string               `json:"customerId,omitempty"`
			AllowNegative *bool                `json:"allowNegativeInventory,omitempty"`
			Note          string               `json:"note,omitempty"`
			SimFail       bool                 `json:"simulateFailure,omitempty"`
			FailReason    string               `json:"failureReason,omitempty"`
			Offline       *bool                `json:"offline,omitempty"`
		}
		var in In
		// Only JSON-decode a JSON body: decoding unconditionally consumed the
		// body, so the later ParseForm calls saw nothing and every quick-tender
		// button silently recorded "cash" whatever method was tapped.
		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, "invalid JSON body", http.StatusBadRequest)
				return
			}
		} else {
			_ = r.ParseForm()
		}

		// ut-docs#5416: the JSON `discount` overrides the basket's own sale
		// discount, so a value above it takes value off the sale like
		// /api/pos/discount does. A JSON API cannot sit through a PIN round
		// trip: a session without price_override is refused here, before any
		// payment, sale row or fiscal call. Equal or lower is accepted.
		// One read (ut-docs#6858): the gate and the audit `from` use the
		// same value.
		// ut-docs#7594: a negative discount would add money to the sale (and
		// slips past the gate below, which only compares upward).
		if in.Discount < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"data": nil, "error": map[string]string{
				"code": "bad_request", "message": httpx.T(httpx.ResolveLocale(w, r), "pos.error.discount_negative"),
			}})
			return
		}
		engineDiscount := d.Engine.SaleDiscount().Minor()
		if in.Discount > engineDiscount && !canPerform(d, r, "price_override") {
			writeForbiddenJSON(w, httpx.ResolveLocale(w, r), "pos.error.discount_not_permitted")
			return
		}
		if tenderDiscountTestHook != nil {
			tenderDiscountTestHook()
		}

		offline := false
		offlineSet := false
		if in.Offline != nil {
			offline = *in.Offline
			offlineSet = true
		}
		if !offlineSet {
			if err := r.ParseForm(); err == nil {
				if formFlagTruthy(r.Form.Get("offline_override")) {
					offline = true
					offlineSet = true
				}
				if !offlineSet && formFlagTruthy(r.Form.Get("offline")) {
					offline = true
					offlineSet = true
				}
			}
		}

		lines := d.Engine.Lines()
		// A voucher-only sale (ut-docs#1008) legitimately rings no article
		// line — a customer buying just a gift voucher.
		if len(lines) == 0 && len(in.IssueVouchers) == 0 {
			http.Error(w, "no items in basket", http.StatusBadRequest)
			return
		}

		// Age-restricted sales (ut-docs#3340): every restricted line needs
		// an ACCEPTED ID check recorded this sale before tender may
		// complete — unverified or refused blocks, with no sale row. The
		// restricted set is re-read from the DB here (the line's own flag
		// OR the item's current items.age_restricted), so a line restored
		// from a snapshot that predates the flag cannot slip through; a
		// failed read fails CLOSED. Same in-place basket re-render as the
		// tax-blocked rejection below (200, never a modal), plus the
		// unresolved line's sheet opening itself so the cashier lands on
		// the next action, not a flat error. Checked before any payment
		// plugin is ever asked to authorize.
		restricted, err := markAgeRestrictedFromDB(r.Context(), d, repo)
		if err != nil {
			log.Printf("tender rejected: read age-restricted items: %v (ut-docs#3340 fail-closed)", err)
			http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "pos.toast.tender_failed"), http.StatusInternalServerError)
			return
		}
		ageChecks := d.Engine.AgeChecks()
		if l, blocked := pos.UnresolvedAgeRestrictedLine(lines, restricted, ageChecks); blocked {
			locale := httpx.ResolveLocale(w, r)
			log.Printf("tender rejected: age-restricted line %q has no accepted ID check (ut-docs#3340)", l.Name)
			b := d.Engine.Basket()
			b.ToastMessage = fmt.Sprintf(httpx.T(locale, "age_check.tender_blocked"), l.Name)
			b.ToastLevel = "error"
			b.AgeCheckOpenKey = l.LineKey
			basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_ = basketView.Render(w, b)
			return
		}

		// ut-docs#4214: a gift voucher line (sold through a gift_voucher
		// item's popup) is never a sale line — it becomes one IssueVouchers
		// entry, the same internal path #1008/#1037 issues take: any
		// purchase → 0% liability, specific item → taxed now at the item's
		// own effective rate. goodsLines is everything else.
		// ut-docs#4252 review M1: a top-up enters a sale only as a basket
		// line, added through the manager-gated POST
		// /vouchers/{id}/top-up. A top_up on the request body's own
		// issue_vouchers would skip both checks (any session could credit a
		// voucher, and on an additional till without the main till having
		// been asked first — ut-docs#4416), so it is refused here, before
		// the basket's own top-up lines are folded in below.
		for _, v := range in.IssueVouchers {
			if v.TopUp {
				http.Error(w, "invalid voucher issue", http.StatusBadRequest)
				return
			}
		}
		goodsLines, gvIssues, gvTaxBlocked := giftVoucherIssuesFromLines(lines, d.Engine)
		in.IssueVouchers = append(in.IssueVouchers, gvIssues...)

		// Validate voucher-issue input up front (validate all external
		// input): a non-positive or absurdly large amount (the
		// pos.MaxVoucherIssueAmount sanity ceiling — review F3: unbounded
		// amounts near 2^62 overflowed the int64 total negative and slipped
		// past the payment-coverage check) or an oversized code/label is a
		// caller bug, refused before any DB work. ut-docs#1137: the count
		// itself is checked here too, mirroring MaxVoucherIssueAmount's own
		// boundary+domain dual-enforcement pattern — computeSaleTotals
		// already rejects an over-cap request via MaxVoucherIssuesPerSale,
		// but only after this handler had done a full basket-total pass
		// (including EnsureStockLocation's DB round-trip). Failing fast here
		// is a consistency fix, not a security fix: nothing persists either
		// way.
		if len(in.IssueVouchers) > pos.MaxVoucherIssuesPerSale {
			http.Error(w, "invalid voucher issue", http.StatusBadRequest)
			return
		}
		var voucherIssues []pos.VoucherIssueInput
		// voucherIssueTotal is the MULTI-PURPOSE face value only — the 0%
		// liability that rides on top of the taxed total after the clamp.
		// A single-purpose issue (ut-docs#1037) is a taxable supply at
		// issue instead, so it goes into singlePurposeIssues and is folded
		// into the taxed base below, exactly as pos.computeSaleTotals does.
		// Keeping it in voucherIssueTotal demanded its face value with NO
		// tax, so under EXCLUSIVE pricing this quick-tender total came out
		// short by the voucher's VAT and CompleteSale rejected the sale
		// outright ("Amount received does not cover the sale total").
		var voucherIssueTotal money.Money
		var singlePurposeIssues []pos.ChargeTaxLine
		for _, v := range in.IssueVouchers {
			if v.Amount <= 0 || money.FromMinor(v.Amount) > pos.MaxVoucherIssueAmount || len(v.Code) > 64 || len(v.HolderLabel) > 200 {
				http.Error(w, "invalid voucher issue", http.StatusBadRequest)
				return
			}
			// ut-docs#1037: purpose is a closed vocabulary and the rate a
			// bounded range — computeSaleTotals re-checks both, but fail
			// here first, before the basket-total pass, same reasoning as
			// the count cap above.
			switch v.Purpose {
			case "", data.VoucherPurposeMulti:
				if v.VATRateBP != 0 {
					http.Error(w, "invalid voucher issue", http.StatusBadRequest)
					return
				}
			case data.VoucherPurposeSingle:
				if v.VATRateBP < 0 || v.VATRateBP > 10000 {
					http.Error(w, "invalid voucher issue", http.StatusBadRequest)
					return
				}
			default:
				http.Error(w, "invalid voucher issue", http.StatusBadRequest)
				return
			}
			// ut-docs#4252: a top-up names the voucher it credits and is
			// always a multi-purpose 0% liability.
			if v.TopUp && (strings.TrimSpace(v.Code) == "" || v.Purpose == data.VoucherPurposeSingle) {
				http.Error(w, "invalid voucher issue", http.StatusBadRequest)
				return
			}
			voucherIssues = append(voucherIssues, pos.VoucherIssueInput{
				VoucherID:          v.Code,
				HolderLabel:        v.HolderLabel,
				Amount:             money.FromMinor(v.Amount),
				Purpose:            v.Purpose,
				VATRateBasisPoints: v.VATRateBP,
				TopUp:              v.TopUp,
			})
			if v.Purpose == data.VoucherPurposeSingle {
				singlePurposeIssues = append(singlePurposeIssues, pos.ChargeTaxLine{
					RateBP: v.VATRateBP,
					Net:    money.FromMinor(v.Amount),
				})
				continue
			}
			voucherIssueTotal = voucherIssueTotal.Add(money.FromMinor(v.Amount))
		}

		// ut-docs#2067: the stock location this sale draws from is the one
		// assigned to the register it's rung up on (Settings → Registers),
		// falling back to Main when none is assigned. An explicit registerId
		// on the request wins; otherwise THIS till's own register identity
		// (ut-docs#268) — never EnsureRegister's "first active register by
		// id", which on a two-register shop is the other till's register as
		// often as not. The same registerID is what the sale row records
		// further down, so sales.register_id and the stock movement's
		// location can never disagree about which register sold it.
		registerID := in.RegisterID
		if registerID == "" {
			registerID = tillRegisterIDBestEffort(r.Context(), d)
		}
		locID, err := pos.ResolveStockLocationID(r.Context(), d.Db, registerID)
		if err != nil {
			// ut-docs#929: same defect class as ut-docs#921/#923 in this same
			// handler -- a genuine internal/DB-layer failure (the
			// stock_locations upsert itself), not a reachable business
			// rejection, so the 500 status is right but the body must not be
			// raw Go error text. Reuses the same generic "ask an
			// administrator" copy for the same reason #923's fix does.
			log.Printf("tender rejected: ensure stock location: %v", err)
			http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "pos.toast.tender_failed"), http.StatusInternalServerError)
			return
		}

		var saleLines []pos.SaleLineInput
		var blockedLines []pos.BasketLine
		for _, l := range goodsLines {
			// Single source of truth with the live basket preview
			// (Service.recomputeTotals) — same order-type-aware resolution,
			// so what the cashier saw pre-payment is what gets recorded.
			taxBP, taxBlocked := d.Engine.EffectiveLineTaxRateBP(l)
			if taxBlocked {
				// ut-docs#368 — fail closed on tax: this line's registered
				// tax plugin is broken right now (install_state='broken'),
				// so its true rate is unknowable; recording it at the base
				// rate would be silently-wrong tax, not a degraded sale.
				// Collect ALL blocked lines before answering — how many are
				// blocked decides what the honest message is (below).
				blockedLines = append(blockedLines, l)
				continue
			}
			// Qty is int; convert to float64 for REAL support
			saleLines = append(saleLines, pos.SaleLineInput{
				ItemID:             l.ItemID,
				VariantID:          l.VariantID,
				SKU:                l.SKU,
				Barcode:            l.SKU,
				Name:               l.Name,
				Qty:                float64(l.Qty),
				UnitPrice:          l.PriceCents,
				TaxRateBasisPoints: taxBP,
				LineDiscount:       l.LineDiscount,
				LocationID:         locID,
				Modifiers:          l.Modifiers,
				// ADR-0073: the line's own mode — the context taxBP above was
				// resolved for — persisted alongside it.
				OrderType: l.OrderType,
				// ut-docs#7206: the page plugin's opaque per-line ref.
				PluginRef:   l.PluginRef,
				PluginRefBy: l.PluginRefBy,
				// ut-docs#7941: who did the line.
				StaffID:   l.StaffID,
				StaffName: l.StaffName,
			})
		}
		blockedLines = append(blockedLines, gvTaxBlocked...)
		if len(blockedLines) > 0 {
			// The block is only per-line when exactly ONE line is blocked:
			// the asker can't know which lines a broken plugin WOULD have
			// answered for (any tax.rate.ask subscriber may answer any
			// line), so when the till's only tax authority is broken EVERY
			// line blocks — and "remove the item" would just move the same
			// block to the next item (round-2 review of ut-docs#368: the
			// message must not overclaim a granularity the architecture
			// can't deliver). One blocked line → name it, removing it really
			// does let the rest complete; several → say checkout is
			// unavailable until the plugin recovers (self-heal ~30s tick for
			// marketplace installs). Same toast shape as the
			// insufficient-stock rejection below — never a modal blocker
			// (offline-first UI rules).
			locale := httpx.ResolveLocale(w, r)
			funcs := httpx.FuncsFor(locale)
			msg := httpx.T(locale, "pos.toast.tax_unavailable_all")
			if len(blockedLines) == 1 {
				msg = fmt.Sprintf(httpx.T(locale, "pos.toast.tax_unavailable"), blockedLines[0].Name)
			}
			log.Printf("tender rejected: tax authority broken for %d of %d basket lines, first %q (tax code %q) (ut-docs#368 fail-closed)",
				len(blockedLines), len(lines), blockedLines[0].Name, blockedLines[0].TaxCodeID)
			b := d.Engine.Basket()
			b.ToastMessage = msg
			b.ToastLevel = "error"
			basketView, _ := ui.NewBasketView(funcs)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_ = basketView.Render(w, b)
			return
		}

		// ut-docs#4627: /api/pos/line refuses a discount above its line's
		// total, but a held or older snapshot can still bring one back.
		// computeSaleTotals would refuse it later as "invalid line discount"
		// (generic tender-failed banner, after any card was charged); refuse
		// it here, before any payment, and name the line.
		for _, l := range saleLines {
			if pos.LineDiscountExceeds(l.UnitPrice, l.Qty, l.LineDiscount) {
				locale := httpx.ResolveLocale(w, r)
				log.Printf("tender rejected: line discount %d above line total for %q (ut-docs#4627)", l.LineDiscount.Minor(), l.Name)
				b := d.Engine.Basket()
				b.ToastMessage = fmt.Sprintf(httpx.T(locale, "pos.toast.line_discount_too_large"), l.Name)
				b.ToastLevel = "error"
				basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_ = basketView.Render(w, b)
				return
			}
		}

		var payments []pos.PaymentInput
		// requestTips sums the tips the request's own legs carry, for the
		// slip guard applied once the total is known (a tip is at most the
		// bill, on the split path as on the quick-pay row).
		var requestTips int64
		for _, p := range in.Payments {
			// ut-docs#1795: canonicalize case here, once, before ANY use --
			// EnsurePaymentMethod, the persisted PaymentInput.MethodID, the
			// plugin-entry lookup (blockingPaymentEventDispatch),
			// and every fiscal.MethodKeyOKC comparison below then agree on
			// one form. See refund_page.go's identical fix for why this
			// canonicalizes the request value rather than making each
			// comparison site case-insensitive.
			p.Method = strings.ToLower(strings.TrimSpace(p.Method))
			if p.Method == "" || p.Amount <= 0 {
				continue
			}
			// ut-docs#6755: the own-terminal tender needs the Paid/Declined
			// step of the pay panel's form; a JSON/split leg has none, so it
			// is refused rather than auto-picked.
			if p.Method == data.PaymentMethodCardExternal {
				http.Error(w, "card_external is tendered from the pay panel only", http.StatusBadRequest)
				return
			}
			// ut-docs#1764 (independent review): pos.CompleteSale's
			// netPayments already rejects change > amount as invalid
			// (internal/pos/sales.go), but that check runs AFTER this
			// payment has already gone through a plugin's blocking
			// authorize call below -- for the fiscal-device (OKC) method
			// that round trip nets Amount-ChangeGiven into what the device
			// is told and can print, so an impossible change must be
			// refused HERE, before any plugin ever sees it, not just
			// before the sale persists.
			if p.Change < 0 || p.Change > p.Amount {
				http.Error(w, "invalid change amount", http.StatusBadRequest)
				return
			}
			// ut-docs#2975: same boundary refusal for a tip larger than the
			// money this leg took (Amount includes the tip, #2571) —
			// pos.netPayments refuses it too, but a clear 400 here beats a
			// generic tender-failed toast.
			if p.Tip < 0 || p.Tip > p.Amount-p.Change {
				http.Error(w, "invalid tip amount", http.StatusBadRequest)
				return
			}
			requestTips += p.Tip // bounded: each tip is at most its leg's amount
			if err := repo.EnsurePaymentMethod(r.Context(), p.Method); err != nil {
				// ut-docs#923: a genuine internal/setup failure (the FK-upsert
				// itself hit a DB-layer error), not a reachable business
				// rejection -- the 500 status is right, but the body must not
				// be raw Go error text either (ut-docs#921's fix for the
				// business-rejection branches below). No dedicated classifier:
				// this call has exactly one failure mode worth naming (the
				// underlying DB op failed), so it reuses the same generic
				// "ask an administrator" copy classifyTenderError's own
				// default branch renders, mirroring pos.toast.payment_declined's
				// http.Error(w, httpx.T(...), status) shape above.
				log.Printf("tender rejected: ensure payment method %q: %v", p.Method, err)
				http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "pos.toast.tender_failed"), http.StatusInternalServerError)
				return
			}
			// A redemption id gets the same bound the issue path's Code and
			// GET /api/vouchers/{id} already enforce (review minor F6) —
			// TrimSpace alone let through what every other voucher-id
			// surface rejects. Control characters are refused one layer
			// down by pos.CompleteSale's shared validateVoucherID.
			voucherID := strings.TrimSpace(p.VoucherID)
			if len(voucherID) > 64 {
				http.Error(w, "invalid voucher id", http.StatusBadRequest)
				return
			}
			// PAY-4 (ut-docs#7418): one shop currency. A leg naming another is
			// refused; an empty or same-currency (any case) one is stored as
			// the shop's.
			shopCur := d.CurrentState().Currency
			if cur := strings.ToUpper(strings.TrimSpace(p.Currency)); cur != "" && cur != strings.ToUpper(shopCur) {
				http.Error(w, "invalid payment currency", http.StatusBadRequest)
				return
			}
			payments = append(payments, pos.PaymentInput{
				MethodID:    p.Method,
				Amount:      money.FromMinor(p.Amount),
				Currency:    shopCur,
				Reference:   p.Reference,
				ChangeGiven: money.FromMinor(p.Change),
				TipAmount:   money.FromMinor(p.Tip),
				VoucherID:   voucherID,
				ReaderRowID: strings.TrimSpace(p.Reader),
			})
		}
		// Cashier tip entry (form-encoded quick-pay legs only; a split leg
		// carries its own JSON `tip`). tip_bp is a percent of the payable
		// total in basis points, tip an amount in minor units; an amount wins.
		// Applied after the total is known, below.
		var formTipBP, formTipMinor int64
		formTipLeg := -1
		// ut-docs#8465: a quick-pay leg naming its amount (the Cash given
		// panel: what the customer handed over) already holds any tip; a leg
		// of amount 0 (one tap, exact) gets the tip added on top.
		formAmountGiven := false
		// Fallback for form-encoded tender buttons (hx-vals)
		if len(payments) == 0 {
			if err := r.ParseForm(); err == nil {
				// ut-docs#1795: same canonicalization as the JSON-payments
				// branch above.
				method := strings.ToLower(strings.TrimSpace(r.Form.Get("method")))
				amountStr := r.Form.Get("amount")
				var amount int64
				if amt, err := strconv.ParseInt(amountStr, 10, 64); err == nil && amt > 0 {
					amount = amt
				}
				// ut-docs#8465: the Cash given panel's typed amount, in major
				// units in the shop's grammar (MoneyPatternLocal); the cash
				// handed over, change worked out by completeTender.
				if given := strings.TrimSpace(r.Form.Get("given")); given != "" && amount == 0 {
					amt, err := httpx.ParseMoneyMajorIn(given, httpx.ActiveCurrency().Decimals, httpx.ResolveLocale(w, r))
					if err != nil || amt <= 0 {
						http.Error(w, "invalid amount", http.StatusBadRequest)
						return
					}
					amount = amt
				}
				// ut-docs#1833 (review): the scan-to-redeem pay-grid button
				// (#pay-voucher-btn, web/ui/pages/index.html) is a
				// form-encoded hx-vals button like every other quick-tender
				// button -- no json-enc extension is registered anywhere in
				// web/ui -- so its voucher_id arrives HERE, not in the JSON
				// `payments` branch above. Without reading it, the tender
				// degraded to a generic UNTRACKED voucher payment: the sale
				// completed and the goods left the shop, but vouchers.balance
				// was never debited and no 'redemption' voucher_transactions
				// row was written, so the same voucher could be redeemed
				// again without limit. Same TrimSpace + 64-char bound the
				// JSON branch applies (control characters and the
				// balance/over-tender rules are enforced one layer down by
				// pos.CompleteSale's netPayments/validateVoucherID, shared by
				// both branches).
				formVoucherID := strings.TrimSpace(r.Form.Get("voucher_id"))
				if len(formVoucherID) > 64 {
					http.Error(w, "invalid voucher id", http.StatusBadRequest)
					return
				}
				// ut-docs#6755: own-terminal card fields, validated before anything
				// happens (no payment, no sale, basket untouched). Read for no
				// other method.
				var extAuth, extMasked string
				if method == data.PaymentMethodCardExternal {
					var errKey string
					extAuth, extMasked, errKey = parseExternalCardFields(r.Form.Get("auth_code"), r.Form.Get("last4"))
					if errKey != "" {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusUnprocessableEntity)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"data":  nil,
							"error": map[string]string{"code": externalCardInvalidCode, "message": httpx.T(httpx.ResolveLocale(w, r), errKey)},
						})
						return
					}
				}
				if method != "" && method != "voucher" && formVoucherID == "" && common.TipsEnabled(r.Context(), d.Settings) {
					var tipOK bool
					formTipBP, formTipMinor, tipOK = parseFormTip(r.Form.Get("tip_bp"), r.Form.Get("tip"))
					if !tipOK {
						http.Error(w, "invalid tip amount", http.StatusBadRequest)
						return
					}
				}
				if method != "" {
					if err := repo.EnsurePaymentMethod(r.Context(), method); err != nil {
						// Same ut-docs#923 fix as the JSON-payments branch above --
						// form-encoded quick-tender buttons hit this identical
						// FK-upsert failure path and used to leak the same raw text.
						log.Printf("tender rejected: ensure payment method %q: %v", method, err)
						http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "pos.toast.tender_failed"), http.StatusInternalServerError)
						return
					}
					formTipLeg = len(payments)
					formAmountGiven = amount > 0
					payments = append(payments, pos.PaymentInput{
						MethodID:  method,
						Amount:    money.FromMinor(amount),
						Currency:  d.CurrentState().Currency,
						VoucherID: formVoucherID,
						// ut-docs#6566: the picker's confirm posts the row id.
						ReaderRowID: strings.TrimSpace(r.Form.Get("reader")),
						AuthCode:    extAuth,
						MaskedPAN:   extMasked,
					})
				}
			}
		}
		// compute totals for receipt and fallback payment
		subtotal, taxTotal := money.Zero, money.Zero
		for i := range saleLines {
			lineBase := pos.AmountForQuantity(saleLines[i].UnitPrice, saleLines[i].Qty)
			lineNet := lineBase.Sub(saleLines[i].LineDiscount)
			lineTax, _ := pos.ComputeTaxBasisPoints(lineNet, saleLines[i].TaxRateBasisPoints, d.CurrentState().TaxInclusive)
			subtotal = subtotal.Add(lineNet)
			taxTotal = taxTotal.Add(lineTax)
		}
		discount := money.FromMinor(in.Discount)
		if discount.IsZero() {
			discount = d.Engine.SaleDiscount()
		}
		// Charges (ut-docs#72, ADR-0061, ADR-0062) built by the SAME shared
		// pos.BuildCharges the basket engine's on-screen total uses
		// (internal/pos/service.go computeTotals), off the same
		// post-discount lines-only subtotal, the same till rate and the
		// same charge.policy.ask answer -- so what's quoted on screen, what's
		// demanded here for a zero-amount tender button, and what
		// CompleteSale enforces all agree. The merchant-rate service charge
		// (unless the answer forbids it) plus every plugin-declared levy at
		// its own rate; the ut-docs#962 Turkey ban suppresses the WHOLE list
		// (ADR-0062 Decision 3), plugin items included. No answer (the
		// normal no-plugin case) leaves the fail-closed default: the one
		// merchant item, taxed at the sale's own per-line rates. The
		// AMOUNTS (not rates) are what flow into SaleInput, same shape as
		// SaleDiscount.
		chargePolicy, chargeAnswered := d.Engine.ChargePolicy()
		charges := pos.BuildCharges(subtotal.Sub(discount), common.EffectiveServiceChargeRateBP(d.CurrentState()),
			common.ServiceChargeForbidden(d.CurrentState().Country), chargePolicy, chargeAnswered)
		serviceCharge := pos.SumCharges(charges)
		// ut-docs#1037: a single-purpose voucher is taxed at issue, so it is
		// part of BOTH the service charge's rate-band apportionment and the
		// taxed base — mirroring pos.computeSaleTotals, which is what
		// CompleteSale enforces against this demanded total. Folded in AFTER
		// serviceCharge itself is computed, deliberately: the charge's own
		// base stays the lines-only, post-discount subtotal the basket
		// engine quotes on screen (internal/pos/service.go recomputeTotals),
		// so screen and demand still agree.
		chargeLines := pos.ChargeTaxLinesFromSale(saleLines)
		chargeLines = append(chargeLines, singlePurposeIssues...)
		for _, sp := range singlePurposeIssues {
			spTax, _ := pos.ComputeTaxBasisPoints(sp.Net, sp.RateBP, d.CurrentState().TaxInclusive)
			subtotal = subtotal.Add(sp.Net)
			taxTotal = taxTotal.Add(spTax)
		}
		chargeTax := pos.ChargesTax(charges, chargeLines, d.CurrentState().TaxInclusive)
		total := subtotal.Sub(discount).Add(serviceCharge)
		if !d.CurrentState().TaxInclusive {
			// Exclusive pricing: the charge's tax rides on top exactly like
			// each line's own (inclusive carries it inside the amount) —
			// mirrors pos.computeSaleTotals, which is what CompleteSale's
			// payment-sufficiency check will enforce below.
			total = total.Add(taxTotal).Add(chargeTax)
		}
		if total.IsNegative() {
			total = 0
		}
		// Voucher issues ride on top AFTER the clamp, mirroring
		// pos.computeSaleTotals exactly — the full face value is owed
		// regardless of any article discount (ut-docs#1008), so what's
		// demanded here and what CompleteSale enforces agree.
		total = total.Add(voucherIssueTotal)
		// ut-docs#7592: a 0.00 basket completes with no payment leg (flag
		// pos.zero_total_completes, main/standalone till only). Legs asking
		// for nothing are dropped; a positive leg stays and is judged as
		// today. A typed tip has nothing to ride on at 0.00: refused.
		zeroTotalPath := false
		if total.IsZero() && zeroTotalSaleEnabled(r.Context(), d) {
			if formTipLeg >= 0 && formTipMinor > 0 {
				http.Error(w, "invalid tip amount", http.StatusBadRequest)
				return
			}
			kept := payments[:0]
			for _, p := range payments {
				if p.Amount.IsPositive() {
					kept = append(kept, p)
				}
			}
			payments = kept
			if len(payments) == 0 {
				formTipLeg = -1
				zeroTotalPath = true
			}
		}
		if len(payments) == 0 && !zeroTotalPath {
			payments = append(payments, pos.PaymentInput{
				MethodID: "cash",
				Amount:   total,
				Currency: d.CurrentState().Currency,
			})
		}
		for i := range payments {
			if !payments[i].Amount.IsPositive() {
				payments[i].Amount = total
			}
		}
		// The tip rides on the leg it was entered for: Amount includes it
		// (core's one convention, #2571) and TipAmount is the breakdown. A
		// percent is of the payable total, integer half-up; a tip above 100%
		// of the total is refused as a slip (nothing recorded yet).
		if requestTips > total.Minor() {
			http.Error(w, "invalid tip amount", http.StatusBadRequest)
			return
		}
		if formTipLeg >= 0 && (formTipBP > 0 || formTipMinor > 0) {
			tip := formTipMinor
			if tip == 0 {
				tip = pos.TipForPercentBP(total, formTipBP).Minor()
			}
			if tip > total.Minor() {
				http.Error(w, "invalid tip amount", http.StatusBadRequest)
				return
			}
			if tip > 0 {
				if !formAmountGiven {
					payments[formTipLeg].Amount = payments[formTipLeg].Amount.Add(money.FromMinor(tip))
				}
				payments[formTipLeg].TipAmount = money.FromMinor(tip)
			}
		}

		// registerID was resolved above (request → this till's identity);
		// the EnsureRegister self-heal only remains for the ambiguous case
		// (two-plus registers, nothing persisted) — today's behaviour there.
		if registerID == "" {
			if regID, err := repo.EnsureRegister(r.Context()); err == nil {
				registerID = regID
			}
		}

		allowNegative := d.CurrentState().AllowNegativeInventory
		if in.AllowNegative != nil {
			allowNegative = *in.AllowNegative
		}
		if d.SyncPrimaryURL(r.Context()) != "" {
			allowNegative = true // a replica never gates on stock it doesn't own (ut-docs#404, ADR-0036)
		}

		cashierID := in.CashierID
		if cashierID == "" {
			// Sales are attributed to the signed-in operator; the repo
			// fallback only remains for UT_AUTH=off tooling runs.
			if u, ok := auth.FromContext(r.Context()); ok {
				cashierID = u.ID
			} else if cid, err := repo.EnsureUser(r.Context()); err == nil {
				cashierID = cid
			}
		}

		customerID := in.CustomerID
		if customerID == "" {
			customerID = d.Engine.CustomerID()
		}

		// Captured BEFORE completeTender (which resets the basket on
		// success) -- the receipt render below needs the table label the
		// sale was actually served at, same reasoning as capturing
		// discountType/discountRaw from the basket further down.
		tableLabelForReceipt := d.Engine.TableLabel()

		if in.SimFail {
			failureReason := in.FailReason
			if failureReason == "" {
				failureReason = "simulated payment failure"
			}
			if _, err := pos.RecordPaymentFailure(r.Context(), d.Db, pos.PaymentFailure{
				ActorID:  cashierID,
				Reason:   failureReason,
				Payments: payments,
				Lines:    saleLines,
				Total:    total.Minor(),
				Currency: d.CurrentState().Currency,
			}); err != nil {
				// ut-docs#944 (ut-docs#924 increment 2 of 4): the audit-record
				// write for a simulated payment failure is an internal/DB-layer
				// failure, not a reachable business rejection -- same defect
				// class as #921/#923/#929 above, just a different call site.
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "pos.error.server", "pos-api", err)
				return
			}
			http.Error(w, "payment failed; retry required", http.StatusBadGateway)
			return
		}

		saleInput := pos.SaleInput{
			SaleType:     "sale",
			Currency:     d.CurrentState().Currency,
			TaxInclusive: d.CurrentState().TaxInclusive,
			SaleDiscount: discount,
			// Each charge's plugin-answered flat basis (0 = per-line
			// apportionment) travels with it so computeSaleTotals and the
			// fiscal.sign.ask payload tax it identically (ADR-0061/0062).
			Charges: charges,
			// ADR-0073: the DERIVED summary of the lines (independent
			// review B1) — never Engine.OrderType(), which is the default
			// for NEW lines: "bulk Takeaway → scan → flip the line to dine
			// in" leaves that default at takeaway while every line is
			// dine-in, and CompleteSale's legacy header rule would then
			// rewrite the lines. Each line's own mode rides on saleLines.
			// Derived from the SAME line snapshot (`lines`, captured above)
			// rather than a second engine read (second-round review LOW-3):
			// a bulk flip landing between the two reads would otherwise
			// send a "takeaway" header over dine-in lines.
			OrderType:              pos.SummarizeOrderType(lines, d.Engine.OrderType()),
			TableID:                d.Engine.TableID(),
			Lines:                  saleLines,
			Payments:               payments,
			Note:                   in.Note,
			RegisterID:             registerID,
			CashierID:              cashierID,
			CustomerID:             customerID,
			AllowNegativeInventory: allowNegative,
			ActorID:                cashierID,
			Offline:                offline,
			VoucherIssues:          voucherIssues,
			// ut-docs#3340: persisted by CompleteSale in the sale's own
			// transaction, keyed by the real new sale id.
			AgeVerifications: pos.AgeVerificationsForSale(lines, ageChecks),
		}
		// ut-docs#4714: completeTender resets the engine, so read a
		// self-order customer's language pick (carried by a resumed
		// pay-at-counter order, ut-docs#4705) first; the receipt screen's
		// Print button hands it back so a manual print matches auto-print.
		customerLocale := d.Engine.CustomerLocale()
		// ut-docs#7592 G2: a no-payment 0.00 sale may only record no tax —
		// a sale that still carries VAT is refused (nothing recorded).
		if zeroTotalPath {
			if zt, ztErr := pos.SaleTaxTotal(saleInput); ztErr != nil || !zt.IsZero() {
				log.Printf("tender refused: zero-total sale carries tax (%v, err %v)", zt, ztErr)
				locale := httpx.ResolveLocale(w, r)
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "pos.toast.zero_total_with_tax")
				b.ToastLevel = "error"
				basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_ = basketView.Render(w, b)
				return
			}
		}
		tenderCtx := r.Context()
		if r.Form.Get("by_hand") == "1" { // ut-docs#8985
			if !approveCardByHand(w, r, d, &saleInput, payments) {
				return
			}
			tenderCtx = withCardByHand(tenderCtx)
		}
		saleID, err := completeTender(tenderCtx, d, d.Engine, repo, saleInput, payments, getSessionUserID(r), kitchenDeltaFilter(goodsLines))
		if errors.Is(err, errPlainCardHidden) {
			renderBasketToast(w, r, d, "pos.toast.plain_card_hidden")
			return
		}
		if err != nil {
			// ut-docs#6566: a reader choice refused before any money moved
			// (none picked, invalid, busy): 409/400 + HX-Trigger, the till
			// page opens the picker. Nothing was charged.
			var readerErr *cardReaderError
			if errors.As(err, &readerErr) {
				log.Printf("tender needs a reader choice: %v", err)
				writeCardReaderError(w, r, readerErr)
				return
			}
			// ut-docs#6455: a tap payment that never started. Nothing was
			// charged and the basket is not locked; never worded "declined".
			var tapCancelled *tapCancelledError
			if errors.As(err, &tapCancelled) {
				log.Printf("tender: %v", err)
				locale := httpx.ResolveLocale(w, r)
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "pos.toast.tap_payment_cancelled")
				b.ToastLevel = "info"
				basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_ = basketView.Render(w, b)
				return
			}
			var tapStart *tapStartFailedError
			if errors.As(err, &tapStart) {
				log.Printf("tender: %v", err)
				reason := ""
				if tapStart.ReaderBusy {
					reason = "reader_busy"
				}
				if tapStart.NeedsAttention {
					reason = "needs_attention"
				}
				if tapStart.NotReady {
					reason = "not_ready"
				}
				if tapStart.SetupAgain {
					reason = "setup_again"
				}
				renderTapBasket(w, r, d, &pos.TapPanel{State: "start_failed", Method: tapStart.Method, Reason: reason, Amount: d.Engine.Basket().Total}, http.StatusOK)
				return
			}
			// ut-docs#6653: the till could not record the leg, so it was never
			// asked: nothing was charged. Own toast, basket kept and unlocked.
			var journalErr *paymentJournalError
			if errors.As(err, &journalErr) {
				log.Printf("tender refused: %v", err)
				locale := httpx.ResolveLocale(w, r)
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "pos.toast.payment_journal_unavailable")
				b.ToastLevel = "error"
				basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_ = basketView.Render(w, b)
				return
			}
			var declined *paymentDeclinedError
			if errors.As(err, &declined) {
				// ut-docs#921 review finding (F2): the same raw-English leak
				// applied here too -- err.Error() ("payment declined: card")
				// went straight to the operator regardless of locale. The
				// 402 status is deliberate (its own type comment: lets a
				// caller distinguish a decline from a generic 400) and
				// stays; only the body swaps from raw Go error text to a
				// localized, method-agnostic message, mirroring the
				// self-order kiosk's own "selforder.checkout.declined" copy.
				log.Printf("tender rejected: %v", err)
				if declined.Tap {
					// ut-docs#6458 (ux 2.1): a tap the card/issuer refused has its
					// own screen; the bank's code never reaches the cashier.
					state := "declined"
					if declined.PinRequired {
						state = "pin_fallback"
					}
					renderTapBasket(w, r, d, &pos.TapPanel{State: state, Method: declined.Method, Amount: d.Engine.Basket().Total}, http.StatusOK)
					return
				}
				http.Error(w, httpx.T(httpx.ResolveLocale(w, r), cmp.Or(declined.MessageKey, "pos.toast.payment_declined")), http.StatusPaymentRequired)
				return
			}
			// ut-docs#1779: distinct from a plain decline above — the device
			// plugin answered "approved" (it may already have taken the
			// customer's money) but gave no receipt evidence, so "declined,
			// try another method" would risk a double charge. Same 402
			// status (no sale row was created either way) but its own copy
			// telling the operator to check the device first.
			var noReceipt *fiscalDeviceNoReceiptError
			var deviceRequired *fiscalDeviceRequiredError
			// ut-docs#6600: the card may have been charged. Own toast, 200
			// with the basket re-rendered (kept, locked to this tender).
			var unknown *paymentOutcomeUnknownError
			if errors.As(err, &unknown) {
				log.Printf("tender held: %v", err)
				locale := httpx.ResolveLocale(w, r)
				b := d.Engine.Basket()
				if b.TapPanel == nil {
					// A locked tap payment shows its own pending screen
					// (ut-docs#6455); every other card plugin keeps the toast.
					b.ToastMessage = httpx.T(locale, "pos.toast.payment_outcome_unknown")
					if unknown.NoAnswer {
						b.ToastMessage = httpx.T(locale, "pos.toast.payment_outcome_no_answer")
					}
					if unknown.RequestChanged {
						b.ToastMessage = httpx.T(locale, "pos.toast.payment_locked_same_request")
					}
					b.ToastLevel = "error"
				}
				basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_ = basketView.Render(w, b)
				return
			}
			if errors.As(err, &noReceipt) || errors.As(err, &deviceRequired) {
				// ut-docs#1768: same operator-facing copy as #1779's per-leg
				// backstop above — whether an OKC leg answered with no
				// evidence, or no leg used the device at all, the fix is the
				// same instruction: route the sale through the fiscal device.
				log.Printf("tender rejected: %v", err)
				http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "pos.toast.fiscal_device_no_receipt"), http.StatusPaymentRequired)
				return
			}
			// DE+TR fiscal-signing-device hard gate (ADR-0048, fiscal.RequiresHardGate): same in-place, localized
			// notice surface as the insufficient-stock rejection below —
			// never a modal blocker, the basket survives, no sale row was
			// created. The two block states get their own copy: never-
			// configured names the fix (get a TSE set up / leave system-of-
			// record mode), failing names the owner override.
			var fiscalNC *fiscalNeverConfiguredError
			var fiscalTF *fiscalTSEFailingError
			var cannotSign *fiscalCannotSignError
			var fiscalBusy *fiscalDeviceBusyError
			if errors.As(err, &fiscalNC) || errors.As(err, &fiscalTF) || errors.As(err, &cannotSign) || errors.As(err, &fiscalBusy) {
				msgKey := "pos.toast.fiscal_never_configured"
				if fiscalNC != nil {
					msgKey = fiscalNC.saleKey()
				}
				if errors.As(err, &fiscalTF) {
					msgKey = "pos.toast.fiscal_tse_failing"
				}
				if errors.As(err, &fiscalBusy) {
					msgKey = "fiscal.device.blocked.export_running"
				}
				// ADR-0136 (ut-docs#3309): the signer refused THIS sale's
				// data — same in-place toast, basket kept, no sale row; the
				// copy names the fix (tip/discount/rate) or voiding it.
				if errors.As(err, &cannotSign) {
					msgKey = "pos.toast.fiscal_cannot_sign"
					log.Printf("tender rejected: %v (ADR-0136 cannot-sign)", err)
				} else {
					log.Printf("tender rejected: %v (ADR-0048 fiscal hard gate)", err)
				}
				locale := httpx.ResolveLocale(w, r)
				funcs := httpx.FuncsFor(locale)
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, msgKey)
				b.ToastLevel = "error"
				basketView, _ := ui.NewBasketView(funcs)
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_ = basketView.Render(w, b)
				return
			}
			// Any other completeTender/CompleteSale failure — insufficient
			// stock, an underpayment, or anything not specifically
			// classified — never leaks the raw engine error text to the
			// operator (it used to, via http.Error(w, err.Error(), ...):
			// verbatim English regardless of locale, ut-docs#921). Same
			// in-place, localized notice surface as the fiscal-gate
			// rejection above; the raw detail stays available server-side
			// via the log below. classifyTenderError's default branch
			// mirrors the self-order kiosk handler's own fallback
			// ("selforder.checkout.failed") so nothing falls through to
			// raw English again, known cause or not.
			locale := httpx.ResolveLocale(w, r)
			funcs := httpx.FuncsFor(locale)
			b := d.Engine.Basket()
			log.Printf("tender rejected: %v", err)
			b.ToastMessage = httpx.T(locale, tenderToastKey(d, r, err))
			b.ToastLevel = "error"
			basketView, _ := ui.NewBasketView(funcs)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_ = basketView.Render(w, b)
			return
		}

		// ut-docs#6925: the sale is committed; finish rendering (and record the
		// recovery view) even when the client already dropped, like #6805's
		// detached context.
		r = r.WithContext(context.WithoutCancel(r.Context()))

		// ut-docs#5416: a permitted raise of the tender discount is audited
		// once the sale is committed.
		if in.Discount > engineDiscount {
			auditValueGate(r.Context(), repo, r, elevationCheck{}, "pos_sale", saleID, "sale_discount",
				map[string]any{"from": engineDiscount, "to": in.Discount})
		}

		// load receipt_no and totals from DB for rendering
		receiptNo, dbSubtotal, dbTax, dbTotal, _ := repo.SaleTotals(r.Context(), saleID)
		if receiptNo == "" {
			receiptNo = saleID
		}

		// Render receipt JSON if requested. Wrapped as { "data": …, "error":
		// null } -- the envelope universal-till/CLAUDE.md mandates for every
		// JSON API response (ut-docs#387: this endpoint used to respond bare).
		if r.Header.Get("Accept") == "application/json" {
			resp := map[string]any{
				"saleId":    saleID,
				"receiptNo": receiptNo,
				"total":     dbTotal,
				"payments":  payments,
				"note":      in.Note,
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": resp, "error": nil})
			return
		}

		locale := httpx.ResolveLocale(w, r)
		funcs := httpx.WithBrowserPrint(httpx.FuncsFor(locale), r)
		// writeTenderView swaps the post-tender view into #basket, plus the
		// recent-sales journal out of band.
		writeTenderView := func(viewHTML string) {
			// ut-docs#6925: keep the exact view so a client that lost this
			// response can re-show it (cashier engine only, ADR-0020).
			d.Engine.RecordCompletedSale(pos.CompletedSale{SaleID: saleID, ReceiptNo: receiptNo,
				Actor: getSessionUserID(r), ViewHTML: viewHTML})
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			journalView, jErr := ui.NewJournalView(funcs)
			if jErr == nil {
				entries, err := repo.ListRecentSales(r.Context(), 5)
				if err == nil {
					var journalBuf bytes.Buffer
					_ = journalView.Render(&journalBuf, ui.JournalViewData{Entries: entries, OOB: true, Refunds: journalRefunds(r.Context(), d, entries), MethodLabels: paymentMethodLabels(r.Context(), d, locale)})
					fmt.Fprintf(w, `<div class="basket receipt-view" id="basket">%s</div>%s`, viewHTML, journalBuf.String())
					return
				}
			}
			fmt.Fprintf(w, `<div class="basket receipt-view" id="basket">%s</div>`, viewHTML)
		}
		// ADR-0124 §3: in a market whose shipped data forbids customer
		// documents from a shadow till, the receipt markup is not rendered
		// at all — a staff "sale recorded" card replaces it (no lines, no
		// totals, no fiscal blocks, no print action, no ask prompt). The
		// sale above is already recorded in full.
		if customerDocumentsSuppressed(r.Context(), d) {
			viewHTML, renderErr := renderSaleRecorded(funcs, receiptNo)
			if renderErr != nil {
				log.Printf("tender: render sale_recorded: %v", renderErr)
				viewHTML = `<p class="sale-recorded-reason">` + template.HTMLEscapeString(httpx.T(locale, "shadow_documents.sale_recorded")) + ` ` + template.HTMLEscapeString(receiptNo) + `</p>`
			}
			writeTenderView(viewHTML)
			return
		}
		basket := d.Engine.Basket()
		discountType := basket.DiscountType
		discountRaw := basket.DiscountRaw
		if in.Discount > 0 {
			discountType = "amount"
			discountRaw = in.Discount
		}

		completedAt, _, _ := repo.SaleCompletedAt(r.Context(), saleID)
		legalBlocks, err := loadReceiptLegalBlocks(r.Context(), d.Db, completedAt)
		if err != nil {
			legalBlocks = nil
		}
		printerAvailable, err := data.NewPluginRepo(d.Db).HasActivePrinterCapability(r.Context())
		if err != nil {
			printerAvailable = false
		}
		// The built-in ESC/POS path counts as a printer too. Read once: the
		// same resolved config also carries the shop's receipt policy
		// (ADR-0089) the receipt view needs for its "ask" prompt.
		printerCfg := printerConfig(r.Context(), d)
		if printerCfg.Enabled() {
			printerAvailable = true
		}
		printerUnavailable := !printerAvailable
		// Re-evaluate the fiscal gate for the receipt's unsigned-override
		// marker line (ADR-0048): the sale just completed, so an active
		// override window here means this sale was taken under it. A read
		// error degrades to "no marker line" — the authoritative per-sale
		// flag is the unsigned_override audit row completeTender wrote.
		unsignedOverride := false
		if g, gErr := evaluateFiscalGate(r.Context(), d); gErr == nil && g.Decision == fiscal.AllowedWithOverride {
			unsignedOverride = true
		}
		// fiscal.sign.ask outage/cannot-sign notice (ADR-0044
		// proceed-and-declare, ut-docs#835): derived from the sale's own
		// audit rows — NOT a gate/settings re-evaluation, since this is a
		// per-sale outcome, not current-settings state — and suppressed
		// only when a historical fiscal_signing_resolved row shows a
		// pre-1.4.0 build's background retry signed the sale back when
		// that mechanism existed (no current code writes that row —
		// ADR-0056, ut-docs#839). The two notices are mutually exclusive:
		// a sale carries at most one of the two audit actions.
		fiscalGapAction := saleFiscalSigningGapKind(r.Context(), repo, saleID)
		unsignedFiscalSigning := fiscalGapAction == fiscalSignGapActionSigning
		unsignedCannotSign := fiscalGapAction == fiscalSignGapActionCannotSign
		// ut-docs#585: the sale's recorded TSE evidence, if any — same
		// per-sale derivation as the two flags above (the sale's own
		// records, never current settings). A read error degrades to "no
		// block": the receipt must render regardless, and absence of
		// evidence is shown as absence, never placeholders.
		tseSignature, _, tseErr := repo.GetFiscalTSESignature(r.Context(), saleID)
		if tseErr != nil {
			tseSignature = nil
		}
		// ut-docs#2880: the signer's stored receipt QR payload + lines —
		// same per-sale derivation and degrade-to-absent policy.
		receiptEvidence, _, recErr := repo.GetFiscalReceiptEvidence(r.Context(), saleID)
		if recErr != nil {
			receiptEvidence = nil
		}
		// Same derivation for a fiscal DEVICE's receipt (Turkey's ÖKC): the
		// sale's own fiscal_device_receipts row, absent = no block.
		deviceReceipt, _, devErr := repo.GetFiscalDeviceReceipt(r.Context(), saleID)
		if devErr != nil {
			deviceReceipt = nil
		}
		// ut-docs#1832: the codes of every voucher this sale issued. No new
		// return value is needed: SaleInput.VoucherIssues is a slice, and
		// CompleteSale's normalization (assigning a uuid where the code was
		// blank) writes into the SAME backing array voucherIssues points at,
		// so by now it already holds the final codes.
		var issuedVouchers []receiptVoucherIssue
		var topUps map[string]data.VoucherTopUp
		for _, v := range voucherIssues {
			if !v.TopUp {
				issuedVouchers = append(issuedVouchers, newReceiptVoucherIssue(v))
				continue
			}
			// ut-docs#4252: a top-up shows the voucher's new balance, read
			// back from the committed ledger (the same read the printed
			// receipt and every reprint use). A read error degrades to no
			// balance row, never to no receipt.
			if topUps == nil {
				topUps = map[string]data.VoucherTopUp{}
				if rows, tErr := repo.VoucherTopUpsInSale(r.Context(), saleID); tErr == nil {
					for _, t := range rows {
						topUps[t.VoucherID] = t
					}
				}
			}
			iv := receiptVoucherIssue{Code: v.VoucherID, Amount: v.Amount.Minor(), Holder: v.HolderLabel, TopUp: true}
			if t, ok := topUps[v.VoucherID]; ok {
				iv.Holder = t.HolderLabel
				iv.Balance = t.BalanceAfterMinor
				iv.HasBalance = true
				iv.At = t.CreatedAt
			}
			issuedVouchers = append(issuedVouchers, iv)
		}
		// ut-docs#6179: the issue date of each issued voucher is read back from
		// the committed row, once — the paper slip reads the same rows, so the
		// dates agree by construction. A read error leaves no date line.
		hasIssued := false
		for _, iv := range issuedVouchers {
			hasIssued = hasIssued || !iv.TopUp
		}
		if hasIssued {
			if rows, vErr := repo.VouchersIssuedInSale(r.Context(), saleID); vErr == nil {
				created := make(map[string]string, len(rows))
				for _, row := range rows {
					created[row.ID] = row.CreatedAt
				}
				for i := range issuedVouchers {
					if !issuedVouchers[i].TopUp {
						issuedVouchers[i].At = created[issuedVouchers[i].Code]
					}
				}
			}
		}
		design := receiptDesignFromSettings(r.Context(), d)
		// ut-docs#908: the customer order-tracking QR on the counter
		// receipt — gated (normal sale, setting on, Shop plan) and
		// best-effort: nil renders the receipt without it. The sale is
		// already committed, so this can never affect it.
		trackingView := receiptTrackingScreenView(r, d, receiptNo, saleInput.SaleType, locale, design)
		// ut-docs#4730: the print-only copy in the customer's language gets
		// a QR that opens the tracking page in that language too, like the
		// thermal print's (same idempotent token).
		if trackingView != nil && customerLocale != "" && customerLocale != locale && httpx.InstalledLocale(customerLocale) {
			if qr, u := orderTrackingQRView(r, d, receiptNo, customerLocale); qr != "" {
				trackingView.CustomerCopy = &receiptTrackingView{QRDataURI: qr, URL: u}
			}
		}
		// ut-docs#8255: the customer block, as on paper. The suppressed
		// (ADR-0124) case returned above, before any receipt markup.
		custName, custLines := receiptCustomerLines(r.Context(), d, design, saleID)
		receiptHTML, renderErr := renderReceipt(funcs, receiptNo, saleLines, payments, dbSubtotal, dbTax, dbTotal, d.CurrentState().TaxInclusive, discount.Minor(), discountType, discountRaw, legalBlocks, printerUnavailable, unsignedOverride, unsignedFiscalSigning, unsignedCannotSign, tseSignature, deviceReceipt,
			shopNameOrEmpty(r.Context(), d), design, tableLabelForReceipt, issuedVouchers, printerCfg.ReceiptPolicy, receiptEvidence, trackingView, customerLocale, locale, saleInput.ChargesTotal().Minor(), withDisplayNo(repo.DisplayNoByReceipt(r.Context(), receiptNo)), withTestShop(isTestShop(r.Context(), d)),
			withTaxRows(receiptTaxRowsShown(design.ShowTax, d.CurrentState().TaxRateBP, dbTax)),
			withCustomer(custName, custLines), withMethodNames(receiptMethodNames(r.Context(), repo)), withSalePaper(r.Context(), d, receiptNo, customerLocale))
		if renderErr != nil {
			printerUnavailable = true
			receiptHTML = receiptPrinterWarningHTML(funcs["T"].(func(string) string), httpx.BrowserPrintOff(r), canPerform(d, r, "settings"))
		}

		// ut-docs#6152: with printer.voucher_slip on, the browser-printed
		// receipt carries the gift slips too (print-only, each on its own
		// page), in the printed receipt's language, as paper does. Never in
		// a suppressed market (returned above); a render failure degrades
		// to no slips.
		if renderErr == nil && printerCfg.VoucherSlip && len(issuedVouchers) > 0 {
			pl := receiptPrintLocale(customerLocale, locale)
			set := browserSlipSet{Lang: pl, Dir: slipDir(pl),
				Slips: receiptBrowserSlips(pl, shopNameOrEmpty(r.Context(), d), design.Header, voucherSlipLines(design.VoucherSlipText), issuedVouchers)}
			if slips, err := renderBrowserSlips("voucher_slips_receipt", pl, set); err != nil {
				log.Printf("tender: browser voucher slips skipped: %v", err)
			} else {
				receiptHTML += string(slips)
			}
		}

		writeTenderView(receiptHTML)
	})

	// Update sale status: park, void, refund (status string expected).
	// Which moves are allowed from the sale's current status is
	// pos.UpdateSaleStatus's rule (ut-docs#3368: a completed sale can only be
	// voided; never reopened, marked refunded or completed here — 409).
	mux.HandleFunc("POST /api/pos/sale/status", func(w http.ResponseWriter, r *http.Request) {
		type In struct {
			SaleID      string `json:"saleId"`
			Status      string `json:"status"` // open|parked|voided (refunded/completed are refused)
			Reason      string `json:"reason,omitempty"`
			OverridePIN string `json:"override_pin,omitempty"`
			Approval    string `json:"approval,omitempty"` // single-use token from the refusal's error.approval (ut-docs#7140)
		}
		var in In
		// 4 KiB: the body is a few short strings; an oversize one is refused
		// before any lookup, PIN check or token mint (ut-docs#7152).
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		if in.SaleID == "" || in.Status == "" {
			http.Error(w, "saleId and status required", http.StatusBadRequest)
			return
		}
		// Voiding is a cancellation the reports count, so it
		// needs the refund permission or a manager's approval (ut-docs#3368).
		// The approval is bound, single-use and request-specific (ut-docs#7140):
		// endpoint, session user, sale, status, reason and the sale's current
		// status. API-only route (no UI calls it), so a refusal is the JSON
		// envelope with the token in error.approval; the caller re-sends the
		// same body plus "approval" and the manager PIN.
		actorID, blockedActorID, expectedFrom := getSessionUserID(r), "", ""
		if in.Status == "voided" {
			from, err := data.NewPOSRepo(d.Db).SaleStatus(r.Context(), nil, in.SaleID)
			if err != nil {
				if errors.Is(err, data.ErrSaleNotFound) {
					common.LogAndLocalizedError(w, r, http.StatusNotFound, "pos.error.sale_not_found", "pos-api", err)
					return
				}
				common.LogAndLocalizedError(w, r, http.StatusBadRequest, "pos.error.server", "pos-api", err)
				return
			}
			// An impossible move (already voided/refunded, unknown status)
			// answers 409 before any prompt, PIN check or token spend.
			if !pos.SaleStatusTransitionAllowed(from, in.Status) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, "pos.error.sale_status_transition", "pos-api", pos.ErrSaleStatusTransition)
				return
			}
			binding := approvalBinding("/api/pos/sale/status", getSessionUserID(r), []string{"refund"},
				[]elevationHiddenField{{"saleId", in.SaleID}, {"status", in.Status}, {"reason", in.Reason}}, from)
			elev, tok := checkOrElevateApproval(d, r, binding, in.OverridePIN, in.Approval, "refund")
			if elev.Outcome == needsElevation {
				writeElevationRefusalJSON(w, r, elev, tok, http.StatusForbidden)
				return
			}
			if elev.Outcome == elevated {
				actorID, blockedActorID, expectedFrom = elev.ApproverID, elev.ActorID, from
			}
		}
		if err := pos.UpdateSaleStatusFrom(r.Context(), d.Db, in.SaleID, expectedFrom, in.Status, actorID, blockedActorID, in.Reason, d.SyncPrimaryURL(r.Context()) != ""); err != nil {
			// ut-docs#944: raw Go error text (a wrapped SQL/engine error, or
			// ErrSaleNotFound's own "sale not found: <id>") used to reach the
			// operator verbatim regardless of locale. Not-found gets its own
			// key -- distinct status, distinct meaning -- everything else
			// (bad status value, DB failure) shares the generic fallback.
			if errors.Is(err, data.ErrSaleNotFound) {
				common.LogAndLocalizedError(w, r, http.StatusNotFound, "pos.error.sale_not_found", "pos-api", err)
				return
			}
			// Void refused because a voucher issued in this sale has already
			// been (partly) spent elsewhere (ut-docs#1008 review F2) — a
			// distinct, actionable refusal, not a server fault: the operator
			// needs to know WHY this specific void cannot happen.
			if errors.Is(err, data.ErrVoucherRedeemedCannotVoid) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, "pos.error.void_voucher_redeemed", "pos-api", err)
				return
			}
			// An additional till never voids a sale that sold or topped up a
			// gift voucher: the main till keeps the value (ut-docs#5133).
			if errors.Is(err, pos.ErrVoidVoucherSaleOnAdditionalTill) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, "pos.error.void_voucher_additional_till", "pos-api", err)
				return
			}
			if errors.Is(err, pos.ErrSaleStatusTransition) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, "pos.error.sale_status_transition", "pos-api", err)
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "pos.error.server", "pos-api", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

type receiptLine struct {
	Name          string
	SKU           string // only set when the receipt design shows SKUs
	StaffName     string // only set when the receipt design shows staff (ut-docs#7941)
	Qty           int
	TotalAfterTax int64
	// OrderType (ut-docs#1181, ADR-0073 Decision 7): set ONLY when the sale
	// is mixed, so a uniform sale's receipt renders exactly as before and a
	// mixed one marks each line "" (dine-in) / "takeaway" for the template.
	OrderType string
	Mixed     bool
}

type receiptPayment struct {
	Method string
	// Name is a payment plugin's method label (payment_methods.name, a T
	// key or literal); empty for a built-in or unknown id, which the
	// template shows through tenderLabel.
	Name    string
	Applied int64
	// Tendered is what the customer handed over (payments.amount): the
	// receipt line reads "Cash 30.00 / Change 8.00", as the printed copy
	// does (ut-docs#8465).
	Tendered  int64
	Change    int64
	Tip       int64
	Reference string
	// VoucherID (ut-docs#1832): the code of the tracked voucher this
	// payment debited — the customer's proof of which voucher was used.
	VoucherID string
	// MaskedPAN/AuthCode are the standard EC-receipt line (ut-docs#543) --
	// shown instead of Reference when a card-present payment supplied
	// them. Already-masked by the time it reaches here (pos.CompleteSale
	// validates this at persistence); never the full PAN.
	MaskedPAN string
	AuthCode  string
}

// receiptVoucherIssue is the receipt's view of one voucher this sale
// issued (ut-docs#1832): the FINAL code — the operator's preprinted one, or
// the uuid pos.CompleteSale generated for a blank code — and its face
// value. The receipt is the only place a generated code is ever shown, so
// this block is what lets the customer actually spend it later.
type receiptVoucherIssue struct {
	Code   string
	Amount int64
	Holder string // who it is for (ut-docs#4224); empty = no row
	// TopUp (ut-docs#4252): Amount was added to this existing voucher;
	// Balance (when HasBalance) is its balance right after.
	TopUp      bool
	Balance    int64
	HasBalance bool
	// SinglePurpose (ut-docs#5739): taxed into the subtotal, so NOT part of
	// the "Vouchers issued" liability row.
	SinglePurpose bool
	// At is the stored created_at of the voucher row (issued) or its top_up row
	// (top-up): the slip's date line. "" = no line (ut-docs#6179).
	At string
}

// newReceiptVoucherIssue maps a non-top-up voucher issue of the sale being
// tendered to its receipt entry. SinglePurpose (ut-docs#5739) keeps a taxed
// single-purpose voucher out of the "Vouchers issued" liability row.
func newReceiptVoucherIssue(v pos.VoucherIssueInput) receiptVoucherIssue {
	return receiptVoucherIssue{Code: v.VoucherID, Amount: v.Amount.Minor(), Holder: v.HolderLabel, SinglePurpose: v.Purpose == data.VoucherPurposeSingle}
}

// receiptVoucherIssueTotal is the on-screen "Vouchers issued" amount: the
// multi-purpose face value (top-ups included), mirroring computeSaleTotals.
func receiptVoucherIssueTotal(issued []receiptVoucherIssue) int64 {
	var total int64
	for _, iv := range issued {
		if !iv.SinglePurpose {
			total += iv.Amount
		}
	}
	return total
}

type receiptLegalBlock struct {
	PluginID      string
	PluginName    string
	PluginVersion string
	Priority      int
	Lines         []string
}

// receiptTSEView is the template's view of a sale's recorded §6 KassenSichV
// TSE evidence (ut-docs#585) — built in renderReceipt from the persisted
// fiscal_tse_signatures row, nil when the sale has none (the template then
// renders no TSE block at all, never placeholders).
type receiptTSEView struct {
	TransactionNumber  int64
	SignatureCounter   int64
	SerialNumber       string
	StartTime          string
	LogTime            string
	Signature          string
	SignatureAlgorithm string
	// Simulator is true only for a dev-build simulator card (never in a
	// release build): the receipt then says it is a test signature.
	Simulator bool
}

// receiptFiscalView is the template's view of the signer's contract 1.10.0
// `receipt` object (ut-docs#2880) — built in renderReceipt from the persisted
// fiscal_receipt_evidence row, nil when the sale has none (no QR, no lines).
type receiptFiscalView struct {
	Lines []string
	// QRDataURI is a data:image/png;base64 URI of the QR encoding the
	// signer's stored qr_payload verbatim (same inline-embed pattern as
	// settings_page.go's claim QR); empty if there is no payload or encoding
	// failed, in which case only the lines render.
	//
	// ut-docs#906: must be template.URL, not string. receipt.html renders
	// this via html/template (this file switched from text/template to
	// html/template in the same fix — text/template applied NO escaping
	// at all to any receipt field, not just this one). html/template's
	// contextual auto-escaper treats a plain string in an <img src="…">
	// position as an untrusted URL and strips any non-http(s)/mailto
	// scheme — including data: — down to the safe placeholder
	// "#ZgotmplZ". template.URL is the package's own signal that this
	// value was constructed here, not from user input, and is safe to
	// emit as-is.
	QRDataURI template.URL
}

type receiptTemplateConfig struct {
	LegalText  string   `json:"legal_text"`
	LegalLines []string `json:"legal_lines"`
	Priority   int      `json:"priority"`
}

func loadReceiptLegalBlocks(ctx context.Context, db *sql.DB, completedAt time.Time) ([]receiptLegalBlock, error) {
	entries, err := data.NewPluginRepo(db).ListReceiptTemplates(ctx)
	if err != nil {
		return nil, err
	}
	var repo = data.NewPluginRepo(db)
	// ut-docs#1323: one batched lookup for every receipt-template plugin's
	// version-at-completedAt, instead of one GetPluginVersionAt round trip
	// per entry below — this ran on every completed sale. Fetched for every
	// entry's PluginID up front (some may still get filtered out by the
	// config/lines checks below), which is harmless: it costs nothing extra
	// query-wise and keeps this a single batched call regardless of how
	// many entries survive filtering.
	var versionAt map[string]string
	if !completedAt.IsZero() {
		ids := make([]string, len(entries))
		for i, entry := range entries {
			ids[i] = entry.PluginID
		}
		versionAt, _ = repo.GetPluginVersionsAt(ctx, ids, completedAt)
	}
	var blocks []receiptLegalBlock
	for _, entry := range entries {
		var cfg receiptTemplateConfig
		if entry.ConfigJSON != "" {
			if err := json.Unmarshal([]byte(entry.ConfigJSON), &cfg); err != nil {
				continue
			}
		}
		lines := normalizeLegalLines(cfg.LegalText, cfg.LegalLines)
		if len(lines) == 0 {
			continue
		}
		priority := cfg.Priority
		if priority == 0 {
			priority = entry.SortOrder
		}
		version := entry.PluginVersion
		if v, ok := versionAt[entry.PluginID]; ok && v != "" {
			version = v
		}
		blocks = append(blocks, receiptLegalBlock{
			PluginID:      entry.PluginID,
			PluginName:    entry.PluginName,
			PluginVersion: version,
			Priority:      priority,
			Lines:         lines,
		})
	}
	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].Priority != blocks[j].Priority {
			return blocks[i].Priority < blocks[j].Priority
		}
		if blocks[i].PluginID != blocks[j].PluginID {
			return blocks[i].PluginID < blocks[j].PluginID
		}
		return blocks[i].PluginVersion < blocks[j].PluginVersion
	})
	return blocks, nil
}

func normalizeLegalLines(text string, lines []string) []string {
	var out []string
	for _, line := range lines {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if strings.TrimSpace(text) == "" {
		return out
	}
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// receiptPolicy (ADR-0089) is the shop's resolved receipt policy: "ask"
// renders the "would you like a receipt?" prompt above the action row;
// "always"/"never" (or "") render the receipt exactly as before.
// receiptOpt adds an optional field to the receipt view model.
type receiptOpt func(map[string]any)

// withTestShop marks the receipt of a test (sandbox) shop (ADR-0204,
// ut-docs#8080): the template prints the TEST line top and bottom, in the
// screen copy and the browser-print copy. Off leaves the view model, and so
// the HTML, exactly as before.
func withTestShop(on bool) receiptOpt {
	return func(m map[string]any) {
		if on {
			m["TestShop"] = true
		}
	}
}

// withMethodNames gives a payment plugin's method its own name on the
// payment line (booking tester round 2: the receipt printed the plugin
// method's raw id). names maps a method id to its payment_methods label; built-in
// ids keep tenderLabel's locale text.
func withMethodNames(names map[string]string) receiptOpt {
	return func(m map[string]any) {
		ps, _ := m["Payments"].([]receiptPayment)
		for i := range ps {
			if _, builtin := httpx.PaymentMethodKey(ps[i].Method); builtin {
				continue
			}
			if n := strings.TrimSpace(names[ps[i].Method]); n != "" && n != ps[i].Method {
				ps[i].Name = n
			}
		}
	}
}

// receiptMethodNames is every payment method's label by id, active or not (a
// reprint after the plugin was turned off keeps the name, as the journal
// does), for withMethodNames; a read error leaves the raw ids (never fails a
// receipt).
func receiptMethodNames(ctx context.Context, repo *data.POSRepo) map[string]string {
	names, err := repo.PaymentMethodNames(ctx)
	if err != nil {
		return nil
	}
	return names
}

// withDisplayNo sets the order number (ut-docs#6663): shown large above the
// receipt number, in the screen copy and the browser-print copy alike.
func withDisplayNo(no string) receiptOpt {
	return func(m map[string]any) { m["DisplayNo"] = no }
}

// withTaxRows sets whether the Subtotal and Tax rows show, the answer of
// receiptTaxRowsShown (ut-docs#8894). Without it they follow the designer's
// show-tax flag, which alone still gates the vouchers-issued row.
func withTaxRows(show bool) receiptOpt {
	return func(m map[string]any) { m["TaxRows"] = show }
}

// withCustomer (ut-docs#8255): the customer block, same content and order as
// the paper Meta block (buildReceiptDocIn). Empty name: no block.
func withCustomer(name string, lines []string) receiptOpt {
	return func(m map[string]any) {
		if name == "" {
			return
		}
		m["CustomerName"] = name
		m["CustomerLines"] = lines
	}
}

func renderReceipt(funcs template.FuncMap, receiptNo string, lines []pos.SaleLineInput, payments []pos.PaymentInput, subtotal, taxTotal, total int64, taxInclusive bool, saleDiscount int64, saleDiscountType string, saleDiscountRaw int64, legalBlocks []receiptLegalBlock, printerUnavailable bool, unsignedOverride bool, unsignedFiscalSigning bool, unsignedCannotSign bool, tseSignature *data.FiscalTSESignature, deviceReceipt *data.FiscalDeviceReceipt, storeName string, design receiptDesign, tableLabel string, issuedVouchers []receiptVoucherIssue, receiptPolicy string, receiptEvidence *data.FiscalReceiptEvidence, tracking *receiptTrackingView, customerLocale, screenLocale string, serviceCharge int64, opts ...receiptOpt) (string, error) {
	// ut-docs#6154: receipt.html reads browserprintoff/allowed; a hand-built
	// funcs map (tests, other callers) gets the "browser print on" defaults.
	if _, ok := funcs["browserprintoff"]; !ok {
		funcs = maps.Clone(funcs)
		funcs["browserprintoff"] = func() bool { return false }
	}
	if _, ok := funcs["allowed"]; !ok {
		funcs = maps.Clone(funcs)
		funcs["allowed"] = func(string) bool { return false }
	}
	// Fixed file set, parsed once and cloned per call thereafter
	// (ut-docs#1320) — this runs on every completed sale.
	t, err := httpx.ClonedTemplate("pages.renderReceipt", "receipt.html", funcs,
		"ui/partials/receipt.html",
		"ui/partials/receipt_auto_reset.html",
	)
	if err != nil {
		return "", err
	}
	mixed := false
	{
		dine, take := false, false
		for _, l := range lines {
			if pos.NormalizeLineOrderType(l.OrderType) == pos.OrderTypeTakeaway {
				take = true
			} else {
				dine = true
			}
		}
		mixed = dine && take
	}
	var rlines []receiptLine
	for _, l := range lines {
		lineBase := pos.AmountForQuantity(l.UnitPrice, l.Qty)
		lineNet := lineBase.Sub(l.LineDiscount)
		lineTax, _ := pos.ComputeTaxBasisPoints(lineNet, l.TaxRateBasisPoints, taxInclusive)
		lineTotal := lineNet
		if !taxInclusive {
			lineTotal = lineTotal.Add(lineTax)
		}
		rl := receiptLine{
			Name:          l.Name,
			Qty:           int(l.Qty),
			TotalAfterTax: lineTotal.Minor(),
			Mixed:         mixed,
			OrderType:     pos.NormalizeLineOrderType(l.OrderType),
		}
		if design.ShowSKU {
			rl.SKU = l.SKU
		}
		if design.ShowStaff {
			rl.StaffName = l.StaffName
		}
		rlines = append(rlines, rl)
	}
	var paymentViews []receiptPayment
	for _, p := range payments {
		applied := p.Amount.Sub(p.ChangeGiven)
		if applied.IsNegative() {
			applied = 0
		}
		paymentViews = append(paymentViews, receiptPayment{
			Method:    p.MethodID,
			Applied:   applied.Minor(),
			Tendered:  p.Amount.Minor(),
			Change:    p.ChangeGiven.Minor(),
			Tip:       p.TipAmount.Minor(),
			Reference: p.Reference,
			VoucherID: p.VoucherID,
			MaskedPAN: p.MaskedPAN,
			AuthCode:  p.AuthCode,
		})
	}
	// ut-docs#585: the sale's recorded §6 KassenSichV evidence, when any —
	// nil renders no block at all. Text lines only since ut-docs#2880: the
	// QR now comes from the signer's own stored payload (fiscalView below).
	var tseView *receiptTSEView
	if tseSignature != nil {
		tseView = &receiptTSEView{
			TransactionNumber:  tseSignature.TransactionNumber,
			SignatureCounter:   tseSignature.SignatureCounter,
			SerialNumber:       tseSignature.SerialNumber,
			StartTime:          tseSignature.StartTime,
			LogTime:            tseSignature.LogTime,
			Signature:          tseSignature.Signature,
			SignatureAlgorithm: tseSignature.SignatureAlgorithm,
			Simulator:          isSimulatorSerial(tseSignature.SerialNumber),
		}
	}
	// ut-docs#2880: the signer's receipt object (contract 1.10.0), when any —
	// the QR encodes the STORED qr_payload verbatim (core never builds one),
	// the lines render under the fiscal block. The embed mirrors
	// settings_page.go's claim-QR pattern (qrcode.Encode → base64 PNG data
	// URI); an encode failure degrades to lines only, never fails the receipt.
	var fiscalView *receiptFiscalView
	if receiptEvidence != nil {
		fiscalView = &receiptFiscalView{Lines: receiptEvidence.Lines}
		if receiptEvidence.QRPayload != "" {
			if png, err := qrcode.Encode(receiptEvidence.QRPayload, qrcode.Medium, 140); err == nil {
				fiscalView.QRDataURI = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
			}
		}
	}
	// ut-docs#5739: the multi-purpose face value in Total but in neither
	// Subtotal nor TaxTotal (same rule as pos computeSaleTotals).
	voucherIssueTotal := receiptVoucherIssueTotal(issuedVouchers)
	// ut-docs#8465: the change to hand back, shown big above the receipt.
	var changeDue int64
	for _, p := range payments {
		changeDue += p.ChangeGiven.Minor()
	}
	data := map[string]any{
		"ChangeDue":         changeDue,
		"DisplayNo":         "",
		"ReceiptNo":         receiptNo,
		"Lines":             rlines,
		"VoucherIssueTotal": voucherIssueTotal,
		// ADR-0073 Decision 7: a mixed sale shows a Mixed header line and a
		// per-line marker; uniform sales render exactly as before.
		"MixedOrder":         mixed,
		"Payments":           paymentViews,
		"IssuedVouchers":     issuedVouchers,
		"Subtotal":           subtotal,
		"TaxTotal":           taxTotal,
		"SaleDiscount":       saleDiscount,
		"SaleDiscountType":   saleDiscountType,
		"SaleDiscountRaw":    saleDiscountRaw,
		"ServiceCharge":      serviceCharge,
		"Total":              total,
		"LegalBlocks":        legalBlocks,
		"PrinterUnavailable": printerUnavailable,
		// ADR-0048: a sale completed during an active TSE-override window
		// carries a receipt line marking it as taken during a documented
		// TSE-failure window.
		"UnsignedOverride": unsignedOverride,
		// ADR-0044 proceed-and-declare: a sale whose fiscal.sign.ask
		// dispatch failed (or was skipped known-offline) carries a visible
		// outage notice — the gap must never look like a normal sale.
		"UnsignedFiscalSigning": unsignedFiscalSigning,
		// ut-docs#835: a sale whose signer explicitly declared it CANNOT be
		// signed as presented (a property of the sale's own data, not a
		// connectivity problem) gets its own notice, worded accordingly —
		// mutually exclusive with UnsignedFiscalSigning above.
		"UnsignedCannotSign": unsignedCannotSign,
		// ut-docs#585: recorded TSE signing evidence — nil means no block.
		"TSESignature": tseView,
		// ut-docs#2880: the signer's receipt QR + lines — nil means neither.
		"FiscalReceipt": fiscalView,
		// Fiscal DEVICE receipt (Turkey's YN ÖKC, fiscal_device_hook.go):
		// the device printed the legal receipt; this copy shows its
		// receipt number, serial and Z counter so the two can be matched.
		// nil means no block — factual data display, no compliance claim
		// (ADR-0040).
		"DeviceReceipt": deviceReceipt,
		// Receipt design (docs: receipt-designer.md): the on-screen copy
		// follows the same owner-styled design as the thermal print.
		"StoreName": storeName,
		// TableLabel (ut-docs#820, ADR-0054): the dining table this sale was
		// served at, resolved server-side before the basket was reset — ""
		// when no table was assigned, guarded by {{ if .TableLabel }} in the
		// template.
		"TableLabel": tableLabel,
		// ReceiptPolicy (ADR-0089): "ask" shows the paper-or-none prompt
		// above the action row. The sale is already committed by the time
		// this renders, so neither answer can affect it.
		"ReceiptPolicy": receiptPolicy,
		"DesignHeader":  design.Header,
		"LogoURL":       receiptLogoURL(design),
		"LogoAlign":     design.LogoAlign,
		"DesignFooter":  design.Footer,
		"DesignVAT":     receiptVATLine(design, screenLocale),
		"ShowTax":       design.ShowTax,
		"TaxRows":       design.ShowTax, // withTaxRows overrides
		"ShowBarcode":   design.ShowBarcode,
		// ut-docs#908: the customer order-tracking QR — nil means no block.
		"Tracking": tracking,
		// ut-docs#4714: the Print buttons carry it (data-customer-locale).
		"CustomerLocale": customerLocale,
	}
	for _, o := range opts {
		o(data)
	}
	// Owner 2026-12-16: with the paper (withSalePaper) the screen shows the
	// receipt exactly as it prints; its browser-print copy, if any, is the
	// customer-language paper withSalePaper built.
	if _, paper := data["Paper"]; paper {
		customerLocale = ""
	}
	// ut-docs#4730: a receipt printed through the browser's print dialog is
	// the page itself, so a self-order customer's pick (installed, and not
	// the screen's language) rides along as a second, print-only copy of the
	// receipt body in their language. A failure degrades to the screen copy
	// only, never to no receipt.
	if customerLocale != "" && customerLocale != screenLocale && httpx.InstalledLocale(customerLocale) {
		if copyHTML, perr := renderReceiptPrintCopy(customerLocale, data); perr != nil {
			log.Printf("receipt print copy (%s) skipped: %v", customerLocale, perr)
		} else {
			data["PrintCopy"] = copyHTML
			data["PrintCopyLocale"] = customerLocale
			data["PrintCopyDir"] = map[bool]string{true: "rtl", false: "ltr"}[httpx.IsRTL(customerLocale)]
		}
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "receipt", data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// renderReceiptPrintCopy executes the receipt's customer-facing body in the
// given locale (ut-docs#4730).
func renderReceiptPrintCopy(locale string, data map[string]any) (template.HTML, error) {
	if tv, ok := data["Tracking"].(*receiptTrackingView); ok && tv != nil && tv.CustomerCopy != nil {
		copyData := make(map[string]any, len(data))
		for k, v := range data {
			copyData[k] = v
		}
		copyData["Tracking"] = tv.CustomerCopy
		data = copyData
	}
	t, err := httpx.ClonedTemplate("pages.renderReceipt", "receipt.html", httpx.FuncsFor(locale),
		"ui/partials/receipt.html",
		"ui/partials/receipt_auto_reset.html",
	)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "receipt_body", data); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil //nolint:gosec // output of an html/template execution
}

func looksLikeCustomerCode(code string) bool {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "" {
		return false
	}
	if strings.HasPrefix(c, "CUST") || strings.HasPrefix(c, "LOY-") {
		return true
	}
	if strings.HasPrefix(c, "LOY") && len(c) > 3 {
		next := c[3]
		return next >= '0' && next <= '9'
	}
	return false
}

// looksLikeVoucherCode reports whether code is a Gutschein (voucher)
// barcode rather than a product or customer scan (ut-docs#1833, ADR-0059
// companion): a case-insensitive "GS-" prefix match, same style as
// looksLikeCustomerCode above. Voucher ids are operator-supplied free text
// (data.POSRepo.CreateVoucher never generates one) -- fixtures across this
// codebase already use "GS-" as the convention ("GS" = Gutschein).
//
// Why checking this before item resolution is provably safe against a real
// product/customer scan: looksLikeCustomerCode's own prefixes are
// CUST*/LOY-/LOY<digit>, none of which start "GS-", so the two can never
// both match the same code; and every catalog barcode symbology this till
// accepts (catimport/barcode/registry.go -- EAN13/EAN8/UPCA/UPCE/GTIN14 and
// the two weight-embedded GS1 variants) is PURELY NUMERIC, so none of them
// can ever start with the letters "GS-" either. Only CODE128/CODE39/
// INTERNAL_PLU admit free text at all, and a shop configuring one of those
// is already expected to keep its own item codes clear of the CUST/LOY-
// prefixes above; avoiding "GS-" the same way is the same existing
// convention, not a new constraint this card introduces.
//
// Symbology recommendation for GENERATING a voucher barcode (ut-docs#1833,
// the companion #1832 issuing-UI card): CODE128. Every purely-numeric GS1
// symbology already registered (EAN13/EAN8/UPCA/UPCE/GTIN14, and the two
// weight-embedded variants) cannot encode an alphanumeric code like
// "GS-1234" at all -- a numeric-only symbology would force voucher ids to
// be digits, losing the human-readable "GS-" convention this whole scan
// branch relies on. CODE128 is the one registered symbology that both
// accepts free-text alphanumeric input AND prints compactly at
// receipt-printer resolution (CODE39, the other alphanumeric option in the
// registry, needs roughly twice the width per character for the same data
// -- a poor fit for a small voucher/gift-card slip).
// isDeviceScanSource reports whether a /api/pos/scan post came from a
// hardware (wedge) scanner or the camera — app.js's utScan.submit sets
// src=scanner|camera on the scan form (ut-docs#4342).
func isDeviceScanSource(src string) bool {
	return src == "scanner" || src == "camera"
}

func looksLikeVoucherCode(code string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(code)), "GS-")
}

// publishSaleCompleted loads the authoritative sale snapshot and publishes a
// "sale.completed" event for integration plugins (ERP/accounting connectors).
// Best-effort: any error is swallowed so it never affects the tender path
// (offline-first — dispatch is non-blocking on the event bus).
func publishSaleCompleted(ctx context.Context, d *common.Deps, saleID string) {
	detail, ok, err := data.NewPOSRepo(d.Db).GetSaleDetailByID(ctx, saleID)
	if err != nil || !ok {
		return
	}
	_, _ = plugins.SharedBus(d.Db).PublishSaleCompleted(ctx, saleCompletedEventFor(detail))
	// The cloud link's live view (ADR-0117 §4/§8): a summary frame while a
	// my. viewer watches; never blocks, dropped when the link is down.
	// "" till_id: this device completed the sale.
	publishCloudLinkSale(d, detail, "")
}

// saleCompletedEventFor maps the persisted sale snapshot to the stable
// sale.completed contract (internal/plugins/ipc.go). Pure, so the mapping —
// including ADR-0073's derived header + per-line order types — is unit-
// testable without a live plugin bus.
func saleCompletedEventFor(detail data.SaleDetail) plugins.SaleCompletedEvent {
	ev := plugins.SaleCompletedEvent{
		SaleID:        detail.ID,
		ReceiptNo:     detail.ReceiptNo,
		SaleType:      detail.SaleType,
		OrderType:     detail.OrderType,
		Currency:      detail.Currency,
		SubtotalCents: detail.Subtotal,
		DiscountCents: detail.DiscountTotal,
		TaxCents:      detail.TaxTotal,
		TotalCents:    detail.Total,
		CashierID:     detail.CashierID,
		CompletedAt:   time.Now().UTC(),
	}
	for _, l := range detail.Lines {
		ev.LineItems = append(ev.LineItems, plugins.SaleLineItem{
			ItemID:         l.ItemID,
			VariantID:      l.VariantID,
			SKU:            l.SKU,
			Name:           l.Name,
			Quantity:       l.Qty,
			UnitPriceCents: l.UnitPrice,
			DiscountCents:  l.LineDiscount,
			TaxRateBP:      l.TaxRateBP,
			TaxCents:       l.TaxAmount,
			TotalCents:     l.LineTotal,
			OrderType:      l.OrderType,
			Ref:            l.PluginRef,
			RefPlugin:      l.PluginRefBy,
			LineID:         l.ID,
			StaffID:        l.StaffID,
			StaffName:      l.StaffName,
		})
	}
	for i, p := range detail.Payments {
		if i == 0 {
			ev.PaymentMethod = p.Method
		}
		ev.Payments = append(ev.Payments, plugins.SalePayment{
			Method:      p.Method,
			AmountCents: p.Amount,
			Reference:   p.Reference,
			MaskedPAN:   p.MaskedPAN,
			AuthCode:    p.AuthCode,
			TerminalID:  p.TerminalID,
			TraceID:     p.TraceID,
		})
	}
	return ev
}

// publishStockAdjusted publishes a single "stock.adjusted" event for
// integration plugins (ERP/inventory connectors — ADR-0014). Best-effort and
// NON-BLOCKING: any error is swallowed and dispatch is non-blocking on the bus,
// so it never delays or fails the underlying sale/refund/adjustment
// (offline-first). A zero delta is ignored.
func publishStockAdjusted(ctx context.Context, d *common.Deps, ev plugins.StockAdjustedEvent) {
	if ev.DeltaQty == 0 {
		return
	}
	if ev.AdjustedAt.IsZero() {
		ev.AdjustedAt = time.Now().UTC()
	}
	_, _ = plugins.SharedBus(d.Db).PublishStockAdjusted(ctx, ev)
}

// publishStockAdjustedForSale emits one stock.adjusted per line for a completed
// sale or return, mirroring the signed stock movement CompleteSale wrote (a
// sale takes stock out → negative delta; a return puts it back → positive).
// Best-effort/non-blocking, per publishStockAdjusted.
func publishStockAdjustedForSale(ctx context.Context, d *common.Deps, in pos.SaleInput) {
	reason := "sale"
	if in.SaleType == "return" {
		reason = "refund"
	}
	for _, l := range in.Lines {
		delta := l.Qty
		if in.SaleType == "sale" {
			delta = -delta
		}
		publishStockAdjusted(ctx, d, plugins.StockAdjustedEvent{
			ItemID:    l.ItemID,
			VariantID: l.VariantID,
			SKU:       l.SKU,
			DeltaQty:  delta,
			Reason:    reason,
			Location:  l.LocationID,
		})
	}
}

// stockMovementReason maps a stock_movements type to the stock.adjusted reason.
func stockMovementReason(movementType string) string {
	switch movementType {
	case "receive":
		return "received"
	case "adjust":
		return "adjustment"
	default:
		return movementType
	}
}

// legCurrency is the leg's own currency, else the sale's — the same rule
// pos.CompleteSale applies when it persists a payment row.
func legCurrency(p pos.PaymentInput, saleCurrency string) string {
	if p.Currency != "" {
		return p.Currency
	}
	return saleCurrency
}

// reversalRequestIDPrefix starts every reversal's refund event id. A client
// refund_attempt_id may not start with it (refund_page.go).
const reversalRequestIDPrefix = "reversal:"

// reversalRequestID is the refund event id for reversing the leg authorized
// as authReqID: the same on every re-send, so the provider sees one request
// (ut-docs#1762, ut-docs#6601). "" keeps the fresh id when there is none.
func reversalRequestID(authReqID string) string {
	if authReqID == "" {
		return ""
	}
	return reversalRequestIDPrefix + authReqID
}

// reversePaymentLegs sends back every captured leg of a tender that is being
// abandoned or refused after authorize (ADR-0136 Decision 2, ut-docs#6602):
// the existing blocking payment.<key>.refund event, with the base refund
// payload plus two additive fields — reversal:true and authorize_request_id.
// The amount is the leg's own captured Amount (the payload's amount plus a
// reader-reported tip), never recomputed. A method with no .refund
// subscriber is a clean no-op. A failed or timed-out reversal is warned into
// the Problems ring (masked ref) and counted in the return value; it never
// changes the caller's outcome.
func reversePaymentLegs(ctx context.Context, d *common.Deps, legs []pos.CapturedLeg, what string) (failed int) {
	failed, _ = reversePaymentLegsDetail(ctx, d, legs, what)
	return failed
}

// reversePaymentLegsDetail is reversePaymentLegs that also counts the failed
// legs refused because this till cannot refund a card tap (mainOnly, a subset
// of failed): an additional till never sends a tap refund; the main till does
// it (ADR-0198 Amendment 2026-11-23). The refused leg takes the ordinary
// failed-reversal path (journal row, Problems log) with nothing sent.
func reversePaymentLegsDetail(ctx context.Context, d *common.Deps, legs []pos.CapturedLeg, what string) (failed, mainOnly int) {
	for _, leg := range legs {
		if tapRefundMainOnly(ctx, d, leg.MethodID) {
			failed++
			mainOnly++
			// ut-docs#6653 slice 3: reverse_failed may only follow reversing
			// (Decision 9.2), so the refused leg opens its chain first; nothing
			// is sent. Without it the leg stayed captured and was never listed.
			journalReversal(ctx, d, leg, data.LegReversing, "")
			journalReversal(ctx, d, leg, data.LegReverseFailed, data.LegReasonMainTillOnly)
			logging.L().Warnf("%s, but this additional till cannot return a card tap — method %q, amount %s, authorize_request_id %s, transaction_ref %s: refund it on the main till (ADR-0198 Amendment 2026-11-23)", what, leg.MethodID, httpx.FormatMoneyCode(leg.Amount.Minor(), leg.Currency), leg.RequestID, maskTxnRef(leg.TransactionRef))
			continue
		}
		// ut-docs#6653: reversing is journaled before the send, the outcome
		// after it. Best effort: the live in-memory reversal always goes ahead.
		journalReversal(ctx, d, leg, data.LegReversing, "")
		// The live send is always attempt 1, whatever the journal holds: a
		// re-send of a first send that timed out at the provider must carry
		// the same key, or the provider cannot dedupe it (ut-docs#6653 F4).
		if _, err := sendLegReversal(ctx, d, leg, 1); err != nil {
			failed++
			journalReversal(ctx, d, leg, data.LegReverseFailed, data.LegReasonReversalFailed)
			logging.L().Warnf("%s, but reversing captured payment FAILED — method %q, amount %s, authorize_request_id %s, transaction_ref %s: %v — check the payment provider and refund manually if the capture stands (ADR-0136, ut-docs#3309, #6602)", what, leg.MethodID, httpx.FormatMoneyCode(leg.Amount.Minor(), leg.Currency), leg.RequestID, maskTxnRef(leg.TransactionRef), err)
			continue
		}
		journalReversal(ctx, d, leg, data.LegReversed, "")
	}
	return failed, mainOnly
}

// reversalRefundKey is the broker idempotency key of the n-th send of a
// leg's reversal: refund:reversal:<authorize request id>:<n>. A live send is
// always 1; a manager's Retry is the leg's count of reversing rows (>= 2).
func reversalRefundKey(requestID string, n int) string {
	return "refund:reversal:" + requestID + ":" + strconv.Itoa(n)
}

// reversalEventID is the refund event id of the n-th send: reversalRequestID
// for the first (and every live) send, reversal:<id>:<n> from a Retry on, so a
// provider that stores a failed answer under the event id does not replay it
// (ut-docs#6653 F2, payment-provider-contract.md).
func reversalEventID(requestID string, n int) string {
	if n <= 1 || requestID == "" {
		return reversalRequestID(requestID)
	}
	return reversalRequestID(requestID) + ":" + strconv.Itoa(n)
}

// sendLegReversal dispatches the Decision 2 reversal of one captured leg: the
// blocking payment.<key>.refund event, with the base refund payload plus
// reversal:true and authorize_request_id, the leg's own exact amount and
// full reference. dispatched is false when no plugin subscribes to the
// method's refund event (nothing was sent): the live path ignores that as it
// always did, a Retry treats it as a failure.
func sendLegReversal(ctx context.Context, d *common.Deps, leg pos.CapturedLeg, n int) (dispatched bool, err error) {
	amount := leg.Amount
	payload := map[string]any{
		"method":               leg.MethodID,
		"amount":               amount.Minor(),
		"currency":             leg.Currency,
		"reversal":             true,
		"authorize_request_id": leg.RequestID,
	}
	if leg.ReaderRef != "" {
		// ut-docs#6566: one leg, so the reader is unambiguous at the top
		// level too; additive, a plugin that ignores it keeps working.
		payload["reader_id"] = leg.ReaderRef
	}
	if leg.TransactionRef != "" {
		op := map[string]any{
			"transaction_ref": leg.TransactionRef,
			"amount":          amount.Minor(),
			"tip_amount":      leg.TipAmount.Minor(),
		}
		if leg.ReaderRef != "" {
			op["reader_id"] = leg.ReaderRef
		}
		payload["original_payments"] = []map[string]any{op}
	}
	// ut-docs#6455: a tap leg's reversal is bound to its PaymentIntent and
	// to exactly the amount it captured.
	refundCtx := tapRefundContext(ctx, d, leg.MethodID, leg.TransactionRef, amount.Minor(), leg.Currency, reversalRefundKey(leg.RequestID, n))
	_, dispatched, err = blockingPaymentEventDispatch(refundCtx, d, leg.MethodID, "refund", reversalEventID(leg.RequestID, n), payload)
	return dispatched, err
}

// isISO4217Code reports whether c is three uppercase ASCII letters.
func isISO4217Code(c string) bool {
	if len(c) != 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return false
		}
	}
	return true
}

// writeForbiddenJSON answers a non-HTMX caller that lacks a gated permission
// and so cannot answer a PIN prompt (ut-docs#5416, #6858).
func writeForbiddenJSON(w http.ResponseWriter, locale, key string) {
	writeJSON(w, http.StatusForbidden, map[string]any{"data": nil, "error": map[string]string{
		"code": "forbidden", "message": httpx.T(locale, key),
	}})
}

// lineSnapshotTestHook (tests only, ut-docs#5417) runs in /api/pos/line
// between reading the line and applying the change, so a test can land a
// concurrent writer in exactly that window. Tests that set it must not run
// in parallel.
var lineSnapshotTestHook func()

// saleDiscountTestHook (tests only, ut-docs#6858) runs in /api/pos/discount
// between the gate's read of the sale discount and the compare-and-set apply,
// so a test can land a promo scan in exactly that window. Tests that set it
// must not run in parallel.
var saleDiscountTestHook func()

// tenderDiscountTestHook (tests only, ut-docs#6858) runs in /api/pos/tender
// right after the discount gate, so a test can change the engine's sale
// discount between the gate and the audit. Tests that set it must not run in
// parallel.
var tenderDiscountTestHook func()

// maskTxnRef keeps only the last 4 characters of a provider reference for
// logs (ut-docs#6606), like the plugins' maskRef.
func maskTxnRef(ref string) string {
	if ref == "" {
		return `""`
	}
	if len(ref) <= 4 {
		return "…"
	}
	return "…" + ref[len(ref)-4:]
}

// parseFormTip reads the tip fields of a form-encoded quick-pay leg: tip_bp (a
// percent in basis points, 0..10000) and tip (minor units, >= 0). Empty fields
// mean no tip. ok is false for a malformed or out-of-range value. When both are
// set the typed amount wins and the percent is dropped.
func parseFormTip(bpRaw, minorRaw string) (bp, minor int64, ok bool) {
	parse := func(raw string, max int64) (int64, bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return 0, true
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 || v > max {
			return 0, false
		}
		return v, true
	}
	var okBP, okMinor bool
	bp, okBP = parse(bpRaw, 10000)
	minor, okMinor = parse(minorRaw, math.MaxInt64/4)
	if !okBP || !okMinor {
		return 0, 0, false
	}
	if minor > 0 {
		bp = 0
	}
	return bp, minor, true
}

// resetApprovalExtras (ut-docs#7096) is everything New sale would destroy that
// from_lines/from_total do not pin: each line's identity and value, the
// add-by-hand lines, the sale discount and the table. One element per field.
func resetApprovalExtras(snap pos.BasketSnapshot) []string {
	var out []string
	for _, l := range snap.Lines {
		out = append(out, "line", l.LineKey, l.SKU,
			strconv.FormatFloat(l.Qty, 'f', -1, 64),
			strconv.FormatInt(l.PriceCents.Minor(), 10),
			strconv.FormatInt(l.LineDiscount.Minor(), 10))
	}
	for _, h := range snap.AddByHand {
		out = append(out, "hand", h.Name, strconv.FormatFloat(h.Qty, 'f', -1, 64),
			strconv.Itoa(len(h.Modifiers)))
		out = append(out, h.Modifiers...)
	}
	out = append(out, "sale_discount", snap.DiscountType,
		strconv.FormatInt(snap.DiscountValue.Minor(), 10),
		strconv.FormatInt(snap.DiscountPercentBP, 10),
		"table", snap.TableID)
	return out
}

// lineTargetDetail (ut-docs#7096): key wins over code (the handlers act on
// the key), so an unbound code never lands in an audit row.
func lineTargetDetail(key, code string) map[string]any {
	if key != "" {
		return map[string]any{"key": key}
	}
	return map[string]any{"key": "", "code": code}
}

// withDetail adds key/value pairs to m and returns it.
func withDetail(m map[string]any, kv ...any) map[string]any {
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// authorizeOutcomeUnknown reports whether a failed authorize says nothing about
// the money: the handler was killed at its deadline (it may have left a live
// request at the provider, review T1 2026-12-17) or crashed, or the tender is already
// locked and the failure was not a plugin answer.
func authorizeOutcomeUnknown(err error, lockedNoAnswer bool) bool {
	return lockedNoAnswer || errors.Is(err, plugins.ErrHandlerKilled) || errors.Is(err, plugins.ErrHandlerCrashed)
}

// paymentVerdicts are the decline codes that say how the payment itself ended.
// On a sale locked on an unknown payment only these free it: any other code
// ("could not be sent", "not set up", a word core does not know) is about the
// repeat and proves nothing about the FIRST call. The same goes for a decline
// without a code. reader_timeout and payment_failed are not here: a plugin also
// sends them when the provider reports a lost connection or gives no reason.
// A plugin that has the proof says so with not_charged.
var paymentVerdicts = map[string]bool{
	"declined": true, "cancelled_on_terminal": true, declineCodeCancelled: true,
	declineCodeCardDeclined: true, declineCodeInsufficientFunds: true, declineCodeExpiredCard: true, declineCodePinRequired: true,
}

// paymentVerdict: err proves that a locked sale was not paid. A final
// payment.<key>.status answer (paymentEndedError) does, whatever its code.
func paymentVerdict(err error) bool {
	var exitErr *plugins.HandlerExitError
	var ended *paymentEndedError
	return errors.Is(err, errTapNotPaid) || errors.As(err, &ended) || errors.As(err, &exitErr) && (paymentVerdicts[exitErr.DeclineCode()] || exitErr.NotCharged())
}

// recordShrinkageRemoval writes a removal's shrinkage event and, for comp and
// waste on a stock-tracked item, its stock movement, in one transaction
// (owner decision 2026-12-20; void never touches stock). The stock location
// is the one a sale at this register draws from. If the location cannot be
// resolved, or the stock write fails, the event is still logged without a
// movement: a removal is never blocked and its loss record never lost. A
// replica (joined till) never gates on stock it does not own, like its sales.
func recordShrinkageRemoval(ctx context.Context, d *common.Deps, repo *data.POSRepo, eventID, reason, itemID, variantID, name, sku string,
	qty float64, unit, extended money.Money, actorID, approverID, orderType, registerID, now string) error {
	locID, err := pos.ResolveStockLocationID(ctx, d.Db, registerID)
	if err != nil {
		logging.L().Warnf("shrinkage stock location: %v", err)
		locID = ""
	}
	replica := d.SyncPrimaryURL(ctx) != ""
	allowNegative := d.CurrentState().AllowNegativeInventory || replica
	in := data.ShrinkageRemoval{
		ReasonCategory: reason, ItemID: itemID, VariantID: variantID, ItemName: name, SKU: sku, Quantity: qty,
		UnitPrice: unit, ExtendedValue: extended, ActorID: actorID, ApproverID: approverID,
		OrderType: orderType, RegisterID: registerID, CreatedAt: now, EventID: eventID,
		LocationID: locID, AllowNegative: allowNegative,
	}
	moved, err := repo.RecordShrinkageRemovalMoved(ctx, in)
	if err != nil && locID != "" {
		logging.L().Errorf("shrinkage stock movement failed, logging the event without it: %v", err)
		in.LocationID = ""
		return repo.RecordShrinkageRemoval(ctx, in)
	}
	if err == nil && moved.Tracked {
		// The same after-commit signals a sale's stock movement sends
		// (afterShrinkageStockMove), and a push now: a joined till journals
		// the removal to the main till, a main till nudges its linked tills'
		// stock. A joined till's own level is only a cache: the main till
		// surfaces a negative level when the removal reaches it.
		if replica {
			mv := moved
			mv.OnHandBefore = -1 // no negative-stock Problem from a cache
			afterShrinkageStockMove(ctx, d, reason, itemID, variantID, name, locID, mv, reason)
		} else {
			afterShrinkageStockMove(ctx, d, reason, itemID, variantID, name, locID, moved, reason)
		}
		if moved.Moved > 0 {
			d.RequestSyncPush()
		}
	}
	return err
}

// refuseUnreadableLineNumber answers a basket quantity or discount that
// cannot be read (ut-docs#9013): 400 with the unchanged basket and the
// reason, which the page swaps in (app.js, htmx:beforeSwap).
func refuseUnreadableLineNumber(w http.ResponseWriter, r *http.Request, d *common.Deps) {
	locale := httpx.ResolveLocale(w, r)
	basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
	b := d.Engine.Basket()
	b.ToastMessage, b.ToastLevel = httpx.T(locale, "osk.invalid_number"), "error"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	_ = basketView.Render(w, b)
}
