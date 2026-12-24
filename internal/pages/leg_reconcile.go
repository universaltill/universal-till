package pages

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// legReconcileMax bounds one boot pass.
const legReconcileMax = 500

// LegReconcileResult counts what one ReconcilePaymentLegs pass did.
type LegReconcileResult struct {
	Reversed, ReverseFailed, Warned, TapLeftToManager, TapChargedNoSale int
	// RefundNoReturn counts captured refund legs warned at boot (ut-docs#7041).
	RefundNoReturn int
	// NotCharged counts legs the provider confirmed were never charged (ut-docs#6577).
	NotCharged int
	// Closed counts unknown/asked tap legs closed because their attempt was
	// already decided (ut-docs#7027).
	Closed int
}

// ReconcilePaymentLegs is the boot reconciliation of the payment-leg journal
// (ut-docs#6653, ADR-0136 Decision 9.5). It touches only legs whose newest row
// was written before startedAt (the start of this process): a live tender
// exists only in memory, so an older row is not held by one.
//
//   - captured with no sale, not a tap/phone leg: the Decision 2 reversal,
//     with the full reference and exact captured amount from the row.
//   - captured tap/phone leg (ADR-0198): never refunded or sent to the
//     provider here. It is appended warned/tap_charged_no_sale so a manager
//     sees it on Settings -> Payments (ADR-0136 Decision 9.2, ut-docs#7028).
//     If the till cannot tell whether it is a tap (neither read shows a tap
//     and either read failed) it stays captured, logged, and the next boot
//     decides.
//   - unknown or asked tap/phone leg whose payment_attempts row (same request
//     id) is already decided (resolved_not_charged, cancelled, declined, or
//     approved with reason charged_no_sale): appended warned then resolved
//     (attempt_settled) in one transaction and not listed; the decision is
//     already on the attempt (ADR-0136 Decision 9.5, ut-docs#7027). This is
//     the fallback: a live check or settle normally closed such a leg already
//     (resolved/attempt_settled_live, ut-docs#7390), and a closed leg is
//     terminal and never listed here. Any other
//     attempt state, no attempt row or a failed read falls through to:
//   - unknown or asked tap/phone leg whose attempt is approved with any other
//     reason (a late broker approval or a manager's override): warned with
//     reason tap_approved_no_sale and listed as charged, no sale; nothing is
//     refunded or sent (ADR-0136 Decision 9.5, ut-docs#7391). A reversing leg
//     never takes this branch.
//   - unknown or asked, not a tap, whose plugin declares payment.<key>.status
//     (ut-docs#6577): the provider is asked once. Approved: captured, then the
//     same reversal as a captured leg. Declined or cancelled: declined. Any
//     other answer falls through to:
//   - reversing (crashed mid-send), unknown, asked: warned and logged, and
//     listed for a manager on Settings -> Payments (Payments needing
//     attention; Retry for reverse_failed, Resolve; leg_attention.go). Never
//     a refund and never a re-send here: money may never have moved, or the
//     provider may already have paid it out.
//
// Each unknown/asked/reversing leg is decided under tapLegInFlight (its request
// id); one a live check or settle holds is skipped untouched and the next boot
// decides it (ut-docs#7039). A captured tap leg is guarded the same way (the
// live settle leaves its journal captured): one whose attempt a manager already
// recorded as charged, no sale (approved/charged_no_sale) is closed
// (warned/tap_charged_no_sale then resolved/attempt_settled) instead of listed;
// any other captured tap leg is listed as before. A captured non-tap leg's guard is released before the
// provider reversal.
//
// Rows already warned, reverse_failed or terminal are not touched, so a second
// boot does nothing. Errors are logged, never returned to boot or checkout.
func ReconcilePaymentLegs(ctx context.Context, d *common.Deps, startedAt time.Time) LegReconcileResult {
	var res LegReconcileResult
	repo := data.NewPaymentLegJournalRepo(d.Db)
	rows, err := repo.ListBefore(ctx, startedAt, []string{data.LegCaptured, data.LegReversing, data.LegUnknown, data.LegAsked}, legReconcileMax)
	if err != nil {
		logging.L().Errorf("payment legs: boot reconciliation could not read the journal: %v (ut-docs#6653)", err)
		return res
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		switch row.State {
		case data.LegCaptured:
			// Guarded for its attempt read and journal append, but released
			// before any provider call, which a guard must never span (ut-docs#7039).
			reconcileCaptured(ctx, d, row, &res)
		default: // unknown, asked, reversing
			if row.State != data.LegReversing && reconcileByStatus(ctx, d, row, &res) {
				continue
			}
			reconcileGuarded(ctx, d, repo, row, &res)
		}
	}
	if res != (LegReconcileResult{}) {
		logging.L().Infof("payment legs: boot reconciliation: %d returned, %d could not be returned, %d need a human at the provider, %d charged tap payment(s) with no sale listed for a manager, %d tap payment(s) left captured, %d tap payment(s) already decided, closed, %d refund(s) sent back with no return recorded listed for a manager, %d confirmed not charged (ut-docs#6653, ut-docs#7028, ut-docs#7027, ut-docs#7041, ut-docs#6577)", res.Reversed, res.ReverseFailed, res.Warned, res.TapChargedNoSale, res.TapLeftToManager, res.Closed, res.RefundNoReturn, res.NotCharged)
	}
	return res
}

