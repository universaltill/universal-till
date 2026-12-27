package pages

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#6653 (ADR-0136 Decision 9): the pages side of the payment-leg
// journal. The write-before-ask insert is fail closed; every later write is
// best effort, because by then the in-memory path is the live one and money
// may already have moved: a journal failure never changes a tender's outcome
// after the provider was asked.

// paymentJournalError: the till could not record the payment leg, so the leg
// was never asked and no money moved. Carries no plugin text; each tender
// surface maps it to its own localized copy and keeps the basket.
type paymentJournalError struct{ Method string }

func (e *paymentJournalError) Error() string {
	return "payment leg journal unavailable: " + e.Method
}

type legJournalHookKey struct{}

// legJournalHook runs inside the authorize dispatch, once a subscriber exists
// and before the plugin is called.
type legJournalHook func(ctx context.Context) error

// withLegJournal makes the authorize dispatch call hook first. Cash and
// hookless legs have no subscriber, so they never reach it.
func withLegJournal(ctx context.Context, hook legJournalHook) context.Context {
	return context.WithValue(ctx, legJournalHookKey{}, hook)
}

// askLegJournal runs the hook carried by ctx for an authorize dispatch. A
// failure is returned as a *paymentJournalError.
func askLegJournal(ctx context.Context, method string) error {
	hook, ok := ctx.Value(legJournalHookKey{}).(legJournalHook)
	if !ok || hook == nil {
		return nil
	}
	if err := hook(ctx); err != nil {
		logging.L().Errorf("payment leg journal: leg for method %q was NOT asked: %v (ut-docs#6653)", method, err)
		return &paymentJournalError{Method: method}
	}
	return nil
}

// legJournalTracker journals the legs of one tender attempt.
type legJournalTracker struct {
	repo  *data.PaymentLegJournalRepo
	began map[string]bool
}

func newLegJournalTracker(d *common.Deps) *legJournalTracker {
	return &legJournalTracker{repo: data.NewPaymentLegJournalRepo(d.Db), began: map[string]bool{}}
}

func legBase(requestID, method string, amount money.Money, currency, readerRef string) data.LegEntry {
	return data.LegEntry{RequestID: requestID, MethodID: method, AmountMinor: amount.Minor(), Currency: currency, ReaderRef: readerRef}
}

// hook is the fail-closed write-before-ask for one leg.
func (t *legJournalTracker) hook(e data.LegEntry) legJournalHook {
	return func(ctx context.Context) error {
		began, err := t.repo.AskLeg(ctx, e)
		if err != nil {
			return err
		}
		if began {
			t.began[e.RequestID] = true
		}
		return nil
	}
}

// note records the answer for a leg that was asked this attempt. Best effort.
func (t *legJournalTracker) note(ctx context.Context, e data.LegEntry, state string) {
	if !t.began[e.RequestID] {
		return
	}
	e.State = state
	if err := t.repo.Append(ctx, e); err != nil {
		logging.L().Warnf("payment leg journal: could not record %s for authorize_request_id %s: %v (ut-docs#6653)", state, e.RequestID, err)
	}
}

// captured records an approved leg. A leg answered without having been asked
// this attempt (a tap core confirmed after the till locked) is asked first.
// Best effort: the money has moved, the sale must go on.
func (t *legJournalTracker) captured(ctx context.Context, e data.LegEntry) {
	if !t.began[e.RequestID] {
		if err := t.hook(e)(ctx); err != nil {
			logging.L().Warnf("payment leg journal: could not record asked before captured for authorize_request_id %s: %v (ut-docs#6653)", e.RequestID, err)
			return
		}
	}
	t.note(ctx, e, data.LegCaptured)
}

// journalReversal appends one reversal state, with its reason, for a leg being
// reversed. Best effort: the send goes ahead whatever the journal says, but no
// refused or failed write is dropped silently: each is logged, which lands in
// the Problems ring (ADR-0136 Decision 9.3, ut-docs#7698). Reversing goes
// through AppendReversing, which first catches up a leg whose captured write
// failed (still asked, or unknown) in one transaction.
func journalReversal(ctx context.Context, d *common.Deps, leg pos.CapturedLeg, state, reason string) {
	if d == nil || d.Db == nil {
		return
	}
	repo := data.NewPaymentLegJournalRepo(d.Db)
	e := data.LegEntry{
		RequestID: leg.RequestID, State: state, MethodID: leg.MethodID, AmountMinor: leg.Amount.Minor(), Currency: leg.Currency,
		TipMinor: leg.TipAmount.Minor(), ReaderRef: leg.ReaderRef, TransactionRef: leg.TransactionRef, Reason: reason,
	}
	if state == data.LegReversing {
		from, err := repo.AppendReversing(ctx, e)
		switch {
		case err == nil && (from == data.LegAsked || from == data.LegUnknown):
			logging.L().Infof("payment leg journal: authorize_request_id %s was %s (its captured write had failed); recorded captured before reversing (ADR-0136 9.3, ut-docs#7698)", leg.RequestID, from)
		case err == nil:
			// captured, reverse_failed or already reversing: nothing to say.
		case errors.Is(err, data.ErrLegJournalTransition):
			logging.L().Warnf("payment leg journal: reversal of authorize_request_id %s (method %q, %s, transaction_ref %s) is NOT journaled: the leg is %s and %q cannot follow it; the reversal is still sent (ADR-0136 9.3, ut-docs#7698)",
				leg.RequestID, leg.MethodID, httpx.FormatMoneyCode(leg.Amount.Minor(), leg.Currency), maskedLegRef(leg.TransactionRef), legStateOrNone(from), state)
		default:
			logging.L().Warnf("payment leg journal: could not record reversing for authorize_request_id %s (method %q, transaction_ref %s): %v; the reversal is NOT journaled and is still sent (ADR-0136 9.3, ut-docs#7698)",
				leg.RequestID, leg.MethodID, maskedLegRef(leg.TransactionRef), err)
		}
		return
	}
	// reversed / reverse_failed: a plain Append. The outcome never retries the
	// catch-up: writing reversed after an unjournaled reversing would claim more
	// than was recorded, so the leg stays as it was and boot handles it.
	if err := repo.Append(ctx, e); err != nil {
		logging.L().Warnf("payment leg journal: could not record %s (reason %q) for authorize_request_id %s (method %q, transaction_ref %s): %v (ut-docs#6653, ut-docs#7698)",
			state, reason, leg.RequestID, leg.MethodID, maskedLegRef(leg.TransactionRef), err)
	}
}

