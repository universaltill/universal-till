package pages

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// payment.<key>.status (ut-docs#6577, ADR-0201 §3 amendment 2026-12-24): what
// happened to a payment whose outcome the till does not know. Read only at the
// provider. An unknown outcome stays unknown until the provider answers: only
// approved for the asked amount, declined or cancelled closes anything; no
// answer, a failed call and every other word are "pending". Money goes back only
// when a manager asked.

const (
	verdictApproved  = "approved"
	verdictDeclined  = "declined"
	verdictCancelled = "cancelled"
	verdictNotFound  = "not_found"
	verdictPending   = "pending"

	// What the status question is about.
	statusKindAuthorize = "authorize"

	paymentStatusTimeout = 10 * time.Second
	// A look while the customer pays only feeds the waiting panel.
	paymentProgressTimeout = 4 * time.Second
)

// statusVerdict is one status answer. Resp is the whole answer: an approved
// one is read exactly like that authorize's own approval.
type statusVerdict struct {
	Status string
	Resp   json.RawMessage
	// NoAnswer: pending because the plugin refused or could not run, not because
	// it said so or ran out of time. The money is as unknown as before; only the cashier's text differs.
	NoAnswer bool
}

func (v statusVerdict) tip() money.Money {
	if t, ok := pluginReportedTipAmount(v.Resp); ok {
		return money.FromMinor(t)
	}
	return 0
}