// reconcileByStatus lets the provider settle a leg the last run left open. The
// calls run outside the live guard, which never spans one; SettleByStatus writes
// only when the row is still the one that was read, so a manager who dealt with
// it meanwhile wins. handled=false leaves the leg to the ordinary path.
func reconcileByStatus(ctx context.Context, d *common.Deps, row data.LegEntry, res *LegReconcileResult) (handled bool) {
	v, ok := openLegVerdict(ctx, d, row)
	if !ok || (v.Status != verdictApproved && v.Status != verdictDeclined && v.Status != verdictCancelled) {
		return false
	}
	leg, err := settleOpenLeg(ctx, d, row, v)
	switch {
	case errors.Is(err, data.ErrLegJournalTransition):
		return true // changed meanwhile
	case err != nil:
		logging.L().Warnf("payment legs: could not record the provider's answer for authorize_request_id %s: %v (ut-docs#6577)", row.RequestID, err)
		return false
	case leg == nil:
		res.NotCharged++
		logging.L().Infof("payment leg left %s by the last run — method %q, authorize_request_id %s: the provider confirms nothing was charged (%s); closed (ut-docs#6577)", row.State, row.MethodID, row.RequestID, v.Status)
		return true
	}
	if failed := reversePaymentLegs(context.WithoutCancel(ctx), d, []pos.CapturedLeg{*leg}, "payment confirmed by the provider after a restart never became a sale"); failed > 0 {
		res.ReverseFailed++
		return true
	}
	res.Reversed++
	return true
}

// reconcileGuarded decides one unknown/asked/reversing leg under the live
// settle's guard (tapLegInFlight, the authorize request id; ut-docs#7039): the
// attempt read and the journal append are one decision, as in the resolve
// handlers. A key held by a check or settle right now is skipped untouched;
// the next boot decides it.
func reconcileGuarded(ctx context.Context, d *common.Deps, repo *data.PaymentLegJournalRepo, row data.LegEntry, res *LegReconcileResult) {
	if !tapLegInFlight.acquire(row.RequestID) {
		logging.L().Infof("payment legs: authorize_request_id %s is being checked or settled right now; left %s, the next start decides (ut-docs#7039)", row.RequestID, row.State)
		return
	}
	defer tapLegInFlight.release(row.RequestID)
	if row.State == data.LegReversing {
		if reconcileDecisionHook != nil {
			reconcileDecisionHook(row.RequestID)
		}
		warnLeg(ctx, repo, row, res)
		return
	}
	reconcileDoubtfulLeg(ctx, d, repo, row, res)
}

// reconcileDecisionHook is a test seam, nil in production: called while the
// guard is held, after any attempt read and before the journal append, so a
// test can assert the key is still held mid-decision (ut-docs#7039).
var reconcileDecisionHook func(requestID string)

// attemptDecided: the tap attempt under the leg's request id is settled and
// nothing is left to do at the provider for the journal (ut-docs#7027). Shared
// by boot (reconcileDoubtfulLeg) and the live close (closeSettledTapLeg,
// ut-docs#7390): one predicate.
func attemptDecided(a data.PaymentAttempt) bool {
	switch a.State {
	case data.AttemptResolvedNotCharged, data.AttemptCancelled, data.AttemptDeclined:
		return true
	case data.AttemptApproved:
		return a.Reason == data.AttemptReasonChargedNoSale
	}
	return false
}