// legStateOrNone names a leg state for a log line; the empty state is no row.
func legStateOrNone(s string) string {
	if s == "" {
		return "no row"
	}
	return `"` + s + `"`
}

// legFromRow is the captured leg a journal row describes, for a reversal send
// from the row's own exact amount, tip, reference and reader. Money enters
// only through money.FromMinor.
func legFromRow(e data.LegEntry) pos.CapturedLeg {
	return pos.CapturedLeg{
		MethodID: e.MethodID, Currency: e.Currency, RequestID: e.RequestID,
		Amount: money.FromMinor(e.AmountMinor), TransactionRef: e.TransactionRef,
		TipAmount: money.FromMinor(e.TipMinor), ReaderRef: e.ReaderRef,
	}
}

// warnRefundNoReturn appends warned/refund_no_return to a captured refund leg
// and always logs a Problems item: the provider sent the money back to the
// customer and no return sale is recorded. Best effort, it never changes an
// HTTP answer. It reports whether the row was written (ADR-0136 Decision 9.8,
// ut-docs#7041).
func warnRefundNoReturn(ctx context.Context, d *common.Deps, e data.LegEntry, cause error) bool {
	orig, _ := data.RefundLegOriginalSale(e.RequestID)
	logging.L().Errorf("card refund SENT to the customer but the return was not recorded — method %q, amount %s, original sale %s, refund key %s, reference %s, cause: %s; listed under Payments needing attention (ADR-0136 Decision 9.8, ut-docs#7041)",
		e.MethodID, httpx.FormatMoneyCode(e.AmountMinor, e.Currency), orig, e.RequestID, maskedLegRef(e.TransactionRef), errorTextWithMoney(cause, e.Currency))
	next := e
	next.State, next.Reason, next.At = data.LegWarned, data.LegReasonRefundNoReturn, time.Time{}
	if err := data.NewPaymentLegJournalRepo(d.Db).Append(ctx, next); err != nil {
		logging.L().Errorf("payment leg journal: could not record refund_no_return for %s: %v; the leg stays captured and the next start warns it (ut-docs#7041)", e.RequestID, err)
		return false
	}
	return true
}

// liveLegCloseHook is a test seam, nil in production. It is called while the
// settle's guard is held, after the attempt re-read and before the journal
// append (ut-docs#7390, as reconcileDecisionHook does for boot).
var liveLegCloseHook func(requestID string)

// unattendedLockedLeg: a self-order kiosk or table-QR basket holds the key as
// its live locked leg, so its retry re-asks the same request id (ut-docs#7390).
func unattendedLockedLeg(d *common.Deps, requestID string) bool {
	return liveLockedKeys(d.KioskEngine)[requestID] || d.SelfOrderSessions.HoldsLockedLeg(requestID)
}

// closeSettledTapLeg closes the journal leg of a tap attempt a live check or
// settle has just decided (ADR-0136 Decision 9.6, ut-docs#7390). The caller holds
// tapLegInFlight(requestID) from the attempt write to here. The attempt is read
// again and must pass attemptDecided, the boot predicate. The close is best
// effort: every failure is logged and leaves the leg for boot's attempt_settled
// fallback. It never changes the settle. It reports whether a resolved row was
// appended.
func closeSettledTapLeg(ctx context.Context, d *common.Deps, requestID string) bool {
	if d == nil || d.Db == nil || strings.HasPrefix(requestID, data.LegRefundKeyPrefix) {
		return false
	}
	a, found, err := data.NewPaymentAttemptRepo(d.Db).Get(ctx, requestID)
	if err != nil {
		logging.L().Warnf("payment legs: tap payment %s settled, but it could not be read again: %v; its journal leg is closed at the next start (ut-docs#7390)", requestID, err)
		return false
	}
	if !found || !attemptDecided(a) {
		return false
	}
	if unattendedLockedLeg(d, requestID) {
		logging.L().Infof("payment legs: tap payment %s is held by a self-order basket; its journal leg is closed at the next start (ut-docs#7390)", requestID)
		return false
	}
	if liveLegCloseHook != nil {
		liveLegCloseHook(requestID)
	}
	closed, err := data.NewPaymentLegJournalRepo(d.Db).CloseSettledTapLeg(ctx, requestID)
	switch {
	case err == nil && closed:
		logging.L().Infof("payment leg %s closed: its tap payment was decided live (attempt %s, reason %q) (ADR-0136 Decision 9.6, ut-docs#7390)", requestID, a.State, data.LegReasonAttemptSettledLive)
		return true
	case err == nil:
		return false
	case errors.Is(err, data.ErrLegJournalTransition):
		logging.L().Infof("payment leg %s changed while its tap payment was settled; left as it is (ut-docs#7390)", requestID)
	default:
		logging.L().Warnf("payment legs: could not close journal leg %s: %v; the next start closes it (ADR-0136 9.5 attempt_settled, ut-docs#7390)", requestID, err)
	}
	return false
}