// parsePaymentVerdict reads an answer about a payment of amount minor units.
// An approval that does not repeat exactly that amount is pending: core never
// records a payment it cannot match. An end with a decline code that does not
// free a locked sale when .authorize says it (paymentVerdicts, ADR-0261) proves
// no more here, unless the answer says not_charged.
func parsePaymentVerdict(raw []byte, amount int64) statusVerdict {
	var a struct {
		Outcome string `json:"outcome"`
		Amount  *int64 `json:"amount"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &a) != nil {
		return statusVerdict{Status: verdictPending}
	}
	switch a.Outcome {
	case verdictApproved:
		if a.Amount == nil || *a.Amount != amount {
			return statusVerdict{Status: verdictPending}
		}
		return statusVerdict{Status: verdictApproved, Resp: json.RawMessage(raw)}
	case verdictDeclined, verdictCancelled:
		answer := &plugins.HandlerExitError{Stdout: raw}
		if code := answer.DeclineCode(); code == "" || paymentVerdicts[code] || answer.NotCharged() {
			return statusVerdict{Status: a.Outcome, Resp: json.RawMessage(raw)}
		}
	case verdictNotFound:
		return statusVerdict{Status: a.Outcome, Resp: json.RawMessage(raw)}
	}
	return statusVerdict{Status: verdictPending, Resp: json.RawMessage(raw)}
}

// paymentHookDeclared reports whether method's plugin declares payment.<key>.<suffix>
// in its manifest and is an ordinary (not tap) payment entry.
func paymentHookDeclared(ctx context.Context, d *common.Deps, method, suffix string) bool {
	repo := data.NewPluginRepo(d.Db)
	entries, err := repo.ListPaymentEntries(ctx)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.EntryKey != method || e.TriggerEvent == "" || plugins.IsTapEntryConfig(e.ConfigJSON) {
			continue
		}
		ok, err := repo.HasActiveHook(ctx, e.PluginID, strings.TrimSuffix(e.TriggerEvent, ".requested")+"."+suffix)
		return err == nil && ok
	}
	return false
}

// statusQuestion is the payment a status call asks about.
type statusQuestion struct {
	Method, Kind, RequestID, Currency, ReaderRef, TransactionRef string
	Amount, Tip                                                  money.Money // Amount includes Tip, as on the authorize
}

func statusQuestionOf(e data.LegEntry) statusQuestion {
	return statusQuestion{Method: e.MethodID, Kind: statusKindAuthorize, RequestID: e.RequestID, Currency: e.Currency,
		ReaderRef: e.ReaderRef, TransactionRef: e.TransactionRef, Amount: money.FromMinor(e.AmountMinor), Tip: money.FromMinor(e.TipMinor)}
}

// askPaymentStatus asks once. Any failure is pending.
func askPaymentStatus(ctx context.Context, d *common.Deps, q statusQuestion, timeout time.Duration) statusVerdict {
	payload := map[string]any{"op": "status", "method": q.Method, "kind": q.Kind, "authorize_request_id": q.RequestID, "amount": q.Amount.Minor()}
	if isISO4217Code(q.Currency) {
		payload["currency"] = q.Currency
	}
	if q.ReaderRef != "" {
		payload["reader_id"] = q.ReaderRef
	}
	if q.TransactionRef != "" {
		payload["transaction_ref"] = q.TransactionRef
	}
	if q.Tip.Minor() > 0 {
		payload["tip"] = q.Tip.Minor()
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, dispatched, err := blockingPaymentEventDispatch(cctx, d, q.Method, "status", "", payload)
	if err != nil || !dispatched {
		logging.L().Warnf("payment status: no answer for method %q, authorize_request_id %s: %v; the outcome stays unknown (ut-docs#6577)", q.Method, q.RequestID, err)
		// Out of time is a slow connection, not a plugin that cannot answer:
		// another Pay may still settle the sale. The runtime has its own limit too.
		outOfTime := cctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
		return statusVerdict{Status: verdictPending, NoAnswer: !outOfTime}
	}
	return parsePaymentVerdict(resp, q.Amount.Minor())
}

// verdictError words a verdict that is not an approval as the plugin exit the
// tender path already knows: a confirmed end is a decline, all else is unknown.
func verdictError(v statusVerdict) error {
	code := declineCodeOutcomeUnknown
	switch v.Status {
	case verdictDeclined:
		code = "card_declined"
		var a struct {
			Code string `json:"decline_code"`
		}
		if json.Unmarshal(v.Resp, &a) == nil && a.Code != "" && a.Code != declineCodeOutcomeUnknown {
			code = a.Code
		}
	case verdictCancelled:
		code = declineCodeCancelled
	}
	out, _ := json.Marshal(map[string]string{"decline_code": code})
	exit := &plugins.HandlerExitError{Code: 2, Stdout: out}
	if code == declineCodeOutcomeUnknown {
		if v.NoAnswer {
			return &statusNoAnswerError{exit}
		}
		return exit
	}
	return &paymentEndedError{exit}
}

// statusNoAnswerError marks an unknown outcome the plugin could not be asked
// about (for example a plugin too old to answer): another Pay cannot settle it.
type statusNoAnswerError struct{ err error }

func (e *statusNoAnswerError) Error() string {
	return "no answer to the payment status question: " + e.err.Error()
}
func (e *statusNoAnswerError) Unwrap() error { return e.err }

// paymentEndedError: the provider said this payment is over and nothing was
// charged. It settles the leg whatever its decline code, and its request id is
// spent: the next Pay is a new payment.
type paymentEndedError struct{ exit *plugins.HandlerExitError }

func (e *paymentEndedError) Error() string { return "payment ended at the provider: " + e.exit.Error() }
func (e *paymentEndedError) Unwrap() error { return e.exit }

// authorizeLeg is tapAuthorize that asks payment.<key>.status where the plugin
// declares it: before the machine when this very request is the one the sale is
// locked on (so a retry never starts a second payment), and once right after an
// authorize whose outcome is unknown. abandoned: the sale was dropped meanwhile;
// a payment found approved then stays unknown, for a manager to settle.
func authorizeLeg(ctx context.Context, d *common.Deps, wasUnknown bool, abandoned func() bool, leg data.LegEntry, payload map[string]any) (json.RawMessage, bool, *pos.TapConfirmation, error) {
	amount := money.FromMinor(leg.AmountMinor)
	hasStatus := paymentHookDeclared(ctx, d, leg.MethodID, "status")
	if hasStatus && wasUnknown {
		if err := askLegJournal(ctx, leg.MethodID); err != nil {
			return nil, false, nil, err
		}
		v := askPaymentStatus(ctx, d, statusQuestionOf(leg), paymentStatusTimeout)
		if v.Status == verdictPending && wasCancelAsked(leg.RequestID) {
			// The cashier cancelled this payment and it is still open: the cancel
			// was lost. Status never cancels, so send it again and look once more.
			cancelPayment(ctx, d, leg.MethodID, leg.RequestID, leg.ReaderRef)
			v = askPaymentStatus(ctx, d, statusQuestionOf(leg), paymentStatusTimeout)
		}
		switch v.Status {
		case verdictApproved:
			if abandoned() {
				return nil, true, nil, verdictError(statusVerdict{Status: verdictPending})
			}
			return v.Resp, true, nil, nil
		case verdictNotFound:
			// The provider has no such payment: the same request id goes to the
			// plugin, which settles it.
		default:
			return nil, true, nil, verdictError(v)
		}
	}
	resp, dispatched, conf, err := tapAuthorize(ctx, d, leg.MethodID, leg.RequestID, amount, leg.Currency, payload)
	if err == nil && !dispatched && wasUnknown {
		// The plugin was switched off or removed meanwhile, so nobody was asked.
		// Never record that as paid: the sale stays locked (New sale frees it).
		return nil, false, nil, verdictError(statusVerdict{Status: verdictPending})
	}
	if err == nil || !hasStatus || !authorizeEndedUnknown(err) {
		return resp, dispatched, conf, err
	}
	// not_found right after the call may only be early: it stays unknown.
	v := askPaymentStatus(ctx, d, statusQuestionOf(leg), paymentStatusTimeout)
	switch v.Status {
	case verdictApproved:
		if abandoned() {
			break
		}
		return v.Resp, true, nil, nil
	case verdictDeclined, verdictCancelled:
		return nil, true, nil, verdictError(v)
	}
	if v.NoAnswer {
		err = &statusNoAnswerError{err}
	}
	return resp, dispatched, conf, err
}

// authorizeEndedUnknown: the plugin said outcome_unknown, or was stopped at its
// deadline before it answered.
func authorizeEndedUnknown(err error) bool {
	var exitErr *plugins.HandlerExitError
	if errors.As(err, &exitErr) && exitErr.DeclineCode() == declineCodeOutcomeUnknown {
		return true
	}
	return authorizeOutcomeUnknown(err, false)
}

// openLegVerdict asks the provider about a leg an earlier run left open. ok is
// false when it must not or cannot be asked: no .status hook, a tap leg, a
// refund leg, or a leg whose reversal had started.
func openLegVerdict(ctx context.Context, d *common.Deps, row data.LegEntry) (v statusVerdict, ok bool) {
	if !paymentHookDeclared(ctx, d, row.MethodID, "status") {
		return v, false
	}
	if can, err := data.NewPaymentLegJournalRepo(d.Db).StatusCheckable(ctx, row.RequestID); err != nil || !can {
		return v, false
	}
	if _, found, err := data.NewPaymentAttemptRepo(d.Db).Get(ctx, row.RequestID); err != nil || found {
		return v, false // an attempt row marks a tap leg: the broker's own route
	}
	return askPaymentStatus(ctx, d, statusQuestionOf(row), paymentStatusTimeout), true
}

// settleOpenLeg records an approved or declined verdict on the leg. captured is
// the leg to send back, for the manager who asked: there is no sale for it.
func settleOpenLeg(ctx context.Context, d *common.Deps, row data.LegEntry, v statusVerdict) (captured *pos.CapturedLeg, err error) {
	next := row
	switch v.Status {
	case verdictApproved:
		tip := v.tip()
		next.State = data.LegCaptured
		next.TipMinor = money.FromMinor(row.TipMinor).Add(tip).Minor() // the tip asked for plus the reader's own
		next.AmountMinor = money.FromMinor(row.AmountMinor).Add(tip).Minor()
		if ref, ok := pluginReportedTransactionRef(v.Resp); ok {
			next.TransactionRef = ref
		}
	case verdictDeclined, verdictCancelled:
		next.State = data.LegDeclined
	default:
		return nil, data.ErrLegJournalInvalid
	}
	if err := data.NewPaymentLegJournalRepo(d.Db).SettleByStatus(ctx, row, next); err != nil {
		return nil, err
	}
	if next.State != data.LegCaptured {
		return nil, nil
	}
	leg := legFromRow(next)
	return &leg, nil
}

// cardProgress words the plugin may say about a pending payment. Anything else
// is dropped: the till shows its own text for each, never the plugin's.
var cardProgressWords = map[string]bool{"not_on_machine": true, "on_machine": true, "cancelling": true}

// cardProgress is where the card payment in flight is, for the waiting panel.
// poll is false when nothing is in flight or the plugin declares no .status, so
// the page stops asking. Display only: the open tender request alone decides.
func cardProgress(ctx context.Context, d *common.Deps) (poll bool, progress string) {
	for requestID, a := range activeCardAuths() {
		if !paymentHookDeclared(ctx, d, a.Method, "status") {
			continue
		}
		poll = true
		v := askPaymentStatus(ctx, d, statusQuestion{Method: a.Method, Kind: statusKindAuthorize, RequestID: requestID, Currency: a.Currency,
			ReaderRef: a.ReaderRef, Amount: money.FromMinor(a.Amount), Tip: money.FromMinor(a.Tip)}, paymentProgressTimeout)
		if v.Status != verdictPending || len(v.Resp) == 0 {
			continue
		}
		var a struct {
			Progress string `json:"progress"`
		}
		if json.Unmarshal(v.Resp, &a) == nil && cardProgressWords[a.Progress] {
			progress = a.Progress
		}
	}
	return poll, progress
}