// reconcileDoubtfulLeg closes an unknown/asked leg whose tap attempt is
// already decided (warned then resolved, one transaction); anything else, or
// any doubt, is warned as before (ut-docs#7027). An attempt row under the
// leg's request id marks a tap/phone leg (ADR-0136 9.5): only CollectTap
// writes payment_attempts today; a new attempt writer must revisit this.
// Caller holds tapLegInFlight(row.RequestID).
func reconcileDoubtfulLeg(ctx context.Context, d *common.Deps, repo *data.PaymentLegJournalRepo, row data.LegEntry, res *LegReconcileResult) {
	a, found, err := data.NewPaymentAttemptRepo(d.Db).Get(ctx, row.RequestID)
	if reconcileDecisionHook != nil {
		reconcileDecisionHook(row.RequestID)
	}
	if err != nil {
		logging.L().Warnf("payment legs: could not read the tap payment for authorize_request_id %s: %v; listed for a manager (ut-docs#7027)", row.RequestID, err)
		warnLeg(ctx, repo, row, res)
		return
	}
	if found && !attemptDecided(a) && a.State == data.AttemptApproved {
		// Approved by the broker or a manager, but no sale: unknown/asked means
		// CompleteSale never settled the leg. The customer was charged
		// (ADR-0136 Decision 9.5, ut-docs#7391).
		warnChargedTap(ctx, d, row, data.LegReasonTapApprovedNoSale, res)
		return
	}
	if !found || !attemptDecided(a) {
		warnLeg(ctx, repo, row, res)
		return
	}
	warned := row
	warned.State, warned.Reason, warned.At = data.LegWarned, data.LegReasonRestart, time.Time{}
	resolved := row
	resolved.State, resolved.Reason, resolved.At = data.LegResolved, data.LegReasonAttemptSettled, time.Time{}
	switch err := repo.AppendChain(ctx, row, warned, resolved); {
	case err == nil:
		res.Closed++
		logging.L().Infof("payment leg left %s by the last run — method %q, authorize_request_id %s: its tap payment was already decided (attempt %s, reason %q); closed, nothing listed (ADR-0136 Decision 9.5, ut-docs#7027)", row.State, row.MethodID, row.RequestID, a.State, a.Reason)
	case errors.Is(err, data.ErrLegJournalTransition):
		logging.L().Infof("payment legs: authorize_request_id %s changed during boot reconciliation; left as it is (ut-docs#7027)", row.RequestID)
	default:
		logging.L().Warnf("payment legs: could not close authorize_request_id %s: %v; listed for a manager instead (ut-docs#7027)", row.RequestID, err)
		warnLeg(ctx, repo, row, res)
	}
}

func warnLeg(ctx context.Context, repo *data.PaymentLegJournalRepo, row data.LegEntry, res *LegReconcileResult) {
	was := row.State
	row.State, row.Reason = data.LegWarned, data.LegReasonRestart
	if err := repo.Append(ctx, row); err != nil {
		if errors.Is(err, data.ErrLegJournalTransition) {
			logging.L().Infof("payment legs: authorize_request_id %s changed during boot reconciliation; left as it is (ut-docs#7039)", row.RequestID)
			return
		}
		logging.L().Warnf("payment legs: could not record warned for authorize_request_id %s: %v (ut-docs#6653)", row.RequestID, err)
		return
	}
	res.Warned++
	logging.L().Warnf("payment leg left %s by the last run — method %q, amount %d %s, authorize_request_id %s: the till restarted before it was settled; not refunded here (money may never have moved, or may already have been paid out); check the payment provider and refund it there if it was charged (ADR-0136 Decision 9, ut-docs#6653)", was, row.MethodID, row.AmountMinor, row.Currency, row.RequestID)
}

func reconcileCaptured(ctx context.Context, d *common.Deps, row data.LegEntry, res *LegReconcileResult) {
	// A captured refund leg: the provider refunded and the return never
	// committed. Never reversed, re-sent or re-recorded (ADR-0136 9.8, ut-docs#7041).
	if strings.HasPrefix(row.RequestID, data.LegRefundKeyPrefix) {
		if warnRefundNoReturn(ctx, d, row, errors.New("the till stopped before the return was recorded")) {
			res.RefundNoReturn++
		}
		return
	}
	// The live settle leaves a captured journal leg alone and settles only the
	// attempt, so the attempt read and the journal append below are one decision
	// under its guard (ut-docs#7039). Released before any provider call.
	if !tapLegInFlight.acquire(row.RequestID) {
		logging.L().Infof("payment legs: authorize_request_id %s is being checked or settled right now; left %s, the next start decides (ut-docs#7039)", row.RequestID, row.State)
		return
	}
	var once sync.Once
	release := func() { once.Do(func() { tapLegInFlight.release(row.RequestID) }) }
	defer release()
	// A payment_attempts row under the request id is proof of a tap; otherwise
	// the method's plugin entry decides. No tap shown and a read failed: leave
	// it captured (never reverse on doubt).
	att, attFound, attErr := data.NewPaymentAttemptRepo(d.Db).Get(ctx, row.RequestID)
	_, isTap, plugErr := tapEntryErr(ctx, d, row.MethodID)
	if reconcileDecisionHook != nil {
		reconcileDecisionHook(row.RequestID)
	}
	switch {
	case attErr == nil && attFound && attemptChargedNoSaleRecorded(att):
		closeRecordedChargedTap(ctx, d, row, att, res)
		return
	case attFound || isTap:
		warnChargedTap(ctx, d, row, data.LegReasonTapChargedNoSale, res)
		return
	case attErr != nil || plugErr != nil:
		res.TapLeftToManager++
		logging.L().Warnf("card payment captured and never became a sale — method %q, amount %d %s, authorize_request_id %s: the till could not tell whether it is a tap payment, so it is left as it is and not refunded; the next start decides again (ADR-0136 Decision 9, ut-docs#7028)", row.MethodID, row.AmountMinor, row.Currency, row.RequestID)
		return
	}
	release() // a guard never spans the provider call
	leg := legFromRow(row)
	// The send is not cancelled with the boot pass: once it starts it runs to
	// the plugin's own call timeout, like a live reversal (ut-docs#6805).
	if failed := reversePaymentLegs(context.WithoutCancel(ctx), d, []pos.CapturedLeg{leg}, "payment captured by the last run never became a sale"); failed > 0 {
		res.ReverseFailed++
		return
	}
	res.Reversed++
}

// attemptChargedNoSaleRecorded: a manager already recorded this tap attempt as
// charged, no sale (approved/charged_no_sale, resolveChargedNoSale). Only that
// state closes a captured tap leg: core confirmed the charge (ADR-0136 9.5), so
// a resolved_not_charged/cancelled/declined attempt on a captured leg is a
// contradiction that must stay listed, never hide a confirmed charge
// (ut-docs#7039). attemptDecided is wider and is for unknown/asked legs only.
func attemptChargedNoSaleRecorded(a data.PaymentAttempt) bool {
	return a.State == data.AttemptApproved && a.Reason == data.AttemptReasonChargedNoSale
}

// closeRecordedChargedTap closes a captured tap leg whose attempt a manager
// already recorded as charged, no sale (warned/tap_charged_no_sale then
// resolved/attempt_settled, one transaction): the decision is on the attempt,
// so nothing is listed, and a listed row would invite a second refund
// (ut-docs#7039). On any other append error the leg stays captured and the next
// start retries. Caller holds tapLegInFlight(row.RequestID).
func closeRecordedChargedTap(ctx context.Context, d *common.Deps, row data.LegEntry, a data.PaymentAttempt, res *LegReconcileResult) {
	warned := row
	warned.State, warned.Reason, warned.At = data.LegWarned, data.LegReasonTapChargedNoSale, time.Time{}
	resolved := row
	resolved.State, resolved.Reason, resolved.At = data.LegResolved, data.LegReasonAttemptSettled, time.Time{}
	switch err := data.NewPaymentLegJournalRepo(d.Db).AppendChain(ctx, row, warned, resolved); {
	case err == nil:
		res.Closed++
		logging.L().Infof("payment leg left captured by the last run — method %q, authorize_request_id %s: a manager already recorded its tap payment as charged, no sale (attempt %s, reason %q); closed, nothing listed (ADR-0136 Decision 9.5, ut-docs#7039)", row.MethodID, row.RequestID, a.State, a.Reason)
	case errors.Is(err, data.ErrLegJournalTransition):
		logging.L().Infof("payment legs: authorize_request_id %s changed during boot reconciliation; left as it is (ut-docs#7039)", row.RequestID)
	default:
		logging.L().Warnf("payment legs: could not close authorize_request_id %s: %v; it stays captured and the next start retries (ut-docs#7039)", row.RequestID, err)
	}
}

// warnChargedTap appends warned/reason to a tap leg: the customer was charged
// and there is no sale. reason is tap_charged_no_sale for a captured leg
// (ut-docs#7028) or tap_approved_no_sale for an unknown/asked one whose attempt
// is approved (ut-docs#7391). Nothing is refunded or sent to the provider, and
// the attempt row is not touched.
func warnChargedTap(ctx context.Context, d *common.Deps, row data.LegEntry, reason string, res *LegReconcileResult) {
	next := row
	next.State, next.Reason, next.At = data.LegWarned, reason, time.Time{}
	if err := data.NewPaymentLegJournalRepo(d.Db).Append(ctx, next); err != nil {
		if errors.Is(err, data.ErrLegJournalTransition) {
			logging.L().Infof("payment legs: authorize_request_id %s changed during boot reconciliation; left as it is (ut-docs#7391)", row.RequestID)
			return
		}
		logging.L().Warnf("payment legs: could not record the charged tap payment for authorize_request_id %s: %v; it stays %s and the next start retries (ut-docs#7028, ut-docs#7391)", row.RequestID, err, row.State)
		return
	}
	res.TapChargedNoSale++
	logging.L().Warnf("tap payment charged and never became a sale (left %s, reason %s) — method %q, amount %d %s, authorize_request_id %s, transaction_ref %s: the customer WAS charged but there is no sale; listed under Payments needing attention; check the payment provider and refund it there unless already refunded (ADR-0136 Decision 9, ut-docs#7028, ut-docs#7391)", row.State, reason, row.MethodID, row.AmountMinor, row.Currency, row.RequestID, maskedLegRef(row.TransactionRef))
}
